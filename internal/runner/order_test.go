package runner_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/runnertest"
)

// TestEdgeRightBeforeTheMerge adds a deployDependsOn edge before every call the
// runner makes once its checks have passed. After it has read the run again it
// may not merge, whatever it meant to do; and the wait costs the task nothing.
func TestEdgeRightBeforeTheMerge(t *testing.T) {
	for _, queue := range []bool{false, true} {
		for at := 1; ; at++ {
			held, over := 0, false
			t.Run(fmt.Sprintf("queue %t, call %d", queue, at), func(t *testing.T) {
				n := one(t, nil, good)
				n.hub.Queue = queue
				n.until(func() bool { return n.attempt("WL-1").PRNumber != 0 })
				n.minutes(6)
				calls, read, merged := 0, false, false
				end := n.clock.Now().Add(90 * time.Minute)
				n.calls.Fault = func(_ int, name string) runnertest.Fault {
					if calls++; calls == at {
						n.server.Hold("WL-1", "WL-9")
						held, over = at, merged
						end = n.clock.Now().Add(5 * time.Minute) // before the run gives up on it
					}
					switch {
					case held == 0:
						merged = merged || name == "github.Merge"
					case name == "server.Run":
						read = true
					case name == "github.Merge" && read:
						t.Errorf("it asked for the merge although the run said that it waits")
					case name == "github.Merge":
						merged = true
					}
					return runnertest.None
				}
				for n.clock.Now().Before(end) && n.attempt("WL-1").EndedAt == nil {
					if err := n.goOn(1000, func() bool { return true }); err != nil {
						t.Fatal(err)
					}
					_ = n.clock.Sleep(t.Context(), n.cfg.Interval)
				}
				if held > 0 && read && !merged && len(n.hub.Merges()) > 0 {
					t.Errorf("it did not wait:\n%s", n.story())
				}
				n.server.Hold("WL-1")
				n.calls.Fault = nil
				n.play2()
				if a := n.attempt("WL-1"); a.State != model.AttemptLanded || a.Reruns+a.Repairs+a.Restarts != 0 {
					t.Errorf("it came to\n%s", n.story())
				}
				if n.said("Trouble") {
					t.Errorf("it calls the wait trouble:\n%s", n.story())
				}
				if p := n.calls.Problems(); len(p) > 0 {
					t.Error(p)
				}
			})
			if held == 0 || over {
				if at < 10 {
					t.Fatalf("only %d calls", at)
				}
				break
			}
		}
	}
}

// TestServerSaysNothingOfTheOrder merges nothing for a server that does not
// know the edges.
func TestServerSaysNothingOfTheOrder(t *testing.T) {
	n := one(t, nil, good)
	n.until(func() bool { return n.attempt("WL-1").PRNumber != 0 })
	n.server.Change(func(r *model.Run) { r.Attempts[0].MergeOrder = nil })
	n.play2()
	if slices.Contains(n.calls.Names(), "github.Merge") || len(n.hub.Merges()) > 0 || n.attempt("WL-1").ParkReason != model.ParkWaits {
		t.Errorf("it came to\n%s", n.story())
	}
}

// TestDeployNobodyMaySee says so, and does not call the deploy failed or still
// under way.
func TestDeployNobodyMaySee(t *testing.T) {
	n := one(t, nil, good)
	n.hub.NoDeploys = errors.New("403 Resource not accessible by integration")
	var saw []run.DeployState
	decide := n.cfg.Decide
	n.cfg.Decide = func(f run.Facts) []run.Action {
		for _, a := range f.Attempts {
			if a.State == model.AttemptMerged && !slices.Contains(saw, a.Deploy) {
				saw = append(saw, a.Deploy)
				if !strings.Contains(a.DeployHiddenWhy, "403") {
					t.Errorf("the rules do not hear why: %q", a.DeployHiddenWhy)
				}
			}
		}
		return decide(f)
	}
	n.until(func() bool { return n.attempt("WL-1").State == model.AttemptMerged })
	n.minutes(10)
	if len(saw) != 1 || saw[0] != run.DeployHidden {
		t.Errorf("the rules saw %v", saw)
	}
}

