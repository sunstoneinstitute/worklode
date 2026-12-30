package clickhouse_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/sunstoneinstitute/worklode/internal/clickhouse"
	"github.com/sunstoneinstitute/worklode/internal/clickhouse/clickhousetest"
)

func TestOpen(t *testing.T) {
	if c, err := clickhouse.Open(""); err != nil || c.Configured() {
		t.Fatalf("empty DSN: configured=%v err=%v", c.Configured(), err)
	}
	if err := (*clickhouse.Client)(nil).Query(t.Context(), "SELECT 1", nil, nil); !errors.Is(err, clickhouse.ErrUnavailable) {
		t.Fatalf("nil client: %v", err)
	}
	for _, dsn := range []string{"postgres://u:s3cret@h/db", "http://", "http://u:s3cret@h/db?x=1", "http://u:s3cret@h:bad port/"} {
		_, err := clickhouse.Open(dsn)
		if err == nil {
			t.Errorf("Open(%q) accepted", dsn)
		} else if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("Open(%q) leaks the password: %v", dsn, err)
		}
	}
}

func TestQueryFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		h        http.HandlerFunc
		wantRows int
	}{
		"status": {h: func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "Code: 60. Unknown table", 404) }},
		"exception after rows": {h: func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("[1]\nCode: 241. DB::Exception: Memory limit exceeded\n"))
		}, wantRows: 1},
		"stream cut off": {h: func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("[1]\n[2"))
			_ = http.NewResponseController(w).Flush()
			panic(http.ErrAbortHandler)
		}, wantRows: 1},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(tc.h)
			defer srv.Close()
			c, err := clickhouse.Open(strings.Replace(srv.URL, "://", "://u:s3cret@", 1))
			if err != nil {
				t.Fatal(err)
			}
			rows := 0
			err = c.Query(t.Context(), "SELECT 1", nil, func(clickhouse.Row) error { rows++; return nil })
			if !errors.Is(err, clickhouse.ErrUnavailable) || rows != tc.wantRows {
				t.Fatalf("rows=%d err=%v", rows, err)
			}
			if strings.Contains(err.Error(), "s3cret") {
				t.Fatalf("leaks the password: %v", err)
			}
		})
	}
	t.Run("refused", func(t *testing.T) {
		c, _ := clickhouse.Open("http://u:s3cret@127.0.0.1:1")
		err := c.Query(t.Context(), "SELECT 1", clickhouse.Params{"p": "private"}, nil)
		if !errors.Is(err, clickhouse.ErrUnavailable) || strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "private") {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		c, _ := clickhouse.Open("http://127.0.0.1:1")
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := c.Query(ctx, "SELECT 1", nil, nil); !errors.Is(err, context.Canceled) {
			t.Fatalf("err=%v", err)
		}
	})
}

func TestQueryRoundTrip(t *testing.T) {
	c := clickhousetest.New(t).Client()
	hostile := "a'b\\c\t\n[1,2] {x:String}"
	at := time.Date(2026, 12, 1, 23, 59, 59, 123456789, time.UTC)
	var gotS string
	var gotI int64
	var gotAt time.Time
	var gotIn, gotNotIn bool
	err := c.Query(t.Context(), `SELECT {s:String}, toUInt64({i:Int64}), toUnixTimestamp64Nano(fromUnixTimestamp64Nano({at:Int64})),
		has({list:Array(String)}, {s:String}), has({list:Array(String)}, 'absent')`,
		clickhouse.Params{"s": hostile, "i": int64(1) << 60, "at": at, "list": []string{"x", hostile}},
		func(r clickhouse.Row) error { return r.Scan(&gotS, &gotI, &gotAt, &gotIn, &gotNotIn) })
	if err != nil {
		t.Fatal(err)
	}
	if gotS != hostile || gotI != 1<<60 || !gotAt.Equal(at) || !gotIn || gotNotIn {
		t.Fatalf("got %q %d %v %v %v", gotS, gotI, gotAt, gotIn, gotNotIn)
	}
}

// The production user has readonly=1, which rejects a request that sets any
// setting.
func TestQueryAsReadOnlyUser(t *testing.T) {
	db := clickhousetest.New(t)
	user := "ro_" + strings.TrimPrefix(db.DSN()[strings.LastIndex(db.DSN(), "/")+1:], "wl_test_")
	db.Exec("CREATE USER " + user + " IDENTIFIED BY 'pw' SETTINGS readonly = 1")
	t.Cleanup(func() { db.Exec("DROP USER " + user) })
	db.Exec("GRANT SELECT ON *.* TO " + user)
	db.InsertLogs(clickhousetest.Log{At: time.Now(), Attrs: map[string]string{"session.id": "s1"}},
		clickhousetest.Log{At: time.Now(), Attrs: map[string]string{"session.id": "s2"}})

	c, err := clickhouse.Open(strings.Replace(db.DSN(), "default:test@", user+":pw@", 1))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	err = c.Query(t.Context(), `SELECT LogAttributes['session.id'] AS s FROM otel_logs ORDER BY s`, nil, func(r clickhouse.Row) error {
		var s string
		if err := r.Scan(&s); err != nil {
			return err
		}
		got = append(got, s)
		return nil
	})
	if err != nil || !slices.Equal(got, []string{"s1", "s2"}) {
		t.Fatalf("got %v err=%v", got, err)
	}
	if err := c.Query(t.Context(), "INSERT INTO otel_logs (Body) SELECT 'x'", nil, func(clickhouse.Row) error { return nil }); err == nil {
		t.Fatal("the read-only user wrote")
	}
}

func TestReaderCountsQueries(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("param_fail") != "" {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("[1]\n"))
	}))
	defer srv.Close()
	c, err := clickhouse.Open(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	reg := prometheus.NewRegistry()
	usage := c.Reader("usage", clickhouse.NewMetrics(reg))
	accept := func(clickhouse.Row) error { return nil }
	_ = usage.Query(t.Context(), "SELECT 1", nil, accept)
	_ = usage.Query(t.Context(), "SELECT 1", clickhouse.Params{"fail": 1}, accept)
	_ = usage.Query(t.Context(), "SELECT 1", nil, func(clickhouse.Row) error { return errors.New("no") })
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	_ = usage.Query(gone, "SELECT 1", nil, accept)
	_ = c.Query(t.Context(), "SELECT 1", nil, accept) // unnamed: counted nowhere

	const want = `
# HELP worklode_clickhouse_queries_total ClickHouse queries by reader and outcome: ok, error (ClickHouse did not answer), canceled (the caller went away) or rejected (the caller refused a row).
# TYPE worklode_clickhouse_queries_total counter
worklode_clickhouse_queries_total{outcome="canceled",reader="usage"} 1
worklode_clickhouse_queries_total{outcome="error",reader="usage"} 1
worklode_clickhouse_queries_total{outcome="ok",reader="usage"} 1
worklode_clickhouse_queries_total{outcome="rejected",reader="usage"} 1
`
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want), "worklode_clickhouse_queries_total"); err != nil {
		t.Error(err)
	}
	if (*clickhouse.Client)(nil).Reader("usage", nil).Configured() {
		t.Error("a named reader of no ClickHouse is configured")
	}
}
