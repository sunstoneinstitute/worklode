package runner_test

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/runnertest"
)

// repaired plays a task whose first check fails, and whose repair adds file.
// Somebody says yes to the pull request while the repair goes on.
func repaired(t *testing.T, file string, queue bool, yes func(*runnertest.Hub)) *night {
	n := one(t, nil, func(spec runner.Spec) runnertest.Script {
		s := good(spec)
		if spec.Agent.Purpose == model.AgentRepair {
			s.Last = func(dir string) {
				runnertest.Write(dir, file, "more")
				runnertest.CommitAll(dir, "Mend "+spec.Task)
			}
		}
		return s
	})
	n.hub.Queue = queue
	n.hub.Checks = func(h runnertest.Head) run.Check {
		if h.Nth == 1 {
			return run.Check{Conclusion: "failure", Log: "--- FAIL: TestIt"}
		}
		return run.Check{}
	}
	said := false
	n.calls.Fault = func(int, string) runnertest.Fault {
		if !said && yes != nil && n.hub.PRs() > 0 && len(n.server.Record().Attempts[0].Agents) > 1 {
			said = true
			yes(n.hub)
		}
		return runnertest.None
	}
	return n
}

// TestNothingUnseenMergesOnAYes keeps a repair that a person has to look at off
// a pull request that a person has said yes to.
func TestNothingUnseenMergesOnAYes(t *testing.T) {
	copied := runner.SavedPrefix + runnertest.Branch("WL-1")
	for what, tc := range map[string]struct {
		yes  func(*runnertest.Hub)
		says string
	}{
		"an order to merge": {func(h *runnertest.Hub) { h.Arm(1, "alice") }, "alice told GitHub to merge #1"},
		"an approval":       {func(h *runnertest.Hub) { h.Approve(1, "alice") }, "alice approved #1"},
	} {
		for _, queue := range []bool{false, true} {
			t.Run(what, func(t *testing.T) {
				n := repaired(t, "secret/more.txt", queue, tc.yes)
				n.play()
				a := n.attempt("WL-1")
				want := tc.says + ", and what the run did since needs a person: it changes secret/more.txt. It is in branch " + copied +
					", and not on #1. Push it to " + runnertest.Branch("WL-1") + " if you agree."
				if a.State != model.AttemptParked || a.ParkReason != model.ParkReview || a.Note != want || !strings.Contains(a.SavedAt, copied) {
					t.Errorf("it came to %s (%s), kept at %q:\n%s\n%s", a.State, a.ParkReason, a.SavedAt, a.Note, n.story())
				}
				if len(n.hub.Merges()) > 0 || n.remote.Files(runnertest.Branch("WL-1"))["secret/more.txt"] != "" {
					t.Errorf("the repair is on the pull request, and merged are %q", n.hub.Merges())
				}
				if n.remote.Files(copied)["secret/more.txt"] == "" {
					t.Error("the repair is not in the copy")
				}
				if err := n.clean(); err != nil {
					t.Error(err)
				}
			})
		}
	}
}

// TestUnseenChangeAndADeadRunner kills the runner at every call around that.
func TestUnseenChangeAndADeadRunner(t *testing.T) {
	arm := func(h *runnertest.Hub) { h.Arm(1, "alice") }
	whole := repaired(t, "secret/more.txt", true, arm)
	whole.play()
	names := whole.calls.Names()
	asked := slices.Index(names, "github.Yes")
	if asked < 0 {
		t.Fatal("nobody asked")
	}
	for at := asked - 5; at < len(names); at++ {
		for _, fault := range []runnertest.Fault{runnertest.Kill, runnertest.Fail} {
			n := repaired(t, "secret/more.txt", true, arm)
			before := n.calls.Fault
			n.calls.Fault = func(k int, name string) runnertest.Fault {
				before(k, name)
				if k == at {
					return fault
				}
				return runnertest.None
			}
			n.play()
			if a := n.attempt("WL-1"); a.ParkReason != model.ParkReview || len(n.hub.Merges()) > 0 || !strings.Contains(a.Note, "alice told GitHub") {
				t.Fatalf("fault %d at call %d (%s): %s, %q, merged %q\n%s", fault, at, names[at-1], a.State, a.Note, n.hub.Merges(), n.story())
			}
		}
	}
}

// TestHarmlessRepairOfAnArmedMerge is pushed as ever, and merges on the
// person's order.
func TestHarmlessRepairOfAnArmedMerge(t *testing.T) {
	for _, queue := range []bool{false, true} {
		n := repaired(t, "more.txt", queue, func(h *runnertest.Hub) { h.Arm(1, "alice") })
		n.play()
		if a := n.attempt("WL-1"); a.State != model.AttemptLanded || len(n.hub.Merges()) != 1 || n.calls.Count("github.Disarm") > 0 {
			t.Errorf("queue %t: it came to %s, %q\n%s", queue, a.State, a.Note, n.story())
		}
	}
}

