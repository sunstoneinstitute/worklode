package api_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// secondActor creates another agent actor and returns a bearer token for it.
func secondActor(t *testing.T, st *store.Store, id string) string {
	t.Helper()
	return seedActor(t, st, id, "agent", id, false)
}

// moveToReview transitions a task from in_progress to in_review via the store,
// simulating the PR-open transition.
func moveToReview(t *testing.T, st *store.Store, taskID string) {
	t.Helper()
	_, _, err := st.RecordEvent(context.Background(), "github", "to-review-"+taskID, "task.review", nil,
		func(tx *sql.Tx, eventID int64) error {
			return store.Transition(tx, st.Now(), taskID, "in_progress", "in_review", eventID)
		})
	if err != nil {
		t.Fatalf("move %s to in_review: %v", taskID, err)
	}
}

// moveTo drives one legal transition on taskID directly through the store,
// for states the HTTP API has no endpoint for (the delivery states).
func moveTo(t *testing.T, st *store.Store, taskID, from, to string) {
	t.Helper()
	_, _, err := st.RecordEvent(context.Background(), "github", "to-"+to+"-"+taskID, "task.transition", nil,
		func(tx *sql.Tx, eventID int64) error {
			return store.Transition(tx, st.Now(), taskID, from, to, eventID)
		})
	if err != nil {
		t.Fatalf("move %s %s -> %s: %v", taskID, from, to, err)
	}
}

func TestSlugifyTitle(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in, want string
	}{
		{"Fix the: Thing!!", "fix-the-thing"},
		{"simple", "simple"},
		{"  spaces  everywhere  ", "spaces-everywhere"},
		{"UPPER Case 123", "upper-case-123"},
		{"!!!", "task"},
		{"", "task"},
		{"æøå unicode überschrift", "unicode-berschrift"},
		{"a very long title that goes on and on and on and on and on", "a-very-long-title-that-goes-on-and-on-an"},
		{"ends-with-punctuation---", "ends-with-punctuation"},
	}
	for _, tc := range cases {
		if got := api.SlugifyTitle(tc.in); got != tc.want {
			t.Errorf("SlugifyTitle(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if got := api.SlugifyTitle(tc.in); len(got) > 40 {
			t.Errorf("SlugifyTitle(%q) = %q, longer than 40 chars", tc.in, got)
		}
	}
}

// TestClaimBranchTemplate checks Config.BranchTemplate (LODE_BRANCH_TEMPLATE)
// reaches the branch both claim endpoints hand out. The claim-next leg is
// what pins the wire field down: under a default-template server the CLI's
// fallback reconstruction is indistinguishable from the server's branch.
//
// Not t.Parallel(): NewServer installs Config.BranchTemplate via the same
// process-global store.SetBranchTemplate that internal/store's
// branchname_test.go guards, and this is the one test in the package that
// installs a non-default template — every other test's NewServer call resets
// it to default, which would otherwise race this test's own assertion
// (WL-438).
func TestClaimBranchTemplate(t *testing.T) {
	t.Cleanup(func() { store.SetBranchTemplate("") })
	st := newTestStore(t)
	token := seedActor(t, st, "alice", "human", "Alice", true)
	h, _, err := api.NewServer(st, api.Config{BranchTemplate: "team/{{ .id }}-{{ .slug }}"})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Fix the: Thing!!", "priority": "high", "kind": "bug",
	})

	rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/claim", token, map[string]any{"worktree": "host:/wt-1"})
	if rr.Code != http.StatusOK {
		t.Fatalf("claim status = %d, body %s", rr.Code, rr.Body.String())
	}
	if got := decodeMap(t, rr)["branch"]; got != "team/WL-1-fix-the-thing" {
		t.Fatalf("branch = %v, want team/WL-1-fix-the-thing", got)
	}

	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Ship the other thing", "priority": "high", "kind": "bug",
	})
	rr = doReq(t, h, "POST", "/api/v1/tasks/claim-next", token, map[string]any{
		"project": "proj", "worktree": "host:/wt-2",
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("claim-next status = %d, body %s", rr.Code, rr.Body.String())
	}
	pick, ok := decodeMap(t, rr)["task"].(map[string]any)
	if !ok {
		t.Fatalf("claim-next task missing: %s", rr.Body.String())
	}
	if pick["branch"] != "team/WL-2-ship-the-other-thing" {
		t.Fatalf("claim-next branch = %v, want team/WL-2-ship-the-other-thing", pick["branch"])
	}
}

func TestNewServerRejectsBadBranchTemplate(t *testing.T) {
	t.Parallel()
	t.Cleanup(func() { store.SetBranchTemplate("") })
	st := newTestStore(t)
	for _, tmpl := range []string{"{{ .slug }}", "{{ .id ", "{{ .id }} {{ .slug }}"} {
		if _, _, err := api.NewServer(st, api.Config{BranchTemplate: tmpl}); err == nil {
			t.Errorf("NewServer accepted invalid branch template %q", tmpl)
		}
	}
}

