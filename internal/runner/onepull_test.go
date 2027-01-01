package runner_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/runnertest"
)

// ends are the ways in which a person ends a pull request.
var ends = map[string]func(*runnertest.Hub){
	"closed": func(h *runnertest.Hub) { h.Edit(1, func(p *run.PullRequest) { p.Open = false }) },
	"merged": func(h *runnertest.Hub) { h.MergeAs(1) },
}

// once checks that a person who has ended the one pull request of a task has
// the last word on it: there is no second one, and work that is in neither the
// pull request nor on the default branch is named.
func (n *night) once(t *testing.T, how string, more string) {
	t.Helper()
	a := n.attempt("WL-1")
	ok := a.State == model.AttemptLanded && len(n.hub.Merges()) == 1
	if how == "closed" {
		ok = a.ParkReason == model.ParkClosed && len(n.hub.Merges()) == 0
	}
	if !ok || n.hub.PRs() != 1 || a.PRNumber != 1 {
		t.Errorf("%d pull requests, merged %q, and it came to %s (%s) with #%d, %q\n%s", n.hub.PRs(), n.hub.Merges(), a.State, a.ParkReason, a.PRNumber, a.Note, n.story())
	}
	if name := runner.SavedPrefix + a.Branch; more != "" && (n.remote.Files(name)[more] == "" || !strings.Contains(a.Note+a.SavedAt, name)) {
		t.Errorf("nobody is told of %s: %q, kept at %q\n%s", more, a.Note, a.SavedAt, n.story())
	}
	if err := n.clean(); err != nil {
		t.Error(err)
	}
}

// TestEndedWhileTheRunPublishes has a person end the pull request between the
// runner's last look at it and each step of the push that follows.
func TestEndedWhileTheRunPublishes(t *testing.T) {
	for how, end := range ends {
		for _, call := range []string{"github.Yes", "repo.Push", "github.OpenPullRequest"} {
			for _, queue := range []bool{false, true} {
				for _, deletes := range []bool{false, true} {
					n := repaired(t, "more.txt", queue, nil)
					n.hub.Deletes = deletes
					armed, over := false, false
					n.calls.Fault = func(_ int, name string) runnertest.Fault {
						as := n.server.Record().Attempts
						armed = armed || len(as) > 0 && len(as[0].Agents) == 2 && as[0].Agents[1].EndedAt != nil
						if armed && !over && name == call {
							over = true
							end(n.hub)
						}
						return runnertest.None
					}
					n.play()
					more := "more.txt"
					if call == "github.OpenPullRequest" {
						more = "" // it was ended with that in it
						if _, l := n.hub.Look(); how == "merged" && (len(l) != 1 || n.remote.At(l[0].HeadSHA)["more.txt"] == "") {
							t.Errorf("it merged without the repair: %+v", l)
						}
					}
					if n.once(t, how, more); t.Failed() {
						t.Fatalf("%s right before %s, queue %t, its branch is deleted: %t", how, call, queue, deletes)
					}
				}
			}
		}
	}
}

// TestEndedWhileTheRunnerIsAway kills the runner before the server knows of the
// pull request that it has just opened.
func TestEndedWhileTheRunnerIsAway(t *testing.T) {
	for how, end := range ends {
		for _, file := range []string{"a.txt", "secret/a.txt"} {
			for _, deletes := range []bool{false, true} {
				for _, call := range []string{"repo.Push", "github.OpenPullRequest", "server.UpdateAttempt"} {
					n := one(t, nil, func(spec runner.Spec) runnertest.Script {
						s := good(spec)
						s.Last = func(dir string) {
							runnertest.Write(dir, file, "a")
							runnertest.CommitAll(dir, "Do it")
						}
						return s
					})
					n.hub.Deletes = deletes
					pushed, done := false, false
					n.calls.Fault = func(_ int, name string) runnertest.Fault {
						if pushed = pushed || name == "repo.Push"; pushed && !done && name == call {
							done = true
							return runnertest.Kill
						}
						return runnertest.None
					}
					n.start()
					for killed := false; !killed; {
						_, killed, _ = n.pass()
						_ = n.clock.Sleep(t.Context(), n.cfg.Interval)
					}
					if call == "repo.Push" {
						// A person opens it from the branch, and ends that.
						if _, err := n.hub.OpenPullRequest(t.Context(), runnertest.Branch("WL-1"), "Do it", "", runner.Own{}); err != nil {
							t.Fatal(err)
						}
					}
					_ = n.clock.Sleep(t.Context(), 15*time.Minute)
					end(n.hub)
					_ = n.clock.Sleep(t.Context(), 10*time.Minute)
					n.play()
					if n.once(t, how, ""); t.Failed() {
						t.Fatalf("%s after %s, with %s, its branch is deleted: %t", how, call, file, deletes)
					}
				}
			}
		}
	}
}