// TestArmedDuringThePush is the moment between the question and the push. The
// order is taken back, and where GitHub does not let the run do that, the push is.
func TestArmedDuringThePush(t *testing.T) {
	branch := runnertest.Branch("WL-1")
	copied := runner.SavedPrefix + branch
	const said = "alice told GitHub to merge #1 while the run pushed to it"
	for what, tc := range map[string]struct {
		set    func(n *night)
		reason model.ParkReason
		note   string // of the task, with the commit that alice saw for SHA
		first  bool   // whether the report begins with it
		on     string // what the pull request has: before, after or theirs
		merges bool
	}{
		"the order is taken back": {
			reason: model.ParkReview, on: "after",
			note: "it changes secret/more.txt. " + said + ", and the run took the order back.",
		},
		"the push is taken back": {
			set:    func(n *night) { n.hub.NoDisarm = true },
			reason: model.ParkReview, on: "before",
			note: said + ", and that needs a person: it changes secret/more.txt. GitHub did not take the order back, so the run moved #1 from NEW back to SHA. " +
				"What it had pushed is in branch " + copied + ": push it to " + branch + " if you agree.",
		},
		"the push is taken back, and what alice saw is good": {
			set: func(n *night) {
				n.hub.NoDisarm = true
				n.hub.Checks = func(h runnertest.Head) run.Check {
					if h.Nth == 1 && n.calls.Count("repo.PutBack") == 0 {
						return run.Check{Conclusion: "failure", Log: "--- FAIL: TestIt"}
					}
					return run.Check{}
				}
			},
			reason: model.ParkReview, on: "before", merges: true,
			note: said + ", and that needs a person: it changes secret/more.txt. GitHub did not take the order back, so the run moved #1 from NEW back to SHA. " +
				"What it had pushed is in branch " + copied + ": push it to " + branch + " if you agree.",
		},
		"GitHub refuses both": {
			set:    func(n *night) { n.hub.NoDisarm, n.remote.NoBack = true, true },
			reason: model.ParkReview, on: "after", first: true, merges: true,
			note: said + ", and that needs a person: it changes secret/more.txt. GitHub does not let the run take the order back, so #1 merges as soon as its checks pass. Look at it first.",
		},
		"GitHub does not say when that was": {
			set:    func(n *night) { n.hub.NoDisarm, n.hub.NoTimes = true, true },
			reason: model.ParkReview, on: "after", first: true, merges: true,
			note: "alice told GitHub to merge #1, and nobody here knows whether that was before the run's last push to it, and that needs a person: it changes secret/more.txt. " +
				"GitHub does not let the run take the order back, so #1 merges as soon as its checks pass. Look at it first.",
		},
		"GitHub never answers to the order": {
			set: func(n *night) {
				before := n.calls.Fault
				n.calls.Fault = func(k int, name string) runnertest.Fault {
					before(k, name)
					if name == "github.Disarm" {
						return runnertest.Fail
					}
					return runnertest.None
				}
			},
			reason: model.ParkReview, on: "before",
			note: said + ", and that needs a person: it changes secret/more.txt. GitHub did not take the order back, so the run moved #1 from NEW back to SHA. " +
				"What it had pushed is in branch " + copied + ": push it to " + branch + " if you agree.",
		},
		"somebody pushes first": {
			set: func(n *night) {
				n.hub.NoDisarm = true
				before := n.calls.Fault
				n.calls.Fault = func(k int, name string) runnertest.Fault {
					if name == "repo.PutBack" && n.calls.Count(name) == 1 {
						n.remote.PushAs(branch, runnertest.Commit{Msg: "Mine", Files: map[string]string{"mine.txt": "mine"}})
					}
					return before(k, name)
				}
			},
			reason: model.ParkTaken, on: "theirs", first: true, merges: true,
			note: said + ", and that needs a person: it changes secret/more.txt. Somebody else has pushed since, so the run left the branch alone. #1 merges as soon as its checks pass: look at it first.",
		},
	} {
		for _, queue := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, queue %t", what, queue), func(t *testing.T) {
				n := armedInPush(t, queue, false, func(int, string) runnertest.Fault { return runnertest.None })
				if tc.set != nil {
					tc.set(n)
				}
				n.play()
				a, end := n.attempt("WL-1"), n.server.Record().EndNote
				pushes := slices.DeleteFunc(n.remote.Pushes(), func(p string) bool { return !strings.HasPrefix(p, branch+" ") })
				seen := strings.TrimPrefix(pushes[0], branch+" ")
				if want := strings.NewReplacer("SHA", seen[:10], "NEW", strings.TrimPrefix(pushes[1], branch+" ")[:10]).Replace(tc.note); a.ParkReason != tc.reason || a.Note != want {
					t.Errorf("it came to %s (%s):\n%s\nnot\n%s\n%s", a.State, a.ParkReason, a.Note, want, n.story())
				}
				if tc.first != strings.HasPrefix(end, "WL-1: "+strings.TrimSuffix(said, " while the run pushed to it")) || !tc.first && strings.Contains(end, "#1") {
					t.Errorf("the run's note is %q", end)
				}
				files := n.remote.Files(branch)
				if back := files["secret/more.txt"] == ""; back != (tc.on == "before") || back && (n.remote.Head(branch) != seen || a.HeadSHA != seen) {
					t.Errorf("the branch is at %s with %v, and the server says %s, not %s", n.remote.Head(branch), files, a.HeadSHA, seen)
				}
				if kept := n.remote.Files(copied)["secret/more.txt"] != "" && strings.Contains(a.SavedAt, copied); kept != (tc.on != "after") {
					t.Errorf("a copy is there: %t, and is named as %q", kept, a.SavedAt)
				}
				if tc.on == "theirs" && files["mine.txt"] == "" {
					t.Error("what somebody else pushed is gone")
				}
				var got []runnertest.Landing
				for range 3 {
					_ = n.clock.Sleep(t.Context(), time.Hour)
					_, got = n.hub.Look()
				}
				if tc.merges != (len(got) > 0) || tc.on == "before" && tc.merges && got[0].HeadSHA != seen {
					t.Errorf("merged is %+v, and alice saw %s", got, seen)
				}
				if err := n.clean(); err != nil {
					t.Error(err)
				}
			})
		}
	}
}

// armedInPush is that moment, with what more goes wrong from the push on: fault
// is asked about each call after it, the push itself being the first one.
func armedInPush(t *testing.T, queue, refused bool, fault func(k int, name string) runnertest.Fault) *night {
	n := repaired(t, "secret/more.txt", queue, nil)
	n.hub.NoDisarm = refused
	pushes, since := 0, 0
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		if name == "repo.Push" {
			if pushes++; pushes == 2 {
				n.hub.Arm(1, "alice")
			}
		}
		if pushes < 2 || fault == nil {
			return runnertest.None
		}
		since++
		return fault(since, name)
	}
	return n
}

// told is whether a person hears first of all that a change merged, or may,
// that nobody may have looked at.
func (n *night) told() bool {
	return strings.HasPrefix(n.server.Record().EndNote, "WL-1: ") && strings.Contains(n.server.Record().EndNote, "#1")
}

