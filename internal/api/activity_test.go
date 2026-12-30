package api_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/clickhouse/clickhousetest"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// activityFixture is a server over a test ClickHouse, with a clock the test
// moves so that claims and releases land where it wants them. Between them it
// reads base+1h, the "now" a held lease's window runs to.
type activityFixture struct {
	t     *testing.T
	st    *store.Store
	h     http.Handler
	token string
	ch    *clickhousetest.DB
	base  time.Time // an hour ago
	now   time.Time // the store's clock
}

func newActivityFixture(t *testing.T) *activityFixture {
	t.Helper()
	ch := clickhousetest.New(t)
	st, h, token := newTestServerWithConfig(t, api.Config{WebOpen: true, ClickHouseDSN: ch.DSN()})
	createProject(t, st, "proj")
	base := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	f := &activityFixture{t: t, st: st, h: h, token: token, ch: ch, base: base, now: base}
	st.SetNowFunc(func() time.Time { return f.now })
	return f
}

func (f *activityFixture) task() string {
	f.t.Helper()
	task := createTaskViaAPI(f.t, f.h, f.token, map[string]any{
		"project": "proj", "title": "T", "priority": "high", "kind": "feature",
	})
	return task["id"].(string)
}

// work claims task at minute and registers session on the lease.
func (f *activityFixture) work(task, session string, minute int) {
	f.t.Helper()
	defer func() { f.now = f.base.Add(time.Hour) }()
	f.now = f.base.Add(time.Duration(minute) * time.Minute)
	if _, err := f.st.Claim(f.t.Context(), task, "alice", "host:/"+task, 24*time.Hour); err != nil {
		f.t.Fatalf("claim: %v", err)
	}
	if _, err := f.st.TouchAgentSession(f.t.Context(), task, "alice", "claude-code", "2.0", session, nil); err != nil {
		f.t.Fatalf("touch session: %v", err)
	}
}

func (f *activityFixture) release(task string, minute int) {
	f.t.Helper()
	defer func() { f.now = f.base.Add(time.Hour) }()
	f.now = f.base.Add(time.Duration(minute) * time.Minute)
	if err := f.st.Release(f.t.Context(), task, "alice"); err != nil {
		f.t.Fatalf("release: %v", err)
	}
}

// log is a record of session at minute. kv are further log attributes.
func (f *activityFixture) log(minute float64, session, event string, kv ...string) clickhousetest.Log {
	attrs := map[string]string{"event.name": event, "session.id": session}
	for i := 0; i+1 < len(kv); i += 2 {
		attrs[kv[i]] = kv[i+1]
	}
	return clickhousetest.Log{At: f.base.Add(time.Duration(minute * float64(time.Minute))), Attrs: attrs}
}

// prompt is a user_prompt row that name tells apart on the page.
func (f *activityFixture) prompt(minute float64, session, name string) clickhousetest.Log {
	return f.log(minute, session, "user_prompt", "command_name", name)
}

// page reads one page of the task's activity log.
func (f *activityFixture) page(task, query string) model.TaskActivityResponse {
	f.t.Helper()
	rr := doReq(f.t, f.h, "GET", "/api/v1/tasks/"+task+"/activity"+query, f.token, nil)
	if rr.Code != http.StatusOK {
		f.t.Fatalf("activity = %d, body %s", rr.Code, rr.Body.String())
	}
	var page model.TaskActivityResponse
	decodeInto(f.t, rr, &page)
	return page
}

// shown says whether the task page shows the Activity card.
func (f *activityFixture) shown(task string) bool {
	f.t.Helper()
	rr := doReq(f.t, f.h, "GET", "/api/v1/tasks/"+task+"/page", f.token, nil)
	if rr.Code != http.StatusOK {
		f.t.Fatalf("task page = %d, body %s", rr.Code, rr.Body.String())
	}
	var page model.TaskPage
	decodeInto(f.t, rr, &page)
	return page.HasActivity
}

