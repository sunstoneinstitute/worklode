package api

import (
	"log/slog"
	"slices"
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

	deployed := func(state string) {
		t.Helper()
		n.deliver("deployment_status", "created", map[string]any{"deployment": map[string]any{"environment": "dev", "sha": gateSHA("e")},
			"deployment_status": map[string]any{"state": state, "created_at": n.now}})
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
