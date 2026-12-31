package api_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// These tests drive the sign-offs of a project's deliverables through the
// API, on the flow the instance ships (WL-REQ-124, WL-REQ-1607).

const (
	dataset     = "Dataset / data product"
	analysis    = "Reproducible analysis"
	methodology = "Methodology"
	report      = "Scientific report"
	story       = "Story + social"
)

// signoffEnv is one story project: its flow, its five
// deliverables, a Crew of one, and a person holding each reviewing role.
type signoffEnv struct {
	t      *testing.T
	st     *store.Store
	h      http.Handler
	admin  string            // alice, who set the project up
	crew   string            // cora, the Crew and its lead
	person map[string]string // role -> token of the person holding it
	id     map[string]string // deliverable name -> id
}

func newSignoffEnv(t *testing.T) *signoffEnv {
	t.Helper()
	st, h, token := newTestServerWithConfig(t, api.Config{WebOpen: true})
	return newSignoffEnvOn(t, st, h, token)
}

// newSignoffEnvOn is newSignoffEnv on a server the test already has.
func newSignoffEnvOn(t *testing.T, st *store.Store, h http.Handler, token string) *signoffEnv {
	t.Helper()
	e := &signoffEnv{t: t, st: st, h: h, admin: token, person: map[string]string{}, id: map[string]string{}}
	createProject(t, st, "heat")
	e.crew = humanToken(t, st, "cora", "corah", []string{"user"})
	e.want(http.StatusCreated, "POST", "/api/v1/projects/heat/participants", token,
		map[string]any{"actor": "cora", "role": "member", "lead": true}, nil)
	for role, who := range map[string]string{
		"analysis-reviewers": "ana", "science-leads": "sol", "domain-experts": "dora",
		"report-buddies": "bob", "journalists": "jo", "editors": "eddie",
		"data-scientists": "dan", "publishers": "pat",
	} {
		e.person[role] = humanToken(t, st, who, who+"h", []string{"user", role})
	}
	e.want(http.StatusOK, "POST", "/api/v1/projects/heat/approval-flow", token,
		model.ApplyApprovalFlowInput{Name: "story"}, nil)
	for _, name := range []string{dataset, analysis, methodology, report, story} {
		e.declare(name)
	}
	return e
}

func (e *signoffEnv) declare(name string) string {
	e.t.Helper()
	var d model.Deliverable
	e.want(http.StatusCreated, "POST", "/api/v1/projects/heat/deliverables", e.admin,
		model.CreateDeliverableInput{Name: name, Artifact: "cms://" + strings.ReplaceAll(name, " ", "-")}, &d)
	e.id[name] = d.ID
	return d.ID
}

// want performs a request, checks its status and decodes the answer.
func (e *signoffEnv) want(code int, method, path, token string, body, out any) *httptest.ResponseRecorder {
	e.t.Helper()
	rr := doReq(e.t, e.h, method, path, token, body)
	if rr.Code != code {
		e.t.Fatalf("%s %s = %d, want %d; body %s", method, path, rr.Code, code, rr.Body.String())
	}
	if out != nil {
		decodeInto(e.t, rr, out)
	}
	return rr
}

// refused is want for a refusal, whose message must hold every word given.
func (e *signoffEnv) refused(code int, method, path, token string, body any, words ...string) {
	e.t.Helper()
	msg := e.want(code, method, path, token, body, nil).Body.String()
	for _, w := range words {
		if !strings.Contains(msg, w) {
			e.t.Errorf("%s %s: message %s does not say %q", method, path, msg, w)
		}
	}
}

func decidePath(id int64) string { return fmt.Sprintf("/api/v1/approvals/%d/decide", id) }

