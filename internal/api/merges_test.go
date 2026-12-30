package api_test

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// seedMergeRepo maps a repo to the test project so the report has something
// to attribute against.
func seedMergeRepo(t *testing.T, st *store.Store, project, repo string) {
	t.Helper()
	if err := st.AddRepo(context.Background(), project, repo); err != nil {
		t.Fatalf("AddRepo %s: %v", repo, err)
	}
}

// mergeResults decodes the results array into task -> result.
func mergeResults(t *testing.T, body map[string]any) map[string]string {
	t.Helper()
	raw, ok := body["results"].([]any)
	if !ok {
		t.Fatalf("no results array in %v", body)
	}
	out := map[string]string{}
	for _, r := range raw {
		m, ok := r.(map[string]any)
		if !ok {
			t.Fatalf("result entry is not an object: %v", r)
		}
		out[m["task"].(string)] = m["result"].(string)
	}
	return out
}

// TestReportMergeAdvancesTask: the whole feature. A merge that never reached
// GitHub still closes the task.
func TestReportMergeAdvancesTask(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	seedMergeRepo(t, st, "proj", "acme/app")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Landed locally", "priority": "high", "kind": "feature"})

	rr := doReq(t, h, "POST", "/api/v1/merges", token, map[string]any{
		"repo": "git@github.com:acme/app.git", "sha": "abc1234", "tasks": []string{"WL-1"},
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("report merge status = %d, body %s", rr.Code, rr.Body.String())
	}
	body := decodeMap(t, rr)
	// The remote URL was normalized to the stored owner/name form.
	if body["repo"] != "acme/app" {
		t.Fatalf("repo = %v, want acme/app", body["repo"])
	}
	if got := mergeResults(t, body)["WL-1"]; got != "advanced" {
		t.Fatalf("result = %q, want advanced", got)
	}

	rr = doReq(t, h, "GET", "/api/v1/tasks/WL-1", token, nil)
	if got := decodeMap(t, rr); got["state"] != "merged" {
		t.Fatalf("state = %v, want merged", got["state"])
	}
}

// TestReportMergeDuplicate: a second reporter of the same merge is the
// healthy case, not an error.
func TestReportMergeDuplicate(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	seedMergeRepo(t, st, "proj", "acme/app")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Landed twice", "priority": "high", "kind": "feature"})

	report := func() map[string]string {
		rr := doReq(t, h, "POST", "/api/v1/merges", token, map[string]any{
			"repo": "acme/app", "sha": "abc1234", "tasks": []string{"WL-1"},
		})
		if rr.Code != http.StatusOK {
			t.Fatalf("report merge status = %d, body %s", rr.Code, rr.Body.String())
		}
		return mergeResults(t, decodeMap(t, rr))
	}
	if got := report()["WL-1"]; got != "advanced" {
		t.Fatalf("first report = %q, want advanced", got)
	}
	if got := report()["WL-1"]; got != "duplicate" {
		t.Fatalf("second report = %q, want duplicate", got)
	}
}

// TestReportMergeUnknownTask: a laptop's guess about which branches landed
// can name a task this backbone has never heard of. That is a reported
// outcome, not a 4xx — the rest of the report must still land.
func TestReportMergeUnknownTask(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	seedMergeRepo(t, st, "proj", "acme/app")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Real", "priority": "high", "kind": "feature"})

	rr := doReq(t, h, "POST", "/api/v1/merges", token, map[string]any{
		"repo": "acme/app", "sha": "abc1234", "tasks": []string{"WL-1", "WL-404"},
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rr.Code, rr.Body.String())
	}
	got := mergeResults(t, decodeMap(t, rr))
	if got["WL-404"] != "unknown_task" {
		t.Fatalf("WL-404 = %q, want unknown_task", got["WL-404"])
	}
	if got["WL-1"] != "advanced" {
		t.Fatalf("WL-1 = %q, want advanced", got["WL-1"])
	}
}

func TestReportMergeValidation(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	seedMergeRepo(t, st, "proj", "acme/app")

	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"no repo", map[string]any{"sha": "abc1234", "tasks": []string{"WL-1"}}},
		{"repo is not a repo", map[string]any{"repo": "nope", "sha": "abc1234", "tasks": []string{"WL-1"}}},
		{"no sha", map[string]any{"repo": "acme/app", "tasks": []string{"WL-1"}}},
		{"sha is not hex", map[string]any{"repo": "acme/app", "sha": "not-a-sha", "tasks": []string{"WL-1"}}},
		{"no tasks", map[string]any{"repo": "acme/app", "sha": "abc1234"}},
		{"empty tasks", map[string]any{"repo": "acme/app", "sha": "abc1234", "tasks": []string{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rr := doReq(t, h, "POST", "/api/v1/merges", token, tc.body)
			if rr.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, want 422; body %s", rr.Code, rr.Body.String())
			}
		})
	}
}

