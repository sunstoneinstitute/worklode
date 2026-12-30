package api_test

// oldaddresses_test.go holds every address of the web interface that WL-REQ-1311
// retired to where it leads now (WL-RULE-1306): a bookmark, a link in a chat or
// a pull request keeps working.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestOldAddresses walks every web route of commit 4328efaa's routeGuards, the
// last one before the old pages were ported. "app" is the web app's shell, a
// path is a redirect there, "404" the error page or no answer at all, and
// "refused" a form's old target, which accepts nothing.
func TestOldAddresses(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	proj := seedProjectWithKey(t, st, "WL")
	createTaskViaAPI(t, h, token, map[string]any{"project": proj, "title": "A bug", "priority": "medium", "kind": "bug"})
	doc := createDocViaAPI(t, h, token, model.CreateDocInput{Project: proj, Kind: "spec", Slug: "t", Body: ruleDocV1})
	def, concept := "definition", "https://worklode.io/ns/concept/requirement"
	if rr := doReq(t, h, http.MethodPatch, "/api/v1/rules/WL-REQ-1", token,
		model.RuleMetaInput{Kind: &def, Concept: &concept}); rr.Code != http.StatusOK {
		t.Fatalf("set definition = %d %s", rr.Code, rr.Body)
	}

	routes := []struct{ pattern, address, now string }{
		{"GET /{$}", "/", "app"},
		{"POST /home/reviewed", "/home/reviewed", "refused"}, // POST /api/v1/home/reviewed
		{"GET /intake", "/intake", "/ideas"},
		{"GET /ideas", "/ideas", "app"},
		{"GET /ideas/new", "/ideas/new", "app"},
		{"GET /ideas/{ideaId}/edit", "/ideas/7/edit", "app"},
		{"GET /ideas/{ideaId}/intake", "/ideas/7/intake", "app"},
		{"GET /projects", "/projects", "app"},
		{"GET /projects/{projectId}/tasks", "/projects/wl/tasks", "app"},
		{"GET /tasks", "/tasks", "app"},
		{"GET /projects/{projectId}/crew", "/projects/wl/crew", "app"},
		{"GET /projects/{projectId}/documents", "/projects/wl/documents", "app"},
		{"GET /projects/{projectId}", "/projects/wl", "app"},
		{"GET /projects/{projectId}/rule/{n}/edit", "/projects/wl/rule/2/edit", "app"},
		{"GET /projects/{projectId}/reviews/{reviewId}", "/projects/wl/reviews/7", "app"},
		{"GET /projects/{id}/progress", "/projects/wl/progress", "app"},
		// What the Progress page's script fetched, never a page of its own.
		{"GET /projects/{id}/progress/events", "/projects/wl/progress/events", "404"},
		{"GET /projects/{id}/progress/spec/{doc}", "/projects/wl/progress/spec/1", "404"},
		{"GET /projects/{id}/progress/summary", "/projects/wl/progress/summary", "404"},
		{"POST /projects/{id}/progress/accept", "/projects/wl/progress/accept", "refused"},
		{"POST /projects/{id}/progress/plan", "/projects/wl/progress/plan", "refused"},
		{"POST /projects/{id}/progress/rally/add", "/projects/wl/progress/rally/add", "refused"},
		{"POST /projects/{id}/progress/rally/confirm", "/projects/wl/progress/rally/confirm", "refused"},
		{"POST /projects/{id}/progress/rally/discard", "/projects/wl/progress/rally/discard", "refused"},
		{"POST /projects/{id}/progress/merge", "/projects/wl/progress/merge", "refused"},
		{"POST /projects/{id}/tasks/publish", "/projects/wl/tasks/publish", "refused"},
		{"GET /projects/{id}/milestones", "/projects/wl/milestones", "app"},
		{"POST /projects/{id}/milestones/{mid}/references", "/projects/wl/milestones/1/references", "refused"},
		{"GET /projects/{id}/deliverables", "/projects/wl/deliverables", "app"},
		{"GET /projects/{id}/deliverables/new", "/projects/wl/deliverables/new", "app"},
		{"POST /projects/{id}/deliverables", "/projects/wl/deliverables", "refused"},
		{"POST /deliverables/{id}/report", "/deliverables/WL-DEL-1/report", "refused"},
		{"GET /projects/{id}/deleted", "/projects/wl/deleted", "app"},
		{"POST /projects/{id}/deleted/tasks/restore", "/projects/wl/deleted/tasks/restore", "refused"},
		{"POST /projects/{id}/deleted/docs/restore", "/projects/wl/deleted/docs/restore", "refused"},
		{"POST /preview", "/preview", "refused"},
		{"GET /projects/{id}/{section}", "/projects/wl/reviews", "app"},
		{"GET /projects/{id}/{section}", "/projects/wl/decisions", "app"},
		{"GET /projects/{id}/{section}", "/projects/wl/activity", "app"},
		{"GET /projects/{id}/{section}", "/projects/wl/nosuchsection", "404"},
		{"GET /inbox", "/inbox", "app"},
		{"GET /reviews", "/reviews", "app"},
		{"GET /approvals/{id}", "/approvals/7", "app"},
		{"GET /deliveries", "/deliveries", "app"},
		{"GET /knowledge", "/knowledge", "/docs"},
		{"GET /tasks/{id}", "/tasks/WL-1", "/projects/wl/bug/1"},
		{"GET /tasks/{id}/activity/events", "/tasks/WL-1/activity/events", "404"}, // the task page's stream
		{"GET /docs", "/docs", "app"},
		{"GET /docs/{id}", "/docs/WL-SPEC-1", "/projects/wl/spec/1"},
		// A database id was a page only for a document with no number.
		{"GET /docs/{id}", fmt.Sprintf("/docs/%d", doc.ID), "404"},
		{"GET /docs/{id}", "/docs/WL-SPEC-1?v=1", "/projects/wl/spec/1/1"},
		{"GET /docs/versions/{id}/{n}", fmt.Sprintf("/docs/versions/%d/1", doc.ID), "/projects/wl/spec/1/1"},
		{"GET /docs/ref/{ref...}", "/docs/ref/WL-SPEC-1", "/projects/wl/spec/1"},
		{"GET /projects/{proj}/rule/{n}", "/projects/wl/rule/2", "app"},
		{"GET /projects/{proj}/rule/{n}/{ver}", "/projects/wl/rule/2/1", "app"},
		{"POST /projects/{id}/rule/{n}/accept", "/projects/wl/rule/2/accept", "refused"},
		{"GET /projects/{proj}/term/{slug}", "/projects/wl/term/one", "app"},
		{"GET /projects/{proj}/{kind}/{n}", "/projects/wl/spec/1", "app"},
		{"GET /projects/{proj}/{kind}/{n}", "/projects/wl/bug/1", "app"},
		{"GET /projects/{proj}/{kind}/{n}/{ver}", "/projects/wl/spec/1/1", "app"},
		{"GET /projects/{proj}/{kind}/{n}/{ver}", "/projects/wl/spec/1/edit", "app"},
		{"GET /rules/{ref}", "/rules/WL-REQ-2", "/projects/wl/rule/2"},
		{"GET /{ref}", "/WL-1", "/projects/wl/bug/1"},
		{"GET /{ref}", "/WL-SPEC-1", "/projects/wl/spec/1"},
		{"GET /{ref}", "/WL-REQ-2", "/projects/wl/rule/2"},
		{"GET /drift", "/drift", "app"},
		{"POST /approvals/{id}/decide", "/approvals/7/decide", "refused"},
		{"POST /approvals/{id}/note", "/approvals/7/note", "refused"},
		{"GET /assets/", "/assets/app.css", "404"},
	}

	// The old server's own routing: an address must be one its pattern matched.
	old := http.NewServeMux()
	seen := map[string]bool{}
	for _, r := range routes {
		if !seen[r.pattern] {
			seen[r.pattern] = true
			old.Handle(r.pattern, http.NotFoundHandler())
		}
	}
	const oldWebRoutes = 60
	if len(seen) != oldWebRoutes {
		t.Errorf("the table names %d old routes, want all %d", len(seen), oldWebRoutes)
	}

	for _, r := range routes {
		method, _, _ := strings.Cut(r.pattern, " ")
		if _, matched := old.Handler(httptest.NewRequest(method, r.address, nil)); matched != r.pattern {
			t.Errorf("%s %s was served by %q, not %q", method, r.address, matched, r.pattern)
		}
		rr := doReq(t, h, method, r.address, "", nil)
		switch r.now {
		case "app":
			assertAppShell(t, h, r.address)
		case "404":
			if rr.Code != http.StatusNotFound {
				t.Errorf("GET %s = %d, want 404", r.address, rr.Code)
			}
		case "refused":
			if rr.Code != http.StatusNotFound && rr.Code != http.StatusMethodNotAllowed {
				t.Errorf("POST %s = %d, want nothing there to accept it", r.address, rr.Code)
			}
		default:
			if got := rr.Header().Get("Location"); rr.Code != http.StatusFound || got != r.now {
				t.Errorf("GET %s = %d %q, want 302 %q", r.address, rr.Code, got, r.now)
			}
			assertAppShell(t, h, r.now)
		}
	}
}