// rowSummaries are the rows' summaries, in their order.
func rowSummaries(rows []model.TaskActivityRow) []string {
	out := make([]string, len(rows))
	for i, row := range rows {
		out[i] = row.Summary
	}
	return out
}

// TestTaskActivityAttribution: a record belongs to a task by its session id and
// the lease's claim and release (WL-REQ-1730).
func TestTaskActivityAttribution(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	id := f.task()
	f.work(id, "sess-1", 10)
	f.release(id, 20)

	onResource := f.prompt(12, "", "on-resource")
	delete(onResource.Attrs, "session.id")
	onResource.Resource = map[string]string{"session.id": "sess-1"}
	onResource.Service = "codex"
	f.ch.InsertLogs(
		f.prompt(9.99, "sess-1", "before-claim"),
		f.prompt(10, "sess-1", "at-claim"),
		onResource,
		f.prompt(19.99, "sess-1", "before-release"),
		f.prompt(20, "sess-1", "at-release"),
		f.prompt(15, "sess-other", "other-session"),
	)

	rows := f.page(id, "").Activity
	if got, want := rowSummaries(rows), []string{"before-release", "on-resource", "at-claim"}; !slices.Equal(got, want) {
		t.Fatalf("rows = %q, want %q", got, want)
	}
	if r := rows[0]; r.Event != "user_prompt" || r.Session != "sess-1" || r.Agent != "claude-code" || r.Actor != "alice" ||
		!r.At.Equal(f.base.Add(time.Duration(19.99*float64(time.Minute)))) {
		t.Errorf("row = %+v", r)
	}
	if rows[1].Agent != "codex" {
		t.Errorf("agent = %q, want codex", rows[1].Agent)
	}
	if !f.shown(id) {
		t.Errorf("the task page hides the activity of a finished task")
	}
}

// TestTaskActivitySharedSession: a session on two tasks' leases at once gives
// each record to the task whose session started last before it.
func TestTaskActivitySharedSession(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	a, b := f.task(), f.task()
	f.work(a, "sess-1", 0)
	f.work(b, "sess-1", 10)
	f.release(b, 20)
	f.ch.InsertLogs(
		f.prompt(5, "sess-1", "first"),
		f.prompt(15, "sess-1", "second"),
		f.prompt(25, "sess-1", "third"),
	)

	for task, want := range map[string][]string{a: {"third", "first"}, b: {"second"}} {
		if got := rowSummaries(f.page(task, "").Activity); !slices.Equal(got, want) {
			t.Errorf("%s shows %q, want %q", task, got, want)
		}
	}
}