// TestEndedBeforeTheRunOpensIt has a person open the pull request from the
// branch that the run has pushed, and end it, before the run opens one.
func TestEndedBeforeTheRunOpensIt(t *testing.T) {
	for how, end := range ends {
		n, over := one(t, nil, good), false
		n.calls.Fault = func(_ int, name string) runnertest.Fault {
			if name == "github.OpenPullRequest" && !over {
				over = true
				if _, err := n.hub.OpenPullRequest(t.Context(), runnertest.Branch("WL-1"), "Do it", "", runner.Own{}); err != nil {
					t.Error(err)
				}
				end(n.hub)
			}
			return runnertest.None
		}
		n.play()
		n.once(t, how, "")
	}
}

// TestNewStartAfterAClosedPullRequest: a person who puts a task back wants
// another pull request.
func TestNewStartAfterAClosedPullRequest(t *testing.T) {
	n := one(t, nil, good)
	branch := runnertest.Branch("WL-1")
	n.remote.PushAs(branch, runnertest.Commit{Msg: "Do WL-1", Files: map[string]string{"old.txt": "a"}})
	if _, err := n.hub.OpenPullRequest(t.Context(), branch, "Do it", "", runner.Own{}); err != nil {
		t.Fatal(err)
	}
	ends["closed"](n.hub)
	_ = n.clock.Sleep(t.Context(), time.Hour)
	n.play()
	if a := n.attempt("WL-1"); a.State != model.AttemptLanded || a.PRNumber != 2 {
		t.Errorf("it came to %s with #%d, %q\n%s", a.State, a.PRNumber, a.Note, n.story())
	}
}

// TestMergedAtAnOlderCommit has GitHub merge what it showed while the runner's
// push was on its way.
func TestMergedAtAnOlderCommit(t *testing.T) {
	for _, deletes := range []bool{false, true} {
		n := repaired(t, "more.txt", false, nil)
		n.hub.Deletes = deletes
		branch, pushes, first, over := runnertest.Branch("WL-1"), 0, "", false
		n.calls.Fault = func(_ int, name string) runnertest.Fault {
			switch {
			case name == "repo.Push":
				if pushes++; pushes == 2 {
					first = n.remote.Head(branch)
				}
			case name == "server.UpdateAttempt" && first != "" && !over:
				over = true
				n.hub.Edit(1, func(p *run.PullRequest) { p.HeadSHA = first })
				n.hub.MergeAs(1)
			}
			return runnertest.None
		}
		n.play()
		if n.once(t, "merged", "more.txt"); n.attempt("WL-1").HeadSHA != first {
			t.Errorf("the server has it at %s, and it merged at %s", n.attempt("WL-1").HeadSHA, first)
		}
	}
}

// TestMergedAtAnOlderCommitAndALostMachine is that, and the machine that knew of
// the later work is lost with it.
func TestMergedAtAnOlderCommitAndALostMachine(t *testing.T) {
	for _, call := range []string{"repo.Push", "github.Yes", "server.UpdateAttempt"} {
		n := repaired(t, "more.txt", false, nil)
		branch, pushes, over := runnertest.Branch("WL-1"), 0, false
		n.calls.Fault = func(_ int, name string) runnertest.Fault {
			if name == "repo.Push" {
				if pushes++; pushes == 2 {
					n.hub.MergeAs(1)
				}
			}
			if pushes == 2 && !over && name == call {
				over = true
				return runnertest.Kill
			}
			return runnertest.None
		}
		n.start()
		for killed := false; !killed; {
			var done bool
			if done, killed, _ = n.pass(); done {
				t.Fatalf("it never came to %s\n%s", call, n.story())
			}
			_ = n.clock.Sleep(t.Context(), n.cfg.Interval)
		}
		n.gone()
		n.play()
		a := n.attempt("WL-1")
		if n.remote.Files(branch)["more.txt"] == "" {
			t.Fatalf("killed after %s: the later work is not on GitHub, and nothing is tested", call)
		}
		if a.State != model.AttemptLanded || n.hub.PRs() != 1 || !strings.Contains(a.Note, "Work that did not land is in "+branch) || !strings.Contains(a.SavedAt, "branch "+branch) {
			t.Errorf("killed after %s: it came to %s, %q, kept at %q\n%s", call, a.State, a.Note, a.SavedAt, n.story())
		}
	}
}

