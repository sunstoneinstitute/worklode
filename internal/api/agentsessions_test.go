package api_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// claimedTask creates a project and a task and claims it as alice, returning
// the task id. Built from the same helpers TestClaim uses in lifecycle_test.go.
func claimedTask(t *testing.T, st *store.Store, h http.Handler, token string) string {
	t.Helper()
	createProject(t, st, "proj")
	task := createTaskViaAPI(t, h, token, map[string]any{
		"project": "proj", "title": "Agent session task", "priority": "high", "kind": "bug",
	})
	id, _ := task["id"].(string)
	if id == "" {
		t.Fatalf("created task has no id: %v", task)
	}
	rr := doReq(t, h, "POST", "/api/v1/tasks/"+id+"/claim", token,
		map[string]any{"worktree": "host:/.worktrees/one"})
	if rr.Code != http.StatusOK {
		t.Fatalf("claim: got %d, body %s", rr.Code, rr.Body.String())
	}
	return id
}

func TestAgentSessionEndpoints(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	id := claimedTask(t, st, h, token)

	rr := doReq(t, h, "POST", "/api/v1/tasks/"+id+"/agent-session", token,
		map[string]any{"agent": "claude-code", "agent_version": "2.0.1", "session_id": "sess-1"})
	if rr.Code != http.StatusOK {
		t.Fatalf("touch: got %d, body %s", rr.Code, rr.Body.String())
	}

	var got struct {
		LeaseID    int64  `json:"lease_id"`
		Agent      string `json:"agent"`
		SessionID  string `json:"session_id"`
		StartedAt  string `json:"started_at"`
		LastSeenAt string `json:"last_seen_at"`
		EndedAt    string `json:"ended_at"`
	}
	decodeInto(t, rr, &got)
	if got.Agent != "claude-code" || got.SessionID != "sess-1" {
		t.Fatalf("touch body: %+v", got)
	}
	if got.LastSeenAt == "" {
		t.Fatal("touch body: last_seen_at missing")
	}
	if got.EndedAt != "" {
		t.Fatalf("touch body: ended_at = %q, want empty for a running session", got.EndedAt)
	}

	// A second touch is a heartbeat: same session identity (lease_id,
	// started_at unchanged), not a new row.
	rr = doReq(t, h, "POST", "/api/v1/tasks/"+id+"/agent-session", token,
		map[string]any{"agent": "claude-code", "agent_version": "2.0.1", "session_id": "sess-1"})
	if rr.Code != http.StatusOK {
		t.Fatalf("heartbeat: got %d, body %s", rr.Code, rr.Body.String())
	}
	var heartbeat struct {
		LeaseID   int64  `json:"lease_id"`
		StartedAt string `json:"started_at"`
	}
	decodeInto(t, rr, &heartbeat)
	if heartbeat.LeaseID != got.LeaseID || heartbeat.StartedAt != got.StartedAt {
		t.Fatalf("heartbeat identity: got %+v, want lease_id=%d started_at=%s",
			heartbeat, got.LeaseID, got.StartedAt)
	}

	rr = doReq(t, h, "POST", "/api/v1/tasks/"+id+"/agent-session/end", token,
		map[string]any{"agent": "claude-code", "session_id": "sess-1"})
	if rr.Code != http.StatusNoContent {
		t.Fatalf("end: got %d, body %s", rr.Code, rr.Body.String())
	}
	sess, err := st.AgentSession(context.Background(), got.LeaseID, "claude-code", "sess-1")
	if err != nil {
		t.Fatalf("read back session: %v", err)
	}
	if sess.EndedAt == nil {
		t.Fatal("ended_at was not stamped")
	}
}