// saysMoved is whether the note of the task has the commit that the run took off
// its branch, and the one it put there again.
func (n *night) saysMoved() bool {
	var shas []string
	for _, p := range n.remote.Pushes() {
		if branch, sha, _ := strings.Cut(p, " "); branch == runnertest.Branch("WL-1") {
			shas = append(shas, sha)
		}
	}
	last := len(shas) - 1
	return last == 2 && shas[2] == shas[0] && strings.Contains(n.attempt("WL-1").Note, "from "+shas[1][:10]+" back to "+shas[0][:10])
}

// TestArmedDuringThePushAndTrouble breaks each call after that push once.
func TestArmedDuringThePushAndTrouble(t *testing.T) {
	branch := runnertest.Branch("WL-1")
	copied := runner.SavedPrefix + branch
	for what, tc := range map[string]struct {
		set    func(n *night)
		back   bool // whether the push has to go
		stands bool // whether both stay, and the report begins with that
	}{
		"nothing is refused": {set: func(*night) {}},
		"the order stands":   {back: true, set: func(n *night) { n.hub.NoDisarm = true }},
		"both stand":         {stands: true, set: func(n *night) { n.hub.NoDisarm, n.remote.NoBack = true, true }},
		"it is in the queue at once": {back: true, set: func(n *night) {
			n.hub.Queue, n.hub.NoUnqueue, n.hub.CheckTime = true, true, 0
		}},
	} {
		for _, queue := range []bool{false, true} {
			play := func(fault func(k int, name string) runnertest.Fault) *night {
				n := armedInPush(t, queue, false, fault)
				tc.set(n)
				n.play()
				for range 3 { // a person's order goes on after the run
					_ = n.clock.Sleep(t.Context(), time.Hour)
					n.hub.Look()
				}
				return n
			}
			var names []string
			play(func(_ int, name string) runnertest.Fault {
				names = append(names, name)
				return runnertest.None
			})
			last := len(names) - 1 // of the attempt; what follows is the end of the run
			for names[last] != "server.UpdateAttempt" {
				last--
			}
			if tc.back != slices.Contains(names, "repo.PutBack") && !tc.stands {
				t.Fatalf("%s, queue %t: it called %q", what, queue, names)
			}
			for at, name := range names[:last+1] {
				for _, fault := range []runnertest.Fault{runnertest.Kill, runnertest.LoseReply, runnertest.Fail} {
					if at == 0 && fault == runnertest.Fail {
						continue // nothing was pushed, and the order is seen in time
					}
					n := play(func(k int, _ string) runnertest.Fault {
						if k == at+1 {
							return fault
						}
						return runnertest.None
					})
					a, files := n.attempt("WL-1"), n.remote.Files(branch)
					_, landings := n.hub.Look()
					ok := a.ParkReason == model.ParkReview && strings.Contains(a.Note, "#1") && strings.Contains(a.Note, "secret/more.txt") &&
						(len(landings) == 0 || tc.stands) && tc.stands == n.told()
					if tc.back {
						ok = ok && n.saysMoved() && files["secret/more.txt"] == "" && a.HeadSHA == n.remote.Head(branch) && strings.Contains(a.SavedAt, copied) &&
							strings.Contains(a.Note, copied) && n.remote.Files(copied)["secret/more.txt"] != ""
					}
					if !ok {
						t.Fatalf("%s, queue %t, fault %d at call %d (%s): %s (%s), %q, kept at %q, merged %+v, the branch has %v, the run's note is %q\n%s",
							what, queue, fault, at, name, a.State, a.ParkReason, a.Note, a.SavedAt, landings, files, n.server.Record().EndNote, n.story())
					}
				}
			}
		}
	}
}

// TestPushedDuringThePutBack has somebody else push before each of those calls. The
// run never puts anything in the place of that.
func TestPushedDuringThePutBack(t *testing.T) {
	branch := runnertest.Branch("WL-1")
	for _, refused := range []bool{false, true} {
		for _, killed := range []bool{false, true} { // whether the runner dies right then
			for at := 1; ; at++ {
				pushed, before := "", ""
				n := armedInPush(t, false, true, nil)
				n.remote.NoBack = refused
				arm, since := n.calls.Fault, 0
				n.calls.Fault = func(k int, name string) runnertest.Fault {
					if n.calls.Count("repo.Push") < 2 {
						return arm(k, name)
					}
					if since++; since == 1 {
						return arm(k, name)
					}
					if since == at+1 {
						before = n.remote.Head(branch)
						n.remote.PushAs(branch, runnertest.Commit{Msg: "Mine", Files: map[string]string{"mine.txt": "mine"}})
						if pushed = n.remote.Head(branch); killed {
							return runnertest.Kill
						}
					}
					return runnertest.None
				}
				n.play()
				if pushed == "" {
					break // the run is over by then
				}
				a, files := n.attempt("WL-1"), n.remote.Files(branch)
				if n.remote.Head(branch) != pushed || files["mine.txt"] == "" {
					t.Fatalf("refused %t, killed %t, call %d: the branch went from %s to %s, and has %v\n%s", refused, killed, at, pushed, n.remote.Head(branch), files, n.story())
				}
				if a.State != model.AttemptParked || files["secret/more.txt"] != "" && !n.told() {
					t.Fatalf("refused %t, killed %t, call %d, after %s: %s (%s), %q, and the run's note is %q\n%s", refused, killed, at, before, a.State, a.ParkReason, a.Note, n.server.Record().EndNote, n.story())
				}
			}
		}
	}
}

