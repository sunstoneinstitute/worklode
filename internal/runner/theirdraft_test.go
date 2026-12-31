package runner_test

import (
	"context"
	"errors"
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
	leftToThem = ". Make it ready if a run should go on with it"
	theirDraft = "#1 is a draft that somebody made" + leftToThem
	nobodySays = "#1 is a draft, and GitHub does not say who made it one" + leftToThem
	mergedSo   = " had made #1 a draft, and it has merged since. Unless they did that themselves, look at what landed."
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
				if !strings.HasPrefix(a.Note, orThis(tc.by, "somebody")+mergedSo) {
					t.Errorf("%s, call %d: it merged as a draft, and the note says %q", what, at, a.Note)
				}
				continue
			}
			note := strings.Replace(theirDraft, "somebody", orThis(tc.by, "somebody"), 1)
			if len(landings) > 0 || !prs[0].Draft || prs[0].Queued || prs[0].HeadSHA != head || len(a.Agents) != 1 || a.ParkReason != model.ParkTaken || !strings.HasPrefix(a.Note, note) || strings.Count(a.Note, "is a draft") != 1 {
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
	const says = "somebody" + mergedSo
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
	if a := n.attempt("WL-1"); a.ParkReason != model.ParkTaken || !strings.HasPrefix(a.Note, "It may still be in the merge queue: GitHub does not let the run take it out. "+theirDraft) {
		t.Errorf("it came to %s, %q\n%s", a.ParkReason, a.Note, n.story())
	}
}

// noEvents is a GitHub that lists nobody who made a pull request a draft, or
// ready.
type noEvents struct{ *runnertest.Hub }

func (noEvents) Turned(context.Context, int64) (runner.Turned, error) { return runner.Turned{}, nil }

// TestQueueNotListed has GitHub's list of events not show that the change is in the
// merge queue, where the run has put it. The run knows that itself, and takes it
// out before it leaves it to anybody.
func TestQueueNotListed(t *testing.T) {
	for what, tc := range map[string]struct {
		does func(*night)
		park model.ParkReason
	}{
		"a person makes it a draft": {func(n *night) { n.hub.SetDraftAs(1, true) }, model.ParkTaken},
		"somebody takes the task":   {func(n *night) { n.server.Change(func(r *model.Run) { r.Attempts[0].LeaseLost = true }) }, model.ParkTaken},
		"somebody requests changes": {func(n *night) { n.hub.Say(1, "ann", "not yet", true) }, model.ParkReview},
		"a person stops the run":    {func(n *night) { n.server.Stop() }, model.ParkStopped},
	} {
		for minutes := 0; minutes <= 6; minutes += 2 {
			for _, gone := range []bool{false, true} {
				n := one(t, nil, good)
				n.hub.Queue, n.hub.QueueTime, n.hub.Late = true, 90*time.Minute, func() bool { return true }
				if minutes%4 == 2 {
					n.cfg.GitHub = noEvents{n.hub}
				}
				failed := false
				n.calls.Fault = func(_ int, name string) runnertest.Fault {
					if failed || name != "github.Unqueue" {
						return runnertest.None
					}
					failed = true
					return runnertest.Fail
				}
				n.until(func() bool { return n.attempt("WL-1").State == model.AttemptMerging })
				n.minutes(minutes)
				if tc.does(n); gone && n.r != nil {
					n.gone()
					n.start()
				}
				if end := n.clock.Now().Add(time.Hour); n.r != nil {
					_ = n.goOn(300, func() bool { return n.clock.Now().After(end) })
				}
				prs, landings := n.hub.Look()
				if a := n.attempt("WL-1"); len(landings) > 0 || prs[0].Queued || a.ParkReason != tc.park && !gone {
					t.Errorf("%s after %d minutes, gone %t: %d merges, in the queue %t, %s %q\n%s", what, minutes, gone, len(landings), prs[0].Queued, a.ParkReason, a.Note, n.story())
				}
			}
		}
	}
}

