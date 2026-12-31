package sim

import (
	"strings"
	"testing"
	"time"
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
