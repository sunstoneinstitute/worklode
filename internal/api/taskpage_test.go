// taskpage_test.go covers GET /api/v1/tasks/{id}/page, the data the web app's
// task page draws (WL-REQ-1755), and the publish act that page offers.
package api_test

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

func taskPageOf(t *testing.T, h http.Handler, token, id string) model.TaskPage {
	t.Helper()
	rr := doReq(t, h, "GET", "/api/v1/tasks/"+id+"/page", token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("task page data of %s = %d, body %s", id, rr.Code, rr.Body.String())
	}
	var page model.TaskPage
	decodeInto(t, rr, &page)
	return page
}

// related returns the ids of one relation, and fails when the page lacks it.
func related(t *testing.T, page model.TaskPage, key string) []string {
	t.Helper()
	i := slices.IndexFunc(page.Relations, func(r model.TaskRelation) bool { return r.Key == key })
	if i < 0 {
		t.Fatalf("page has no relation %q: %+v", key, page.Relations)
	}
	ids := []string{}
	for _, l := range page.Relations[i].Tasks {
		ids = append(ids, l.ID)
	}
	return ids
}

func summaries(page model.TaskPage) []string {
	out := []string{}
	for _, r := range page.Timeline {
		out = append(out, r.Label+" | "+r.Summary)
	}
	return out
}

func TestTaskPageData(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Add feature", "body": "do the thing", "priority": "high", "kind": "feature",
	})
	if rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/claim", token, map[string]any{"worktree": "host:/wt-1"}); rr.Code != http.StatusOK {
		t.Fatalf("claim = %d, body %s", rr.Code, rr.Body.String())
	}
	const repo = "org/app"
	seedEvent(t, st, "pr-open", func(tx *sql.Tx, _ int64) error {
		_, _, err := store.UpsertPR(tx, store.PullRequest{
			Repo: repo, Number: 7, Title: "Add feature", State: "open", HeadRef: "WL-1-add-feature", HeadSHA: "headsha1",
			URL: "https://github.com/org/app/pull/7", OpenedAt: st.Now(),
		}, "")
		return err
	})
	seedEvent(t, st, "ci-run", func(tx *sql.Tx, _ int64) error {
		return store.UpsertCIRun(tx, store.CIRun{
			Repo: repo, HeadSHA: "headsha1", Workflow: "ci", Status: "completed", Conclusion: strPtr("success"), StartedAt: st.Now(),
		})
	})
	seedEvent(t, st, "pr-merge", func(tx *sql.Tx, _ int64) error {
		merged, sha := st.Now(), "mergesha1"
		_, _, err := store.UpsertPR(tx, store.PullRequest{
			Repo: repo, Number: 6, Title: "First part", State: "merged", HeadRef: "WL-1-first", HeadSHA: "headsha0", MergeSHA: &sha,
			URL: "https://github.com/org/app/pull/6", OpenedAt: st.Now(), MergedAt: &merged,
		}, "")
		return err
	})
	seedEvent(t, st, "artifact", func(tx *sql.Tx, _ int64) error {
		_, err := store.CreateArtifact(tx, store.Artifact{
			Kind: "docker_image", Name: "reg/app", Version: "1.2.3", Repo: repo, SourceSHA: "mergesha1", BuiltAt: st.Now(),
		})
		return err
	})

	page := taskPageOf(t, h, token, "WL-1")
	if page.Path != "/projects/proj/feature/1" || page.EditPath != "/projects/proj/feature/1/edit" {
		t.Errorf("paths = %q, %q", page.Path, page.EditPath)
	}
	if page.DisplayState != "in_progress" || page.Lease == nil || page.Lease.ActorID != "alice" || page.Lease.Worktree != "host:/wt-1" {
		t.Errorf("state %q, lease %+v; want in_progress held by alice", page.DisplayState, page.Lease)
	}
	if page.Assignee != "" || page.HasActivity || page.Prerequisites != nil || page.Cost != nil {
		t.Errorf("assignee %q, activity %v, prerequisites %+v, cost %+v; want none", page.Assignee, page.HasActivity, page.Prerequisites, page.Cost)
	}
	// The open pull request comes first and alone carries a CI state.
	if len(page.PullRequests) != 2 || page.PullRequests[0].Label != "#7" || page.PullRequests[0].CI != "passed" ||
		page.PullRequests[0].URL != "https://github.com/org/app/pull/7" ||
		page.PullRequests[1].State != "merged" || page.PullRequests[1].CI != "" {
		t.Errorf("pull requests = %+v", page.PullRequests)
	}
	got := summaries(page)
	for _, want := range []string{
		"State change | state set to ready", "Pull request | org/app#7 \"Add feature\" open",
		"CI run | ci: completed (success)", "Artifact | docker_image reg/app 1.2.3 built",
	} {
		if !slices.Contains(got, want) {
			t.Errorf("timeline lacks %q: %q", want, got)
		}
	}

	if rr := doReq(t, h, "GET", "/api/v1/tasks/WL-99/page", token, nil); rr.Code != http.StatusNotFound {
		t.Errorf("unknown task = %d, want 404", rr.Code)
	}
}