func TestClaim(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Fix the: Thing!!", "priority": "high", "kind": "bug",
	})

	rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/claim", token, map[string]any{"worktree": "host:/wt-1"})
	if rr.Code != http.StatusOK {
		t.Fatalf("claim status = %d, body %s", rr.Code, rr.Body.String())
	}
	got := decodeMap(t, rr)
	if got["branch"] != "WL-1-fix-the-thing" {
		t.Fatalf("branch = %v, want WL-1-fix-the-thing", got["branch"])
	}
	lease, ok := got["lease"].(map[string]any)
	if !ok {
		t.Fatalf("lease missing: %v", got)
	}
	if lease["task_id"] != "WL-1" || lease["actor_id"] != "alice" || lease["worktree"] != "host:/wt-1" {
		t.Fatalf("lease = %v", lease)
	}
	for _, k := range []string{"acquired_at", "renewed_at", "expires_at"} {
		if s, _ := lease[k].(string); s == "" {
			t.Errorf("lease.%s missing or empty", k)
		}
	}

	// Task moved to in_progress.
	rr = doReq(t, h, "GET", "/api/v1/tasks/WL-1", token, nil)
	if got := decodeMap(t, rr); got["state"] != "in_progress" {
		t.Fatalf("state after claim = %v, want in_progress", got["state"])
	}
}

func TestClaimConflict(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Contested", "priority": "high", "kind": "feature",
	})
	bobToken := secondActor(t, st, "bob")

	rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/claim", token, map[string]any{"worktree": "host:/wt-1"})
	if rr.Code != http.StatusOK {
		t.Fatalf("first claim status = %d, body %s", rr.Code, rr.Body.String())
	}

	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-1/claim", bobToken, map[string]any{"worktree": "host:/wt-2"})
	if rr.Code != http.StatusConflict {
		t.Fatalf("second claim status = %d, want 409; body %s", rr.Code, rr.Body.String())
	}
	got := decodeMap(t, rr)
	if got["error"] != "task already leased" {
		t.Fatalf("error = %v, want task already leased", got["error"])
	}
	holder, ok := got["holder"].(map[string]any)
	if !ok {
		t.Fatalf("holder missing: %v", got)
	}
	if holder["actor_id"] != "alice" {
		t.Fatalf("holder.actor_id = %v, want alice", holder["actor_id"])
	}
	if s, _ := holder["expires_at"].(string); s == "" {
		t.Fatalf("holder.expires_at missing: %v", holder)
	}
}

func TestClaimErrors(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Blocker", "priority": "high", "kind": "feature"})
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Blocked", "priority": "high", "kind": "feature"})
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Draft", "priority": "low", "kind": "chore", "draft": true})

	rr := doReq(t, h, "POST", "/api/v1/tasks/WL-2/edges", token, map[string]any{"to": "WL-1", "type": "dependsOn"})
	if rr.Code != http.StatusCreated {
		t.Fatalf("add edge status = %d", rr.Code)
	}

	cases := []struct {
		name, path string
		body       map[string]any
		want       int
	}{
		{"blocked task", "/api/v1/tasks/WL-2/claim", map[string]any{"worktree": "host:/wt"}, 409},
		{"draft task", "/api/v1/tasks/WL-3/claim", map[string]any{"worktree": "host:/wt"}, 422},
		{"unknown task", "/api/v1/tasks/WL-99/claim", map[string]any{"worktree": "host:/wt"}, 404},
		{"missing worktree", "/api/v1/tasks/WL-1/claim", map[string]any{}, 400},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rr := doReq(t, h, "POST", tc.path, token, tc.body)
			if rr.Code != tc.want {
				t.Fatalf("status = %d, want %d; body %s", rr.Code, tc.want, rr.Body.String())
			}
		})
	}
}

func TestRenewRelease(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Work", "priority": "high", "kind": "feature"})

	rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/claim", token, map[string]any{"worktree": "host:/wt-1"})
	if rr.Code != http.StatusOK {
		t.Fatalf("claim status = %d, body %s", rr.Code, rr.Body.String())
	}

	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-1/renew", token, map[string]any{"ttl_seconds": 3600})
	if rr.Code != http.StatusOK {
		t.Fatalf("renew status = %d, body %s", rr.Code, rr.Body.String())
	}
	lease := decodeMap(t, rr)
	if lease["task_id"] != "WL-1" || lease["actor_id"] != "alice" {
		t.Fatalf("renew lease = %v", lease)
	}
	if s, _ := lease["expires_at"].(string); s == "" {
		t.Fatalf("renew expires_at missing: %v", lease)
	}

	// A non-holder cannot renew.
	bobToken := secondActor(t, st, "bob")
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-1/renew", bobToken, nil)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("non-holder renew status = %d, want 404", rr.Code)
	}

	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-1/release", token, nil)
	if rr.Code != http.StatusNoContent {
		t.Fatalf("release status = %d, body %s", rr.Code, rr.Body.String())
	}
	// Task went back to ready; lease is gone.
	rr = doReq(t, h, "GET", "/api/v1/tasks/WL-1", token, nil)
	if got := decodeMap(t, rr); got["state"] != "ready" {
		t.Fatalf("state after release = %v, want ready", got["state"])
	}
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-1/renew", token, nil)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("renew after release status = %d, want 404", rr.Code)
	}
}

