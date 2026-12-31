package runner_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/runnertest"
)

// TestLiveCopyHoldsNoEndUp has the copy of a living agent's work take for ever.
// Whatever ends the agent ends the copy too.
func TestLiveCopyHoldsNoEndUp(t *testing.T) {
	long := runnertest.Script{Takes: 3 * time.Hour, Spends: 1_000_000, Result: done("Do it"), First: func(dir string) {
		runnertest.Write(dir, "early.txt", "early")
		runnertest.CommitAll(dir, "Begin")
	}}
	script := func(change func(*runnertest.Script)) func(runner.Spec) runnertest.Script {
		return func(runner.Spec) runnertest.Script {
			s := long
			if change != nil {
				change(&s)
			}
			return s
		}
	}
	for name, tc := range map[string]struct {
		script  func(runner.Spec) runnertest.Script
		happens func(n *night)
		within  time.Duration
		outcome model.AgentOutcome
		park    model.ParkReason
		note    string
	}{
		"stopped":      {script(nil), func(n *night) { n.server.Stop() }, time.Minute, model.AgentKilled, model.ParkStopped, ""},
		"taken":        {script(nil), func(n *night) { n.server.Change(func(r *model.Run) { r.Attempts[0].LeaseLost = true }) }, time.Minute, model.AgentKilled, model.ParkTaken, ""},
		"out of money": {script(func(s *runnertest.Script) { s.Spends = 100_000_000 }), nil, 30 * time.Minute, model.AgentBroke, "", ""},
		"hung":         {script(func(s *runnertest.Script) { s.Quiet, s.Spends = 160*time.Minute, 0 }), nil, time.Hour, model.AgentHung, "", ""},
		"dead":         {script(func(s *runnertest.Script) { s.Takes, s.Result = 25*time.Minute, nil }), nil, 30 * time.Minute, model.AgentCrashed, "", ""},
		"blocked": {script(func(s *runnertest.Script) {
			s.Takes, s.Result = 25*time.Minute, &runner.Result{Outcome: model.AgentBlocked, Note: "The key is missing."}
		}), nil, 30 * time.Minute, model.AgentBlocked, model.ParkBlocked, "The key is missing."},
	} {
		t.Run(name, func(t *testing.T) {
			n := one(t, nil, tc.script)
			n.cfg.Parallel, n.cfg.Interval = 4, 15*time.Second
			var began, over atomic.Int32
			n.cfg.Launcher = &slowLauncher{Launcher: n.boxes, export: func(ctx context.Context) error {
				if began.Add(1) > 1 {
					return nil
				}
				<-ctx.Done()
				over.Add(1)
				return ctx.Err()
			}}
			n.start()
			defer func() { n.r.Close() }()
			n.beside(func() bool { return began.Load() > 0 })
			if !n.alive() {
				t.Fatal("the agent was dead before")
			}
			if tc.happens != nil {
				tc.happens(n)
			}
			from := n.clock.Now()
			n.beside(func() bool {
				a := n.attempt("WL-1")
				return len(a.Agents) > 0 && a.Agents[0].Outcome != ""
			})
			a := n.attempt("WL-1")
			if took := n.clock.Now().Sub(from); took > tc.within || over.Load() != 1 {
				t.Errorf("it took %s, and %d copies were cut off\n%s", took, over.Load(), n.story())
			}
			if a.Agents[0].Outcome != tc.outcome {
				t.Errorf("the agent is over as %s", a.Agents[0].Outcome)
			}
			if tc.park == "" {
				return
			}
			n.beside(func() bool { return n.attempt("WL-1").State == model.AttemptParked })
			a = n.attempt("WL-1")
			if a.ParkReason != tc.park || (tc.note != "" && a.Note != tc.note) {
				t.Errorf("parked as %s: %q", a.ParkReason, a.Note)
			}
			if got := n.remote.Files("worklode/saved/" + runnertest.Branch("WL-1")); got["early.txt"] != "early" {
				t.Errorf("the work is not on GitHub: %v\n%s", got, n.story())
			}
		})
	}
}