// TestPutBackAndTheRest has something else happen as the run takes its push back:
// one call before it, or as GitHub answers.
func TestPutBackAndTheRest(t *testing.T) {
	branch := runnertest.Branch("WL-1")
	copied := runner.SavedPrefix + branch
	const stands, merged = "Look at it first.", "#1 has merged since the run pushed to it"
	stop := func(n *night) { n.server.Change(func(r *model.Run) { r.Limits.ExpiresAt = n.clock.Now() }) }
	for what, tc := range map[string]struct {
		call   string // before which it happens
		do     func(n *night)
		fault  runnertest.Fault // of that call
		again  int              // how many calls of that name go wrong like that
		reason model.ParkReason // empty when it lands
		back   bool             // whether the branch is back at what alice saw
		says   string           // in the note of the task
		first  string           // at the top of the report
	}{
		"a person closes it": {
			call: "repo.PushSaved", do: func(n *night) { n.hub.Close(1) }, fault: runnertest.Kill, again: 1,
			reason: model.ParkClosed, says: "closed without merging",
		},
		"somebody else takes the task": {
			call: "repo.PushSaved", fault: runnertest.Kill, again: 1,
			do:     func(n *night) { n.server.Change(func(r *model.Run) { r.Attempts[0].LeaseLost = true }) },
			reason: model.ParkTaken, says: stands, first: stands,
		},
		"it merges as it was": {
			call: "repo.PutBack", again: 1, do: func(n *night) { n.hub.MergeAs(1) }, back: true, says: merged, first: merged,
		},
		"it merges as it was, and its branch goes": {
			call: "repo.PutBack", again: 1, says: merged, first: merged,
			do: func(n *night) { n.hub.Deletes = true; n.hub.MergeAs(1) },
		},
		"what alice saw merges, and the runner dies": {
			call: "repo.PutBack", again: 1, fault: runnertest.Kill, back: true, says: "What it had pushed is in branch " + copied,
			do: func(n *night) { n.hub.CheckTime, n.hub.Checks = 0, nil },
		},
		"the time is up, and GitHub does not answer": {call: "repo.PutBack", do: stop, fault: runnertest.Fail, again: 4, reason: model.ParkReview, back: true, says: copied},
		"the time is up, and the runner dies":        {call: "repo.PutBack", do: stop, fault: runnertest.Kill, again: 2, reason: model.ParkReview, back: true, says: copied},
		"its checks fail, and GitHub does not answer": {
			call: "repo.PutBack", fault: runnertest.Fail, again: 9, reason: model.ParkReview, back: true, says: copied,
			do: func(n *night) {
				n.hub.CheckTime = time.Minute
				n.hub.Checks = func(runnertest.Head) run.Check {
					return run.Check{Conclusion: "failure", Log: "--- FAIL: TestOther"}
				}
			},
		},
	} {
		t.Run(what, func(t *testing.T) {
			n := armedInPush(t, false, true, nil)
			arm, wrong := n.calls.Fault, 0
			n.calls.Fault = func(k int, name string) runnertest.Fault {
				if name != tc.call || n.calls.Count("repo.Push") < 2 || wrong == tc.again {
					return arm(k, name)
				}
				if wrong++; wrong == 1 {
					tc.do(n)
				}
				return tc.fault
			}
			n.play()
			a, files, end := n.attempt("WL-1"), n.remote.Files(branch), n.server.Record().EndNote
			back := len(files) > 0 && files["secret/more.txt"] == ""
			if a.ParkReason != tc.reason || (a.State == model.AttemptLanded) != (tc.reason == "") || tc.back != back || !strings.Contains(a.Note, tc.says) || strings.Count(a.Note, "alice told") > 1 {
				t.Errorf("it came to %s (%s), %q, and the branch has %v\n%s", a.State, a.ParkReason, a.Note, files, n.story())
			}
			if n.calls.Count("github.RerunFailed") > 1 || len(a.Agents) > 2 {
				t.Errorf("the run went on with the change meanwhile\n%s", n.story())
			}
			if back != n.saysMoved() {
				t.Errorf("back %t, and the note is %q", back, a.Note)
			}
			for _, words := range []string{stands, merged} {
				if strings.Contains(end, words) != (words == tc.first) {
					t.Errorf("the run's note is %q", end)
				}
			}
			if err := n.clean(); err != nil {
				t.Error(err)
			}
		})
	}
}

// TestPutBackKeepsThePush has calls fail for longer than the runner waits. What
// it pushed is on the branch then, or in a place that the note names.
func TestPutBackKeepsThePush(t *testing.T) {
	branch := runnertest.Branch("WL-1")
	copied := runner.SavedPrefix + branch
	const half = 31 * time.Minute
	for what, tc := range map[string]struct {
		first map[string]runnertest.Fault // how the first call goes, and
		away  map[string]time.Duration    // for how long all later ones fail
		back  bool                        // whether the branch goes back
		place string                      // of what was pushed; empty when it stays
		told  bool                        // whether the report begins with it
	}{
		"it went back, and nobody heard": {
			first: map[string]runnertest.Fault{"repo.PutBack": runnertest.LoseReply}, away: map[string]time.Duration{"repo.PutBack": half}, back: true, place: copied,
		},
		"it went back, and GitHub is away": {
			first: map[string]runnertest.Fault{"repo.PutBack": runnertest.LoseReply}, back: true, place: copied,
			away: map[string]time.Duration{"repo.PutBack": half, "github.Yes": half, "github.PullRequest": half},
		},
		"it never goes back": {
			first: map[string]runnertest.Fault{"repo.PutBack": runnertest.Fail}, away: map[string]time.Duration{"repo.PutBack": 9 * time.Hour}, place: copied, told: true,
		},
		"no copy in time, and one lost answer": {
			first: map[string]runnertest.Fault{"repo.PushSaved": runnertest.Fail, "repo.PutBack": runnertest.LoseReply}, away: map[string]time.Duration{"repo.PushSaved": 9 * time.Hour}, back: true, place: ".bundle",
		},
		"no copy, and no room on this machine": {
			first: map[string]runnertest.Fault{"repo.PushSaved": runnertest.Fail, "repo.Pack": runnertest.Fail}, away: map[string]time.Duration{"repo.PushSaved": 9 * time.Hour, "repo.Pack": 9 * time.Hour}, told: true,
		},
	} {
		t.Run(what, func(t *testing.T) {
			n := armedInPush(t, false, true, nil)
			arm, from := n.calls.Fault, map[string]time.Time{}
			n.calls.Fault = func(k int, name string) runnertest.Fault {
				if n.calls.Count("repo.Push") >= 2 {
					n.hub.CheckTime = 9 * time.Hour
				}
				first, goes := tc.first[name], from[name]
				if n.calls.Count("repo.Push") < 2 || name == "repo.Push" || first == runnertest.None && tc.away[name] == 0 {
					return arm(k, name)
				}
				if name != "repo.PutBack" && first == runnertest.None && n.calls.Count("repo.PutBack") == 0 {
					return arm(k, name)
				}
				if goes.IsZero() {
					if from[name] = n.clock.Now(); first != runnertest.None {
						return first
					}
				}
				if n.clock.Now().Sub(from[name]) < tc.away[name] {
					return runnertest.Fail
				}
				return arm(k, name)
			}
			n.play()
			a, files := n.attempt("WL-1"), n.remote.Files(branch)
			if back := files["secret/more.txt"] == ""; back != tc.back || back != n.saysMoved() || a.ParkReason != model.ParkReview || tc.told != n.told() {
				t.Errorf("it came to %s (%s), %q, and the branch has %v; the run's note is %q\n%s", a.State, a.ParkReason, a.Note, files, n.server.Record().EndNote, n.story())
			}
			if tc.place != "" && (!strings.Contains(a.Note, tc.place) || !strings.Contains(a.SavedAt, tc.place)) || tc.place == copied && n.remote.Files(copied)["secret/more.txt"] == "" {
				t.Errorf("the push is kept at %q, GitHub has the copies %q, and the note is %q", a.SavedAt, n.remote.Copies(branch), a.Note)
			}
			if tc.place == "" && n.calls.Count("repo.PutBack") > 0 {
				t.Error("the branch was to go back, and nothing else has the push")
			}
		})
	}
}