func TestDone(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Ship it", "priority": "high", "kind": "feature"})

	rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/claim", token, map[string]any{"worktree": "host:/wt-1"})
	if rr.Code != http.StatusOK {
		t.Fatalf("claim status = %d, body %s", rr.Code, rr.Body.String())
	}
	moveToReview(t, st, "WL-1")

	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-1/state", token, map[string]any{"state": "merged"})
	if rr.Code != http.StatusOK {
		t.Fatalf("done status = %d, body %s", rr.Code, rr.Body.String())
	}
	if got := decodeMap(t, rr); got["state"] != "merged" {
		t.Fatalf("state = %v, want merged", got["state"])
	}

	// The active lease was auto-released in the same transaction.
	if _, err := st.ActiveLease(context.Background(), "WL-1"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("active lease after done: err = %v, want ErrNotFound", err)
	}
}

// TestLeaseLastsUntilManualClose: a task that declares merge keeps its lease
// and worktree through review, and only the close ends it (WL-REQ-136).
func TestLeaseLastsUntilManualClose(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	if err := st.AddRepo(context.Background(), "proj", "acme/widgets"); err != nil {
		t.Fatal(err)
	}
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Ship it", "priority": "high", "kind": "feature"})
	do := func(path string, body any) {
		t.Helper()
		if rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/"+path, token, body); rr.Code != http.StatusOK {
			t.Fatalf("%s status = %d, body %s", path, rr.Code, rr.Body.String())
		}
	}
	do("claim", map[string]any{"worktree": "host:/wt-1"})
	refs, err := st.EffectiveDeclaration(context.Background(), "WL-1")
	if err != nil || !slices.Equal(refs, []string{model.DoneMerge}) {
		t.Fatalf("declaration = %v, %v; want merge", refs, err)
	}

	if rr := doReq(t, h, "PATCH", "/api/v1/tasks/WL-1", token, map[string]any{"state": "in_review"}); rr.Code != http.StatusOK {
		t.Fatalf("submit status = %d, body %s", rr.Code, rr.Body.String())
	}
	if l, err := st.ActiveLease(context.Background(), "WL-1"); err != nil || l.Worktree != "host:/wt-1" {
		t.Fatalf("lease in review = %+v, %v; want the claimed worktree's", l, err)
	}
	do("state", map[string]any{"state": "merged"})
	if _, err := st.ActiveLease(context.Background(), "WL-1"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("lease after the close: err = %v, want ErrNotFound", err)
	}
}

// TestDoneWithoutReview covers the two direct-to-main jumps the state machine
// allows. Not every task earns a review, and one that is not code at all — an
// admin UI change, a CMS edit — has no webhook to report a delivery, so a
// manual done is its only close.
func TestDoneWithoutReview(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "From ready", "priority": "high", "kind": "chore"})
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "From in progress", "priority": "high", "kind": "chore"})

	// ready -> merged, no claim and no review in between.
	rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/state", token, map[string]any{"state": "merged"})
	if rr.Code != http.StatusOK {
		t.Fatalf("done from ready status = %d, want 200; body %s", rr.Code, rr.Body.String())
	}
	if got := decodeMap(t, rr); got["state"] != "merged" {
		t.Fatalf("state = %v, want merged", got["state"])
	}

	// in_progress -> merged, and the claim's lease closes with it.
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-2/claim", token, map[string]any{"worktree": "host:/wt-2"})
	if rr.Code != http.StatusOK {
		t.Fatalf("claim status = %d", rr.Code)
	}
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-2/state", token, map[string]any{"state": "merged"})
	if rr.Code != http.StatusOK {
		t.Fatalf("done from in_progress status = %d, want 200; body %s", rr.Code, rr.Body.String())
	}
	if got := decodeMap(t, rr); got["state"] != "merged" {
		t.Fatalf("state = %v, want merged", got["state"])
	}
	if _, err := st.ActiveLease(context.Background(), "WL-2"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("active lease after done: err = %v, want ErrNotFound", err)
	}
}

// TestDoneBadStates: with the from-state read at transition time,
// the guard in store.Transition is the whole gate. A draft has not been published, and a
// task already closed has nowhere left to go.
func TestDoneBadStates(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Still a draft", "priority": "high", "kind": "feature", "draft": true})
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Closed already", "priority": "high", "kind": "feature"})

	// From draft: 422. Publish it first.
	rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/state", token, map[string]any{"state": "merged"})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("done from draft status = %d, want 422; body %s", rr.Code, rr.Body.String())
	}
	// From abandoned: 422. Closed is closed; reopen is the way back.
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-2/abandon", token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("abandon status = %d", rr.Code)
	}
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-2/state", token, map[string]any{"state": "merged"})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("done from abandoned status = %d, want 422", rr.Code)
	}
	// Unknown task: 404.
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-99/state", token, map[string]any{"state": "merged"})
	if rr.Code != http.StatusNotFound {
		t.Fatalf("done unknown task status = %d, want 404", rr.Code)
	}
}

// TestSetStateRejectsStatesWithTheirOwnEndpoint: the endpoint takes the four
// delivery states and nothing else. abandoned and ready are legal moves in the
// store's table, but they belong to abandon and reopen, which do more than
// write the state — so they must not be reachable here.
func TestSetStateRejectsStatesWithTheirOwnEndpoint(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Ship it", "priority": "high", "kind": "feature"})

	for _, state := range []string{"abandoned", "ready", "in_progress", "banana", ""} {
		rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/state", token, map[string]any{"state": state})
		if rr.Code != http.StatusUnprocessableEntity {
			t.Fatalf("set state %q status = %d, want 422; body %s", state, rr.Code, rr.Body.String())
		}
		if !strings.Contains(rr.Body.String(), "deployed_prod") {
			t.Errorf("set state %q body %s does not name the valid states", state, rr.Body.String())
		}
	}
}

