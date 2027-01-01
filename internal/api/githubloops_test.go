package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/githubauth"
)

// TestGitHubLoops: NewServer starts the merge status loop, the review gate loop and
// the search for lost deliveries, and hands them to LoopsForTest in place of that
// (WL-REQ-1777, WL-REQ-1901).
func TestGitHubLoops(t *testing.T) {
	e := newGateLoopEnv(t)
	var mu sync.Mutex
	seen := map[string]bool{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.Contains(r.URL.Path, "/statuses/"):
			var st githubauth.CommitStatus
			if err := json.NewDecoder(r.Body).Decode(&st); err != nil {
				t.Error(err)
			}
			seen[st.Context] = true
		case strings.HasSuffix(r.URL.Path, "/pulls"):
			seen["sync"] = true
		}
		// This is every reply at once. None of the loops reads more of it.
		w.Write([]byte(`{"id": 7, "token": "ghs_test", "default_branch": "main"}`)) //nolint:errcheck // the client sees it
	}))
	t.Cleanup(srv.Close)
	saw := func() []string {
		mu.Lock()
		defer mu.Unlock()
		var out []string
		for what := range seen {
			out = append(out, what)
		}
		slices.Sort(out)
		clear(seen)
		return out
	}
	all := []string{"sync", "worklode/deploy-order", reviewStatusContext}
	slices.Sort(all)
	cfg := Config{GitHubAppID: "1", GitHubAppPrivateKey: appTestKeyPEM(t), GitHubAPIForTest: srv.URL, EventPoll: 20 * time.Millisecond}
	start := func(ctx context.Context, loops *GitHubLoops) {
		t.Helper()
		cfg.BackgroundCtx, cfg.LoopsForTest = ctx, loops
		if _, _, err := NewServer(e.s.st, cfg); err != nil {
			t.Fatal(err)
		}
	}
	open := func(n int64, sha string) {
		t.Helper()
		e.open(n, sha)
		if _, err := e.s.st.DBForTests().Exec(`DELETE FROM merge_statuses`); err != nil {
			t.Fatal(err)
		}
	}

	open(1, gateSHA("a"))
	bg, stop := context.WithCancel(t.Context())
	defer stop()
	loops := &GitHubLoops{}
	start(bg, loops)
	if loops.MergeStatus == nil || loops.ReviewGate == nil || loops.ReviewSync == nil || loops.LostPushes == nil || loops.ReviewKick == nil {
		t.Fatalf("handed over %+v, want every loop", loops)
	}
	time.Sleep(10 * cfg.EventPoll)
	if got := saw(); len(got) != 0 {
		t.Errorf("the server did %v by itself, and the loops are the test's", got)
	}
	loops.MergeStatus(t.Context())
	loops.ReviewGate(t.Context())
	loops.ReviewSync(t.Context())
	if got := saw(); !slices.Equal(got, all) {
		t.Errorf("the test's passes did %v, want %v", got, all)
	}

	open(2, gateSHA("b"))
	start(nil, nil)
	time.Sleep(10 * cfg.EventPoll)
	if got := saw(); len(got) != 0 {
		t.Errorf("a server without a background context did %v", got)
	}

	start(bg, nil)
	var got []string
	for deadline := time.Now().Add(20 * time.Second); len(got) < len(all) && time.Now().Before(deadline); time.Sleep(cfg.EventPoll) {
		got = append(got, saw()...)
		slices.Sort(got)
		got = slices.Compact(got)
	}
	if !slices.Equal(got, all) {
		t.Errorf("the server's own loops did %v, want %v", got, all)
	}
}