// TestTaskPageAssigneeInTimeline: an assignment reads as set, a reassignment
// as old -> new.
func TestTaskPageAssigneeInTimeline(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Human task", "priority": "medium", "kind": "feature"})
	for _, id := range []string{"erin", "frank"} {
		if err := st.CreateActor(t.Context(), id, "human", id, false); err != nil {
			t.Fatal(err)
		}
		store.SeedCrewForTests(t, st, "proj", id)
		if rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/assign", token, map[string]any{"assignee": id}); rr.Code != http.StatusOK {
			t.Fatalf("assign %s = %d, body %s", id, rr.Code, rr.Body.String())
		}
	}
	page := taskPageOf(t, h, token, "WL-1")
	if page.Assignee != "frank" || page.Lease != nil {
		t.Errorf("assignee %q, lease %+v; want frank and no lease", page.Assignee, page.Lease)
	}
	for _, want := range []string{"State change | assignee set to erin", "State change | assignee: erin -> frank"} {
		if !slices.Contains(summaries(page), want) {
			t.Errorf("timeline lacks %q: %q", want, summaries(page))
		}
	}
}

// TestTaskPageDropsHostileURL: a pull request's URL comes from a webhook, and
// one that is not a web address never reaches the page.
func TestTaskPageDropsHostileURL(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Hostile link", "priority": "medium", "kind": "feature"})
	seedEvent(t, st, "pr-hostile", func(tx *sql.Tx, _ int64) error {
		_, _, err := store.UpsertPR(tx, store.PullRequest{
			Repo: "org/app", Number: 1, Title: "Hostile", State: "open", HeadRef: "WL-1-hostile", HeadSHA: "sha",
			URL: "javascript:alert(document.cookie)", OpenedAt: st.Now(),
		}, "")
		return err
	})
	page := taskPageOf(t, h, token, "WL-1")
	if len(page.PullRequests) != 1 || page.PullRequests[0].URL != "" {
		t.Errorf("pull requests = %+v, want one without a URL", page.PullRequests)
	}
	for _, r := range page.Timeline {
		if r.URL != "" {
			t.Errorf("timeline row %q carries URL %q", r.Summary, r.URL)
		}
	}
}