// TestNoOrderNoPutBack has alice take her order back before each of the calls
// after that push, and give it again once she has read what was pushed. The run
// asks once more right before it moves the branch.
func TestNoOrderNoPutBack(t *testing.T) {
	branch := runnertest.Branch("WL-1")
	for _, again := range []bool{false, true} {
		inTime := 0
		for at := 2; ; at++ {
			var after []string // that
			n := armedInPush(t, false, true, nil)
			arm, since := n.calls.Fault, 0
			n.calls.Fault = func(k int, name string) runnertest.Fault {
				if n.calls.Count("repo.Push") >= 2 {
					if since++; since == at {
						n.hub.Arm(1, "")
						if again {
							_ = n.clock.Sleep(t.Context(), time.Minute)
							n.hub.Arm(1, "alice")
						}
					}
					if since >= at {
						after = append(after, name)
					}
				}
				return arm(k, name)
			}
			n.play()
			move := slices.Index(after, "repo.PutBack")
			if move == 0 || len(after) == 0 {
				break // she is too late
			}
			if move > 0 && slices.ContainsFunc(after[:move], func(name string) bool { return name != "server.Run" && name != "state" }) {
				t.Fatalf("again %t, call %d: the run did not ask right before it moved the branch: %q\n%s", again, at, after[:move+1], n.story())
			}
			a := n.attempt("WL-1")
			if move > 0 {
				if !n.saysMoved() {
					t.Errorf("again %t, call %d: %q", again, at, a.Note)
				}
				continue
			}
			inTime++
			_ = n.clock.Sleep(t.Context(), time.Hour)
			_, landings := n.hub.Look()
			if merged := len(landings) == 1 && n.remote.At(landings[0].HeadSHA)["secret/more.txt"] != ""; merged != again || !again && a.ParkReason != model.ParkReview ||
				n.remote.Files(branch)["secret/more.txt"] == "" || n.told() || strings.Contains(a.Note, "move") {
				t.Errorf("again %t, call %d: %s (%s), %q, merged %+v, the branch has %v, and the run's note is %q\n%s",
					again, at, a.State, a.ParkReason, a.Note, landings, n.remote.Files(branch), n.server.Record().EndNote, n.story())
			}
		}
		if inTime < 5 {
			t.Errorf("again %t: she was in time %d times", again, inTime)
		}
	}
}

// TestAYesToTheNewCommit is an order to merge that comes after a push. It stands
// for what was pushed, also when the runner died right then.
func TestAYesToTheNewCommit(t *testing.T) {
	branch := runnertest.Branch("WL-1")
	for _, fault := range []runnertest.Fault{runnertest.Kill, runnertest.LoseReply, runnertest.None} {
		for _, lost := range []bool{false, true} { // whether another machine goes on
			for _, queue := range []bool{false, true} {
				n := repaired(t, "secret/more.txt", queue, nil)
				n.hub.NoDisarm = true
				n.calls.Fault = func(_ int, name string) runnertest.Fault {
					if name == "repo.Push" && n.calls.Count(name) == 2 {
						return fault
					}
					return runnertest.None
				}
				n.start()
				for n.calls.Count("repo.Push") < 2 {
					_, _, _ = n.pass()
					_ = n.clock.Sleep(t.Context(), n.cfg.Interval)
				}
				n.hub.Arm(1, "alice")
				if lost {
					n.gone()
				}
				n.play()
				_ = n.clock.Sleep(t.Context(), time.Hour)
				_, landings := n.hub.Look()
				if len(landings) != 1 || n.remote.At(landings[0].HeadSHA)["secret/more.txt"] == "" || n.calls.Count("repo.PutBack")+n.calls.Count("github.Disarm") > 0 {
					t.Errorf("fault %d, another machine %t, queue %t: merged is %+v, and the branch has %v\n%s", fault, lost, queue, landings, n.remote.Files(branch), n.story())
				}
			}
		}
	}
}