// TestSetStateWalksTheDeliveryStates: the three states past merged are
// reachable by hand, and the store's transition table is still the whole gate
// on which of them a given task may reach next.
func TestSetStateWalksTheDeliveryStates(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Ship it", "priority": "high", "kind": "feature"})
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Release it", "priority": "high", "kind": "feature"})

	for _, state := range []string{"merged", "deployed_dev", "deployed_prod"} {
		rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/state", token, map[string]any{"state": state})
		if rr.Code != http.StatusOK {
			t.Fatalf("set state %s status = %d, body %s", state, rr.Code, rr.Body.String())
		}
		if got := decodeMap(t, rr); got["state"] != state {
			t.Fatalf("state = %v, want %s", got["state"], state)
		}
	}
	// released is the other terminal, reached from merged on a release repo.
	for _, state := range []string{"merged", "released"} {
		rr := doReq(t, h, "POST", "/api/v1/tasks/WL-2/state", token, map[string]any{"state": state})
		if rr.Code != http.StatusOK {
			t.Fatalf("set state %s status = %d, body %s", state, rr.Code, rr.Body.String())
		}
		if got := decodeMap(t, rr); got["state"] != state {
			t.Fatalf("state = %v, want %s", got["state"], state)
		}
	}
	// deployed_prod -> released is not in the store's table, and this endpoint
	// does not widen it.
	rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/state", token, map[string]any{"state": "released"})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("deployed_prod -> released status = %d, want 422; body %s", rr.Code, rr.Body.String())
	}
}

func TestAbandon(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "From ready", "priority": "low", "kind": "chore"})
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "From in_progress", "priority": "low", "kind": "chore"})
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Terminal", "priority": "low", "kind": "chore"})

	// From ready.
	rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/abandon", token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("abandon from ready status = %d, body %s", rr.Code, rr.Body.String())
	}
	if got := decodeMap(t, rr); got["state"] != "abandoned" {
		t.Fatalf("state = %v, want abandoned", got["state"])
	}

	// From in_progress (claimed): lease is auto-released.
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-2/claim", token, map[string]any{"worktree": "host:/wt-2"})
	if rr.Code != http.StatusOK {
		t.Fatalf("claim status = %d", rr.Code)
	}
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-2/abandon", token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("abandon from in_progress status = %d, body %s", rr.Code, rr.Body.String())
	}
	if got := decodeMap(t, rr); got["state"] != "abandoned" {
		t.Fatalf("state = %v, want abandoned", got["state"])
	}
	if _, err := st.ActiveLease(context.Background(), "WL-2"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("active lease after abandon: err = %v, want ErrNotFound", err)
	}

	// From merged (already delivered): 422.
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-3/claim", token, map[string]any{"worktree": "host:/wt-3"})
	if rr.Code != http.StatusOK {
		t.Fatalf("claim status = %d", rr.Code)
	}
	moveToReview(t, st, "WL-3")
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-3/state", token, map[string]any{"state": "merged"})
	if rr.Code != http.StatusOK {
		t.Fatalf("done status = %d", rr.Code)
	}
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-3/abandon", token, nil)
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("abandon from merged status = %d, want 422; body %s", rr.Code, rr.Body.String())
	}

	// Unknown task: 404.
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-99/abandon", token, nil)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("abandon unknown task status = %d, want 404", rr.Code)
	}
}

// lastEventType returns the type of the most recently recorded event, for
// asserting which event a lifecycle endpoint recorded. The wl:TaskTransitioned
// events that event caused come after it and are left out.
func lastEventType(t *testing.T, st *store.Store) string {
	t.Helper()
	var typ string
	if err := st.DBForTests().QueryRow(`SELECT type FROM events WHERE type <> 'wl:TaskTransitioned' ORDER BY id DESC LIMIT 1`).Scan(&typ); err != nil {
		t.Fatalf("last event type: %v", err)
	}
	return typ
}

// TestClaimNext covers the basic claimed shape: with two ready tasks of
// different priority, claim-next picks the higher-priority one (spec
// ranking, exercised in depth at the store level) and returns it in the
// spec-02 pick shape, with the task actually moved to in_progress.
func TestClaimNext(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Low priority filler", "priority": "low", "kind": "chore",
	})
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Fix the: Thing!!", "priority": "critical", "kind": "bug", "concern": "security",
	})

	rr := doReq(t, h, "POST", "/api/v1/tasks/claim-next", token, map[string]any{
		"project": "proj", "worktree": "host:/wt-1",
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("claim-next status = %d, body %s", rr.Code, rr.Body.String())
	}
	got := decodeMap(t, rr)
	if got["claimed"] != true {
		t.Fatalf("claimed = %v, want true", got["claimed"])
	}
	task, ok := got["task"].(map[string]any)
	if !ok {
		t.Fatalf("task missing: %v", got)
	}
	if task["id"] != "WL-2" {
		t.Fatalf("claimed task id = %v, want WL-2 (the critical/security one)", task["id"])
	}
	if task["slug"] != "fix-the-thing" {
		t.Fatalf("slug = %v, want fix-the-thing", task["slug"])
	}
	if task["concern"] != "security" || task["priority"] != "critical" || task["project"] != "proj" {
		t.Fatalf("task = %v", task)
	}
	if _, ok := task["fan_out"].(float64); !ok {
		t.Fatalf("fan_out missing or not a number: %v", task)
	}
	lease, ok := task["lease"].(map[string]any)
	if !ok {
		t.Fatalf("lease missing: %v", task)
	}
	if lease["worktree"] != "host:/wt-1" {
		t.Fatalf("lease.worktree = %v, want host:/wt-1", lease["worktree"])
	}
	if s, _ := lease["expires_at"].(string); s == "" {
		t.Fatalf("lease.expires_at missing: %v", lease)
	}

	rr = doReq(t, h, "GET", "/api/v1/tasks/WL-2", token, nil)
	if got := decodeMap(t, rr); got["state"] != "in_progress" {
		t.Fatalf("state after claim-next = %v, want in_progress", got["state"])
	}
}

