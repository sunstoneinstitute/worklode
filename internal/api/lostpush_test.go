package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/hooks"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestLandedWhileAway: the gate's loop lands a change, and every delivery about it is
// lost. Once the search for lost deliveries has brought the merge, the push is taken
// as lost after a while. A deployment that failed is in the report and the brief until
// the next one.
func TestLandedWhileAway(t *testing.T) {
	n := newGateNight(t)
	n.stop()
	n.pass("the run is over", "PUT merge")
	state := func(when, want string) {
		t.Helper()
		task, err := n.s.st.GetTask(t.Context(), n.task)
		n.must(err)
		if task.State != want {
			t.Errorf("%s: the task is %s, want %s", when, task.State, want)
		}
	}
	before, err := n.s.st.GetTask(t.Context(), n.task)
	n.must(err)
	merged := n.now
	n.now = n.now.Add(10 * time.Minute)
	n.must(hooks.Observe(t.Context(), n.s.st, slog.Default(), nil, "sync", gateLoopRepo, "pull_request", "closed", map[string]any{
		"number": 1, "state": "closed", "merged": true, "merged_at": merged, "updated_at": merged, "merge_commit_sha": gateSHA("e"),
		"head": map[string]any{"ref": "side", "sha": gateSHA("a")},
		"base": map[string]any{"ref": "main", "repo": map[string]any{"default_branch": "main"}}}))
	n.s.takeLostPushes(t.Context())
	state("the merge is known since now", before.State)
	n.now = n.now.Add(5 * time.Minute)
	n.s.takeLostPushes(t.Context())
	state("no push came", "merged")

	handler := hooks.NewGitHubHandler(n.s.st, "secret", slog.Default(), nil, nil, nil, nil)
	deployed := func(state string) {
		t.Helper()
		body := fmt.Sprintf(`{"action": "created", "repository": {"full_name": %q}, "deployment": {"environment": "dev", "sha": %q},
			"deployment_status": {"state": %q, "created_at": %q}}`, gateLoopRepo, gateSHA("e"), state, n.now.Format(time.RFC3339))
		mac := hmac.New(sha256.New, []byte("secret"))
		mac.Write([]byte(body))
		r := httptest.NewRequest("POST", "/hooks/github", strings.NewReader(body))
		r.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		r.Header.Set("X-GitHub-Event", "deployment_status")
		r.Header.Set("X-GitHub-Delivery", state)
		w := httptest.NewRecorder()
		if handler.ServeHTTP(w, r); w.Code != http.StatusOK {
			t.Fatalf("deployment %s = %d %s", state, w.Code, w.Body.String())
		}
	}
	tells := func(when string, failed ...string) {
		t.Helper()
		rep, err := n.s.st.RunReport(t.Context(), n.run.ID-1) // the run that built it
		n.must(err)
		items := append(rep.NeedsYou, rep.Landed...)
		if len(items) != 1 || len(rep.NeedsYou) != len(failed) || !slices.Equal(items[0].DeployFailed, failed) || len(failed) > 0 && items[0].Reason != model.ParkDeploy {
			t.Errorf("%s: the report needs you for %+v and has landed %+v", when, rep.NeedsYou, rep.Landed)
		}
		all, err := n.s.st.FailedDeploys(t.Context())
		n.must(err)
		brief := assembleMorningBrief(morningBriefInputs{Order: []string{"proj"}, FailedDeploys: all})
		if (brief != nil) != (len(failed) > 0) || brief != nil && brief.Groups[0].NeedsYou[0].Text != n.task+" merged, its deploy to "+failed[0]+" failed" {
			t.Errorf("%s: the brief says %+v", when, brief)
		}
	}
	tells("merged")
	deployed("failure")
	tells("not deployed", "dev")
	state("not deployed", "merged")
	// It holds back no other change.
	n.open(2, gateSHA("b"))
	n.pass("another change", "b pending")
	n.decide(2, "approved")
	n.pass("the other is approved", "b success", "PUT merge")
	n.now = n.now.Add(time.Minute)
	deployed("success")
	tells("deployed")
	state("deployed", "deployed_dev")
}
