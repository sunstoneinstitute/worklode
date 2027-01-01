package runner_test

import (
	"context"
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

// TestReviewStatus leaves the commit status of the review gate out of the checks,
// and says what it is only where GitHub merges nothing without it.
func TestReviewStatus(t *testing.T) {
	const passed = `{"state":"success","context":"worklode/review"}`
	for name, tc := range map[string]struct {
		rules, statuses  string
		job              string // what the one real check came to
		want, order, say string
	}{
		"required, and posted":                {requires("test", "worklode/review"), `[` + passed + `]`, "success", "test=success", "", "success"},
		"required, and refused":               {requires("test", "worklode/review"), `[{"state":"failure","context":"worklode/review"},` + passed + `]`, "success", "test=success", "", "failure"},
		"required, and not there yet":         {requires("test", "worklode/review"), ``, "success", "test=success", "", "pending"},
		"required, and waiting":               {requires("test", "worklode/review"), `[{"state":"pending","context":"worklode/review"}]`, "failure", "test=failure", "", "pending"},
		"only this one is required":           {requires("worklode/review"), `[{"state":"failure","context":"worklode/review"}]`, "success", "test=success", "", "failure"},
		"required beside the deploy order":    {requires("test", "worklode/review", "worklode/deploy-order"), `[` + passed + `]`, "success", "test=success", "pending", "success"},
		"not required, and refused":           {requires("test"), `[{"state":"failure","context":"worklode/review"}]`, "success", "test=success", "", ""},
		"nothing is required, and it waits":   {"", `[{"state":"pending","context":"worklode/review"}]`, "success", "test=success", "", ""},
		"nothing is required, and it refuses": {"", `[{"state":"failure","context":"worklode/review"}]`, "success", "test=success", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHub(t)
			commit := "GET " + repoPath + "/commits/" + headSHA
			if tc.rules != "" {
				h.reply["GET "+repoPath+"/rules/branches/main"] = tc.rules
			}
			if tc.statuses != "" {
				h.reply[commit+"/statuses"] = tc.statuses
			}
			h.reply[commit+"/check-runs"] = jobs(job(1, "test", tc.job, 5))
			h.now = h.now.Add(time.Hour)
			pr := h.pr(h.client(""))
			var got []string
			for _, c := range pr.Checks {
				got = append(got, fmt.Sprintf("%s=%s", c.Name, c.Conclusion))
			}
			if strings.Join(got, " ") != tc.want || !pr.ChecksDone || pr.DeployOrder != tc.order || pr.ReviewStatus != tc.say {
				t.Errorf("got %q, done %v, order %q, review %q; want %q, done, order %q, review %q", got, pr.ChecksDone, pr.DeployOrder, pr.ReviewStatus, tc.want, tc.order, tc.say)
			}
		})
	}
}

// gateNight is a night of one task in a project with a review gate. Each agent
// commits something new.
func gateNight(t *testing.T, mode string, script func(runner.Spec) runnertest.Script) *night {
	if script == nil {
		script = commits
	}
	n := one(t, nil, script)
	n.server.Gate = mode
	told(n)
	return n
}

// told shows in a prompt what an agent is told of requests, also with a check.
func told(n *night) {
	n.cfg.Prompt = func(p model.AgentPurpose, _ model.RunAttempt, c *run.Check, want *run.Requests) (string, error) {
		out := string(p)
		if c != nil {
			out += " of " + c.Name
		}
		if want != nil {
			for _, w := range want.Comments {
				out += "; " + w.By + ": " + strings.ReplaceAll(w.Text, "\n", " ")
			}
		}
		return out, nil
	}
}

func commits(spec runner.Spec) runnertest.Script {
	s := good(spec)
	s.Last = func(dir string) {
		runnertest.Write(dir, fmt.Sprintf("%s-%d.txt", spec.Task, spec.Agent.ID), string(spec.Agent.Purpose))
		runnertest.CommitAll(dir, "Do "+spec.Task)
	}
	return s
}

// idle commits nothing when it is a repair.
func idle(spec runner.Spec) runnertest.Script {
	s := commits(spec)
	if spec.Agent.Purpose == model.AgentRepair {
		s.Last = nil
	}
	return s
}

func (n *night) prompts(task string) (out []string) {
	for _, s := range n.startedFor(task) {
		out = append(out, s.Prompt)
	}
	return out
}

// untilReady plays until a pull request is what a reviewer looks at.
func (n *night) untilReady(number int64) {
	n.t.Helper()
	n.until(func() bool {
		if int(number) > n.hub.PRs() {
			return false
		}
		yes, err := n.hub.Yes(n.t.Context(), "", number)
		return err == nil && !yes.Draft
	})
}

