package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/gitexec"
	"github.com/sunstoneinstitute/worklode/internal/localmerge"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/repourl"
	"github.com/sunstoneinstitute/worklode/internal/worktree"
)

// deliverableFlags are the three ways `lode task edit` writes a task's done
// declaration (WL-REQ-1615).
type deliverableFlags struct {
	refs          []string
	inherit, none bool
}

func (f *deliverableFlags) add(cmd *cobra.Command) {
	cmd.Flags().StringArrayVar(&f.refs, "deliverable", nil,
		"declare what closes the task: merge, manual, or a deliverable id in its project (repeat the flag for each; replaces the whole list)")
	cmd.Flags().BoolVar(&f.inherit, "deliverable-inherit", false,
		"drop the task's own list, so its project's default deliverables apply again")
	cmd.Flags().BoolVar(&f.none, "deliverable-none", false,
		"declare that nothing in particular closes the task: its body is the contract, and the project's default does not apply")
	completeFlagValues(cmd, "deliverable", []string{model.DoneMerge, model.DoneManual})
	cmd.MarkFlagsMutuallyExclusive("deliverable", "deliverable-inherit", "deliverable-none")
}

// edit is the change the flags ask for, not Set when none was given.
func (f *deliverableFlags) edit(cmd *cobra.Command) model.DoneRefsEdit {
	switch {
	case cmd.Flags().Changed("deliverable"):
		return model.DoneRefsEdit{Set: true, Refs: f.refs}
	case f.inherit:
		return model.DoneRefsEdit{Set: true}
	case f.none:
		return model.DoneRefsEdit{Set: true, Refs: []string{}}
	}
	return model.DoneRefsEdit{}
}

// closeAsMerged is `lode task set state merged <id>`: the manual close with the
// done check (WL-REQ-135), which says on stderr what this machine knows about
// each thing the task declares. The check never fails the command.
//
// The clone is read before the close, and the merge it holds goes out with the
// close, because the close ends the lease and with it a token scoped to this
// task (WL-REQ-48). What the check has to say waits until the close succeeded.
func closeAsMerged(cmd *cobra.Command, c *cli.Client, id string) (model.Task, []byte, error) {
	brief, _, briefErr := c.BriefWithoutSkills(cmd.Context(), id)
	var probe mergeProbe
	if briefErr == nil && slices.ContainsFunc(brief.Deliverables, func(d model.BriefDeliverable) bool { return d.Kind == model.DoneMerge }) {
		probe = probeMerge(cmd, id, brief.Branch)
	}
	t, raw, err := closeWith(cmd, c, id, &probe)
	if err != nil {
		return t, raw, err
	}
	if briefErr != nil {
		warnDone(cmd, "%s is closed, but what closes it could not be read, so nothing was checked: %v", id, briefErr)
		return t, raw, nil
	}
	for _, d := range brief.Deliverables {
		switch d.Kind {
		case model.DoneManual:
		case model.DoneMerge:
			for _, w := range probe.warnings {
				warnDone(cmd, "%s", w)
			}
		default:
			cli.DoneDeliverableRender(cmd.ErrOrStderr(), id, d)
		}
	}
	return t, raw, nil
}

func warnDone(cmd *cobra.Command, format string, args ...any) {
	fmt.Fprintf(cmd.ErrOrStderr(), "warning: "+format+"\n", args...)
}

// mergeProbe is what the clone says about a task's branch: the merge to record,
// if there is one, and what to tell the user.
type mergeProbe struct {
	merge    *model.LandedMerge
	place    string // "<branch> is on <target>"
	warnings []string
}

func (p *mergeProbe) warn(format string, args ...any) {
	p.warnings = append(p.warnings, fmt.Sprintf(format, args...))
}

func (p *mergeProbe) unrecorded(id string, why any) {
	p.warn("%s, but the merge was not recorded on %s: %v", p.place, id, why)
}

