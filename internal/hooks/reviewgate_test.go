package hooks_test

import (
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/hooks"
)

// TestPullRequestBaseAndDraft: the review gate reads the base branch and the draft
// flag of a pull request, so each delivery that changes one stores it, a late one
// does not undo it, and what the server read from GitHub itself counts as one
// (WL-REQ-1777).
func TestPullRequestBaseAndDraft(t *testing.T) {
	e := newEnv(t)
	sha := strings.Repeat("a", 40)
	object := func(minute int, base string, draft bool) map[string]any {
		return map[string]any{"number": 9, "state": "open", "title": "t", "draft": draft,
			"updated_at": time.Date(2026, 12, 1, 10, minute, 0, 0, time.UTC),
			"head":       map[string]any{"ref": "side", "sha": sha}, "base": map[string]any{"ref": base}}
	}
	want := func(when, base string, draft bool) {
		t.Helper()
		pr, err := e.st.GetPR(t.Context(), demoRepo, 9)
		if err != nil {
			t.Fatal(err)
		}
		if pr.BaseRef != base || pr.Draft != draft || pr.HeadSHA != sha {
			t.Errorf("%s: base %q draft %v head %q, want %q %v", when, pr.BaseRef, pr.Draft, pr.HeadSHA, base, draft)
		}
	}
	for i, step := range []struct {
		action, base string
		draft        bool
	}{
		{"opened", "main", true},
		{"ready_for_review", "main", false},
		{"edited", "release", false},
		{"converted_to_draft", "release", true},
	} {
		body, err := json.Marshal(map[string]any{"action": step.action, "repository": map[string]any{"full_name": demoRepo},
			"pull_request": object(i, step.base, step.draft)})
		if err != nil {
			t.Fatal(err)
		}
		if rr := deliverBody(t, e.h, "pull_request", "d-"+step.action, body); rr.Code/100 != 2 {
			t.Fatalf("%s = %d %s", step.action, rr.Code, rr.Body.String())
		}
		want(step.action, step.base, step.draft)
	}
	late, _ := json.Marshal(map[string]any{"action": "ready_for_review", "repository": map[string]any{"full_name": demoRepo},
		"pull_request": object(1, "main", false)})
	deliverBody(t, e.h, "pull_request", "d-late", late)
	want("a late delivery", "release", true)

	if err := hooks.Observe(t.Context(), e.st, slog.Default(), nil, "observed-1", demoRepo, "pull_request", "edited", object(10, "main", false)); err != nil {
		t.Fatal(err)
	}
	want("read from GitHub", "main", false)
	if got := e.rawQueryString(t, `SELECT source || ' ' || type FROM events WHERE external_id = 'observed-1' AND applied_at IS NOT NULL`); got != "system pull_request.edited" {
		t.Errorf("event = %q, want a system one: GitHub sent no such delivery", got)
	}
}

// TestMergeGroupHead: a merge queue entry keeps the head its pull request had when it
// was queued, whatever is pushed later.
func TestMergeGroupHead(t *testing.T) {
	e := newEnv(t)
	head := func() string {
		return e.rawQueryString(t, `SELECT coalesce(pr_head_sha, '') FROM github_merge_groups WHERE repo = $1`, demoRepo)
	}
	deliverOK(t, e, "pull_request", "d-open", "pull_request_opened.json")
	deliverOK(t, e, "merge_group", "d-mg", "merge_group_checks_requested.json")
	if got := head(); got != prHeadSHA {
		t.Fatalf("head = %q, want %q", got, prHeadSHA)
	}
	body, _ := json.Marshal(map[string]any{"action": "synchronize", "repository": map[string]any{"full_name": demoRepo},
		"pull_request": map[string]any{"number": 42, "state": "open", "updated_at": "2026-12-01T10:00:00Z",
			"head": map[string]any{"ref": "WL-1-x", "sha": strings.Repeat("9", 40)}, "base": map[string]any{"ref": "main"}}})
	deliverBody(t, e.h, "pull_request", "d-push", body)
	deliverOK(t, e, "merge_group", "d-mg-again", "merge_group_checks_requested.json")
	if got := head(); got != prHeadSHA {
		t.Errorf("head after a push = %q, want the queued %q", got, prHeadSHA)
	}
}
