// signoffs.go serves a deliverable's versions and the publish gate that
// reads their sign-offs (WL-REQ-124, WL-REQ-1608).
package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// listDeliverableVersions handles GET /api/v1/deliverables/{id}/versions.
func (s *server) listDeliverableVersions(w http.ResponseWriter, r *http.Request) {
	d, err := s.st.GetDeliverable(r.Context(), r.PathValue("id"))
	var versions []model.DeliverableVersion
	if err == nil {
		versions, err = s.st.ListDeliverableVersions(r.Context(), d.ID)
	}
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, model.DeliverableVersionListResponse{Versions: versions})
}

// submitDeliverableVersion handles POST /api/v1/deliverables/{id}/versions:
// puts a new version up for sign-off (store.SubmitVersion). Submitting the
// current version again is a 409, so a double submit records one version.
func (s *server) submitDeliverableVersion(w http.ResponseWriter, r *http.Request) {
	var req model.SubmitVersionInput
	if err := readJSON(w, r, &req); err != nil {
		s.observeDeliverableVersion("invalid")
		writeBodyErr(w, err)
		return
	}
	d, err := s.st.GetDeliverable(r.Context(), r.PathValue("id"))
	var v *model.DeliverableVersion
	if err == nil {
		actor := actorIDFrom(r)
		err = s.recordEvent(r.Context(), "cli", "deliverable.version_submitted", map[string]string{
			"deliverable": d.ID, "project": d.Project, "ref": req.Ref, "url": req.URL,
			"note": string(req.Note), "actor": actor,
		}, func(tx *sql.Tx, eventID int64) (err error) {
			v, err = store.SubmitVersion(tx, s.st.Now(), eventID, d.ID, actor, req)
			return err
		})
	}
	s.observeDeliverableVersion(versionOutcome(err))
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, v)
}

// getPublishGate handles GET /api/v1/deliverables/{id}/publish-gate: may this
// version be published, and if not, what is missing. CI and the CMS publish
// button read it, so a no is a 200 with allowed false, and only a question
// that could not be answered is an error status.
func (s *server) getPublishGate(w http.ResponseWriter, r *http.Request) {
	var params model.PublishGateParams
	if err := readQuery(r, &params); err != nil {
		s.observePublishGate("error")
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	var gate *model.PublishGate
	d, err := s.st.GetDeliverable(r.Context(), r.PathValue("id"))
	if err == nil {
		gate, err = s.st.PublishGate(r.Context(), d.ID, params.Version)
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.observePublishGate("not_found")
	case err != nil:
		s.observePublishGate("error")
	case gate.Allowed:
		s.observePublishGate("allowed")
	default:
		s.observePublishGate("blocked")
	}
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, gate)
}

// noteApprovalAPI handles POST /api/v1/approvals/{id}/note: what an upstream
// change means for this deliverable, written before a prior approver says
// whether their approval still holds (WL-REQ-124).
func (s *server) noteApprovalAPI(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt64(w, r, "id")
	if !ok {
		s.observeApprovalAct("note", decisionInvalid)
		return
	}
	var req model.ApprovalNoteInput
	if err := readJSON(w, r, &req); err != nil {
		s.observeApprovalAct("note", decisionInvalid)
		writeBodyErr(w, err)
		return
	}
	if err := s.recordImpactNote(r.Context(), "cli", id, actorIDFrom(r), string(req.Note)); err != nil {
		s.approvalDecideAPIErr(w, err)
		return
	}
	a, err := s.st.GetApproval(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

// recordImpactNote is the write both note surfaces share; source names the
// surface. It counts the attempt on worklode_approval_acts_total.
func (s *server) recordImpactNote(ctx context.Context, source string, id int64, actor, note string) error {
	err := s.recordEvent(ctx, source, "approval.impact_noted", map[string]any{
		"approval_id": id, "actor": actor, "note": note,
	}, func(tx *sql.Tx, _ int64) error {
		return store.SetImpactNote(tx, id, note)
	})
	s.observeApprovalAct("note", approvalActOutcome(err))
	return err
}

// deliverableVersionOutcomes and publishGateOutcomes bound the outcome label
// of worklode_deliverable_versions_total and worklode_publish_gate_total.
var (
	deliverableVersionOutcomes = []string{"submitted", "invalid", "forbidden", "refused", "closed", "not_found", "error"}
	publishGateOutcomes        = []string{"allowed", "blocked", "not_found", "error"}
)

// versionOutcome classifies a SubmitVersion error for the outcome label.
// "refused" is the process saying not yet, or not this one again.
func versionOutcome(err error) string {
	switch {
	case err == nil:
		return "submitted"
	case errors.Is(err, store.ErrInvalidInput):
		return "invalid"
	case errors.Is(err, store.ErrForbidden):
		return "forbidden"
	case errors.Is(err, store.ErrProcess):
		return "refused"
	case errors.Is(err, store.ErrProjectClosed):
		return "closed"
	case errors.Is(err, store.ErrNotFound):
		return "not_found"
	default:
		return "error"
	}
}

// observeDeliverableVersion records one attempted submission.
// Nil-safe: tests build a *server directly without initMetrics.
func (s *server) observeDeliverableVersion(outcome string) {
	if s.deliverableVersions != nil {
		s.deliverableVersions.WithLabelValues(outcome).Inc()
	}
}

// observePublishGate records one answered publish gate. Nil-safe.
func (s *server) observePublishGate(outcome string) {
	if s.publishGates != nil {
		s.publishGates.WithLabelValues(outcome).Inc()
	}
}

// signoffRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var signoffRouteDocs = map[string]routeDoc{
	"GET /api/v1/deliverables/{id}/versions": {
		summary:   "List a deliverable's versions, newest first",
		responses: map[int]any{http.StatusOK: model.DeliverableVersionListResponse{}},
	},
	"POST /api/v1/deliverables/{id}/versions": {
		summary: "Submit a new version for sign-off",
		request: model.SubmitVersionInput{},
		responses: map[int]any{
			http.StatusCreated:             model.DeliverableVersion{},
			http.StatusForbidden:           model.ErrorResponse{},
			http.StatusConflict:            model.ErrorResponse{},
			http.StatusUnprocessableEntity: model.ErrorResponse{},
		},
	},
	"GET /api/v1/deliverables/{id}/publish-gate": {
		summary:   "Ask whether a version may be published",
		params:    model.PublishGateParams{},
		responses: map[int]any{http.StatusOK: model.PublishGate{}},
	},
	"POST /api/v1/approvals/{id}/note": {
		summary: "Say what an upstream change means for this deliverable",
		request: model.ApprovalNoteInput{},
		responses: map[int]any{
			http.StatusOK:                  model.Approval{},
			http.StatusConflict:            model.ErrorResponse{},
			http.StatusUnprocessableEntity: model.ErrorResponse{},
		},
	},
}
