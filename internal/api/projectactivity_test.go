package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func projectActivity(t *testing.T, h http.Handler, token, project, query string) model.ProjectActivityResponse {
	t.Helper()
	rr := doReq(t, h, "GET", "/api/v1/projects/"+project+"/activity"+query, token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("activity%s: status = %d, body %s", query, rr.Code, rr.Body.String())
	}
	var resp model.ProjectActivityResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	return resp
}

// awaitActivity reads until the page holds n entries: another transaction on
// the shared test Postgres can hold the commit horizon below a fresh event.
func awaitActivity(t *testing.T, h http.Handler, token, project, query string, n int) model.ProjectActivityResponse {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		got := projectActivity(t, h, token, project, query)
		if len(got.Entries) >= n || time.Now().After(deadline) {
			return got
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func sentence(e model.ProjectActivityEntry) string {
	var b strings.Builder
	for _, p := range e.Sentence {
		b.WriteString(p.Text)
	}
	return b.String()
}

// TestProjectActivity reads a project's events through GET
// /api/v1/projects/{id}/activity: newest first, worded, only this project's,
// with the kind filter and the refusals.
func TestProjectActivity(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	ctx := context.Background()
	createProject(t, st, "proj1")
	createProject(t, st, "other")
	task := createTaskViaAPI(t, h, token, map[string]any{"project": "proj1", "title": "Ship it", "priority": "high", "kind": "feature"})["id"].(string)
	createTaskViaAPI(t, h, token, map[string]any{"project": "other", "title": "Not here", "priority": "high", "kind": "feature"})
	record := func(typ, payload string) int64 {
		t.Helper()
		id, _, err := st.RecordEvent(ctx, "cli", "act-"+typ+payload, typ, []byte(payload), nil)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	record("lease.renewed", `{"task":"`+task+`","actor":"alice"}`)
	record("milestone.created", `{"project":"proj1","title":"Beta","id":"WL-MILE-1","created_by":"alice"}`)
	if rr := doReq(t, h, "PATCH", "/api/v1/tasks/"+task, token, map[string]any{"priority": "low"}); rr.Code != http.StatusOK {
		t.Fatalf("patch: %d %s", rr.Code, rr.Body.String())
	}

	got := awaitActivity(t, h, token, "proj1", "", 3)
	var lines []string
	for _, e := range got.Entries {
		lines = append(lines, e.Kind+": "+sentence(e))
	}
	want := []string{
		"tasks: " + task + " Ship it was changed",
		"project: Alice added the milestone “Beta”",
		"tasks: Alice created " + task + " Ship it",
	}
	if !slices.Equal(lines, want) {
		t.Fatalf("entries:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	if got.NextBefore != 0 {
		t.Errorf("next_before = %d on the last page, want none", got.NextBefore)
	}
	if c := got.Entries[0].Changes; !slices.Equal(c, []string{"Priority set to low"}) {
		t.Errorf("changes = %q, want the new priority", c)
	}
	if url := got.Entries[0].Sentence[0].URL; url != "/projects/proj1/feature/1" {
		t.Errorf("the task links to %q, want its page", url)
	}

	only := projectActivity(t, h, token, "proj1", "?kind=project")
	if len(only.Entries) != 1 || only.Entries[0].Kind != "project" {
		t.Errorf("kind=project = %+v, want the milestone alone", only.Entries)
	}
	if len(only.Kinds) != 5 {
		t.Errorf("kinds = %v, want the five filter values", only.Kinds)
	}

	for query, status := range map[string]int{
		"proj1/activity?kind=nope": http.StatusUnprocessableEntity,
		"proj1/activity?limit=0":   http.StatusUnprocessableEntity,
		"proj1/activity?before=-1": http.StatusUnprocessableEntity,
		"proj1/activity?before=x":  http.StatusBadRequest,
		"nope/activity":            http.StatusNotFound,
	} {
		if rr := doReq(t, h, "GET", "/api/v1/projects/"+query, token, nil); rr.Code != status {
			t.Errorf("%s = %d, want %d", query, rr.Code, status)
		}
	}
}

// TestProjectActivityPages pages across another project's events: a page
// examines ten times its limit, so it can come back short with a next_before,
// and the pages together hold each event once.
func TestProjectActivityPages(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj1")
	createProject(t, st, "other")
	var want []int64
	// The newest event is proj1's, so awaitActivity below sees the whole log
	for i := range 80 {
		project := "other"
		if i%40 >= 38 {
			project = "proj1"
		}
		id, _, err := st.RecordEvent(context.Background(), "cli", fmt.Sprintf("page-%d", i), "milestone.created", []byte(`{"project":"`+project+`","title":"M"}`), nil)
		if err != nil {
			t.Fatal(err)
		}
		if project == "proj1" {
			want = append(want, id)
		}
	}
	slices.Reverse(want)
	awaitActivity(t, h, token, "proj1", "?limit=200", len(want))
	var got []int64
	var before int64
	pages, short := 0, 0
	for {
		page := projectActivity(t, h, token, "proj1", fmt.Sprintf("?limit=1&before=%d", before))
		if len(page.Entries) > 1 {
			t.Fatalf("limit=1 returned %d entries", len(page.Entries))
		}
		for _, e := range page.Entries {
			got = append(got, e.ID)
		}
		if pages++; page.NextBefore == 0 || pages > 80 {
			break
		}
		if len(page.Entries) == 0 {
			short++
		}
		before = page.NextBefore
	}
	if !slices.Equal(got, want) {
		t.Errorf("paged ids = %v, want %v", got, want)
	}
	if short == 0 {
		t.Error("no page came back short: a page is to stop after ten times its limit")
	}
}

// TestProjectActivityHidesPrivateIdeas pins event log visibility on this
// reader (WL-RULE-1918): another author's private idea event is not returned.
func TestProjectActivityHidesPrivateIdeas(t *testing.T) {
	t.Parallel()
	st, h, _ := newTestServer(t)
	ctx := context.Background()
	createProject(t, st, "proj1")
	userToken := seedActor(t, st, "bob", "human", "Bob", false)
	idea, err := st.CreateIdea(ctx, "alice", model.CreateIdeaInput{Title: "a private thought", Type: "general"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.RecordEvent(ctx, "cli", "hide", "idea.updated", []byte(`{"idea":"`+idea.ID+`","project":"proj1"}`), nil); err != nil {
		t.Fatal(err)
	}
	seen, _, err := st.RecordEvent(ctx, "cli", "show", "milestone.created", []byte(`{"project":"proj1","title":"M"}`), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := awaitActivity(t, h, userToken, "proj1", "", 1); len(got.Entries) != 1 || got.Entries[0].ID != seen {
		t.Errorf("entries = %+v, want the milestone alone: another author's private idea is withheld", got.Entries)
	}
}

func TestProjectActivityMetric(t *testing.T) {
	t.Parallel()
	f := newStreamTestServer(t)
	createProject(t, f.st, "proj1")
	projectActivity(t, f.h, f.workerToken, "proj1", "")
	projectActivity(t, f.h, f.workerToken, "proj1", "?kind=code")
	for name, want := range map[string]float64{
		`worklode_project_activity_reads_total{kind="all",outcome="empty"}`:     1,
		`worklode_project_activity_reads_total{kind="code",outcome="empty"}`:    1,
		`worklode_project_activity_reads_total{kind="tasks",outcome="entries"}`: 0,
	} {
		if got := f.metric(t, name); got != want {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
}
