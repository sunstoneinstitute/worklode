package cmd

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func TestProjectCosts(t *testing.T) {
	var query string
	setupProjectRead(t, map[string]http.HandlerFunc{
		"GET /api/v1/projects/proj/merged-tasks": func(w http.ResponseWriter, r *http.Request) {
			query = r.URL.RawQuery
			writeTestJSON(t, w, model.MergedTasks{Project: "proj", Currency: "USD", Tasks: []model.MergedTask{}})
		},
	})
	today := time.Now().UTC()
	split := today.AddDate(0, 0, -2).Format(time.DateOnly)
	out, err := runLode(t, "project", "costs", "--days", "7", "--split", split)
	if err != nil || !strings.Contains(out, "merged tasks, last 7 days") {
		t.Errorf("project costs = %q, %v", out, err)
	}
	want := "from=" + today.AddDate(0, 0, -6).Format(time.DateOnly) + "&split=" + split + "&to=" + today.Format(time.DateOnly)
	if query != want {
		t.Errorf("query = %q, want %q", query, want)
	}
	if out, err = runLode(t, "project", "costs", "--days", "0", "--json"); err != nil || !strings.Contains(out, `"tasks"`) || query != "" {
		t.Errorf("project costs --days 0 --json = %q, %v, query %q", out, err, query)
	}
	outside := today.AddDate(0, 0, -7).Format(time.DateOnly)
	if out, err = runLode(t, "project", "costs", "--days", "7", "--split", outside); err == nil || !strings.Contains(err.Error(), "raise --days") {
		t.Errorf("a split outside the window = %q, %v; want a refusal", out, err)
	}
	if out, err = runLode(t, "project", "costs", "--split", "May"); err == nil || !strings.Contains(err.Error(), "YYYY-MM-DD") {
		t.Errorf("--split May = %q, %v", out, err)
	}
}
