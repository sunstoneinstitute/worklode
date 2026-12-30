package model

import (
	"encoding/json"
	"fmt"
)

// WorkflowTransition is one directed edge between two task states, written
// ["merged", "released"] on the wire.
type WorkflowTransition [2]string

// UnmarshalJSON refuses a pair that is not exactly two states. encoding/json
// pads a short array and drops the tail of a long one, so a mistyped edge
// would otherwise be stored as a different edge.
func (t *WorkflowTransition) UnmarshalJSON(b []byte) error {
	var pair []string
	if err := json.Unmarshal(b, &pair); err != nil {
		return fmt.Errorf("a transition is a pair of states: %w", err)
	}
	if len(pair) != 2 {
		return fmt.Errorf("a transition is a pair of states, got %d", len(pair))
	}
	*t = WorkflowTransition{pair[0], pair[1]}
	return nil
}

// Workflow is one named state machine of a project (WL-REQ-148): the states it
// uses and, when Transitions is present, the complete list of entries into its
// optional states. Core edges hold in every workflow and are never listed.
type Workflow struct {
	Description string               `json:"description,omitempty"`
	States      []string             `json:"states"`
	Transitions []WorkflowTransition `json:"transitions,omitempty"`
}

// ProjectWorkflows is the projects.workflows column (WL-REQ-148): a project's
// named workflows, the one a task with no override resolves to, and its
// ordered automations.
type ProjectWorkflows struct {
	Default     string              `json:"default"`
	Workflows   map[string]Workflow `json:"workflows"`
	Automations []Automation        `json:"automations,omitempty"`
}

// ProjectWorkflowsResponse is the response body of GET and PUT
// /api/v1/projects/{id}/workflows. Warnings names what was stored but looks
// wrong, such as a repo's done_state outside the default workflow
// (WL-REQ-149); it is computed per response and never stored.
type ProjectWorkflowsResponse struct {
	ProjectWorkflows
	Warnings []string `json:"warnings,omitempty"`
}

// ProjectWorkflowsParams are the query parameters of
// GET /api/v1/projects/{id}/workflows.
type ProjectWorkflowsParams struct {
	// Before is the event of a workflow change: answer with what was in force
	// before it. 0 is what is in force now.
	Before int64 `query:"before,omitempty"`
}

// SetProjectWorkflowsParams are the query parameters of
// PUT /api/v1/projects/{id}/workflows.
type SetProjectWorkflowsParams struct {
	// DryRun answers what the write would, a refusal included, and writes
	// nothing.
	DryRun bool `query:"dry_run,omitempty"`
}

// ProjectWorkflowsSet is the payload of a project.workflows_set event
// (WL-REQ-151): the whole object as written and as it was before, and the names
// of the workflows that differ.
type ProjectWorkflowsSet struct {
	Project   string           `json:"project"`
	Actor     string           `json:"actor"`
	Workflows ProjectWorkflows `json:"workflows"`
	Previous  ProjectWorkflows `json:"previous"`
	Changed   []string         `json:"changed"`
}

// Automation is a project's standing instruction for when to take one of its
// workflow's legal transitions (WL-REQ-155).
type Automation struct {
	Name string            `json:"name"`
	On   AutomationTrigger `json:"on"`
	When *AutomationWhen   `json:"when,omitempty"`
	// Prompt is an optional prose condition a language model evaluates.
	Prompt string         `json:"prompt,omitempty"`
	Then   AutomationThen `json:"then"`
}

// AutomationTrigger is the transition an automation reacts to: To names the
// state entered, From and Actor optionally narrow it.
type AutomationTrigger struct {
	To    string `json:"to"`
	From  string `json:"from,omitempty"`
	Actor string `json:"actor,omitempty"`
}

// AutomationWhen holds the optional filters on the task; all must hold.
type AutomationWhen struct {
	Kind     []string `json:"kind,omitempty"`
	Workflow []string `json:"workflow,omitempty"`
}

// AutomationThen is exactly one of To, the single target, or Choose, the
// candidates a language model picks from.
type AutomationThen struct {
	To     string   `json:"to,omitempty"`
	Choose []string `json:"choose,omitempty"`
}
