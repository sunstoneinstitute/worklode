package runner_test

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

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

// orders is somebody making #1 ready and telling GitHub to merge it.
func (n *night) orders(by string) {
	n.hub.SetDraftAs(1, false)
	n.hub.Arm(1, by)
}

// orderedInPush has alice order the merge of what #1 shows just as the run pushes
// secret/more.txt to it, after its last look. fault is asked about each call from
// that push on.
func orderedInPush(t *testing.T, queue bool, fault func(k int, name string) runnertest.Fault) *night {
	n := repaired(t, "secret/more.txt", queue, nil)
	pushes, since := 0, 0
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		if name == "repo.Push" {
			if pushes++; pushes == 2 {
				n.orders("alice")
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

// told is whether a person hears first of all that a change merged that nobody
// may have looked at, and reads it at the task too.
func (n *night) told() bool {
	note := n.server.Record().EndNote
	return strings.HasPrefix(note, "WL-1: #1 ") && strings.Contains(note, "seen") && strings.Contains(n.attempt("WL-1").Note, "seen")
}

// nobodyUnseen breaks the test when secret/more.txt has merged, unless a person
// hears that first of all.
func (n *night) nobodyUnseen(what string) {
	n.t.Helper()
	_, landings := n.hub.Look()
	for _, l := range landings {
		if n.remote.At(l.HeadSHA)["secret/more.txt"] != "" && !n.told() {
			n.t.Errorf("%s: #%d merged with what nobody has seen, and the run ends with %q\n%s", what, l.Number, n.server.Record().EndNote, n.story())
		}
	}
	if as := n.server.Record().Attempts; as[0].EndedAt == nil {
		n.t.Errorf("%s: it was left %s\n%s", what, as[0].State, n.story())
	}
	if p := n.calls.Problems(); len(p) > 0 {
		n.t.Errorf("%s: %q", what, p)
	}
}

// TestEveryPushGoesToADraft looks at the pull request at each call that starts an
// agent or pushes, whoever makes it ready in between.
func TestEveryPushGoesToADraft(t *testing.T) {
	for what, queue := range map[string]bool{"a queue": true, "no queue": false} {
		n := repaired(t, "secret/more.txt", queue, func(h *runnertest.Hub) { h.SetDraftAs(1, false); h.Arm(1, "alice") })
		yes, seen := n.calls.Fault, 0
		n.calls.Fault = func(k int, name string) runnertest.Fault {
			f := yes(k, name)
			if prs, _ := n.hub.Look(); len(prs) > 0 && (name == "repo.Push" || name == "launcher.Start") {
				if seen++; !prs[0].Draft || prs[0].Order != "" {
					t.Errorf("%s: %s while #1 is draft %t, ordered by %q", what, name, prs[0].Draft, prs[0].Order)
				}
			}
			return f
		}
		n.play()
		if seen < 2 {
			t.Errorf("%s: it did not come to a second push\n%s", what, n.story())
		}
		prs, _ := n.hub.Look()
		if a := n.attempt("WL-1"); a.ParkReason != model.ParkReview || prs[0].Draft || prs[0].Order != "" || !strings.Contains(a.Note, "alice told GitHub to merge #1 as it was at ") {
			t.Errorf("%s: it came to %s %q, a draft: %t\n%s", what, a.ParkReason, a.Note, prs[0].Draft, n.story())
		}
	}
}

// TestOrderedDuringThePush is an order that comes right after the last look
// before a push. It is taken back at once, and not taken for the run's own.
func TestOrderedDuringThePush(t *testing.T) {
	for _, queue := range []bool{true, false} {
		n := orderedInPush(t, queue, nil)
		reg := prometheus.NewRegistry()
		n.cfg.Metrics = runner.NewMetrics(reg)
		n.play()
		if got := counted(t, reg)["early_orders_total taken_back"]; got != 1 {
			t.Errorf("queue %t: it counts %v orders", queue, got)
		}
		a := n.attempt("WL-1")
		if a.State != model.AttemptParked || a.ParkReason != model.ParkReview || len(n.hub.Merges()) > 0 || !strings.Contains(a.Note, "alice told GitHub to merge #1 while the run pushed to it, and the run took that back: look at what has changed since.") {
			t.Errorf("queue %t: it came to %s %s, %q\n%s", queue, a.State, a.ParkReason, a.Note, n.story())
		}
		if prs, _ := n.hub.Look(); prs[0].Draft || prs[0].Order != "" {
			t.Errorf("queue %t: a draft: %t, ordered by %q", queue, prs[0].Draft, prs[0].Order)
		}
	}
}

// TestOrderedDuringThePushAndTrouble breaks each call after that push, once or
// for good, and may lose the machine.
func TestOrderedDuringThePushAndTrouble(t *testing.T) {
	for _, queue := range []bool{true, false} {
		for _, fault := range []runnertest.Fault{runnertest.Kill, runnertest.LoseReply, runnertest.Fail} {
			for _, lost := range []bool{false, true} {
				if lost && fault != runnertest.Kill {
					continue
				}
				for at := 1; at <= 30; at++ {
					gone, name := false, ""
					n := orderedInPush(t, queue, func(k int, call string) runnertest.Fault {
						if k == at {
							gone, name = lost, call
							return fault
						}
						return runnertest.None
					})
					n.start()
					if err := n.goOn(1500, func() bool { return gone }); err != nil {
						t.Fatal(err)
					}
					if gone {
						n.gone()
						n.play()
					}
					n.nobodyUnseen(name)
				}
			}
		}
	}
}

// TestMergedDuringThePush has a question of the look after the push fail until
// GitHub has merged on an order of somebody who has not seen that push. The report
// begins with that, and the task says it to the end.
func TestMergedDuringThePush(t *testing.T) {
	for _, call := range []string{"github.Yes", "repo.Same", "github.SetDraft"} {
		n := orderedInPush(t, false, nil)
		n.hub.Deletes = true
		order, on := n.calls.Fault, false
		n.calls.Fault = func(k int, name string) runnertest.Fault {
			f := order(k, name)
			on = on || name == "repo.Push" && n.calls.Count(name) == 2
			if on && name == call && (call != "github.SetDraft" || len(n.hub.Merges()) == 0) && n.clock.Now().Hour() < 23 {
				return runnertest.Fail
			}
			return f
		}
		n.play()
		_, l := n.hub.Look()
		if call != "repo.Same" && (len(l) != 1 || n.remote.At(l[0].HeadSHA)["secret/more.txt"] == "") {
			t.Fatalf("%s: it did not merge: %+v\n%s", call, l, n.story())
		}
		if a := n.attempt("WL-1"); len(l) > 0 && (a.State != model.AttemptLanded || !n.told()) {
			t.Errorf("%s: %s, %q, and the run ends with %q\n%s", call, a.State, a.Note, n.server.Record().EndNote, n.story())
		}
	}
}

// TestQueuedAgainBeforeAPush has alice put #1 into the queue again while the run
// rebases it. A draft would merge from there, so it leaves the queue first.
func TestQueuedAgainBeforeAPush(t *testing.T) {
	for what, set := range map[string]func(h *runnertest.Hub){
		"it leaves":                  func(*runnertest.Hub) {},
		"it cannot be taken out":     func(h *runnertest.Hub) { h.NoUnqueue = true },
		"it merges all the same":     func(h *runnertest.Hub) { h.TooLate = func() bool { return true } },
		"it cannot be made a draft":  func(h *runnertest.Hub) { h.NoDraft = true },
		"nothing of that is allowed": func(h *runnertest.Hub) { h.NoDraft, h.NoUnqueue = true, true },
	} {
		n := one(t, nil, good)
		n.hub.Queue, n.hub.QueueTime = true, 2*time.Hour
		thrown, again, heads := false, false, 0
		n.calls.Fault = func(_ int, name string) runnertest.Fault {
			prs, _ := n.hub.Look()
			if !thrown && len(prs) > 0 && prs[0].Queued {
				thrown = true
				n.remote.Land(runnertest.Commit{Msg: "Theirs", Files: map[string]string{"theirs.go": "x"}})
				n.hub.Edit(1, func(p *run.PullRequest) { p.Queued, p.Dequeued, p.Dequeues = false, true, 1 })
			}
			if thrown && !again && name == "repo.Rebase" {
				again, heads = true, len(n.remote.Pushes())
				n.orders("alice")
				n.hub.QueueTime = 9 * time.Minute
				set(n.hub)
			}
			if again && name == "repo.Push" {
				if prs, _ := n.hub.Look(); !prs[0].Draft || prs[0].Queued {
					t.Errorf("%s: a push while #1 is draft %t, queued %t", what, prs[0].Draft, prs[0].Queued)
				}
			}
			return runnertest.None
		}
		n.play()
		if !again {
			t.Fatalf("%s: it did not come to that\n%s", what, n.story())
		}
		a := n.attempt("WL-1")
		prs, _ := n.hub.Look()
		pushed := slices.ContainsFunc(n.remote.Pushes()[heads:], func(p string) bool { return strings.HasPrefix(p, a.Branch+" ") })
		switch what {
		case "it leaves":
			if a.State != model.AttemptLanded || !pushed {
				t.Errorf("%s: it came to %s %s %q\n%s", what, a.State, a.ParkReason, a.Note, n.story())
			}
		case "it merges all the same":
			if !prs[0].Merged || pushed || a.State != model.AttemptLanded || n.server.Record().EndNote == "" || strings.Contains(a.Note, "seen") {
				t.Errorf("%s: it came to %s %s %q\n%s", what, a.State, a.ParkReason, a.Note, n.story())
			}
		default:
			if pushed || a.State != model.AttemptLanded && !strings.Contains(a.Note, "make #1 a draft before the run pushes to it") && !strings.Contains(a.Note, "not accessible") {
				t.Errorf("%s: it came to %s %s %q\n%s", what, a.State, a.ParkReason, a.Note, n.story())
			}
		}
		if p := n.calls.Problems(); len(p) > 0 {
			t.Errorf("%s: %q", what, p)
		}
	}
}

// TestNoDraftNoPush never pushes to what it cannot make a draft, and keeps the
// work under another name.
func TestNoDraftNoPush(t *testing.T) {
	for what, readies := range map[string]func(n *night){
		"GitHub does not allow it":                func(n *night) { n.hub.NoDraft = true },
		"somebody makes it ready again each time": func(*night) {},
	} {
		n := repaired(t, "secret/more.txt", false, func(h *runnertest.Hub) { h.SetDraftAs(1, false) })
		yes := n.calls.Fault
		n.calls.Fault = func(k int, name string) runnertest.Fault {
			f := yes(k, name)
			if name == "repo.Save" && len(n.server.Record().Attempts[0].Agents) > 1 {
				n.hub.SetDraftAs(1, false)
				readies(n)
			}
			if name == "github.Yes" && !n.hub.NoDraft && len(n.remote.Pushes()) > 0 && len(n.server.Record().Attempts[0].Agents) > 1 {
				n.hub.SetDraftAs(1, false)
			}
			return f
		}
		n.play()
		a := n.attempt("WL-1")
		if a.ParkReason != model.ParkBlocked || !strings.Contains(a.Note, "draft") || n.remote.Files(a.Branch)["secret/more.txt"] != "" {
			t.Errorf("%s: it came to %s %q, with %v on the branch\n%s", what, a.ParkReason, a.Note, n.remote.Files(a.Branch), n.story())
		}
		if len(a.Agents) > 1 && a.Agents[1].Outcome == model.AgentDone && (!strings.Contains(a.SavedAt, runner.SavedPrefix) || len(n.remote.Copies(a.Branch)) == 0) {
			t.Errorf("%s: the work of the repair is kept at %q", what, a.SavedAt)
		}
	}
}

// TestNothingNewSinceTheYes tells the person whose yes is lost only because the
// run had to move the change to a newer default branch.
func TestNothingNewSinceTheYes(t *testing.T) {
	yes := map[string]func(n *night){
		"alice told GitHub to merge #1 as it was at %s, and the run took that back": func(n *night) { n.orders("alice") },
		"alice approved #1 as it was at %s":                                         func(n *night) { n.hub.Approve(1, "alice") },
	}
	for says, act := range yes {
		for _, more := range []bool{false, true} {
			var n *night
			n = one(t, nil, func(spec runner.Spec) runnertest.Script {
				s := good(spec)
				s.Last = func(dir string) {
					runnertest.Write(dir, "secret/a.txt", "a")
					if spec.Agent.Purpose == model.AgentRebase {
						if runnertest.Move(dir, n.remote); more {
							runnertest.Write(dir, "secret/more.txt", "more")
						}
					}
					runnertest.CommitAll(dir, "Do "+spec.Task)
				}
				return s
			})
			saw := ""
			n.calls.Fault = func(int, string) runnertest.Fault {
				if saw == "" && n.hub.PRs() > 0 {
					saw = n.remote.Head(runnertest.Branch("WL-1"))
					act(n)
					n.remote.Land(runnertest.Commit{Msg: "Theirs", Files: map[string]string{"secret/a.txt": "theirs"}})
				}
				return runnertest.None
			}
			n.play()
			want := strings.ReplaceAll(says, "%s", saw[:10]) + ": nothing has changed since but the default branch under it."
			if more {
				want = strings.ReplaceAll(says, "%s", saw[:10]) + ": look at what has changed since."
			}
			if a := n.attempt("WL-1"); a.ParkReason != model.ParkReview || !strings.Contains(a.Note, want) {
				t.Errorf("more %t: it came to %s %q, and not %q\n%s", more, a.ParkReason, a.Note, want, n.story())
			}
		}
	}
}

// TestHandOver leaves what a person gets ready when it is whole and its checks
// have passed, and says why it is a draft when it is not.
func TestHandOver(t *testing.T) {
	secret := func(spec runner.Spec) runnertest.Script {
		s := good(spec)
		s.Last = func(dir string) {
			runnertest.Write(dir, "secret/a.txt", string(spec.Agent.Purpose))
			runnertest.CommitAll(dir, "Do "+spec.Task)
		}
		return s
	}
	red := func(runnertest.Head) run.Check { return run.Check{Conclusion: "failure", Log: "--- FAIL: TestIt"} }
	for what, tc := range map[string]struct {
		script func(runner.Spec) runnertest.Script
		set    func(n *night)
		why    string // empty when it is ready
	}{
		"it needs a review": {script: secret},
		"the run may not merge": {script: good, set: func(n *night) {
			n.server.Change(func(r *model.Run) { r.Limits.MayMerge = false })
		}},
		"GitHub does not make it ready": {script: secret, set: func(n *night) { n.hub.NoReady = true }, why: "GitHub did not make it ready"},
		"its checks fail":               {script: secret, set: func(n *night) { n.hub.Checks = red }, why: "its checks have not passed"},
		"its repair gives up": {why: "its last agent did not finish", set: func(n *night) { n.hub.Checks = red }, script: func(spec runner.Spec) runnertest.Script {
			s := secret(spec)
			if spec.Agent.Purpose == model.AgentRepair {
				s.Last, s.Result = nil, &runner.Result{Outcome: model.AgentBlocked, Note: "I cannot."}
			}
			return s
		}},
	} {
		n := one(t, nil, tc.script)
		if tc.set != nil {
			tc.set(n)
		}
		n.play()
		a := n.attempt("WL-1")
		prs, _ := n.hub.Look()
		if a.State != model.AttemptParked || prs[0].Draft != (tc.why != "") || tc.why != "" && !strings.Contains(a.Note, "#1 is still a draft, because "+tc.why) || tc.why == "" && strings.Contains(a.Note, "draft") {
			t.Errorf("%s: a draft: %t, %s %q\n%s", what, prs[0].Draft, a.ParkReason, a.Note, n.story())
		}
	}
}

// TestDraftAgain does not merge what a person makes a draft once the run has made
// it ready, or what an earlier run left ready.
func TestDraftAgain(t *testing.T) {
	for what, n := range map[string]*night{"its own": one(t, nil, good), "of an earlier run": finishedBefore(t)} {
		if what == "its own" {
			n.calls.Fault = func(_ int, name string) runnertest.Fault {
				if name == "github.Merge" {
					n.hub.SetDraftAs(1, true)
				}
				return runnertest.None
			}
		} else {
			n.hub.SetDraftAs(1, true)
		}
		n.play()
		a := n.server.Record().Attempts[0]
		if prs, _ := n.hub.Look(); a.ParkReason != model.ParkTaken || prs[0].Merged || !prs[0].Draft || !strings.Contains(a.Note, "draft") {
			t.Errorf("%s: it came to %s %s %q\n%s", what, a.State, a.ParkReason, a.Note, n.story())
		}
	}
}

// TestOwnersAreAskedOnceItIsReady looks at a pull request once more before it
// merges it: GitHub asks the owners of its files only then.
func TestOwnersAreAskedOnceItIsReady(t *testing.T) {
	for _, queue := range []bool{true, false} {
		n := one(t, nil, good)
		n.hub.Queue, n.hub.Owners = queue, true
		n.play()
		if a := n.attempt("WL-1"); a.ParkReason != model.ParkReview || n.calls.Count("github.Merge") > 0 {
			t.Errorf("queue %t: it came to %s %s\n%s", queue, a.State, a.ParkReason, n.story())
		}
	}
}

// TestDraftsWithoutChecks does not wait the whole night for checks that only
// start once a pull request is ready.
func TestDraftsWithoutChecks(t *testing.T) {
	n := one(t, nil, good)
	n.hub.SkipsDrafts = true
	n.play()
	a := n.attempt("WL-1")
	if waited := a.EndedAt.Sub(a.StartedAt); a.ParkReason != model.ParkReview || waited > time.Hour || !strings.Contains(a.Note, "may leave drafts out") || !strings.Contains(a.Note, "#1 is still a draft") {
		t.Errorf("after %s it came to %s %q\n%s", waited, a.ParkReason, a.Note, n.story())
	}
}

// TestHerOrderIsNotTheRuns tells an order of alice from the run's own while #1
// has to wait for another task: only the run's note of what it asked for counts.
func TestHerOrderIsNotTheRuns(t *testing.T) {
	n := one(t, nil, good)
	n.hub.Queue = true
	n.until(func() bool { return n.attempt("WL-1").PRNumber != 0 })
	n.server.Hold("WL-1", "WL-9")
	ordered := false
	n.calls.Fault = func(int, string) runnertest.Fault {
		if !ordered && n.clock.Now().Minute() > 20 {
			ordered = true
			n.orders("alice")
		}
		return runnertest.None
	}
	n.play()
	if a := n.attempt("WL-1"); a.ParkReason != model.ParkWaits || !strings.Contains(a.Note, "#1 was in the merge queue as it was at ") || !strings.Contains(a.Note, "the run took that back") {
		t.Errorf("it came to %s %s %q\n%s", a.State, a.ParkReason, a.Note, n.story())
	}
}

// TestOldStateFile goes on with what a runner wrote down that could take a push
// back.
func TestOldStateFile(t *testing.T) {
	n := one(t, nil, good)
	n.start()
	n.until(func() bool { return n.hub.PRs() > 0 && n.attempt("WL-1").PRNumber != 0 })
	n.r.Close()
	file := filepath.Join(n.dir, "runs", "1", "state.json")
	raw, err := os.ReadFile(file) //nolint:gosec // a test's own directory
	if err != nil {
		t.Fatal(err)
	}
	head := n.remote.Head(runnertest.Branch("WL-1"))
	old := strings.Replace(string(raw), `"heads":`, `"shown": "`+head+`", "disarmed": "The order was taken back.", "back": {"from": "x", "to": "`+head+`", "order": "o", "tried": true}, "heads":`, 1)
	if old == string(raw) {
		t.Fatalf("the state is %s", raw)
	}
	if err := os.WriteFile(file, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	n.play()
	if a := n.attempt("WL-1"); a.State != model.AttemptLanded || a.Note != "" {
		t.Errorf("it came to %s %s %q\n%s", a.State, a.ParkReason, a.Note, n.story())
	}
}

// TestYes reads what people have said for a merge.
func TestYes(t *testing.T) {
	const reviews = "GET " + repoPath + "/pulls/7/reviews"
	approval := func(login, state, at string) string {
		return `{"id":1,"state":"` + state + `","commit_id":"` + headSHA + `","user":{"login":"` + login + `","type":"User"},"submitted_at":"2026-01-02T0` + at + `:00:00Z"}`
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
		"an approval of an older commit": {func(h *hub) {
			h.reply[reviews] = "[" + strings.ReplaceAll(approval("alice", "APPROVED", "1"), headSHA, "older") + "]"
		}, runner.Yes{Number: 7, Open: true, HeadSHA: headSHA}},
		"a draft": {func(h *hub) {
			h.reply["GET "+repoPath+"/pulls/7"] = pullBody(`"state":"open","draft":true`)
		}, runner.Yes{Number: 7, Open: true, HeadSHA: headSHA, Draft: true}},
		"one that a person opened": {func(h *hub) {
			h.reply["GET "+repoPath+"/pulls/7"] = pullBody(`"state":"open","user":{"login":"carol"}`)
		}, runner.Yes{Number: 7, Open: true, HeadSHA: headSHA, OpenedBy: "carol"}},
		"one that another App opened": {func(h *hub) {
			h.reply["GET "+repoPath+"/pulls/7"] = pullBody(`"state":"open","user":{"login":"another-app[bot]"}`)
		}, runner.Yes{Number: 7, Open: true, HeadSHA: headSHA, OpenedBy: "another-app[bot]"}},
		"one that nobody opened": {func(h *hub) {
			h.reply["GET "+repoPath+"/pulls/7"] = pullBody(`"state":"open","user":null`)
		}, runner.Yes{Number: 7, Open: true, HeadSHA: headSHA, OpenedBy: "somebody"}},
		"one that a person with the runner's login opened": {func(h *hub) {
			h.reply["POST /graphql"] = `{"data":{"viewer":{"login":"carol"}}}`
			h.reply["GET "+repoPath+"/pulls/7"] = pullBody(`"state":"open","user":{"login":"carol"}`)
		}, runner.Yes{Number: 7, Open: true, HeadSHA: headSHA}},
		"in the queue": {func(h *hub) {
			h.reply["GET "+repoPath+"/rules/branches/main"] = `[{"type":"merge_queue","parameters":{"merge_method":"SQUASH"}}]`
			h.reply["GET "+repoPath+"/issues/7/events"] = `[{"event":"added_to_merge_queue"},{"event":"removed_from_merge_queue"},{"event":"added_to_merge_queue"}]`
		}, runner.Yes{Number: 7, Open: true, HeadSHA: headSHA, Queued: true}},
	} {
		t.Run(what, func(t *testing.T) {
			h := newHub(t)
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

// TestSetDraft makes a pull request a draft or ready, and hears it when GitHub
// does not allow that.
func TestSetDraft(t *testing.T) {
	const pull, post = "GET " + repoPath + "/pulls/7", "POST /graphql"
	const order = `,"auto_merge":{"enabled_by":{"login":"alice"}}`
	for what, tc := range map[string]struct {
		is    string // the pull request
		draft bool
		asks  string // what is sent; empty for nothing
		set   func(h *hub)
		ok    bool
	}{
		"a ready one becomes a draft":           {is: `"state":"open"` + order, draft: true, asks: "convertPullRequestToDraft", ok: true},
		"a draft becomes ready":                 {is: `"state":"open","draft":true`, asks: "markPullRequestReadyForReview", ok: true},
		"it is a draft":                         {is: `"state":"open","draft":true`, draft: true, ok: true},
		"it is a draft, and an order stands":    {is: `"state":"open","draft":true` + order, draft: true, asks: "disablePullRequestAutoMerge", ok: true},
		"it is ready":                           {is: `"state":"open"`, ok: true},
		"it is closed":                          {is: `"state":"closed"`},
		"GitHub does not allow it":              {is: `"state":"open"`, draft: true, asks: "convertPullRequestToDraft", set: func(h *hub) { h.reply[post] = `{"errors":[{"message":"Resource not accessible by integration"}]}` }},
		"no GraphQL for the credential it uses": {is: `"state":"open"`, draft: true, asks: "convertPullRequestToDraft", set: func(h *hub) { h.code[post] = http.StatusForbidden }},
	} {
		t.Run(what, func(t *testing.T) {
			h := newHub(t)
			h.reply[pull], h.reply[post] = pullBody(tc.is), `{"data":{}}`
			if tc.set != nil {
				tc.set(h)
			}
			if err := h.client("").SetDraft(t.Context(), 7, tc.draft); tc.ok != (err == nil) || !tc.ok && isRefused(err) != (tc.asks != "") {
				t.Errorf("GitHub says %v", err)
			}
			if sent := h.sent[post]; (tc.asks == "") != (sent == "") || !strings.Contains(sent, tc.asks) || sent != "" && !strings.Contains(sent, "PR_7") {
				t.Errorf("sent %q", sent)
			}
		})
	}
}

// TestSame tells a change that was only moved to a newer default branch from one
// that is another now.
func TestSame(t *testing.T) {
	const table = "db/1.sql"
	for what, tc := range map[string]struct {
		next func(o *origin, ws string)
		want bool
	}{
		"nothing": {want: true, next: func(*origin, string) {}},
		"a rebase, where others changed the same file": {want: true, next: func(o *origin, ws string) {
			o.push("main", map[string]string{"README.md": "zero\none\ntwo\nthree\n", "db/0.sql": "theirs\n"})
			sh(t, ws, "pull", "--quiet", "--rebase", o.url, "main")
		}},
		"a merge of the default branch": {want: true, next: func(o *origin, ws string) {
			o.push("main", map[string]string{"db/0.sql": "theirs\n"})
			sh(t, ws, "pull", "--quiet", "--no-rebase", "--no-edit", o.url, "main")
		}},
		"a file more": {next: func(_ *origin, ws string) {
			write(t, ws, "db/2.sql", "2\n")
			commit(t, ws, "Add 2")
		}},
		"another mode": {next: func(_ *origin, ws string) {
			sh(t, ws, "update-index", "--chmod=+x", table)
			sh(t, ws, "commit", "--quiet", "-m", "Make it run")
			sh(t, ws, "reset", "--quiet", "--hard")
		}},
		"a rebase and a line in another place": {next: func(o *origin, ws string) {
			o.push("main", map[string]string{"README.md": "zero\none\ntwo\nthree\n"})
			sh(t, ws, "pull", "--quiet", "--rebase", o.url, "main")
			write(t, ws, "README.md", "four\nzero\none\ntwo\nthree\n")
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
			now := save(t, o.repo, export(t, ws, base)).SHA
			for _, sha := range []string{"", now} {
				if same, err := o.repo.Same(t.Context(), task, shown, sha); err != nil || same != tc.want {
					t.Errorf("the same: %t, %v", same, err)
				}
			}
			if same, err := o.repo.Same(t.Context(), task, strings.Repeat("ab", 20), ""); err != nil || same {
				t.Errorf("a commit that is not here is the same: %t, %v", same, err)
			}
		})
	}
}