// TestReviewGateNights plays a night against each thing that the gate can say,
// with and without a ruleset that asks for its status. Nothing merges without its
// approval, no verdict is an outage, and only what somebody asks for is paid for.
func TestReviewGateNights(t *testing.T) {
	const words = "repair; checker: > the line  Rename it."
	type ending struct {
		state   model.AttemptState
		reason  model.ParkReason
		repairs int
		note    string
	}
	for _, tt := range []struct {
		name     string
		person   bool // whether the run's own rules leave it to a person
		review   func(n *night)
		enforced ending
		advisory ending
	}{
		{"nobody looks", false, func(*night) {},
			ending{model.AttemptParked, model.ParkWaits, 0, "waits for its review: Waits for a review by checker"}, ending{state: model.AttemptLanded}},
		{"approved", false, func(n *night) { n.server.Approve(1, runnertest.Checker) },
			ending{state: model.AttemptLanded}, ending{state: model.AttemptLanded}},
		{"approved after a while", false, func(n *night) { n.minutes(12); n.server.Approve(1, runnertest.Checker) },
			ending{state: model.AttemptLanded}, ending{}},
		{"rejected, and approved after the repair", false, func(n *night) {
			n.server.Ask(1, runnertest.Checker, "Rename it.")
			n.minutes(1)
			n.until(func() bool { return len(n.attempt("WL-1").Agents) == 2 && !n.alive() })
			n.untilReady(1)
			n.server.Approve(1, runnertest.Checker)
		}, ending{state: model.AttemptLanded, repairs: 1}, ending{}},
		{"rejected in a thread that stays open", false, func(n *night) { n.server.Discuss(1, runnertest.Checker, "a.txt", 3, "Rename it.") },
			ending{model.AttemptParked, model.ParkWaits, 1, "waits for its review: Changes requested by checker"}, ending{state: model.AttemptLanded}},
		{"outdated", false, func(n *night) {
			n.hub.UpToDate = true
			n.server.Approve(1, runnertest.Checker)
			n.remote.Land(runnertest.Commit{Msg: "Theirs", Files: map[string]string{"theirs.txt": "x"}})
		}, ending{model.AttemptParked, model.ParkWaits, 0, "waits for its review: Every review is of an earlier commit"}, ending{}},
		{"the agent approves what a person must see", true, func(n *night) { n.server.Approve(1, runnertest.Checker) },
			ending{model.AttemptParked, model.ParkReview, 0, "it changes a table"}, ending{model.AttemptParked, model.ParkReview, 0, "it changes a table"}},
	} {
		for _, mode := range []string{"enforce", "advisory"} {
			for _, required := range []bool{false, true} {
				want := tt.enforced
				if mode == "advisory" {
					want = tt.advisory
				}
				if want.state == "" {
					continue
				}
				t.Run(fmt.Sprintf("%s/%s/required %t", tt.name, mode, required), func(t *testing.T) {
					n := gateNight(t, mode, nil)
					n.hub.NeedsReview = required
					if tt.person {
						n.cfg.Review = func(run.Diff) string { return "it changes a table" }
					}
					n.untilReady(1)
					tt.review(n)
					n.play2()
					a := n.attempt("WL-1")
					if a.State != want.state || a.ParkReason != want.reason || a.Repairs != want.repairs || a.Reruns+a.Restarts != 0 || !strings.Contains(a.Note, want.note) {
						t.Errorf("it came to\n%s\n%q", n.story(), a.Note)
					}
					if a.State == model.AttemptParked && (a.NeedsPerson == nil || (len(*a.NeedsPerson) > 0) != tt.person) {
						t.Errorf("the gate was told %v", a.NeedsPerson)
					}
					if yes, err := n.hub.Yes(t.Context(), "", 1); err != nil || yes.Draft {
						t.Errorf("it is still a draft (%v)", err)
					}
					if n.said("Trouble") {
						t.Errorf("it calls it trouble:\n%s", n.story())
					}
					if got := n.prompts("WL-1"); len(got) > 1 && !strings.HasSuffix(got[1], "Rename it.") || strings.Contains(tt.name, "thread") && len(got) > 1 && got[1] != words {
						t.Errorf("the agents were told %q", got)
					}
					if err := n.clean(); err != nil {
						t.Error(err)
					}
				})
			}
		}
	}
}

// TestNoReviewGate asks for no review, and says nothing about one.
func TestNoReviewGate(t *testing.T) {
	n := gateNight(t, "", nil)
	n.play()
	if a := n.attempt("WL-1"); a.State != model.AttemptLanded || a.NeedsPerson != nil || slices.Contains(n.calls.Names(), "server.GetReview") {
		t.Errorf("it came to %+v\n%s", a, n.story())
	}
}