// TestTaskActivityProjectsOnlyTheAllowlist: WL-REQ-1235's attributes reach the
// list and the stream, nothing else does, only rejected tool calls show, and a
// record exported twice shows once.
func TestTaskActivityProjectsOnlyTheAllowlist(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	id := f.task()
	f.work(id, "sess-1", 0)

	secret := []string{
		"prompt", "SECRET-PROMPT", "user.email", "SECRET@example.org", "tool_input", "SECRET-TOOL",
		"agent_type", "SECRET-WRONG-EVENT",
	}
	prompt := f.log(1, "sess-1", "user_prompt", append([]string{"command_name", "lode:work", "event.sequence", "1"}, secret...)...)
	prompt.Body = "SECRET-BODY"
	prompt.Resource = map[string]string{"user.email": "SECRET@example.org"}
	f.ch.InsertLogs(
		prompt, prompt,
		f.log(2, "sess-1", "subagent_completed", "agent_type", "Explore", "total_tool_uses", "7", "duration_ms", "1500", "total_tokens", "900"),
		f.log(3, "sess-1", "skill_activated", "skill.name", "lode:writing-docs"),
		f.log(4, "sess-1", "compaction", "trigger", "auto", "pre_tokens", "150000", "post_tokens", "20000"),
		f.log(5, "sess-1", "tool_decision", "decision", "reject", "tool_name", "Bash", "source", "user_reject"),
		f.log(5.5, "sess-1", "tool_decision", "decision", "accept", "tool_name", "ACCEPTED-TOOL"),
		f.log(6, "sess-1", "permission_mode_changed", "from_mode", "default", "to_mode", "plan"),
		f.log(7, "sess-1", "api_retries_exhausted", "status_code", "529", "total_attempts", "11"),
		f.log(8, "sess-1", "api_request", "model", "UNLISTED-EVENT"),
	)

	list := doReq(t, f.h, "GET", "/api/v1/tasks/"+id+"/activity", f.token, nil).Body.String()
	rec := f.stream(id, "?after=0", "", "api_retries_exhausted")
	for name, body := range map[string]string{"list": list, "stream": rec.body()} {
		for _, want := range []string{
			"lode:work", "Explore 7 tool calls 1.5s 900 tokens", "lode:writing-docs",
			"auto 150000 → 20000 tokens", "Bash rejected user_reject", "default → plan", "529 11 attempts",
		} {
			if !strings.Contains(body, want) {
				t.Errorf("%s missing %q:\n%s", name, want, body)
			}
		}
		for _, out := range []string{"SECRET", "ACCEPTED-TOOL", "UNLISTED-EVENT"} {
			if strings.Contains(body, out) {
				t.Errorf("%s holds %q:\n%s", name, out, body)
			}
		}
		if n := strings.Count(body, `"event":"user_prompt"`); n != 1 {
			t.Errorf("%s shows the record exported twice %d times", name, n)
		}
	}
}

// TestTaskActivityPages: 200 rows at most, newest first, and next_before pages
// back to the first without a gap or a repeat (WL-REQ-1237).
func TestTaskActivityPages(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	id := f.task()
	f.work(id, "sess-1", 0)
	var logs []clickhousetest.Log
	want := make([]string, 405)
	for i := range want {
		// Two records of one nanosecond at the page's edge: the cursor has to
		// tell them apart.
		name := fmt.Sprintf("row-%03d", i)
		logs = append(logs, f.prompt(float64(i/2+1)/10, "sess-1", name))
		want[i] = name
	}
	f.ch.InsertLogs(logs...)

	var got, ids []string
	var sizes []int
	for query := ""; ; {
		page := f.page(id, query)
		sizes = append(sizes, len(page.Activity))
		got = append(got, rowSummaries(page.Activity)...)
		for _, row := range page.Activity {
			ids = append(ids, row.ID)
		}
		if page.NextBefore == "" {
			break
		}
		query = "?before=" + page.NextBefore
	}
	if !slices.Equal(sizes, []int{200, 200, 5}) {
		t.Errorf("pages hold %v rows, want 200, 200 and 5", sizes)
	}
	// IDs compare as text in the order of the log.
	if !slices.IsSortedFunc(ids, func(a, b string) int { return strings.Compare(b, a) }) {
		t.Errorf("rows are not newest first: %q", ids)
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("the pages do not hold every row once: %q", got)
	}
	if page := f.page(id, "?limit=3"); len(page.Activity) != 3 || page.NextBefore != page.Activity[2].ID {
		t.Errorf("limit=3 = %+v", page)
	}
	// A replay drains past one page.
	rec := f.stream(id, "?after=0", "", "row-404")
	if n := strings.Count(rec.body(), "event: activity"); n != 405 {
		t.Errorf("replayed %d rows, want 405", n)
	}
}

