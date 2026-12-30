package api_test

// rulepage_test.go covers the rule page's address (S20): the SPA shell at
// GET /projects/{proj}/rule/{n} and its version sibling, their 404s and
// redirects, and the /rules/{ref} resolving redirect. It also covers what the
// page reads: a version as blocks, and whether the caller may accept.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestRulePageAndRedirects covers S20's rule address and its redirects:
// an uppercase project key, and the /rules/{ref} resolving redirect.
func TestRulePageAndRedirects(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	createDocViaAPI(t, h, token, model.CreateDocInput{Project: projID, Kind: "spec", Slug: "t", Body: ruleDocV1})

	shell := doReq(t, h, http.MethodGet, "/projects", "", nil).Body.String()
	for _, path := range []string{"/rule/2", "/rule/2/1"} {
		rr := doReq(t, h, http.MethodGet, "/projects/"+projID+path, "", nil)
		if rr.Code != http.StatusOK || rr.Body.String() != shell {
			t.Errorf("%s = %d, want the app's shell", path, rr.Code)
		}
	}
	for path, want := range map[string]string{
		"/rules/WL-REQ-2":                  "/projects/" + projID + "/rule/2",
		"/projects/WL/rule/2":              "/projects/" + projID + "/rule/2",
		"/projects/WL/rule/2/1?view=draft": "/projects/" + projID + "/rule/2/1?view=draft",
	} {
		rr := doReq(t, h, http.MethodGet, path, "", nil)
		if rr.Code != http.StatusFound || rr.Header().Get("Location") != want {
			t.Errorf("%s = %d %q, want 302 %q", path, rr.Code, rr.Header().Get("Location"), want)
		}
	}
	for _, path := range []string{
		"/projects/" + projID + "/rule/99",
		"/projects/" + projID + "/rule/0",
		"/projects/" + projID + "/rule/two",
		"/projects/" + projID + "/rule/2/9",
		"/projects/" + projID + "/rule/2/one",
		"/projects/" + projID + "/feature/1",
		"/rules/nope",
		"/projects/nowhere/rule/2",
	} {
		if rr := doReq(t, h, http.MethodGet, path, "", nil); rr.Code != http.StatusNotFound {
			t.Errorf("%s = %d, want 404", path, rr.Code)
		}
	}
}

// TestRuleVersionAsBlocks: any version of a rule reads as blocks of that
// version's text, and ?reading=true links its references (WL-REQ-1911).
func TestRuleVersionAsBlocks(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	doc := createDocViaAPI(t, h, token, model.CreateDocInput{Project: projID, Kind: "spec", Slug: "t", Body: ruleDocV1})
	acceptDocViaAPI(t, h, token, doc.ID)
	if rr := doReq(t, h, http.MethodPut, "/api/v1/rules/WL-REQ-2", token,
		model.EditRuleInput{Heading: "Sub renamed", Body: "\nB changed, see WL-REQ-1.\n\n"}); rr.Code != http.StatusOK {
		t.Fatalf("edit rule = %d %s", rr.Code, rr.Body)
	}
	for _, tc := range []struct {
		query, heading, text string
		links                int
	}{
		{"/versions/1?as=blocks", "Sub", "B.", 0},
		{"/versions/2?as=blocks", "Sub renamed", "B changed, see WL-REQ-1.", 0},
		{"/versions/2?as=blocks&reading=true", "Sub renamed", "B changed, see WL-REQ-1.", 1},
		{"?as=blocks&reading=true", "Sub renamed", "B changed, see WL-REQ-1.", 1},
	} {
		var got model.RuleVersionDetail
		decodeInto(t, doReq(t, h, http.MethodGet, "/api/v1/rules/WL-REQ-2"+tc.query, token, nil), &got)
		if string(got.Heading) != tc.heading || got.BodySHA256 != sha(string(got.Body)) || len(got.Blocks) != 1 {
			t.Fatalf("%s: heading %q, sha %q, %d blocks", tc.query, got.Heading, got.BodySHA256, len(got.Blocks))
		}
		text, links := "", 0
		for _, run := range got.Blocks[0].Content {
			if run.Type == "link" {
				links++
				if run.Href != "/rules/WL-REQ-1" {
					t.Errorf("%s: link to %q", tc.query, run.Href)
				}
				run = run.Content[0]
			}
			text += run.Text
		}
		if text != tc.text || links != tc.links {
			t.Errorf("%s: text %q with %d links, want %q with %d", tc.query, text, links, tc.text, tc.links)
		}
	}
	if rr := doReq(t, h, http.MethodGet, "/api/v1/rules/WL-REQ-2/versions/1", token, nil); strings.Contains(rr.Body.String(), `"blocks"`) {
		t.Errorf("a plain version read carries blocks: %s", rr.Body)
	}
	if rr := doReq(t, h, http.MethodGet, "/api/v1/rules/WL-REQ-2/versions/3?as=blocks", token, nil); rr.Code != http.StatusNotFound {
		t.Errorf("missing version = %d, want 404", rr.Code)
	}
	if rr := doReq(t, h, http.MethodGet, "/api/v1/rules/WL-REQ-2/versions/1?as=html", token, nil); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("as=html = %d, want 422", rr.Code)
	}
}

