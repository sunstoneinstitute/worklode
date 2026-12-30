// terms.go serves definition rules as terms (WL-REQ-1368): the term page
// at /projects/{proj}/term/{slug} and the project's term list. A term's
// rule keeps its own page at /projects/{proj}/rule/{n}.

package api

import (
	"net/http"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// listTerms handles GET /api/v1/projects/{id}/terms: the project's own
// definitions with their slugs. No dedicated metric: a list is
// http_requests_total's {route, code}.
func (s *server) listTerms(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("id")
	if _, err := s.st.GetProject(r.Context(), projectID); err != nil {
		s.mapStoreErr(w, err)
		return
	}
	terms, err := s.st.ListTerms(r.Context(), projectID)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, terms)
}

// getTerm handles GET /api/v1/projects/{id}/terms/{slug}: the term resolved
// in the project, its own definition first, then the instance glossary's.
func (s *server) getTerm(w http.ResponseWriter, r *http.Request) {
	var p model.BodyParams
	if err := readQuery(r, &p); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	wantBlocks, ok := asBlocks(w, p)
	if !ok {
		return
	}
	projectID := r.PathValue("id")
	if _, err := s.st.GetProject(r.Context(), projectID); err != nil {
		s.mapStoreErr(w, err)
		return
	}
	term, err := s.st.ResolveTerm(r.Context(), projectID, r.PathValue("slug"))
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	detail := model.TermDetail{Term: *term}
	if wantBlocks {
		// Its references resolve in the project that reads the term
		if detail.BlocksBody, err = s.readingBlocks(r.Context(), p, "rule", term.Rule.Body, projectID, nil); err != nil {
			s.mapStoreErr(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, detail)
}

// termPage handles GET /projects/{proj}/term/{slug}, a definition's canonical
// page. It answers 404 for a term the project does not resolve; the SPA draws
// the page.
func (s *server) termPage(w http.ResponseWriter, r *http.Request) {
	p, redirected := s.projectFromPath(w, r, r.PathValue("proj"))
	if p == nil || redirected {
		return
	}
	if _, err := s.st.ResolveTerm(r.Context(), p.ID, r.PathValue("slug")); err != nil {
		s.webStoreErr(w, err)
		return
	}
	s.spaShell(w, r)
}

// termRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var termRouteDocs = map[string]routeDoc{
	"GET /api/v1/projects/{id}/terms": {
		summary:   "List a project's definition rules as terms, with their slugs",
		responses: map[int]any{http.StatusOK: []model.Term{}},
	},
	"GET /api/v1/projects/{id}/terms/{slug}": {
		summary:   "Resolve a term in a project, with the rules that need it; ?as=blocks adds its definition as editor blocks",
		responses: map[int]any{http.StatusOK: model.TermDetail{}},
		params:    model.BodyParams{},
	},
}