// noWayOut refuses to take a pull request out of a merge queue that it is not in.
// Something that conflicts lands right before the first order to merge one, which it
// refuses too when it is told so.
type noWayOut struct {
	*runnertest.Hub
	lands   func() (first bool)
	refuses bool
}

func (h noWayOut) Unqueue(ctx context.Context, number int64) error {
	if prs, _ := h.Look(); !prs[number-1].Queued {
		return &runner.RefusedError{What: "take it out of the merge queue", Err: errors.New("Pull request is not eligible")} //nolint:staticcheck // GitHub's own words
	}
	return h.Hub.Unqueue(ctx, number)
}

func (h noWayOut) Merge(ctx context.Context, number int64, sha string, until time.Time) error {
	if h.lands() && h.refuses {
		return &runner.RefusedError{What: "put it in the merge queue", Err: errors.New("Pull request has merge conflicts")} //nolint:staticcheck // GitHub's own words
	}
	return h.Hub.Merge(ctx, number, sha, until)
}

// TestNotInTheQueue has the merge queue throw out what the run has put into it, or
// never take it. Then there is nothing to take it out of before the repair.
func TestNotInTheQueue(t *testing.T) {
	for _, refuses := range []bool{false, true} {
		n, landed := moves(t), false
		n.hub.Queue, n.cfg.GitHub = true, noWayOut{n.hub, func() bool {
			if landed {
				return false
			}
			landed = true
			n.remote.Land(runnertest.Commit{Msg: "Theirs", Files: map[string]string{"same.txt": "theirs"}})
			return true
		}, refuses}
		n.play()
		if a := n.attempt("WL-1"); a.State != model.AttemptLanded || len(a.Agents) != 2 {
			t.Errorf("never in there %t: it came to %s %q\n%s", refuses, a.State, a.Note, n.story())
		}
	}
}

// TestQueuedAndLate has a person make a draft of what the run has put into the merge
// queue, and GitHub list that late. The draft must not merge until then.
func TestQueuedAndLate(t *testing.T) {
	for _, queue := range []time.Duration{5 * time.Minute, 20 * time.Minute} {
		for _, late := range []time.Duration{0, 2 * time.Minute, 10 * time.Minute} {
			n, until := one(t, nil, good), time.Time{}
			n.hub.Queue, n.hub.QueueTime = true, queue
			n.hub.Late = func() bool { return n.clock.Now().Before(until) }
			n.calls.Fault = func(int, string) runnertest.Fault {
				if prs, _ := n.hub.Look(); until.IsZero() && len(prs) > 0 && prs[0].Queued {
					until = n.clock.Now().Add(late)
					n.hub.SetDraftAs(1, true)
				}
				return runnertest.None
			}
			n.play()
			if a := n.attempt("WL-1"); until.IsZero() || len(n.hub.Merges()) > 0 || a.Note != theirDraft {
				t.Errorf("a queue of %s, %s late: %d merges, and it came to %s %q\n%s", queue, late, len(n.hub.Merges()), a.ParkReason, a.Note, n.story())
			}
		}
	}
}

// TestPushesToOneInTheQueue has something land that conflicts with a change in the
// merge queue, which GitHub does not list there yet. It leaves the queue before the
// run pushes to it.
func TestPushesToOneInTheQueue(t *testing.T) {
	n, landed, late := moves(t), false, true
	n.hub.Queue, n.hub.QueueTime, n.hub.Late = true, 90*time.Minute, func() bool { return late }
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		prs, _ := n.hub.Look()
		late = late && !(landed && name == "github.SetDraft")
		if len(prs) > 0 && prs[0].Queued && !landed {
			landed = true
			n.remote.Land(runnertest.Commit{Msg: "Theirs", Files: map[string]string{"same.txt": "theirs"}})
		} else if landed && prs[0].Queued && (name == "github.SetDraft" || name == "launcher.Start" || name == "repo.Push") {
			t.Errorf("%s while it is in the merge queue", name)
		}
		return runnertest.None
	}
	n.play()
	if a := n.attempt("WL-1"); a.State != model.AttemptLanded {
		t.Errorf("it came to %s %q\n%s", a.State, a.Note, n.story())
	}
}