// TestMergedWhileAnAgentHadDoneNothing: somebody pushes and merges, and the agent that
// was at it had added nothing yet. Nobody has to look for more on the lost machine.
func TestMergedWhileAnAgentHadDoneNothing(t *testing.T) {
	n := leftBefore(t, "it adds a migration", commits)
	n.hub.Say(1, "ann", "rename a.txt", true)
	n.until(func() bool { return len(n.startedFor("WL-7")) == 1 })
	n.minutes(2)
	n.remote.PushAs(runnertest.Branch("WL-7"), runnertest.Commit{Msg: "Mine", Files: map[string]string{"mine.txt": "mine"}})
	n.hub.Look() // GitHub shows it
	n.hub.MergeAs(1)
	n.until(func() bool { return n.said("WL-7: merged as") })
	n.gone()
	n.play()
	if a := n.attempt("WL-7"); a.State != model.AttemptLanded || strings.Contains(a.Note, "the machine that ran it") {
		t.Errorf("it says %q\n%s", a.Note, n.story())
	}
}

// TestMergedWithoutTheRepairOfALostMachine has a person merge what the run
// pushed before, while the repair is on one machine only, and loses that. It
// may have told the server of the merge before.
func TestMergedWithoutTheRepairOfALostMachine(t *testing.T) {
	for _, tells := range []bool{false, true} {
		n := repaired(t, "more.txt", false, nil)
		kills := 0
		n.calls.Fault = func(_ int, name string) runnertest.Fault {
			as := n.server.Record().Attempts
			switch {
			case kills == 0 && len(as) > 0 && len(as[0].Agents) == 2 && as[0].Agents[1].Outcome == model.AgentDone,
				kills == 1 && tells && as[0].State == model.AttemptMerged:
				kills++
				return runnertest.Kill
			}
			return runnertest.None
		}
		n.start()
		killed := func() {
			for killed := false; !killed; {
				_, killed, _ = n.pass()
				_ = n.clock.Sleep(t.Context(), n.cfg.Interval)
			}
		}
		killed()
		n.hub.MergeAs(1)
		if tells {
			n.start()
			killed()
		}
		n.gone()
		n.play()
		a := n.attempt("WL-1")
		says := "is in it: if not, look at the machine that ran it"
		if tells {
			says = "the rest is on the machine that ran it"
		}
		if a.State != model.AttemptLanded || !strings.Contains(a.Note, says) || !strings.HasPrefix(n.server.Record().EndNote, "WL-1: #1 has merged, and ") {
			t.Errorf("the server knows of the merge: %t: %s, %q, and the run ends with %q\n%s", tells, a.State, a.Note, n.server.Record().EndNote, n.story())
		}
	}
}

