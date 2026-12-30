package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// doForm submits an application/x-www-form-urlencoded body the way a browser
// would, and returns the recorder without following the redirect. headers are
// applied last, so a test can add or override Origin/Sec-Fetch-Site.
func doForm(t *testing.T, h http.Handler, path string, form url.Values, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

// --- the New deliverable form ------------------------------------------------

// TestDeclareDeliverableFromTheWebApp: the web app's form declares through the
// JSON API, and the event log says it came from the web.
func TestDeclareDeliverableFromTheWebApp(t *testing.T) {
	t.Parallel()
	st, h, _ := newTestServer(t)
	createProject(t, st, "proj")

	rr := webAppPost(t, h, "/api/v1/projects/proj/deliverables",
		`{"name":" Casualty datapackage ","description":"Verified records.","url":"https://example.org/data",
		  "artifact":"bigquery://proj.releases.casualties","label":false,"milestone":""}`)
	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body %s", rr.Code, rr.Body.String())
	}
	items, err := st.ListDeliverables(context.Background(), "proj")
	if err != nil {
		t.Fatalf("list deliverables: %v", err)
	}
	if len(items) != 1 || items[0].Name != "Casualty datapackage" || items[0].Artifact != "bigquery://proj.releases.casualties" {
		t.Fatalf("stored deliverables = %+v, want the one declared", items)
	}
	if events := storeEventsOfType(t, st, "deliverable.created", 1); events[0].Source != "web" {
		t.Errorf("event source = %q, want web", events[0].Source)
	}
}

// TestDeclareDeliverableRefusalsNameTheField: each refusal is a sentence under
// the field at fault (WL-REQ-1811), and none of them writes a row. The URL
// guard keeps a javascript: address out of the stored row.
func TestDeclareDeliverableRefusalsNameTheField(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createProject(t, st, "other")
	for project, name := range map[string]string{"proj": "Datasets", "other": "Elsewhere"} {
		if rr := doReq(t, h, "POST", "/api/v1/projects/"+project+"/deliverables", token,
			model.CreateDeliverableInput{Name: name, Label: true}); rr.Code != http.StatusCreated {
			t.Fatalf("seed %s = %d; body %s", name, rr.Code, rr.Body.String())
		}
	}
	rr := doReq(t, h, "POST", "/api/v1/projects/other/milestones", token, model.CreateMilestoneInput{Title: "Theirs"})
	elsewhere := decodeMap(t, rr)["id"].(string)

	for _, tt := range []struct {
		name, field, want string
		in                model.CreateDeliverableInput
	}{
		{"no name", "name", "A name is required.", model.CreateDeliverableInput{Name: "  "}},
		{"long name", "name", "This is 201 characters long, and at most 200 fit.", model.CreateDeliverableInput{Name: strings.Repeat("å", 201)}},
		{"long description", "description", "at most 4000 fit.", model.CreateDeliverableInput{Name: "x", Description: model.Markdown(strings.Repeat("d", 4001))}},
		{"script url", "url", "absolute http:// or https://", model.CreateDeliverableInput{Name: "x", URL: "javascript:alert(1)"}},
		{"relative url", "url", "absolute http:// or https://", model.CreateDeliverableInput{Name: "x", URL: "/data/casualties"}},
		{"address and label", "artifact", "not both", model.CreateDeliverableInput{Name: "x", Artifact: "gs://a/b", Label: true}},
		{"label taken", "name", "already has a deliverable with the label", model.CreateDeliverableInput{Name: "datasets", Label: true}},
		{"no such milestone", "milestone", "There is no milestone WL-MILE-99.", model.CreateDeliverableInput{Name: "x", Milestone: "WL-MILE-99"}},
		{"another project's milestone", "milestone", "is in project other", model.CreateDeliverableInput{Name: "x", Milestone: elsewhere}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rr := doReq(t, h, "POST", "/api/v1/projects/proj/deliverables", token, tt.in)
			if rr.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422; body %s", rr.Code, rr.Body.String())
			}
			if got := errorBody(t, rr).Fields; len(got) != 1 || !strings.Contains(got[tt.field], tt.want) {
				t.Errorf("fields = %v, want %q on %s", got, tt.want, tt.field)
			}
		})
	}
	items, err := st.ListDeliverables(context.Background(), "proj")
	if err != nil {
		t.Fatalf("list deliverables: %v", err)
	}
	if len(items) != 1 {
		t.Errorf("refused declarations left %d deliverables, want the seeded one", len(items))
	}
}

// --- JSON API ---------------------------------------------------------------

// TestDeliverablesAPI checks the JSON surface the web form shares its
// validation and write path with: create, list, project scoping, and the
// same rejections.
func TestDeliverablesAPI(t *testing.T) {
	t.Parallel()
	// A closed instance: the trailing assertion in this test expects an
	// anonymous request to 401, which WL-1115 reserves for "no credential at
	// all" — a WebOpen instance would hand it the open subject instead.
	st, h, token := newTestServerWithConfig(t, api.Config{})
	createProject(t, st, "proj")

	rr := doReq(t, h, "POST", "/api/v1/projects/proj/deliverables", token, map[string]any{
		"name": "Methodology note", "description": "How the counting works.",
	})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want 201; body %s", rr.Code, rr.Body.String())
	}
	created := decodeMap(t, rr)
	if created["id"] != "WL-DEL-1" || created["project"] != "proj" {
		t.Errorf("created = %v, want id WL-DEL-1 in project proj", created)
	}
	if _, ok := created["state"]; ok {
		t.Error("the deliverable JSON carries a state field; spec 029 §3.2 stores none")
	}
	if created["created_by"] != "alice" {
		t.Errorf("created_by = %v, want the authenticated actor", created["created_by"])
	}

	rr = doReq(t, h, "GET", "/api/v1/projects/proj/deliverables", token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("list status = %d, want 200; body %s", rr.Code, rr.Body.String())
	}
	list, ok := decodeMap(t, rr)["deliverables"].([]any)
	if !ok || len(list) != 1 {
		t.Fatalf("list = %v, want one deliverable", decodeMap(t, rr))
	}

	for _, tt := range []struct {
		name string
		body map[string]any
	}{
		{"no name", map[string]any{"name": " "}},
		{"script url", map[string]any{"name": "x", "url": "javascript:alert(1)"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rr := doReq(t, h, "POST", "/api/v1/projects/proj/deliverables", token, tt.body)
			if rr.Code != http.StatusUnprocessableEntity {
				t.Errorf("status = %d, want 422; body %s", rr.Code, rr.Body.String())
			}
		})
	}

	rr = doReq(t, h, "POST", "/api/v1/projects/nosuch/deliverables", token, map[string]any{"name": "x"})
	if rr.Code != http.StatusNotFound {
		t.Errorf("unknown project status = %d, want 404", rr.Code)
	}
	rr = doReq(t, h, "GET", "/api/v1/projects/proj/deliverables", "", nil)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated list status = %d, want 401", rr.Code)
	}
}
