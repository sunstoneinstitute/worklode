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
		act := Action{Rule: ruleReviewOnWorkflowChange, Suppressed: true}
		// A replay of the change the task was minted for is no further change.
		if in.EventID > in.OpenReviewChange {
			act.NoteTask = in.OpenReviewTask
			act.Note = fmt.Sprintf("%s changed the workflow again: %s (event %d)", changeActor(in), in.WorkflowChange, in.EventID)
		}
		return []Action{act}
	}
	return []Action{{
		Rule:     ruleReviewOnWorkflowChange,
		TaskKind: "review",
		Title:    "Review workflow change on " + in.Project,
		Body:     workflowChangeBody(in),
	}}
}

func changeActor(in Input) string {
	if in.Actor == "" {
		return "Somebody"
	}
	return in.Actor
}

func workflowChangeBody(in Input) string {
	d := in.WorkflowChange
	workflows := "none"
	if len(d.Workflows) > 0 {
		workflows = strings.Join(d.Workflows, ", ")
	}
	lines := []string{"- Workflows changed: " + workflows}
	if d.OldDefault != d.NewDefault {
		lines = append(lines, fmt.Sprintf("- Default workflow: %s, was %s", d.NewDefault, d.OldDefault))
	}
	lines = append(lines, "- Automations: "+automationChange(d))
	return fmt.Sprintf(`%[1]s changed the workflows of project %[2]s. The change is already in force.

%[3]s

Check that these are the steps and automations the project wants.
`+"`lode project workflow %[2]s`"+` shows what is in force.

To undo this change and every later one, write back the version before it:

    lode project workflow %[2]s --before %[4]d --json > before.json
    lode project set workflow %[2]s --file before.json

A further change made while this task is open gets no task of its own, so review
the version in force. This task's timeline names each one with its event number.
To undo only from that change on, put its number in place of %[4]d.`,
		changeActor(in), in.Project, strings.Join(lines, "\n"), in.EventID)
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
