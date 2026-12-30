// intake.go serves the path from a shared idea to a project (WL-REQ-1609,
// WL-REQ-1610): the candidate list, one candidate's dossier, and the acts of
// Selection. The two editorial sign-offs are decided on
// POST /api/v1/approvals/{id}/decide like every other approval.
package api

import (
	"net/http"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func (s *server) listIntake(w http.ResponseWriter, r *http.Request)        { notBuilt(w) }
func (s *server) getIntake(w http.ResponseWriter, r *http.Request)         { notBuilt(w) }
func (s *server) startSelection(w http.ResponseWriter, r *http.Request)    { notBuilt(w) }
func (s *server) recordGate1(w http.ResponseWriter, r *http.Request)       { notBuilt(w) }
func (s *server) recordGate2(w http.ResponseWriter, r *http.Request)       { notBuilt(w) }
func (s *server) putLaunchProposal(w http.ResponseWriter, r *http.Request) { notBuilt(w) }
func (s *server) closeIntake(w http.ResponseWriter, r *http.Request)       { notBuilt(w) }

func notBuilt(w http.ResponseWriter) { writeErr(w, http.StatusNotImplemented, "not built yet") }

// intakeRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var intakeRouteDocs = map[string]routeDoc{
	"GET /api/v1/intake": {
		summary:   "List shared ideas with their place in the pipeline",
		responses: map[int]any{http.StatusOK: model.IntakeListResponse{}},
	},
	"GET /api/v1/intake/{id}": {
		summary:   "Read one idea's dossier by its intake task",
		responses: map[int]any{http.StatusOK: model.IntakeCandidate{}},
	},
	"POST /api/v1/intake/{id}/selection": {
		summary:   "Start Selection on an adopted idea",
		responses: map[int]any{http.StatusOK: model.IntakeCandidate{}},
	},
	"POST /api/v1/intake/{id}/gate1": {
		summary:   "Record Gate 1: accept and authorize pre-research, or not yet",
		request:   model.Gate1Input{},
		responses: map[int]any{http.StatusOK: model.IntakeCandidate{}},
	},
	"POST /api/v1/intake/{id}/gate2": {
		summary:   "Record Gate 2: accept, narrow, park or stop",
		request:   model.Gate2Input{},
		responses: map[int]any{http.StatusOK: model.IntakeCandidate{}},
	},
	"PUT /api/v1/intake/{id}/proposal": {
		summary:   "Change the proposed project while the sign-offs are open",
		request:   model.LaunchProposal{},
		responses: map[int]any{http.StatusOK: model.IntakeCandidate{}},
	},
	"POST /api/v1/intake/{id}/close": {
		summary:   "Close an idea that Editorial Evaluation sent back",
		request:   model.CloseIntakeInput{},
		responses: map[int]any{http.StatusOK: model.IntakeCandidate{}},
	},
}
