package cmd

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/gitexec"
	"github.com/sunstoneinstitute/worklode/internal/localmerge"
	"github.com/sunstoneinstitute/worklode/internal/model"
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

// closeAsMerged is `lode task set state merged <id>`: the manual close, then
// the done check (WL-REQ-135), which says on stderr what this machine knows
// about each thing the task declares. The check never fails the command.
//
// The close goes first because it alone ends the lease (WL-REQ-136). A merge
// report moves the task to merged and leaves the lease open (WL-REQ-1588), and
// the close would then be refused. It also means a refused close records
// nothing.
func closeAsMerged(cmd *cobra.Command, c *cli.Client, id string) (model.Task, []byte, error) {
	// Read before the close, which revokes a token scoped to this task.
	brief, _, briefErr := c.BriefWithoutSkills(cmd.Context(), id)
	t, raw, err := c.SetTaskState(cmd.Context(), id, "merged")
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
			if checkMerge(cmd, c, id, brief.Branch) {
				t, raw = afterMergeReport(cmd, c, t, raw)
			}
		default:
			cli.DoneDeliverableRender(cmd.ErrOrStderr(), d)
		}
	}
	return t, raw, nil
}

func warnDone(cmd *cobra.Command, format string, args ...any) {
	fmt.Fprintf(cmd.ErrOrStderr(), "warning: "+format+"\n", args...)
}

// checkMerge looks for branch's work on the default branch of the clone the
// command runs in and reports a merge it finds, as the post-merge hook does.
// It returns whether the server recorded one. The probe is heuristic, so a
// miss says what was looked at and never that the work did not land.
func checkMerge(cmd *cobra.Command, c *cli.Client, id, branch string) bool {
	unchecked := func(why string) bool {
		warnDone(cmd, "%s is closed without checking that its branch was merged: %s", id, why)
		return false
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

	var limits []string
	for _, target := range targets {
		if !localmerge.Landed(root, branch, target, func(format string, args ...any) {
			limits = append(limits, fmt.Sprintf(format, args...))
		}) {
			continue
		}
		return reportFoundMerge(cmd, c, root, id, branch, target)
	}
	for _, l := range limits {
		warnDone(cmd, "%s", l)
	}
	warnDone(cmd, "%s is closed, but no merge of %s was found on %s in this clone. "+
		"A merge that was not fetched, or a squash that changed the work, can be missed. "+
		"If the work has not landed, run `lode task reopen %s`.",
		id, branch, strings.Join(targets, " or "), id)
	return false
}

func reportFoundMerge(cmd *cobra.Command, c *cli.Client, root, id, branch, target string) bool {
	unrecorded := func(why any) bool {
		warnDone(cmd, "%s is on %s, but the merge was not recorded on %s: %v", branch, target, id, why)
		return false
	}
	remote, ok := gitexec.Line(root, "remote", "get-url", "origin")
	if !ok {
		return unrecorded("this clone has no origin remote to name the repo")
	}
	sha, ok := gitexec.Line(root, "rev-parse", target)
	if !ok {
		return unrecorded("could not read the commit " + target + " is at")
	}
	if _, _, err := c.ReportMerge(cmd.Context(), remote, sha, []string{id}); err != nil {
		return unrecorded(err)
	}
	return true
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
