package runner_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/runnertest"
)

const (
	theirDraft  = "a person (somebody) made #1 a draft, so it is not to merge yet"
	howToGoOn   = "For another run to go on with it, request changes on it or name its task"
	nobodySaysW = "#1 is a draft, and GitHub does not say who made it one, so it is not to merge yet"
)

// moves is a night with one task, whose agents write a file of the default branch
// that something else has changed when they rebase.
func moves(t *testing.T) (n *night) {
	n = one(t, nil, func(spec runner.Spec) runnertest.Script {
		s := good(spec)
		s.Last = func(dir string) {
			text := "mine"
			if spec.Agent.Purpose == model.AgentRebase {
				runnertest.Move(dir, n.remote)
				text = "both"
			}
			runnertest.Write(dir, "same.txt", text)
			runnertest.CommitAll(dir, "Do it")
		}
		return s
	})
	return n
}

// TestTheirDraftIsLeftToThem has a person make the ready pull request a draft
// before each call there is from then on, queued or not, and mostly something
// lands that the change has to move onto. The run has asked for its merge or will
// do so.
func TestTheirDraftIsLeftToThem(t *testing.T) {
	for what, tc := range map[string]struct {
		file            string // that something else changes in that moment
		queue, oneLogin bool
		by              string
	}{
		"nothing else happens":           {},
		"it needs a rebase":              {file: "other.go"},
		"it conflicts":                   {file: "same.txt"},
		"in a queue":                     {queue: true},
		"in a queue and it needs a move": {queue: true, file: "same.txt"},
		"under the run's login":          {file: "other.go", oneLogin: true, by: "carol"},
	} {
		for at := 0; ; at++ {
			n, calls, did, head, when := moves(t), 0, false, "", time.Time{}
			n.hub.Queue, n.hub.UpToDate, n.hub.OneLogin = tc.queue, !tc.queue, tc.oneLogin
			n.calls.Fault = func(int, string) runnertest.Fault {
				prs, _ := n.hub.Look()
				if did || len(prs) == 0 || prs[0].Draft || !prs[0].Open {
					return runnertest.None
				}
				if calls++; calls > at {
					did, head, when = true, prs[0].HeadSHA, n.clock.Now()
					n.hub.SetDraftAs(1, true)
					if tc.file != "" {
						n.remote.Land(runnertest.Commit{Msg: "Theirs", Files: map[string]string{tc.file: "theirs"}})
					}
				}
				return runnertest.None
			}
			n.play()
			if !did {
				if at < 5 {
					t.Errorf("%s: only %d calls were made", what, calls)
				}
				break
			}
			prs, landings := n.hub.Look()
			a := n.attempt("WL-1")
			if len(landings) == 1 && landings[0].At.Sub(when) < 2*time.Minute { // before the run could look
				if !strings.Contains(a.Note, "#1 was a draft when it merged") {
					t.Errorf("%s, call %d: it merged as a draft, and the note says %q", what, at, a.Note)
				}
				continue
			}
			note := strings.Replace(theirDraft, "somebody", orThis(tc.by, "somebody"), 1)
			if len(landings) > 0 || !prs[0].Draft || prs[0].Queued || prs[0].HeadSHA != head || len(a.Agents) != 1 || a.ParkReason != model.ParkTaken || !strings.HasPrefix(a.Note, note) || strings.Count(a.Note, "a draft") != 1 {
				t.Errorf("%s, call %d: %d merges, a draft %t, queued %t, moved %t, %d agents: %s %q\n%s", what, at, len(landings), prs[0].Draft, prs[0].Queued, prs[0].HeadSHA != head, len(a.Agents), a.ParkReason, a.Note, n.story())
			}
			if err := n.clean(); err != nil {
				t.Errorf("%s, call %d: %v", what, at, err)
			}
		}
	}
}

