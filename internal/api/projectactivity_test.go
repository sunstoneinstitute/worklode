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

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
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

// TestProjectActivityOfDeleted: deleting hides a task and a document and keeps
// their events (WL-REQ-1601), so a project where both are gone still has a
// history, which leads to where they are restored.
func TestProjectActivityOfDeleted(t *testing.T) {
	t.Parallel()
	f := newDeleteFixture(t, api.InstanceDev)
	reader := seedActor(t, f.st, "bob", "human", "Bob", false)
	for _, path := range []string{f.taskPath(""), f.docPath("")} {
		if rr := doReq(t, f.h, "DELETE", path, f.token, model.DeleteInput{Justification: "no longer needed"}); rr.Code != http.StatusOK {
			t.Fatalf("delete %s: %d %s", path, rr.Code, rr.Body.String())
		}
	}
	var spec model.Doc
	decodeInto(t, doReq(t, f.h, "GET", f.docPath(""), f.token, nil), &spec)
	task, doc := f.task+" Doomed", spec.Ref+" "+string(spec.Title)
	lines := func(n int) []string {
		var out []string
		for _, e := range awaitActivity(t, f.h, reader, "proj", "", n).Entries {
			line := sentence(e)
			for _, p := range e.Sentence {
				if p.URL != "" {
					line += " -> " + p.URL
				}
			}
			out = append(out, line)
		}
		return out
	}
	want := []string{
		"Alice deleted " + doc + " -> /projects/proj/deleted",
		"Alice deleted " + task + " -> /projects/proj/deleted",
		"Alice created " + doc + " (deleted) -> /projects/proj/deleted",
		"Alice created " + task + " (deleted) -> /projects/proj/deleted",
	}
	if got := lines(4); !slices.Equal(got, want) {
		t.Fatalf("entries:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	if rr := doReq(t, f.h, "POST", f.taskPath("/undelete"), f.token, nil); rr.Code != http.StatusOK {
		t.Fatalf("undelete: %d %s", rr.Code, rr.Body.String())
	}
	if got := lines(5); len(got) != 5 || got[4] != "Alice created "+task+" -> /projects/proj/feature/1" {
		t.Errorf("after the restore the oldest entries read %q, want the task linked to its page", got)
	}
}

// TestProjectActivityPages pages across another project's events: however many
// of those lie between two of the project's, no page comes back empty before
// the last one, and the pages together hold each event once.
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
	pages := 0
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
			t.Errorf("the page below %d is empty and says there is more", before)
		}
		before = page.NextBefore
	}
	if !slices.Equal(got, want) {
		t.Errorf("paged ids = %v, want %v", got, want)
	}
}