// TestMergesWhileItIsTakenOut is a draft that GitHub does not list in the merge
// queue, and merges although it says that the run has taken it out.
func TestMergesWhileItIsTakenOut(t *testing.T) {
	n := one(t, nil, good)
	n.cfg.GitHub, n.hub.Queue, n.hub.QueueTime = noEvents{n.hub}, true, 90*time.Minute
	n.hub.Late, n.hub.TooLate = func() bool { return true }, func() bool { return true }
	n.until(func() bool { return n.attempt("WL-1").State == model.AttemptMerging })
	n.hub.SetDraftAs(1, true)
	n.play2()
	if a := n.attempt("WL-1"); a.State != model.AttemptLanded || a.Note != "Somebody"+mergedSo {
		t.Errorf("%d merges, and it came to %s %q\n%s", len(n.hub.Merges()), a.State, a.Note, n.story())
	}
}

// TestPushedBeforeItIsReady has a person push to the pull request right before the
// run would make it ready.
func TestPushedBeforeItIsReady(t *testing.T) {
	n, did := one(t, nil, good), false
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		if !did && name == "github.Yes" && n.clock.Now().Minute() >= 19 { // its checks have passed
			did = true
			n.remote.PushAs(runnertest.Branch("WL-1"), runnertest.Commit{Msg: "Hers", Files: map[string]string{"hers.txt": "hers"}})
		}
		return runnertest.None
	}
	n.play()
	prs, _ := n.hub.Look()
	if a := n.attempt("WL-1"); !did || !prs[0].Draft || a.ParkReason != model.ParkTaken || strings.Contains(n.story(), "made #1 ready") {
		t.Errorf("draft %t, and it came to %s %q\n%s", prs[0].Draft, a.ParkReason, a.Note, n.story())
	}
}

// TestTheirsBeforeTheMerge has a person make the pull request ready during the push
// and a draft again right before the merge. Until then GitHub gives no answer to the
// look behind the push.
func TestTheirsBeforeTheMerge(t *testing.T) {
	n, landed, looks, asked := moves(t), false, 0, false
	n.hub.UpToDate = true
	var pushed time.Time
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		switch {
		case name == "github.Merge" && !landed:
			landed = true
			n.remote.Land(runnertest.Commit{Msg: "Theirs", Files: map[string]string{"new.txt": "theirs"}})
		case name == "github.Merge":
			asked = true
		case len(n.remote.Pushes()) < 2:
		case pushed.IsZero():
			pushed = n.clock.Now()
			n.hub.SetDraftAs(1, false)
			return runnertest.Fail // the look behind the push
		case name != "github.Yes":
		case n.clock.Now().Sub(pushed) < 8*time.Minute:
			return runnertest.Fail
		default:
			if looks++; looks == 1 {
				return runnertest.Fail
			}
			if looks == 2 {
				n.hub.SetDraftAs(1, true)
			}
		}
		return runnertest.None
	}
	n.play()
	if a := n.attempt("WL-1"); looks < 2 || asked || a.Note != theirDraft {
		t.Errorf("%d looks, asked to merge: %t, and it came to %s %q\n%s", looks, asked, a.ParkReason, a.Note, n.story())
	}
}

