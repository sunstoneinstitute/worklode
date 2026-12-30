// Package clickhousetest gives a test production's path from an agent's record
// to a Worklode query: its own otel database with the two tables telemetry
// lands in, the worklode database deploy/clickhouse/worklode.sql builds from
// them, and an account that can read the second one only.
package clickhousetest

import (
	"bytes"
	"cmp"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/clickhouse"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

//go:embed schema.sql
var otelSchema string

// worklodeSchema is deploy/clickhouse/worklode.sql.
var worklodeSchema = sync.OnceValues(func() (string, error) {
	b, err := os.ReadFile(filepath.Join(store.ModuleRootForTests(), "deploy", "clickhouse", "worklode.sql"))
	return string(b), err
})

// DefaultDSN is the ClickHouse a test uses when TEST_CLICKHOUSE_DSN is unset.
const DefaultDSN = "http://default:test@localhost:8123"

// DB is one test's pair of databases.
type DB struct {
	t      testing.TB
	base   *url.URL
	name   string // the worklode database, and the account that reads it
	client *clickhouse.Client
}

// readerPassword is the test account's.
const readerPassword = "reader"

// New creates databases that are dropped when the test ends. The test is
// skipped when no ClickHouse answers, unless TEST_CLICKHOUSE_DSN names one.
func New(t testing.TB) *DB {
	t.Helper()
	dsn, required := os.Getenv("TEST_CLICKHOUSE_DSN"), true
	if dsn == "" {
		dsn, required = DefaultDSN, false
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse TEST_CLICKHOUSE_DSN: %v", err)
	}
	var b [6]byte
	_, _ = rand.Read(b[:])
	db := &DB{t: t, base: u, name: "wl_test_" + hex.EncodeToString(b[:])}

	probe := http.Client{Timeout: 3 * time.Second}
	resp, err := probe.Get((&url.URL{Scheme: "http", Host: u.Host, Path: "/ping"}).String())
	if err != nil {
		if required {
			t.Fatalf("ClickHouse at %s: %v", u.Host, err)
		}
		t.Skipf("no ClickHouse at %s: %v", u.Host, err)
	}
	resp.Body.Close()

	worklode, err := worklodeSchema()
	if err != nil {
		t.Fatal(err)
	}
	db.exec("", "CREATE DATABASE "+db.otel())
	t.Cleanup(func() {
		db.exec("", "DROP USER IF EXISTS "+db.name)
		db.exec("", "DROP DATABASE IF EXISTS "+db.name)
		db.exec("", "DROP DATABASE "+db.otel())
	})
	db.script(otelSchema)
	db.script(db.local(worklode))
	for _, table := range []string{"token_points", "requests", "activity"} {
		// Fixtures are dated in the past, where the TTL would delete them.
		db.exec("", "SYSTEM STOP TTL MERGES "+db.name+"."+table)
	}
	// The account as production defines it.
	db.exec("", "CREATE USER "+db.name+" IDENTIFIED BY '"+readerPassword+"' SETTINGS readonly = 1")
	db.exec("", "GRANT SELECT ON "+db.name+".* TO "+db.name)
	db.client, err = clickhouse.Open(db.DSN())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	return db
}

// otel is the name of the database telemetry lands in.
func (db *DB) otel() string { return db.name + "_otel" }

// local turns production's SQL into this test's: its own database names, and
// one server with no Keeper in place of two replicas.
func (db *DB) local(sql string) string {
	return strings.NewReplacer(" ON CLUSTER default", "", "ReplicatedReplacingMergeTree", "ReplacingMergeTree",
		"worklode", db.name, " otel.otel_", " "+db.otel()+".otel_").Replace(sql)
}

// script runs statements in the otel database.
func (db *DB) script(sql string) {
	db.t.Helper()
	for stmt := range strings.SplitSeq(sql, ";\n") {
		if strings.TrimSpace(stmt) != "" {
			db.exec(db.otel(), stmt)
		}
	}
}

// DSN is the LODE_CLICKHOUSE_DSN value of the account that reads the worklode
// database.
func (db *DB) DSN() string {
	u := *db.base
	u.User = url.UserPassword(db.name, readerPassword)
	u.Path = "/" + db.name
	return u.String()
}

// Client reads the worklode database.
func (db *DB) Client() *clickhouse.Client { return db.client }

// Exec runs one administrator's statement in the worklode database, whose
// tables it names bare. It reaches the telemetry tables as otel.otel_logs and
// otel.otel_metrics_sum.
func (db *DB) Exec(stmt string) {
	db.t.Helper()
	db.exec(db.name, db.local(stmt))
}

// Log is one otel_logs record.
type Log struct {
	At       time.Time
	Service  string // defaults to claude-code
	Scope    string // defaults to the one Claude Code's events carry
	Body     string
	Attrs    map[string]string // LogAttributes
	Resource map[string]string // ResourceAttributes
}

// InsertLogs writes records to otel_logs.
func (db *DB) InsertLogs(logs ...Log) {
	db.t.Helper()
	rows := make([]map[string]any, len(logs))
	for i, l := range logs {
		rows[i] = map[string]any{
			"Timestamp": stamp(l.At), "ServiceName": service(l.Service), "Body": l.Body,
			"ScopeName":     cmp.Or(l.Scope, "com.anthropic.claude_code.events"),
			"LogAttributes": attrs(l.Attrs), "ResourceAttributes": attrs(l.Resource),
		}
	}
	db.insert("otel_logs", rows)
}

// Metric is one otel_metrics_sum data point.
type Metric struct {
	Name       string // defaults to claude_code.token.usage
	Service    string // defaults to claude-code
	Start, At  time.Time
	Value      float64
	Attrs      map[string]string
	Resource   map[string]string
	Cumulative bool // AggregationTemporality 2 in place of delta, 1
}

// InsertMetrics writes points to otel_metrics_sum.
func (db *DB) InsertMetrics(points ...Metric) {
	db.t.Helper()
	rows := make([]map[string]any, len(points))
	for i, p := range points {
		name, temporality := p.Name, 1
		if name == "" {
			name = "claude_code.token.usage"
		}
		if p.Cumulative {
			temporality = 2
		}
		rows[i] = map[string]any{
			"MetricName": name, "ServiceName": service(p.Service),
			"StartTimeUnix": stamp(p.Start), "TimeUnix": stamp(p.At), "Value": p.Value,
			"Attributes": attrs(p.Attrs), "ResourceAttributes": attrs(p.Resource),
			"AggregationTemporality": temporality, "IsMonotonic": true,
		}
	}
	db.insert("otel_metrics_sum", rows)
}

func service(s string) string {
	if s == "" {
		return "claude-code"
	}
	return s
}

func attrs(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

func stamp(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05.000000000") }

func (db *DB) insert(table string, rows []map[string]any) {
	db.t.Helper()
	var buf bytes.Buffer
	buf.WriteString("INSERT INTO " + table + " FORMAT JSONEachRow\n")
	enc := json.NewEncoder(&buf)
	for _, r := range rows {
		if err := enc.Encode(r); err != nil {
			db.t.Fatalf("encode %s row: %v", table, err)
		}
	}
	db.exec(db.otel(), buf.String())
}
func (db *DB) exec(database, stmt string) {
	db.t.Helper()
	q := url.Values{}
	if database != "" {
		q.Set("database", database)
	}
	u := url.URL{Scheme: db.base.Scheme, Host: db.base.Host, Path: "/", RawQuery: q.Encode()}
	req, err := http.NewRequest(http.MethodPost, u.String(), strings.NewReader(stmt))
	if err != nil {
		db.t.Fatalf("build request: %v", err)
	}
	pw, _ := db.base.User.Password()
	req.Header.Set("X-ClickHouse-User", db.base.User.Username())
	req.Header.Set("X-ClickHouse-Key", pw)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		db.t.Fatalf("ClickHouse: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		db.t.Fatalf("ClickHouse: %s\n%s", b, stmt[:min(len(stmt), 400)])
	}
}
