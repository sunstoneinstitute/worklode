package sim

import (
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// TestCouldSee asks nothing of a runner that is away, has only just started or
// has no network.
func TestCouldSee(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 20, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		awake, lossEnds time.Duration // from t0; awake below zero is away
		left            time.Duration
		now             time.Duration
		want            bool
	}{
		"at work":          {now: 2 * time.Minute, want: true},
		"left by itself":   {awake: -1, left: time.Minute, now: time.Hour, want: true},
		"left before that": {awake: -1, left: -time.Minute, now: time.Hour},
		"too short":        {now: time.Minute},
		"away":             {awake: -1, now: time.Hour},
		"just back":        {awake: 9 * time.Minute, now: 10 * time.Minute},
		"back for long":    {awake: 5 * time.Minute, now: 10 * time.Minute, want: true},
		"no network":       {lossEnds: time.Hour, now: 10 * time.Minute},
		"network for long": {lossEnds: 5 * time.Minute, now: 10 * time.Minute, want: true},
	} {
		w := &World{now: t0.Add(c.now), leftAt: t0.Add(c.left), netLoss: map[string]time.Time{"github": t0.Add(c.lossEnds)}}
		w.awake = func() time.Time {
			if c.awake < 0 {
				return time.Time{}
			}
			return t0.Add(c.awake)
		}
		if got := w.couldSee(t0); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
}

// TestAskedAgainst counts only the last word of people who may write.
func TestAskedAgainst(t *testing.T) {
	pr := &PullRequest{said: []said{{by: "stranger", state: saidChanges}, {by: aWriter, state: saidChanges}}}
	if _, asked := pr.askedAgainst(); !asked {
		t.Error("a writer's request does not count")
	}
	pr.said = append(pr.said, said{by: aWriter, state: saidApproved})
	if _, asked := pr.askedAgainst(); asked {
		t.Error("it counts after that person has approved")
	}
}

// TestCheckMoment keeps scenarios to the moments that are played.
func TestCheckMoment(t *testing.T) {
	if err := checkMoment(Params{During: new(duringOpen), Then: new(thenServer)}); err != nil {
		t.Errorf("a call that fails after an order right after the push: %v", err)
	}
	for want, p := range map[string]Params{
		"":       {During: new(duringPush), Then: new(thenOpen)},
		"during": {During: new("lunch")},
		"then":   {During: new(duringPush), Then: new("lunch")},
		"goes":   {During: new(duringAsk), Then: new(thenOpen)},
	} {
		err := checkMoment(p)
		if (err == nil) != (want == "") || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
}

// TestBeginsWithUnseen: a report names such a merge before anything else.
func TestBeginsWithUnseen(t *testing.T) {
	first := "SIM-1: #4 merged just as the run pushed to it, so a person may not have seen that push. Look at what landed."
	unknown := "SIM-2: #5 has merged, and nobody here knows whether a person has seen the last push of the run. Look at what landed. " +
		"Nobody here knows whether the work that its last agent finished is in it: if not, look at the machine that ran it."
	for top, want := range map[string]bool{
		"":                                      false,
		first:                                   false,
		unknown + " no task is ready":           true,
		first + " " + unknown:                   true,
		"no task is ready. " + unknown:          false,
		"SIM-2: #5 merged. " + first:            false,
		strings.Replace(first, "-1:", "-2:", 1): true,
	} {
		if got := beginsWithUnseen(top, "SIM-2"); got != want {
			t.Errorf("%q: %v", top, got)
		}
	}
}

// TestAwake: a second runner that the server does not let drive the run is no
// runner who could have seen anything.
func TestAwake(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 20, 0, 0, 0, time.UTC)
	first, second := &seat{proc: &process{}}, &seat{proc: &process{}}
	n := &night{b: &backend{driver: first.proc, drivesFrom: t0}, seats: []*seat{first, second}}
	if got := n.awake(); !got.Equal(t0) {
		t.Errorf("the first drives, since %v", got)
	}
	if first.proc.dead = true; !n.awake().IsZero() {
		t.Error("the first is dead, and the second only waits")
	}
	n.b.driver, n.b.drivesFrom = second.proc, t0.Add(time.Hour)
	if got := n.awake(); !got.Equal(t0.Add(time.Hour)) {
		t.Errorf("the second has taken over, since %v", got)
	}
	if second.over = true; !n.awake().IsZero() {
		t.Error("the second has left")
	}
}

// TestDraft keeps to what GitHub does with a draft: it refuses to queue or arm
// one, a draft loses the order to merge it for good, and one in the queue stays.
func TestDraft(t *testing.T) {
	h := &Hub{w: &World{now: time.Now(), ctl: nobody{}}}
	pr := &PullRequest{number: 1, state: "open", draft: true}
	if h.arm(pr); pr.armed || h.enqueue(pr) == nil {
		t.Error("a draft was armed or queued")
	}
	h.setDraft(pr, false, aPerson)
	pr.armed = true
	if h.setDraft(pr, true, theRun); pr.armed || !pr.notYet.IsZero() || h.mergeable(pr) {
		t.Errorf("a draft of the run: %+v", pr)
	}
	if h.setDraft(pr, false, theRun); pr.armed {
		t.Error("the order came back")
	}
	h.queue = []*PullRequest{pr}
	if h.setDraft(pr, true, aPerson); len(h.queue) != 1 || pr.notYet.IsZero() || !h.mergeable(pr) {
		t.Errorf("a draft of a person in the queue: %+v", pr)
	}
}

// TestEvents keeps to GitHub's list of events: a pull request that was opened as
// a draft is not in it, it may be behind what the pull request itself shows, and
// it knows people by their login only.
func TestEvents(t *testing.T) {
	h := &Hub{w: &World{now: time.Now(), ctl: nobody{}}}
	pr := &PullRequest{number: 1, state: "open", draft: true}
	if got := h.listed(pr); got != (listed{}) {
		t.Errorf("opened as a draft: %+v", got)
	}
	h.setDraft(pr, false, theRun)
	if got := h.listed(pr).turned; got != (runner.Turned{At: h.w.now, By: theRun, Us: true}) {
		t.Errorf("made ready by the run: %+v", got)
	}
	made := h.w.now
	h.late, h.w.now = 3*time.Minute, made.Add(4*time.Minute)
	h.queue = []*PullRequest{pr}
	h.setDraft(pr, true, aPerson)
	h.leaveQueue(pr, "a test")
	if got := h.listed(pr); !pr.draft || got.turned.At != made || got.dequeued {
		t.Errorf("before the list has it: %+v", got)
	}
	h.w.now = h.w.now.Add(h.late)
	if got := h.listed(pr); !got.turned.Draft || got.turned.Us || !got.dequeued || got.dequeues != 1 {
		t.Errorf("once the list has it: %+v", got)
	}
	h.late, h.oneLogin = 0, true
	for _, who := range []string{theRun, aPerson} {
		h.setDraft(pr, !pr.draft, who)
		if got := h.listed(pr).turned; got.By != theOwner || !got.Us || !got.Shared {
			t.Errorf("%s with one login for both: %+v", who, got)
		}
	}
}

// TestHandsOff: a draft of a person is no business of the run, until a person
// makes it ready. What a person has opened never is.
func TestHandsOff(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 20, 0, 0, 0, time.UTC)
	for name, c := range map[string]struct {
		does func(h *Hub, pr *PullRequest)
		bad  bool
	}{
		"has not seen it yet":        {func(h *Hub, pr *PullRequest) { h.handsOff(pr, "a test") }, false},
		"has seen it":                {func(h *Hub, pr *PullRequest) { h.showed(pr); h.handsOff(pr, "a test") }, true},
		"could have seen it":         {func(h *Hub, pr *PullRequest) { h.w.now = t0.Add(3 * time.Minute); h.handsOff(pr, "a test") }, true},
		"makes it ready":             {func(h *Hub, pr *PullRequest) { h.showed(pr); h.setDraft(pr, false, theRun) }, true},
		"goes on once a person does": {func(h *Hub, pr *PullRequest) { h.showed(pr); h.setDraft(pr, false, aPerson); h.handsOff(pr, "a test") }, false},
		"has a list that is late":    {func(h *Hub, pr *PullRequest) { h.late = time.Minute; h.showed(pr); h.handsOff(pr, "a test") }, false},
		"sees that a person opened it": {func(h *Hub, pr *PullRequest) {
			h.late, pr.opener = time.Minute, aWriter
			h.showed(pr)
			h.handsOff(pr, "a test")
		}, true},
		"sees one that a person opened, and made ready": {func(h *Hub, pr *PullRequest) {
			pr.opener = aWriter
			h.setDraft(pr, false, aPerson)
			h.showed(pr)
			h.handsOff(pr, "a test")
		}, true},
	} {
		w := &World{now: t0, ctl: nobody{}, awake: func() time.Time { return t0.Add(-time.Hour) }}
		h := &Hub{w: w}
		w.hub = h
		pr := &PullRequest{number: 1, state: "open", task: &taskTruth{Task: &Task{ID: "T1"}, world: w, events: map[string]int{}}}
		h.setDraft(pr, true, aPerson)
		if c.does(h, pr); len(w.found) > 0 != c.bad {
			t.Errorf("a run that %s: %v", name, w.found)
		}
	}
}