// TestTheirDraftMergesLater is one that has been left to its person, and merges
// while the run is still at work. Its note said that it is a draft.
func TestTheirDraftMergesLater(t *testing.T) {
	for who, note := range map[string]string{"somebody": theirDraft, "Somebody": nobodySays} {
		n := newNight(t, runnertest.Limits(), good, "WL-1", "WL-2")
		n.hub.Checks = func(h runnertest.Head) run.Check { // so that the run is still at work then
			if h.Branch == runnertest.Branch("WL-2") {
				return run.Check{Conclusion: "failure", Log: "--- FAIL: TestIt"}
			}
			return run.Check{}
		}
		n.hub.CheckTime = 40 * time.Minute
		if note == nobodySays {
			n.hub.Late = func() bool { return true }
		}
		drafted := false
		n.calls.Fault = func(int, string) runnertest.Fault {
			if prs, _ := n.hub.Look(); !drafted && len(prs) > 0 && prs[0].Open && !prs[0].Draft {
				drafted = true
				n.hub.SetDraftAs(1, true)
			}
			return runnertest.None
		}
		n.until(func() bool { return n.attempt("WL-1").State == model.AttemptParked })
		if a := n.attempt("WL-1"); !strings.HasPrefix(a.Note, note) {
			t.Errorf("the note says %q", a.Note)
		}
		n.hub.MergeAs(1)
		n.until(func() bool { return n.server.Record().EndedAt != nil })
		a, end := n.attempt("WL-1"), n.server.Record().EndNote
		if !strings.HasPrefix(a.Note, who+mergedSo) || strings.Contains(a.Note, leftToThem) || strings.Count(end, who+mergedSo) != 1 || !strings.HasPrefix(end, "WL-1: ") {
			t.Errorf("the note says %q, and the run ends with %q\n%s", a.Note, end, n.story())
		}
	}
}

// TestFasterThanTheRun has a person make the pull request a draft right before the
// run does something with it, after it has looked: it makes that a draft itself, or
// ready.
func TestFasterThanTheRun(t *testing.T) {
	for _, late := range []bool{false, true} {
		n, landed, did := moves(t), false, false
		n.hub.UpToDate = true
		if late {
			n.hub.Late = func() bool { return did }
		}
		n.calls.Fault = func(_ int, name string) runnertest.Fault {
			if name == "github.Merge" && !landed {
				landed = true
				n.remote.Land(runnertest.Commit{Msg: "Theirs", Files: map[string]string{"same.txt": "theirs"}})
			}
			if name == "github.SetDraft" && landed && !did {
				did = true
				n.hub.SetDraftAs(1, true)
			}
			return runnertest.None
		}
		n.play()
		if a := n.attempt("WL-1"); !did || a.ParkReason != model.ParkTaken || len(n.startedFor("WL-1")) != 1 || len(n.hub.Merges()) > 0 {
			t.Errorf("late %t: it came to %s %q with %d agents\n%s", late, a.ParkReason, a.Note, len(a.Agents), n.story())
		}
	}

	for _, oneLogin := range []bool{false, true} {
		n, did := one(t, nil, good), false
		n.cfg.GitHub, n.hub.OneLogin = noEvents{n.hub}, oneLogin
		n.calls.Fault = func(int, string) runnertest.Fault {
			if prs, _ := n.hub.Look(); !did && len(prs) > 0 && !prs[0].Draft {
				did = true
				n.hub.SetDraftAs(1, true)
			}
			return runnertest.None
		}
		n.play()
		if a := n.attempt("WL-1"); !did || a.Note != nobodySays || len(n.hub.Merges()) > 0 {
			t.Errorf("one login %t, right after the run made it ready: it came to %s %q\n%s", oneLogin, a.ParkReason, a.Note, n.story())
		}
	}

	n, polled, did := one(t, nil, good), 0, false
	n.calls.Fault = func(at int, name string) runnertest.Fault {
		prs, _ := n.hub.Look()
		switch {
		case did || len(prs) == 0 || n.clock.Now().Minute() < 19:
		case name == "github.PullRequest":
			polled = at
		case polled > 0 && !strings.HasPrefix(name, "github."):
			did = true
			n.hub.SetDraftAs(1, false)
			n.hub.SetDraftAs(1, true)
		}
		return runnertest.None
	}
	n.play()
	if a := n.attempt("WL-1"); !did || a.Note != theirDraft || len(n.hub.Merges()) > 0 {
		t.Errorf("before it makes it ready: it came to %s %q\n%s", a.ParkReason, a.Note, n.story())
	}
}

// oldHub answers the first look after each change of a draft by the run with what
// was before it.
type oldHub struct {
	*runnertest.Hub
	old  run.PullRequest
	left int
}

func (h *oldHub) SetDraft(ctx context.Context, number int64, draft bool) error {
	h.left = 1
	return h.Hub.SetDraft(ctx, number, draft)
}

