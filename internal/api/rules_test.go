package api_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// ruleDocV1 mirrors internal/store/rules_test.go's fixture of the same
// name: a spec whose first anchored section mints WL-REQ-1.
const ruleDocV1 = "---\nstatus: draft\n---\n# T\n\nIntro.\n\n## 1. One {#sec-1}\n\nA.\n\n### 1.1 Sub {#sec-1.1}\n\nB.\n\n## 2. Two {#sec-2}\n\nC.\n"

// TestPatchRuleKindCovered: PATCH answers 409 when an accepted plan covers
// the rule and the new kind is not requirement.
func TestPatchRuleKindCovered(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	createDocViaAPI(t, h, token, model.CreateDocInput{Project: projID, Kind: "spec", Slug: "cov", Body: ruleDocV1})
	plan := createDocViaAPI(t, h, token, model.CreateDocInput{Project: projID, Kind: "plan", Slug: "cov-plan",
		Body: "---\nstatus: draft\ncovers:\n  - cov.md#sec-1\n---\n# P\n\n## Tasks\n\n### Task 1 — Do it\n\n```yaml\nkind: chore\n```\n\nText.\n"})
	if rr := doReq(t, h, "POST", docPath(plan.ID, "/accept"), token, nil); rr.Code != http.StatusOK {
		t.Fatalf("accept plan: %d %s", rr.Code, rr.Body.String())
	}
	kind := "informative"
	if rr := doReq(t, h, http.MethodPatch, "/api/v1/rules/WL-REQ-1", token, model.RuleMetaInput{Kind: &kind}); rr.Code != http.StatusConflict {
		t.Errorf("covered rule to informative: status %d, want 409", rr.Code)
	}
	kind = "userstory"
	if rr := doReq(t, h, http.MethodPatch, "/api/v1/rules/WL-REQ-1", token, model.RuleMetaInput{Kind: &kind}); rr.Code != http.StatusConflict {
		t.Errorf("covered rule to userstory: status %d, want 409", rr.Code)
	}
}

// TestGetRule reads a rule over the API by its ref, and answers 400 for
// a malformed ref and 404 for one that doesn't resolve. WL-REQ-1, WL-RULE-1
// and WL-US-1 name the same rule, and the ref printed carries the infix of
// the rule's current kind, which PATCH sets (WL-REQ-1642).
func TestGetRule(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: projID, Kind: "spec", Slug: "t", Body: ruleDocV1,
	})

	for _, ref := range []string{"WL-REQ-1", "WL-RULE-1", "WL-US-1"} {
		rr := doReq(t, h, http.MethodGet, "/api/v1/rules/"+ref, token, nil)
		var c model.Rule
		decodeInto(t, rr, &c)
		if rr.Code != http.StatusOK || c.Ref != "WL-REQ-1" || c.Kind != "requirement" || c.Heading != "One" {
			t.Errorf("%s: status %d, rule %+v; want requirement WL-REQ-1", ref, rr.Code, c)
		}
	}
	kind := "invariant"
	rr := doReq(t, h, http.MethodPatch, "/api/v1/rules/WL-REQ-1", token, model.RuleMetaInput{Kind: &kind})
	var c model.Rule
	decodeInto(t, rr, &c)
	if rr.Code != http.StatusOK || c.Ref != "WL-RULE-1" || c.Kind != "invariant" {
		t.Errorf("PATCH kind: status %d, rule %+v; want invariant WL-RULE-1", rr.Code, c)
	}
	kind = "userstory"
	rr = doReq(t, h, http.MethodPatch, "/api/v1/rules/WL-REQ-1", token, model.RuleMetaInput{Kind: &kind})
	decodeInto(t, rr, &c)
	if rr.Code != http.StatusOK || c.Ref != "WL-US-1" || c.Kind != "userstory" {
		t.Errorf("PATCH kind: status %d, rule %+v; want userstory WL-US-1", rr.Code, c)
	}
	for _, bad := range []string{"obligation", "capability"} {
		if rr := doReq(t, h, http.MethodPatch, "/api/v1/rules/WL-REQ-1", token, model.RuleMetaInput{Kind: &bad}); rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "principle, requirement, userstory") {
			t.Errorf("PATCH kind %s: %d %s, want 422 listing the kinds", bad, rr.Code, rr.Body)
		}
	}
	if rr := doReq(t, h, http.MethodPost, "/api/v1/rules", token, model.AddRuleInput{Project: projID, Heading: "H", Kind: "capability"}); rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "userstory") {
		t.Errorf("POST kind capability: %d %s, want 422 listing the kinds", rr.Code, rr.Body)
	}
	if rr := doReq(t, h, http.MethodGet, "/api/v1/rules/nonsense", token, nil); rr.Code != http.StatusBadRequest {
		t.Errorf("malformed ref: status = %d", rr.Code)
	}
	if rr := doReq(t, h, http.MethodGet, "/api/v1/rules/WL-RULE-999", token, nil); rr.Code != http.StatusNotFound {
		t.Errorf("missing rule: status = %d", rr.Code)
	}
}

