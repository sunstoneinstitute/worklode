// signoffs.go serves a deliverable's versions and the publish gate that
// reads their sign-offs (WL-REQ-124, WL-REQ-1608).
package api

import (
	"net/http"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func (s *server) listDeliverableVersions(w http.ResponseWriter, r *http.Request)  { notBuilt(w) }
func (s *server) submitDeliverableVersion(w http.ResponseWriter, r *http.Request) { notBuilt(w) }
func (s *server) getPublishGate(w http.ResponseWriter, r *http.Request)           { notBuilt(w) }
func (s *server) noteApprovalAPI(w http.ResponseWriter, r *http.Request)          { notBuilt(w) }

// signoffRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var signoffRouteDocs = map[string]routeDoc{
	"GET /api/v1/deliverables/{id}/versions": {
		summary:   "List a deliverable's versions, newest first",
		responses: map[int]any{http.StatusOK: model.DeliverableVersionListResponse{}},
	},
	"POST /api/v1/deliverables/{id}/versions": {
		summary:   "Submit a new version for sign-off",
		request:   model.SubmitVersionInput{},
		responses: map[int]any{http.StatusCreated: model.DeliverableVersion{}},
	},
	"GET /api/v1/deliverables/{id}/publish-gate": {
		summary:   "Ask whether a version may be published",
		params:    model.PublishGateParams{},
		responses: map[int]any{http.StatusOK: model.PublishGate{}},
	},
	"POST /api/v1/approvals/{id}/note": {
		summary:   "Say what an upstream change means for this deliverable",
		request:   model.ApprovalNoteInput{},
		responses: map[int]any{http.StatusOK: model.Approval{}},
	},
}
