package api

import (
	"database/sql"
	"errors"
	"net/http"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// assignmentAction is the shared body of the four assignment endpoints: one
// recorded event, the outcome counted under its action label, then the
// updated task. They differ only in the event they record, the label they
// count under, and what apply does — everything else was copied four times.
func (s *server) assignmentAction(w http.ResponseWriter, r *http.Request,
	id, eventType, action string, payload any,
	apply func(tx *sql.Tx, eventID int64) error) {
	err := s.recordEvent(r.Context(), "cli", eventType, payload, apply)
	if err != nil && !errors.Is(err, store.ErrNoChange) {
		s.mapStoreErr(w, err)
		return
	}
	s.observeAssignment(action)

	t, err := s.st.GetTask(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// assignTask handles POST /api/v1/tasks/{id}/assign: sets the task's
// assignee to the request body's assignee, or the caller when omitted. This
// is the human-ownership counterpart to claim — it does not take a lease or
// change state. On an idea in intake it is how a person adopts the idea.
func (s *server) assignTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req model.AssignInput
	if err := readOptionalJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	assignee := req.Assignee
	if assignee == "" {
		assignee = actorIDFrom(r)
	}
	sub := subjectFrom(r)
	s.assignmentAction(w, r, id, "task.assigned", "assign",
		map[string]string{"task": id, "assignee": assignee, "actor": sub.ActorID},
		func(tx *sql.Tx, eventID int64) error {
			adopted, err := store.AssignTaskAs(tx, s.st.Now(), id, assignee, sub.ActorID, sub.HasRole(RoleAdmin), eventID)
			if err == nil && adopted {
				s.observeIntake(intakeAdopted)
			}
			return err
		})
}

// unassignTask handles POST /api/v1/tasks/{id}/unassign: clears the task's
// assignee. No body.
func (s *server) unassignTask(w http.ResponseWriter, r *http.Request) {
	id, sub := r.PathValue("id"), subjectFrom(r)
	s.assignmentAction(w, r, id, "task.unassigned", "unassign",
		map[string]string{"task": id, "actor": sub.ActorID},
		func(tx *sql.Tx, eventID int64) error {
			return store.UnassignTaskAs(tx, s.st.Now(), id, sub.ActorID, sub.HasRole(RoleAdmin), eventID)
		})
}

// startTask handles POST /api/v1/tasks/{id}/start: moves a ready task to
// in_progress on behalf of the caller without taking a lease, auto-assigning
// the caller when the task is unassigned (see store.StartTask). No body.
func (s *server) startTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	actorID := actorIDFrom(r)
	s.assignmentAction(w, r, id, "task.started", "start",
		map[string]string{"task": id, "actor": actorID},
		func(tx *sql.Tx, eventID int64) error {
			_, err := store.StartTask(tx, s.st.Now(), id, actorID, eventID)
			return err
		})
}

// stopTask handles POST /api/v1/tasks/{id}/stop: moves an in_progress task
// assigned to the caller back to ready, the assignment-based counterpart to
// release (see store.StopTask). A task held by an active lease must be
// released through release instead: this 422s rather than touching the
// lease. No body.
func (s *server) stopTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	actorID := actorIDFrom(r)
	s.assignmentAction(w, r, id, "task.stopped", "stop",
		map[string]string{"task": id, "actor": actorID},
		func(tx *sql.Tx, eventID int64) error {
			return store.StopTask(tx, s.st.Now(), id, actorID, eventID)
		})
}

// assignRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var assignRouteDocs = map[string]routeDoc{
	"POST /api/v1/tasks/{id}/assign": {
		summary:   "Assign a task to an actor",
		request:   model.AssignInput{},
		responses: map[int]any{http.StatusOK: model.Task{}},
	},
	"POST /api/v1/tasks/{id}/unassign": {
		summary:   "Clear a task's assignee",
		responses: map[int]any{http.StatusOK: model.Task{}},
	},
	"POST /api/v1/tasks/{id}/start": {
		summary:   "Start a ready task without taking a lease",
		responses: map[int]any{http.StatusOK: model.Task{}},
	},
	"POST /api/v1/tasks/{id}/stop": {
		summary:   "Stop an in-progress task back to ready",
		responses: map[int]any{http.StatusOK: model.Task{}},
	},
}
