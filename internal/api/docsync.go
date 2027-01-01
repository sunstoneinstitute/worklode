package api

import (
	"net/http"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// listDocsBehind handles GET /api/v1/projects/{id}/docs/sync: the project's specs
// that show a rule at an older version than its newest accepted one.
func (s *server) listDocsBehind(w http.ResponseWriter, r *http.Request) {
	out, err := s.st.DocsBehind(r.Context(), r.PathValue("id"))
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// syncDocs handles POST /api/v1/projects/{id}/docs/sync: move those specs, as the
// project's lead, its deputy or an administrator. The store decides who may, in
// the transaction that moves them.
func (s *server) syncDocs(w http.ResponseWriter, r *http.Request) {
	sub := subjectFrom(r)
	out, err := s.st.SyncDocs(r.Context(), r.PathValue("id"), sub.ActorID, sub.HasRole(RoleAdmin))
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// docSyncRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var docSyncRouteDocs = map[string]routeDoc{
	"GET /api/v1/projects/{id}/docs/sync": {
		summary:   "List a project's specs that show older rule text than the newest accepted one",
		responses: map[int]any{http.StatusOK: model.DocSync{}},
	},
	"POST /api/v1/projects/{id}/docs/sync": {
		summary:   "Move those specs to the newest accepted rule text (the project's lead, their deputy or an administrator)",
		responses: map[int]any{http.StatusOK: model.DocSync{}},
	},
}