func TestReportMergeRequiresAuth(t *testing.T) {
	t.Parallel()
	// A closed instance: see TestAPIUnauthenticatedIs401 in authz_test.go.
	// A credential-less POST is a non-bearer one, so the session-write
	// checks (WL-REQ-1770) refuse it — here on the missing page header —
	// before Decide ever gets to say "unauthenticated".
	_, h, _ := newTestServerWithConfig(t, api.Config{})
	rr := doReq(t, h, "POST", "/api/v1/merges", "", map[string]any{
		"repo": "acme/app", "sha": "abc1234", "tasks": []string{"WL-1"},
	})
	if rr.Code != http.StatusForbidden {
		t.Fatalf("unauthenticated status = %d, want 403", rr.Code)
	}
}

// closeOnMerge closes a task on a merge, as `lode task set state merged` does
// from a clone that holds one.
func closeOnMerge(t *testing.T, h http.Handler, token, id, repo, sha string) *httptest.ResponseRecorder {
	t.Helper()
	return doReq(t, h, "POST", "/api/v1/tasks/"+id+"/state", token,
		model.SetTaskStateInput{State: "merged", Merge: &model.LandedMerge{Repo: repo, SHA: sha}})
}

// TestCloseRecordsItsMerge: the merge goes in with the close, in one event and
// ahead of it, so a close that revokes the caller's own token still leaves the
// commit a later deploy finds the task by (WL-REQ-135, WL-REQ-48).
func TestCloseRecordsItsMerge(t *testing.T) {
	t.Parallel()
	st, h, admin, token := newTestServerWithAdmin(t)
	createProject(t, st, "proj")
	seedMergeRepo(t, st, "proj", "acme/app")
	createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Landed", "priority": "high", "kind": "feature"})
	if rr := doReq(t, h, "POST", "/api/v1/tasks/WL-1/claim", token, map[string]any{"worktree": "host:/wt-1"}); rr.Code != http.StatusOK {
		t.Fatalf("claim = %d, %s", rr.Code, rr.Body.String())
	}
	scoped := mintTaskToken(t, h, token, "WL-1", nil).Token

	rr := closeOnMerge(t, h, scoped, "WL-1", "git@github.com:acme/app.git", "ABC1234")
	if rr.Code != http.StatusOK {
		t.Fatalf("close = %d, %s", rr.Code, rr.Body.String())
	}
	var got model.SetTaskStateResult
	decodeInto(t, rr, &got)
	if got.ID != "WL-1" || got.State != "merged" || !reflect.DeepEqual(got.Merge, &model.MergeResult{Task: "WL-1", Result: "advanced"}) {
		t.Errorf("close answered %s %s, merge %+v", got.ID, got.State, got.Merge)
	}
	if _, err := st.ActiveLease(t.Context(), "WL-1"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("lease after the close: %v, want none", err)
	}
	if rr := doReq(t, h, "GET", "/api/v1/tasks/WL-1", scoped, nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("the task token still works after the close: %d", rr.Code)
	}
	if n := queryString(t, st, `SELECT count(*)::text FROM events WHERE type = 'task.done'
		AND payload->'merge' = '{"repo": "acme/app", "sha": "abc1234"}' AND id = (SELECT max(event_id) FROM state_log WHERE entity_id = 'WL-1' AND change->>'new' = 'merged')`); n != "1" {
		t.Errorf("%s task.done events carry the merge and the move, want 1", n)
	}
	mrr := doReq(t, admin, "GET", "/metrics", "", nil)
	if want := `worklode_local_merge_reports_total{result="advanced"} 1`; !strings.Contains(mrr.Body.String(), want) {
		t.Errorf("/metrics misses %s", want)
	}

	if _, _, err := st.RecordEvent(t.Context(), "github", "deploy-1", "deployment_status", nil, func(tx *sql.Tx, eventID int64) error {
		mainID, err := store.AppendMainCommit(tx, "acme/app", "def5678", st.Now())
		if err != nil {
			return err
		}
		if err := store.BumpEnvDeployGH(tx, st.Now(), "acme/app", "dev", mainID); err != nil {
			return err
		}
		_, err = store.ResolveDelivery(tx, st.Now(), "WL-1", "acme/app", eventID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := queryString(t, st, `SELECT state FROM tasks WHERE id = 'WL-1'`); got != "deployed_dev" {
		t.Errorf("a later deploy left the task %s, want deployed_dev", got)
	}
}

// TestRefusedCloseRecordsNoMerge: a close that is refused leaves no commit, no
// event and no count behind, and says what a close without a merge is told.
func TestRefusedCloseRecordsNoMerge(t *testing.T) {
	t.Parallel()
	st, h, admin, token := newTestServerWithAdmin(t)
	createProject(t, st, "proj")
	seedMergeRepo(t, st, "proj", "acme/app")
	add := func(fields map[string]any) string {
		t.Helper()
		body := map[string]any{"project": "proj", "title": "T", "priority": "high", "kind": "feature"}
		maps.Copy(body, fields)
		return createTaskViaAPI(t, h, token, body)["id"].(string)
	}
	ready, draft, parent, abandoned := add(nil), add(map[string]any{"draft": true}), add(nil), add(nil)
	add(map[string]any{"parent": parent})
	if rr := doReq(t, h, "POST", "/api/v1/tasks/"+abandoned+"/abandon", token, nil); rr.Code != http.StatusOK {
		t.Fatalf("abandon = %d, %s", rr.Code, rr.Body.String())
	}
	const facts = `SELECT (SELECT count(*) FROM events) || ' ' || (SELECT count(*) FROM main_commits) || ' ' ||
		(SELECT count(*) FROM task_commits) || ' ' || (SELECT count(*) FROM state_log)`
	before := queryString(t, st, facts)

	for _, id := range []string{draft, parent, abandoned, "WL-404"} {
		plain := doReq(t, h, "POST", "/api/v1/tasks/"+id+"/state", token, map[string]any{"state": "merged"})
		rr := closeOnMerge(t, h, token, id, "acme/app", "abc1234")
		if rr.Code < 400 || rr.Code != plain.Code || rr.Body.String() != plain.Body.String() {
			t.Errorf("close %s = %d %s, want the refusal of a plain close: %d %s", id, rr.Code, rr.Body.String(), plain.Code, plain.Body.String())
		}
	}
	for name, body := range map[string]model.SetTaskStateInput{
		"not a repo":    {State: "merged", Merge: &model.LandedMerge{Repo: "nope", SHA: "abc1234"}},
		"not a commit":  {State: "merged", Merge: &model.LandedMerge{Repo: "acme/app", SHA: "main"}},
		"another state": {State: "deployed_dev", Merge: &model.LandedMerge{Repo: "acme/app", SHA: "abc1234"}},
	} {
		if rr := doReq(t, h, "POST", "/api/v1/tasks/"+ready+"/state", token, body); rr.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s = %d, %s; want 422", name, rr.Code, rr.Body.String())
		}
	}
	if after := queryString(t, st, facts); after != before {
		t.Errorf("events, main_commits, task_commits, state_log = %s, were %s", after, before)
	}
	if rr := doReq(t, admin, "GET", "/metrics", "", nil); strings.Contains(rr.Body.String(), `worklode_local_merge_reports_total{result="advanced"} 1`) {
		t.Error("a refused close was counted as a merge report")
	}

	// A repo the project does not map closes the task and records no merge.
	rr := closeOnMerge(t, h, token, ready, "fork/app", "abc1234")
	var got model.SetTaskStateResult
	decodeInto(t, rr, &got)
	if rr.Code != http.StatusOK || got.State != "merged" || got.Merge == nil || got.Merge.Result != model.MergeUnmappedRepo {
		t.Errorf("close on a fork's merge = %d, %s", rr.Code, rr.Body.String())
	}
	if n := queryString(t, st, `SELECT ((SELECT count(*) FROM main_commits) + (SELECT count(*) FROM task_commits))::text`); n != "0" {
		t.Errorf("%s commits of an unmapped repo recorded", n)
	}
}
