package restorecheck

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sunstoneinstitute/worklode/internal/store"
)

// testDB creates an empty database and returns its DSN; from, when set, is
// the database to copy, which is what an exact restore looks like.
func testDB(t *testing.T, from string) string {
	t.Helper()
	ctx := context.Background()
	admin, err := openTest(ctx, store.TestDSN())
	if err != nil {
		if os.Getenv("CI") == "" {
			t.Skipf("postgres unreachable: %v", err)
		}
		t.Fatalf("postgres unreachable: %v", err)
	}
	defer admin.Close(ctx)
	name := "wl_test_rc_" + randomHex(t)
	stmt := "CREATE DATABASE " + name
	if from != "" {
		u, err := url.Parse(from)
		if err != nil {
			t.Fatal(err)
		}
		stmt += " TEMPLATE " + strings.TrimPrefix(u.Path, "/")
	}
	if _, err := admin.Exec(ctx, stmt); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { execSQL(t, store.TestDSN(), "DROP DATABASE "+name+" WITH (FORCE)") })
	u, err := url.Parse(store.TestDSN())
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

func randomHex(t *testing.T) string {
	t.Helper()
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// openTest connects, and waits for a server that a damage test just stopped.
func openTest(ctx context.Context, dsn string) (conn *pgx.Conn, err error) {
	for range 100 {
		conn, err = pgx.Connect(ctx, dsn)
		var pgErr *pgconn.PgError
		if err == nil || os.Getenv("TEST_DAMAGE_POSTGRES_DSN") == "" && (!errors.As(err, &pgErr) || pgErr.Code != "57P03") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	return conn, err
}

func execSQL(t *testing.T, dsn string, stmts ...string) {
	t.Helper()
	ctx := context.Background()
	conn, err := openTest(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	for _, s := range stmts {
		if _, err := conn.Exec(ctx, s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
}

// readerDSN makes a role that can read everything and write nothing, as the
// manifests do for the live cluster.
func readerDSN(t *testing.T, dsn string) string {
	t.Helper()
	role := "wl_test_rc_" + randomHex(t)
	execSQL(t, dsn, "CREATE ROLE "+role+" LOGIN PASSWORD 'reader' IN ROLE pg_read_all_data")
	t.Cleanup(func() { execSQL(t, store.TestDSN(), "DROP ROLE "+role) })
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.User = url.UserPassword(role, "reader")
	return u.String()
}

var seed = []string{
	`CREATE SCHEMA other`,
	`CREATE TABLE people (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, name text NOT NULL, at timestamptz, n float8, raw bytea)`,
	`CREATE INDEX people_name ON people (name)`,
	`CREATE TABLE "Odd ""name" (wl_row text, wl_t text)`,
	`CREATE TABLE other.empty (x int)`,
	`CREATE TABLE parts (k int) PARTITION BY RANGE (k)`,
	`CREATE TABLE parts_1 PARTITION OF parts FOR VALUES FROM (0) TO (100)`,
	`CREATE VIEW names AS SELECT name FROM people`,
	`CREATE FUNCTION one() RETURNS int LANGUAGE sql AS 'SELECT 1'`,
	`INSERT INTO people (name, at, n, raw) SELECT 'p' || g, '2026-01-01Z'::timestamptz + g * interval '1 hour', g / 3.0, '\x00ff' FROM generate_series(1, 200) g`,
	`INSERT INTO "Odd ""name" VALUES ('a', NULL), (NULL, 'a')`,
	`INSERT INTO parts SELECT generate_series(1, 5)`,
}

func mustRead(t *testing.T, dsn string) *contents {
	t.Helper()
	c, err := readContents(context.Background(), func(ctx context.Context) (*pgx.Conn, error) { return connect(ctx, dsn) })
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAnExactCopyMatches(t *testing.T) {
	t.Parallel()
	live := testDB(t, "")
	execSQL(t, live, seed...)
	c := mustRead(t, live)
	if c.tables != 4 || c.rows != 207 || c.sequences != 1 {
		t.Fatalf("read %d tables, %d rows, %d sequences; want 4, 207, 1", c.tables, c.rows, c.sequences)
	}
	if diff := compare(c, mustRead(t, testDB(t, live))); len(diff) != 0 {
		t.Fatalf("an exact copy differs: %+v", diff)
	}
}

func TestEveryDifferenceIsNamed(t *testing.T) {
	t.Parallel()
	live := testDB(t, "")
	execSQL(t, live, seed...)
	want := mustRead(t, live)
	for _, tc := range []struct{ name, change, object string }{
		{"changed row", `UPDATE people SET name = 'other' WHERE id = 7`, "table public.people"},
		{"value moved between columns", `UPDATE "Odd ""name" SET wl_row = wl_t, wl_t = wl_row`, ""}, // the same two rows
		{"value moved in one row", `UPDATE "Odd ""name" SET wl_row = wl_t, wl_t = wl_row WHERE wl_t IS NULL`, `table public."Odd ""name"`},
		{"missing row", `DELETE FROM people WHERE id = 200`, "table public.people"},
		{"two rows added twice", `INSERT INTO parts VALUES (9), (9)`, "table public.parts_1"},
		{"missing table", `DROP TABLE other.empty`, "table other.empty"},
		{"extra table", `CREATE TABLE extra (x int)`, "table public.extra"},
		{"missing index", `DROP INDEX people_name`, "index public.people_name"},
		{"missing constraint", `ALTER TABLE people DROP CONSTRAINT people_pkey`, "constraint public.people.people_pkey"},
		{"changed function", `CREATE OR REPLACE FUNCTION one() RETURNS int LANGUAGE sql AS 'SELECT 2'`, "function public.one()"},
		{"sequence behind", `SELECT setval('people_id_seq', 150)`, "sequence public.people_id_seq"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restored := testDB(t, live)
			execSQL(t, restored, tc.change)
			diff := compare(want, mustRead(t, restored))
			var names []string
			for _, d := range diff {
				names = append(names, d.Object)
			}
			if tc.object == "" {
				if len(diff) != 0 {
					t.Fatalf("differences %q, want none", names)
				}
				return
			}
			if !strings.Contains("\n"+strings.Join(names, "\n")+"\n", "\n"+tc.object+"\n") {
				t.Fatalf("differences %q do not name %q", names, tc.object)
			}
		})
	}
}

func TestLiveIsReadOnlyByAReadOnlyRole(t *testing.T) {
	t.Parallel()
	live := testDB(t, "")
	execSQL(t, live, seed...)
	logf := func(string, ...any) {}
	if _, err := readLive(context.Background(), live, time.Second, logf); err == nil || !strings.Contains(err.Error(), "can change the live database") {
		t.Fatalf("readLive with a superuser = %v, want a refusal", err)
	}
	reader := readerDSN(t, live)
	execSQL(t, live, `GRANT INSERT ON other.empty TO `+mustUser(t, reader))
	if _, err := readLive(context.Background(), reader, time.Second, logf); err == nil || !strings.Contains(err.Error(), "can change the live database") {
		t.Fatalf("readLive with a role that may insert = %v, want a refusal", err)
	}
	execSQL(t, live, `DROP OWNED BY `+mustUser(t, reader))
}

func mustUser(t *testing.T, dsn string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	return u.User.Username()
}

// The insert position is shared by the whole server, so on a busy test server
// this waits for a quiet instant like the real check does.
func TestLiveContentsEqualTheCopyTakenAtThatMoment(t *testing.T) {
	t.Parallel()
	live := testDB(t, "")
	execSQL(t, live, seed...)
	m, err := readLive(context.Background(), readerDSN(t, live), 3*time.Minute, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	if m.lsn == "" || len(m.segment) != 24 || m.at.IsZero() {
		t.Fatalf("moment %+v lacks its position", m)
	}
	if diff := compare(m.contents, mustRead(t, testDB(t, live))); len(diff) != 0 {
		t.Fatalf("live contents differ from the copy: %+v", diff)
	}
}

func TestAnOpenWriteIsWaitedOut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	live := testDB(t, "")
	execSQL(t, live, seed...)
	reader := readerDSN(t, live)
	writer, err := pgx.Connect(ctx, live)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close(ctx)
	tx, err := writer.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO other.empty VALUES (1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := readLive(ctx, reader, 200*time.Millisecond, t.Logf); err == nil || !strings.Contains(err.Error(), "without a write in flight") {
		t.Fatalf("readLive beside an open write = %v, want it to give up", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	m, err := readLive(ctx, reader, 3*time.Minute, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.contents.objects["table other.empty"]; !strings.HasPrefix(got, "1 rows") {
		t.Fatalf("other.empty = %q, want the committed row", got)
	}
}

func TestWALThatNeverLeavesIsReported(t *testing.T) {
	t.Parallel()
	_, err := waitArchived(context.Background(), testDB(t, ""), "FFFFFFFFFFFFFFFFFFFFFFFF", time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "was not archived") {
		t.Fatalf("waitArchived = %v, want a timeout that names the segment", err)
	}
}