func orThis(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// TestTheirDraftMergedFromTheQueue is a draft that GitHub merges although the run
// was told that it is out of the queue.
func TestTheirDraftMergedFromTheQueue(t *testing.T) {
	n := one(t, nil, good)
	n.hub.Queue, n.hub.TooLate = true, func() bool { return true }
	n.calls.Fault = func(int, string) runnertest.Fault {
		if prs, _ := n.hub.Look(); len(prs) > 0 && prs[0].Queued && !prs[0].Draft {
			n.hub.SetDraftAs(1, true)
		}
		return runnertest.None
	}
	n.play()
	a, end := n.attempt("WL-1"), n.server.Record().EndNote
	const says = "A person (somebody) had made #1 a draft, and it has merged since. Unless they did that themselves, look at what landed."
	if a.State != model.AttemptLanded || a.Note != says || !strings.HasPrefix(end, "WL-1: "+says) {
		t.Errorf("it came to %s, %q, and the run ends with %q\n%s", a.State, a.Note, end, n.story())
	}
}

// TestStillInTheQueue leaves a change to a person that does not leave the merge
// queue, although GitHub says so. The report must not say that nothing merges it.
func TestStillInTheQueue(t *testing.T) {
	n := one(t, nil, good)
	n.hub.Queue, n.hub.NoUnqueue = true, true
	n.hub.QueueTime = 12 * time.Hour
	n.calls.Fault = func(int, string) runnertest.Fault {
		if prs, _ := n.hub.Look(); len(prs) > 0 && prs[0].Queued && !prs[0].Draft {
			n.hub.SetDraftAs(1, true)
		}
		return runnertest.None
	}
	n.play()
	if a := n.attempt("WL-1"); a.ParkReason != model.ParkTaken || !strings.HasPrefix(a.Note, "It may still be in the merge queue: the run could not take it out. "+theirDraft) {
		t.Errorf("it came to %s, %q\n%s", a.ParkReason, a.Note, n.story())
	}
}

// before leaves the pull request of WL-7 open from an earlier run, and says how
// the next one comes by it.
func before(t *testing.T, how string, left func(*runnertest.Hub)) *night {
	n := newNight(t, runnertest.Limits(), good)
	branch := runnertest.Branch("WL-7")
	n.remote.PushAs(branch, runnertest.Commit{Msg: "Do WL-7", Files: map[string]string{"a.txt": "a"}})
	if _, err := n.hub.OpenPullRequest(t.Context(), branch, "Do WL-7", "", runner.Own{}); err != nil {
		t.Fatal(err)
	}
	p := model.RunPullRequest{Task: "WL-7", Repo: "o/r", Number: 1, Branch: branch, HeadSHA: n.remote.Head(branch), Since: n.clock.Now()}
	_ = n.clock.Sleep(t.Context(), time.Hour)
	left(n.hub)
	_ = n.clock.Sleep(t.Context(), time.Hour)
	switch how {
	case "sent back":
		n.server.Left = map[string]model.RunPullRequest{"it adds a migration": p}
		n.hub.Say(1, "ann", "rename a.txt", true)
	case "finished":
		n.server.Finished = append(n.server.Finished, p)
	case "named":
		n.server.Change(func(r *model.Run) { r.Limits.Tasks = []string{"WL-7"} })
		fallthrough
	default:
		n.server.HalfDone = append(n.server.HalfDone, p)
	}
	return n
}

// TestTheirDraftOutlivesTheRun is a draft that the run finds. It goes on with one
// that a run has left, and with a person's when somebody asks for work on it.
func TestTheirDraftOutlivesTheRun(t *testing.T) {
	ready := func(h *runnertest.Hub) { _ = h.SetDraft(t.Context(), 1, false) }
	again := func(h *runnertest.Hub) { ready(h); _ = h.SetDraft(t.Context(), 1, true) }
	theirs := func(h *runnertest.Hub) { ready(h); h.SetDraftAs(1, true) }
	shared := func(h *runnertest.Hub) { h.OneLogin = true; again(h) }
	for what, tc := range map[string]struct {
		how  string
		left func(*runnertest.Hub)
		goes bool // the run goes on with it
		note string
	}{
		"an unfinished one of a run that ended early": {"half done", func(*runnertest.Hub) {}, true, ""},
		"one that a run made a draft again to push":   {"half done", again, true, ""},
		"a ready one":                                          {"half done", ready, true, ""},
		"a person's":                                           {"half done", theirs, false, theirDraft},
		"a person's that was finished":                         {"finished", theirs, false, theirDraft},
		"a person's whose task the run names":                  {"named", theirs, true, ""},
		"a person's, and somebody requests changes":            {"sent back", theirs, true, "a review is open"},
		"one that anybody may have made, all with one login":   {"half done", shared, false, "a person (carol) made #1 a draft"},
		"the same, and the run opened it as a draft":           {"half done", func(h *runnertest.Hub) { h.OneLogin = true }, true, ""},
		"the same, and somebody asks for work":                 {"named", shared, true, ""},
		"a finished one that the earlier run could not finish": {"finished", func(*runnertest.Hub) {}, true, ""},
	} {
		n := before(t, tc.how, tc.left)
		n.play()
		a, prs := n.attempt("WL-7"), n.hub.PRs()
		shown, _ := n.hub.Look()
		started, moved := len(n.startedFor("WL-7")), a.Earlier != nil && a.HeadSHA != a.Earlier.HeadSHA
		switch {
		case !tc.goes && (a.ParkReason != model.ParkTaken || started != 0 || moved || !shown[0].Draft || shown[0].Merged || !strings.HasPrefix(a.Note, tc.note) || a.SpentMicros != 0):
			t.Errorf("%s: it came to %s %q with %d agents, a draft %t\n%s", what, a.ParkReason, a.Note, started, shown[0].Draft, n.story())
		case tc.goes && tc.how == "sent back" && (started != 1 || !moved || shown[0].Merged || shown[0].Draft || a.ParkReason != model.ParkReview || !strings.Contains(a.Note, "it adds a migration")):
			t.Errorf("%s: it came to %s %q with %d agents, a draft %t\n%s", what, a.ParkReason, a.Note, started, shown[0].Draft, n.story())
		case tc.goes && tc.how != "sent back" && a.State != model.AttemptLanded:
			t.Errorf("%s: it came to %s %s %q\n%s", what, a.State, a.ParkReason, a.Note, n.story())
		}
		if prs != 1 {
			t.Errorf("%s: %d pull requests", what, prs)
		}
	}
}

// TestRequestedChangesHoldTheMerge is a person's draft on which somebody
// requested changes. The run makes them, makes it ready, and does not merge it,
// although nothing else holds it.
func TestRequestedChangesHoldTheMerge(t *testing.T) {
	n := before(t, "half done", func(h *runnertest.Hub) {
		h.SetDraftAs(1, false)
		h.SetDraftAs(1, true)
		h.Say(1, "ann", "rename a.txt", true)
	})
	n.play()
	a, prs := n.attempt("WL-7"), n.hub.PRs()
	shown, _ := n.hub.Look()
	if prs != 1 || len(n.startedFor("WL-7")) != 1 || a.HeadSHA == a.Earlier.HeadSHA || shown[0].Merged || shown[0].Draft || a.ParkReason != model.ParkReview || !strings.Contains(a.Note, "a review is open on its pull request") {
		t.Errorf("it came to %s %s %q, a draft %t\n%s", a.State, a.ParkReason, a.Note, shown[0].Draft, n.story())
	}
}

// TestDiesAroundItsDraft kills the run at each call, once, and may replace the
// machine. The run's own drafts are not a person's then, and a person's not the
// run's.
func TestDiesAroundItsDraft(t *testing.T) {
	for _, gone := range []bool{false, true} {
		for at := 1; at <= 150; at++ {
			n, killed, their := moves(t), "", false
			n.hub.UpToDate = true
			landed := false
			n.calls.Fault = func(k int, name string) runnertest.Fault {
				if name == "github.Merge" && !landed { // so it is made a draft again
					landed = true
					n.remote.Land(runnertest.Commit{Msg: "Theirs", Files: map[string]string{"other.go": "theirs"}})
				}
				if k == at {
					killed = name
					return runnertest.Kill
				}
				return runnertest.None
			}
			n.playGone(gone)
			if killed == "" {
				break
			}
			if a := n.attempt("WL-1"); a.ParkReason == model.ParkTaken || strings.Contains(a.Note, "person (") {
				t.Errorf("gone %t, killed at call %d (%s): it came to %s %q\n%s", gone, at, killed, a.ParkReason, a.Note, n.story())
			}

			n, killed = moves(t), ""
			n.hub.UpToDate = true
			landed = false
			n.calls.Fault = func(k int, name string) runnertest.Fault {
				if name == "github.Merge" && !landed {
					landed = true
					n.remote.Land(runnertest.Commit{Msg: "Theirs", Files: map[string]string{"other.go": "theirs"}})
				}
				if k == at {
					killed = name
					return runnertest.Kill
				}
				if killed != "" && !their { // while the run is dead
					if prs, _ := n.hub.Look(); len(prs) > 0 && prs[0].Open && !prs[0].Draft {
						their = true
						n.hub.SetDraftAs(1, true)
					}
				}
				return runnertest.None
			}
			n.playGone(gone)
			if a := n.attempt("WL-1"); their && (len(n.hub.Merges()) > 0 || a.ParkReason != model.ParkTaken || !strings.Contains(a.Note, theirDraft)) {
				t.Errorf("gone %t, killed at call %d (%s) before it was theirs: it came to %s %s %q\n%s", gone, at, killed, a.State, a.ParkReason, a.Note, n.story())
			}
		}
	}
}

// playGone plays on, and may replace the machine the first time it is killed.
func (n *night) playGone(gone bool) {
	n.start()
	for range 700 {
		done, killed, _ := n.pass()
		if killed {
			if gone {
				gone = false
				n.gone()
			}
			n.start()
			continue
		}
		if done {
			break
		}
		_ = n.clock.Sleep(n.t.Context(), time.Minute)
	}
	_ = n.clock.Sleep(n.t.Context(), time.Hour)
}

// TestSentBackAndLost is an order right before the push to a change that was sent
// back, and a machine that is lost with the push. Its successor does not know
// whether anything was pushed.
func TestSentBackAndLost(t *testing.T) {
	n := leftBefore(t, "its checks fail", func(spec runner.Spec) runnertest.Script {
		s := good(spec)
		if spec.Task == "WL-7" {
			s.Last = func(dir string) {
				runnertest.Write(dir, "secret/more.txt", "more")
				runnertest.CommitAll(dir, "More")
			}
		}
		return s
	})
	n.hub.Checks = func(h runnertest.Head) run.Check {
		if h.Nth == 1 && h.Branch == runnertest.Branch("WL-7") {
			return run.Check{Conclusion: "failure", Log: "--- FAIL: TestIt"}
		}
		return run.Check{}
	}
	n.hub.Say(1, "ann", "mend it", true)
	lost := false
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		if lost || name != "repo.Push" {
			return runnertest.None
		}
		lost = true
		n.orders("alice")
		return runnertest.Kill
	}
	n.playGone(true)
	_, landings := n.hub.Look()
	a := n.attempt("WL-7")
	for _, l := range landings {
		if n.remote.At(l.HeadSHA)["secret/more.txt"] != "" && !strings.Contains(n.server.Record().EndNote, "seen") {
			t.Errorf("merged unseen by %s. Note %q, end %q\n%s", l.By, a.Note, n.server.Record().EndNote, n.story())
		}
	}
	if strings.Contains(a.Note, "somebody else pushed") {
		t.Errorf("nobody else pushed, and it says %q", a.Note)
	}
}