// TestClaimNextNoReadyTask covers the empty-ready-set response shape.
func TestClaimNextNoReadyTask(t *testing.T) {
	t.Parallel()
	_, h, token := newTestServer(t)
	rr := doReq(t, h, "POST", "/api/v1/tasks/claim-next", token, map[string]any{"worktree": "host:/wt-1"})
	if rr.Code != http.StatusOK {
		t.Fatalf("claim-next status = %d, body %s", rr.Code, rr.Body.String())
	}
	got := decodeMap(t, rr)
	if got["claimed"] != false || got["reason"] != "no-ready-task" {
		t.Fatalf("body = %v, want claimed:false reason:no-ready-task", got)
	}
}

// TestClaimNextMissingWorktree covers the 400 guard: worktree is required
// unless dry_run is set.
func TestClaimNextMissingWorktree(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Needs worktree", "priority": "high", "kind": "feature"})

	rr := doReq(t, h, "POST", "/api/v1/tasks/claim-next", token, map[string]any{})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body %s", rr.Code, rr.Body.String())
	}
}

// TestClaimNextDryRun covers the dry-run response shape: the top candidate
// is returned but nothing is claimed or leased.
func TestClaimNextDryRun(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Preview me", "priority": "high", "kind": "feature"})

	rr := doReq(t, h, "POST", "/api/v1/tasks/claim-next", token, map[string]any{"project": "proj", "dry_run": true})
	if rr.Code != http.StatusOK {
		t.Fatalf("claim-next dry-run status = %d, body %s", rr.Code, rr.Body.String())
	}
	got := decodeMap(t, rr)
	if got["claimed"] != false || got["dry_run"] != true {
		t.Fatalf("body = %v, want claimed:false dry_run:true", got)
	}
	task, ok := got["task"].(map[string]any)
	if !ok {
		t.Fatalf("task missing: %v", got)
	}
	if task["id"] != "WL-1" {
		t.Fatalf("task id = %v, want WL-1", task["id"])
	}
	if _, hasLease := task["lease"]; hasLease {
		t.Fatalf("task has lease in dry-run response: %v", task)
	}

	if _, err := st.ActiveLease(context.Background(), "WL-1"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("active lease after dry-run: err = %v, want ErrNotFound", err)
	}
	rr = doReq(t, h, "GET", "/api/v1/tasks/WL-1", token, nil)
	if got := decodeMap(t, rr); got["state"] != "ready" {
		t.Fatalf("state after dry-run = %v, want ready", got["state"])
	}
}

// TestClaimNextKindFilter pins WL-95: kind narrows the candidate set before
// ranking runs, so a higher-ranked task of a different kind does not shadow
// the top-ranked candidate of the requested kind.
func TestClaimNextKindFilter(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Critical feature", "priority": "critical", "kind": "feature",
	})
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Low chore", "priority": "low", "kind": "chore",
	})

	rr := doReq(t, h, "POST", "/api/v1/tasks/claim-next", token, map[string]any{
		"project": "proj", "kind": "chore", "worktree": "host:/wt-1",
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("claim-next status = %d, body %s", rr.Code, rr.Body.String())
	}
	got := decodeMap(t, rr)
	task, ok := got["task"].(map[string]any)
	if !ok {
		t.Fatalf("task missing: %v", got)
	}
	if task["id"] != "WL-2" {
		t.Fatalf("claimed task id = %v, want WL-2 (the low-priority chore, not the higher-ranked feature)", task["id"])
	}
}

// TestClaimNextKindList pins WL-REQ-171 at the HTTP boundary: kind takes a
// comma-separated list, spaces around an element are tolerated, and a
// deprecated spelling inside the list is still normalised.
func TestClaimNextKindList(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Critical feature", "priority": "critical", "kind": "feature",
	})
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Low design", "priority": "low", "kind": "design",
	})

	// "spec" is the deprecated spelling of "design": the list path normalises
	// per element, so this reaches the store as "design,review".
	rr := doReq(t, h, "POST", "/api/v1/tasks/claim-next", token, map[string]any{
		"project": "proj", "kind": "spec, review", "worktree": "host:/wt-1",
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("claim-next status = %d, body %s", rr.Code, rr.Body.String())
	}
	got := decodeMap(t, rr)
	task, ok := got["task"].(map[string]any)
	if !ok {
		t.Fatalf("task missing: %v", got)
	}
	if task["id"] != "WL-2" {
		t.Fatalf("claimed task id = %v, want WL-2 (the low-priority design, not the higher-ranked feature)", task["id"])
	}
}