// closeWith closes the task and has the server record the probe's merge.
func closeWith(cmd *cobra.Command, c *cli.Client, id string, p *mergeProbe) (model.Task, []byte, error) {
	if p.merge == nil {
		return c.SetTaskState(cmd.Context(), id, "merged")
	}
	res, raw, err := c.CloseAsMerged(cmd.Context(), id, *p.merge)
	t := res.Task
	// An older server refuses the merge field, and a merge it cannot take must
	// not stand in the way of the close. A close that is refused for itself is
	// refused again, in the words a plain close gets.
	if ce, ok := errors.AsType[*cli.ClientError](err); ok && (ce.Status == http.StatusBadRequest || ce.Status == http.StatusUnprocessableEntity) {
		t, raw, err = c.SetTaskState(cmd.Context(), id, "merged")
	}
	if err != nil {
		return t, raw, err
	}
	switch {
	case res.Merge == nil:
		// Closed without the merge. Reporting it now fails when the close
		// revoked the token.
		if _, _, err := c.ReportMerge(cmd.Context(), p.merge.Repo, p.merge.SHA, []string{id}); err != nil {
			p.unrecorded(id, err)
			return t, raw, nil
		}
		t, raw = afterMergeReport(cmd, c, t, raw)
	case res.Merge.Result == model.MergeUnmappedRepo:
		p.unrecorded(id, "its project does not map "+p.merge.Repo)
	}
	return t, raw, nil
}

// probeMerge looks for branch's work on the default branch of the clone the
// command runs in, as the post-merge hook does. The probe is heuristic, so a
// miss says what was looked at and never that the work did not land.
func probeMerge(cmd *cobra.Command, id, branch string) (p mergeProbe) {
	unchecked := func(why string) mergeProbe {
		p.warn("%s is closed without checking that its branch was merged: %s", id, why)
		return p
	}
	if _, ok := inProcessFrom(cmd); ok {
		// "." is the server's directory here, never the caller's clone.
		return unchecked("only lode run in a clone of the repo can look")
	}
	root, ok := worktree.Root(".")
	if !ok {
		return unchecked("this is not a git repo")
	}
	if branch == "" {
		return unchecked("the task has no branch")
	}
	local := localmerge.LocalBranches(root)
	if !local[branch] {
		return unchecked("this clone has no branch " + branch)
	}
	def, ok := localmerge.DefaultBranch(root)
	if !ok {
		return unchecked("this clone does not say which branch is the default")
	}
	// Both, because a task merged on the forge is on origin's branch as soon as
	// it is fetched, while the local one waits for a pull.
	var targets []string
	if local[def] {
		targets = append(targets, def)
	}
	if gitexec.OK(root, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+def) {
		targets = append(targets, "origin/"+def)
	}
	if len(targets) == 0 {
		return unchecked("this clone has no copy of " + def)
	}

	for _, target := range targets {
		if localmerge.Landed(root, branch, target, p.warn) {
			p.warnings = nil // the limits of a look that did not find it
			p.place = branch + " is on " + target
			p.name(root, id, target)
			return p
		}
	}
	p.warn("%s is closed, but no merge of %s was found on %s in this clone. "+
		"A merge that was not fetched, or a squash that changed the work, can be missed. "+
		"If the work has not landed, run `lode task reopen %s`.",
		id, branch, strings.Join(targets, " or "), id)
	return p
}

// name fills in the repo and commit of the merge found on target.
func (p *mergeProbe) name(root, id, target string) {
	remote, ok := gitexec.Line(root, "remote", "get-url", "origin")
	if !ok {
		p.unrecorded(id, "this clone has no origin remote to name the repo")
		return
	}
	repo, err := repourl.Normalize(remote)
	if err != nil {
		p.unrecorded(id, err)
		return
	}
	sha, ok := gitexec.Line(root, "rev-parse", target)
	if !ok {
		p.unrecorded(id, "could not read the commit "+target+" is at")
		return
	}
	p.merge = &model.LandedMerge{Repo: repo, SHA: sha}
}

// afterMergeReport returns the task to print once a merge was reported: the
// server moves it past merged when the commit is already deployed or released.
func afterMergeReport(cmd *cobra.Command, c *cli.Client, t model.Task, raw []byte) (model.Task, []byte) {
	got, _, err := c.GetTask(cmd.Context(), t.ID)
	if err != nil || got.State == t.State {
		return t, raw
	}
	// The close's own JSON shape, not the task detail's.
	b, err := json.Marshal(got.Task)
	if err != nil {
		return t, raw
	}
	return got.Task, b
}