// TestNoAnswer has one call never get an answer from some moment on, while all
// else on GitHub works. No attempt holds its money and its task all night.
func TestNoAnswer(t *testing.T) {
	for _, call := range []string{"github.Yes", "github.SetDraft", "github.Turned"} {
		for from := 1; from <= 5; from++ {
			n := repaired(t, "more.txt", false, nil)
			start, seen := n.clock.Now(), 0
			n.calls.Fault = func(_ int, name string) runnertest.Fault {
				if name == call && n.hub.PRs() > 0 {
					if seen++; seen >= from {
						return runnertest.Fail
					}
				}
				return runnertest.None
			}
			n.play()
			a := n.attempt("WL-1")
			if d := n.clock.Now().Sub(start); d > 4*time.Hour || strings.Contains(a.Note, "agent was lost") {
				t.Errorf("%s, from the %d. on: the run was open for %s, and it came to %s %s %q\n%s", call, from, d, a.State, a.ParkReason, a.Note, n.story())
			}
		}
	}
}

// TestOrderThatStands is one that GitHub does not let the run take back.
func TestOrderThatStands(t *testing.T) {
	n := repaired(t, "secret/more.txt", false, func(h *runnertest.Hub) {
		h.SetDraftAs(1, false)
		h.Arm(1, "alice")
		h.NoDraft = true
	})
	n.play()
	if prs, _ := n.hub.Look(); prs[0].Order == "" || !strings.Contains(n.attempt("WL-1").Note, "and the run could not take that back, so it may still merge") {
		t.Errorf("ordered by %q, and the note says %q", prs[0].Order, n.attempt("WL-1").Note)
	}
}

