package api_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// TestTaskTransitionedNamesTheCaller drives every route that moves a task and
// asserts the wl:TaskTransitioned event names who called (WL-REQ-154). Most of
// these routes record events whose payload has no actor, and those payloads are
// unchanged.
func TestTaskTransitionedNamesTheCaller(t *testing.T) {
	t.Parallel()
	st, h, admin := newTestServer(t)
	createProject(t, st, "proj")
	token := seedActor(t, st, "bob", "human", "Bob", false)
	if _, _, err := st.RecordEvent(t.Context(), "cli", "crew", "crew.member_added", nil, func(tx *sql.Tx, eventID int64) error {
		return store.AddParticipant(tx, st.Now(), "proj", "bob", "member", true, false, "", eventID)
	}); err != nil {
		t.Fatal(err)
	}

	do := func(method, path string, body any) {
		t.Helper()
		if rr := doReq(t, h, method, path, token, body); rr.Code >= 300 {
			t.Fatalf("%s %s = %d, body %s", method, path, rr.Code, rr.Body.String())
		}
	}
	createTaskViaAPI(t, h, admin, map[string]any{"project": "proj", "title": "one", "priority": "high", "kind": "feature", "draft": true})
	task := "/api/v1/tasks/WL-1"

	do("PATCH", task, map[string]any{"state": "ready"})
	do("POST", task+"/claim", map[string]any{"worktree": "host:/wt"})
	do("POST", task+"/release", nil)
	do("POST", task+"/start", nil)
	do("POST", task+"/stop", nil)
	do("POST", task+"/start", nil)
	do("PATCH", task, map[string]any{"state": "in_review"})
	do("PATCH", task, map[string]any{"state": "in_progress"})
	do("POST", task+"/state", map[string]any{"state": "merged"})
	do("POST", task+"/state", map[string]any{"state": "deployed_dev"})
	do("POST", task+"/reopen", nil)
	do("POST", task+"/complete", nil)
	do("POST", task+"/reopen", nil)
	do("POST", task+"/abandon", nil)

	wantTo := []string{
		"ready", "in_progress", "ready", "in_progress", "ready", "in_progress", "in_review", "in_progress",
		"merged", "deployed_dev", "ready", "completed", "ready", "abandoned",
	}
	events := storeEventsOfType(t, st, "wl:TaskTransitioned", len(wantTo))
	if len(events) != len(wantTo) {
		t.Fatalf("got %d wl:TaskTransitioned events, want %d", len(events), len(wantTo))
	}
	for i, ev := range events {
		p := decodePayload(t, ev.Payload)
		if p["wl:toState"] != wantTo[i] || p["prov:wasAssociatedWith"] != "wlid:agent/bob" {
			t.Errorf("event %d: to %v by %v, want %s by wlid:agent/bob", i, p["wl:toState"], p["prov:wasAssociatedWith"], wantTo[i])
		}
	}
	// The causing events keep their own shape.
	done := decodePayload(t, storeEventsOfType(t, st, "task.done", 1)[0].Payload)
	if len(done) != 1 || done["task"] != "WL-1" {
		t.Errorf("task.done payload = %v, want only the task", done)
	}

	// The event is attributed to its task (WL-REQ-1916), so a user who is no
	// admin reads it.
	rr := doReq(t, h, "GET", "/api/v1/events?type=wl:TaskTransitioned", token, nil)
	var resp model.EventListResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil || rr.Code != http.StatusOK {
		t.Fatalf("list events = %d, %v", rr.Code, err)
	}
	if len(resp.Events) != len(wantTo) || resp.Attributions[0].ID != "WL-1" || resp.Attributions[0].Project != "proj" {
		t.Errorf("a user reads %d events, first attribution %+v", len(resp.Events), resp.Attributions)
	}
}
