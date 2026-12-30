package cli

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/workflow"
)

// GetProjectWorkflows calls GET /api/v1/projects/{id}/workflows: the project's
// workflows and automations, or the built-in workflow when it chose none
// (WL-REQ-151).
func (c *Client) GetProjectWorkflows(ctx context.Context, project string) (model.ProjectWorkflowsResponse, []byte, error) {
	return c.ProjectWorkflowsBefore(ctx, project, 0)
}

// ProjectWorkflowsBefore is GetProjectWorkflows as it answered before the
// change recorded as event; 0 is now.
func (c *Client) ProjectWorkflowsBefore(ctx context.Context, project string, event int64) (model.ProjectWorkflowsResponse, []byte, error) {
	return doJSON[model.ProjectWorkflowsResponse](ctx, c, http.MethodGet,
		withParams(workflowsPath(project), model.ProjectWorkflowsParams{Before: event}), nil, "project workflows")
}

// SetProjectWorkflows calls PUT /api/v1/projects/{id}/workflows, replacing the
// project's workflows and automations with pw. It returns what a read now
// answers, with the server's warnings.
func (c *Client) SetProjectWorkflows(ctx context.Context, project string, pw model.ProjectWorkflows) (model.ProjectWorkflowsResponse, []byte, error) {
	return doJSON[model.ProjectWorkflowsResponse](ctx, c, http.MethodPut, workflowsPath(project), pw, "project workflows")
}

// CheckProjectWorkflows answers what SetProjectWorkflows would, refusals and
// warnings included, and writes nothing.
func (c *Client) CheckProjectWorkflows(ctx context.Context, project string, pw model.ProjectWorkflows) (model.ProjectWorkflowsResponse, []byte, error) {
	return doJSON[model.ProjectWorkflowsResponse](ctx, c, http.MethodPut,
		withParams(workflowsPath(project), model.SetProjectWorkflowsParams{DryRun: true}), pw, "project workflows")
}

func workflowsPath(project string) string {
	return "/api/v1/projects/" + url.PathEscape(project) + "/workflows"
}

// WorkflowsRender prints a project's workflows with the steps each declares on
// top of the ones every workflow has, then its automations in the order they
// are tried, then any warnings.
func WorkflowsRender(w io.Writer, resp model.ProjectWorkflowsResponse) {
	workflows := maps.Clone(resp.Workflows)
	if _, ok := workflows[resp.Default]; !ok && resp.Default == workflow.DefaultName {
		if workflows == nil {
			workflows = map[string]model.Workflow{}
		}
		workflows[workflow.DefaultName] = workflow.BuiltinWorkflow()
	}
	for _, name := range slices.Sorted(maps.Keys(workflows)) {
		wf := workflows[name]
		var marks []string
		if name == resp.Default {
			marks = append(marks, "the project's default")
		}
		if name == workflow.DefaultName {
			marks = append(marks, "built in")
		}
		fmt.Fprint(w, name)
		if len(marks) > 0 {
			fmt.Fprintf(w, " (%s)", strings.Join(marks, ", "))
		}
		if wf.Description != "" {
			fmt.Fprintf(w, ": %s", printable(wf.Description))
		}
		entries := workflow.Entries(wf)
		steps := make([]string, len(entries))
		for i, e := range entries {
			steps[i] = e[0] + " -> " + e[1]
		}
		fmt.Fprintf(w, "\n  states: %s\n  steps:  %s\n", strings.Join(wf.States, ", "),
			cmp.Or(strings.Join(steps, ", "), "only the ones every workflow has"))
	}
	if len(resp.Automations) > 0 {
		fmt.Fprintln(w, "\nautomations, first match wins:")
		for i, a := range resp.Automations {
			fmt.Fprintf(w, "  %d. %s: %s\n", i+1, a.Name, automationSummary(a))
		}
	}
	for _, warning := range resp.Warnings {
		fmt.Fprintf(w, "\nwarning: %s\n", warning)
	}
}

// automationSummary reads an automation as one line.
func automationSummary(a model.Automation) string {
	s := "when a task enters " + a.On.To
	if a.On.From != "" {
		s += " from " + a.On.From
	}
	if a.On.Actor != "" {
		s += " by " + printable(a.On.Actor)
	}
	if a.When != nil {
		if len(a.When.Kind) > 0 {
			s += ", kind " + strings.Join(a.When.Kind, " or ")
		}
		if len(a.When.Workflow) > 0 {
			s += ", workflow " + strings.Join(a.When.Workflow, " or ")
		}
	}
	s += ", move it to " + strings.Join(workflow.Targets(a), " or ")
	if a.Prompt != "" {
		s += fmt.Sprintf(" if a model agrees: %q", a.Prompt)
	}
	return s
}

// printable escapes the characters of s a terminal acts on and does not show,
// such as a control or a change of writing direction, and leaves the rest.
func printable(s string) string {
	var b strings.Builder
	for _, r := range s {
		if strconv.IsPrint(r) {
			b.WriteRune(r)
			continue
		}
		b.WriteString(strings.Trim(strconv.QuoteRune(r), "'"))
	}
	return b.String()
}
