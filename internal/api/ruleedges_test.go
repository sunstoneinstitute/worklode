package api_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestRuleEdgesAPI: link, read the edge on the target's detail, repeat is
// 409, bad type is 422, unknown target is 404, malformed target is 400,
// unlink is 204 and absent unlink is 404. Also checks the recorded
// rule.linked event names the from rule, not just the request body (I1).
func TestRuleEdgesAPI(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	doc := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: projID, Kind: "spec", Slug: "t", Body: ruleDocV1,
	}) // WL-REQ-1..3

	body := model.RuleEdgeInput{Type: "constrains", To: "WL-REQ-3"}
	rr := doReq(t, h, http.MethodPost, "/api/v1/rules/WL-REQ-1/edges", token, body)
	if rr.Code != http.StatusCreated {
		t.Fatalf("link: %d %s", rr.Code, rr.Body)
	}
	rr = doReq(t, h, http.MethodPost, "/api/v1/rules/WL-REQ-1/edges", token, body)
	if rr.Code != http.StatusConflict {
		t.Errorf("repeat link: %d", rr.Code)
	}
	rr = doReq(t, h, http.MethodPost, "/api/v1/rules/WL-REQ-1/edges", token, model.RuleEdgeInput{Type: "bogus", To: "WL-REQ-3"})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("bad type: %d", rr.Code)
	}
	// supersedes has one writer, lode rule supersede; its inverse is never stored.
	for _, typ := range []string{"supersedes", "supersededBy"} {
		rr = doReq(t, h, http.MethodPost, "/api/v1/rules/WL-REQ-1/edges", token, model.RuleEdgeInput{Type: typ, To: "WL-REQ-3"})
		if rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s over the edges API: %d, want 422", typ, rr.Code)
		}
	}
	rr = doReq(t, h, http.MethodPost, "/api/v1/rules/WL-REQ-1/edges", token, model.RuleEdgeInput{Type: "refines", To: "WL-REQ-999"})
	if rr.Code != http.StatusNotFound {
		t.Errorf("unknown target: %d", rr.Code)
	}
	rr = doReq(t, h, http.MethodPost, "/api/v1/rules/WL-REQ-1/edges", token, model.RuleEdgeInput{Type: "refines", To: "nope"})
	if rr.Code != http.StatusBadRequest {
		t.Errorf("malformed target: %d", rr.Code)
	}

	var c model.Rule
	rr = doReq(t, h, http.MethodGet, "/api/v1/rules/WL-REQ-3", token, nil)
	decodeInto(t, rr, &c)
	if len(c.Edges) != 1 || c.Edges[0].From != "WL-REQ-1" || c.Edges[0].Type != "constrains" {
		t.Errorf("edges on target: %+v", c.Edges)
	}

	events := pollEvents(t, h, token, "?type=rule.linked", 1)
	checkPayloadProps(t, eventPayload(t, events[0].(map[string]any)), map[string]string{
		"from": "WL-REQ-1", "to": "WL-REQ-3", "type": "constrains",
	})

	rr = doReq(t, h, http.MethodDelete, "/api/v1/rules/WL-REQ-1/edges", token, body)
	if rr.Code != http.StatusNoContent {
		t.Errorf("unlink: %d %s", rr.Code, rr.Body)
	}
	rr = doReq(t, h, http.MethodDelete, "/api/v1/rules/WL-REQ-1/edges", token, body)
	if rr.Code != http.StatusNotFound {
		t.Errorf("unlink absent: %d", rr.Code)
	}

	// buildDependsOn links and unlinks; its reverse would close a cycle and
	// its inverse is never stored (WL-REQ-1901).
	build := model.RuleEdgeInput{Type: "buildDependsOn", To: "WL-REQ-3"}
	if rr = doReq(t, h, http.MethodPost, "/api/v1/rules/WL-REQ-1/edges", token, build); rr.Code != http.StatusCreated {
		t.Errorf("link buildDependsOn: %d %s", rr.Code, rr.Body)
	}
	for _, typ := range []string{"buildDependsOn", "buildDependedOnBy"} {
		rr = doReq(t, h, http.MethodPost, "/api/v1/rules/WL-REQ-3/edges", token, model.RuleEdgeInput{Type: typ, To: "WL-REQ-1"})
		if rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("reverse %s: %d %s, want 422", typ, rr.Code, rr.Body)
		}
	}
	if rr = doReq(t, h, http.MethodDelete, "/api/v1/rules/WL-REQ-1/edges", token, build); rr.Code != http.StatusNoContent {
		t.Errorf("unlink buildDependsOn: %d %s", rr.Code, rr.Body)
	}

	deploy := model.RuleEdgeInput{Type: "deployDependsOn", To: "WL-REQ-3"}
	if rr = doReq(t, h, http.MethodPost, "/api/v1/rules/WL-REQ-1/edges", token, deploy); rr.Code != http.StatusCreated {
		t.Errorf("link deployDependsOn: %d %s", rr.Code, rr.Body)
	}
	if rr = doReq(t, h, http.MethodDelete, "/api/v1/rules/WL-REQ-1/edges", token, deploy); rr.Code != http.StatusNoContent {
		t.Errorf("unlink deployDependsOn: %d %s", rr.Code, rr.Body)
	}

	// needs is refused, naming specDependsOn; a legacy row is still removed
	// (WL-REQ-1901).
	needs := model.RuleEdgeInput{Type: "needs", To: "WL-REQ-3"}
	if rr = doReq(t, h, http.MethodPost, "/api/v1/rules/WL-REQ-1/edges", token, needs); rr.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(rr.Body.String(), "specDependsOn") {
		t.Errorf("link needs: %d %s, want 422 naming specDependsOn", rr.Code, rr.Body)
	}
	if _, err := st.DBForTests().Exec(`INSERT INTO rule_edges (from_rule, to_rule, type, source)
		SELECT a.id, b.id, 'needs', 'manual' FROM rules a, rules b WHERE a.number = 1 AND b.number = 3`); err != nil {
		t.Fatal(err)
	}
	if rr = doReq(t, h, http.MethodDelete, "/api/v1/rules/WL-REQ-1/edges", token, needs); rr.Code != http.StatusNoContent {
		t.Errorf("unlink needs: %d %s", rr.Code, rr.Body)
	}
	decodeInto(t, doReq(t, h, http.MethodGet, "/api/v1/rules/WL-REQ-1", token, nil), &c)
	if len(c.Edges) != 0 {
		t.Errorf("edges after unlink needs: %+v", c.Edges)
	}

	// amends is a manual edge: written and removed over the same path.
	amends := model.RuleEdgeInput{Type: "amends", To: "WL-REQ-1"}
	if rr = doReq(t, h, http.MethodPost, "/api/v1/rules/WL-REQ-3/edges", token, amends); rr.Code != http.StatusCreated {
		t.Errorf("link amends: %d %s", rr.Code, rr.Body)
	}
	// The document detail carries it for lode show --inline to fold.
	var detail model.DocDetail
	decodeInto(t, doReq(t, h, http.MethodGet, fmt.Sprintf("/api/v1/docs/%d", doc.ID), token, nil), &detail)
	if want := []model.DocAmendment{{Anchor: "sec-1", Rule: "WL-REQ-1", By: "WL-REQ-3"}}; !slices.Equal(detail.Amendments, want) {
		t.Errorf("doc amendments = %+v, want %+v", detail.Amendments, want)
	}
	if rr = doReq(t, h, http.MethodDelete, "/api/v1/rules/WL-REQ-3/edges", token, amends); rr.Code != http.StatusNoContent {
		t.Errorf("unlink amends: %d %s", rr.Code, rr.Body)
	}
}