// TestNeverSilentAboutADraft loses the machine while its change is made a draft
// again, and lets it make none ready after that.
func TestNeverSilentAboutADraft(t *testing.T) {
	n := one(t, nil, good)
	n.hub.UpToDate = true
	landed, lost := false, false
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		if !landed && name == "github.Merge" {
			landed = true
			n.remote.Land(runnertest.Commit{Msg: "Theirs", Files: map[string]string{"other.go": "theirs"}})
		} else if landed && !lost && name == "github.SetDraft" {
			lost, n.hub.NoReady = true, true
			return runnertest.Kill
		}
		return runnertest.None
	}
	n.playGone(true)
	if prs, _ := n.hub.Look(); !lost || !prs[0].Open || !prs[0].Draft || !strings.Contains(n.attempt("WL-1").Note, "#1 is still a draft, because") {
		t.Errorf("#1 is a draft, and the note says %q\n%s", n.attempt("WL-1").Note, n.story())
	}
}

// TestClosedOverLostWork closes the pull request when the agent has finished its
// repair, and loses the machine with that.
func TestClosedOverLostWork(t *testing.T) {
	n, agents := repaired(t, "more.txt", false, nil), 0
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		if name == "server.ReportAgent" {
			if agents++; agents == 2 {
				n.hub.Close(1)
				return runnertest.Kill
			}
		}
		return runnertest.None
	}
	n.playGone(true)
	if a := n.attempt("WL-1"); a.ParkReason != model.ParkClosed || !strings.Contains(a.Note, "look at the machine that ran it") {
		t.Errorf("it came to %s, %q\n%s", a.ParkReason, a.Note, n.story())
	}
}