// TestRuleEditAndVersionsAPI edits a rule through the API on a draft
// document, again after acceptance (a draft version the spec does not show
// until its owner accepts it), then reads its version history back
// (WL-REQ-1298).
func TestRuleEditAndVersionsAPI(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	doc := createDocViaAPI(t, h, token, model.CreateDocInput{Project: projID, Kind: "spec", Slug: "t", Body: ruleDocV1})

	rr := doReq(t, h, http.MethodPut, "/api/v1/rules/WL-REQ-2", token, model.EditRuleInput{Heading: "Subsection", Body: "\nB changed.\n\n"})
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT = %d %s", rr.Code, rr.Body)
	}
	var c model.Rule
	decodeInto(t, rr, &c)
	if c.Heading != "Subsection" || c.Version != 1 || c.Body != "\nB changed.\n" {
		t.Errorf("edited rule = %+v", c)
	}
	docBody := func() string {
		t.Helper()
		rr := doReq(t, h, http.MethodGet, fmt.Sprintf("/api/v1/docs/%d", doc.ID), token, nil)
		var d model.DocDetail
		decodeInto(t, rr, &d)
		return string(d.Body)
	}
	if b := docBody(); !strings.Contains(b, "### 1.1 Subsection (WL-REQ-2) {#sec-1.1}\n\nB changed.\n") {
		t.Errorf("doc body does not render the edit:\n%s", b)
	}

	acceptDocViaAPI(t, h, token, doc.ID)
	rr = doReq(t, h, http.MethodPut, "/api/v1/rules/WL-REQ-2", token, model.EditRuleInput{Heading: "Subsection", Body: "\nB again.\n\n"})
	if rr.Code != http.StatusOK {
		t.Fatalf("PUT on accepted = %d %s", rr.Code, rr.Body)
	}
	decodeInto(t, rr, &c)
	if c.Body != "\nB again.\n" || c.Status != "draft" || c.Version != 2 {
		t.Errorf("edit of an accepted rule = %+v, want draft v2", c)
	}
	if b := docBody(); !strings.Contains(b, "B changed.") || strings.Contains(b, "B again.") {
		t.Errorf("accepted spec must show the accepted version:\n%s", b)
	}
	owner := "alice"
	if rr := doReq(t, h, http.MethodPatch, "/api/v1/rules/WL-REQ-2", token, model.RuleMetaInput{Owner: &owner}); rr.Code != http.StatusOK {
		t.Fatalf("set owner = %d %s", rr.Code, rr.Body)
	}
	if rr := doReq(t, h, http.MethodPost, "/api/v1/rules/WL-REQ-2/accept", token, nil); rr.Code != http.StatusOK {
		t.Fatalf("accept rule = %d %s", rr.Code, rr.Body)
	}
	if b := docBody(); !strings.Contains(b, "B again.") {
		t.Errorf("spec must show the accepted draft:\n%s", b)
	}

	rr = doReq(t, h, http.MethodGet, "/api/v1/rules/WL-REQ-2/versions", token, nil)
	var vs []model.RuleVersion
	decodeInto(t, rr, &vs)
	if rr.Code != http.StatusOK || len(vs) != 2 || vs[0].Version != 2 {
		t.Errorf("versions = %d %+v", rr.Code, vs)
	}
	rr = doReq(t, h, http.MethodGet, "/api/v1/rules/WL-REQ-2/versions/1", token, nil)
	decodeInto(t, rr, &c)
	if rr.Code != http.StatusOK || c.Version != 1 || c.Body != "\nB changed.\n" {
		t.Errorf("v1 = %d %+v", rr.Code, c)
	}
	rr = doReq(t, h, http.MethodGet, "/api/v1/rules/WL-REQ-2/versions/2", token, nil)
	decodeInto(t, rr, &c)
	if rr.Code != http.StatusOK || c.Version != 2 || c.Body != "\nB again.\n" {
		t.Errorf("v2 = %d %+v", rr.Code, c)
	}

	for _, tc := range []struct {
		method, path string
		body         any
		want         int
	}{
		{http.MethodPut, "/api/v1/rules/WL-REQ-99", model.EditRuleInput{Heading: "x", Body: "y"}, http.StatusNotFound},
		{http.MethodPut, "/api/v1/rules/nope", model.EditRuleInput{Heading: "x", Body: "y"}, http.StatusBadRequest},
		{http.MethodPut, "/api/v1/rules/WL-REQ-2", model.EditRuleInput{Heading: "", Body: "y"}, http.StatusUnprocessableEntity},
		{http.MethodGet, "/api/v1/rules/WL-REQ-2/versions/9", nil, http.StatusNotFound},
		{http.MethodGet, "/api/v1/rules/WL-REQ-2/versions/x", nil, http.StatusBadRequest},
		{http.MethodGet, "/api/v1/rules/WL-REQ-99/versions", nil, http.StatusNotFound},
	} {
		rr := doReq(t, h, tc.method, tc.path, token, tc.body)
		if rr.Code != tc.want {
			t.Errorf("%s %s = %d, want %d: %s", tc.method, tc.path, rr.Code, tc.want, rr.Body)
		}
	}
}