// TestArmedDuringThePushAndALostMachine has another machine go on from there.
// It cannot know which commit the person saw.
func TestArmedDuringThePushAndALostMachine(t *testing.T) {
	moved := false                             // whether the first machine had put the branch back
	for _, slow := range []bool{false, true} { // whether the checks still run when it comes
		for _, refused := range []bool{false, true} {
			for at := 1; at < 24; at++ {
				n := armedInPush(t, false, refused, func(k int, _ string) runnertest.Fault {
					if k == at {
						return runnertest.Kill
					}
					return runnertest.None
				})
				if slow {
					n.hub.CheckTime = 40 * time.Minute
				}
				n.start()
				done, killed := false, false
				for !done && !killed {
					done, killed, _ = n.pass()
					_ = n.clock.Sleep(t.Context(), n.cfg.Interval)
				}
				if done && at < 12 {
					t.Fatalf("nobody was killed at call %d\n%s", at, n.story())
				} else if done {
					break
				}
				n.gone()
				n.play()
				if pushes := n.remote.Pushes(); n.calls.Count("repo.PutBack") > 0 {
					moved = true
					if copied := runner.SavedPrefix + runnertest.Branch("WL-1"); !n.saysMoved() || !strings.Contains(n.attempt("WL-1").Note, copied) || n.remote.Files(copied)["secret/more.txt"] == "" {
						t.Errorf("slow %t, call %d: the branch went through %q, and the note is %q\n%s", slow, at, pushes, n.attempt("WL-1").Note, n.story())
					}
				}
				merged := len(n.hub.Merges()) > 0
				if a := n.attempt("WL-1"); merged && !n.told() && !strings.Contains(a.Note, "Look at it first.") || slow && !refused && merged || !strings.Contains(a.Note, "#1") {
					t.Errorf("slow %t, refused %t, call %d: %s, %q, merged %q, the run's note is %q\n%s", slow, refused, at, a.State, a.Note, n.hub.Merges(), n.server.Record().EndNote, n.story())
				}
			}
		}
	}
	if !moved {
		t.Error("the first machine never came so far")
	}
}

// TestLandedNamesNoRemovedCopy has another machine find that the change has merged.
// It removes the copy, and the server names that no more.
func TestLandedNamesNoRemovedCopy(t *testing.T) {
	n := armedInPush(t, false, true, func(k int, _ string) runnertest.Fault {
		if k == 2 { // after github.OpenPullRequest
			return runnertest.Kill
		}
		return runnertest.None
	})
	n.start()
	for killed := false; !killed; {
		_, killed, _ = n.pass()
		_ = n.clock.Sleep(t.Context(), n.cfg.Interval)
	}
	n.gone()
	n.play()
	if a := n.attempt("WL-1"); a.State != model.AttemptLanded || a.SavedAt != "" || len(n.remote.Copies(a.Branch)) > 0 {
		t.Errorf("%s: kept at %q, and GitHub has the copies %q\n%s", a.State, a.SavedAt, n.remote.Copies(a.Branch), n.story())
	}
}

// TestSince tells what the run did from what others landed.
func TestSince(t *testing.T) {
	const table = "db/1.sql"
	paths := func(d run.Diff) (out []string) {
		for _, f := range d.Files {
			out = append(out, f.Path)
		}
		return out
	}
	for what, tc := range map[string]struct {
		next func(o *origin, ws string)
		want []string
	}{
		"nothing": {next: func(*origin, string) {}},
		"a rebase, where others changed the same file": {next: func(o *origin, ws string) {
			o.push("main", map[string]string{"README.md": "zero\none\ntwo\nthree\n", "db/0.sql": "theirs\n"})
			sh(t, ws, "pull", "--quiet", "--rebase", o.url, "main")
		}},
		"a merge of the default branch": {next: func(o *origin, ws string) {
			o.push("main", map[string]string{"db/0.sql": "theirs\n"})
			sh(t, ws, "pull", "--quiet", "--no-rebase", "--no-edit", o.url, "main")
		}},
		"a file more": {want: []string{"db/2.sql"}, next: func(_ *origin, ws string) {
			write(t, ws, "db/2.sql", "2\n")
			commit(t, ws, "Add 2")
		}},
		"other text in a file that was there": {want: []string{table}, next: func(_ *origin, ws string) {
			write(t, ws, table, "other\n")
			commit(t, ws, "Mend 1")
		}},
		"another mode": {want: []string{table}, next: func(_ *origin, ws string) {
			sh(t, ws, "update-index", "--chmod=+x", table)
			sh(t, ws, "commit", "--quiet", "-m", "Make it run")
			sh(t, ws, "reset", "--quiet", "--hard")
		}},
		"a rebase and a line in another place": {want: []string{"README.md"}, next: func(o *origin, ws string) {
			o.push("main", map[string]string{"README.md": "zero\none\ntwo\nthree\n"})
			sh(t, ws, "pull", "--quiet", "--rebase", o.url, "main")
			write(t, ws, "README.md", "four\nzero\none\ntwo\nthree\n")
			commit(t, ws, "Mend it")
		}},
		"a rebase and other lines": {want: []string{"README.md"}, next: func(o *origin, ws string) {
			o.push("main", map[string]string{"README.md": "zero\none\ntwo\nthree\n"})
			sh(t, ws, "pull", "--quiet", "--rebase", o.url, "main")
			write(t, ws, "README.md", "zero\none\ntwo\nthree\nfive\n")
			commit(t, ws, "Mend it")
		}},
	} {
		t.Run(what, func(t *testing.T) {
			o := newOrigin(t)
			ws, base := o.workspace(o.repo)
			write(t, ws, table, "1\n")
			write(t, ws, "logo.png", "\x00\x01")
			write(t, ws, "README.md", "one\ntwo\nthree\nfour\n")
			commit(t, ws, "Add 1")
			shown := save(t, o.repo, export(t, ws, base)).SHA
			tc.next(o, ws)
			if _, err := o.repo.Rebase(t.Context(), task); err != nil && what != "nothing" {
				t.Logf("the default branch is not here: %v", err)
			}
			save(t, o.repo, export(t, ws, base))
			was, now, fresh, err := o.repo.Since(t.Context(), task, shown, "")
			if err != nil || !slices.Equal(paths(fresh), tc.want) || len(was.Files) != 3 || slices.Contains(paths(now), "db/0.sql") {
				t.Errorf("new are %q, of %q, before %q, %v", paths(fresh), paths(now), paths(was), err)
			}
			if _, now, fresh, err := o.repo.Since(t.Context(), task, strings.Repeat("ab", 20), ""); err != nil || len(fresh.Files) != len(now.Files) {
				t.Errorf("since a commit that is not here, new are %q, %v", paths(fresh), err)
			}
		})
	}
}