// TestTaskPageRelations reads every relation from both ends.
func TestTaskPageRelations(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	for _, title := range []string{"One", "Two", "Three", "Four", "Five", "Six"} {
		createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": title, "priority": "medium", "kind": "chore"})
	}
	for _, e := range [][2]string{
		{"WL-2", "buildDependsOn"}, {"WL-2", "specDependsOn"}, {"WL-3", "deployDependsOn"},
		{"WL-4", "childOf"}, {"WL-5", "followUpTo"}, {"WL-6", "duplicateOf"},
	} {
		if rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/edges", token, map[string]any{"to": e[0], "type": e[1]}); rr.Code != http.StatusCreated {
			t.Fatalf("add %s = %d, body %s", e[1], rr.Code, rr.Body.String())
		}
	}
	page := taskPageOf(t, h, token, "WL-1")
	for key, want := range map[string]string{
		"blocked_by": "WL-2", "deploys_after": "WL-3", "parent": "WL-4", "follow_up_to": "WL-5", "duplicate_of": "WL-6",
		"blocks": "", "deploys_before": "", "children": "", "follow_ups": "", "duplicates": "",
	} {
		if got := strings.Join(related(t, page, key), " "); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	// A pair joined twice is one entry with both kinds, titled.
	if l := page.Relations[0].Tasks[0]; l.Title != "Two" || l.State != "ready" || !slices.Equal(l.Kinds, []string{"build", "spec"}) {
		t.Errorf("blocked by = %+v; want Two, ready, build and spec", l)
	}
	if page.DisplayState != "blocked" {
		t.Errorf("display state = %q, want blocked", page.DisplayState)
	}
	if p := page.Prerequisites; p == nil || p.Remaining != 2 || !slices.Equal(p.MergeHeldBy, []string{"WL-3"}) ||
		!slices.Equal(p.Candidates, []string{"WL-2", "WL-3"}) {
		t.Errorf("prerequisites = %+v", p)
	}
	for id, key := range map[string]string{
		"WL-2": "blocks", "WL-3": "deploys_before", "WL-4": "children", "WL-5": "follow_ups", "WL-6": "duplicates",
	} {
		other := taskPageOf(t, h, token, id)
		if got := related(t, other, key); !slices.Equal(got, []string{"WL-1"}) {
			t.Errorf("%s %s = %v, want [WL-1]", id, key, got)
		}
	}
	if p := taskPageOf(t, h, token, "WL-4").Hierarchy.Progress; p.Total != 1 || p.Closed != 0 {
		t.Errorf("parent's progress = %+v, want 0 of 1", p)
	}
	if got := summaries(page); !slices.Contains(got, "State change | edge added: WL-1 buildDependsOn WL-2") {
		t.Errorf("timeline does not name the edge: %q", got)
	}

	// A deleted task stays named, and says it is deleted.
	if rr := doReq(t, h, "DELETE", "/api/v1/tasks/WL-5", token, model.DeleteInput{Justification: "filed in error"}); rr.Code >= 300 {
		t.Fatalf("delete = %d, body %s", rr.Code, rr.Body.String())
	}
	for _, r := range taskPageOf(t, h, token, "WL-1").Relations {
		if r.Key == "follow_up_to" && (len(r.Tasks) != 1 || !r.Tasks[0].Deleted) {
			t.Errorf("follow-up to = %+v, want WL-5 marked deleted", r.Tasks)
		}
	}
	gone := taskPageOf(t, h, token, "WL-5")
	if gone.Tombstone == nil || gone.Tombstone.Justification != "filed in error" {
		t.Errorf("deleted task's page = %+v, want its tombstone", gone.Tombstone)
	}
}

// TestTaskPageNamesWhatFieldsPointAt: a milestone, a plan and the event that
// minted the task are named, not only numbered.
func TestTaskPageNamesWhatFieldsPointAt(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	plan := createDocViaAPI(t, h, token, model.CreateDocInput{Project: "proj", Kind: "plan", Slug: "page-plan", Body: progressPlanBody})
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Planned", "priority": "medium", "kind": "chore"})
	rr := doReq(t, h, "POST", "/api/v1/projects/proj/milestones", token, map[string]any{"title": "First light"})
	if rr.Code != http.StatusCreated {
		t.Fatalf("create milestone = %d, body %s", rr.Code, rr.Body.String())
	}
	milestone := decodeMap(t, rr)["id"].(string)
	if rr := doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"plan": "page-plan", "milestone": milestone}); rr.Code != http.StatusOK {
		t.Fatalf("patch = %d, body %s", rr.Code, rr.Body.String())
	}
	page := taskPageOf(t, h, token, "WL-1")
	if page.MilestoneTitle != "First light" || page.Milestone != milestone {
		t.Errorf("milestone = %q %q", page.Milestone, page.MilestoneTitle)
	}
	if p := page.Plan; p == nil || p.Ref != plan.Ref || p.URL != model.DocCanonicalURL(plan) || p.Status != "draft" {
		t.Errorf("plan = %+v, want %s", p, plan.Ref)
	}
	if page.About != nil {
		t.Errorf("about = %+v, want none", page.About)
	}
}

// TestTaskPageCutsLongTimelineSummary: a body edit logs the whole new body.
// The row keeps a lead-in, and Detail carries the rest.
func TestTaskPageCutsLongTimelineSummary(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Long body", "priority": "medium", "kind": "feature"})
	body := "tail-marker " + strings.Repeat("filler words that go on and on ", 20)
	if rr := doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"body": body}); rr.Code != http.StatusOK {
		t.Fatalf("patch = %d, body %s", rr.Code, rr.Body.String())
	}
	rows := taskPageOf(t, h, token, "WL-1").Timeline
	last := rows[len(rows)-1]
	if !strings.HasPrefix(last.Summary, "body set to tail-marker") || !strings.HasSuffix(last.Summary, "…") || !strings.HasPrefix(last.Detail, "body set to "+body[:300]) {
		t.Errorf("last row = %+v, want a cut summary and the whole text in detail", last)
	}
}

