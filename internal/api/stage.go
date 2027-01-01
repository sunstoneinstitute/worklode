// stage.go serves a project's derived stage and its lead's two acts on it:
// confirming the next stage and closing the project (WL-REQ-1602). The rules
// are the store's (stages.go, projectclose.go); a refusal carries its own
// sentence for the person who reads it.
package api

import (
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// getProjectStage handles GET /api/v1/projects/{id}/stage.
func (s *server) getProjectStage(w http.ResponseWriter, r *http.Request) {
	st, err := s.st.ProjectStage(r.Context(), r.PathValue("id"))
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	s.writeStage(w, r, st)
}

// writeStage answers with where a project stands, and what the caller may do
// about the open questions on its deliverables.
func (s *server) writeStage(w http.ResponseWriter, r *http.Request, st *model.ProjectStage) {
	gates := make([]*model.PublishGate, len(st.Deliverables))
	for i := range st.Deliverables {
		gates[i] = &st.Deliverables[i]
	}
	if err := s.addGateActs(r, gates...); err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

// enterStage handles POST /api/v1/projects/{id}/stage: the project lead or
// their deputy moves the project to the next stage, or back to an earlier one.
func (s *server) enterStage(w http.ResponseWriter, r *http.Request) {
	var req model.EnterStageInput
	if err := readJSON(w, r, &req); err != nil {
		s.stageTransitions.observe("invalid")
		writeBodyErr(w, err)
		return
	}
	req.Stage = strings.TrimSpace(req.Stage)
	projectID, actor, now := r.PathValue("id"), actorIDFrom(r), s.st.Now()
	var out *model.ProjectStage
	err := s.recordEvent(r.Context(), "cli", "project.stage_entered", map[string]string{
		"project": projectID, "stage": req.Stage, "by": actor,
	}, func(tx *sql.Tx, eventID int64) (err error) {
		out, err = store.EnterStage(tx, now, projectID, req, actor, eventID)
		return err
	})
	outcome := stageActOutcome(err)
	if outcome == "refused_reason" && !slices.Contains(model.Stages, req.Stage) {
		outcome = "invalid"
	}
	s.stageTransitions.observe(outcome)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	s.writeStage(w, r, out)
}

// closeProject handles POST /api/v1/projects/{id}/close: the project lead or
// their deputy closes the project and its Crew.
func (s *server) closeProject(w http.ResponseWriter, r *http.Request) {
	var req model.CloseProjectInput
	if err := readJSON(w, r, &req); err != nil {
		s.projectCloses.observe("invalid")
		writeBodyErr(w, err)
		return
	}
	projectID, actor, now := r.PathValue("id"), actorIDFrom(r), s.st.Now()
	var out *model.ProjectStage
	err := s.recordEvent(r.Context(), "cli", "project.closed", map[string]string{
		"project": projectID, "by": actor, "reason": strings.TrimSpace(req.Notes),
	}, func(tx *sql.Tx, eventID int64) (err error) {
		out, err = store.CloseProject(tx, now, projectID, req.Notes, actor, eventID)
		return err
	})
	s.projectCloses.observe(stageActOutcome(err))
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	s.writeStage(w, r, out)
}

// stageActOutcomes are every outcome label the two counters below carry:
// recorded, refused because the actor is neither the lead nor the deputy, because a reason is
// missing, because the process does not allow it yet, because the project is
// closed, an invalid request, and a fault.
var stageActOutcomes = []string{"recorded", "refused_lead", "refused_reason", "refused_process", "refused_closed", "invalid", "error"}

func stageActOutcome(err error) string {
	switch {
	case err == nil:
		return "recorded"
	case errors.Is(err, store.ErrForbidden):
		return "refused_lead"
	case errors.Is(err, store.ErrProjectClosed):
		return "refused_closed"
	case errors.Is(err, store.ErrProcess):
		return "refused_process"
	case errors.Is(err, store.ErrInvalidInput):
		return "refused_reason"
	case errors.Is(err, store.ErrNotFound):
		return "invalid"
	}
	return "error"
}

// outcomeCounter is a counter with one bounded outcome label. Nil-safe: tests
// build a *server without initMetrics.
type outcomeCounter struct{ vec *prometheus.CounterVec }

// newOutcomeCounter registers the counter and starts every outcome at zero, so
// an instance where nobody has acted reads as a flat zero and not as no-data.
func newOutcomeCounter(reg prometheus.Registerer, name, help string, outcomes []string) *outcomeCounter {
	c := &outcomeCounter{prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: name,
		Help: help + " Outcomes: " + strings.Join(outcomes, ", ") + ". The project and the actor are deliberately not labels.",
	}, []string{"outcome"})}
	reg.MustRegister(c.vec)
	for _, o := range outcomes {
		c.vec.WithLabelValues(o)
	}
	return c
}

func (c *outcomeCounter) observe(outcome string) {
	if c != nil {
		c.vec.WithLabelValues(outcome).Inc()
	}
}

// stageRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var stageRouteDocs = map[string]routeDoc{
	"GET /api/v1/projects/{id}/stage": {
		summary:   "Read where an investigation stands and what its lead or deputy may do next",
		responses: map[int]any{http.StatusOK: model.ProjectStage{}},
	},
	"POST /api/v1/projects/{id}/stage": {
		summary:   "Enter a stage (the project lead or their deputy)",
		request:   model.EnterStageInput{},
		responses: map[int]any{http.StatusOK: model.ProjectStage{}},
	},
	"POST /api/v1/projects/{id}/close": {
		summary:   "Close the project and its Crew (the project lead or their deputy)",
		request:   model.CloseProjectInput{},
		responses: map[int]any{http.StatusOK: model.ProjectStage{}},
	},
}
