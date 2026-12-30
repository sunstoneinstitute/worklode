package api_test

// terms_test.go covers definition terms (WL-REQ-1368): a term's page at
// /projects/{proj}/term/{slug}, the term and the project's term list under
// GET /api/v1/projects/{id}/terms, and a definition's concept IRI through PATCH /api/v1/rules/{id}.

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func TestTermPageAndList(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	createDocViaAPI(t, h, token, model.CreateDocInput{Project: projID, Kind: "spec", Slug: "t", Body: ruleDocV1})
	def, concept := "definition", "https://worklode.io/ns/concept/requirement"
	if rr := doReq(t, h, http.MethodPatch, "/api/v1/rules/WL-REQ-1", token,
		model.RuleMetaInput{Kind: &def, Concept: &concept}); rr.Code != http.StatusOK {
		t.Fatalf("set definition = %d %s", rr.Code, rr.Body)
	}
	if rr := doReq(t, h, http.MethodPost, "/api/v1/rules/WL-REQ-3/edges", token,
		model.RuleEdgeInput{Type: "specDependsOn", To: "WL-RULE-1"}); rr.Code >= 300 {
		t.Fatalf("link specDependsOn = %d %s", rr.Code, rr.Body)
	}

	page := "/projects/" + projID + "/term/"
	rr := doReq(t, h, http.MethodGet, page+"one", "", nil)
	if rr.Code != http.StatusOK || strings.Contains(rr.Body.String(), `<nav aria-label="Primary"`) {
		t.Errorf("term page = %d, want the web app\n%.300s", rr.Code, rr.Body)
	}
	if rr := doReq(t, h, http.MethodGet, "/projects/WL/term/one", "", nil); rr.Code != http.StatusFound || rr.Header().Get("Location") != page+"one" {
		t.Errorf("term page by project key = %d %q", rr.Code, rr.Header().Get("Location"))
	}
	if rr := doReq(t, h, http.MethodGet, page+"nope", "", nil); rr.Code != http.StatusNotFound {
		t.Errorf("unknown term page = %d, want 404", rr.Code)
	}

	api := "/api/v1/projects/" + projID + "/terms/"
	var term model.TermDetail
	decodeInto(t, doReq(t, h, http.MethodGet, api+"one?as=blocks&reading=true", token, nil), &term)
	if term.Slug != "one" || term.Instance || term.Rule.Ref != "WL-RULE-1" || term.Rule.ConceptIRI != concept ||
		len(term.NeededBy) != 1 || term.NeededBy[0].From != "WL-REQ-3" || len(term.Blocks) != 1 || term.BodySHA256 != sha(string(term.Rule.Body)) {
		t.Errorf("term = %+v", term)
	}
	if rr := doReq(t, h, http.MethodGet, api+"one", token, nil); rr.Code != http.StatusOK || strings.Contains(rr.Body.String(), `"blocks"`) {
		t.Errorf("plain term = %d %s, want no blocks", rr.Code, rr.Body)
	}
	for path, want := range map[string]int{
		api + "nope":                         http.StatusNotFound,
		"/api/v1/projects/nowhere/terms/one": http.StatusNotFound,
		api + "one?as=html":                  http.StatusUnprocessableEntity,
	} {
		if rr := doReq(t, h, http.MethodGet, path, token, nil); rr.Code != want {
			t.Errorf("%s = %d, want %d", path, rr.Code, want)
		}
	}
	if rr := doReq(t, h, http.MethodGet, "/WL-RULE-1", "", nil); rr.Code != http.StatusFound ||
		rr.Header().Get("Location") != "/projects/"+projID+"/rule/1" {
		t.Errorf("/WL-RULE-1 = %d %q", rr.Code, rr.Header().Get("Location"))
	}

	rr = doReq(t, h, http.MethodGet, "/api/v1/projects/"+projID+"/terms", token, nil)
	var terms []model.Term
	if rr.Code != http.StatusOK {
		t.Fatalf("list terms = %d %s", rr.Code, rr.Body)
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &terms); err != nil {
		t.Fatal(err)
	}
	if len(terms) != 1 || terms[0].Slug != "one" || terms[0].Rule.Ref != "WL-RULE-1" || terms[0].Rule.ConceptIRI != concept {
		t.Errorf("terms = %+v", terms)
	}
	if rr := doReq(t, h, http.MethodGet, "/api/v1/projects/nowhere/terms", token, nil); rr.Code != http.StatusNotFound {
		t.Errorf("unknown project = %d, want 404", rr.Code)
	}

	bad := "https://worklode.io/ns/concept/nope"
	if rr := doReq(t, h, http.MethodPatch, "/api/v1/rules/WL-RULE-1", token,
		model.RuleMetaInput{Concept: &bad}); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("bad concept = %d, want 422", rr.Code)
	}
}
