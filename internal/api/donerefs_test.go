package api_test

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestPatchTaskDeliverables is WL-REQ-1614's three-way field: an absent key
// leaves the declaration alone, null inherits, [] declares nothing, and a list
// replaces. A refused reference leaves the task as it was.
func TestPatchTaskDeliverables(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createProject(t, st, "proj2")
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "A task", "priority": "high", "kind": "feature",
	})
	mine := createDeliverableNamed(t, h, token, "proj", "Dataset")
	other := createDeliverableNamed(t, h, token, "proj2", "Other")

	list := func(refs ...any) []any { return append([]any{}, refs...) }
	brief := func() map[string]any {
		t.Helper()
		return decodeMap(t, doReq(t, h, "GET", "/api/v1/tasks/WL-1/brief", token, nil))
	}
	for _, tc := range []struct {
		name   string
		body   map[string]any
		status int
		want   any // the stored declaration afterwards
	}{
		{"list", map[string]any{"deliverables": list("merge", mine)}, 200, list("merge", mine)},
		{"absent", map[string]any{"priority": "low"}, 200, list("merge", mine)},
		{"another project's", map[string]any{"deliverables": list(other), "priority": "high"}, 422, list("merge", mine)},
		{"unknown word", map[string]any{"deliverables": list("review")}, 422, list("merge", mine)},
		{"twice", map[string]any{"deliverables": list("merge", "merge")}, 422, list("merge", mine)},
		{"wrong shape", map[string]any{"deliverables": "merge"}, 400, list("merge", mine)},
		{"empty", map[string]any{"deliverables": list()}, 200, list()},
		{"absent keeps empty", map[string]any{"priority": "medium"}, 200, list()},
		{"null", map[string]any{"deliverables": nil}, 200, nil},
	} {
		rr := doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, tc.body)
		if rr.Code != tc.status {
			t.Fatalf("%s: status = %d, want %d; body %s", tc.name, rr.Code, tc.status, rr.Body.String())
		}
		got := decodeMap(t, doReq(t, h, "GET", "/api/v1/tasks/WL-1", token, nil))
		if v, present := got["deliverables"]; !present || !reflect.DeepEqual(v, tc.want) {
			t.Errorf("%s: deliverables = %#v (present %v), want %#v", tc.name, v, present, tc.want)
		}
		if tc.status == 422 && got["priority"] == "high" {
			t.Errorf("%s: the refused edit kept its other field", tc.name)
		}
		// The brief's own list is an array even when it is empty.
		b := brief()
		refs, ok := b["deliverables"].([]any)
		if !ok {
			t.Errorf("%s: brief deliverables = %#v, want an array", tc.name, b["deliverables"])
		}
		dod, present := b["definition_of_done"]
		if !present || (dod == nil) != (len(refs) == 0) {
			t.Errorf("%s: definition_of_done = %v (present %v) with %d references", tc.name, dod, present, len(refs))
		}
	}

	if rr := doReq(t, h, "PATCH", "/api/v1/tasks/WL-9", token, map[string]any{"deliverables": nil}); rr.Code != http.StatusNotFound {
		t.Errorf("unknown task = %d, want 404", rr.Code)
	}

	// The event keeps the same distinction: the key is there only when sent.
	var keys []bool
	for _, e := range storeEventsOfType(t, st, "task.updated", 5) {
		_, sent := decodePayload(t, e.Payload)["deliverables"]
		keys = append(keys, sent)
	}
	if want := []bool{true, false, true, false, true}; !reflect.DeepEqual(keys, want) {
		t.Errorf("events carrying deliverables = %v, want %v", keys, want)
	}
}

// TestPatchProjectDefaultDeliverables: the project default is served, replaced,
// cleared and validated over the API, and a new project already carries it
// (WL-REQ-132, WL-REQ-1614).
func TestPatchProjectDefaultDeliverables(t *testing.T) {
	t.Parallel()
	_, h, token := newTestServer(t)
	rr := doReq(t, h, "POST", "/api/v1/projects", token, map[string]any{"id": "proj", "name": "Project", "key": "PROJ"})
	if got := decodeMap(t, rr)["default_deliverables"]; !reflect.DeepEqual(got, []any{"manual"}) {
		t.Fatalf("created project = %v, want [manual]", got)
	}
	if rr := doReq(t, h, "POST", "/api/v1/projects/proj/repos", token, map[string]any{"repo": "acme/app"}); rr.Code != http.StatusCreated {
		t.Fatalf("add repo = %d %s", rr.Code, rr.Body.String())
	}
	read := func() any {
		t.Helper()
		return decodeMap(t, doReq(t, h, "GET", "/api/v1/projects/proj", token, nil))["default_deliverables"]
	}
	if got := read(); !reflect.DeepEqual(got, []any{"merge"}) {
		t.Fatalf("after the first repo = %v, want [merge]", got)
	}
	id := createDeliverableNamed(t, h, token, "proj", "Dataset")
	for _, tc := range []struct {
		body   map[string]any
		status int
		want   []any
	}{
		{map[string]any{"default_deliverables": []string{id, "merge"}}, 200, []any{id, "merge"}},
		{map[string]any{"focus": []string{"security"}}, 200, []any{id, "merge"}},
		{map[string]any{"default_deliverables": []string{"PROJ-DEL-9"}}, 422, []any{id, "merge"}},
		{map[string]any{"default_deliverables": nil}, 422, []any{id, "merge"}},
		{map[string]any{"default_deliverables": []string{}}, 200, []any{}},
	} {
		rr := doReq(t, h, "PATCH", "/api/v1/projects/proj", token, tc.body)
		if rr.Code != tc.status {
			t.Fatalf("%v: status = %d, want %d; body %s", tc.body, rr.Code, tc.status, rr.Body.String())
		}
		if got := read(); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%v: stored %v, want %v", tc.body, got, tc.want)
		}
	}
	if rr := doReq(t, h, "PATCH", "/api/v1/projects/nope", token, map[string]any{"default_deliverables": []string{}}); rr.Code != http.StatusNotFound {
		t.Errorf("unknown project = %d, want 404", rr.Code)
	}
}

// TestOpenAPIDoneRefsEditIsAList: clients generated from the document see the
// field's wire shape, a nullable list, not its Go one.
func TestOpenAPIDoneRefsEditIsAList(t *testing.T) {
	t.Parallel()
	_, h, token := newTestServer(t)
	body := doReq(t, h, "GET", "/api/v1/openapi.json", token, nil)
	doc := decodeMap(t, body)
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	got := schemas["EditTaskInput"].(map[string]any)["properties"].(map[string]any)["deliverables"]
	want := map[string]any{"items": map[string]any{"type": "string"}, "type": []any{"array", "null"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("EditTaskInput.deliverables = %v, want %v", got, want)
	}
	for name := range schemas {
		if strings.Contains(name, reflect.TypeFor[model.DoneRefsEdit]().Name()) {
			t.Errorf("the document names the Go type: %s", name)
		}
	}
}