// TestYes reads what people have said for a merge.
func TestYes(t *testing.T) {
	const reviews = "GET " + repoPath + "/pulls/7/reviews"
	approval := func(login, state, at string) string {
		return `{"id":1,"state":"` + state + `","user":{"login":"` + login + `","type":"User"},"submitted_at":"2026-01-02T0` + at + `:00:00Z"}`
	}
	for what, tc := range map[string]struct {
		set  func(h *hub)
		want runner.Yes
	}{
		"nobody": {func(*hub) {}, runner.Yes{Number: 7, Open: true, HeadSHA: headSHA}},
		"an order to merge": {func(h *hub) {
			h.reply["GET "+repoPath+"/pulls/7"] = pullBody(`"state":"open","auto_merge":{"enabled_by":{"login":"alice"},"merge_method":"squash"}`)
		}, runner.Yes{Number: 7, Open: true, HeadSHA: headSHA, Armed: "alice"}},
		"a closed one": {func(h *hub) {
			h.reply["GET "+repoPath+"/pulls/7"] = pullBody(`"state":"closed","auto_merge":{"enabled_by":{"login":"alice"}}`)
		}, runner.Yes{Number: 7, HeadSHA: headSHA}},
		"a merged one": {func(h *hub) {
			h.reply["GET "+repoPath+"/pulls/7"] = pullBody(`"state":"closed","merged":true,"created_at":"2026-01-02T02:00:00Z"`)
		}, runner.Yes{Number: 7, HeadSHA: headSHA, Merged: true, OpenedAt: time.Date(2026, 1, 2, 2, 0, 0, 0, time.UTC)}},
		"none": {func(h *hub) { h.reply["GET "+repoPath+"/pulls"] = `[]` }, runner.Yes{}},
		"the last word counts": {func(h *hub) {
			h.reply[reviews] = "[" + approval("alice", "APPROVED", "1") + "," + approval("bob", "APPROVED", "2") + "," + approval("bob", "DISMISSED", "3") + "," + approval("alice", "COMMENTED", "4") + "]"
		}, runner.Yes{Number: 7, Open: true, HeadSHA: headSHA, Approved: "alice"}},
		"a reader": {func(h *hub) {
			h.reply[reviews] = "[" + approval("mallory", "APPROVED", "1") + "]"
		}, runner.Yes{Number: 7, Open: true, HeadSHA: headSHA}},
		"GitHub does not say who may write": {func(h *hub) {
			h.reply[reviews] = "[" + approval("carol", "APPROVED", "1") + "]"
			h.reply["GET "+repoPath+"/collaborators/carol/permission"] = `{"message":"Resource not accessible by integration"}`
			h.code["GET "+repoPath+"/collaborators/carol/permission"] = http.StatusForbidden
		}, runner.Yes{Number: 7, Open: true, HeadSHA: headSHA, Approved: "carol"}},
		"an order, and when it came": {func(h *hub) {
			h.reply["GET "+repoPath+"/pulls/7"] = pullBody(`"state":"open","auto_merge":{"enabled_by":{"login":"alice"}}`)
			h.reply["GET "+repoPath+"/issues/7/events"] = `[{"event":"auto_merge_enabled","created_at":"2026-01-02T01:00:00Z"},{"event":"auto_merge_disabled","created_at":"2026-01-02T02:00:00Z"},{"event":"auto_merge_enabled","created_at":"2026-01-02T03:00:00Z"}]`
		}, runner.Yes{Number: 7, Open: true, HeadSHA: headSHA, Armed: "alice", Since: time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)}},
		"in the queue on an earlier order": {func(h *hub) {
			h.reply["GET "+repoPath+"/rules/branches/main"] = `[{"type":"merge_queue","parameters":{"merge_method":"SQUASH"}}]`
			h.reply["GET "+repoPath+"/issues/7/events"] = `[{"event":"auto_merge_enabled","created_at":"2026-01-02T01:00:00Z"},{"event":"added_to_merge_queue","created_at":"2026-01-02T02:00:00Z"}]`
		}, runner.Yes{Number: 7, Open: true, HeadSHA: headSHA, Queued: true, Since: time.Date(2026, 1, 2, 1, 0, 0, 0, time.UTC)}},
		"in the queue again": {func(h *hub) {
			h.reply["GET "+repoPath+"/rules/branches/main"] = `[{"type":"merge_queue","parameters":{"merge_method":"SQUASH"}}]`
			h.reply["GET "+repoPath+"/issues/7/events"] = `[{"event":"auto_merge_enabled","created_at":"2026-01-02T01:00:00Z"},{"event":"added_to_merge_queue","created_at":"2026-01-02T02:00:00Z"},{"event":"removed_from_merge_queue","created_at":"2026-01-02T03:00:00Z"},{"event":"added_to_merge_queue","created_at":"2026-01-02T04:00:00Z"}]`
		}, runner.Yes{Number: 7, Open: true, HeadSHA: headSHA, Queued: true, Since: time.Date(2026, 1, 2, 4, 0, 0, 0, time.UTC)}},
		"in the queue": {func(h *hub) {
			h.reply["GET "+repoPath+"/rules/branches/main"] = `[{"type":"merge_queue","parameters":{"merge_method":"SQUASH"}}]`
			h.reply["GET "+repoPath+"/issues/7/events"] = `[{"event":"added_to_merge_queue"},{"event":"removed_from_merge_queue"},{"event":"added_to_merge_queue"}]`
		}, runner.Yes{Number: 7, Open: true, HeadSHA: headSHA, Queued: true}},
	} {
		t.Run(what, func(t *testing.T) {
			h := newHub(t)
			h.reply["POST /graphql"] = `{"data":{"viewer":{"login":"our-app[bot]"}}}`
			for _, who := range []string{"alice", "bob"} {
				h.reply["GET "+repoPath+"/collaborators/"+who+"/permission"] = `{"permission":"write"}`
			}
			h.reply["GET "+repoPath+"/collaborators/mallory/permission"] = `{"permission":"read"}`
			tc.set(h)
			if got, err := h.client("").Yes(t.Context(), "b", 0); err != nil || got != tc.want {
				t.Errorf("GitHub says %+v, %v", got, err)
			}
		})
	}
}