// TestTurned reads who made a pull request a draft last.
func TestTurned(t *testing.T) {
	event := func(what, who string, hour int) string {
		return fmt.Sprintf(`{"event":%q,"created_at":"2026-01-02T0%d:00:00Z","actor":{"login":%q,"type":"User"}}`, what, hour, who)
	}
	at := func(hour int) time.Time { return time.Date(2026, 1, 2, hour, 0, 0, 0, time.UTC) }
	const ours = "our-app[bot]"
	for what, tc := range map[string]struct {
		us, events string
		want       runner.Turned
	}{
		"nobody has": {ours, event("labeled", "ann", 1), runner.Turned{}},
		"the run, and then a person": {ours, event("convert_to_draft", ours, 1) + "," + event("ready_for_review", ours, 2) + "," + event("convert_to_draft", "ann", 3),
			runner.Turned{Draft: true, At: at(3), By: "ann"}},
		"a person, and then the run": {ours, event("convert_to_draft", "ann", 1) + "," + event("ready_for_review", "ann", 2) + "," + event("convert_to_draft", ours, 3) + "," + event("labeled", "ann", 4),
			runner.Turned{Draft: true, At: at(3), By: ours, Us: true}},
		"it is ready":       {ours, event("convert_to_draft", "ann", 1) + "," + event("ready_for_review", ours, 2), runner.Turned{At: at(2), By: ours, Us: true}},
		"a person's login":  {"ann", event("convert_to_draft", "ann", 1), runner.Turned{Draft: true, At: at(1), By: "ann", Us: true, Shared: true}},
		"nobody knows ours": {"", event("convert_to_draft", ours, 1), runner.Turned{Draft: true, At: at(1), By: ours, Shared: true}},
	} {
		t.Run(what, func(t *testing.T) {
			h := newHub(t)
			h.reply["POST /graphql"] = `{"data":{"viewer":{"login":"` + tc.us + `"}}}`
			h.reply["GET "+repoPath+"/issues/7/events"] = "[" + tc.events + "]"
			if got, err := h.client("").Turned(t.Context(), 7); err != nil || got != tc.want {
				t.Errorf("GitHub says %+v, %v", got, err)
			}
		})
	}
	t.Run("GitHub does not say", func(t *testing.T) {
		h := newHub(t)
		h.reply["GET "+repoPath+"/issues/7/events"], h.code["GET "+repoPath+"/issues/7/events"] = `{}`, http.StatusBadGateway
		if got, err := h.client("").Turned(t.Context(), 7); err == nil {
			t.Errorf("GitHub says %+v", got)
		}
	})
}