// TestTaskActivityCardAbsent: no card for a task with nothing to show, and none
// at all without a ClickHouse (WL-REQ-1234, WL-REQ-1237).
func TestTaskActivityCardAbsent(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	if f.shown(f.task()) {
		t.Errorf("Activity card for a task no agent worked")
	}
	// A held task with a running session keeps the card with no rows yet.
	held := f.task()
	f.work(held, "sess-1", 0)
	if page := f.page(held, ""); !f.shown(held) || page.Activity == nil || len(page.Activity) != 0 {
		t.Errorf("running session: shown %v, page %+v; want the card with no rows", f.shown(held), page)
	}

	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	g := &activityFixture{t: t, st: st, h: h, token: token, base: time.Now().UTC()}
	st.SetNowFunc(func() time.Time { return g.now })
	id := g.task()
	g.work(id, "sess-1", 0)
	if page := g.page(id, ""); g.shown(id) || len(page.Activity) != 0 {
		t.Errorf("no LODE_CLICKHOUSE_DSN: shown %v, page %+v; want neither", g.shown(id), page)
	}
	if rr := doReq(t, h, "GET", "/api/v1/tasks/"+id+"/activity/events", token, nil); rr.Code != http.StatusNoContent {
		t.Errorf("stream with no ClickHouse = %d, want 204", rr.Code)
	}
}

// TestTaskActivityClickHouseDown: the card stays to say what failed, the rest
// of the page is served, and the stream stays open (WL-REQ-1234, WL-REQ-1732).
func TestTaskActivityClickHouseDown(t *testing.T) {
	t.Parallel()
	api.SetStreamPollInterval(t, 10*time.Millisecond)
	api.SetStreamHeartbeatInterval(t, 30*time.Millisecond)
	st, h, token := newTestServerWithConfig(t, api.Config{WebOpen: true, ClickHouseDSN: "http://u:p@127.0.0.1:1"})
	createProject(t, st, "proj")
	f := &activityFixture{t: t, st: st, h: h, token: token, base: time.Now().UTC()}
	st.SetNowFunc(func() time.Time { return f.now })
	id := f.task()
	f.work(id, "sess-1", -1)
	f.release(id, 1)

	if !f.shown(id) {
		t.Errorf("the task page hides the card that says what failed")
	}
	rr := doReq(t, h, "GET", "/api/v1/tasks/"+id+"/activity", token, nil)
	if rr.Code != http.StatusBadGateway || !strings.Contains(rr.Body.String(), "activity could not be read from ClickHouse") {
		t.Errorf("list = %d %s, want 502", rr.Code, rr.Body.String())
	}
	for _, query := range []string{"", "?after=0"} {
		rec := f.stream(id, query, "", ":\n\n:\n\n")
		if got := rec.body(); !strings.Contains(got, ":\n\n:\n\n") || strings.Contains(got, "event:") {
			t.Errorf("stream %q over a dead ClickHouse: %q", query, got)
		}
	}
}

// TestTaskActivityStreamResumes: a reconnect from Last-Event-ID neither loses
// nor repeats a record, including one that shares its timestamp with another
// (WL-REQ-1732).
func TestTaskActivityStreamResumes(t *testing.T) {
	t.Parallel()
	api.SetStreamPollInterval(t, 20*time.Millisecond)
	f := newActivityFixture(t)
	id := f.task()
	f.work(id, "sess-1", 0)
	f.ch.InsertLogs(f.prompt(1, "sess-1", "twin-a"), f.prompt(1, "sess-1", "twin-b"), f.prompt(2, "sess-1", "later"))

	all := f.stream(id, "?after=0", "", "later").body()
	ids := regexp.MustCompile(`(?m)^id: (\S+)$`).FindAllStringSubmatch(all, -1)
	if len(ids) != 3 || !strings.Contains(all, "event: activity\ndata: {\"id\":\""+ids[0][1]+`"`) {
		t.Fatalf("want three rows with their ids:\n%s", all)
	}
	if strings.Index(all, "twin-a") > strings.Index(all, "later") {
		t.Errorf("the stream is not oldest first:\n%s", all)
	}
	first, second := "twin-a", "twin-b"
	if strings.Index(all, first) > strings.Index(all, second) {
		first, second = second, first
	}

	// Last-Event-ID wins over ?after.
	rest := f.stream(id, "?after=0", ids[0][1], "later").body()
	if strings.Contains(rest, first) || !strings.Contains(rest, second) ||
		strings.Count(rest, "event: activity") != 2 {
		t.Errorf("resume after the first twin:\n%s", rest)
	}
}

