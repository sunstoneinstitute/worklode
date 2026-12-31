package runner_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/runnertest"
)

// onPlan is a meter whose agents draw on a person's plan.
type onPlan struct {
	*runnertest.Meter
	state runner.PlanState
}

func (p *onPlan) Plan() runner.PlanState { return p.state }

func newPlanNight(t *testing.T, script func(runner.Spec) runnertest.Script, tasks ...string) (*night, *onPlan) {
	l := runnertest.Limits()
	l.OnPlan = true
	n := newNight(t, l, script, tasks...)
	p := &onPlan{Meter: n.meter}
	n.cfg.Meter = p
	return n, p
}

// halfway is an agent that has something to keep from the start.
func halfway(spec runner.Spec) runnertest.Script {
	s := good(spec)
	s.First = func(dir string) {
		runnertest.Write(dir, "half.txt", "half")
		runnertest.CommitAll(dir, "Do half of "+spec.Task)
	}
	return s
}

// TestPlanIsKnownFirst begins no task before the plan is known to have room.
func TestPlanIsKnownFirst(t *testing.T) {
	n, p := newPlanNight(t, good, "WL-1")
	p.state.Away = true
	n.start()
	n.minutes(30)
	if got := n.server.Record(); len(got.Attempts) != 0 || got.State != model.RunActive {
		t.Fatalf("it did not wait:\n%s", n.story())
	}
	p.state = runner.PlanState{Words: []string{"Nobody knows of extra usage."}}
	n.play2()
	if n.attempt("WL-1").State != model.AttemptLanded {
		t.Errorf("it did not go on:\n%s", n.story())
	}
	if note := n.server.Record().EndNote; strings.Count(note, "Nobody knows of extra usage.") != 1 {
		t.Errorf("the run's note is %q", note)
	}
}

// TestPlanResetsInTime waits for the plan with the agents it has. The time of
// waiting is not held against them.
func TestPlanResetsInTime(t *testing.T) {
	n, p := newPlanNight(t, func(spec runner.Spec) runnertest.Script {
		s := good(spec)
		s.Takes, s.Quiet = 130*time.Minute, 125*time.Minute
		return s
	}, "WL-1", "WL-2")
	n.start()
	n.minutes(3)
	had := len(n.server.Record().Attempts)
	p.state = runner.PlanState{Away: true, Back: n.clock.Now().Add(2 * time.Hour), Why: "the plan's 5-hour limit is reached"}
	n.minutes(120)
	if got := n.server.Record(); had == 0 || len(got.Attempts) != had || len(got.Attempts[0].Agents) != 1 || got.Attempts[0].Agents[0].EndedAt != nil {
		t.Fatalf("it did not wait with its agents:\n%s", n.story())
	}
	p.state = runner.PlanState{}
	n.play2()
	for _, task := range []string{"WL-1", "WL-2"} {
		if a := n.attempt(task); a.State != model.AttemptLanded || len(a.Agents) != 1 {
			t.Errorf("%s: %s with %d agents\n%s", task, a.State, len(a.Agents), n.story())
		}
	}
}

// TestPlanResetsTooLate ends the run when the plan has no room before its time
// is up. The work so far is kept, and the report says when the limit resets.
func TestPlanResetsTooLate(t *testing.T) {
	n, p := newPlanNight(t, halfway, "WL-1")
	n.start()
	n.minutes(3)
	back := n.server.Record().Limits.ExpiresAt.Add(time.Hour)
	p.state = runner.PlanState{Away: true, Back: back, Why: "the plan's weekly limit is reached", Words: []string{"The weekly limit is reached."}}
	n.play2()
	got := n.server.Record()
	says := "the plan's weekly limit is reached, and it resets at " + back.UTC().Format("15:04 UTC on January 2")
	if a := n.attempt("WL-1"); a.ParkReason != model.ParkStopped || !strings.Contains(a.Note, says) || a.SavedAt == "" {
		t.Errorf("WL-1 is %s, saved at %q: %s", a.ParkReason, a.SavedAt, a.Note)
	}
	if got.EndReason != model.RunEndBudget || got.EndNote != "The weekly limit is reached. No agent can work again before the run's time is up" {
		t.Errorf("the run ended with %s: %s\n%s", got.EndReason, got.EndNote, n.story())
	}
	if n.clock.Now().After(back.Add(-2 * time.Hour)) {
		t.Errorf("it ended only at %s", n.clock.Now())
	}
}

// TestPlanStopsTheRun ends the run at once when a plan would be billed per
// token, and says so before anything else.
func TestPlanStopsTheRun(t *testing.T) {
	for name, at := range map[string]int{"before the first task": 0, "while an agent works": 3} {
		t.Run(name, func(t *testing.T) {
			n, p := newPlanNight(t, halfway, "WL-1")
			n.start()
			stop := runner.PlanState{Away: true, Why: "why", Stop: "Extra usage is switched on. Switch it off.", Words: []string{"A word."}}
			if at == 0 {
				p.state = stop
			}
			n.minutes(at)
			p.state = stop
			if done, _, err := n.pass(); err != nil || !done && at == 0 {
				t.Fatalf("the first pass: %t, %v", done, err)
			}
			if got := n.server.Record(); got.State != model.RunEnded {
				t.Fatalf("the run is %s\n%s", got.State, n.story())
			}
			n.play2()
			got := n.server.Record()
			if got.EndReason != model.RunEndStopped || !strings.HasPrefix(got.EndNote, stop.Stop+" A word.") || strings.Count(got.EndNote, stop.Stop) != 1 {
				t.Errorf("the run ended with %s: %s", got.EndReason, got.EndNote)
			}
			if at == 0 && len(got.Attempts) != 0 {
				t.Errorf("a task was begun\n%s", n.story())
			}
			if at > 0 {
				if a := n.attempt("WL-1"); a.State != model.AttemptParked || a.SavedAt == "" {
					t.Errorf("WL-1 is %s, saved at %q\n%s", a.State, a.SavedAt, n.story())
				}
			}
		})
	}
}

// TestOneWayOfPaying refuses a run that was started to be paid another way,
// before anything is done with it.
func TestOneWayOfPaying(t *testing.T) {
	for name, tc := range map[string]struct {
		onPlan bool
		want   string
	}{
		"a plan's run, with a key":  {true, "was started to draw on the Claude plan of ann, and this runner is billed per token: it waits for lode run serve --on-plan"},
		"a key's run, on a plan":    {false, "was started to be billed per token, and this runner draws on a subscription: it waits for lode run serve without --on-plan"},
		"a plan's run, it is ended": {true, "was started to draw on the Claude plan of ann"},
	} {
		t.Run(name, func(t *testing.T) {
			n, _ := newPlanNight(t, good, "WL-1")
			if tc.onPlan {
				n.cfg.Meter = n.meter
			}
			n.server.Change(func(r *model.Run) {
				r.Limits.OnPlan, r.AuthorizedBy = tc.onPlan, "ann"
				if strings.Contains(name, "ended") {
					r.State, r.EndReason = model.RunEnded, model.RunEndStopped
				}
			})
			n.start()
			if done, _, err := n.pass(); done || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("the first pass: %t, %v", done, err)
			}
			if got := n.server.Record(); len(got.Attempts) != 0 || got.Epoch != 0 || got.Runner != "" {
				t.Errorf("the run is %+v", got)
			}
		})
	}
}