// Hooks already installed send usage fields on both calls, null or
// filled. The server ignores them: usage comes from ClickHouse (WL-REQ-279).
func TestAgentSessionIgnoresUsageOfOldClients(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	id := claimedTask(t, st, h, token)
	for _, body := range []map[string]any{
		{"input_tokens": nil, "output_tokens": nil, "cost_amount": nil, "cost_currency": "", "usage": nil},
		{"input_tokens": 42, "cost_amount": "abc", "usage": []map[string]any{{"day": "2026-07-31", "model": "claude-sonnet-5", "output_tokens": 10}}},
	} {
		body["agent"], body["session_id"] = "claude-code", "sess-1"
		if rr := doReq(t, h, "POST", "/api/v1/tasks/"+id+"/agent-session", token, body); rr.Code != http.StatusOK {
			t.Fatalf("touch with %v: got %d, body %s", body, rr.Code, rr.Body.String())
		}
		if rr := doReq(t, h, "POST", "/api/v1/tasks/"+id+"/agent-session/end", token, body); rr.Code != http.StatusNoContent {
			t.Fatalf("end with %v: got %d, body %s", body, rr.Code, rr.Body.String())
		}
	}
	if cost := projectCost(t, h, token, "/api/v1/projects/proj"); len(cost.Days) != 0 {
		t.Fatalf("cost = %+v, want none recorded", cost)
	}
}

// sonnetUsage is a usage bucket priced by migration 0008's seed rate for
// claude-sonnet-5 (standard, $2/$10 per MTok before 2026-09-01):
// 1e6 input + 1e6 1h-cache-write + 1e7 cache read + 1e5 output = $9.000000.
// The classes are deliberately unequal, so a handler that folded them into
// one number could not produce this amount.
var sonnetUsage = store.SessionUsageBucket{
	Day: time.Date(2026, 7, 31, 0, 0, 0, 0, time.UTC), Model: "claude-sonnet-5",
	Tokens: store.TokenCounts{Input: 1_000_000, CacheWrite1h: 1_000_000, CacheRead: 10_000_000, Output: 100_000},
}

// sonnetUsagePrevDay bills 1e5 output tokens at the same rate: $1.000000, on
// the day before sonnetUsage — the second day a window filter can exclude.
var sonnetUsagePrevDay = store.SessionUsageBucket{
	Day: time.Date(2026, 7, 30, 0, 0, 0, 0, time.UTC), Model: "claude-sonnet-5",
	Tokens: store.TokenCounts{Output: 100_000},
}

// recordUsage opens session sess-1 on the task and stores its usage, as the
// ClickHouse read does.
func recordUsage(t *testing.T, st *store.Store, h http.Handler, token, taskID string, usage ...store.SessionUsageBucket) {
	t.Helper()
	rr := doReq(t, h, "POST", "/api/v1/tasks/"+taskID+"/agent-session", token,
		map[string]any{"agent": "claude-code", "session_id": "sess-1"})
	if rr.Code != http.StatusOK {
		t.Fatalf("touch: got %d, body %s", rr.Code, rr.Body.String())
	}
	windows, err := st.SessionWindows(t.Context(), []string{"sess-1"})
	if err != nil || len(windows["sess-1"]) == 0 {
		t.Fatalf("windows of sess-1: %+v, %v", windows, err)
	}
	if _, err := st.ReplaceSessionUsage(t.Context(), store.SessionUsage{
		SessionID: "sess-1", Agent: "claude-code", Days: []time.Time{sonnetUsagePrevDay.Day, sonnetUsage.Day},
		Tasks: map[int64][]store.SessionUsageBucket{windows["sess-1"][0].RowID: usage},
	}); err != nil {
		t.Fatalf("store usage: %v", err)
	}
}

// TestProjectCostPricesUsage covers the stored breakdown reaching the project's
// report priced, and a session's end leaving it alone.
func TestProjectCostPricesUsage(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	id := claimedTask(t, st, h, token)
	recordUsage(t, st, h, token, id, sonnetUsagePrevDay, sonnetUsage)

	cost := projectCost(t, h, token, "/api/v1/projects/proj")
	if len(cost.Days) != 2 {
		t.Fatalf("days = %+v, want 2", cost.Days)
	}
	if cost.Days[0].Day != "2026-07-30" || cost.Days[0].CostAmount != "1.000000" {
		t.Fatalf("first day = %+v, want 2026-07-30 at 1.000000", cost.Days[0])
	}
	d := cost.Days[1]
	if d.Day != "2026-07-31" || d.Currency != "USD" || d.CostAmount != "9.000000" {
		t.Fatalf("second day = %+v, want 2026-07-31 USD 9.000000", d)
	}
	if d.InputTokens != 1_000_000 || d.CacheWrite1hTokens != 1_000_000 ||
		d.CacheReadTokens != 10_000_000 || d.OutputTokens != 100_000 {
		t.Fatalf("second day tokens = %+v", d)
	}
	if d.UnpricedTokens != 0 {
		t.Fatalf("unpriced_tokens = %d, want 0: claude-sonnet-5 has a seeded rate", d.UnpricedTokens)
	}
	if len(cost.Totals) != 1 || cost.Totals[0].Currency != "USD" || cost.Totals[0].CostAmount != "10.000000" {
		t.Fatalf("totals = %+v, want one USD total of 10.000000", cost.Totals)
	}

	rr := doReq(t, h, "POST", "/api/v1/tasks/"+id+"/agent-session/end", token,
		map[string]any{"agent": "claude-code", "session_id": "sess-1"})
	if rr.Code != http.StatusNoContent {
		t.Fatalf("end: got %d, body %s", rr.Code, rr.Body.String())
	}
	if again := projectCost(t, h, token, "/api/v1/projects/proj"); len(again.Days) != 2 ||
		again.Totals[0].CostAmount != "10.000000" {
		t.Fatalf("cost after the session ended = %+v, want unchanged", again)
	}
}