// TestReasonsBeforeReady tells the gate whether a person has to see the change
// before a reviewer is asked to look at it, and again when that changes.
func TestReasonsBeforeReady(t *testing.T) {
	for _, why := range []string{"", "it changes a table"} {
		n := gateNight(t, "enforce", nil)
		n.cfg.Review = func(run.Diff) string { return why }
		asked := false
		n.calls.Fault = func(_ int, name string) runnertest.Fault {
			if name == "github.SetDraft" {
				a := n.attempt("WL-1")
				if asked = true; a.NeedsPerson == nil || strings.Join(*a.NeedsPerson, "") != why {
					t.Errorf("%q: it is made ready, and the gate knows %v", why, a.NeedsPerson)
				}
			}
			return runnertest.None
		}
		n.play()
		if !asked {
			t.Errorf("%q: it was never made ready:\n%s", why, n.story())
		}
	}
}

// TestReasonsGetLost loses each call that tells the server something in turn, for
// two passes. No change becomes ready before the server knows whether a person has to
// see it.
func TestReasonsGetLost(t *testing.T) {
	ready := 0
	for at := 1; at < 12; at++ {
		n := gateNight(t, "enforce", nil)
		calls := 0
		n.calls.Fault = func(_ int, name string) runnertest.Fault {
			switch name {
			case "github.SetDraft":
				if ready++; n.attempt("WL-1").NeedsPerson == nil {
					t.Errorf("call %d is lost, and it is made ready before the gate knows:\n%s", at, n.story())
				}
			case "server.UpdateAttempt":
				if calls++; calls == at || calls == at+1 {
					return runnertest.Fail
				}
			}
			return runnertest.None
		}
		n.play()
	}
	if ready < 11 {
		t.Errorf("only %d became ready", ready)
	}
}

// TestRejectedRightBeforeTheMerge asks for changes before every call that the
// runner makes once a change is approved. After it has read the run again it may
// not merge, and the change comes out of the queue. The server's refusal is no
// trouble.
func TestRejectedRightBeforeTheMerge(t *testing.T) {
	for _, queue := range []bool{false, true} {
		refused := false
		for at := 1; ; at++ {
			during := "" // the call at which somebody asked
			t.Run(fmt.Sprintf("queue %t, call %d", queue, at), func(t *testing.T) {
				n := gateNight(t, "enforce", nil)
				n.hub.Queue = queue
				n.untilReady(1)
				n.server.Approve(1, runnertest.Checker)
				calls, read, blind := 0, false, false
				n.calls.Fault = func(_ int, name string) runnertest.Fault {
					if calls++; calls == at && n.attempt("WL-1").State != model.AttemptMerged {
						during, blind = name, name == "github.Merge"
						n.server.Ask(1, runnertest.Checker, "Rename it.")
						return runnertest.None
					}
					switch {
					case during == "":
					case name == "server.Run":
						read = true
					case name == "github.Merge" && read && n.attempt("WL-1").Repairs == 0:
						t.Errorf("it asked for the merge although changes were asked for")
					case name == "github.Merge" && !read:
						blind = true
					case name == "server.UpdateAttempt" && !read:
						refused = true
					}
					return runnertest.None
				}
				n.until(func() bool { a := n.attempt("WL-1"); return a.EndedAt != nil || a.Repairs > 0 })
				if n.calls.Fault = nil; during == "" {
					return
				}
				if len(n.hub.Merges()) == 0 {
					n.until(func() bool { return n.attempt("WL-1").State == model.AttemptWaiting })
					n.untilReady(1)
					n.server.Approve(1, runnertest.Checker)
				}
				n.play2()
				if a := n.attempt("WL-1"); a.State != model.AttemptLanded || a.Repairs > 1 {
					t.Errorf("it came to\n%s", n.story())
				}
				if blind {
					return // it could not know, and GitHub refused
				}
				if n.said("Trouble") {
					t.Errorf("it calls it trouble:\n%s", n.story())
				}
				if p := n.calls.Problems(); len(p) > 0 {
					t.Error(p)
				}
			})
			if during == "" || t.Failed() {
				if at < 8 || !refused {
					t.Fatalf("only %d calls, and the server refused = %t", at, refused)
				}
				break
			}
		}
	}
}

