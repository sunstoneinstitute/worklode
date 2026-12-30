package clickhouse_test

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/clickhouse"
	"github.com/sunstoneinstitute/worklode/internal/clickhouse/clickhousetest"
)

// These test deploy/clickhouse/worklode.sql, the database production builds
// for Worklode's account.

// tables are the worklode database's, each with the view or views that fill it.
var tables = map[string][]string{
	"token_points": {"token_points_claude_mv", "token_points_codex_mv"},
	"requests":     {"requests_mv"},
	"activity":     {"activity_mv"},
}

// dump is every row of a table, one JSON object each, sorted.
func dump(t *testing.T, c *clickhouse.Client, table string) []string {
	t.Helper()
	var rows []string
	err := c.Query(t.Context(), "SELECT toJSONString(tuple(*)) AS r FROM "+table+" FINAL ORDER BY r", nil, func(r clickhouse.Row) error {
		var s string
		err := r.Scan(&s)
		rows = append(rows, s)
		return err
	})
	if err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	return rows
}

// telemetry is one record of each kind the views select, with secret in every
// place that names a person or holds content.
func telemetry(at time.Time, secret string) ([]clickhousetest.Metric, []clickhousetest.Log) {
	private := func(attrs map[string]string) map[string]string {
		for _, k := range []string{"user.email", "user.id", "user.account_uuid", "user.account_id", "organization.id",
			"prompt", "response", "tool_input", "tool_parameters", "error", "body"} {
			attrs[k] = secret
		}
		return attrs
	}
	resource := map[string]string{"user.email": secret, "process.owner": secret, "sunstone.mesh.user": secret, "host.name": secret}
	event := func(name string, attrs map[string]string) clickhousetest.Log {
		attrs["event.name"], attrs["session.id"] = name, "s1"
		return clickhousetest.Log{At: at, Body: secret, Attrs: private(attrs), Resource: resource}
	}
	codex := event("codex.sse_event", map[string]string{"event.kind": "response.completed", "model": "gpt", "input_token_count": "10",
		"cached_token_count": "4", "output_token_count": "5"})
	codex.Service, codex.Scope = "codex_cli_rs", "codex_otel"
	return []clickhousetest.Metric{{Start: at.Add(-time.Minute), At: at, Value: 7, Resource: resource, Attrs: private(map[string]string{
			"session.id": "s1", "type": "output", "model": "m", "vcs.owner.name": "acme", "vcs.repository.name": "demo"})}},
		[]clickhousetest.Log{
			codex,
			event("api_request", map[string]string{"request_id": "r1", "model": "m", "input_tokens": "1"}),
			event("api_request", map[string]string{"model": "m", "input_tokens": "2"}),
			event("user_prompt", map[string]string{"command_name": "lode:work", "prompt_length": "9"}),
			event("subagent_completed", map[string]string{"agent_type": "Explore", "total_tokens": "9"}),
			event("skill_activated", map[string]string{"skill.name": "lode"}),
			event("compaction", map[string]string{"trigger": "auto"}),
			event("tool_decision", map[string]string{"decision": "reject", "tool_name": "Bash"}),
			event("tool_decision", map[string]string{"decision": "accept", "tool_name": secret}),
			event("permission_mode_changed", map[string]string{"from_mode": "default", "to_mode": "plan"}),
			event("api_retries_exhausted", map[string]string{"status_code": "529"}),
			event("assistant_response", map[string]string{"model": secret}),
		}
}

// Whoever holds Worklode's credentials reads the worklode database and nothing
// else, and changes nothing (WL-REQ-279).
func TestAccountReachesNothingElse(t *testing.T) {
	t.Parallel()
	db := clickhousetest.New(t)
	metrics, logs := telemetry(time.Now().UTC(), "SECRET")
	db.InsertMetrics(metrics...)
	db.InsertLogs(logs...)
	name := db.DSN()[strings.LastIndex(db.DSN(), "/")+1:]
	run := func(sql string) (rows []string, err error) {
		err = db.Client().Query(t.Context(), sql, nil, func(r clickhouse.Row) error {
			var s string
			err := r.Scan(&s)
			rows = append(rows, s)
			return err
		})
		return rows, err
	}

	if got, err := run("SHOW DATABASES"); err != nil || !slices.Equal(got, []string{name}) {
		t.Errorf("databases = %v, %v; want only %s", got, err, name)
	}
	for _, sql := range []string{
		"SELECT Body FROM " + name + "_otel.otel_logs",
		"SELECT MetricName FROM " + name + "_otel.otel_metrics_sum",
		"SELECT query FROM system.query_log",
		"SELECT name FROM system.users",
		"SELECT * FROM url('http://localhost:8123/ping', 'LineAsString')",
		"SELECT * FROM file('x', 'LineAsString')",
		"SELECT * FROM remote('localhost', '" + name + "_otel.otel_logs')",
		"INSERT INTO activity (session) SELECT 'x'",
		"TRUNCATE TABLE activity",
		"DROP VIEW activity_mv",
		"CREATE TABLE x (a UInt8) ENGINE = Memory",
		"CREATE USER " + name + "_2",
		"SELECT '1' SETTINGS readonly = 0",
	} {
		if got, err := run(sql); err == nil {
			t.Errorf("%s succeeded: %v", sql, got)
		}
	}
	// A view is readable, and shows its table.
	for table, views := range tables {
		for _, v := range views {
			if got, want := dump(t, db.Client(), v), dump(t, db.Client(), table); !slices.Equal(got, want) {
				t.Errorf("%s shows more than %s:\n%v", v, table, got)
			}
		}
	}
}

