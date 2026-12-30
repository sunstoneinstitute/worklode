// workflows.go: GET and PUT /api/v1/projects/{id}/workflows (WL-REQ-151), a
// project's own task states, transitions and automations.
package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
	"github.com/sunstoneinstitute/worklode/internal/workflow"
)

// workflowWriteOutcomes are every outcome label
// worklode_workflow_writes_total carries (WL-REQ-159).
var workflowWriteOutcomes = []string{"ok", "invalid", "error"}

// observeWorkflowWrite records one attempted workflow write, called exactly
// once per attempt. Nil-safe: tests build a *server directly without
// initMetrics.
func (s *server) observeWorkflowWrite(err error) {
	if s.workflowWrites == nil {
		return
	}
	outcome := "ok"
	switch {
	case errors.Is(err, store.ErrInvalidInput), errors.Is(err, store.ErrNotFound):
		outcome = "invalid"
	case err != nil:
		outcome = "error"
	}
	s.workflowWrites.WithLabelValues(outcome).Inc()
}

func (s *server) getProjectWorkflows(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var params model.ProjectWorkflowsParams
	if err := readQuery(r, &params); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var pw model.ProjectWorkflows
	var err error
	if params.Before != 0 {
		pw, err = s.st.ProjectWorkflowsBefore(r.Context(), id, params.Before)
	} else {
		pw, err = s.st.GetProjectWorkflows(r.Context(), id)
	}
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	s.writeWorkflows(w, r, id, pw)
}

// putProjectWorkflows replaces the project's workflows and automations. The
// body is what GET answers, warnings included. It is read by workflow.Decode
// and not by readJSON, whose errors name Go types.
func (s *server) putProjectWorkflows(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var params model.SetProjectWorkflowsParams
	if err := readQuery(r, &params); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxAPIBody))
	var req model.ProjectWorkflows
	if err == nil {
		if req, err = workflow.Decode(body); err != nil {
			err = fmt.Errorf("invalid workflows: %w", err)
		}
	}
	if err != nil {
		if !params.DryRun {
			s.observeWorkflowWrite(store.ErrInvalidInput)
		}
		writeBodyErr(w, err)
		return
	}
	var pw model.ProjectWorkflows
	if params.DryRun {
		pw, err = s.st.CheckProjectWorkflows(r.Context(), id, req)
	} else {
		pw, err = s.st.SetProjectWorkflows(r.Context(), id, req, actorIDFrom(r))
		s.observeWorkflowWrite(err)
	}
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	s.writeWorkflows(w, r, id, pw)
}

func (s *server) writeWorkflows(w http.ResponseWriter, r *http.Request, id string, pw model.ProjectWorkflows) {
	repos, err := s.st.ListRepos(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	tasks, err := s.st.WorkflowTasks(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	unmet, err := s.automationWarnings(r.Context(), pw.Automations)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, model.ProjectWorkflowsResponse{
		ProjectWorkflows: pw, Warnings: append(workflow.Warnings(&pw, repos, tasks), unmet...),
	})
}

// automationWarnings names the automations that cannot act on this server
// whatever the workflows say: one that asks a model where none is configured
// (WL-REQ-1623), and one that waits for an actor nobody has heard of or whose
// moves set nothing off.
func (s *server) automationWarnings(ctx context.Context, list []model.Automation) ([]string, error) {
	var out []string
	for _, a := range list {
		if a.Prompt != "" && (s.automationLLM == nil || s.automationLLM.URL == "") {
			out = append(out, fmt.Sprintf(
				"automation %q has a prompt, and this server has no model to judge it: the automation never acts until an operator sets LODE_AUTOMATION_LLM_URL",
				a.Name))
		}
		switch a.On.Actor {
		case "", "github", "flux", "system":
			// The last three move tasks without a row in actors.
			continue
		case automationsActorID:
			out = append(out, fmt.Sprintf(
				"automation %q waits for moves that automations make, and those set off no automation: it never acts", a.Name))
			continue
		}
		_, err := s.st.GetActor(ctx, a.On.Actor)
		if errors.Is(err, store.ErrNotFound) {
			out = append(out, fmt.Sprintf(
				"automation %q acts only on moves by %s, and nobody here has that actor id: it never acts until somebody does",
				a.Name, workflow.Quote(a.On.Actor)))
		} else if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// workflowRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var workflowRouteDocs = map[string]routeDoc{
	"GET /api/v1/projects/{id}/workflows": {
		summary:   "Show a project's workflows and automations, or the built-in workflow when it chose none",
		params:    model.ProjectWorkflowsParams{},
		responses: map[int]any{http.StatusOK: model.ProjectWorkflowsResponse{}},
	},
	"PUT /api/v1/projects/{id}/workflows": {
		summary:   "Replace a project's workflows and automations; the change is in force at once and moves no task",
		params:    model.SetProjectWorkflowsParams{},
		request:   model.ProjectWorkflows{},
		responses: map[int]any{http.StatusOK: model.ProjectWorkflowsResponse{}},
	},
}