// TestTaskPageAfterRename: an old id finds the renamed task, with its new
// address and its whole history.
func TestTaskPageAfterRename(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Mover", "priority": "medium", "kind": "bug"})
	if rr := doReq(t, h, "POST", "/api/v1/refs/rename", token, model.RefRenameInput{From: "WL-1", To: "WL-40", Kind: "task"}); rr.Code != http.StatusOK {
		t.Fatalf("rename = %d, body %s", rr.Code, rr.Body.String())
	}
	page := taskPageOf(t, h, token, "WL-1")
	if page.ID != "WL-40" || page.Path != "/projects/proj/bug/40" {
		t.Errorf("page = %s at %s, want WL-40 at its own address", page.ID, page.Path)
	}
	if len(page.Timeline) == 0 {
		t.Error("the renamed task's timeline is empty")
	}
}

// sessionPost is a write from the web app: a session cookie, the same origin
// and the app's page header.
func sessionPost(t *testing.T, h http.Handler, path, session, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Requested-With", "lode-web")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if session != "" {
		req.AddCookie(&http.Cookie{Name: "wl_session", Value: session})
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

// TestPublishFromTheApp: the app's Publish records what the old page's did,
// under the person signed in, and refuses the same things.
func TestPublishFromTheApp(t *testing.T) {
	t.Parallel()
	st, h, iss := newOIDCServer(t, api.Config{})
	createProject(t, st, "proj")
	createProject(t, st, "other")
	erin := sessionFor(t, h, iss, map[string]any{
		"preferred_username": "erin", "name": "Erin", "groups": []string{"user"}, "githubUsername": "erinh",
	})
	token, err := st.CreateToken(t.Context(), "erin", "publish token", nil)
	if err != nil {
		t.Fatal(err)
	}
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Draft", "priority": "medium", "kind": "chore", "draft": true})
	const route = "/api/v1/projects/proj/tasks/publish"
	const body = `{"task":"WL-1"}`

	if rr := sessionPost(t, h, "/api/v1/projects/other/tasks/publish", erin, body); rr.Code != http.StatusNotFound {
		t.Errorf("publish through another project = %d, want 404", rr.Code)
	}
	if rr := sessionPost(t, h, route, "", body); rr.Code == http.StatusOK {
		t.Error("a signed-out publish went through")
	}
	if rr := doReq(t, h, "POST", route, token, model.TaskPublishInput{Task: "WL-1"}); rr.Code != http.StatusForbidden {
		t.Errorf("publish with a token = %d, want 403", rr.Code)
	}
	if rr := sessionPost(t, h, route, erin, `{}`); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("publish of nothing = %d, want 422", rr.Code)
	}
	rr := sessionPost(t, h, route, erin, body)
	var got model.TaskPublishResponse
	decodeInto(t, rr, &got)
	if rr.Code != http.StatusOK || !slices.Equal(got.Published, []string{"WL-1"}) {
		t.Fatalf("publish = %d %+v", rr.Code, got)
	}
	if rr := sessionPost(t, h, route, erin, body); rr.Code != http.StatusConflict {
		t.Errorf("second publish = %d, want 409", rr.Code)
	}
	if state := taskPageOf(t, h, token, "WL-1").State; state != "ready" {
		t.Errorf("state = %q, want ready", state)
	}
}