// TestPushed reads when a commit arrived: the last time, when it came twice.
func TestPushed(t *testing.T) {
	h := newHub(t)
	h.reply["GET "+repoPath+"/activity"] = `[{"after":"` + headSHA + `","timestamp":"2026-01-02T03:00:00Z"},{"after":"other","timestamp":"2026-01-02T02:00:00Z"},{"after":"` + headSHA + `","timestamp":"2026-01-02T01:00:00Z"}]`
	for sha, want := range map[string]time.Time{headSHA: time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC), "unknown": {}} {
		if got, err := h.client("").Pushed(t.Context(), "a/b", sha); err != nil || !got.Equal(want) {
			t.Errorf("%s arrived at %s, %v", sha, got, err)
		}
	}
	if !slices.ContainsFunc(h.seen, func(s string) bool { return strings.Contains(s, "ref=refs%2Fheads%2Fa%2Fb") }) {
		t.Errorf("asked for %q", h.seen)
	}
}

// TestDisarm takes an order back, or hears that GitHub does not allow it.
func TestDisarm(t *testing.T) {
	const pull, post = "GET " + repoPath + "/pulls/7", "POST /graphql"
	armed := pullBody(`"state":"open","auto_merge":{"enabled_by":{"login":"alice"}}`)
	for what, tc := range map[string]struct {
		set func(h *hub)
		ok  bool
	}{
		"there is none": {ok: true, set: func(h *hub) { h.reply[pull] = pullBody(`"state":"open","auto_merge":null`) }},
		"it goes": {ok: true, set: func(h *hub) {
			h.extra = func(_ http.ResponseWriter, r *http.Request) bool {
				if r.URL.Path == "/graphql" {
					h.reply[pull] = pullBody(`"state":"open"`)
				}
				return false
			}
		}},
		"it still stands":           {set: func(*hub) {}},
		"GitHub does not allow it":  {set: func(h *hub) { h.reply[post] = `{"errors":[{"message":"Resource not accessible by integration"}]}` }},
		"no GraphQL for this token": {set: func(h *hub) { h.code[post] = http.StatusForbidden }},
	} {
		t.Run(what, func(t *testing.T) {
			h := newHub(t)
			h.reply[pull], h.reply[post] = armed, `{"data":{}}`
			tc.set(h)
			err := h.client("").Disarm(t.Context(), 7)
			if tc.ok != (err == nil) || !tc.ok && !isRefused(err) {
				t.Errorf("GitHub says %v", err)
			}
			if sent := h.sent[post]; what == "it goes" && (!strings.Contains(sent, "disablePullRequestAutoMerge") || !strings.Contains(sent, "PR_7")) {
				t.Errorf("sent %s", sent)
			}
		})
	}
}

// TestPutBack takes the runner's own last push back, and nobody else's.
func TestPutBack(t *testing.T) {
	for what, tc := range map[string]struct {
		set  func(o *origin, seen, pushed string)
		on   string // where the branch is then: seen, pushed, theirs or gone
		fail func(error) bool
	}{
		"it goes": {on: "seen"},
		"its answer was lost": {on: "seen", set: func(o *origin, seen, pushed string) {
			sh(o.t, o.url, "update-ref", "refs/heads/"+task, seen, pushed)
		}},
		"a new process": {on: "seen", set: func(o *origin, _, _ string) { o.repo = o.open(o.bare) }},
		"somebody has pushed since": {on: "theirs", set: func(o *origin, _, _ string) {
			o.push(task, map[string]string{"mine.txt": "mine\n"})
		}, fail: func(err error) bool { return errors.Is(err, runner.ErrHeadMoved) }},
		"somebody has deleted it": {on: "gone", set: func(o *origin, _, _ string) {
			sh(o.t, o.url, "update-ref", "-d", "refs/heads/"+task)
		}, fail: func(err error) bool { return errors.Is(err, runner.ErrHeadMoved) }},
		"GitHub allows no forced push": {on: "pushed", set: func(o *origin, _, _ string) {
			sh(o.t, o.url, "config", "receive.denyNonFastForwards", "true")
		}, fail: isRefused},
	} {
		t.Run(what, func(t *testing.T) {
			o := newOrigin(t)
			at := func() string { return sh(t, o.url, "for-each-ref", "--format=%(objectname)", "refs/heads/"+task) }
			ws, base := o.workspace(o.repo)
			var shas []string
			for _, name := range []string{"one.txt", "two.txt"} {
				write(t, ws, name, name+"\n")
				commit(t, ws, "Add "+name)
				save(t, o.repo, export(t, ws, base))
				sha, err := o.repo.Push(t.Context(), task)
				if err != nil {
					t.Fatal(err)
				}
				shas = append(shas, sha)
			}
			seen, pushed := shas[0], shas[1]
			if tc.set != nil {
				tc.set(o, seen, pushed)
			}
			theirs := at()
			copied, err := o.repo.PushSaved(t.Context(), task)
			if err != nil || sh(t, o.url, "rev-parse", copied) != pushed {
				t.Fatalf("no copy: %q, %v", copied, err)
			}
			want := map[string]string{"seen": seen, "pushed": pushed, "theirs": theirs}[tc.on]
			for range 2 { // the second time there is nothing left to do
				err := o.repo.PutBack(t.Context(), task, seen)
				if got := at(); got != want || (tc.fail == nil) != (err == nil) || err != nil && !tc.fail(err) {
					t.Fatalf("the branch is at %q, not at %q, and it says %v", got, want, err)
				}
			}
			if err := o.repo.PutBack(t.Context(), task, strings.Repeat("ab", 20)); !isRefused(err) || at() != want {
				t.Errorf("an unknown commit: %v, and the branch is at %q", err, at())
			}
			// Only while the branch has all of it may the copy go.
			err = o.repo.DropSaved(t.Context(), task)
			if gone := sh(t, o.url, "for-each-ref", "refs/heads/"+copied) == ""; gone != (tc.on == "pushed") || gone != (err == nil) || !gone && !errors.Is(err, runner.ErrHeadMoved) {
				t.Errorf("the copy is gone: %t, and it says %v", gone, err)
			}
			// The work goes on from what was pushed, not from what it was put back to.
			if dir, _ := o.workspace(o.repo); sh(t, dir, "rev-parse", "HEAD") != pushed {
				t.Error("the next workspace does not have the work")
			}
		})
	}
}
