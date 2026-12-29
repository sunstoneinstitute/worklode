package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/sunstoneinstitute/worklode/internal/githubauth"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// TestMergeStatusPoster drives passes against a GitHub that refuses one commit
// and then fails altogether: each due status is posted once, a refused commit
// does not hold back its repo, an outage costs one call per wait, and every
// post is counted by outcome (WL-REQ-1901, WL-REQ-32).
func TestMergeStatusPoster(t *testing.T) {
	t.Parallel()
	down := false
	var calls []string
	posted := map[string]githubauth.CommitStatus{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sha := path.Base(r.URL.Path)
		switch {
		case r.URL.Path == "/repos/acme/widgets/installation":
			json.NewEncoder(w).Encode(map[string]any{"id": 7})
		case r.URL.Path == "/app/installations/7/access_tokens":
			json.NewEncoder(w).Encode(map[string]any{"token": "ghs_test"})
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/statuses/"):
			calls = append(calls, sha)
			switch {
			case down:
				w.WriteHeader(http.StatusBadGateway)
			case sha == "gone":
				w.WriteHeader(http.StatusUnprocessableEntity)
			default:
				var st githubauth.CommitStatus
				json.NewDecoder(r.Body).Decode(&st)
				posted[sha] = st
				w.WriteHeader(http.StatusCreated)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	st := store.OpenTestStore(t)
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	st.SetNowFunc(func() time.Time { return now })
	reg := prometheus.NewRegistry()
	s := &server{st: st, log: slog.Default(), appAuth: &githubauth.AppAuth{AppID: "1", Key: appTestKey(), BaseURL: srv.URL}}
	s.initMetrics(reg)
	if err := st.CreateProject(t.Context(), "proj", "Proj", "PR"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddRepo(t.Context(), "proj", "acme/widgets"); err != nil {
		t.Fatal(err)
	}
	var taskID string
	if _, _, err := st.RecordEvent(t.Context(), "cli", "merge-status-task", "task.create", nil, func(tx *sql.Tx, eventID int64) error {
		task, err := store.CreateTask(tx, now, store.TaskInput{ProjectID: "proj", Title: "T", Priority: "medium", Kind: "chore"}, eventID)
		if err != nil {
			return err
		}
		taskID = task.ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	open := func(number int64, sha string) {
		t.Helper()
		if err := st.Tx(t.Context(), func(tx *sql.Tx) error {
			_, _, err := store.UpsertPR(tx, store.PullRequest{Repo: "acme/widgets", Number: number, State: "open",
				HeadRef: taskID + "-x", HeadSHA: sha, UpdatedAt: now}, "")
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	p := &mergeStatusPoster{s: s, retries: map[string]mergeStatusRetry{}}
	pass := func(when string, want ...string) {
		t.Helper()
		calls = nil
		p.post(context.Background())
		if fmt.Sprint(calls) != fmt.Sprint(want) {
			t.Errorf("%s: posted to %v, want %v", when, calls, want)
		}
	}

	open(1, "gone")
	open(2, "head")
	pass("first", "gone", "head")
	if got := posted["head"]; got.State != "success" || got.Context != "worklode/deploy-order" {
		t.Errorf("status = %+v, want success", got)
	}
	pass("at once again")
	now = now.Add(mergeStatusEvery)
	pass("after the first wait", "gone")
	now = now.Add(mergeStatusEvery)
	pass("inside the second wait")

	down = true
	open(1, "new-1")
	open(2, "new-2")
	pass("outage", "new-1")
	pass("waiting out the outage")
	down = false
	now = now.Add(mergeStatusEvery)
	pass("back", "new-1", "new-2")

	for outcome, want := range map[string]float64{"success": 3, "pending": 0, "error": 3} {
		if got := testutil.ToFloat64(s.mergeStatusPosts.WithLabelValues(outcome)); got != want {
			t.Errorf("worklode_merge_status_posts_total{outcome=%q} = %v, want %v", outcome, got, want)
		}
	}
}

// TestMergeStatusLostResponse: GitHub takes a success and the answer is lost.
// When the merge is held again before the next try, the pending status is
// posted, although it equals the last one confirmed (WL-REQ-1901).
func TestMergeStatusLostResponse(t *testing.T) {
	t.Parallel()
	// Atomic: a lost answer does not order the handler before the test.
	var lose atomic.Bool
	var shown atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/installation"):
			json.NewEncoder(w).Encode(map[string]any{"id": 7})
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			json.NewEncoder(w).Encode(map[string]any{"token": "ghs_test"})
		default:
			var st githubauth.CommitStatus
			json.NewDecoder(r.Body).Decode(&st)
			shown.Store(st.State)
			if lose.Load() {
				panic(http.ErrAbortHandler)
			}
			w.WriteHeader(http.StatusCreated)
		}
	}))
	t.Cleanup(srv.Close)

	st := store.OpenTestStore(t)
	now := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	st.SetNowFunc(func() time.Time { return now })
	if err := st.CreateProject(t.Context(), "proj", "Proj", "PR"); err != nil {
		t.Fatal(err)
	}
	if err := st.AddRepo(t.Context(), "proj", "acme/widgets"); err != nil {
		t.Fatal(err)
	}
	var pre string
	if _, _, err := st.RecordEvent(t.Context(), "cli", "lost-response", "task.create", nil, func(tx *sql.Tx, eventID int64) error {
		var ids []string
		for range 2 {
			task, err := store.CreateTask(tx, now, store.TaskInput{ProjectID: "proj", Title: "T", Priority: "medium", Kind: "chore"}, eventID)
			if err != nil {
				return err
			}
			ids = append(ids, task.ID)
		}
		pre = ids[1]
		if _, err := tx.Exec(`INSERT INTO task_edges (from_task, to_task, type, source, created_at)
			VALUES ($1, $2, 'deployDependsOn', 'manual', $3)`, ids[0], pre, now); err != nil {
			return err
		}
		_, _, err := store.UpsertPR(tx, store.PullRequest{Repo: "acme/widgets", Number: 1, State: "open", HeadRef: ids[0] + "-x", HeadSHA: "head"}, "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	state := func(s string) {
		t.Helper()
		if err := st.Tx(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE tasks SET state = $1 WHERE id = $2`, s, pre)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	s := &server{st: st, log: slog.Default(), appAuth: &githubauth.AppAuth{AppID: "1", Key: appTestKey(), BaseURL: srv.URL}}
	p := &mergeStatusPoster{s: s, retries: map[string]mergeStatusRetry{}}
	pass := func(when, want string) {
		t.Helper()
		p.post(context.Background())
		if got := shown.Load(); got != want {
			t.Errorf("%s: GitHub shows %q, want %q", when, got, want)
		}
	}

	pass("held", "pending")
	state("abandoned")
	unlock, ok, err := st.LockMergeStatuses(t.Context())
	if err != nil || !ok {
		t.Fatalf("lock = %v, %v", ok, err)
	}
	pass("another server is posting", "pending")
	unlock()
	lose.Store(true)
	pass("released, answer lost", "success")
	lose.Store(false)
	state("ready")
	now = now.Add(mergeStatusEvery)
	pass("held again", "pending")
}

func TestCommitStatusDescription(t *testing.T) {
	t.Parallel()
	got := commitStatus(store.MergeStatus{WaitsFor: "WL-1, WL-2"})
	if got.State != "pending" || got.Description != "Waits for WL-1, WL-2" {
		t.Errorf("status = %+v", got)
	}
	got = commitStatus(store.MergeStatus{WaitsFor: strings.Repeat("WL-1234, ", 40)})
	if len(got.Description) != 140 {
		t.Errorf("description is %d characters, want 140", len(got.Description))
	}
}
