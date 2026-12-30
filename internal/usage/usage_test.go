package usage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/sunstoneinstitute/worklode/internal/clickhouse"
	"github.com/sunstoneinstitute/worklode/internal/clickhouse/clickhousetest"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// noon is the fixture's day: claude-sonnet-5 costs 2 USD in and 10 USD out per
// million tokens, from the seeded price table.
var noon = time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)

type fixture struct {
	*testing.T
	st   *store.Store
	ch   *clickhousetest.DB
	sync *Syncer
	now  time.Time
}

// newFixture has a project demo with the repo acme/demo and an empty
// ClickHouse, at one hour before midnight of noon's day.
func newFixture(t *testing.T) *fixture {
	t.Helper()
	t.Parallel()
	f := &fixture{T: t, st: store.OpenTestStore(t), ch: clickhousetest.New(t), now: noon.Add(11 * time.Hour)}
	f.st.SetNowFunc(func() time.Time { return f.now })
	f.sync = &Syncer{Store: f.st, ClickHouse: f.ch.Client(), Metrics: NewMetrics(prometheus.NewRegistry()),
		Now: func() time.Time { return f.now }}
	ctx := t.Context()
	if err := f.st.CreateProject(ctx, "demo", "Demo", "WL"); err != nil {
		t.Fatal(err)
	}
	if err := f.st.AddRepo(ctx, "demo", "acme/demo"); err != nil {
		t.Fatal(err)
	}
	if err := f.st.CreateActor(ctx, "stig", "human", "Stig", true); err != nil {
		t.Fatal(err)
	}
	return f
}

// at runs fn with the store's clock at t.
func (f *fixture) at(t time.Time, fn func()) {
	was := f.now
	f.now = t
	defer func() { f.now = was }()
	fn()
}

// lease makes a task and holds a lease on it from claimed to released, with
// session registered on it at started. A zero released leaves it held.
func (f *fixture) lease(session string, claimed, started, released time.Time) (taskID string) {
	f.Helper()
	ctx := f.Context()
	f.at(claimed, func() {
		if _, _, err := f.st.RecordEvent(ctx, "cli", fmt.Sprintf("seed-%s-%d", session, claimed.UnixNano()), "test.seed", nil,
			func(tx *sql.Tx, eventID int64) error {
				task, err := store.CreateTask(tx, claimed, store.TaskInput{ProjectID: "demo", Title: "Work", Priority: "medium", Kind: "bug"}, eventID)
				if err == nil {
					taskID = task.ID
				}
				return err
			}); err != nil {
			f.Fatal(err)
		}
		if _, err := f.st.Claim(ctx, taskID, "stig", "host:/"+taskID, 1000*time.Hour); err != nil {
			f.Fatal(err)
		}
	})
	f.at(started, func() {
		if _, err := f.st.TouchAgentSession(ctx, taskID, "stig", "claude-code", "", session); err != nil {
			f.Fatal(err)
		}
	})
	if !released.IsZero() {
		f.at(released, func() {
			if err := f.st.Release(ctx, taskID, "stig"); err != nil {
				f.Fatal(err)
			}
		})
	}
	return taskID
}

// point is a minute's worth of tokens ending at at. extra are attribute
// name-value pairs, and an empty value removes the default.
func point(session string, at time.Time, class string, tokens float64, extra ...string) clickhousetest.Metric {
	return clickhousetest.Metric{Start: at.Add(-time.Minute), At: at, Value: tokens, Attrs: with(map[string]string{
		"session.id": session, "type": class, "model": "claude-sonnet-5", "effort": "high", "query_source": "main",
		"vcs.owner.name": "acme", "vcs.repository.name": "demo"}, extra)}
}

// request is one api_request event.
func request(session, id string, at time.Time, extra ...string) clickhousetest.Log {
	return clickhousetest.Log{At: at, Attrs: with(map[string]string{
		"event.name": "api_request", "session.id": session, "request_id": id, "model": "claude-sonnet-5",
		"query_source": "repl_main_thread", "speed": "normal"}, extra)}
}

