package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func TestMergedTasksRoute(t *testing.T) {
	_, h, token := newTestServer(t)
	doReq(t, h, http.MethodPost, "/api/v1/projects", token, map[string]string{"id": "demo", "name": "Demo", "key": "DEMO"})

	const path = "/api/v1/projects/demo/merged-tasks"
	rec := doReq(t, h, http.MethodGet, path+"?from=2026-05-01&to=2026-05-31&split=2026-05-10", token, nil)
	var got model.MergedTasks
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
		t.Fatalf("GET = %d %s", rec.Code, rec.Body)
	}
	if got.From != "2026-05-01" || got.To != "2026-05-31" || got.Split != "2026-05-10" || len(got.Periods) != 3 {
		t.Errorf("got %+v", got)
	}
	// An empty list is [], so a reader need not tell it from a missing one.
	if !strings.Contains(rec.Body.String(), `"tasks":[]`) {
		t.Errorf("body = %s, want an empty tasks array", rec.Body)
	}
	for _, name := range []string{"from", "to", "split"} {
		if rec := doReq(t, h, http.MethodGet, path+"?"+name+"=yesterday", token, nil); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), name) {
			t.Errorf("%s=yesterday: %d %s, want 400 naming it", name, rec.Code, rec.Body)
		}
	}
	if rec := doReq(t, h, http.MethodGet, "/api/v1/projects/nope/merged-tasks", token, nil); rec.Code != http.StatusNotFound {
		t.Errorf("unknown project = %d, want 404", rec.Code)
	}
}
