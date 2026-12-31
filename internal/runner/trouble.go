package runner

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
)

// Trouble with one task stays with that task. This file holds what tells it
// from trouble with everything, and what the runner does when its own code
// fails.

// ErrRunBusy means jobs of the workflow run are still under way. GitHub
// repeats nothing of it before they are done.
var ErrRunBusy = errorString("the workflow run is not over yet")

// errHeld means another task has to be merged or deployed before this one may
// merge (WL-REQ-1901). That is no failure, and the next pass looks again.
var errHeld = errorString("another task has to be deployed first")

// errTaken means somebody else has the task now. The next pass parks it.
var errTaken = errorString("somebody else has taken the task")

// guarded runs fn for one attempt. A panic in it becomes a refusal, so that it
// is logged, counted and in the end left to a person like any other step that
// fails each time.
func (r *Runner) guarded(fn func() error) (err error) {
	defer func() {
		v := recover()
		if v == nil {
			return
		}
		if r.cfg.Panicked != nil {
			r.cfg.Panicked(v)
		}
		err = &RefusedError{What: "the runner's own code failed on it", Err: fmt.Errorf("%v%s", v, panickedAt())}
	}()
	return fn()
}

// panickedAt names the places in the runner a panic came from, for whoever
// repairs it.
func panickedAt() string {
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(0, pcs)])
	var at []string
	below := false
	for {
		f, more := frames.Next()
		switch {
		case f.Function == "runtime.gopanic":
			below, at = true, nil // the innermost panic counts
		case below && len(at) < 4 && !strings.HasPrefix(f.Function, "runtime."):
			at = append(at, fmt.Sprintf("%s:%d", filepath.Base(f.File), f.Line))
		}
		if !more {
			break
		}
	}
	if len(at) == 0 {
		return ""
	}
	return " (" + strings.Join(at, ", ") + ")"
}

// decide asks the rules. They read what agents and checks wrote, so they are
// asked once more without any log when they fail on it. A task must not
// vanish from the facts instead: the rules would take another one for it, or
// end the run.
func (r *Runner) decide(f run.Facts) []run.Action {
	var acts []run.Action
	ask := func() error { acts = r.cfg.Decide(f); return nil }
	err := r.guarded(ask)
	if err != nil {
		r.sayErr("rules", fmt.Errorf("the rules: %w", err))
		withoutLogs(&f)
		err = r.guarded(ask)
	}
	if err != nil {
		return nil
	}
	return acts
}

// remember asks the rules what to keep of the failures that were repeated.
// When they fail on it, everything is kept and the repeats are added: one the
// rules do not know of would count as the change failing twice.
func (r *Runner) remember(f run.Facts, acts []run.Action) map[string]run.Outage {
	var kept map[string]run.Outage
	err := r.guarded(func() error { kept = r.cfg.Remember(f, acts); return nil })
	if err == nil {
		return kept
	}
	r.sayErr("rules", fmt.Errorf("the rules: %w", err))
	kept = map[string]run.Outage{}
	maps.Copy(kept, f.Outages)
	for _, act := range acts {
		o := kept[act.Outage]
		if o.LastRetry = f.Now; o.Since.IsZero() {
			o.Since = f.Now
		}
		for _, a := range f.Attempts {
			if a.ID == act.AttemptID && !slices.Contains(o.Tasks, a.Task) {
				o.Tasks = append(slices.Clone(o.Tasks), a.Task)
			}
		}
		if act.Outage != "" {
			kept[act.Outage] = o
		}
	}
	return kept
}

func withoutLogs(f *run.Facts) {
	f.Attempts = slices.Clone(f.Attempts)
	for i := range f.Attempts {
		if pr := f.Attempts[i].PR; pr != nil {
			next := *pr
			next.Checks = quietChecks(pr.Checks)
			f.Attempts[i].PR = &next
		}
	}
	mains := make(map[string][]run.Check, len(f.MainChecks))
	for repo, checks := range f.MainChecks {
		mains[repo] = quietChecks(checks)
	}
	f.MainChecks = mains
}

func quietChecks(checks []run.Check) []run.Check {
	out := slices.Clone(checks)
	for i := range out {
		out[i].Log = ""
	}
	return out
}

// neutralEvery is how long one answer to a question about nothing in
// particular holds.
const neutralEvery = 10 * time.Second

// githubAway takes in how a call to GitHub went, and reports whether GitHub is
// away as far as anybody can tell. One pull request that cannot be read says
// nothing about the others. So after a failure the runner asks for the newest
// commit of the default branch, and only when that fails too it is GitHub.
func (r *Runner) githubAway(ctx context.Context, err error) bool {
	if err == nil || refused(err) {
		r.note(run.ServiceGitHub, true)
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	now := r.cfg.Now()
	var n neutral
	r.set(func() { n = r.neutral })
	if n.at.IsZero() || now.Sub(n.at) >= neutralEvery {
		sctx, cancel := r.step(ctx)
		_, nerr := r.cfg.GitHub.DefaultBranchHead(sctx)
		cancel()
		if errors.Is(nerr, context.Canceled) {
			return false
		}
		n = neutral{at: now, away: nerr != nil && !refused(nerr)}
		r.set(func() { r.neutral = n })
		r.note(run.ServiceGitHub, !n.away)
	}
	return n.away
}

// neutral is the last answer to that question.
type neutral struct {
	at   time.Time
	away bool
}

// skipGitHub reports whether GitHub was found to be away a moment ago, so that
// asking it more now only costs time.
func (r *Runner) skipGitHub() bool {
	var n neutral
	r.set(func() { n = r.neutral })
	return n.away && r.cfg.Now().Sub(n.at) < neutralEvery
}

// cannotHandle notes that looking at an attempt failed inside the runner. In
// the end the attempt goes to a person, because the rules are never asked
// about it.
func (r *Runner) cannotHandle(ctx context.Context, s *seen, err error) {
	s.unknown = "the runner cannot handle it"
	r.sayErr(s.Task+" look", fmt.Errorf("%s: %w", s.Task, err))
	if !r.failed(fmt.Sprintf("%d look", s.ID), refusals, refusedAfter) || r.isBusy(s.ID) {
		return
	}
	r.do(ctx, s.ID, func(ctx context.Context) {
		r.sayErr(s.Task+" park", r.park(ctx, s, model.ParkBlocked, err.Error()))
	})
}

// leaseLost reports whether the server said, the last time it was asked, that
// the run does not hold the attempt's task any more.
func (r *Runner) leaseLost(attempt int64) bool {
	return slices.ContainsFunc(r.current().Attempts, func(a model.RunAttempt) bool { return a.ID == attempt && a.LeaseLost })
}

// held reports whether the server said, the last time it was asked, that the
// attempt's merge has to wait: for another task, or for its review. A server that
// says nothing about the other tasks has not let the merge go.
func (r *Runner) held(attempt int64) bool {
	return slices.ContainsFunc(r.current().Attempts, func(a model.RunAttempt) bool {
		return a.ID == attempt && (a.MergeOrder == nil || len(a.MergeOrder.WaitsFor) > 0 || run.GateHolds(a))
	})
}

// attemptError is serverError for a call about one attempt: the server refuses
// some of them because somebody took the task.
func (r *Runner) attemptError(ctx context.Context, attempt int64, what string, err error) error {
	err = r.serverError(ctx, what, err)
	if refused(err) && r.leaseLost(attempt) {
		return errTaken
	}
	return err
}