// TestLostDuringTheDeploy loses the machine after a merge that the run asked for
// itself, or that has all that its agent did. Nobody has to look for more.
func TestLostDuringTheDeploy(t *testing.T) {
	for what, queue := range map[string]bool{"the run merges it": false, "the run queues it": true, "a person merges it before a rebase": false} {
		n, over := repaired(t, "more.txt", queue, nil), false
		person := what == "a person merges it before a rebase"
		if person {
			n.hub.UpToDate, n.hub.Checks = true, nil
		}
		n.calls.Fault = func(_ int, name string) runnertest.Fault {
			switch {
			case !person:
			case name == "github.OpenPullRequest" && n.calls.Count(name) == 1:
				n.remote.Land(runnertest.Commit{Msg: "Theirs", Files: map[string]string{"theirs.txt": "a"}})
			case name == "repo.Push" && n.calls.Count(name) == 2:
				ends["merged"](n.hub)
			}
			if as := n.server.Record().Attempts; !over && len(as) > 0 && as[0].State == model.AttemptMerged {
				over = true
				return runnertest.Kill
			}
			return runnertest.None
		}
		n.start()
		for killed := false; !killed; {
			_, killed, _ = n.pass()
			_ = n.clock.Sleep(t.Context(), n.cfg.Interval)
		}
		n.gone()
		n.play()
		if a := n.attempt("WL-1"); a.State != model.AttemptLanded || a.Note != "" || strings.Contains(n.server.Record().EndNote, "WL-1") {
			t.Errorf("%s: %s, %q, and the run ends with %q\n%s", what, a.State, a.Note, n.server.Record().EndNote, n.story())
		}
	}
}

// TestOpenedOnALostMachine loses the machine after it opened the pull request
// and before the server heard of that.
func TestOpenedOnALostMachine(t *testing.T) {
	for what, end := range map[string]func(*runnertest.Hub){"left open": nil, "closed": ends["closed"], "merged": ends["merged"]} {
		for _, old := range []bool{false, true} { // whether the branch had one before this attempt
			n, over := one(t, nil, good), false
			branch, number := runnertest.Branch("WL-1"), int64(1)
			if old {
				number = 2
				n.remote.PushAs(branch, runnertest.Commit{Msg: "Do WL-1", Files: map[string]string{"old.txt": "a"}})
				if _, err := n.hub.OpenPullRequest(t.Context(), branch, "Do it", "", runner.Own{}); err != nil {
					t.Fatal(err)
				}
				ends["closed"](n.hub)
				_ = n.clock.Sleep(t.Context(), time.Hour)
			}
			n.calls.Fault = func(_ int, name string) runnertest.Fault {
				if name == "github.OpenPullRequest" && !over {
					over = true
					return runnertest.Kill
				}
				return runnertest.None
			}
			n.start()
			for killed := false; !killed; {
				_, killed, _ = n.pass()
				_ = n.clock.Sleep(t.Context(), n.cfg.Interval)
			}
			n.gone()
			if end != nil {
				if number == 2 {
					end = func(h *runnertest.Hub) {
						if what == "merged" {
							h.MergeAs(2)
						} else {
							h.Edit(2, func(p *run.PullRequest) { p.Open = false })
						}
					}
				}
				end(n.hub)
			}
			n.play()
			a := n.attempt("WL-1")
			ok := a.ParkReason == model.ParkUnsaved && strings.Contains(a.Note, fmt.Sprintf("ull request #%d", number))
			switch what {
			case "closed":
				ok = a.ParkReason == model.ParkClosed
			case "merged":
				ok = a.State == model.AttemptLanded && !strings.Contains(a.Note, "obody here knows")
			}
			if !ok || a.PRNumber != number || n.hub.PRs() != int(number) {
				t.Errorf("%s, an old one: %t: %s (%s) with #%d of %d, %q\n%s", what, old, a.State, a.ParkReason, a.PRNumber, n.hub.PRs(), a.Note, n.story())
			}
		}
	}
}

// TestPointedElsewhere has a person point the pull request at another branch,
// also right before the merge that the rules have allowed.
func TestPointedElsewhere(t *testing.T) {
	for _, call := range []string{"github.OpenPullRequest", "github.Merge"} {
		for _, queue := range []bool{false, true} {
			n := one(t, nil, good)
			n.hub.Queue = queue
			n.calls.Fault = func(_ int, name string) runnertest.Fault {
				if n.hub.PRs() > 0 && (name == call || call == "github.OpenPullRequest") {
					n.hub.Edit(1, func(p *run.PullRequest) { p.OtherBase = "release-1" })
				}
				return runnertest.None
			}
			n.play()
			if a := n.attempt("WL-1"); a.ParkReason != model.ParkTaken || !strings.Contains(a.Note, "release-1") || len(n.hub.Merges()) > 0 {
				t.Errorf("before %s, queue %t: %s (%s), %q, merged %q\n%s", call, queue, a.State, a.ParkReason, a.Note, n.hub.Merges(), n.story())
			}
		}
	}
}