// TestAsleepBeforeTheMerge: a machine that sleeps between its last look and the merge
// merges nothing on what it knew when it wakes up.
func TestAsleepBeforeTheMerge(t *testing.T) {
	for _, queue := range []bool{false, true} {
		n := gateNight(t, "enforce", nil)
		n.hub.Queue = queue
		n.untilReady(1)
		n.server.Approve(1, runnertest.Checker)
		asleep := false
		n.calls.Fault = func(_ int, name string) runnertest.Fault {
			if name == "github.Merge" && !asleep {
				asleep = true
				_ = n.clock.Sleep(t.Context(), 20*time.Minute)
				n.server.Ask(1, runnertest.Checker, "Rename it.")
			}
			return runnertest.None
		}
		n.until(func() bool { return n.attempt("WL-1").Repairs > 0 })
		n.untilReady(1)
		n.server.Approve(1, runnertest.Checker)
		n.play2()
		if a := n.attempt("WL-1"); a.State != model.AttemptLanded || a.Repairs != 1 {
			t.Errorf("queue %t: it came to\n%s", queue, n.story())
		}
		if p := n.calls.Problems(); len(p) > 0 {
			t.Errorf("queue %t: %v", queue, p)
		}
	}
}

// TestRequestIsPaidForOnce kills the runner at every call after somebody has asked
// for changes. One agent gets the words, whatever happens, and it is paid for once.
func TestRequestIsPaidForOnce(t *testing.T) {
	calls := 0
	for at := 0; at <= calls; at++ {
		n := gateNight(t, "enforce", nil)
		n.untilReady(1)
		n.server.Discuss(1, runnertest.Checker, "a.txt", 3, "Rename it.")
		before := len(n.calls.Names())
		if at > 0 {
			n.calls.Fault = func(k int, _ string) runnertest.Fault {
				if k == before+at {
					return runnertest.Kill
				}
				return runnertest.None
			}
		}
		n.play2()
		if at == 0 {
			calls = len(n.calls.Names()) - before
		}
		a, got := n.attempt("WL-1"), n.prompts("WL-1")
		if a.ParkReason != model.ParkWaits || a.Repairs != 1 || len(got) != 2 || !strings.Contains(got[1], "Rename it.") {
			t.Fatalf("killed at call %d of %d, the agents were told %q, and it came to\n%s", at, calls, got, n.story())
		}
		if err := n.clean(); err != nil {
			t.Error(err)
		}
	}
	if calls < 30 {
		t.Errorf("only %d calls", calls)
	}
}

// TestAnotherMachineKnowsWhatWasAnswered pays for no request again that the agent
// of a lost machine was given.
func TestAnotherMachineKnowsWhatWasAnswered(t *testing.T) {
	n := gateNight(t, "enforce", nil)
	n.untilReady(1)
	n.server.Discuss(1, runnertest.Checker, "a.txt", 3, "Rename it.")
	n.until(func() bool { a := n.attempt("WL-1"); return a.Repairs == 1 && a.State == model.AttemptWaiting })
	n.r.Close()
	n.r, n.dir = nil, t.TempDir()
	n.cfg.StateDir = n.dir
	_ = n.clock.Sleep(t.Context(), 40*time.Minute)
	n.start()
	n.play2()
	if a := n.attempt("WL-1"); a.Repairs != 1 || len(a.Agents) != 2 || a.State != model.AttemptParked || a.NeedsPerson == nil {
		t.Errorf("it came to %+v\n%s", a, n.story())
	}
}

// TestRequestWhileAnAgentWorks is new when it came after the agent began, even if
// that one then pushes, and is given to an agent that begins for another reason.
func TestRequestWhileAnAgentWorks(t *testing.T) {
	t.Run("after it began", func(t *testing.T) {
		n := gateNight(t, "enforce", nil)
		n.untilReady(1)
		n.server.Discuss(1, runnertest.Checker, "a.txt", 3, "Rename it.")
		n.until(func() bool { return n.attempt("WL-1").Repairs == 1 && n.alive() })
		n.minutes(2)
		n.server.Reply(1, runnertest.Checker, "And the test.")
		n.play2()
		got := n.prompts("WL-1")
		if a := n.attempt("WL-1"); a.Repairs != 2 || len(got) != 3 || strings.Contains(got[1], "And the test.") || !strings.Contains(got[2], "And the test.") || !strings.Contains(got[2], "Rename it.") {
			t.Errorf("the agents were told %q, and it came to\n%s", got, n.story())
		}
	})
	t.Run("before one that repairs a check", func(t *testing.T) {
		n := gateNight(t, "enforce", nil)
		n.hub.Checks = func(h runnertest.Head) run.Check {
			if h.Nth == 1 {
				return run.Check{Conclusion: "failure", Log: "--- FAIL: TestIt\n    WL-1-102.txt:1: no\n"}
			}
			return run.Check{}
		}
		n.until(func() bool { return n.attempt("WL-1").PRNumber != 0 })
		n.server.Discuss(1, "ann", "a.txt", 3, "Rename it.") // a person looks at drafts too
		n.play2()
		got := n.prompts("WL-1")
		if a := n.attempt("WL-1"); a.Repairs != 1 || len(got) != 2 || !strings.Contains(got[1], "ann: > the line  Rename it.") || a.ParkReason != model.ParkWaits {
			t.Errorf("the agents were told %q, and it came to\n%s\n%q", got, n.story(), a.Note)
		}
	})
}

