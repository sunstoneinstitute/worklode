package runner

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
)

// This file looks after a night on a person's plan (Plan). A run whose agents
// pay per token never gets here.

// onPlan reports whether the agents draw on a person's subscription.
func (r *Runner) onPlan() bool {
	_, ok := r.cfg.Meter.(Plan)
	return ok
}

// askPlan asks how the plan stands, notes it for the rules, and ends the run
// when the plan says so. It returns the run as it is then. An error means that
// another runner has the run.
func (r *Runner) askPlan(ctx context.Context, cur model.Run) (model.Run, error) {
	p, ok := r.cfg.Meter.(Plan)
	if !ok {
		return cur, nil
	}
	s, now := p.Plan(), r.cfg.Now()
	gone := s.Stop
	if end := cur.Limits.ExpiresAt; gone == "" && s.Away && !end.IsZero() && !s.Back.Before(end) {
		gone = fmt.Sprintf("%s, and it resets at %s, after the run's time is up", s.Why, s.Back.UTC().Format("15:04 UTC on January 2"))
	}
	var down bool
	r.set(func() {
		h := r.health[run.ServiceModel]
		h.hold(now, s.Away || gone != "")
		r.modelGone, down = gone, h.down(now)
	})
	r.cfg.Metrics.service(run.ServiceModel, down)
	r.firstWords(s)
	if s.Stop == "" || cur.State == model.RunEnded {
		return cur, nil
	}
	ended, err := r.cfg.Server.EndRun(ctx, r.cfg.RunID, model.EndRunInput{Epoch: r.epochNow(), Reason: model.RunEndStopped, Note: r.words("")})
	if err != nil {
		if err = r.serverError(ctx, "end the run", err); errors.Is(err, ErrFenced) {
			return cur, err
		}
		r.sayErr("end", err)
		return cur, nil // no agent works, and the next pass tries again
	}
	r.set(func() { r.run = ended })
	r.say("", "The run is over: "+s.Stop)
	return ended, nil
}

// firstWords keeps what the run's report must say of the plan: why the run had
// to stop comes before everything else.
func (r *Runner) firstWords(s PlanState) {
	var had []string
	r.st.read(func(st *state) { had = slices.Clone(st.First) })
	words := slices.Clone(had)
	for _, w := range s.Words {
		if !slices.Contains(words, w) {
			words = append(words, w)
		}
	}
	if s.Stop != "" && !slices.Contains(words, s.Stop) {
		words = slices.Insert(words, 0, s.Stop)
	}
	if len(words) > len(had) {
		r.sayErr("state", r.st.update(func(st *state) { st.First = words }))
	}
}
