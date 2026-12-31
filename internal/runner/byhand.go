package runner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// A person merges by hand what a run left to them, also while the next run is
// at work. The server learns of it from GitHub's webhooks where it has them.
// Elsewhere only the runner can see it, and until it says so everything that
// waits for the merge goes on waiting (WL-REQ-1901). So it looks at the pull
// requests that runs left, and names the merged ones in its heartbeat.

// lookFor is how long one pass may look. What is left waits for the next one:
// agents that must be stopped do not.
const lookFor = 30 * time.Second

// look asks GitHub about the pull requests that runs left to a person, and
// tells the server at once which of them have merged. It comes before the rules
// decide and before a task is asked for, because both depend on what has
// merged. GitHub being away holds nothing up: then nothing is said.
func (r *Runner) look(ctx context.Context) error {
	if r.isDraining() || r.isHalting() || r.isLeaving() {
		return nil
	}
	began, known := r.cfg.Now(), r.merged()
	for _, p := range r.leftOpen() {
		if r.skipGitHub() || r.isFenced() || ctx.Err() != nil || r.cfg.Now().Sub(began) >= lookFor {
			break
		}
		_, _ = r.standing(ctx, p.Number) // the log says what went wrong
	}
	r.theirsMerged(ctx)
	if slices.Equal(known, r.merged()) {
		return nil // the last beat had them
	}
	return r.beat(ctx)
}

// merged returns those that merged, for as long as the server names them.
func (r *Runner) merged() (out []model.MergedPullRequest) {
	for _, p := range r.leftOpen() {
		var got *standing
		r.set(func() { got = r.standings[p.Number] })
		if got != nil && got.MergeSHA != "" && got.Branch == p.Branch {
			out = append(out, model.MergedPullRequest{Repo: p.Repo, Number: p.Number, MergeSHA: got.MergeSHA})
		}
	}
	return out
}

// beatWith sends a heartbeat that names what has merged. A server that does not
// take that must still hear that the runner is alive, so it is sent without.
func (r *Runner) beatWith(ctx context.Context, in model.RunnerInput) (model.Run, error) {
	var stop bool
	r.set(func() { stop = r.keepMerged })
	if in.Epoch != 0 && !stop {
		in.Merged = r.merged()
	}
	left := r.leftOpen()
	got, err := r.cfg.Server.RunnerBeat(ctx, r.cfg.RunID, in)
	if err == nil {
		if len(in.Merged) > 0 {
			r.worked("merged")
		}
		for _, m := range in.Merged {
			is := func(p model.RunPullRequest) bool { return p.Repo == m.Repo && p.Number == m.Number }
			if i := slices.IndexFunc(left, is); i >= 0 && !slices.ContainsFunc(got.PullRequests, is) {
				r.say(left[i].Task, fmt.Sprintf("pull request #%d, which a run had left to a person, has merged as %s.", m.Number, short(m.MergeSHA)))
			}
		}
		return got, nil
	}
	err = r.serverError(ctx, "report to the server", err)
	if len(in.Merged) == 0 || !refused(err) || errors.Is(err, ErrFenced) {
		return got, err
	}
	if r.failed("merged", 3, 0) { // once may be a network that failed for a moment
		r.sayErr("merged", fmt.Errorf("the server does not take which pull requests people have merged: %w", err))
		r.set(func() { r.keepMerged = true })
	}
	in.Merged = nil
	if got, err = r.cfg.Server.RunnerBeat(ctx, r.cfg.RunID, in); err != nil {
		err = r.serverError(ctx, "report to the server", err)
	}
	return got, err
}
