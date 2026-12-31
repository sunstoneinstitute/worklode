package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/githubauth"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
)

// A permission that is missing on GitHub shows when the first change waits for
// its checks. By then several tasks are paid for, and none can merge. This file
// asks before the first one, and stops taking tasks when GitHub begins to
// refuse later.

// Readier is implemented by a GitHub that can say whether it lets the runner
// do what a night needs. A RefusedError means that a person must change
// something there first; any other error may pass.
type Readier interface {
	Ready(ctx context.Context) error
}

// need is one permission of a GitHub App, as its settings page names it.
type need struct {
	key, name string
	write     bool
}

var (
	needContents    = need{"contents", "Contents", true}
	needPulls       = need{"pull_requests", "Pull requests", true}
	needActions     = need{"actions", "Actions", true}
	needChecks      = need{"checks", "Checks", false}
	needStatuses    = need{"statuses", "Commit statuses", false}
	needDeployments = need{"deployments", "Deployments", false}
)

func (n need) String() string {
	if n.write {
		return n.name + " (read and write)"
	}
	return n.name + " (read)"
}

// Ready reads one of everything the runner will read later, and compares what
// an App has been granted with what the runner will write. See Readier.
func (g *GitHubREST) Ready(ctx context.Context) error {
	repo, err := g.facts(ctx)
	if errors.Is(err, githubauth.ErrAppNotInstalled) {
		return &RefusedError{What: "act on GitHub", Err: err}
	}
	if err != nil {
		return err
	}
	ref := url.PathEscape(repo.DefaultBranch)
	head, headErr := g.DefaultBranchHead(ctx)
	if headErr == nil {
		ref = head
	}
	needs := []need{needContents, needPulls, needActions, needChecks, needStatuses}
	reads := map[need]func() error{
		needContents: func() error { return headErr },
		needPulls:    func() error { return g.get(ctx, g.path+"/pulls?state=all&per_page=1", nil) },
		needActions:  func() error { return g.get(ctx, g.path+"/actions/runs?per_page=1", nil) },
		needStatuses: func() error { _, err := g.statuses(ctx, ref); return err },
		needChecks: func() error {
			if _, err := g.checkRuns(ctx, ref); err != nil {
				return err
			}
			_, err := g.suitesDone(ctx, ref)
			return err
		},
	}
	if g.cfg.Environment != "" && g.cfg.DeployWorkflow == "" {
		needs = append(needs, needDeployments)
		reads[needDeployments] = func() error {
			return g.get(ctx, g.path+"/deployments?environment="+url.QueryEscape(g.cfg.Environment)+"&per_page=1", nil)
		}
	}
	// Everybody who sees the repository may read its rules, so what is wrong
	// with them is no permission.
	if _, err := g.branchRules(ctx); err != nil {
		return err
	}
	var granted map[string]string
	if g.cfg.Granted != nil {
		if granted, err = g.cfg.Granted(ctx); err != nil {
			return fmt.Errorf("ask GitHub what the App may do: %w", err)
		}
	}
	var missing []string
	for _, n := range needs {
		err := reads[n]()
		has := granted[n.key]
		switch {
		case err != nil && !refused(err):
			return err
		case err != nil:
			missing = append(missing, fmt.Sprintf("%s: %v", n, err))
		case granted != nil && (has == "" || (n.write && has == "read")):
			missing = append(missing, fmt.Sprintf("%s: GitHub says that the App has %q", n, orElse(has, "none")))
		}
	}
	if len(missing) == 0 {
		_, err := g.whoami(ctx) // else its own pull requests look like those of others
		return cmp.Or(err, g.draftsThere(ctx), g.deployWorkflowThere(ctx))
	}
	return &RefusedError{
		What: "GitHub does not let the runner do what a night needs on " + g.cfg.Repository,
		Err:  errors.New("missing are the permissions " + strings.Join(missing, "; ")),
	}
}