// TestTaskPageLinksDocumentsAtTheirPage: a document a task wrote and a plan
// that holds it link at the document's own address. /docs/<row id> is no
// document's address.
func TestTaskPageLinksDocumentsAtTheirPage(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Write it", "priority": "medium", "kind": "design"})
	spec := createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "spec", Slug: "written", Body: "# Written\n\n## 1. Scope {#sec-1}\n\nBody.\n", GeneratedByTask: "WL-1",
	})
	first := createDocViaAPI(t, h, token, model.CreateDocInput{Project: "proj", Kind: "plan", Slug: "first", Body: progressPlanBody})
	createDocViaAPI(t, h, token, model.CreateDocInput{
		Project: "proj", Kind: "plan", Slug: "second",
		Body: model.Markdown(strings.Replace(progressPlanBody, "status: draft\n", "status: draft\nblockedBy: "+first.Ref+"\n", 1)),
	})
	if rr := doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"plan": "second"}); rr.Code != http.StatusOK {
		t.Fatalf("patch = %d, body %s", rr.Code, rr.Body.String())
	}

	page := taskPageOf(t, h, token, "WL-1")
	if g := page.Generated; len(g) != 1 || g[0].URL != model.DocCanonicalURL(spec) {
		t.Errorf("generated = %+v, want %s", g, model.DocCanonicalURL(spec))
	}
	if p := page.Prerequisites; p == nil || len(p.Plans) != 1 || p.Plans[0].URL != model.DocCanonicalURL(first) {
		t.Errorf("prerequisites = %+v, want the plan at %s", p, model.DocCanonicalURL(first))
	}
}

// TestTaskAddresses: every address that names a task ends at its one page,
// whatever the project's id holds, and keeps the query on the way.
func TestTaskAddresses(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	if err := st.CreateProject(t.Context(), "my proj", "My project", "WL"); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"bug", "feature"} {
		createTaskViaAPI(t, h, token, map[string]any{"project": "my proj", "title": "A " + kind, "priority": "medium", "kind": kind})
	}
	if rr := doReq(t, h, "POST", "/api/v1/refs/rename", token, model.RefRenameInput{From: "WL-1", To: "WL-40", Kind: "task"}); rr.Code != http.StatusOK {
		t.Fatalf("rename = %d, body %s", rr.Code, rr.Body.String())
	}
	const base = "/projects/my%20proj"
	for path, want := range map[string]string{
		base + "/bug/40": "", base + "/feature/2": "",
		"/tasks/WL-40": base + "/bug/40", "/tasks/WL-1": base + "/bug/40", "/tasks/WL-1?x=a%26b": base + "/bug/40?x=a%26b",
		base + "/bug/1": base + "/bug/40", base + "/task/2": base + "/feature/2", base + "/bug/002?x=1": base + "/feature/2?x=1",
	} {
		rr := doReq(t, h, http.MethodGet, path, "", nil)
		if want == "" {
			if rr.Code != http.StatusOK {
				t.Errorf("%s = %d %q, want 200", path, rr.Code, rr.Header().Get("Location"))
			}
		} else if rr.Code != http.StatusFound || rr.Header().Get("Location") != want {
			t.Errorf("%s = %d %q, want 302 %q", path, rr.Code, rr.Header().Get("Location"), want)
		}
	}
	for _, path := range []string{base + "/bug/99", base + "/bug/0", base + "/bug/x", "/tasks/WL-99", "/tasks/nothing"} {
		if rr := doReq(t, h, http.MethodGet, path, "", nil); rr.Code != http.StatusNotFound {
			t.Errorf("%s = %d, want 404", path, rr.Code)
		}
	}
}