// No table holds who a person is or what they wrote.
func TestTablesHoldNoIdentityOrContent(t *testing.T) {
	t.Parallel()
	at := time.Now().UTC().Truncate(time.Second)
	rows := func(secret string) map[string][]string {
		db := clickhousetest.New(t)
		metrics, logs := telemetry(at, secret)
		db.InsertMetrics(metrics...)
		db.InsertLogs(logs...)
		out := map[string][]string{}
		for table := range tables {
			out[table] = dump(t, db.Client(), table)
		}
		return out
	}
	one, other := rows("SECRET-1"), rows("SECRET-2")
	for table, want := range map[string]int{"token_points": 4, "requests": 2, "activity": 7} {
		if len(one[table]) != want {
			t.Errorf("%s has %d rows, want %d:\n%s", table, len(one[table]), want, strings.Join(one[table], "\n"))
		}
		if s := strings.Join(one[table], "\n"); strings.Contains(s, "SECRET") {
			t.Errorf("%s holds a private value:\n%s", table, s)
		}
	}
	// Activity rows do not even depend on one: another person's records give the
	// same rows, ids included.
	if !slices.Equal(one["activity"], other["activity"]) {
		t.Errorf("activity depends on a private value:\n%s\n%s", strings.Join(one["activity"], "\n"), strings.Join(other["activity"], "\n"))
	}
}

// The views run inside the insert of everyone's telemetry, so a record they
// cannot make sense of must not fail it.
func TestOddRecordsDoNotStopTelemetry(t *testing.T) {
	t.Parallel()
	db := clickhousetest.New(t)
	at := time.Now().UTC()
	for _, v := range []float64{1e300, -1e300, -1, 0.5, 0} {
		db.InsertMetrics(clickhousetest.Metric{Start: at, At: at, Value: v}, clickhousetest.Metric{Name: "other", Start: at, At: at, Value: v})
	}
	for _, expr := range []string{"nan", "inf", "-inf"} {
		db.Exec("INSERT INTO otel.otel_metrics_sum (MetricName, TimeUnix, Value) SELECT 'claude_code.token.usage', now64(9), " + expr)
	}
	for _, name := range []string{"api_request", "user_prompt", "tool_decision", "codex.sse_event", ""} {
		for _, n := range []string{"", "x", "-1", "1.5", "99999999999999999999999", "\xff\x00'\\"} {
			db.InsertLogs(clickhousetest.Log{At: at, Attrs: map[string]string{"event.name": name, "event.kind": "response.completed",
				"input_tokens": n, "input_token_count": n, "cached_token_count": n, "request_id": n, "decision": n, "command_name": n}})
		}
	}
	db.InsertLogs(clickhousetest.Log{At: time.Unix(0, 0)}, clickhousetest.Log{At: at})
	var raw int64
	db.Exec("GRANT SELECT ON otel.otel_logs TO worklode")
	if err := db.Client().Query(t.Context(), "SELECT count() FROM "+db.DSN()[strings.LastIndex(db.DSN(), "/")+1:]+"_otel.otel_logs", nil,
		func(r clickhouse.Row) error { return r.Scan(&raw) }); err != nil || raw != 32 {
		t.Errorf("otel_logs holds %d records, %v; want 32", raw, err)
	}
	var top int64
	if err := db.Client().Query(t.Context(), "SELECT max(tokens) FROM token_points", nil,
		func(r clickhouse.Row) error { return r.Scan(&top) }); err != nil || top == math.MaxInt64 {
		t.Errorf("largest token count = %d, %v", top, err)
	}
}

// Records from before the views existed are copied by the views' own queries,
// and a record copied twice still counts once.
func TestBackfillMatchesTheViews(t *testing.T) {
	t.Parallel()
	db := clickhousetest.New(t)
	metrics, logs := telemetry(time.Now().UTC().Truncate(time.Second), "SECRET")
	db.InsertMetrics(metrics...)
	db.InsertLogs(logs...)
	live := map[string][]string{}
	for table := range tables {
		live[table] = dump(t, db.Client(), table)
	}
	backfill := func() {
		for table, views := range tables {
			for _, v := range views {
				var query string
				if err := db.Client().Query(t.Context(), "SELECT as_select FROM system.tables WHERE database = currentDatabase() AND name = {v:String}",
					clickhouse.Params{"v": v}, func(r clickhouse.Row) error { return r.Scan(&query) }); err != nil || query == "" {
					t.Fatalf("query of %s: %q, %v", v, query, err)
				}
				db.Exec("INSERT INTO " + table + " " + query)
			}
		}
	}
	check := func(when string) {
		t.Helper()
		for table := range tables {
			if got := dump(t, db.Client(), table); !slices.Equal(got, live[table]) {
				t.Errorf("%s %s:\n%s\nwant:\n%s", table, when, strings.Join(got, "\n"), strings.Join(live[table], "\n"))
			}
		}
	}
	backfill()
	check("after a backfill over live rows")
	for table := range tables {
		db.Exec("TRUNCATE TABLE " + table)
	}
	backfill()
	check("after a backfill into empty tables")
}