// TestClaimNextInvalidKindInList pins the 422 naming the offending element
// rather than the whole list, so a caller can see which spelling is wrong.
func TestClaimNextInvalidKindInList(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "A task", "priority": "high", "kind": "feature"})

	rr := doReq(t, h, "POST", "/api/v1/tasks/claim-next", token, map[string]any{
		"project": "proj", "kind": "design,nonsense,review", "worktree": "host:/wt-1",
	})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422; body %s", rr.Code, rr.Body.String())
	}
	body := rr.Body.String()
	if !strings.Contains(body, `\"nonsense\"`) {
		t.Errorf("422 body does not name the bad element: %s", body)
	}
	if strings.Contains(body, "design,nonsense") {
		t.Errorf("422 body quotes the whole list rather than the bad element: %s", body)
	}
}

// TestClaimNextTrailingCommaKindRefused: an empty element is refused, not
// dropped. Were it dropped the filter would widen to "any kind" and the
// feature task below would be claimed by a loop that asked for design work —
// the tier leak WL-REQ-171 exists to close.
func TestClaimNextTrailingCommaKindRefused(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "A task", "priority": "high", "kind": "feature"})

	rr := doReq(t, h, "POST", "/api/v1/tasks/claim-next", token, map[string]any{
		"project": "proj", "kind": "design,", "worktree": "host:/wt-1",
	})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422; body %s", rr.Code, rr.Body.String())
	}
}

// TestClaimNextInvalidKind covers the 422 guard on an unrecognized kind.
func TestClaimNextInvalidKind(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Needs a valid kind", "priority": "high", "kind": "feature"})

	rr := doReq(t, h, "POST", "/api/v1/tasks/claim-next", token, map[string]any{
		"project": "proj", "kind": "nonsense", "worktree": "host:/wt-1",
	})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422; body %s", rr.Code, rr.Body.String())
	}
}

func TestReopen(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Done then reopened", "priority": "high", "kind": "feature"})
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Abandoned then reopened", "priority": "low", "kind": "chore"})

	// From merged: 200, lands on ready, task.reopened event + state_log row.
	rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/claim", token, map[string]any{"worktree": "host:/wt-1"})
	if rr.Code != http.StatusOK {
		t.Fatalf("claim status = %d, body %s", rr.Code, rr.Body.String())
	}
	moveToReview(t, st, "WL-1")
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-1/state", token, map[string]any{"state": "merged"})
	if rr.Code != http.StatusOK {
		t.Fatalf("done status = %d, body %s", rr.Code, rr.Body.String())
	}
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-1/reopen", token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("reopen from merged status = %d, body %s", rr.Code, rr.Body.String())
	}
	if got := decodeMap(t, rr); got["state"] != "ready" {
		t.Fatalf("state after reopen from merged = %v, want ready", got["state"])
	}
	if typ := lastEventType(t, st); typ != "task.reopened" {
		t.Fatalf("event type after reopen from merged = %q, want task.reopened", typ)
	}
	entries, err := st.StateLogForEntity(context.Background(), "task", "WL-1")
	if err != nil {
		t.Fatalf("StateLogForEntity: %v", err)
	}
	last := entries[len(entries)-1]
	var change map[string]string
	if err := json.Unmarshal([]byte(last.Change), &change); err != nil {
		t.Fatalf("unmarshal state_log change %q: %v", last.Change, err)
	}
	if change["field"] != "state" || change["old"] != "merged" || change["new"] != "ready" {
		t.Fatalf("last state_log change = %+v, want field=state old=merged new=ready", change)
	}

	// From abandoned: 200, lands on ready, task.reopened event.
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-2/abandon", token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("abandon status = %d, body %s", rr.Code, rr.Body.String())
	}
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-2/reopen", token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("reopen from abandoned status = %d, body %s", rr.Code, rr.Body.String())
	}
	if got := decodeMap(t, rr); got["state"] != "ready" {
		t.Fatalf("state after reopen from abandoned = %v, want ready", got["state"])
	}
	if typ := lastEventType(t, st); typ != "task.reopened" {
		t.Fatalf("event type after reopen from abandoned = %q, want task.reopened", typ)
	}

	// Illegal reopen: task is now ready, which is not reopenable.
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-2/reopen", token, nil)
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("reopen from ready status = %d, want 422; body %s", rr.Code, rr.Body.String())
	}

	// Reopen never lands on in_progress.
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-2/claim", token, map[string]any{"worktree": "host:/wt-2"})
	if rr.Code != http.StatusOK {
		t.Fatalf("claim status = %d, body %s", rr.Code, rr.Body.String())
	}
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-2/reopen", token, nil)
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("reopen from in_progress status = %d, want 422; body %s", rr.Code, rr.Body.String())
	}

	// Unknown task: 404.
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-99/reopen", token, nil)
	if rr.Code != http.StatusNotFound {
		t.Fatalf("reopen unknown task status = %d, want 404", rr.Code)
	}

	// Reopening a task whose lease survived delivery closes that lease:
	// delivery leaves the worktree occupied, reopening does not.
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Merged while still leased", "priority": "low", "kind": "chore"})
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-3/claim", token, map[string]any{"worktree": "host:/wt-3"})
	if rr.Code != http.StatusOK {
		t.Fatalf("claim WL-3 status = %d, body %s", rr.Code, rr.Body.String())
	}
	moveTo(t, st, "WL-3", "in_progress", "merged")
	if _, err := st.ActiveLease(context.Background(), "WL-3"); err != nil {
		t.Fatalf("active lease after merge: err = %v, want it still open", err)
	}
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-3/reopen", token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("reopen WL-3 status = %d, body %s", rr.Code, rr.Body.String())
	}
	if _, err := st.ActiveLease(context.Background(), "WL-3"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("active lease after reopen: err = %v, want ErrNotFound", err)
	}
}