// TestRuleMetaAPI sets owner and tags through PATCH, checks the recorded
// rule.updated event names the patched rule (not just the request body,
// I1 of the Task 5 pattern), refuses an empty body with 422, and answers 404
// for an unknown rule (S15).
func TestRuleMetaAPI(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	createDocViaAPI(t, h, token, model.CreateDocInput{Project: projID, Kind: "spec", Slug: "t", Body: ruleDocV1})

	rr := doReq(t, h, http.MethodPatch, "/api/v1/rules/WL-REQ-1", token,
		model.RuleMetaInput{Owner: strPtr("stig"), Tags: &[]string{"a", "b"}})
	if rr.Code != http.StatusOK {
		t.Fatalf("PATCH = %d %s", rr.Code, rr.Body)
	}
	var c model.Rule
	decodeInto(t, rr, &c)
	if c.Owner != "stig" || len(c.Tags) != 2 || c.Tags[0] != "a" || c.Tags[1] != "b" {
		t.Errorf("patched rule = %+v", c)
	}

	events := pollEvents(t, h, token, "?type=rule.updated", 1)
	checkPayloadProps(t, eventPayload(t, events[0].(map[string]any)), map[string]string{"rule": "WL-REQ-1"})

	if rr := doReq(t, h, http.MethodPatch, "/api/v1/rules/WL-REQ-1", token, model.RuleMetaInput{}); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("empty body: status = %d, body %s", rr.Code, rr.Body)
	}
	if rr := doReq(t, h, http.MethodPatch, "/api/v1/rules/WL-REQ-999", token, model.RuleMetaInput{Owner: strPtr("stig")}); rr.Code != http.StatusNotFound {
		t.Errorf("unknown rule: status = %d", rr.Code)
	}
}

// TestListRules lists a document's arrangement by its WL-SPEC ref, in
// order, and answers 404 for an unknown document and 422 for a bad status.
func TestListRules(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: projID, Kind: "spec", Slug: "t", Body: ruleDocV1,
	})

	rr := doReq(t, h, http.MethodGet, "/api/v1/rules?doc=WL-SPEC-1", token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rr.Code, rr.Body.String())
	}
	var cs []model.Rule
	decodeInto(t, rr, &cs)
	if len(cs) != 3 || cs[0].Ref != "WL-REQ-1" || cs[1].Heading != "Sub" || cs[2].Heading != "Two" {
		t.Errorf("rules = %+v", cs)
	}
	if rr := doReq(t, h, http.MethodGet, "/api/v1/rules?doc=WL-SPEC-99", token, nil); rr.Code != http.StatusNotFound {
		t.Errorf("unknown doc: status = %d, body %s", rr.Code, rr.Body.String())
	}
	if rr := doReq(t, h, http.MethodGet, "/api/v1/rules?status=bogus", token, nil); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("bad status: status = %d", rr.Code)
	}
}