// TestRequestInTheSecondOfAStart loses no request that comes right after the runner
// has read what an agent is told: the server compares whole seconds, and takes one
// of the same second as the agent's start for answered.
func TestRequestInTheSecondOfAStart(t *testing.T) {
	n := gateNight(t, "enforce", nil)
	n.untilReady(1)
	n.server.Discuss(1, runnertest.Checker, "a.txt", 3, "Rename it.")
	read := false
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		if read {
			n.calls.Fault = nil
			n.server.Discuss(1, "ann", "b.txt", 4, "And the test.")
		}
		read = name == "server.GetReview"
		return runnertest.None
	}
	n.play2()
	got := n.prompts("WL-1")
	if len(got) != 3 || strings.Contains(got[1], "And the test.") || !strings.Contains(got[2], "And the test.") {
		t.Errorf("the agents were told %q, and it came to\n%s", got, n.story())
	}
}

// TestRequestNobodyAnswered says that it is still open when no agent got to it, or
// none did anything about it.
func TestRequestNobodyAnswered(t *testing.T) {
	const open = "What checker asks for in Worklode is still open."
	dies := func(outcome model.AgentOutcome) func(runner.Spec) runnertest.Script {
		return func(spec runner.Spec) runnertest.Script {
			s := commits(spec)
			if spec.Agent.Purpose != model.AgentBuild {
				s.Last, s.Result = nil, nil
				if outcome != "" {
					s.Result = &runner.Result{Outcome: outcome, Note: "I cannot"}
				}
			}
			return s
		}
	}
	for name, tt := range map[string]struct {
		script func(runner.Spec) runnertest.Script
		reason model.ParkReason
		note   []string
	}{
		"it does nothing": {idle, model.ParkReview, []string{"No commit answers what checker asks for in Worklode.", open}},
		"it is blocked":   {dies(model.AgentBlocked), model.ParkBlocked, []string{open}},
		"it crashes":      {dies(""), model.ParkCrashed, []string{open}},
	} {
		t.Run(name, func(t *testing.T) {
			n := gateNight(t, "enforce", tt.script)
			n.untilReady(1)
			n.server.Discuss(1, runnertest.Checker, "a.txt", 3, "Rename it.")
			n.play2()
			a := n.attempt("WL-1")
			if a.ParkReason != tt.reason || a.Repairs != 1 {
				t.Errorf("it came to\n%s", n.story())
			}
			for _, w := range tt.note {
				if !strings.Contains(a.Note, w) {
					t.Errorf("%q is not in %q", w, a.Note)
				}
			}
			if a.NeedsPerson == nil || len(*a.NeedsPerson) == 0 {
				t.Errorf("an agent may approve it: %v", a.NeedsPerson)
			}
			if err := n.clean(); err != nil {
				t.Error(err)
			}
		})
	}
}

// TestRequestStillOpenWithoutGitHub says so too when GitHub does not answer as the
// run ends: the server says that it is open.
func TestRequestStillOpenWithoutGitHub(t *testing.T) {
	n := gateNight(t, "enforce", nil)
	n.untilReady(1)
	n.server.Discuss(1, runnertest.Checker, "a.txt", 3, "Rename it.")
	n.server.Stop()
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		if strings.HasPrefix(name, "github.") {
			return runnertest.Fail
		}
		return runnertest.None
	}
	n.play2()
	if a := n.attempt("WL-1"); a.EndedAt == nil || !strings.Contains(a.Note, "What checker asks for in Worklode is still open.") {
		t.Errorf("it came to\n%s\n%q", n.story(), a.Note)
	}
}

