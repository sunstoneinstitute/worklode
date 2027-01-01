package hooks_test

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/hooks"
	"github.com/sunstoneinstitute/worklode/internal/store"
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

// TestReviewOnGitHub: a review says what it says until it is dismissed, also when the
// delivery of it comes after that, and an App is nobody who may write.
func TestReviewOnGitHub(t *testing.T) {
	e := newEnv(t)
	for i, tc := range []struct{ login, kind, action, state, want string }{
		{"ann", "User", "submitted", "changes_requested", "changes_requested unknown"},
		{"ann", "User", "dismissed", "dismissed", "dismissed unknown"},
		{"ann", "User", "submitted", "changes_requested", "dismissed unknown"},
		{"bot[bot]", "Bot", "submitted", "changes_requested", "changes_requested false"},
	} {
		body, err := json.Marshal(map[string]any{"action": tc.action, "repository": map[string]any{"full_name": demoRepo},
			"pull_request": map[string]any{"number": 42}, "review": map[string]any{"state": tc.state,
				"submitted_at": "2026-12-01T10:00:00Z", "user": map[string]any{"login": tc.login, "type": tc.kind}}})
		if err != nil {
			t.Fatal(err)
		}
		if rr := deliverBody(t, e.h, "pull_request_review", fmt.Sprint("d-", i), body); rr.Code/100 != 2 {
			t.Fatalf("%s = %d %s", tc.action, rr.Code, rr.Body.String())
		}
		if got := e.rawQueryString(t, `SELECT state || ' ' || coalesce(writer::text, 'unknown') FROM github_reviews WHERE reviewer = $1`, tc.login); got != tc.want {
			t.Errorf("%s by %s: %q, want %q", tc.action, tc.login, got, tc.want)
		}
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

// TestLandingDropped: what GitHub says about auto-merge and the merge queue reaches
// the landing Worklode asked for, when it is about the same commit (WL-REQ-1777).
func TestLandingDropped(t *testing.T) {
	e := newEnv(t)
	deliverOK(t, e, "pull_request", "d-open", "pull_request_opened.json")
	if err := e.st.SettleLanding(t.Context(), store.GateLanding{Repo: demoRepo, Number: 42, HeadSHA: prHeadSHA, BaseRef: "main"},
		"enqueue", "ok", "", nil); err != nil {
		t.Fatal(err)
	}
	n := 0
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	deliver := func(event, action, reason, sha string) {
		t.Helper()
		n++
		object := map[string]any{"number": 42, "state": "open", "updated_at": at,
			"head": map[string]any{"ref": "WL-1-x", "sha": sha}, "base": map[string]any{"ref": "main"}}
		if event == "merge_group" {
			object = map[string]any{"head_sha": sha, "base_sha": prHeadSHA, "head_ref": "refs/heads/gh-readonly-queue/main/pr-42-" + prHeadSHA}
		}
		body, err := json.Marshal(map[string]any{"action": action, "reason": reason, event: object,
			"repository": map[string]any{"full_name": demoRepo}})
		if err != nil {
			t.Fatal(err)
		}
		if rr := deliverBody(t, e.h, event, fmt.Sprintf("d-%d", n), body); rr.Code/100 != 2 {
			t.Fatalf("%s.%s = %d %s", event, action, rr.Code, rr.Body.String())
		}
	}
	want := func(when string, queued bool, dropped string) {
		t.Helper()
		got, err := e.st.LandingAsked(t.Context(), demoRepo, 42, prHeadSHA, time.Now().Add(time.Hour))
		if err != nil || got != (store.AskedLanding{Op: "enqueue", Dropped: dropped, Queued: queued}) {
			t.Errorf("%s: %+v, %v, want queued %v, dropped %q", when, got, err, queued, dropped)
		}
	}
	entry, next := strings.Repeat("e", 40), strings.Repeat("f", 40)
	deliver("merge_group", "checks_requested", "", entry)
	want("queued", true, "")
	deliver("merge_group", "destroyed", "invalidated", entry)
	want("the entry ahead left the queue", true, "")
	deliver("merge_group", "checks_requested", "", next)
	deliver("merge_group", "destroyed", "dequeued", next)
	want("its entry is gone", false, "")
	deliver("pull_request", "dequeued", "CI_FAILURE", prHeadSHA)
	want("its checks failed", false, "CI_FAILURE")
	deliver("pull_request", "dequeued", "", prHeadSHA)
	want("the sync saw it too", false, "CI_FAILURE")
	deliver("pull_request", "enqueued", "", prHeadSHA)
	want("added again", false, "")
	deliver("merge_group", "checks_requested", "", entry)
	deliver("pull_request", "dequeued", "", prHeadSHA)
	want("no reason given", false, store.LandingDropUnknown)
	deliver("pull_request", "auto_merge_enabled", "", prHeadSHA)
	want("armed by hand", false, "")
	deliver("pull_request", "auto_merge_disabled", "", prHeadSHA)
	want("disarmed by hand", false, store.LandingDisarmed)
	deliver("pull_request", "auto_merge_enabled", "", prHeadSHA)
	deliver("pull_request", "auto_merge_disabled", "", next)
	want("disarmed by a push", false, "")
	deliver("pull_request", "dequeued", "MERGE", prHeadSHA)
	want("it merges", false, "")
	deliver("pull_request", "dequeued", "ALREADY_MERGED", prHeadSHA)
	want("it has merged", false, "")

	// What happened before arrives late.
	deliver("merge_group", "checks_requested", "", strings.Repeat("d", 40))
	at = at.Add(time.Minute)
	deliver("pull_request", "dequeued", "CI_FAILURE", prHeadSHA)
	at = at.Add(-time.Minute)
	deliver("pull_request", "enqueued", "", prHeadSHA)
	want("a late enqueued", false, "CI_FAILURE")
	at = at.Add(2 * time.Minute)
	deliver("pull_request", "enqueued", "", prHeadSHA)
	deliver("merge_group", "checks_requested", "", strings.Repeat("c", 40))
	at = at.Add(-time.Minute)
	deliver("pull_request", "dequeued", "CI_FAILURE", prHeadSHA)
	want("a late dequeued", true, "")
}