// TestRuleClosureAPI: GET /rules/{id}/closure returns the rule and what it
// depends on, 400 for a malformed ref and 404 for an unknown one (WL-REQ-1367).
func TestRuleClosureAPI(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	createDocViaAPI(t, h, token, model.CreateDocInput{Project: projID, Kind: "spec", Slug: "t", Body: ruleDocV1}) // WL-REQ-1..3
	if rr := doReq(t, h, http.MethodPost, "/api/v1/rules/WL-REQ-1/edges", token, model.RuleEdgeInput{Type: "specDependsOn", To: "WL-REQ-3"}); rr.Code != http.StatusCreated {
		t.Fatalf("link: %d %s", rr.Code, rr.Body)
	}
	rr := doReq(t, h, http.MethodGet, "/api/v1/rules/WL-REQ-1/closure", token, nil)
	var c model.RuleClosure
	decodeInto(t, rr, &c)
	if rr.Code != http.StatusOK || c.Rule != "WL-REQ-1" || len(c.Members) != 2 || c.Members[1].Ref != "WL-REQ-3" || c.Members[1].Edge != "specDependsOn" || c.Words != 2 {
		t.Errorf("closure: %d %+v", rr.Code, c)
	}
	if rr := doReq(t, h, http.MethodGet, "/api/v1/rules/nonsense/closure", token, nil); rr.Code != http.StatusBadRequest {
		t.Errorf("malformed ref: %d", rr.Code)
	}
	if rr := doReq(t, h, http.MethodGet, "/api/v1/rules/WL-REQ-99/closure", token, nil); rr.Code != http.StatusNotFound {
		t.Errorf("unknown rule: %d", rr.Code)
	}
}

// TestRuleReferrersAPI: GET /rules/{id}/referrers lists what points at the rule
// and marks what counts, 400 for a malformed ref and 404 for an unknown one
// (WL-REQ-1974).
func TestRuleReferrersAPI(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	createDocViaAPI(t, h, token, model.CreateDocInput{Project: projID, Kind: "spec", Slug: "t", Body: ruleDocV1}) // WL-REQ-1..3
	if rr := doReq(t, h, http.MethodPost, "/api/v1/rules/WL-REQ-1/edges", token, model.RuleEdgeInput{Type: "amends", To: "WL-REQ-3"}); rr.Code != http.StatusCreated {
		t.Fatalf("link: %d %s", rr.Code, rr.Body)
	}
	rr := doReq(t, h, http.MethodGet, "/api/v1/rules/WL-REQ-3/referrers", token, nil)
	var got model.RuleReferrersResponse
	decodeInto(t, rr, &got)
	if rr.Code != http.StatusOK || len(got.Referrers) != 2 ||
		got.Referrers[0].Edge != "arranges" || got.Referrers[0].Substantive ||
		got.Referrers[1].Ref != "WL-REQ-1" || got.Referrers[1].Edge != "amends" || !got.Referrers[1].Substantive {
		t.Errorf("referrers: %d %+v", rr.Code, got)
	}
	if rr := doReq(t, h, http.MethodGet, "/api/v1/rules/nonsense/referrers", token, nil); rr.Code != http.StatusBadRequest {
		t.Errorf("malformed ref: %d", rr.Code)
	}
	if rr := doReq(t, h, http.MethodGet, "/api/v1/rules/WL-REQ-99/referrers", token, nil); rr.Code != http.StatusNotFound {
		t.Errorf("unknown rule: %d", rr.Code)
	}
}

// TestAddAndAcceptRule: POST /api/v1/rules creates an unarranged draft rule
// owned by the caller; POST .../accept accepts it once, and an unknown kind
// is 422 (WL-REQ-1296).
func TestAddAndAcceptRule(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	rr := doReq(t, h, http.MethodPost, "/api/v1/rules", token, model.AddRuleInput{Project: projID, Heading: "Alone", Body: "Text.", Kind: "invariant"})
	var c model.Rule
	decodeInto(t, rr, &c)
	if rr.Code != http.StatusCreated || c.Ref != "WL-RULE-1" || c.Status != "draft" || c.Owner == "" || len(c.ArrangedIn) != 0 {
		t.Fatalf("add: status %d, rule %+v", rr.Code, c)
	}
	if rr := doReq(t, h, http.MethodPost, "/api/v1/rules", token, model.AddRuleInput{Project: projID, Heading: "X", Kind: "bogus"}); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("bogus kind: status %d, want 422", rr.Code)
	}
	rr = doReq(t, h, http.MethodPost, "/api/v1/rules/WL-RULE-1/accept", token, nil)
	decodeInto(t, rr, &c)
	if rr.Code != http.StatusOK || c.Status != "accepted" {
		t.Errorf("accept: status %d, rule %+v", rr.Code, c)
	}
	if rr := doReq(t, h, http.MethodPost, "/api/v1/rules/WL-RULE-1/accept", token, nil); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("second accept: status %d, want 422", rr.Code)
	}
}

