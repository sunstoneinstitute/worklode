package cli

import (
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/workflow"
)

func TestWorkflowsRender(t *testing.T) {
	for _, tc := range []struct {
		name string
		resp model.ProjectWorkflowsResponse
		want string
	}{
		{
			"chosen",
			model.ProjectWorkflowsResponse{
				ProjectWorkflows: model.ProjectWorkflows{
					Default: "dataset",
					Workflows: map[string]model.Workflow{
						"tooling": {States: []string{"draft", "ready", "in_progress", "completed", "abandoned"}},
						"dataset": {
							Description: "Data work",
							States:      []string{"draft", "ready", "in_progress", "in_review", "merged", "completed", "abandoned"},
							Transitions: []model.WorkflowTransition{{"in_progress", "in_review"}, {"in_review", "merged"}},
						},
					},
					Automations: []model.Automation{
						{Name: "hand-in", On: model.AutomationTrigger{To: "in_progress"}, Then: model.AutomationThen{To: "in_review"}},
						{
							Name:   "judge",
							On:     model.AutomationTrigger{To: "in_review", From: "in_progress", Actor: "ada"},
							When:   &model.AutomationWhen{Kind: []string{"task", "bug"}, Workflow: []string{"dataset"}},
							Prompt: "The checklist is done.",
							Then:   model.AutomationThen{Choose: []string{"merged", "completed"}},
						},
					},
				},
				Warnings: []string{"something looks wrong"},
			},
			`dataset (the project's default): Data work
  states: draft, ready, in_progress, in_review, merged, completed, abandoned
  steps:  in_progress -> in_review, in_review -> merged
tooling
  states: draft, ready, in_progress, completed, abandoned
  steps:  only the ones every workflow has

automations, first match wins:
  1. hand-in: when a task enters in_progress, move it to in_review
  2. judge: when a task enters in_review from in_progress by ada, kind task or bug, workflow dataset, move it to merged or completed if a model agrees: "The checklist is done."

warning: something looks wrong
`,
		},
		{
			// A terminal acts on these and shows none of them.
			"hostile text",
			model.ProjectWorkflowsResponse{ProjectWorkflows: model.ProjectWorkflows{
				Default: "w",
				Workflows: map[string]model.Workflow{"w": {
					Description: "Donn\u00e9es \"ok\"\x1b[2J\n\u202egnp", States: []string{"ready"}}},
				Automations: []model.Automation{{
					Name: "a", On: model.AutomationTrigger{To: "merged", Actor: "a\x1bda"}, Then: model.AutomationThen{To: "released"}}},
			}},
			`w (the project's default): Données "ok"\x1b[2J\n\u202egnp
  states: ready
  steps:  only the ones every workflow has

automations, first match wins:
  1. a: when a task enters merged by a\x1bda, move it to released
`,
		},
		{
			// The stored object leaves the built-in workflow out when the
			// project declares others beside it.
			"built-in default beside another",
			model.ProjectWorkflowsResponse{ProjectWorkflows: model.ProjectWorkflows{
				Default:   "default",
				Workflows: map[string]model.Workflow{"tooling": {States: []string{"draft", "ready"}}},
			}},
			"default (the project's default, built in)\n  states: " + strings.Join(workflow.BuiltinWorkflow().States, ", ") + "\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b strings.Builder
			WorkflowsRender(&b, tc.resp)
			if got := b.String(); !strings.HasPrefix(got, tc.want) {
				t.Errorf("got\n%s\nwant\n%s", got, tc.want)
			}
		})
	}
}