// TestDeployDependency walks a deployDependsOn edge through the API and the task
// page: the task stays ready and claimable, every dependency view says its
// merge is held, and the edge can be removed (WL-REQ-1901).
func TestDeployDependency(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	for _, title := range []string{"Uses the column", "Adds the column", "Third"} {
		createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": title, "priority": "medium", "kind": "chore"})
	}
	to := func(id string) model.EdgeInput { return model.EdgeInput{To: &id, Type: "deployDependsOn"} }
	for from, on := range map[string]string{"WL-1": "WL-2", "WL-2": "WL-3"} {
		if rr := doReq(t, h, "POST", "/api/v1/tasks/"+from+"/edges", token, to(on)); rr.Code != 201 {
			t.Fatalf("add edge: %d %s", rr.Code, rr.Body.String())
		}
	}

	if got := decodeMap(t, doReq(t, h, "GET", "/api/v1/tasks/WL-1", token, nil)); got["blocked"] != false || got["state"] != "ready" {
		t.Errorf("task = state %v blocked %v, want ready and not blocked", got["state"], got["blocked"])
	}
	var brief model.Brief
	decodeInto(t, doReq(t, h, "GET", "/api/v1/tasks/WL-1/brief", token, nil), &brief)
	if len(brief.OpenBlockers) != 0 || len(brief.MergeHeldBy) != 1 || brief.MergeHeldBy[0].ID != "WL-2" {
		t.Errorf("brief = open_blockers %+v merge_held_by %+v, want only WL-2 holding the merge", brief.OpenBlockers, brief.MergeHeldBy)
	}

	page := taskPageOf(t, h, token, "WL-1")
	if p := page.Prerequisites; p == nil || !slices.Equal(p.MergeHeldBy, []string{"WL-2"}) ||
		!slices.Equal(p.Candidates, []string{"WL-2", "WL-3"}) || p.Tree[0].Kinds != "deploy: holds the merge" {
		t.Errorf("prerequisites = %+v, want WL-2 holding the merge and both to start", p)
	}
	if page.DisplayState != "ready" || !slices.Equal(related(t, page, "deploys_after"), []string{"WL-2"}) {
		t.Errorf("state %q, deploys after %v; want ready, WL-2: a deploy edge blocks nothing", page.DisplayState, related(t, page, "deploys_after"))
	}
	if got := related(t, taskPageOf(t, h, token, "WL-3"), "deploys_before"); !slices.Equal(got, []string{"WL-2"}) {
		t.Errorf("WL-3 deploys before %v, want WL-2", got)
	}

	rr := doReq(t, h, "DELETE", "/api/v1/tasks/WL-1/edges", token, model.EdgeInput{To: to("WL-2").To, Type: "buildDependsOn"})
	if want := "it has deployDependsOn (--stage deploy)"; rr.Code != 404 || !strings.Contains(rr.Body.String(), want) {
		t.Errorf("unblock --stage build: %d %s, want 404 %q", rr.Code, rr.Body.String(), want)
	}
	if rr := doReq(t, h, "DELETE", "/api/v1/tasks/WL-1/edges", token, to("WL-2")); rr.Code != 204 {
		t.Fatalf("remove edge: %d %s", rr.Code, rr.Body.String())
	}
	if p := taskPageOf(t, h, token, "WL-1").Prerequisites; p != nil {
		t.Errorf("prerequisites = %+v after the edge is gone, want none", p)
	}
}

// TestDeployWarningShown: the task page and the task detail say when a task was
// deployed ahead of a prerequisite from another repo (WL-REQ-1901).
func TestDeployWarningShown(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	for _, title := range []string{"Uses the record", "Adds the record"} {
		createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": title, "priority": "medium", "kind": "chore"})
	}
	pre := "WL-2"
	if rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/edges", token, model.EdgeInput{To: &pre, Type: "deployDependsOn"}); rr.Code != 201 {
		t.Fatalf("add edge: %d %s", rr.Code, rr.Body.String())
	}
	var detail model.TaskDetail
	decodeInto(t, doReq(t, h, "GET", "/api/v1/tasks/WL-1", token, nil), &detail)
	if len(detail.DeployWarnings) != 0 {
		t.Errorf("warnings = %+v before anything is deployed", detail.DeployWarnings)
	}

	if err := st.Tx(t.Context(), func(tx *sql.Tx) error {
		now := st.Now()
		for id, repo := range map[string]string{"WL-1": "acme/app", "WL-2": "acme/infra"} {
			if _, err := store.AppendMainCommit(tx, repo, "sha", now); err != nil {
				return err
			}
			if err := store.InsertTaskCommit(tx, store.TaskCommit{TaskID: id, Repo: repo, SHA: "sha", Source: "marker", SeenAt: now}); err != nil {
				return err
			}
		}
		main, err := store.MainIDForSHA(tx, "acme/app", "sha")
		if err != nil {
			return err
		}
		return store.BumpEnvDeployGH(tx, now, "acme/app", "prod", *main)
	}); err != nil {
		t.Fatal(err)
	}
	decodeInto(t, doReq(t, h, "GET", "/api/v1/tasks/WL-1", token, nil), &detail)
	if want := (model.DeployWarning{Environment: "prod", ID: "WL-2", Title: "Adds the record", State: "ready"}); len(detail.DeployWarnings) != 1 || detail.DeployWarnings[0] != want {
		t.Errorf("warnings = %+v, want %+v", detail.DeployWarnings, want)
	}
	if got := taskPageOf(t, h, token, "WL-1").DeployWarnings; !slices.Equal(got, detail.DeployWarnings) {
		t.Errorf("the page's warnings = %+v, want the detail's %+v", got, detail.DeployWarnings)
	}
}
