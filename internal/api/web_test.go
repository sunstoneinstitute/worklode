package api_test

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// shellPage is the page the tests of the shared templ shell read. Any page
// still rendered through that shell will do.
const shellPage = "/intake"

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

// assertShell checks the structural markers every page rendered through the
// Page shell component (layout.templ) must carry: the skip link, the
// two-column shell frame, the one main landmark, and the shared stylesheet —
// see WL-REQ-331.
func assertShell(t *testing.T, body string) {
	t.Helper()
	for _, want := range []string{
		`<html lang="en">`,
		`href="#main-content"`,
		`class="shell"`,
		`<main id="main-content"`,
		`href="/assets/app.css?v=`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("page is missing shell marker %q", want)
		}
	}
	if got := strings.Count(body, `<main id="main-content"`); got != 1 {
		t.Errorf("main landmark count = %d, want 1", got)
	}
}

// mainContent returns the page's <main id="main-content"> region — the page's
// own content, excluding the shared shell chrome (top bar, brand, theme
// toggle, avatar). Honest-placeholder checks scope their "no fabricated
// affordance" assertions to this region: the shell legitimately carries a
// theme-toggle <button>, but a placeholder's content must still render no
// form or button that would imply an unbuilt workflow exists.
func mainContent(t *testing.T, body string) string {
	t.Helper()
	i := strings.Index(body, `<main id="main-content"`)
	if i < 0 {
		t.Fatalf("body has no <main id=\"main-content\"> region:\n%s", body)
	}
	rest := body[i:]
	j := strings.Index(rest, "</main>")
	if j < 0 {
		t.Fatalf("body has no closing </main>:\n%s", body)
	}
	return rest[:j]
}

// assertOneAriaCurrent checks exactly one nav item (primary or project-local)
// is marked as the current page — the shell's binding accessibility
// constraint: never zero, never two.
func assertOneAriaCurrent(t *testing.T, body string) {
	t.Helper()
	if got := strings.Count(body, `aria-current="page"`); got != 1 {
		t.Errorf(`aria-current="page" count = %d, want 1`, got)
	}
}

// assertNoAriaCurrent is the same invariant for a page that names no current
// destination: Reviews and Deliveries left the global list in WL-REQ-331,
// so their own page marks nothing. Never two, and never one it cannot
// justify.
func assertNoAriaCurrent(t *testing.T, body string) {
	t.Helper()
	if got := strings.Count(body, `aria-current="page"`); got != 0 {
		t.Errorf(`aria-current="page" count = %d, want 0 (this page is not a global destination)`, got)
	}
}