// TestRequestTakenBack starts no agent for a request that is gone when it would
// begin, and goes on with the change as it is.
func TestRequestTakenBack(t *testing.T) {
	n := gateNight(t, "enforce", nil)
	n.untilReady(1)
	n.server.Discuss(1, runnertest.Checker, "a.txt", 3, "Rename it.")
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		if name == "github.Yes" && len(n.attempt("WL-1").Agents) == 2 {
			n.calls.Fault = nil
			n.server.Resolve(1)
			n.server.Approve(1, runnertest.Checker)
		}
		return runnertest.None
	}
	n.play2()
	if a := n.attempt("WL-1"); a.State != model.AttemptLanded || len(n.startedFor("WL-1")) != 1 || len(a.Agents) != 2 || a.Agents[1].SpentMicros != 0 {
		t.Errorf("it came to\n%s", n.story())
	}
	if err := n.clean(); err != nil {
		t.Error(err)
	}
}

// TestNewRequestTakenBack starts no agent for the words that one was told already,
// when the new request is gone and an old one is still open.
func TestNewRequestTakenBack(t *testing.T) {
	n := gateNight(t, "enforce", nil)
	n.untilReady(1)
	n.server.Discuss(1, runnertest.Checker, "a.txt", 3, "Rename it.")
	n.until(func() bool { a := n.attempt("WL-1"); return a.Repairs == 1 && a.State == model.AttemptWaiting })
	n.untilReady(1)
	n.server.Ask(1, "ann", "And the test.")
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		if name == "github.Yes" && len(n.attempt("WL-1").Agents) == 3 {
			n.calls.Fault = nil
			n.server.Approve(1, "ann")
		}
		return runnertest.None
	}
	n.play2()
	if a := n.attempt("WL-1"); a.ParkReason != model.ParkWaits || len(n.startedFor("WL-1")) != 2 || len(a.Agents) != 3 || a.Agents[2].SpentMicros != 0 || strings.Contains(a.Note, "still open") {
		t.Errorf("the agents were told %q, and it came to\n%s\n%q", n.prompts("WL-1"), n.story(), a.Note)
	}
	if err := n.clean(); err != nil {
		t.Error(err)
	}
}

// TestWordsNobodyMayRead leaves a change to a person when the server does not show
// the runner what was asked for.
func TestWordsNobodyMayRead(t *testing.T) {
	n := gateNight(t, "enforce", nil)
	n.cfg.Server = noReviews{n.server}
	n.untilReady(1)
	n.server.Discuss(1, runnertest.Checker, "a.txt", 3, "Rename it.")
	n.play2()
	a := n.attempt("WL-1")
	if a.ParkReason != model.ParkBlocked || !strings.Contains(a.Note, "read review 1001") || !strings.Contains(a.Note, "still open") || len(n.startedFor("WL-1")) != 1 {
		t.Errorf("it came to\n%s\n%q", n.story(), a.Note)
	}
}

// TestAdvisoryGateHoldsNothing: the server's report says what it would have held.
func TestAdvisoryGateHoldsNothing(t *testing.T) {
	n := gateNight(t, "advisory", nil)
	n.hub.Queue = true
	n.until(func() bool { return n.attempt("WL-1").State == model.AttemptMerging })
	n.server.Ask(1, runnertest.Checker, "Rename it.")
	n.play2()
	if a := n.attempt("WL-1"); a.State != model.AttemptLanded || a.Repairs != 0 {
		t.Errorf("it came to\n%s", n.story())
	}
}

// TestAgentThatNeverBegan has done no work that another machine could miss.
func TestAgentThatNeverBegan(t *testing.T) {
	n := gateNight(t, "enforce", nil)
	n.untilReady(1)
	n.server.Ask(1, runnertest.Checker, "Rename it.")
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		if name == "github.SetDraft" {
			n.server.Approve(1, runnertest.Checker)
			n.calls.Fault = nil
		}
		return runnertest.None
	}
	n.until(func() bool { return n.said("so this agent does not start") })
	n.gone()
	n.hub.MergeAs(1)
	n.play()
	if a := n.attempt("WL-1"); a.State != model.AttemptLanded || len(a.Agents) != 2 || strings.Contains(a.Note, "its last agent") {
		t.Errorf("it says %q\n%s", a.Note, n.story())
	}
}

// TestUnreadChangeAtTheEnd: the run's time is up, and the runner cannot read the change
// any more. What it has told the gate of it holds for the hand-over too.
func TestUnreadChangeAtTheEnd(t *testing.T) {
	n := gateNight(t, "enforce", func(spec runner.Spec) runnertest.Script {
		s := good(spec)
		s.Last = func(dir string) {
			runnertest.Write(dir, "secret/a.txt", "a")
			runnertest.CommitAll(dir, "Do "+spec.Task)
		}
		return s
	})
	n.until(func() bool { return n.hub.PRs() == 1 })
	n.server.Change(func(r *model.Run) { r.Limits.ExpiresAt = n.clock.Now() })
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		if name == "repo.Diff" {
			return runnertest.Fail
		}
		return runnertest.None
	}
	n.r.Close()
	n.r = nil
	_ = n.clock.Sleep(t.Context(), 10*time.Minute) // its checks pass
	n.play()
	if a := n.attempt("WL-1"); a.ParkReason != model.ParkReview || !strings.Contains(a.Note, "it changes secret/a.txt") {
		t.Errorf("it is left as %q: %q\n%s", a.ParkReason, a.Note, n.story())
	}
}