func (h *oldHub) PullRequest(ctx context.Context, branch string, number int64) (*run.PullRequest, error) {
	pr, err := h.Hub.PullRequest(ctx, branch, number)
	if err != nil || pr == nil || !pr.Open {
		return pr, err
	}
	if h.left > 0 {
		h.left--
		now := *pr
		now.Draft, now.UpdatedAt = h.old.Draft, h.old.UpdatedAt
		return &now, nil
	}
	h.old = *pr
	return pr, nil
}

// TestOwnDraftOnAnOldAnswer has nobody but the run touch the pull request.
func TestOwnDraftOnAnOldAnswer(t *testing.T) {
	for _, oneLogin := range []bool{false, true} {
		n, landed := moves(t), false
		n.hub.UpToDate, n.hub.OneLogin = true, oneLogin
		n.cfg.GitHub = &oldHub{Hub: n.hub}
		n.calls.Fault = func(_ int, name string) runnertest.Fault {
			if !landed && name == "github.Merge" {
				landed = true
				n.remote.Land(runnertest.Commit{Msg: "Theirs", Files: map[string]string{"same.txt": "theirs"}})
			}
			return runnertest.None
		}
		n.play()
		if a := n.attempt("WL-1"); a.State != model.AttemptLanded {
			t.Errorf("one login %t: it came to %s %q\n%s", oneLogin, a.ParkReason, a.Note, n.story())
		}
	}
}

// slowHub is a GitHub whose clock is behind the runner's.
type slowHub struct {
	*runnertest.Hub
	by time.Duration
}

func (h slowHub) Turned(ctx context.Context, number int64) (runner.Turned, error) {
	last, err := h.Hub.Turned(ctx, number)
	if !last.At.IsZero() {
		last.At = last.At.Add(-h.by)
	}
	return last, err
}

// TestOwnDraftListedLate has GitHub list a moment late that the run has made its pull
// request a draft again, or by a clock that is behind. Nobody else touches it.
func TestOwnDraftListedLate(t *testing.T) {
	for _, oneLogin := range []bool{false, true} {
		for _, behind := range []time.Duration{0, 5 * time.Second, 5 * time.Minute} {
			n, landed, until := moves(t), false, time.Time{}
			n.hub.UpToDate, n.hub.OneLogin, n.cfg.GitHub = true, oneLogin, slowHub{n.hub, behind}
			n.hub.Late = func() bool { return n.clock.Now().Before(until) }
			n.calls.Fault = func(_ int, name string) runnertest.Fault {
				if name == "github.Merge" && !landed {
					landed = true
					n.remote.Land(runnertest.Commit{Msg: "Theirs", Files: map[string]string{"same.txt": "theirs"}})
				}
				if name == "github.SetDraft" && landed {
					until = n.clock.Now().Add(time.Second)
				}
				return runnertest.None
			}
			n.play()
			if a := n.attempt("WL-1"); a.State != model.AttemptLanded {
				t.Errorf("one login %t, a clock %s behind: it came to %s %q\n%s", oneLogin, behind, a.ParkReason, a.Note, n.story())
			}
		}
	}
}

// TestDraftAfterARefusal knows a person's draft under the login that they share
// with the run, when GitHub has refused the run to make one just before. What the
// run writes down before it asks must not stand after that.
func TestDraftAfterARefusal(t *testing.T) {
	n := one(t, nil, good)
	n.hub.OneLogin, n.hub.UpToDate = true, true
	n.untilReady(1)
	n.hub.NoDraft = true
	n.remote.Land(runnertest.Commit{Msg: "Theirs", Files: map[string]string{"theirs.txt": "x"}})
	asked := n.calls.Count("github.SetDraft")
	n.until(func() bool { return n.calls.Count("github.SetDraft") > asked })
	head := n.attempt("WL-1").HeadSHA
	n.hub.SetDraftAs(1, true)
	n.hub.NoDraft = false
	n.play2()
	if a := n.attempt("WL-1"); a.ParkReason != model.ParkTaken || n.remote.Head(runnertest.Branch("WL-1")) != head || len(n.hub.Merges()) != 0 {
		t.Errorf("it came to\n%s", n.story())
	}
	if yes, err := n.hub.Yes(t.Context(), "", 1); err != nil || !yes.Draft {
		t.Errorf("it is not their draft any more (%v)", err)
	}
}