// TestReopenFromDeliveryStates pins the rest of the reopenable set in
// reopenTask: every state past merged reopens to ready. The delivery states
// have no HTTP endpoint yet, so the task is walked there through the store.
func TestReopenFromDeliveryStates(t *testing.T) {
	t.Parallel()
	paths := map[string][][2]string{
		"deployed_dev":  {{"merged", "deployed_dev"}},
		"deployed_prod": {{"merged", "deployed_dev"}, {"deployed_dev", "deployed_prod"}},
		"released":      {{"merged", "released"}},
	}
	for state, steps := range paths {
		t.Run(state, func(t *testing.T) {
			st, h, token := newTestServer(t)
			createProject(t, st, "proj")
			createTaskViaAPI(t, h, token, map[string]any{
				"project": "proj", "title": "Delivered", "priority": "high", "kind": "feature"})

			rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/claim", token, map[string]any{"worktree": "host:/wt-1"})
			if rr.Code != http.StatusOK {
				t.Fatalf("claim status = %d, body %s", rr.Code, rr.Body.String())
			}
			moveToReview(t, st, "WL-1")
			rr = doReq(t, h, "POST", "/api/v1/tasks/WL-1/state", token, map[string]any{"state": "merged"})
			if rr.Code != http.StatusOK {
				t.Fatalf("done status = %d, body %s", rr.Code, rr.Body.String())
			}
			for _, step := range steps {
				moveTo(t, st, "WL-1", step[0], step[1])
			}

			rr = doReq(t, h, "POST", "/api/v1/tasks/WL-1/reopen", token, nil)
			if rr.Code != http.StatusOK {
				t.Fatalf("reopen from %s status = %d, body %s", state, rr.Code, rr.Body.String())
			}
			if got := decodeMap(t, rr); got["state"] != "ready" {
				t.Fatalf("state after reopen from %s = %v, want ready", state, got["state"])
			}
			if typ := lastEventType(t, st); typ != "task.reopened" {
				t.Fatalf("event type after reopen from %s = %q, want task.reopened", state, typ)
			}
		})
	}
}

// TestReopenVoidsDelivery is the regression behind store.ClearTaskCommits:
// the commits that delivered a task are still on main after a reopen, so
// unless reopen clears the task's attribution the next webhook resolves the
// task straight back to deployed_prod — and closes the fresh lease of
// whoever re-claimed it.
func TestReopenVoidsDelivery(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Delivered then reopened", "priority": "high", "kind": "feature"})
	ctx := context.Background()

	// Deliver WL-1 to deployed_prod through the resolver.
	var mainID int64
	_, _, err := st.RecordEvent(ctx, "github", "deliver-WL-1", "push", nil,
		func(tx *sql.Tx, eventID int64) error {
			now := st.Now()
			if err := store.InsertTaskCommit(tx, store.TaskCommit{
				TaskID: "WL-1", Repo: "acme/app", SHA: "c1", Source: "pr", SeenAt: now}); err != nil {
				return err
			}
			id, err := store.AppendMainCommit(tx, "acme/app", "c1", now)
			if err != nil {
				return err
			}
			mainID = id
			if err := store.BumpEnvDeployGH(tx, now, "acme/app", "prod", id); err != nil {
				return err
			}
			_, err = store.ResolveDelivery(tx, now, "WL-1", "acme/app", eventID)
			return err
		})
	if err != nil {
		t.Fatalf("deliver WL-1: %v", err)
	}
	if got, err := st.GetTask(ctx, "WL-1"); err != nil || got.State != "deployed_prod" {
		t.Fatalf("state before reopen = %v, %v; want deployed_prod", got.State, err)
	}

	rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/reopen", token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("reopen status = %d, body %s", rr.Code, rr.Body.String())
	}
	if got := decodeMap(t, rr); got["state"] != "ready" {
		t.Fatalf("state after reopen = %v, want ready", got["state"])
	}

	// Someone re-claims the reopened task.
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-1/claim", token, map[string]any{"worktree": "host:/wt-1"})
	if rr.Code != http.StatusOK {
		t.Fatalf("re-claim status = %d, body %s", rr.Code, rr.Body.String())
	}

	// The next webhook for the repo must leave the task and its lease alone.
	_, _, err = st.RecordEvent(ctx, "github", "redeploy-acme-app", "deployment_status", nil,
		func(tx *sql.Tx, eventID int64) error {
			ids, err := store.TasksBelowFrontier(tx, "acme/app", mainID)
			if err != nil {
				return err
			}
			for _, id := range ids {
				if _, err := store.ResolveDelivery(tx, st.Now(), id, "acme/app", eventID); err != nil {
					return err
				}
			}
			// Even a direct resolve of the reopened task is a no-op.
			moved, err := store.ResolveDelivery(tx, st.Now(), "WL-1", "acme/app", eventID)
			if moved {
				t.Error("resolve of a reopened task reported a transition")
			}
			return err
		})
	if err != nil {
		t.Fatalf("re-resolve: %v", err)
	}
	if got, err := st.GetTask(ctx, "WL-1"); err != nil || got.State != "in_progress" {
		t.Fatalf("state after re-resolve = %v, %v; want in_progress", got.State, err)
	}
	if _, err := st.ActiveLease(ctx, "WL-1"); err != nil {
		t.Fatalf("active lease after re-resolve: %v, want the fresh claim intact", err)
	}
}