// TestFinishedChangeSomebodyWantsChanged is not merged past what a person
// wrote after the run that finished it.
func TestFinishedChangeSomebodyWantsChanged(t *testing.T) {
	for what, change := range map[string]func(n *night){
		"a comment":               func(n *night) { n.hub.Say(1, "ann", "wait, a.txt is wrong", false) },
		"a comment, much later":   func(n *night) { n.minutes(3); n.hub.Say(1, "ann", "wait, a.txt is wrong", false) },
		"by somebody who may not": func(n *night) { n.hub.Readers = []string{"eve"}; n.hub.Say(1, "eve", "no", false) },
	} {
		t.Run(what, func(t *testing.T) {
			n := finishedBefore(t)
			change(n)
			n.play()
			a, want := n.attempt("WL-7"), model.ParkReview
			if n.hub.Readers != nil {
				want = ""
			}
			if a.ParkReason != want || want != "" && (!strings.Contains(a.Note, "ann wrote on its pull request") || slices.ContainsFunc(n.hub.Merges(), func(m string) bool { return strings.HasPrefix(m, "#1") })) {
				t.Errorf("it came to\n%s\n%q", n.story(), a.Note)
			}
		})
	}
}

// finishedBefore is a night that begins with a change an earlier run finished.
func finishedBefore(t *testing.T) *night {
	n := one(t, nil, good)
	n.cfg.Review = func(d run.Diff) string {
		if len(d.Files) != 1 || d.Files[0].Path != "a.txt" {
			return "this is not the change"
		}
		return ""
	}
	branch := runnertest.Branch("WL-7")
	n.remote.PushAs(branch, runnertest.Commit{Msg: "Do WL-7", Files: map[string]string{"a.txt": "a"}})
	if _, err := n.hub.OpenPullRequest(t.Context(), branch, "Do WL-7", "", runner.Own{}); err != nil {
		t.Fatal(err)
	}
	n.hub.SetDraftAs(1, false)
	n.server.Finished = []model.RunPullRequest{{Task: "WL-7", Repo: "o/r", Number: 1, Branch: branch, HeadSHA: n.remote.Head(branch), Since: n.clock.Now().Add(-time.Hour)}}
	return n
}

// TestFinishedChangeIsTakenUp lands a change that an earlier run finished, with
// no agent and no doubt that nobody had. It looks at the change again, on
// whichever machine it is, and however often the runner dies.
func TestFinishedChangeIsTakenUp(t *testing.T) {
	calls := 0
	for at := 0; at <= calls; at++ {
		n := finishedBefore(t)
		if at > 0 {
			n.calls.Fault = func(k int, _ string) runnertest.Fault {
				if k == at {
					return runnertest.Kill
				}
				return runnertest.None
			}
		}
		n.play()
		if a := n.attempt("WL-7"); a.State != model.AttemptLanded || len(a.Agents) != 0 {
			t.Fatalf("killed at call %d, it came to\n%s", at, n.story())
		}
		if at == 0 {
			calls = min(len(n.calls.Names()), 60)
		}
		if err := n.clean(); err != nil {
			t.Error(err)
		}
	}
}

// TestFinishedChangeOfAPerson leaves a finished change alone that somebody has
// pushed to, or closed.
func TestFinishedChangeOfAPerson(t *testing.T) {
	for what, change := range map[string]func(n *night){
		"pushed": func(n *night) {
			n.remote.PushAs(runnertest.Branch("WL-7"), runnertest.Commit{Msg: "Mine", Files: map[string]string{"b.txt": "b"}})
		},
		"closed": func(n *night) { n.hub.Edit(1, func(p *run.PullRequest) { p.Open = false }) },
	} {
		t.Run(what, func(t *testing.T) {
			n := finishedBefore(t)
			change(n)
			n.play()
			a := n.attempt("WL-7")
			if a.State != model.AttemptParked || a.ParkReason != model.ParkTaken && a.ParkReason != model.ParkClosed || slices.ContainsFunc(n.hub.Merges(), func(m string) bool { return strings.HasPrefix(m, "#1") }) {
				t.Errorf("it came to\n%s", n.story())
			}
		})
	}
}
