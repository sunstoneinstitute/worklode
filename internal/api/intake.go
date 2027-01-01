// intake.go serves the path of a shared idea (WL-REQ-1609): one candidate's
// dossier.
package api

import (
	"net/http"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// getIntake handles GET /api/v1/intake/{id}, id being the intake task.
func (s *server) getIntake(w http.ResponseWriter, r *http.Request) {
	c, err := s.st.GetIntake(r.Context(), r.PathValue("id"))
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// intakeActions bounds worklode_intake_flow_total's one label, in the order an
// idea passes them.
var intakeActions = []string{intakeCaptured, intakeAdopted}

const (
	intakeCaptured = "captured"
	intakeAdopted  = "adopted"
)

// observeIntake counts one step an idea took. Nil-safe.
func (s *server) observeIntake(action string) {
	if s.intakeFlow == nil {
		return
	}
	s.intakeFlow.WithLabelValues(action).Inc()
}

// intakeRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var intakeRouteDocs = map[string]routeDoc{
	"GET /api/v1/intake/{id}": {
		summary:   "Read one idea's dossier by its intake task",
		responses: map[int]any{http.StatusOK: model.IntakeCandidate{}},
	},
}