// TestCompleteTask covers POST /tasks/{id}/complete (WL-REQ-1884): an
// in-progress task completes and its lease closes, reopen takes it back, and
// a draft, a task with a pull request and a parent are refused.
func TestCompleteTask(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Research", "priority": "high", "kind": "chore"})
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Draft", "priority": "high", "kind": "chore", "draft": true})
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Has PR", "priority": "high", "kind": "chore"})
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Parent", "priority": "high", "kind": "chore"})
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Child", "priority": "high", "kind": "chore", "parent": "WL-4"})

	if rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/claim", token, map[string]any{"worktree": "host:/wt-1"}); rr.Code != http.StatusOK {
		t.Fatalf("claim status = %d", rr.Code)
	}
	rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/complete", token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("complete status = %d, body %s", rr.Code, rr.Body.String())
	}
	if got := decodeMap(t, rr); got["state"] != "completed" {
		t.Fatalf("state = %v, want completed", got["state"])
	}
	if _, err := st.ActiveLease(context.Background(), "WL-1"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("active lease after complete: err = %v, want ErrNotFound", err)
	}
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-1/reopen", token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("reopen completed status = %d, body %s", rr.Code, rr.Body.String())
	}
	if got := decodeMap(t, rr); got["state"] != "ready" {
		t.Fatalf("state after reopen = %v, want ready", got["state"])
	}

	if rr = doReq(t, h, "POST", "/api/v1/tasks/WL-2/complete", token, nil); rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("complete draft status = %d, want 422", rr.Code)
	}

	_, _, err := st.RecordEvent(context.Background(), "github", "pr-for-wl3", "pr.opened", nil,
		func(tx *sql.Tx, _ int64) error {
			_, err := tx.Exec(`INSERT INTO github_pull_requests (repo, number, state, task_id) VALUES ('o/r', 7, 'open', 'WL-3')`)
			return err
		})
	if err != nil {
		t.Fatalf("insert pull request: %v", err)
	}
	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-3/complete", token, nil)
	if rr.Code != http.StatusUnprocessableEntity || !strings.Contains(rr.Body.String(), "o/r#7") {
		t.Fatalf("complete with PR status = %d, body %s; want 422 naming o/r#7", rr.Code, rr.Body.String())
	}

	if rr = doReq(t, h, "POST", "/api/v1/tasks/WL-4/complete", token, nil); rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("complete parent status = %d, want 422; body %s", rr.Code, rr.Body.String())
	}

	// The state endpoint does not take completed.
	if rr = doReq(t, h, "POST", "/api/v1/tasks/WL-3/state", token, map[string]any{"state": "completed"}); rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("state completed status = %d, want 422", rr.Code)
	}
}

// TestCompleteTaskMessage covers the optional completion message
// (WL-REQ-1931): it lands in the event payload and as a "message" change on
// the task's timeline, and a blank message records nothing.
func TestCompleteTaskMessage(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Research", "priority": "high", "kind": "chore"})
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Blank", "priority": "high", "kind": "chore"})

	rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/complete", token, map[string]any{"message": "  No re-plan needed.  "})
	if rr.Code != http.StatusOK {
		t.Fatalf("complete status = %d, body %s", rr.Code, rr.Body.String())
	}
	if got := queryString(t, st,
		`SELECT payload->>'message' FROM events WHERE type = 'task.completed' AND payload->>'task' = 'WL-1'`); got != "No re-plan needed." {
		t.Fatalf("event payload message = %q, want the trimmed message", got)
	}
	if got := timelineMessages(t, h, token, "WL-1"); !slices.Equal(got, []string{"No re-plan needed."}) {
		t.Fatalf("timeline messages = %q, want [No re-plan needed.]", got)
	}

	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-2/complete", token, map[string]any{"message": "   "})
	if rr.Code != http.StatusOK {
		t.Fatalf("complete blank status = %d, body %s", rr.Code, rr.Body.String())
	}
	if got := timelineMessages(t, h, token, "WL-2"); len(got) != 0 {
		t.Fatalf("timeline messages for a blank message = %q, want none", got)
	}
}

// timelineMessages returns the "message" changes on a task's timeline.
func timelineMessages(t *testing.T, h http.Handler, token, id string) []string {
	t.Helper()
	rr := doReq(t, h, "GET", "/api/v1/tasks/"+id+"/timeline", token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("timeline status = %d, body %s", rr.Code, rr.Body.String())
	}
	var resp model.TimelineResponse
	decodeInto(t, rr, &resp)
	var out []string
	for _, e := range resp.Timeline {
		var change struct{ Field, New string }
		if e.Type == "state" && json.Unmarshal(e.Change, &change) == nil && change.Field == "message" {
			out = append(out, change.New)
		}
	}
	return out
}