// navMarkers turns nav landmark labels into their opening-tag markers, for an
// ordered assertion.
func navMarkers(labels []string) []string {
	markers := make([]string, len(labels))
	for i, l := range labels {
		markers[i] = `<nav aria-label="` + l + `"`
	}
	return markers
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

// topbarRegion returns the <header class="topbar"> element's markup.
func topbarRegion(t *testing.T, body string) string {
	t.Helper()
	i := strings.Index(body, `<header class="topbar">`)
	if i < 0 {
		t.Fatalf("body has no topbar:\n%s", body)
	}
	rest := body[i:]
	j := strings.Index(rest, "</header>")
	if j < 0 {
		t.Fatalf("topbar not closed:\n%s", body)
	}
	return rest[:j]
}

// TestGlobalNavLivesInTheTopbar checks WL-REQ-331's one navigation row: the
// destinations render inside the top bar itself, between the brand — now a
// link to / — and the actor controls, and no second nav row survives between
// the header and the page shell.
func TestGlobalNavLivesInTheTopbar(t *testing.T) {
	t.Parallel()
	_, h, _ := newTestServer(t)
	body := doReq(t, h, "GET", shellPage, "", nil).Body.String()
	header := topbarRegion(t, body)
	assertOrder(t, header,
		`<a class="brand" href="/">`,
		`<nav aria-label="Primary"`, ">Ideas<", ">Knowledge<", "</nav>",
		`class="top-right"`, `id="theme"`, `class="avatar"`)
	if got := strings.Count(body, `<nav aria-label="Primary"`); got != 1 {
		t.Errorf("primary navigation count = %d, want 1", got)
	}
	assertOrder(t, body, `</header>`, `<div class="shell" data-global="true">`, `<main id="main-content"`)
}

// TestGlobalNavOrder checks the primary nav renders the five destinations in
// the exact order WL-REQ-331
// requires — Ideas, Intake, Projects, Tasks, Knowledge — and that Home,
// Reviews and Deliveries left the list (§1 amends WL-REQ-331's eight).
func TestGlobalNavOrder(t *testing.T) {
	t.Parallel()
	_, h, _ := newTestServer(t)
	body := doReq(t, h, "GET", shellPage, "", nil).Body.String()
	assertOrder(t, body, ">Ideas<", ">Intake<", ">Projects<", ">Tasks<", ">Knowledge<")
	for _, gone := range []string{">Home<", ">Reviews<", ">Deliveries<"} {
		if strings.Contains(topbarRegion(t, body), gone) {
			t.Errorf("global nav still carries the retired destination %s", gone)
		}
	}
}

func TestGlobalDestinations(t *testing.T) {
	t.Parallel()
	_, h, _ := newTestServer(t)

	for _, path := range []string{"/intake", "/reviews"} {
		t.Run(path, func(t *testing.T) {
			rr := doReq(t, h, "GET", path, "", nil)
			if rr.Code != http.StatusOK {
				t.Fatalf("%s status = %d, want 200; body %s", path, rr.Code, rr.Body.String())
			}
			body := rr.Body.String()
			assertShell(t, body)
			bodyContains(t, body, `<nav aria-label="Primary"`)
		})
	}
}

// TestKnowledgeIsTheDocumentCorpus checks the Knowledge destination is the
// document index rather than a placeholder: the primary nav links to /docs,
// which the SPA serves, and the rule's own spelling of the URL still resolves.
func TestKnowledgeIsTheDocumentCorpus(t *testing.T) {
	t.Parallel()
	_, h, _ := newTestServer(t)

	body := doReq(t, h, "GET", shellPage, "", nil).Body.String()
	bodyContains(t, body, `href="/docs"`)
	if strings.Contains(body, `href="/knowledge"`) {
		t.Error("primary nav still links Knowledge at the placeholder URL")
	}

	rr := doReq(t, h, "GET", "/knowledge", "", nil)
	if rr.Code != http.StatusFound || rr.Header().Get("Location") != "/docs" {
		t.Errorf("GET /knowledge = %d %q, want 302 to /docs", rr.Code, rr.Header().Get("Location"))
	}
}

// TestGlobalPlaceholdersAreHonest checks the not-yet-implemented global
// destinations name their owning spec and render no form, button, or fake
// state implying the workflow exists.
func TestGlobalPlaceholdersAreHonest(t *testing.T) {
	t.Parallel()
	_, h, _ := newTestServer(t)

	for _, tt := range []struct {
		path string
		want string
	}{
		{"/intake", "WL-REQ-342"},
	} {
		t.Run(tt.path, func(t *testing.T) {
			rr := doReq(t, h, "GET", tt.path, "", nil)
			if rr.Code != http.StatusOK {
				t.Fatalf("%s status = %d, want 200; body %s", tt.path, rr.Code, rr.Body.String())
			}
			body := rr.Body.String()
			bodyContains(t, body, tt.want)
			main := mainContent(t, body)
			for _, forbidden := range []string{"<form", "<button"} {
				if strings.Contains(main, forbidden) {
					t.Fatalf("%s unexpectedly renders %q in its main content:\n%s", tt.path, forbidden, body)
				}
			}
		})
	}
}

// TestReviewsPageListsAwaitingApprovals checks the Reviews destination is
// the real awaiting-approvals queue (WL-REQ-124), not a placeholder: a
// seeded PR-kind approval shows its title and entity id. The page marks no
// current destination — Reviews left the global list in WL-REQ-331.
func TestReviewsPageListsAwaitingApprovals(t *testing.T) {
	t.Parallel()
	st, h, _ := newTestServer(t)
	seedAwaitingPRApproval(t, st, "acme/site#7", "Fix the widget")

	rr := doReq(t, h, "GET", "/reviews", "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("reviews page status = %d, body %s", rr.Code, rr.Body.String())
	}
	body := rr.Body.String()
	bodyContains(t, body, "Fix the widget", "acme/site#7")
	assertNoAriaCurrent(t, body)
}

// TestReviewsPageRendersNonPRLanes: the queue is one page over every
// governed kind (WL-REQ-124). A deliverable row names its lane, and a lane
// with no designated revision is not offered a decide form — the store
// refuses that decide, and the page does not offer an act that can only 422.
func TestReviewsPageRendersNonPRLanes(t *testing.T) {
	t.Parallel()
	st, h, _ := newTestServer(t)
	seedAwaitingDeliverableLane(t, st, "Methodology", "methodology/science-lead")

	body := doReq(t, h, "GET", "/reviews", "", nil).Body.String()
	bodyContains(t, body, "Methodology", "methodology/science-lead",
		"No revision designated for review yet.", ">deliverable<")
	if strings.Contains(body, `value="approve"`) {
		t.Error("undesignated row must not offer a decide form")
	}
	assertNoAriaCurrent(t, body)
}

// TestReviewsPageDeliverableWithRevisionDecides: the same row, once a
// revision is designated, is decidable and addresses the deliverables page
// of its project (the deliverable declares no URL of its own).
func TestReviewsPageDeliverableWithRevisionDecides(t *testing.T) {
	t.Parallel()
	st, h, _ := newTestServer(t)
	seeded := seedDeliverableApproval(t, st, "Casualty dataset",
		"methodology/science-lead", "3")

	body := doReq(t, h, "GET", "/reviews", "", nil).Body.String()
	bodyContains(t, body, `value="approve"`,
		fmt.Sprintf("/approvals/%d/decide", seeded.ID),
		`href="/projects/`+seeded.ProjectID+`/deliverables"`, "version 3")
	if strings.Contains(body, "No revision designated for review yet.") {
		t.Error("a revision-bound row must keep its decide form")
	}
}

// TestReviewsPageDocRowLinksItsPage: a doc-kind row links to the cockpit
// page for that document, not out to GitHub.
func TestReviewsPageDocRowLinksItsPage(t *testing.T) {
	t.Parallel()
	st, h, _ := newTestServer(t)
	createProject(t, st, "proj")
	doc := seedDoc(t, st, store.DocInput{
		Project: "proj", Kind: "spec", Number: 29, Slug: "029-reviews",
		Body: docSpecBody, CreatedBy: "alice",
	})
	seedAwaitingApprovalRow(t, st, "doc", store.DocEntityID(doc.ID), "1", "alice")

	body := doReq(t, h, "GET", "/reviews", "", nil).Body.String()
	bodyContains(t, body, `href="/projects/proj/spec/29"`,
		string(doc.Title), ">doc<")
}

// TestReviewsPageEmptyIsHonest checks an empty queue states that honestly
// rather than showing a fabricated record.
func TestReviewsPageEmptyIsHonest(t *testing.T) {
	t.Parallel()
	_, h, _ := newTestServer(t)

	body := doReq(t, h, "GET", "/reviews", "", nil).Body.String()
	bodyContains(t, body, "No approvals are waiting.")
}

// TestShellReferencesHTMX asserts the shell references the self-hosted,
// dormant HTMX asset — no CDN, no hx-* behavior — and
// that /assets/htmx.min.js is served unauthenticated like the other assets.
func TestShellReferencesHTMX(t *testing.T) {
	t.Parallel()
	_, h, _ := newTestServer(t)
	body := doReq(t, h, "GET", shellPage, "", nil).Body.String()
	if !strings.Contains(body, `src="/assets/htmx.min.js?v=`) {
		t.Error("shell does not reference self-hosted HTMX")
	}
	rr := doReq(t, h, "GET", "/assets/htmx.min.js", "", nil)
	if rr.Code != 200 {
		t.Errorf("GET /assets/htmx.min.js = %d, want 200 (no auth redirect)", rr.Code)
	}
}

// TestShellReferencesThemeToggle asserts the shell wires the self-hosted
// theme toggle: it renders the #theme button, references /assets/theme.js, and
// that script is served unauthenticated like the other assets.
func TestShellReferencesThemeToggle(t *testing.T) {
	t.Parallel()
	_, h, _ := newTestServer(t)
	body := doReq(t, h, "GET", shellPage, "", nil).Body.String()
	if !strings.Contains(body, `id="theme"`) {
		t.Error("shell does not render the theme-toggle button")
	}
	if !strings.Contains(body, `src="/assets/theme.js?v=`) {
		t.Error("shell does not reference the self-hosted theme-toggle script")
	}
	rr := doReq(t, h, "GET", "/assets/theme.js", "", nil)
	if rr.Code != http.StatusOK {
		t.Errorf("GET /assets/theme.js = %d, want 200 (no auth redirect)", rr.Code)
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

func TestShellFingerprintsStylesheet(t *testing.T) {
	t.Parallel()
	_, h, _ := newTestServer(t)
	body := doReq(t, h, "GET", shellPage, "", nil).Body.String()
	const prefix = `href="/assets/app.css?v=`
	start := strings.Index(body, prefix)
	if start < 0 {
		t.Fatalf("shell has no fingerprinted stylesheet URL: %s", body)
	}
	version := body[start+len(prefix):]
	version = version[:strings.IndexByte(version, '"')]

	rr := doReq(t, h, "GET", "/assets/app.css?v="+version, "", nil)
	sum := sha256.Sum256(rr.Body.Bytes())
	if want := hex.EncodeToString(sum[:6]); version != want {
		t.Fatalf("stylesheet version = %q, want content fingerprint %q", version, want)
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

// TestEveryPageRendersTheShell sweeps every web page and asserts the
// unified frame: exactly one .shell grid, one main landmark, the page's exact
// set of nav landmarks in render order followed by the main landmark
// (Primary alone on global pages, Primary then Project on project pages,
// content always after both — WL-51's WCAG 2.4.1 fix, pinned per page), no nav landmark nested inside main content, and — on
// every page that names a current destination — exactly one
// aria-current="page". The task page and the new-task form name none (their
// left column marks nothing), and neither do Reviews and Deliveries, which
// left the destination list in WL-REQ-331; those assert zero.
func TestEveryPageRendersTheShell(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Swept task", "priority": "low", "kind": "chore",
	})

	global := []string{"Primary"}
	project := []string{"Primary", "Project"}
	pages := []struct {
		path       string
		navs       []string // every nav landmark's aria-label, in render order
		hasCurrent bool
	}{
		{"/intake", global, true},
		{"/reviews", global, false},
		{"/projects/proj/milestones", project, true},
		{"/projects/proj/reviews", project, true}, {"/projects/proj/decisions", project, true},
		{"/projects/proj/deliverables", project, true},
		{"/projects/proj/deliverables/new", project, true},
		{"/projects/proj/chore/1", project, false},
	}
	for _, page := range pages {
		t.Run(page.path, func(t *testing.T) {
			rr := doReq(t, h, "GET", page.path, "", nil)
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body %s", rr.Code, rr.Body.String())
			}
			body := rr.Body.String()
			if got := strings.Count(body, `<div class="shell"`); got != 1 {
				t.Errorf("shell count = %d, want 1", got)
			}
			if got := strings.Count(body, `<main id="main-content"`); got != 1 {
				t.Errorf("main landmark count = %d, want 1", got)
			}
			if got := strings.Count(body, "<nav aria-label="); got != len(page.navs) {
				t.Errorf("nav landmark count = %d, want %d (%v)", got, len(page.navs), page.navs)
			}
			for _, label := range page.navs {
				bodyContains(t, body, `<nav aria-label="`+label+`"`)
			}
			assertOrder(t, body, append(navMarkers(page.navs), `<main id="main-content"`)...)
			want := 0
			if page.hasCurrent {
				want = 1
			}
			if got := strings.Count(body, `aria-current="page"`); got != want {
				t.Errorf(`aria-current="page" count = %d, want %d`, got, want)
			}
			if main := mainContent(t, body); strings.Contains(main, "<nav") {
				t.Errorf("main content still contains a nav landmark:\n%s", main)
			}
		})
	}
}

func TestProjectSections(t *testing.T) {
	t.Parallel()
	st, h, _ := newTestServer(t)
	createProject(t, st, "proj")

	// Deliverables, Crew, Documents and Activity are absent on purpose: they
	// have their own pages (webform_test.go; the SPA serves the other three).
	sections := map[string]string{
		"reviews":   "WL-REQ-124",
		"decisions": "specs 025 and 029",
	}
	for section, want := range sections {
		t.Run(section, func(t *testing.T) {
			rr := doReq(t, h, "GET", "/projects/proj/"+section, "", nil)
			if rr.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200; body %s", rr.Code, rr.Body.String())
			}
			body := rr.Body.String()
			assertShell(t, body)
			assertOneAriaCurrent(t, body)
			bodyContains(t, body, "proj", want)
			main := mainContent(t, body)
			for _, forbidden := range []string{"<form", "<button"} {
				if strings.Contains(main, forbidden) {
					t.Fatalf("section %s unexpectedly renders %q in its main content:\n%s", section, forbidden, body)
				}
			}
		})
	}

	rr := doReq(t, h, "GET", "/projects/proj/nosuchsection", "", nil)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("unknown section status = %d, want 404; body %s", rr.Code, rr.Body.String())
	}

	rr = doReq(t, h, "GET", "/projects/nosuch/reviews", "", nil)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("unknown project section status = %d, want 404; body %s", rr.Code, rr.Body.String())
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