// TestPersonsDraftStaysTheirs takes neither an approval nor a request in Worklode
// for leave to go on with it.
func TestPersonsDraftStaysTheirs(t *testing.T) {
	for what, say := range map[string]func(n *night){
		"approved": func(n *night) { n.server.Approve(1, runnertest.Checker) },
		"rejected": func(n *night) { n.server.Ask(1, runnertest.Checker, "Rename it.") },
	} {
		n := gateNight(t, "enforce", nil)
		n.untilReady(1)
		n.minutes(2)
		n.hub.SetDraftAs(1, true)
		say(n)
		_ = n.clock.Sleep(t.Context(), time.Minute)
		n.play2()
		if a := n.attempt("WL-1"); a.ParkReason != model.ParkTaken || len(a.Agents) != 1 || len(n.hub.Merges()) != 0 {
			t.Errorf("%s: it came to\n%s", what, n.story())
		}
		if yes, err := n.hub.Yes(t.Context(), "", 1); err != nil || !yes.Draft {
			t.Errorf("%s: it is not their draft any more (%v)", what, err)
		}
	}
}

// TestWaitingForReviewIsTakenUp lands a change that an earlier run left waiting for
// its review, with no agent, and leaves it waiting again when nobody has looked. The
// machine is a new one, and the server says when the last agent began.
func TestWaitingForReviewIsTakenUp(t *testing.T) {
	for name, tt := range map[string]struct {
		mode   string
		review func(n *night)
		state  model.AttemptState
		reason model.ParkReason
	}{
		"approved":                  {"enforce", func(n *night) { n.server.Approve(1, runnertest.Checker) }, model.AttemptLanded, ""},
		"nobody has looked":         {"enforce", func(*night) {}, model.AttemptParked, model.ParkWaits},
		"an answered thread stays":  {"enforce", func(n *night) { n.server.Discuss(1, runnertest.Checker, "a.txt", 1, "Rename it.") }, model.AttemptParked, model.ParkWaits},
		"advisory, and nobody has":  {"advisory", func(*night) {}, model.AttemptLanded, ""},
		"advisory, asked for since": {"advisory", func(n *night) { n.server.Ask(1, runnertest.Checker, "Rename it.") }, model.AttemptLanded, ""},
	} {
		t.Run(name, func(t *testing.T) {
			n := finishedBefore(t)
			n.server.Gate = tt.mode
			told(n)
			tt.review(n)
			_ = n.clock.Sleep(t.Context(), time.Minute)
			n.server.Began = map[string]time.Time{"WL-7": n.clock.Now()} // the words came before
			n.play()
			a := n.attempt("WL-7")
			if a.State != tt.state || a.ParkReason != tt.reason || len(a.Agents) != 0 {
				t.Errorf("it came to\n%s\n%q", n.story(), a.Note)
			}
			if tt.state == model.AttemptParked && (a.NeedsPerson == nil || len(*a.NeedsPerson) != 0) {
				t.Errorf("the gate was told %v", a.NeedsPerson)
			}
			if err := n.clean(); err != nil {
				t.Error(err)
			}
		})
	}
}