// TestTaskActivityStreamStartsAtTheHead: with no cursor the follow sends only
// what arrives after it opened.
func TestTaskActivityStreamStartsAtTheHead(t *testing.T) {
	t.Parallel()
	api.SetStreamPollInterval(t, 20*time.Millisecond)
	api.SetStreamHeartbeatInterval(t, 100*time.Millisecond)
	f := newActivityFixture(t)
	id := f.task()
	f.work(id, "sess-1", 0)
	f.ch.InsertLogs(f.prompt(1, "sess-1", "old-row"))

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	rec := &activityRecorder{ResponseRecorder: httptest.NewRecorder(), cancel: cancel, await: "new-row", idle: make(chan struct{})}
	served := make(chan struct{})
	go func() {
		defer close(served)
		f.h.ServeHTTP(rec, f.follow(ctx, id, ""))
	}()
	select {
	case <-rec.idle:
	case <-ctx.Done():
		t.Fatal("stream never sent a heartbeat")
	}
	f.ch.InsertLogs(f.prompt(2, "sess-1", "new-row"))
	<-served
	if body := rec.body(); !strings.Contains(body, "new-row") || strings.Contains(body, "old-row") {
		t.Errorf("stream with no cursor:\n%s", body)
	}
}

func TestTaskActivityRefusals(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	id := f.task()
	for path, want := range map[string]int{
		// An unknown task answers 404 like every other task route.
		"WL-NOPE/activity":               http.StatusNotFound,
		"WL-NOPE/activity/events":        http.StatusNotFound,
		id + "/activity/events?after=12": http.StatusUnprocessableEntity,
		id + "/activity?before=12":       http.StatusUnprocessableEntity,
		id + "/activity?limit=201":       http.StatusUnprocessableEntity,
		id + "/activity?limit=-1":        http.StatusUnprocessableEntity,
	} {
		if rr := doReq(t, f.h, "GET", "/api/v1/tasks/"+path, f.token, nil); rr.Code != want {
			t.Errorf("%s = %d, want %d", path, rr.Code, want)
		}
	}
}

// follow is the request that opens a task's activity stream.
func (f *activityFixture) follow(ctx context.Context, task, query string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/tasks/"+task+"/activity/events"+query, nil).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+f.token)
	return req
}

// stream follows a task's activity until await appears or ten seconds pass.
func (f *activityFixture) stream(task, query, lastEventID, await string) *activityRecorder {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(f.t.Context(), 10*time.Second)
	f.t.Cleanup(cancel)
	req := f.follow(ctx, task, query)
	if lastEventID != "" {
		req.Header.Set("Last-Event-ID", lastEventID)
	}
	rec := &activityRecorder{ResponseRecorder: httptest.NewRecorder(), cancel: cancel, await: await, idle: make(chan struct{})}
	f.h.ServeHTTP(rec, req)
	return rec
}

// activityRecorder records an SSE stream. It cancels the request once await
// appears, so a handler that follows forever returns, and closes idle on the
// first heartbeat. Writes are locked so a test can read from another goroutine.
type activityRecorder struct {
	*httptest.ResponseRecorder
	mu     sync.Mutex
	buf    strings.Builder
	idle   chan struct{}
	went   bool
	done   bool
	cancel context.CancelFunc
	await  string
}

func (w *activityRecorder) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf.Write(p)
	body := w.buf.String()
	if !w.went && strings.Contains(body, ":\n\n") {
		w.went = true
		close(w.idle)
	}
	// Frames end with a blank line, so the whole frame holding await is in.
	if !w.done && strings.Contains(body, w.await) && strings.HasSuffix(body, "\n\n") {
		w.done = true
		w.cancel()
	}
	return w.ResponseRecorder.Write(p)
}

func (w *activityRecorder) body() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String()
}
