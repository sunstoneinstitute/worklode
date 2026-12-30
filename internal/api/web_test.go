package api_test

import (
	"database/sql"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// bodyContains fails the test unless every want string appears in body,
// reporting all misses at once.
func bodyContains(t *testing.T, body string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(body, w) {
			t.Errorf("body missing %q\n--- body ---\n%s", w, body)
		}
	}
}

// assertOrder checks every string in want appears in body, in that order
// (each search starts after the previous match).
func assertOrder(t *testing.T, body string, want ...string) {
	t.Helper()
	pos := 0
	for _, w := range want {
		idx := strings.Index(body[pos:], w)
		if idx < 0 {
			t.Errorf("body missing %q after position %d, in expected order %v", w, pos, want)
			return
		}
		pos += idx + len(w)
	}
}

func TestAssetsServedWithoutAuth(t *testing.T) {
	t.Parallel()
	_, h, _ := newTestServer(t)

	for _, path := range []string{"/assets/app.css", "/assets/fonts/dm-sans-variable.ttf", "/assets/fonts/source-serif-4-variable.ttf", "/assets/fonts/dm-sans-OFL.txt", "/assets/fonts/source-serif-4-OFL.txt"} {
		rr := doReq(t, h, "GET", path, "", nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s status = %d, want 200", path, rr.Code)
		}
		if cc := rr.Header().Get("Cache-Control"); cc != "public, max-age=3600" {
			t.Errorf("%s Cache-Control = %q, want bounded public cache", path, cc)
		}
	}
}

// TestTailwindSourceNotServed asserts the Tailwind build source
// (internal/ui/styles/app.tailwind.css) is not reachable under /assets/ —
// it lives outside the embedded, served tree so un-minified build source is
// never exposed; only the generated internal/ui/assets/app.css is served.
func TestTailwindSourceNotServed(t *testing.T) {
	t.Parallel()
	_, h, _ := newTestServer(t)

	rr := doReq(t, h, "GET", "/assets/app.tailwind.css", "", nil)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body %s", rr.Code, rr.Body.String())
	}
}

// TestAppCSSContent checks the served stylesheet — built from internal/ui's
// design-system source (ported verbatim from the cockpit design prototype,
// docs/mockups/cockpit/index.html) — carries the brand palette, both the
// light and dark token blocks, and a sample of the shell/component rules.
func TestAppCSSContent(t *testing.T) {
	t.Parallel()
	_, h, _ := newTestServer(t)

	rr := doReq(t, h, "GET", "/assets/app.css", "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	if ct := rr.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/css") {
		t.Fatalf("content-type = %q, want text/css", ct)
	}
	css := rr.Body.String()
	for _, want := range []string{
		"#0E1937", "#F4F4F4", "#FAD604", "#266680", "#46C5DE",
		"prefers-color-scheme:dark", ":focus-visible", "--ink:", "--accent:",
		".topbar", "@media (max-width:1080px)",
		"max-width:880px", ".backlink",
	} {
		if !strings.Contains(css, want) {
			t.Errorf("stylesheet missing %q", want)
		}
	}
}

// TestUnknownProjectSection: an address under a project that names no page is
// a 404, not a page about nothing (WL-RULE-1306).
func TestUnknownProjectSection(t *testing.T) {
	t.Parallel()
	st, h, _ := newTestServer(t)
	createProject(t, st, "proj")
	if rr := doReq(t, h, "GET", "/projects/proj/nosuchsection", "", nil); rr.Code != http.StatusNotFound {
		t.Fatalf("unknown section status = %d, want 404; body %s", rr.Code, rr.Body.String())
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