// TestAskedInWorklodeTheNextNight goes on with a pull request of an earlier run
// that somebody wants changed in Worklode, once.
func TestAskedInWorklodeTheNextNight(t *testing.T) {
	byBoth := func(first, second string) func(n *night) {
		return func(n *night) {
			n.server.Ask(1, first, "Rename it.")
			_ = n.clock.Sleep(n.t.Context(), time.Minute)
			n.server.Ask(1, second, "Rename it.")
		}
	}
	for name, tt := range map[string]struct {
		mode  string
		ask   func(n *night)
		began func(n *night) time.Time
		want  bool
		left  string // why a person has to approve it
	}{
		"asked":                 {"enforce", func(n *night) { n.server.Ask(1, runnertest.Checker, "Rename it.") }, nil, true, ""},
		"asked, advisory":       {"advisory", func(n *night) { n.server.Ask(1, runnertest.Checker, "Rename it.") }, nil, true, ""},
		"asked before the push": {"enforce", func(n *night) { n.server.Ask(1, runnertest.Checker, "Rename it.") }, func(n *night) time.Time { return n.clock.Now() }, false, ""},
		"approved":              {"enforce", func(n *night) { n.server.Approve(1, runnertest.Checker) }, nil, false, ""},
		"somebody else pushed": {"enforce", func(n *night) {
			n.remote.PushAs(runnertest.Branch("WL-7"), runnertest.Commit{Msg: "Mine"})
			n.server.Ask(1, runnertest.Checker, "Rename it.")
		}, nil, false, ""},
		"a person's draft": {"enforce", func(n *night) {
			n.server.Ask(1, runnertest.Checker, "Rename it.")
			n.hub.Disown(1)
		}, nil, false, ""},

		// Runs would repair it night after night, and nobody but a person may land it.
		"it needs a person, and the agent asks": {"enforce", func(n *night) { n.server.Ask(1, runnertest.Checker, "Rename it.") }, nil, false, "it adds a migration"},
		"it needs a person, who asks":           {"enforce", func(n *night) { n.server.Ask(1, "ann", "Rename it.") }, nil, true, "it adds a migration"},
		"it needs a person, and both ask":       {"enforce", byBoth("ann", runnertest.Checker), nil, true, "it adds a migration"},
		"it needs a person, whose words an agent had": {"enforce", byBoth("ann", runnertest.Checker), func(n *night) time.Time {
			return n.clock.Now().Add(-time.Minute)
		}, false, "it adds a migration"},
	} {
		t.Run(name, func(t *testing.T) {
			n := leftBefore(t, tt.left, commits)
			n.server.Gate = tt.mode
			told(n)
			n.hub.Edit(1, func(p *run.PullRequest) { p.ReviewOpen = false })
			n.server.Began = map[string]time.Time{"WL-7": n.clock.Now().Add(-2 * time.Hour)}
			tt.ask(n)
			if tt.began != nil {
				n.server.Began["WL-7"] = tt.began(n)
			}
			n.play()
			got := n.prompts("WL-7")
			if !tt.want {
				if len(got) != 0 {
					t.Errorf("its agents were told %q:\n%s", got, n.story())
				}
				return
			}
			want := "build; checker: Rename it."
			if tt.left != "" {
				want = "build; ann: Rename it."
			}
			if len(got) != 1 || !strings.HasPrefix(got[0], want) {
				t.Errorf("its agents were told %q:\n%s", got, n.story())
			}
			if a := n.attempt("WL-7"); tt.mode == "enforce" && a.ParkReason != model.ParkReview && a.ParkReason != model.ParkWaits || a.NeedsPerson == nil {
				t.Errorf("it came to\n%s", n.story())
			}
			if p := n.calls.Problems(); len(p) > 0 {
				t.Error(p)
			}
		})
	}
}

// TestHeldByADeploy: no approval lands a change that a failed deploy to dev holds, once
// the run is over and nobody waits for that deploy any more.
func TestHeldByADeploy(t *testing.T) {
	limits := runnertest.Limits()
	limits.MaxAgents = 3
	n := newNight(t, limits, func(spec runner.Spec) runnertest.Script {
		s := commits(spec)
		s.Takes = map[string]time.Duration{"WL-2": 40 * time.Minute, "WL-3": 45 * time.Minute}[spec.Task]
		return s
	}, "WL-1", "WL-2", "WL-3")
	n.server.Gate = "enforce"
	told(n)
	n.hub.Deploys = func(string, int) run.DeployState { return run.DeployFailed }
	approved := map[int64]bool{}
	n.start()
	if err := n.goOn(2000, func() bool {
		prs, _ := n.hub.Look()
		for _, p := range prs {
			if p.Open && !p.Draft && !approved[p.Number] {
				approved[p.Number] = true
				n.server.Approve(p.Number, runnertest.Checker)
			}
		}
		return false
	}); err != nil {
		t.Fatal(err)
	}
	a := n.attempt("WL-3")
	if a.State != model.AttemptParked || a.Gate.State != "needs_person" || !strings.Contains(strings.Join(*a.NeedsPerson, " "), "deploy to dev of WL-") {
		t.Errorf("it came to\n%s\nand the gate says %+v", n.story(), a.Gate)
	}
	if err := n.clean(); err != nil {
		t.Error(err)
	}
}

// noReviews is a server that lets the runner read no review.
type noReviews struct{ *runnertest.Server }

func (noReviews) GetReview(context.Context, int64) (model.Review, []byte, error) {
	return model.Review{}, nil, errors.New("403 forbidden")
}