// deployWorkflowThere finds a mistake in the name before the first merge waits
// for a deploy that nobody will see.
func (g *GitHubREST) deployWorkflowThere(ctx context.Context) error {
	name := g.cfg.DeployWorkflow
	if name == "" {
		return nil
	}
	err := g.get(ctx, g.path+"/actions/workflows/"+url.PathEscape(name)+"/runs?per_page=1", nil)
	if status(err) == http.StatusNotFound {
		return &RefusedError{What: "read the deploys of " + g.cfg.Repository, Err: fmt.Errorf("it has no workflow %s: %w", name, err)}
	}
	return err
}

// accepted is what GitHub says would have been enough for a call that it
// forbids.
func accepted(resp *http.Response) string {
	if want := resp.Header.Get("X-Accepted-GitHub-Permissions"); want != "" && resp.StatusCode == http.StatusForbidden {
		return " (it needs " + want + ")"
	}
	return ""
}

// checkReady asks GitHub once whether it lets the runner do what a night needs.
// Until it does no task is taken. When it refuses and nothing is under way, the
// error ends the runner: a person has to act, and waits for the answer.
func (r *Runner) checkReady(ctx context.Context, w *view) error {
	gh, ok := r.cfg.GitHub.(Readier)
	now := r.cfg.Now()
	var skip bool
	r.set(func() {
		r.ready = r.ready || !ok
		if skip = r.ready || r.draining || w.run.State != model.RunActive || (!r.readyAt.IsZero() && now.Sub(r.readyAt) < mainEvery); !skip {
			r.readyAt = now
		}
	})
	if skip {
		return nil
	}
	sctx, cancel := r.step(ctx)
	err := gh.Ready(sctx)
	cancel()
	if err == nil {
		r.set(func() { r.ready = true })
		r.quiet("ready")
		return nil
	}
	if refused(err) && len(w.attempts) == 0 && len(w.left) == 0 && !r.anyBusy() {
		return err
	}
	r.sayErr("ready", fmt.Errorf("no new task is taken: %w", err))
	return nil
}

// mayTakeMore reports whether GitHub lets the runner bring another task to its
// end: one whose pull request nobody can see would only cost money.
func (r *Runner) mayTakeMore(w *view) (ok bool) {
	r.set(func() {
		ok = r.ready
		for _, s := range w.attempts {
			ok = ok && r.hidden[s.ID] == nil
		}
	})
	return ok
}

// shown takes in whether GitHub showed the attempt's pull request. When it
// refuses to, its answer becomes the attempt's note: nothing else says why the
// task does not go on.
func (r *Runner) shown(ctx context.Context, s *seen, err error) {
	key := fmt.Sprintf("%d hidden", s.ID)
	switch {
	case err == nil:
		r.set(func() { delete(r.hidden, s.ID) })
		r.worked(key)
		r.tellHidden(ctx, s, "")
	case refused(err):
		var first bool
		r.set(func() { first = len(r.hidden) == 0; r.hidden[s.ID] = err })
		if first {
			r.say("", "GitHub does not show the runner's own pull requests. No new task is taken until it does.")
		}
		if r.failed(key, 3, 0) {
			r.tellHidden(ctx, s, r.hiddenNote(s.ID))
		}
	}
}

func (r *Runner) hiddenNote(attempt int64) string {
	var err error
	r.set(func() { err = r.hidden[attempt] })
	if err == nil {
		return ""
	}
	return "GitHub does not show its pull request: " + err.Error()
}

// tellHidden sets the note of an open attempt, or takes it back.
func (r *Runner) tellHidden(ctx context.Context, s *seen, note string) {
	var up bool
	r.set(func() { up = r.health[run.ServiceWorklode].fails == 0 })
	if !up || r.st.attempt(&s.RunAttempt).HiddenNote == note {
		return
	}
	err := r.patch(ctx, s, model.UpdateAttemptInput{Note: &note})
	if err == nil {
		err = r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.HiddenNote = note })
	}
	r.sayErr(s.Task+" note", err)
}
