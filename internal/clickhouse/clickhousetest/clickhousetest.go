// Package clickhousetest gives a test its own ClickHouse database holding the
// two telemetry tables Worklode reads, with production's columns, keys and
// partitions.
package clickhousetest

import (
	"bytes"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/clickhouse"
)

//go:embed schema.sql
var schema string

// DefaultDSN is the ClickHouse a test uses when TEST_CLICKHOUSE_DSN is unset.
const DefaultDSN = "http://default:test@localhost:8123"

// DB is one test's database.
type DB struct {
	t      testing.TB
	base   *url.URL
	name   string
	client *clickhouse.Client
}

// New creates a database that is dropped when the test ends. The test is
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

	db.exec("", "CREATE DATABASE "+db.name)
	t.Cleanup(func() { db.exec("", "DROP DATABASE "+db.name) })
	for stmt := range strings.SplitSeq(schema, ";") {
		if strings.TrimSpace(stmt) != "" {
			db.exec(db.name, stmt)
		}
	}
	db.client, err = clickhouse.Open(db.DSN())
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	return db
}

// DSN is the database's LODE_CLICKHOUSE_DSN value.
func (db *DB) DSN() string {
	u := *db.base
	u.Path = "/" + db.name
	return u.String()
}

// Client reads the database.
func (db *DB) Client() *clickhouse.Client { return db.client }

// Exec runs one statement in the database.
func (db *DB) Exec(stmt string) {
	db.t.Helper()
	db.exec(db.name, stmt)
}

// Log is one otel_logs record.
type Log struct {
	At       time.Time
	Service  string // defaults to claude-code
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
	db.exec(db.name, buf.String())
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
