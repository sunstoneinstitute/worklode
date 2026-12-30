package hookrun

import (
	"context"

	"github.com/sunstoneinstitute/worklode/internal/gitexec"
	"github.com/sunstoneinstitute/worklode/internal/localmerge"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/worktree"
)

// mergeCandidateStates are the task states a landed commit can advance. A
// draft has no branch worth probing, and a task already at a delivered state
// has nothing to gain.
//
// in_progress is deliberately excluded (WL-379), unlike the from-states
// store.ResolveDelivery itself acts on for a webhook-sourced merge: that
// case is a real GitHub PR merge event, external evidence a lease-aware
// handler correlates to one task. This handler runs in the main clone,
// where — its own doc comment on handleLocalMerge says so — there is no
// lease to check, triggered by an ordinary git pull or merge any actor on
// the machine can make. Reporting an in_progress task as landed on pure git
// ancestry, with no way to tell "empty branch, false positive" apart from
// "someone else is mid-edit in that task's worktree right now", risks
// overriding a lease it cannot see. ready has no active worker to override,
// and in_review already means the task's own worker called it done —
// exactly the floor this handler needs before trusting local ancestry.
//
// The list is a prefilter over the whole vocabulary; the server decides against
// the task's workflow (WL-REQ-150). In a project whose workflow has no
// in_review, a started task stays in_progress and only the push webhook lands it.
var mergeCandidateStates = []string{"ready", "in_review"}

// maxMergeCandidates bounds how many branches one event probes, and so how
// many tasks one report can name (the server caps the same number). The local
// branch set is the real limiter — a developer holds a handful of task
// branches, not a project's worth — so reaching this cap means something is
// wrong, and it is reported rather than silently truncated.
const maxMergeCandidates = 100

// handleLocalMerge reports a merge that landed in this clone, so a task
// advances even when nobody pushes to a repo whose GitHub App is wired up.
// Bound to both post-merge and post-commit: `git merge` fires the first,
// while a squash merge (`git merge --squash` + commit) and a `git commit`
// that resolves a merge fire only the second.
//
// It runs in the main clone, where there is no lease, so unlike every other
// handler here it does not resolve a task id from the worktree layout. The
// guard is instead the branch: unless HEAD is the repo's default branch there
// is nothing to report, which is the case inside every Worklode worktree and
// on every feature branch, and costs two local git calls and no network.
//
// Same contract as pre-commit: every failure is a warning, and nothing can
// fail the event that triggered it.
func handleLocalMerge(ctx context.Context, opts Options, dir string) {
	root, ok := worktree.Root(dir)
	if !ok {
		return // not in a git repo ⇒ NOP
	}
	branch, ok := gitexec.Line(root, "symbolic-ref", "--short", "HEAD")
	if !ok {
		return // detached HEAD, or mid-rebase: nothing landed on a branch
	}
	def, ok := defaultBranch(root)
	if !ok || branch != def {
		return
	}
	head, ok := gitexec.Line(root, "rev-parse", "HEAD")
	if !ok {
		return
	}
	// The commit before this event. Everything already contained in it was
	// delivered by some earlier event, not this one — see localmerge.Probe.LandedNow.
	prev, hasPrev := gitexec.Line(root, "rev-parse", "HEAD~1")
	if !hasPrev {
		return // root commit: nothing can have landed into it
	}
	remote, ok := gitexec.Line(root, "remote", "get-url", "origin")
	if !ok {
		return // no origin ⇒ no repo identity the backbone would recognize
	}

	c, err := opts.client()
	if err != nil {
		warn(opts, "load config: %v", err)
		return
	}
	lctx, cancel := context.WithTimeout(ctx, backboneTimeout)
	resp, _, err := c.ListTasks(lctx, model.TaskListParams{Repo: remote, States: mergeCandidateStates})
	cancel()
	if err != nil {
		warn(opts, "list merge candidates for %s: %v", remote, err)
		return
	}

	// Intersect with the branches that actually exist here before probing:
	// one for-each-ref replaces a git subprocess per open task in the
	// project, and a branch that is gone cannot be probed anyway (a merge
	// whose branch was already deleted falls back to the webhook).
	local := localmerge.LocalBranches(root)
	probe := localmerge.NewProbe(root, prev, def, func(format string, args ...any) {
		warn(opts, format, args...)
	})
	var landed []string
	for _, t := range resp.Tasks {
		if t.Branch == "" || !local[t.Branch] {
			continue
		}
		if len(landed) >= maxMergeCandidates {
			warn(opts, "more than %d task branches landed in %s; reporting the first %d",
				maxMergeCandidates, head, maxMergeCandidates)
			break
		}
		if probe.LandedNow(t.Branch) {
			landed = append(landed, t.ID)
		}
	}
	if len(landed) == 0 {
		return
	}

	rctx, cancel := context.WithTimeout(ctx, backboneTimeout)
	defer cancel()
	if _, _, err := c.ReportMerge(rctx, remote, head, landed); err != nil {
		warn(opts, "report merge %s: %v", head, err)
	}
}

// defaultBranch is the repo's default branch; see localmerge.DefaultBranch.
func defaultBranch(root string) (string, bool) { return localmerge.DefaultBranch(root) }
