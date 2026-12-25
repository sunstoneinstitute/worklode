package api_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// pollEvents polls GET /api/v1/events{query} until it returns at least want
// events, or fails the test. The commit horizon (pg_snapshot_xmin) is
// cluster-wide, not per-test-database (internal/store/events_test.go's
// pollReadEventBatch documents this at length): a concurrent transaction in
// another package's test binary sharing this Postgres instance can hold a
// single read back to fewer events than were actually committed. Once a
// query has observed an id, later queries always see it too — the horizon
// only advances — so only the first read against a freshly seeded id needs
// to poll.
func pollEvents(t *testing.T, h http.Handler, token, query string, want int) []any {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		rr := doReq(t, h, "GET", "/api/v1/events"+query, token, nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/events%s status = %d, body %s", query, rr.Code, rr.Body.String())
		}
		events, _ := decodeMap(t, rr)["events"].([]any)
		if len(events) >= want {
			return events
		}
		if time.Now().After(deadline) {
			t.Fatalf("GET /api/v1/events%s: got %d events after polling, want %d "+
				"(commit horizon held back by a concurrent transaction elsewhere on the instance?)",
				query, len(events), want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// storeEventsOfType polls the store for the recorded events of one type, newest
// last, until at least want of them are readable. ListEvents is bounded by
// the cluster-wide commit horizon (see pollEvents above), so a freshly
// committed event can take a moment to become visible.
func storeEventsOfType(t *testing.T, st *store.Store, typ string, want int) []store.Event {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		events, err := st.ListEvents(context.Background(), store.EventFilter{Type: typ})
		if err != nil {
			t.Fatalf("list %s events: %v", typ, err)
		}
		if len(events) >= want {
			return events
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s events = %d after polling, want %d "+
				"(commit horizon held back by a concurrent transaction elsewhere on the instance?)",
				typ, len(events), want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestListEventsFilters exercises the query-string surface of GET
// /api/v1/events: type, since, after and limit, plus the newest-last
// ordering (WL-REQ-182). Any authenticated actor may read it.
func TestListEventsFilters(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)

	seedEvent(t, st, "le-1", func(tx *sql.Tx, _ int64) error { return nil })
	seedEvent(t, st, "le-2", func(tx *sql.Tx, _ int64) error { return nil })

	// Filtered on our own seeded type from the start: newTestServer records
	// nothing of its own today, but this test's correctness must not depend
	// on that staying true.
	events := pollEvents(t, h, token, "?type=test.seed", 2)
	first := events[0].(map[string]any)
	second := events[1].(map[string]any)
	if first["external_id"] != "le-1" || second["external_id"] != "le-2" {
		t.Fatalf("events order = %v, want le-1 then le-2 (newest last)", events)
	}
	for _, k := range []string{"id", "source", "type", "received_at"} {
		if _, ok := first[k]; !ok {
			t.Fatalf("event missing field %q: %v", k, first)
		}
	}

	// Both seeded rows are already known visible above, so a single
	// unpolled read is safe here and below.
	rr := doReq(t, h, "GET", "/api/v1/events?type=nope.event", token, nil)
	events = decodeMap(t, rr)["events"].([]any)
	if len(events) != 0 {
		t.Fatalf("non-matching type filter events = %v, want 0", events)
	}

	// after filter: exclusive cursor on the first event's id.
	firstID := int64(first["id"].(float64))
	rr = doReq(t, h, "GET", fmt.Sprintf("/api/v1/events?after=%d", firstID), token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("after filter status = %d, body %s", rr.Code, rr.Body.String())
	}
	events = decodeMap(t, rr)["events"].([]any)
	if len(events) != 1 || events[0].(map[string]any)["external_id"] != "le-2" {
		t.Fatalf("after filter events = %v, want just le-2", events)
	}

	// since filter: a future timestamp excludes everything seeded so far.
	future := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	rr = doReq(t, h, "GET", "/api/v1/events?since="+future, token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("since filter status = %d, body %s", rr.Code, rr.Body.String())
	}
	events = decodeMap(t, rr)["events"].([]any)
	if len(events) != 0 {
		t.Fatalf("future since filter events = %v, want 0", events)
	}

	// limit.
	rr = doReq(t, h, "GET", "/api/v1/events?limit=1", token, nil)
	events = decodeMap(t, rr)["events"].([]any)
	if len(events) != 1 {
		t.Fatalf("limit=1 events = %v, want 1", events)
	}

	// invalid query values are rejected, not silently ignored — including a
	// negative or zero limit, which strconv.Atoi parses without error but
	// which ListEvents' default/cap logic would otherwise silently clamp to
	// a full page instead of signalling the mistake. A value readQuery
	// itself cannot parse as the field's Go type (after, limit) is a 400;
	// a value that parses fine but fails the handler's own post-decode
	// check (since as RFC3339, limit's positive-int rule) stays 422.
	for _, q := range []string{"after=not-an-int", "limit=not-an-int"} {
		rr = doReq(t, h, "GET", "/api/v1/events?"+q, token, nil)
		if rr.Code != http.StatusBadRequest {
			t.Fatalf("GET /api/v1/events?%s status = %d, want 400; body %s", q, rr.Code, rr.Body.String())
		}
	}
	for _, q := range []string{"since=not-a-time", "limit=0", "limit=-1"} {
		rr = doReq(t, h, "GET", "/api/v1/events?"+q, token, nil)
		if rr.Code != http.StatusUnprocessableEntity {
			t.Fatalf("GET /api/v1/events?%s status = %d, want 422; body %s", q, rr.Code, rr.Body.String())
		}
	}
}

// TestListEventsVisibility pages GET /api/v1/events as a user across another
// author's private idea events (WL-RULE-1918, WL-REQ-1921). A page leaves
// them out, examines at most ten times its limit, and returns next_after
// past what it examined; the next page continues from there. Each event
// carries its attribution. An admin gets every event.
func TestListEventsVisibility(t *testing.T) {
	t.Parallel()
	st, h, adminToken := newTestServer(t)
	ctx := context.Background()
	createProject(t, st, "proj1")
	userToken := seedActor(t, st, "bob", "human", "Bob", false)
	idea, err := st.CreateIdea(ctx, "alice", model.CreateIdeaInput{Title: "private", Type: "general"})
	if err != nil {
		t.Fatal(err)
	}
	record := func(i int, payload string) int64 {
		t.Helper()
		id, _, err := st.RecordEvent(ctx, "system", fmt.Sprintf("vis-%d", i), "test.vis", []byte(payload), nil)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	// One readable event, 25 hidden ones, one readable event.
	first := record(0, `{"project":"proj1"}`)
	var hidden []int64
	for i := 1; i <= 25; i++ {
		hidden = append(hidden, record(i, `{"idea":"`+idea.ID+`"}`))
	}
	last := record(26, `{"project":"proj1"}`)

	if got := pollEvents(t, h, adminToken, "?type=test.vis", 27); len(got) != 27 {
		t.Fatalf("admin page = %d events, want all 27", len(got))
	}

	page := func(after int64) (ids []int64, next int64) {
		t.Helper()
		rr := doReq(t, h, "GET", fmt.Sprintf("/api/v1/events?type=test.vis&limit=1&after=%d", after), userToken, nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("status = %d, body %s", rr.Code, rr.Body.String())
		}
		var resp model.EventListResponse
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if len(resp.Attributions) != len(resp.Events) {
			t.Fatalf("after=%d: %d attributions for %d events", after, len(resp.Attributions), len(resp.Events))
		}
		for i, e := range resp.Events {
			ids = append(ids, e.ID)
			if a := resp.Attributions[i]; a.Kind != model.EventEntityProject || a.Project != "proj1" {
				t.Errorf("event %d attribution = %+v, want project proj1", e.ID, a)
			}
		}
		return ids, resp.NextAfter
	}
	steps := []struct {
		after    int64
		wantIDs  []int64
		wantNext int64
	}{
		// Each page examines ten times its limit. The first holds the one
		// readable event and moves past the nine hidden ones behind it.
		{0, []int64{first}, hidden[8]},
		{hidden[8], nil, hidden[18]},
		{hidden[18], []int64{last}, last},
		// The commit horizon: nothing examined, no next_after.
		{last, nil, 0},
	}
	for _, st := range steps {
		ids, next := page(st.after)
		if !slices.Equal(ids, st.wantIDs) || next != st.wantNext {
			t.Errorf("after=%d: events %v, next_after %d; want %v, %d", st.after, ids, next, st.wantIDs, st.wantNext)
		}
	}
}

// TestListEventSubscribers covers GET /api/v1/event-subscribers: lag and
// holder_pid alongside the durable offsets, and that any authenticated actor
// may read it.
func TestListEventSubscribers(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	ctx := context.Background()
	if err := st.EnsureEventSubscriber(ctx, "les-sub"); err != nil {
		t.Fatal(err)
	}
	seedEvent(t, st, "les-1", func(tx *sql.Tx, _ int64) error { return nil })

	rr := doReq(t, h, "GET", "/api/v1/event-subscribers", token, nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("list subscribers status = %d, body %s", rr.Code, rr.Body.String())
	}
	got := decodeMap(t, rr)
	subs, ok := got["subscribers"].([]any)
	if !ok {
		t.Fatalf("subscribers not an array: %s", rr.Body.String())
	}
	var found map[string]any
	for _, raw := range subs {
		sub := raw.(map[string]any)
		if sub["name"] == "les-sub" {
			found = sub
		}
	}
	if found == nil {
		t.Fatalf("subscribers = %v, want les-sub present", subs)
	}
	for _, k := range []string{"last_read_offset", "last_acked_offset", "lag", "holder_pid", "updated_at"} {
		if _, ok := found[k]; !ok {
			t.Fatalf("subscriber missing field %q: %v", k, found)
		}
	}
	if found["holder_pid"] != float64(0) {
		t.Fatalf("holder_pid = %v, want 0 (unlocked)", found["holder_pid"])
	}
}

// TestSeekEventSubscriber covers POST
// /api/v1/event-subscribers/{name}/seek: admin-only, 404 on an unknown
// name, and 200 with the updated row on success.
func TestSeekEventSubscriber(t *testing.T) {
	t.Parallel()
	st, h, adminToken := newTestServer(t)
	ctx := context.Background()
	workerToken := seedActor(t, st, "worker", "agent", "Worker", false)
	if err := st.EnsureEventSubscriber(ctx, "seek-api-sub"); err != nil {
		t.Fatal(err)
	}

	// Non-admin is refused.
	rr := doReq(t, h, "POST", "/api/v1/event-subscribers/seek-api-sub/seek", workerToken, map[string]any{"to": 0})
	if rr.Code != http.StatusForbidden {
		t.Fatalf("non-admin seek status = %d, want 403; body %s", rr.Code, rr.Body.String())
	}

	// Unknown subscriber name 404s for an admin.
	rr = doReq(t, h, "POST", "/api/v1/event-subscribers/no-such-sub/seek", adminToken, map[string]any{"to": 0})
	if rr.Code != http.StatusNotFound {
		t.Fatalf("unknown subscriber seek status = %d, want 404; body %s", rr.Code, rr.Body.String())
	}

	// Admin seek succeeds and returns the updated row.
	rr = doReq(t, h, "POST", "/api/v1/event-subscribers/seek-api-sub/seek", adminToken, map[string]any{"to": 5})
	if rr.Code != http.StatusOK {
		t.Fatalf("admin seek status = %d, body %s", rr.Code, rr.Body.String())
	}
	got := decodeMap(t, rr)
	if got["name"] != "seek-api-sub" {
		t.Fatalf("seek response = %v, want name=seek-api-sub", got)
	}
	if got["last_read_offset"] != float64(5) || got["last_acked_offset"] != float64(5) {
		t.Fatalf("seek response offsets = %v, want both 5", got)
	}

	subs, err := st.EventSubscribers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range subs {
		if s.Name == "seek-api-sub" {
			found = true
			if s.LastRead != 5 || s.LastAcked != 5 {
				t.Fatalf("store offsets after seek = (read=%d, acked=%d), want both 5", s.LastRead, s.LastAcked)
			}
		}
	}
	if !found {
		t.Fatalf("subscriber seek-api-sub not found after seek")
	}
}

// TestListEventsLatest reads the newest page (latest=true, WL-REQ-1921): the
// newest limit events oldest first, next_after the newest id examined, and a
// newest run the subject may not read skipped within the scan bound
// (WL-RULE-1918).
func TestListEventsLatest(t *testing.T) {
	t.Parallel()
	st, h, adminToken := newTestServer(t)
	ctx := context.Background()
	createProject(t, st, "proj1")
	userToken := seedActor(t, st, "bob", "human", "Bob", false)
	idea, err := st.CreateIdea(ctx, "alice", model.CreateIdeaInput{Title: "private", Type: "general"})
	if err != nil {
		t.Fatal(err)
	}
	record := func(i int, payload string) int64 {
		t.Helper()
		id, _, err := st.RecordEvent(ctx, "system", fmt.Sprintf("lat-%d", i), "test.lat", []byte(payload), nil)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	// Two readable events, then three hidden ones as the newest.
	a := record(0, `{"project":"proj1"}`)
	b := record(1, `{"project":"proj1"}`)
	var hidden []int64
	for i := 2; i <= 4; i++ {
		hidden = append(hidden, record(i, `{"idea":"`+idea.ID+`"}`))
	}
	pollEvents(t, h, adminToken, "?type=test.lat", 5)

	get := func(token, q string) (ids []int64, next int64) {
		t.Helper()
		rr := doReq(t, h, "GET", "/api/v1/events?type=test.lat&"+q, token, nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("%s: status %d, body %s", q, rr.Code, rr.Body.String())
		}
		var resp model.EventListResponse
		if err := json.Unmarshal(rr.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if len(resp.Attributions) != len(resp.Events) {
			t.Fatalf("%s: %d attributions for %d events", q, len(resp.Attributions), len(resp.Events))
		}
		for _, e := range resp.Events {
			ids = append(ids, e.ID)
		}
		return ids, resp.NextAfter
	}
	for _, c := range []struct {
		name, token, q string
		wantIDs        []int64
		wantNext       int64
	}{
		{"admin newest 2", adminToken, "latest=true&limit=2", hidden[1:], hidden[2]},
		{"admin newest 1", adminToken, "latest=true&limit=1", hidden[2:], hidden[2]},
		// The user skips the hidden run and still reports the head.
		{"user newest 2", userToken, "latest=true&limit=2", []int64{a, b}, hidden[2]},
		{"user newest 1", userToken, "latest=true&limit=1", []int64{b}, hidden[2]},
	} {
		ids, next := get(c.token, c.q)
		if !slices.Equal(ids, c.wantIDs) || next != c.wantNext {
			t.Errorf("%s: events %v, next_after %d; want %v, %d", c.name, ids, next, c.wantIDs, c.wantNext)
		}
	}

	if rr := doReq(t, h, "GET", "/api/v1/events?latest=true&after=1", adminToken, nil); rr.Code != http.StatusUnprocessableEntity {
		t.Errorf("latest with after: status %d, want 422", rr.Code)
	}
}