// TestOpenedBySomebodyElse has GitHub fail to open the pull request that the run
// asks for, once. A person sees its branch and opens one, which is theirs.
func TestOpenedBySomebodyElse(t *testing.T) {
	for _, draft := range []bool{false, true} {
		for _, fault := range []runnertest.Fault{runnertest.Fail, runnertest.Kill, runnertest.None} {
			n, did := one(t, nil, good), false
			n.calls.Fault = func(_ int, name string) runnertest.Fault {
				if did || name != "github.OpenPullRequest" {
					return runnertest.None
				}
				did = n.hub.OpenAs(runnertest.Branch("WL-1"), "carol's", draft)
				return fault
			}
			n.start()
			n.play2()
			prs, landings := n.hub.Look()
			a := n.attempt("WL-1")
			if len(prs) != 1 || len(landings) > 0 || prs[0].Title != "carol's" || prs[0].Draft != draft || a.ParkReason != model.ParkTaken || !strings.HasPrefix(a.Note, "carol opened #1 for its branch, so a run leaves it to them") || len(n.startedFor("WL-1")) != 1 {
				t.Errorf("draft %t, %v: %d merges of %+v, and it came to %s %q\n%s", draft, fault, len(landings), prs, a.ParkReason, a.Note, n.story())
			}
			if n.remote.At(prs[0].HeadSHA)["WL-1/a.go"] == "" && len(n.remote.At(prs[0].HeadSHA)) == 0 {
				t.Errorf("draft %t, %v: the work of the run is not on its branch", draft, fault)
			}
		}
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
// that a run has left, and never with a person's, whatever it is asked.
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
		"a person's whose task the run names":                  {"named", theirs, false, theirDraft},
		"a person's, and somebody requests changes":            {"sent back", theirs, false, theirDraft},
		"one that a run left, and somebody requests changes":   {"sent back", again, true, "a review is open"},
		"one that anybody may have made, all with one login":   {"half done", shared, false, "#1 is a draft that carol made" + leftToThem},
		"the same, and the run opened it as a draft":           {"half done", func(h *runnertest.Hub) { h.OneLogin = true }, true, ""},
		"the same, and somebody asks for work":                 {"named", shared, false, "#1 is a draft that carol made" + leftToThem},
		"one that a person opened":                             {"half done", func(h *runnertest.Hub) { h.Disown(1) }, false, "carol opened #1 for its branch, so a run leaves it to them"},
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

// TestNamedAndTheirs names two tasks for a run that does one at a time. It says at
// once that a person has the second one.
func TestNamedAndTheirs(t *testing.T) {
	n := before(t, "sent back", func(h *runnertest.Hub) { h.SetDraftAs(1, false); h.SetDraftAs(1, true) })
	n.server.Change(func(r *model.Run) { r.Limits.Tasks = []string{"WL-1", "WL-7"} })
	n.start()
	if _, _, err := n.pass(); err != nil {
		t.Fatal(err)
	}
	if said := strings.Join(n.lines(), "\n"); strings.Count(said, "WL-7: "+theirDraft+".") != 1 {
		t.Errorf("it says %s", said)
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
			if a := n.attempt("WL-1"); a.ParkReason == model.ParkTaken || strings.Contains(a.Note, leftToThem) {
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

// TestClosedOverLostWork has a person close the pull request, or make it their draft,
// when the agent has finished its repair, and loses the machine with that.
func TestClosedOverLostWork(t *testing.T) {
	for reason, does := range map[model.ParkReason]func(*runnertest.Hub){
		model.ParkClosed: func(h *runnertest.Hub) { h.Close(1) },
		model.ParkTaken:  func(h *runnertest.Hub) { h.SetDraftAs(1, false); h.SetDraftAs(1, true) },
	} {
		n, agents := repaired(t, "more.txt", false, nil), 0
		n.calls.Fault = func(_ int, name string) runnertest.Fault {
			if name == "server.ReportAgent" {
				if agents++; agents == 2 {
					does(n.hub)
					return runnertest.Kill
				}
			}
			return runnertest.None
		}
		n.playGone(true)
		if a := n.attempt("WL-1"); a.ParkReason != reason || !strings.Contains(a.Note, "look at the machine that ran it") {
			t.Errorf("it came to %s, %q\n%s", a.ParkReason, a.Note, n.story())
		}
	}
}

// TestTurned reads who made a pull request a draft last.
func TestTurned(t *testing.T) {
	event := func(what, who string, hour int) string {
		return fmt.Sprintf(`{"event":%q,"created_at":"2026-01-02T0%d:00:00Z","actor":{"login":%q,"type":"User"}}`, what, hour, who)
	}
	at := func(hour int) time.Time { return time.Date(2026, 1, 2, hour, 0, 0, 0, time.UTC) }
	const ours = ourApp
	for what, tc := range map[string]struct {
		us, events string
		want       runner.Turned
	}{
		"nobody has": {ours, event("labeled", "ann", 1), runner.Turned{}},
		"the run, and then a person": {ours, event("convert_to_draft", ours, 1) + "," + event("ready_for_review", ours, 2) + "," + event("convert_to_draft", "ann", 3),
			runner.Turned{Draft: true, At: at(3), By: "ann"}},
		"a person, and then the run": {ours, event("convert_to_draft", "ann", 1) + "," + event("ready_for_review", "ann", 2) + "," + event("convert_to_draft", ours, 3) + "," + event("labeled", "ann", 4),
			runner.Turned{Draft: true, At: at(3), By: ours, Us: true}},
		"it is ready":      {ours, event("convert_to_draft", "ann", 1) + "," + event("ready_for_review", ours, 2), runner.Turned{At: at(2), By: ours, Us: true}},
		"a person's login": {"ann", event("convert_to_draft", "ann", 1), runner.Turned{Draft: true, At: at(1), By: "ann", Us: true, Shared: true}},
		"another App":      {"new-app[bot]", event("convert_to_draft", ours, 1), runner.Turned{Draft: true, At: at(1), By: ours}},
		"one who is gone":  {ours, `{"event":"convert_to_draft","created_at":"2026-01-02T01:00:00Z","actor":null}`, runner.Turned{Draft: true, At: at(1), By: "?"}},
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
	t.Run("on a page that was not there before", func(t *testing.T) {
		// A full page stays the same when the next one begins, and so does its
		// ETag. Only the Link header tells of the next one.
		h, more := newHub(t), false
		page := "[" + strings.TrimSuffix(strings.Repeat(event("labeled", "ann", 1)+",", 100), ",") + "]"
		h.extra = func(w http.ResponseWriter, r *http.Request) bool {
			switch {
			case !strings.HasSuffix(r.URL.Path, "/issues/7/events"):
				return false
			case r.URL.Query().Get("page") == "2":
				fmt.Fprintf(w, "[%s]", event("convert_to_draft", "ann", 3))
				return true
			case more:
				w.Header().Set("Link", fmt.Sprintf(`<%s%s/issues/7/events?per_page=100&page=2>; rel="next"`, h.srv.URL, repoPath))
			}
			if w.Header().Set("ETag", `"1"`); r.Header.Get("If-None-Match") == `"1"` {
				w.WriteHeader(http.StatusNotModified)
				return true
			}
			fmt.Fprint(w, page)
			return true
		}
		g := h.client("")
		if got, err := g.Turned(t.Context(), 7); err != nil || got.Draft {
			t.Fatalf("GitHub says %+v, %v", got, err)
		}
		more = true
		if got, err := g.Turned(t.Context(), 7); err != nil || !got.Draft || got.By != "ann" {
			t.Errorf("GitHub says %+v, %v", got, err)
		}
	})
}
