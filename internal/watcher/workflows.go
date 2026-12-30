package watcher

import (
	"fmt"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/workflow"
)

// ruleReviewOnWorkflowChange is the "rule" metric label for the review of a
// workflow change (WL-REQ-1617).
const ruleReviewOnWorkflowChange = "review-on-workflow-change"

// evaluateWorkflowsSet is the control on workflow authorship, which no role
// gates (WL-REQ-1617): the change is live, and somebody reviews it. A write
// that changed nothing has nothing to review.
func evaluateWorkflowsSet(in Input) []Action {
	if in.WorkflowChange.Empty() {
		return nil
	}
	if in.OpenReviewTask != "" {
		return []Action{{Rule: ruleReviewOnWorkflowChange, Suppressed: true, NoteTask: in.OpenReviewTask}}
	}
	return []Action{{
		Rule:     ruleReviewOnWorkflowChange,
		TaskKind: "review",
		Title:    "Review workflow change on " + in.Project,
		Body:     workflowChangeBody(in),
	}}
}

func workflowChangeBody(in Input) string {
	d := in.WorkflowChange
	actor := in.Actor
	if actor == "" {
		actor = "Somebody"
	}
	workflows := "none"
	if len(d.Workflows) > 0 {
		workflows = strings.Join(d.Workflows, ", ")
	}
	lines := []string{"- Workflows changed: " + workflows}
	if d.OldDefault != d.NewDefault {
		lines = append(lines, fmt.Sprintf("- Default workflow: %s, was %s", d.NewDefault, d.OldDefault))
	}
	lines = append(lines, "- Automations: "+automationChange(d))
	return fmt.Sprintf(`%s changed the workflows of project %s. The change is already in force.

%s

Check that these are the steps and automations the project wants.
%s shows what is in force. Event %d holds the
version before this change under %s; write it back with
%s to undo the change.

A further change made while this task is open is noted on its timeline and
gets no task of its own, so review the version in force.`,
		actor, in.Project, strings.Join(lines, "\n"),
		"`lode project workflow "+in.Project+"`", in.EventID, "`previous`",
		"`lode project set workflow "+in.Project+" --file <json>`")
}

// automationChange lists the automations a change added, removed, changed and
// reordered, leaving out what did not happen.
func automationChange(d workflow.Diff) string {
	var parts []string
	for _, group := range []struct {
		verb  string
		names []string
	}{{"added", d.AutomationsAdded}, {"removed", d.AutomationsRemoved}, {"changed", d.AutomationsChanged}} {
		if len(group.names) > 0 {
			parts = append(parts, group.verb+" "+strings.Join(group.names, ", "))
		}
	}
	if d.AutomationsReordered {
		parts = append(parts, "order changed")
	}
	if len(parts) == 0 {
		return "none"
	}
	return strings.Join(parts, "; ")
}