// TestProjectActivityOfAQuietProject: the last events of a project are its
// activity, however much has happened elsewhere since (the first page examines
// 500 of the whole log's events), under the kind filter too.
func TestProjectActivityOfAQuietProject(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	ctx := context.Background()
	createProject(t, st, "proj1")
	createProject(t, st, "other")
	task := createTaskViaAPI(t, h, token, map[string]any{"project": "proj1", "title": "Ship it", "priority": "high", "kind": "feature"})["id"].(string)
	record := func(ext, typ, payload string) {
		t.Helper()
		if _, _, err := st.RecordEvent(ctx, "cli", ext, typ, []byte(payload), nil); err != nil {
			t.Fatal(err)
		}
	}
	record("quiet", "milestone.created", `{"project":"proj1","title":"Beta"}`)
	for i := range 620 {
		record(fmt.Sprint("busy-", i), "milestone.created", `{"project":"other","title":"M"}`)
	}
	awaitActivity(t, h, token, "other", "?limit=200", 200)

	got := projectActivity(t, h, token, "proj1", "")
	var lines []string
	for _, e := range got.Entries {
		lines = append(lines, sentence(e))
	}
	want := []string{"The milestone “Beta” was added", "Alice created " + task + " Ship it"}
	if !slices.Equal(lines, want) || got.NextBefore != 0 {
		t.Errorf("entries = %q, next_before %d; want %q and none", lines, got.NextBefore, want)
	}
	if got := projectActivity(t, h, token, "proj1", "?kind=project"); len(got.Entries) != 1 || got.NextBefore != 0 {
		t.Errorf("kind=project = %+v, want the milestone alone", got)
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

// TestApprovalEventsReachTheirProject: what people do with approvals and
// deliverables is on the Activity page of the project it is about, naming the
// thing itself, and a decision is in the Morning Brief of who works on it
// (WL-REQ-1768, WL-REQ-1916).
func TestApprovalEventsReachTheirProject(t *testing.T) {
	t.Parallel()
	st, h, session := briefMember(t) // Grace, on proj1
	token := humanToken(t, st, "alice", "alice", []string{"user"})
	dana := humanToken(t, st, "dana", "danah", []string{"user"})
	task := createTaskViaAPI(t, h, token, map[string]any{"project": "proj1", "title": "Ship it", "priority": "high", "kind": "feature"})["id"].(string)
	doc := createDocViaAPI(t, h, token, model.CreateDocInput{Project: "proj1", Kind: "spec", Number: 7, Slug: "s", Body: "# Loads\n\nBody.\n"})
	deliverable := seedDeliverable(t, st, "proj1", "Report PDF")

	entities := map[string]string{"task": task, "doc": model.DocEntityID(doc.ID), "deliverable": deliverable}
	for kind, id := range entities {
		a := requireApproval(t, h, token, model.RequireApprovalInput{EntityKind: kind, EntityID: id, Revision: "1"})
		if rr := decideAPI(t, h, dana, a.ID, "approve"); rr.Code != http.StatusOK {
			t.Fatalf("decide on a %s = %d, body %s", kind, rr.Code, rr.Body)
		}
	}
	if rr := doReq(t, h, "POST", "/api/v1/deliverables/"+deliverable+"/report", dana, model.ReportDeliverableInput{State: "published"}); rr.Code != http.StatusOK {
		t.Fatalf("report = %d, body %s", rr.Code, rr.Body)
	}
	if rr := doReq(t, h, "PATCH", "/api/v1/deliverables/"+deliverable, dana, map[string]any{"milestone": ""}); rr.Code != http.StatusOK {
		t.Fatalf("patch = %d, body %s", rr.Code, rr.Body)
	}

	want := []string{
		"Alice asked for a sign-off of the deliverable “Report PDF”",
		"Alice asked for a sign-off of “Loads”",
		"Alice asked for a sign-off of “Ship it”",
		"Dana approved the deliverable “Report PDF”",
		"Dana approved “Loads”",
		"Dana approved “Ship it”",
		"Dana changed the milestone of the deliverable “Report PDF”",
		"Dana reported the deliverable “Report PDF” as published",
	}
	var got []string
	for _, e := range awaitActivity(t, h, token, "proj1", "", len(want)+2).Entries {
		if line := sentence(e); !strings.Contains(line, " created ") {
			got = append(got, line)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("activity:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// Each event is about the thing itself, not only its project.
	for _, e := range storeEventsOfType(t, st, "approval.decided", 3) {
		attrs, err := st.AttributeEvents(t.Context(), []store.Event{e})
		if err != nil {
			t.Fatal(err)
		}
		var p struct {
			Kind string `json:"entity_kind"`
			ID   string `json:"entity_id"`
		}
		if err := json.Unmarshal(e.Payload, &p); err != nil {
			t.Fatal(err)
		}
		about := map[string]string{"task": "task " + task, "doc": fmt.Sprintf("doc %d", doc.ID), "deliverable": "project proj1"}[p.Kind]
		if got := attrs[0].Kind + " " + attrs[0].ID; got != about || attrs[0].Project != "proj1" || p.ID != entities[p.Kind] {
			t.Errorf("a decision on %s %s is about %s of %s, want %s of proj1", p.Kind, p.ID, got, attrs[0].Project, about)
		}
	}

	home := pollHome(t, h, session, func(b *model.MorningBrief) bool {
		return len(b.Groups) == 1 && len(b.Groups[0].Outcomes) == 1 && len(b.Groups[0].Outcomes[0].Entries) == 3
	})
	if line := home.Brief.Groups[0].Outcomes[0]; line.Label != "3 approvals decided" {
		t.Errorf("brief says %q of %q, want 3 approvals decided", line.Label, kindTexts(home.Brief.Groups[0].Outcomes))
	}
}

// TestImpactNoteReachesItsProject is the same for the note on an impact
// review, which is about a pull request's task.
func TestImpactNoteReachesItsProject(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})
	session := sessionFor(t, h, iss, map[string]any{"preferred_username": "dana", "name": "Dana", "groups": []string{"user"}})
	id, _ := seedImpactApproval(t, st, "dana")
	if rr := sessionAPI(t, h, session, "POST", fmt.Sprintf("/api/v1/approvals/%d/note", id), model.ApprovalNoteInput{Note: "no effect here"}); rr.Code != http.StatusOK {
		t.Fatalf("note = %d, body %s", rr.Code, rr.Body)
	}
	project := approvalPage(t, h, session, id).Project
	token := humanToken(t, st, "alice", "alice", []string{"user"})
	entries := awaitActivity(t, h, token, project, "?kind=reviews", 1).Entries
	if len(entries) != 1 || !strings.HasPrefix(sentence(entries[0]), "Dana wrote what a change means for pull request acme/dep#") {
		t.Errorf("activity of %s = %+v, want the note", project, entries)
	}
}