func with(attrs map[string]string, extra []string) map[string]string {
	for i := 0; i < len(extra); i += 2 {
		if attrs[extra[i]] = extra[i+1]; extra[i+1] == "" {
			delete(attrs, extra[i])
		}
	}
	return attrs
}

func (f *fixture) run() {
	f.Helper()
	if err := f.sync.RunOnce(f.Context()); err != nil {
		f.Fatalf("RunOnce: %v", err)
	}
}

// want compares every stored usage row, each written as
// "where day model effort speed: in 5m 1h read out cost".
func (f *fixture) want(rows ...string) {
	f.Helper()
	got := []string{}
	q, err := f.st.DBForTests().Query(`
		SELECT where_, usage_day::text, model, effort, speed, input_tokens, cache_write_5m_tokens, cache_write_1h_tokens,
		       cache_read_tokens, output_tokens, COALESCE(cost_amount::text, 'unpriced')
		  FROM (SELECT l.task_id AS where_, usage_day, model, effort, speed, u.input_tokens, cache_write_5m_tokens,
		               cache_write_1h_tokens, cache_read_tokens, u.output_tokens, u.cost_amount
		          FROM agent_session_usage u JOIN agent_sessions s ON s.id = u.agent_session_id JOIN leases l ON l.id = s.lease_id
		        UNION ALL
		        SELECT project_id, usage_day, model, effort, speed, input_tokens, cache_write_5m_tokens,
		               cache_write_1h_tokens, cache_read_tokens, output_tokens, cost_amount
		          FROM project_overhead_usage) u`)
	if err != nil {
		f.Fatal(err)
	}
	defer q.Close()
	for q.Next() {
		var where, d, model, effort, speed, cost string
		var in, w5, w1, read, out int64
		if err := q.Scan(&where, &d, &model, &effort, &speed, &in, &w5, &w1, &read, &out, &cost); err != nil {
			f.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s %s %s %s %s: %d %d %d %d %d %s", where, d, model, effort, speed, in, w5, w1, read, out, cost))
	}
	if err := q.Err(); err != nil {
		f.Fatal(err)
	}
	slices.Sort(got)
	slices.Sort(rows)
	if !slices.Equal(got, rows) {
		f.Errorf("stored usage:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(rows, "\n  "))
	}
}

func (f *fixture) wantTokens(task, overhead, none float64) {
	f.Helper()
	for attribution, want := range map[string]float64{attributedTask: task, attributedOverhead: overhead, unattributed: none} {
		if got := testutil.ToFloat64(f.sync.Metrics.tokens.WithLabelValues(attribution)); got != want {
			f.Errorf("window tokens %s = %v, want %v", attribution, got, want)
		}
	}
}

func TestSessionOverTwoTasks(t *testing.T) {
	f := newFixture(t)
	first := f.lease("s1", noon, noon, noon.Add(time.Hour))
	second := f.lease("s1", noon.Add(time.Hour), noon.Add(time.Hour), time.Time{})
	f.ch.InsertMetrics(
		point("s1", noon.Add(30*time.Minute), "input", 100),
		point("s1", noon.Add(30*time.Minute), "output", 10),
		// Ends just after the release, but most of its minute lies before it.
		point("s1", noon.Add(time.Hour+20*time.Second), "output", 1),
		point("s1", noon.Add(90*time.Minute), "output", 1000),
	)
	f.run()
	f.want(
		first+" 2026-07-20 claude-sonnet-5 high standard: 100 0 0 0 11 0.000310",
		second+" 2026-07-20 claude-sonnet-5 high standard: 0 0 0 0 1000 0.010000",
	)
	f.wantTokens(1111, 0, 0)
}

func TestModelsAndEffortsInOneSession(t *testing.T) {
	f := newFixture(t)
	task := f.lease("s1", noon, noon, time.Time{})
	at := noon.Add(time.Minute)
	f.ch.InsertMetrics(
		point("s1", at, "output", 100),
		point("s1", at, "output", 200, "effort", "low"),
		point("s1", at, "output", 300, "effort", ""),
		point("s1", at, "output", 400, "query_source", "subagent", "agent.name", "Explore"),
		point("s1", at, "output", 500, "model", "claude-unheard-of"),
	)
	f.run()
	f.want(
		task+" 2026-07-20 claude-sonnet-5 high standard: 0 0 0 0 500 0.005000",
		task+" 2026-07-20 claude-sonnet-5 low standard: 0 0 0 0 200 0.002000",
		task+" 2026-07-20 claude-sonnet-5  standard: 0 0 0 0 300 0.003000",
		task+" 2026-07-20 claude-unheard-of high standard: 0 0 0 0 500 unpriced",
	)
}

func TestMidnightSplitsByEndOfInterval(t *testing.T) {
	f := newFixture(t)
	f.now = noon.Add(13 * time.Hour)
	task := f.lease("s1", noon, noon, time.Time{})
	midnight := noon.Add(12 * time.Hour)
	f.ch.InsertMetrics(
		point("s1", midnight.Add(-time.Nanosecond), "output", 100),
		point("s1", midnight, "output", 1000),
	)
	f.run()
	f.want(
		task+" 2026-07-20 claude-sonnet-5 high standard: 0 0 0 0 100 0.001000",
		task+" 2026-07-21 claude-sonnet-5 high standard: 0 0 0 0 1000 0.010000",
	)
}

func TestRepeatedExportCountsOnce(t *testing.T) {
	f := newFixture(t)
	task := f.lease("s1", noon, noon, time.Time{})
	at := noon.Add(time.Minute)
	points := []clickhousetest.Metric{
		point("s1", at, "output", 100),
		// Two points of one interval that differ in the skill alone.
		point("s1", at, "output", 100, "skill.name", "lode:start-agent-loop"),
		point("s1", at.Add(time.Minute), "output", 100),
	}
	f.ch.InsertMetrics(points...)
	f.ch.InsertMetrics(points...)
	f.run()
	f.want(task + " 2026-07-20 claude-sonnet-5 high standard: 0 0 0 0 300 0.003000")
}

// The session moves to a second lease while the first is still held. Records
// go to the lease it was registered on last by then.
func TestSessionOnTwoLeasesAtOnce(t *testing.T) {
	f := newFixture(t)
	first := f.lease("s1", noon, noon, noon.Add(3*time.Hour))
	second := f.lease("s1", noon.Add(-time.Hour), noon.Add(time.Hour), noon.Add(2*time.Hour))
	f.ch.InsertMetrics(
		point("s1", noon.Add(-30*time.Minute), "output", 1), // only the second is held
		point("s1", noon.Add(30*time.Minute), "output", 10), // not yet registered on the second
		point("s1", noon.Add(90*time.Minute), "output", 100),
		point("s1", noon.Add(150*time.Minute), "output", 1000), // the second is released
	)
	f.run()
	f.want(
		first+" 2026-07-20 claude-sonnet-5 high standard: 0 0 0 0 1010 0.010100",
		second+" 2026-07-20 claude-sonnet-5 high standard: 0 0 0 0 101 0.001010",
	)
}

// The task page's activity and the ledger name the same task for every moment
// of three leases that overlap, claimed and registered in different orders.
func TestLedgerAgreesWithActivity(t *testing.T) {
	f := newFixture(t)
	minute := func(m int) time.Time { return noon.Add(time.Duration(m) * time.Minute) }
	tasks := []string{
		f.lease("s1", minute(0), minute(10), minute(50)),
		f.lease("s1", minute(5), minute(40), minute(60)),
		f.lease("s1", minute(20), minute(30), time.Time{}),
	}
	var points []clickhousetest.Metric
	owners := map[string]string{} // by effort, which carries the minute here
	for m := -2; m < 70; m += 2 {
		effort := fmt.Sprint(m)
		p := point("s1", minute(m), "output", 1, "effort", effort)
		p.Start = p.At
		points = append(points, p)
		for _, task := range tasks {
			windows, err := f.st.TaskSessionWindows(t.Context(), task)
			if err != nil {
				t.Fatal(err)
			}
			if slices.ContainsFunc(windows, func(w store.SessionWindow) bool { return w.Contains(p.At) }) {
				if owners[effort] != "" {
					t.Errorf("minute %d belongs to %s and %s", m, owners[effort], task)
				}
				owners[effort] = task
			}
		}
	}
	f.ch.InsertMetrics(points...)
	f.run()
	rows, err := f.st.DBForTests().Query(`SELECT u.effort, l.task_id FROM agent_session_usage u
		JOIN agent_sessions s ON s.id = u.agent_session_id JOIN leases l ON l.id = s.lease_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	billed := map[string]string{}
	for rows.Next() {
		var effort, task string
		if err := rows.Scan(&effort, &task); err != nil {
			t.Fatal(err)
		}
		billed[effort] = task
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(billed, owners) {
		t.Errorf("the ledger bills %v\nactivity says  %v", billed, owners)
	}
	// Minute 6: neither had started, and the first starts earliest.
	for m, want := range map[string]string{"-2": "", "6": tasks[0], "20": tasks[0], "30": tasks[2], "40": tasks[1], "60": tasks[2]} {
		if owners[m] != want {
			t.Errorf("minute %s belongs to %q, want %q", m, owners[m], want)
		}
	}
}

func TestUsageOutsideALease(t *testing.T) {
	f := newFixture(t)
	task := f.lease("s1", noon, noon, noon.Add(time.Hour))
	f.ch.InsertMetrics(
		point("s1", noon.Add(-time.Hour), "output", 1),
		point("s1", noon.Add(30*time.Minute), "output", 10),
		point("s1", noon.Add(2*time.Hour), "output", 100),
		point("s2", noon, "output", 1000),
		point("s3", noon, "output", 10_000, "vcs.repository.name", "not-mapped"),
		point("s4", noon, "output", 100_000, "vcs.repository.name", "", "vcs.owner.name", ""),
		point("", noon, "output", 1_000_000),
	)
	f.run()
	f.want(
		task+" 2026-07-20 claude-sonnet-5 high standard: 0 0 0 0 10 0.000100",
		"demo 2026-07-20 claude-sonnet-5 high standard: 0 0 0 0 101 0.001010",
		"demo 2026-07-20 claude-sonnet-5 high standard: 0 0 0 0 1000 0.010000",
	)
	f.wantTokens(10, 1101, 1_110_000)
}

// Claude Code can put the session and the repository on the resource. The
// record's own attribute wins (WL-REQ-1730).
func TestAttributesFromTheResource(t *testing.T) {
	f := newFixture(t)
	task := f.lease("s1", noon, noon, time.Time{})
	bare := []string{"session.id", "", "vcs.owner.name", "", "vcs.repository.name", ""}
	onResource := point("", noon.Add(time.Minute), "output", 10, bare...)
	onResource.Resource = map[string]string{"session.id": "s1"}
	both := point("s1", noon.Add(time.Minute), "output", 100)
	both.Resource = map[string]string{"session.id": "other"}
	overhead := point("", noon.Add(time.Minute), "output", 1000, bare...)
	overhead.Resource = map[string]string{"session.id": "s2", "vcs.owner.name": "acme", "vcs.repository.name": "demo"}
	f.ch.InsertMetrics(onResource, both, overhead)
	f.run()
	f.want(
		task+" 2026-07-20 claude-sonnet-5 high standard: 0 0 0 0 110 0.001100",
		"demo 2026-07-20 claude-sonnet-5 high standard: 0 0 0 0 1000 0.010000",
	)
}

func TestClickHouseDown(t *testing.T) {
	f := newFixture(t)
	f.lease("s1", noon, noon, time.Time{})
	f.ch.InsertMetrics(point("s1", noon.Add(time.Minute), "output", 100))
	f.run()
	before := "WL-1 2026-07-20 claude-sonnet-5 high standard: 0 0 0 0 100 0.001000"
	f.want(before)

	down, err := clickhouse.Open("http://default@127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	up := f.sync.ClickHouse
	f.sync.ClickHouse = down
	last, err := f.st.LastUsageSync(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	f.ch.InsertMetrics(point("s1", noon.Add(24*time.Hour), "output", 1000))
	f.now = noon.Add(6 * 24 * time.Hour)
	if err := f.sync.RunOnce(t.Context()); !errors.Is(err, clickhouse.ErrUnavailable) {
		t.Fatalf("RunOnce without ClickHouse: %v, want ErrUnavailable", err)
	}
	f.want(before)
	if at, err := f.st.LastUsageSync(t.Context()); err != nil || !at.Equal(last) {
		t.Errorf("last success moved to %v, %v; want %v", at, err, last)
	}

	// Six days later the first day's records are outside the usual window.
	f.sync.ClickHouse = up
	f.run()
	f.want(before, "WL-1 2026-07-21 claude-sonnet-5 high standard: 0 0 0 0 1000 0.010000")
	for outcome, want := range map[string]float64{outcomeOK: 2, outcomeError: 1, outcomeSkipped: 0} {
		if got := testutil.ToFloat64(f.sync.Metrics.runs.WithLabelValues(outcome)); got != want {
			t.Errorf("runs %s = %v, want %v", outcome, got, want)
		}
	}
	if got := testutil.ToFloat64(f.sync.Metrics.lastSuccess); got != float64(f.now.Unix()) {
		t.Errorf("last success = %v, want %v", got, f.now.Unix())
	}
}

// ClickHouse drops its oldest day while the store keeps what it recorded, and
// a session that lost one day there loses none here.
func TestExpiredPartitionsKeepHistory(t *testing.T) {
	f := newFixture(t)
	task := f.lease("s1", noon.Add(-48*time.Hour), noon.Add(-48*time.Hour), time.Time{})
	f.ch.InsertMetrics(
		point("s1", noon.Add(-24*time.Hour), "output", 100),
		point("s1", noon, "output", 1000),
	)
	f.run()
	history := []string{
		task + " 2026-07-19 claude-sonnet-5 high standard: 0 0 0 0 100 0.001000",
		task + " 2026-07-20 claude-sonnet-5 high standard: 0 0 0 0 1000 0.010000",
	}
	f.want(slices.Clone(history)...)
	f.ch.Exec("ALTER TABLE token_points DROP PARTITION '2026-07-19'")
	f.run()
	f.want(slices.Clone(history)...)
	f.ch.Exec("TRUNCATE TABLE token_points")
	f.run()
	f.want(slices.Clone(history)...)
	f.now = noon.Add(60 * 24 * time.Hour)
	f.run()
	f.want(history...)
}

func TestCacheWritesSplitByRequests(t *testing.T) {
	f := newFixture(t)
	task := f.lease("s1", noon, noon, time.Time{})
	at := noon.Add(time.Minute)
	writes := func(five, hour string) []string {
		return []string{"cache_creation_5m_tokens", five, "cache_creation_1h_tokens", hour}
	}
	f.ch.InsertMetrics(
		point("s1", at, "cacheCreation", 1000),
		point("s1", at, "cacheCreation", 200, "query_source", "subagent"),
		point("s1", at, "cacheCreation", 30, "query_source", "auxiliary"),
		point("s1", at, "cacheCreation", 4000, "effort", "low", "model", "claude-opus-5"),
	)
	r1 := request("s1", "r1", at, writes("100", "300")...)
	f.ch.InsertLogs(r1, request("s1", "r2", at.Add(time.Second), writes("100", "0")...),
		request("other", "r3", at, writes("9999", "0")...))
	r1.At = r1.At.Add(time.Second) // the same request, exported again
	f.ch.InsertLogs(r1)
	f.run()
	f.want(
		// 1000 at 200:300 from the requests, then 200 and 30 with none: five minutes.
		task+" 2026-07-20 claude-sonnet-5 high standard: 0 630 600 0 0 0.003975",
		// No request of this model: the main conversation writes for an hour.
		task+" 2026-07-20 claude-opus-5 low standard: 0 0 4000 0 0 0.040000",
	)
}

func TestCacheWritesFollowTheirOwnSource(t *testing.T) {
	f := newFixture(t)
	task := f.lease("s1", noon, noon, time.Time{})
	at := noon.Add(time.Minute)
	sources := map[string]string{"main": "sdk", "subagent": "agent:builtin:Explore", "auxiliary": "compact"}
	for i, source := range slices.Sorted(maps.Keys(sources)) {
		f.ch.InsertMetrics(point("s1", at, "cacheCreation", 100, "query_source", source, "effort", source))
		five, hour := "0", "7"
		if source == "main" {
			five, hour = "7", "0"
		}
		f.ch.InsertLogs(request("s1", fmt.Sprint(i), at, "query_source", sources[source],
			"cache_creation_5m_tokens", five, "cache_creation_1h_tokens", hour))
	}
	f.run()
	f.want(
		task+" 2026-07-20 claude-sonnet-5 main standard: 0 100 0 0 0 0.000250",
		task+" 2026-07-20 claude-sonnet-5 subagent standard: 0 0 100 0 0 0.000400",
		task+" 2026-07-20 claude-sonnet-5 auxiliary standard: 0 0 100 0 0 0.000400",
	)
}

func TestFastSpeed(t *testing.T) {
	f := newFixture(t)
	if err := f.st.UpsertModelPrice(t.Context(), store.ModelPrice{Model: "claude-sonnet-5", Speed: "fast",
		EffectiveFrom: noon.Truncate(24 * time.Hour), InputMicros: 20_000_000, OutputMicros: 100_000_000}); err != nil {
		t.Fatal(err)
	}
	split := f.lease("s1", noon, noon, time.Time{})
	named := f.lease("s2", noon.Add(time.Minute), noon.Add(time.Minute), time.Time{})
	at := noon.Add(5 * time.Minute)
	f.ch.InsertMetrics(
		point("s1", at, "input", 100), point("s1", at, "output", 1000),
		// The counter names the speed itself, so the requests are not asked.
		point("s2", at, "output", 1), point("s2", at, "output", 10, "speed", "fast"),
	)
	for _, s := range []string{"s1", "s2"} {
		f.ch.InsertLogs(
			request(s, s+"-1", at, "input_tokens", "100", "output_tokens", "10"),
			request(s, s+"-2", at, "speed", "fast", "output_tokens", "30"))
	}
	f.run()
	f.want(
		split+" 2026-07-20 claude-sonnet-5 high standard: 100 0 0 0 250 0.002700",
		split+" 2026-07-20 claude-sonnet-5 high fast: 0 0 0 0 750 0.075000",
		named+" 2026-07-20 claude-sonnet-5 high standard: 0 0 0 0 1 0.000010",
		named+" 2026-07-20 claude-sonnet-5 high fast: 0 0 0 0 10 0.001000",
	)
}

func TestRunningTwiceWritesOnce(t *testing.T) {
	f := newFixture(t)
	task := f.lease("s1", noon, noon, time.Time{})
	f.ch.InsertMetrics(point("s1", noon.Add(time.Minute), "output", 100), point("s2", noon, "output", 7))
	want := []string{
		task + " 2026-07-20 claude-sonnet-5 high standard: 0 0 0 0 100 0.001000",
		"demo 2026-07-20 claude-sonnet-5 high standard: 0 0 0 0 7 0.000070",
	}
	for range 3 {
		f.run()
		f.want(slices.Clone(want)...)
	}
	if got := testutil.ToFloat64(f.sync.Metrics.rows); got != 2 {
		t.Errorf("rows written = %v, want 2", got)
	}
	// A late record adds to the day.
	f.ch.InsertMetrics(point("s1", noon.Add(2*time.Minute), "output", 100))
	f.run()
	f.want(task+" 2026-07-20 claude-sonnet-5 high standard: 0 0 0 0 200 0.002000", want[1])
}

// A cumulative point repeats the total so far. Adding those up would bill the
// session several times over, so they are left out.
func TestCumulativePointsIgnored(t *testing.T) {
	f := newFixture(t)
	task := f.lease("s1", noon, noon, time.Time{})
	total := point("s1", noon.Add(time.Minute), "output", 5000)
	total.Cumulative = true
	f.ch.InsertMetrics(total, point("s1", noon.Add(2*time.Minute), "output", 100),
		point("s1", noon.Add(2*time.Minute), "a-new-type", 100))
	f.run()
	f.want(task + " 2026-07-20 claude-sonnet-5 high standard: 0 0 0 0 100 0.001000")
}

// Rows from the Edge Agent, which reported usage before this did: a day
// ClickHouse has records of is replaced, a day it has none of stays.
func TestRowsFromBeforeStay(t *testing.T) {
	f := newFixture(t)
	task := f.lease("s1", noon.Add(-48*time.Hour), noon.Add(-48*time.Hour), time.Time{})
	windows, err := f.st.SessionWindows(t.Context(), []string{"s1"})
	if err != nil {
		t.Fatal(err)
	}
	today := noon.Truncate(24 * time.Hour)
	yesterday := today.Add(-24 * time.Hour)
	bucket := func(d time.Time) []store.SessionUsageBucket {
		return []store.SessionUsageBucket{{Day: d, Model: "claude-sonnet-5", Tokens: store.TokenCounts{Output: 9}}}
	}
	if _, err := f.st.ReplaceSessionUsage(t.Context(), store.SessionUsage{SessionID: "s1", Agent: "claude-code",
		Days:     []time.Time{yesterday, today},
		Tasks:    map[int64][]store.SessionUsageBucket{windows["s1"][0].RowID: append(bucket(yesterday), bucket(today)...)},
		Overhead: map[string][]store.SessionUsageBucket{"demo": bucket(today)}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.ReplaceSessionUsage(t.Context(), store.SessionUsage{SessionID: "s2", Agent: "claude-code",
		Days: []time.Time{today}, Overhead: map[string][]store.SessionUsageBucket{"demo": bucket(today)}}); err != nil {
		t.Fatal(err)
	}
	f.ch.InsertMetrics(point("s1", noon, "output", 100),
		// No task and no mapped repo: there is nothing better to store.
		point("s2", noon, "output", 100, "vcs.repository.name", "not-mapped"))
	f.run()
	f.want(
		task+" 2026-07-19 claude-sonnet-5  standard: 0 0 0 0 9 0.000090",
		task+" 2026-07-20 claude-sonnet-5 high standard: 0 0 0 0 100 0.001000",
		"demo 2026-07-20 claude-sonnet-5  standard: 0 0 0 0 9 0.000090",
	)
}

func TestCodexResponses(t *testing.T) {
	f := newFixture(t)
	if err := f.st.UpsertModelPrice(t.Context(), store.ModelPrice{Model: "gpt-test", EffectiveFrom: noon.Truncate(24 * time.Hour),
		InputMicros: 1_000_000, OutputMicros: 10_000_000, CacheReadMicros: 100_000}); err != nil {
		t.Fatal(err)
	}
	task := f.lease("c1", noon, noon, time.Time{})
	response := func(at time.Time, extra ...string) clickhousetest.Log {
		return clickhousetest.Log{At: at, Service: "codex_cli_rs", Scope: "codex_otel", Attrs: with(map[string]string{
			"event.name": "codex.sse_event", "event.kind": "response.completed", "conversation.id": "c1", "model": "gpt-test",
			"input_token_count": "1000", "cached_token_count": "600", "output_token_count": "50", "reasoning_token_count": "20"}, extra)}
	}
	first := response(noon.Add(time.Minute))
	f.ch.InsertLogs(first, first, response(noon.Add(2*time.Minute)),
		response(noon.Add(3*time.Minute), "event.kind", "response.created"),
		response(noon.Add(4*time.Minute), "conversation.id", "c2", "vcs.owner.name", "acme", "vcs.repository.name", "demo"))
	f.run()
	f.want(
		task+" 2026-07-20 gpt-test  standard: 800 0 0 1200 100 0.001920",
		"demo 2026-07-20 gpt-test  standard: 400 0 0 600 50 0.000960",
	)
	var agent string
	if err := f.st.DBForTests().QueryRow(`SELECT agent FROM project_overhead_usage`).Scan(&agent); err != nil || agent != "codex" {
		t.Errorf("overhead agent = %q, %v; want codex", agent, err)
	}
}

func TestOneServerReadsAtATime(t *testing.T) {
	f := newFixture(t)
	f.lease("s1", noon, noon, time.Time{})
	f.ch.InsertMetrics(point("s1", noon.Add(time.Minute), "output", 100))
	unlock, ok, err := f.st.LockUsageSync(t.Context())
	if err != nil || !ok {
		t.Fatalf("lock: %v, %v", ok, err)
	}
	defer unlock()
	f.run()
	f.want()
	if got := testutil.ToFloat64(f.sync.Metrics.runs.WithLabelValues(outcomeSkipped)); got != 1 {
		t.Errorf("skipped runs = %v, want 1", got)
	}
}

func TestLoopStopsWithItsContext(t *testing.T) {
	f := newFixture(t)
	f.sync.Metrics = nil
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); f.sync.Loop(ctx, time.Hour) }()
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Loop still runs after its context ended")
	}
}

func TestWindow(t *testing.T) {
	t.Parallel()
	today := noon.Truncate(day)
	for name, tc := range map[string]struct {
		last time.Time
		want int // days before today
	}{
		"first run":            {time.Time{}, 29},
		"minutes ago":          {noon.Add(-5 * time.Minute), 2},
		"just before midnight": {today.Add(-time.Minute), 3},
		"a week ago":           {noon.Add(-7 * day), 9},
		"longer than kept":     {noon.Add(-90 * day), 29},
		"clock went back":      {noon.Add(3 * day), 2},
	} {
		newest, from := window(noon, tc.last)
		if got := int(newest.Sub(from) / day); !newest.Equal(today) || got != tc.want {
			t.Errorf("%s: %v to %v, want %d days before %v", name, from, newest, tc.want, today)
		}
	}
}

func TestShareAddsUp(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		n       int64
		weights []int64
		want    []int64
	}{
		{10, []int64{1, 1, 1}, []int64{3, 4, 3}},
		{1, []int64{1, 1}, []int64{1, 0}},
		{5, []int64{0, 0}, []int64{5, 0}},
		{5, []int64{0, 9}, []int64{0, 5}},
		{247_336_123, []int64{3, 7}, []int64{74_200_837, 173_135_286}},
	} {
		if got := share(tc.n, tc.weights); !slices.Equal(got, tc.want) {
			t.Errorf("share(%d, %v) = %v, want %v", tc.n, tc.weights, got, tc.want)
		}
	}
}

func TestAgentOf(t *testing.T) {
	t.Parallel()
	for service, want := range map[string]string{
		"claude-code": "claude-code", "": "claude-code", "my-claude": "claude-code",
		"opencode": "opencode",
	} {
		if got := agentOf(service); got != want {
			t.Errorf("agentOf(%q) = %q, want %q", service, got, want)
		}
	}
}