// TestRuleAcceptDecision: GET /rules/{id} says whether the caller may accept
// the draft, and why not. A rule with no owner is its first arranging spec's
// owner's to accept, as in the store.
func TestRuleAcceptDecision(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	createDocViaAPI(t, h, token, model.CreateDocInput{Project: projID, Kind: "spec", Slug: "t", Body: ruleDocV1})
	read := func(tok string) *model.RuleAccept {
		t.Helper()
		var got model.RuleDetail
		decodeInto(t, doReq(t, h, http.MethodGet, "/api/v1/rules/WL-REQ-2", tok, nil), &got)
		return got.Accept
	}
	if got := read(token); got == nil || !got.Allowed || got.Reason != "" || got.Substantive {
		t.Errorf("the spec owner on an unowned first draft: %+v, want allowed and not substantive", got)
	}
	// An open instance serves the app's reads with no actor (WL-REQ-1307).
	req := httptest.NewRequest(http.MethodGet, "/api/v1/rules/WL-REQ-2", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var open model.RuleDetail
	decodeInto(t, rec, &open)
	if open.Accept == nil || open.Accept.Allowed || open.Accept.Reason != "sign in to accept" {
		t.Errorf("no actor: %+v", open.Accept)
	}
	if rr := doReq(t, h, http.MethodPatch, "/api/v1/rules/WL-REQ-2", token, model.RuleMetaInput{Owner: strPtr("stig")}); rr.Code != http.StatusOK {
		t.Fatalf("set owner = %d %s", rr.Code, rr.Body)
	}
	if got := read(token); got == nil || got.Allowed || !strings.Contains(got.Reason, "stig") {
		t.Errorf("another owner's draft: %+v, want a reason naming stig", got)
	}
}

// TestRulePageUppercaseProjectID: createProject checks the shape of the
// key and only that the id is non-empty, so an uppercase project id is
// legal. Choosing the lookup from the case of {proj} routed those to
// ProjectByKey, which no key can match, and the page was unreachable.
func TestRulePageUppercaseProjectID(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	if err := st.CreateProject(context.Background(), "MyProj", "MyProj", "MP"); err != nil {
		t.Fatalf("create project: %v", err)
	}
	createDocViaAPI(t, h, token, model.CreateDocInput{Project: "MyProj", Kind: "spec", Slug: "t", Body: ruleDocV1})
	if rr := doReq(t, h, http.MethodGet, "/projects/MyProj/rule/2", "", nil); rr.Code != http.StatusOK {
		t.Errorf("rule page for the uppercase project id MyProj = %d, want 200", rr.Code)
	}
}