// TestRuleLintAPI: GET /projects/{id}/rules/lint reports the project's rules
// and 404s an unknown project (WL-REQ-1367).
func TestRuleLintAPI(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	createDocViaAPI(t, h, token, model.CreateDocInput{Project: projID, Kind: "spec", Slug: "t", Body: ruleDocV1}) // WL-REQ-1..3
	if rr := doReq(t, h, http.MethodPost, "/api/v1/rules/WL-REQ-1/edges", token, model.RuleEdgeInput{Type: "conflictsWith", To: "WL-REQ-3"}); rr.Code != http.StatusCreated {
		t.Fatalf("link: %d %s", rr.Code, rr.Body)
	}
	rr := doReq(t, h, http.MethodGet, "/api/v1/projects/"+projID+"/rules/lint", token, nil)
	var l model.RuleLint
	decodeInto(t, rr, &l)
	if rr.Code != http.StatusOK || l.Rules != 3 || len(l.Specs) != 1 || len(l.Findings) != 1 || l.Findings[0].Check != "conflict" {
		t.Errorf("lint: %d %+v", rr.Code, l)
	}
	if rr := doReq(t, h, http.MethodGet, "/api/v1/projects/nope/rules/lint", token, nil); rr.Code != http.StatusNotFound {
		t.Errorf("unknown project: %d", rr.Code)
	}
}

// TestArrangeAndUnarrangeRule: POST /api/v1/docs/{id}/rules arranges a rule
// from another spec, DELETE .../rules/{rule} removes it, and the rule reads
// back arranged in one spec again (WL-REQ-1297).
func TestArrangeAndUnarrangeRule(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	createDocViaAPI(t, h, token, model.CreateDocInput{Project: projID, Kind: "spec", Slug: "a", Body: ruleDocV1})
	b := createDocViaAPI(t, h, token, model.CreateDocInput{Project: projID, Kind: "spec", Slug: "b",
		Body: "---\nstatus: draft\n---\n# B\n\n## 1. Own {#sec-1}\n\nX.\n"})
	rr := doReq(t, h, http.MethodPost, docPath(b.ID, "/rules"), token, model.ArrangeRuleInput{Rule: "WL-REQ-3", After: "WL-REQ-4"})
	var c model.Rule
	decodeInto(t, rr, &c)
	if rr.Code != http.StatusOK || len(c.ArrangedIn) != 2 {
		t.Fatalf("arrange: status %d, rule %+v", rr.Code, c)
	}
	if rr := doReq(t, h, http.MethodPost, docPath(b.ID, "/rules"), token, model.ArrangeRuleInput{Rule: "WL-REQ-3"}); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("arrange twice: status %d, want 422", rr.Code)
	}
	rr = doReq(t, h, http.MethodDelete, docPath(b.ID, "/rules/WL-REQ-3"), token, nil)
	decodeInto(t, rr, &c)
	if rr.Code != http.StatusOK || len(c.ArrangedIn) != 1 {
		t.Errorf("unarrange: status %d, rule %+v", rr.Code, c)
	}
	if rr := doReq(t, h, http.MethodDelete, docPath(b.ID, "/rules/WL-REQ-3"), token, nil); rr.Code != http.StatusNotFound {
		t.Errorf("unarrange twice: status %d, want 404", rr.Code)
	}
}

// TestListRulesHidesTerminal: hide_terminal leaves withdrawn rules out,
// while a plain list and status=all return every rule (WL-REQ-1639).
func TestListRulesHidesTerminal(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	createDocViaAPI(t, h, token, model.CreateDocInput{Project: projID, Kind: "spec", Slug: "t", Body: ruleDocV1}) // WL-REQ-1..3
	rr := doReq(t, h, http.MethodPost, "/api/v1/projects/"+projID+"/rules/supersede", token,
		model.SupersedeInput{Entries: []model.SupersedeEntry{{Old: "WL-REQ-2"}}})
	if rr.Code != http.StatusOK {
		t.Fatalf("supersede: %d %s", rr.Code, rr.Body)
	}
	for query, want := range map[string]int{
		"":                                     3,
		"&hide_terminal=true":                  2,
		"&status=all":                          3,
		"&status=withdrawn&hide_terminal=true": 1,
	} {
		rr := doReq(t, h, http.MethodGet, "/api/v1/rules?project="+projID+query, token, nil)
		var rules []model.Rule
		decodeInto(t, rr, &rules)
		if len(rules) != want {
			t.Errorf("%q: %d rules, want %d", query, len(rules), want)
		}
	}
}