func TestAgentSessionRejectsNonHolderAndBadAgent(t *testing.T) {
	t.Parallel()
	// A closed instance: this test's unauthenticated case expects 401, which
	// WL-1115 reserves for "no credential at all" (a WebOpen instance would
	// hand it the open subject instead).
	st, h, token := newTestServerWithConfig(t, api.Config{})
	id := claimedTask(t, st, h, token)

	other := secondActor(t, st, "bob")
	rr := doReq(t, h, "POST", "/api/v1/tasks/"+id+"/agent-session", other,
		map[string]any{"agent": "claude-code", "session_id": "sess-1"})
	if rr.Code != http.StatusNotFound {
		t.Fatalf("non-holder: got %d, want 404, body %s", rr.Code, rr.Body.String())
	}

	rr = doReq(t, h, "POST", "/api/v1/tasks/"+id+"/agent-session", token,
		map[string]any{"agent": "not-a-tool", "session_id": "sess-1"})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("bad agent: got %d, want 422, body %s", rr.Code, rr.Body.String())
	}

	rr = doReq(t, h, "POST", "/api/v1/tasks/"+id+"/agent-session", token,
		map[string]any{"agent": "claude-code"})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("missing session id: got %d, want 422, body %s", rr.Code, rr.Body.String())
	}

	rr = doReq(t, h, "POST", "/api/v1/tasks/WL-999/agent-session", token,
		map[string]any{"agent": "claude-code", "session_id": "sess-1"})
	if rr.Code != http.StatusNotFound {
		t.Fatalf("unknown task: got %d, want 404, body %s", rr.Code, rr.Body.String())
	}

	// A credential-less POST is a non-bearer one, so the session-write
	// checks (WL-REQ-1770) refuse it — here on the missing page header —
	// before Decide ever gets to say "unauthenticated".
	rr = doReq(t, h, "POST", "/api/v1/tasks/"+id+"/agent-session", "",
		map[string]any{"agent": "claude-code", "session_id": "sess-1"})
	if rr.Code != http.StatusForbidden {
		t.Fatalf("unauthenticated: got %d, want 403, body %s", rr.Code, rr.Body.String())
	}

	// Start a session so the /end cases below have one to act on.
	rr = doReq(t, h, "POST", "/api/v1/tasks/"+id+"/agent-session", token,
		map[string]any{"agent": "claude-code", "session_id": "sess-1"})
	if rr.Code != http.StatusOK {
		t.Fatalf("touch for end cases: got %d, body %s", rr.Code, rr.Body.String())
	}

	rr = doReq(t, h, "POST", "/api/v1/tasks/"+id+"/agent-session/end", token,
		map[string]any{"agent": "claude-code", "session_id": "no-such-session"})
	if rr.Code != http.StatusNotFound {
		t.Fatalf("end unknown session: got %d, want 404, body %s", rr.Code, rr.Body.String())
	}

	rr = doReq(t, h, "POST", "/api/v1/tasks/"+id+"/agent-session/end", other,
		map[string]any{"agent": "claude-code", "session_id": "sess-1"})
	if rr.Code != http.StatusNotFound {
		t.Fatalf("end as non-holder: got %d, want 404, body %s", rr.Code, rr.Body.String())
	}
}
