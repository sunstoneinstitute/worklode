// workflows.go: GET and PUT /api/v1/projects/{id}/workflows (WL-REQ-151), a
// project's own task states, transitions and automations.
package api

import (
	"errors"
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
	pw, err := s.st.GetProjectWorkflows(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	s.writeWorkflows(w, r, id, pw)
}

// putProjectWorkflows replaces the project's workflows and automations. The
// body is what GET answers, so the response-only warnings are read and ignored
// rather than refused as an unknown field.
func (s *server) putProjectWorkflows(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req model.ProjectWorkflowsResponse
	if err := readJSON(w, r, &req); err != nil {
		// An edge that is not a pair of states is the caller's invalid
		// workflow, found by the decoder before Validate could.
		s.observeWorkflowWrite(store.ErrInvalidInput)
		writeBodyErr(w, err)
		return
	}
	pw, err := s.st.SetProjectWorkflows(r.Context(), id, req.ProjectWorkflows, actorIDFrom(r))
	s.observeWorkflowWrite(err)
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
	writeJSON(w, http.StatusOK, model.ProjectWorkflowsResponse{
		ProjectWorkflows: pw, Warnings: workflow.Warnings(&pw, repos, tasks),
	})
}

// workflowRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var workflowRouteDocs = map[string]routeDoc{
	"GET /api/v1/projects/{id}/workflows": {
		summary:   "Show a project's workflows and automations, or the built-in workflow when it chose none",
		responses: map[int]any{http.StatusOK: model.ProjectWorkflowsResponse{}},
	},
	"PUT /api/v1/projects/{id}/workflows": {
		summary:   "Replace a project's workflows and automations; the change is in force at once and moves no task",
		request:   model.ProjectWorkflows{},
		responses: map[int]any{http.StatusOK: model.ProjectWorkflowsResponse{}},
	},
}
