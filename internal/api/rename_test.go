package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestRenameRefRoute: a dry run reports and writes nothing; a rename moves
// the task, rewrites its citations and keeps the old id resolving; a ref
// that is taken or reserved is 409, a malformed one 422 (WL-REQ-1945).
func TestRenameRefRoute(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Target", "priority": "medium", "kind": "feature"})
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Source", "priority": "medium", "kind": "feature", "body": "Needs WL-1 first.\n"})
	const path = "/api/v1/refs/rename"
	body := func(t *testing.T) string {
		t.Helper()
		return decodeMap(t, doReq(t, h, "GET", "/api/v1/tasks/WL-2", token, nil))["body"].(string)
	}

	rr := doReq(t, h, "POST", path, token, model.RefRenameInput{From: "WL-1", To: "WL-40", DryRun: true})
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"to":"WL-40"`) {
		t.Fatalf("dry run: %d %s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(body(t), "Needs WL-1 first.") {
		t.Fatalf("a dry run wrote: %q", body(t))
	}

	rr = doReq(t, h, "POST", path, token, model.RefRenameInput{From: "WL-1", To: "WL-40", Kind: "task"})
	if rr.Code != http.StatusOK {
		t.Fatalf("rename: %d %s", rr.Code, rr.Body.String())
	}
	if got := body(t); !strings.Contains(got, "Needs WL-40 first.") {
		t.Errorf("citation = %q", got)
	}
	if got := decodeMap(t, doReq(t, h, "GET", "/api/v1/tasks/WL-1", token, nil)); got["id"] != "WL-40" {
		t.Errorf("old id = %v", got)
	}

	for _, c := range []struct {
		in   model.RefRenameInput
		want int
	}{
		{model.RefRenameInput{From: "WL-2", To: "WL-1"}, http.StatusConflict},
		{model.RefRenameInput{From: "WL-2", To: "WL-40"}, http.StatusConflict},
		{model.RefRenameInput{From: "WL-2", To: "not a ref"}, http.StatusUnprocessableEntity},
		{model.RefRenameInput{From: "WL-99", To: "WL-98"}, http.StatusNotFound},
		{model.RefRenameInput{From: "WL-2"}, http.StatusBadRequest},
	} {
		if rr := doReq(t, h, "POST", path, token, c.in); rr.Code != c.want {
			t.Errorf("%+v: %d %s, want %d", c.in, rr.Code, rr.Body.String(), c.want)
		}
	}
}
