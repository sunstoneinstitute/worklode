// intake.go serves the path from a shared idea to a project (WL-REQ-1609,
// WL-REQ-1610): the candidate list, one candidate's dossier, and the acts of
// Selection. The two editorial sign-offs are decided on
// POST /api/v1/approvals/{id}/decide like every other approval.
package api

import (
	"errors"
	"net/http"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// writeIntakeErr maps an intake store error. A store.FieldError is 422 naming
// the field and saying what to enter; every other refusal carries the store's
// own sentence, which says what is missing and who can do it.
func (s *server) writeIntakeErr(w http.ResponseWriter, err error) {
	var fe *store.FieldError
	if errors.As(err, &fe) {
		writeJSON(w, http.StatusUnprocessableEntity, model.ErrorResponse{
			Error: fe.Msg, Fields: map[string]string{fe.Field: fe.Msg}})
		return
	}
	s.mapStoreErr(w, err)
}

// writeCandidate answers an act of Selection with the candidate as it now
// stands, counting it under action.
func (s *server) writeCandidate(w http.ResponseWriter, r *http.Request, c *model.IntakeCandidate, err error, action string) {
	if err != nil {
		s.writeIntakeErr(w, err)
		return
	}
	s.observeIntake(action)
	if c.Phase == model.IntakeKilled && action != intakeKilled {
		s.observeIntake(intakeKilled)
	}
	s.answerCandidate(w, r, c)
}

// answerCandidate writes one candidate with the people who can sign it off.
func (s *server) answerCandidate(w http.ResponseWriter, r *http.Request, c *model.IntakeCandidate) {
	if err := s.st.AddEditorialSigners(r.Context(), s.flows, c); err != nil {
		s.writeIntakeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

// listIntake handles GET /api/v1/intake.
func (s *server) listIntake(w http.ResponseWriter, r *http.Request) {
	candidates, err := s.st.ListIntake(r.Context())
	if err != nil {
		s.writeIntakeErr(w, err)
		return
	}
	each := make([]*model.IntakeCandidate, len(candidates))
	for i := range candidates {
		each[i] = &candidates[i]
	}
	if err := s.st.AddEditorialSigners(r.Context(), s.flows, each...); err != nil {
		s.writeIntakeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, model.IntakeListResponse{Candidates: candidates})
}

// getIntake handles GET /api/v1/intake/{id}, id being the intake task.
func (s *server) getIntake(w http.ResponseWriter, r *http.Request) {
	c, err := s.st.GetIntake(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeIntakeErr(w, err)
		return
	}
	s.answerCandidate(w, r, c)
}

// startSelection handles POST /api/v1/intake/{id}/selection. No body.
func (s *server) startSelection(w http.ResponseWriter, r *http.Request) {
	c, err := s.st.StartSelection(r.Context(), actorIDFrom(r), r.PathValue("id"))
	s.writeCandidate(w, r, c, err, intakeSelectionStarted)
}

// recordGate1 handles POST /api/v1/intake/{id}/gate1.
func (s *server) recordGate1(w http.ResponseWriter, r *http.Request) {
	var in model.Gate1Input
	if err := readJSON(w, r, &in); err != nil {
		writeBodyErr(w, err)
		return
	}
	c, err := s.st.RecordGate1(r.Context(), actorIDFrom(r), r.PathValue("id"), in)
	s.writeCandidate(w, r, c, err, intakeGate1Recorded)
}

// recordGate2 handles POST /api/v1/intake/{id}/gate2.
func (s *server) recordGate2(w http.ResponseWriter, r *http.Request) {
	var in model.Gate2Input
	if err := readJSON(w, r, &in); err != nil {
		writeBodyErr(w, err)
		return
	}
	c, err := s.st.RecordGate2(r.Context(), actorIDFrom(r), r.PathValue("id"), in, s.flows)
	s.writeCandidate(w, r, c, err, intakeGate2Recorded)
}

// putLaunchProposal handles PUT /api/v1/intake/{id}/proposal.
func (s *server) putLaunchProposal(w http.ResponseWriter, r *http.Request) {
	var in model.LaunchProposal
	if err := readJSON(w, r, &in); err != nil {
		writeBodyErr(w, err)
		return
	}
	c, err := s.st.PutProposal(r.Context(), actorIDFrom(r), r.PathValue("id"), in)
	s.writeCandidate(w, r, c, err, intakeProposalChanged)
}

// closeIntake handles POST /api/v1/intake/{id}/close.
func (s *server) closeIntake(w http.ResponseWriter, r *http.Request) {
	var in model.CloseIntakeInput
	if err := readJSON(w, r, &in); err != nil {
		writeBodyErr(w, err)
		return
	}
	c, err := s.st.CloseIntake(r.Context(), actorIDFrom(r), r.PathValue("id"), in.Reason)
	s.writeCandidate(w, r, c, err, intakeKilled)
}

// intakeActions bounds worklode_intake_flow_total's one label, in the order an
// idea passes them.
var intakeActions = []string{intakeCaptured, intakeAdopted, intakeSelectionStarted,
	intakeGate1Recorded, intakeGate2Recorded, intakeProposalChanged, intakeSentBack,
	intakePromoted, intakeKilled}

const (
	intakeCaptured         = "captured"
	intakeAdopted          = "adopted"
	intakeSelectionStarted = "selection_started"
	intakeGate1Recorded    = "gate1_recorded"
	intakeGate2Recorded    = "gate2_recorded"
	intakeProposalChanged  = "proposal_changed"
	intakeSentBack         = "sent_back"
	intakePromoted         = "promoted"
	intakeKilled           = "killed"
)

// observeIntake counts one step an idea took. Nil-safe.
func (s *server) observeIntake(action string) {
	if s.intakeFlow == nil {
		return
	}
	s.intakeFlow.WithLabelValues(action).Inc()
}

// observeEditorialDecision counts what a recorded decision did to an idea.
// Decisions on anything else count nothing.
func (s *server) observeEditorialDecision(a *model.Approval, promotedTo string) {
	switch {
	case promotedTo != "":
		s.observeIntake(intakePromoted)
	case store.IsEditorialSignOff(a) && a.State != "approved":
		s.observeIntake(intakeSentBack)
	}
}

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