// field performs a request that must be refused for one named field, and
// returns what is said about it.
func (e *signoffEnv) field(method, path, token string, body any, name string) string {
	e.t.Helper()
	rr := doReq(e.t, e.h, method, path, token, body)
	var out model.ErrorResponse
	if rr.Code != http.StatusUnprocessableEntity {
		e.t.Errorf("%s %s = %d, want 422 naming %s; body %s", method, path, rr.Code, name, rr.Body)
		return ""
	}
	decodeInto(e.t, rr, &out)
	if out.Fields[name] == "" {
		e.t.Errorf("%s %s does not name %s: %+v", method, path, name, out)
	}
	return out.Fields[name]
}

// TestApprovalListFilters covers project, entity and every-state reads.
func TestApprovalListFilters(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	for query, want := range map[string]int{
		"project=heat": 6, "project=heat&state=approved": 0, "project=heat&state=all": 6, "project=nowhere&state=all": 0,
		"entity_kind=deliverable&entity_id=" + e.id[methodology]: 2,
	} {
		var out model.ApprovalListResponse
		e.want(http.StatusOK, "GET", "/api/v1/approvals?"+query, e.admin, nil, &out)
		if len(out.Approvals) != want {
			t.Errorf("%s: %d approvals, want %d", query, len(out.Approvals), want)
		}
	}
	e.refused(http.StatusUnprocessableEntity, "GET", "/api/v1/approvals?state=everything", e.admin, nil, "all")
	e.refused(http.StatusUnprocessableEntity, "GET", "/api/v1/approvals?entity_kind=dossier", e.admin, nil, "entity_kind")
}

// TestEditorialLaneIsNeverFiledByHand: nobody files a row that would stand in
// for an editorial sign-off.
func TestEditorialLaneIsNeverFiledByHand(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	task := createTaskViaAPI(t, e.h, e.admin, map[string]any{
		"project": "heat", "title": "Intake", "priority": "medium", "kind": "decision"})["id"].(string)
	e.refused(http.StatusConflict, "POST", "/api/v1/approvals", e.crew,
		model.RequireApprovalInput{EntityKind: "task", EntityID: task, Lane: "editorial/editor"}, "Gate 2")
}

// TestTextNobodyCanStore: Postgres has no NUL character, so a text holding one
// is refused by the name of its field.
func TestTextNobodyCanStore(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	const bad = "a\x00b"
	for _, c := range []struct {
		path  string
		body  any
		field string
	}{
		{"/api/v1/projects/heat/deliverables", model.CreateDeliverableInput{Name: bad}, "name"},
		{"/api/v1/approvals", model.RequireApprovalInput{EntityKind: "deliverable", EntityID: e.id[dataset], Lane: bad}, "lane"},
		{"/api/v1/projects/heat/approval-flow", model.ApplyApprovalFlowInput{Name: "story",
			Reviewers: map[string]string{"analysis/peer": bad}}, "reviewers"},
	} {
		who := e.crew
		if c.field == "reviewers" {
			who = e.admin
		}
		if msg := e.field("POST", c.path, who, c.body, c.field); !strings.Contains(msg, "a character that cannot be stored") {
			t.Errorf("%s: %q", c.field, msg)
		}
	}
}

// TestAddressNobodyCanHave: an id with a character that cannot be stored names
// nothing, on every route that takes one.
func TestAddressNobodyCanHave(t *testing.T) {
	t.Parallel()
	e := newSignoffEnv(t)
	for _, id := range []string{"%00", "HEAT-1%00", "%ff"} {
		for _, call := range []struct {
			method, path string
			body         any
		}{
			{"GET", "/api/v1/tasks/" + id, nil},
			{"PATCH", "/api/v1/tasks/" + id, map[string]any{"title": "x"}},
			{"GET", "/api/v1/projects/" + id, nil},
			{"POST", "/api/v1/projects/" + id + "/deliverables", model.CreateDeliverableInput{Name: "x"}},
			{"DELETE", "/api/v1/projects/heat/participants/" + id, nil},
			{"GET", "/api/v1/rules/" + id, nil},
			{"GET", "/projects/" + id, nil},
			{"GET", "/blob/" + id, nil},
		} {
			e.refused(http.StatusNotFound, call.method, call.path, e.admin, call.body, "not found")
		}
	}
}
