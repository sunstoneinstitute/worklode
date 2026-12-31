package restorecheck

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// soundSeed has every index type the schema uses, rows that were updated in
// place (HOT) and rows that were deleted, so a healthy index is seen in the
// states a live one is in.
var soundSeed = []string{
	`CREATE EXTENSION vector`,
	`CREATE TABLE chunks (id int PRIMARY KEY, note text, body text, tsv tsvector GENERATED ALWAYS AS (to_tsvector('simple', body)) STORED, embedding vector(64)) WITH (fillfactor = 70, autovacuum_enabled = off)`,
	`INSERT INTO chunks (id, note, body, embedding)
		SELECT g, 'n', repeat('word' || g || ' it''s \back ', 3) || 'common', (SELECT array_agg(sin(g * 64 + i)) FROM generate_series(1, 64) i)::vector FROM generate_series(1, 600) g`,
	`INSERT INTO chunks (id, body, embedding) VALUES (1001, '', NULL), (1002, 'zero', array_fill(0, ARRAY[64])::vector)`,
	`CREATE INDEX chunks_embedding ON chunks USING hnsw (embedding vector_cosine_ops)`,
	`CREATE INDEX chunks_tsv ON chunks USING gin (tsv)`,
	`UPDATE chunks SET note = 'changed' WHERE id % 5 = 0`,
	`DELETE FROM chunks WHERE id % 7 = 0`,
	`VACUUM chunks`,
	`UPDATE chunks SET note = 'again' WHERE id % 10 = 0`,
	`INSERT INTO chunks (id, body, embedding) SELECT 700 + g, 'late' || g, (SELECT array_agg(cos(g * 64 + i)) FROM generate_series(1, 64) i)::vector FROM generate_series(1, 120) g`,
	`INSERT INTO chunks (id, body, embedding) SELECT 900 + g, 'same', (SELECT array_agg(1) FROM generate_series(1, 64) i)::vector FROM generate_series(1, 25) g`,
	`DELETE FROM chunks WHERE id BETWEEN 100 AND 110`, // dead, not yet vacuumed
}

func findings(t *testing.T, dsn string, known map[string]bool) (map[string]string, int) {
	t.Helper()
	found, indexes, err := checkSoundness(context.Background(), patient(dsn, soundnessParams), known)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range found {
		out[f.Object] += f.Restored
	}
	return out, indexes
}

func TestASoundCopyHasNoFindings(t *testing.T) {
	t.Parallel()
	dsn := testDB(t, "")
	execSQL(t, dsn, seed...)
	execSQL(t, dsn, soundSeed...)
	found, indexes := findings(t, dsn, mustRead(t, dsn).known)
	if len(found) != 0 {
		t.Fatalf("a sound database has findings: %v", found)
	}
	if indexes < 100 { // the system catalogs' indexes are checked too
		t.Fatalf("checked %d indexes", indexes)
	}
}

// damage changes one relation's file behind the server's back: edit gets the
// file's bytes. No connection may have the relation's pages in use.
func damage(t *testing.T, dsn, relation string, edit func(file []byte)) {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	run := func(sql string, args ...any) {
		if _, err := conn.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	run(`CREATE EXTENSION IF NOT EXISTS pg_buffercache`)
	run(`CHECKPOINT`)
	var path string
	var file []byte
	if err := conn.QueryRow(ctx, `SELECT pg_relation_filepath($1::regclass), pg_read_binary_file(pg_relation_filepath($1::regclass))`, relation).Scan(&path, &file); err != nil {
		t.Fatal(err)
	}
	edit(file)
	var object uint32
	if err := conn.QueryRow(ctx, `SELECT lo_from_bytea(0, $1)`, file).Scan(&object); err != nil {
		t.Fatal(err)
	}
	run(`SELECT lo_export($1, current_setting('data_directory') || '/' || $2)`, object, path)
	run(`SELECT lo_unlink($1)`, object)
	run(`SELECT count(pg_buffercache_evict(bufferid)) FROM pg_buffercache WHERE relfilenode = pg_relation_filenode($1::regclass) AND reldatabase = (SELECT oid FROM pg_database WHERE datname = current_database())`, relation)
	run(`DROP EXTENSION pg_buffercache`)
}

const page = 8192

// item returns the bytes of one line pointer's tuple.
func item(file []byte, blk, off int) []byte {
	p := file[blk*page : (blk+1)*page]
	lp := binary.LittleEndian.Uint32(p[24+4*(off-1):])
	return p[lp&0x7fff : lp&0x7fff+lp>>17]
}

// element finds the first live vector element at or after block 1.
func element(t *testing.T, file []byte) (blk, off int) {
	t.Helper()
	for blk := 1; blk < len(file)/page; blk++ {
		n := (int(binary.LittleEndian.Uint16(file[blk*page+12:])) - 24) / 4
		for off := 1; off <= n; off++ {
			if it := item(file, blk, off); it[0] == 1 && it[2] == 0 && binary.LittleEndian.Uint16(it[8:]) != 0 {
				return blk, off
			}
		}
	}
	t.Fatal("no element")
	return 0, 0
}

// damageServer switches the test to a server that nothing else uses: reading
// damaged pages can take a server down. make test-damage starts one.
func damageServer(t *testing.T) {
	t.Helper()
	dsn := os.Getenv("TEST_DAMAGE_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("TEST_DAMAGE_POSTGRES_DSN is not set; run make test-damage")
	}
	t.Setenv("TEST_POSTGRES_DSN", dsn)
}

// damageCase is one kind of damage, and what the check must say about it.
type damageCase struct {
	name, relation, object, says string
	edit                         func(t *testing.T, f []byte)
}

func damageCases() []damageCase {
	const heap, btree, hnsw, gin = "table public.chunks", "index public.chunks_pkey", "index public.chunks_embedding", "index public.chunks_tsv"
	put16, put32 := binary.LittleEndian.PutUint16, binary.LittleEndian.PutUint32
	return []damageCase{
		{"heap page header", "chunks", heap, "unreadable page, block", func(_ *testing.T, f []byte) { put16(f[2*page+12:], 9000) }},
		{"heap line pointer", "chunks", heap, "first in block 1, item 4", func(_ *testing.T, f []byte) { put32(f[page+24+4*3:], 8000|1<<15|900<<17) }},
		{"b-tree page zeroed", "chunks_pkey", btree, "", func(_ *testing.T, f []byte) { clear(f[page : 2*page]) }},
		{"b-tree key changed", "chunks_pkey", btree, "", func(_ *testing.T, f []byte) { it := item(f, 1, 5); put32(it[8:], 999999) }},
		{"b-tree entry points at another row", "chunks_pkey", btree, "", func(_ *testing.T, f []byte) { copy(item(f, 1, 5)[:6], item(f, 1, 6)[:6]) }},
		{"vector page header", "chunks_embedding", hnsw, "unreadable page, block", func(_ *testing.T, f []byte) { put16(f[2*page+12:], 9000) }},
		{"vector page zeroed", "chunks_embedding", hnsw, "", func(_ *testing.T, f []byte) { clear(f[2*page : 3*page]) }},
		{"vector metadata", "chunks_embedding", hnsw, "", func(_ *testing.T, f []byte) { put32(f[24:], 7) }},
		{"vector value changed", "chunks_embedding", hnsw, "does not hold the vector", func(t *testing.T, f []byte) {
			b, o := element(t, f)
			put32(item(f, b, o)[72+8+4*10:], math.Float32bits(0.5))
		}},
		{"vector entry points at another row", "chunks_embedding", hnsw, "", func(t *testing.T, f []byte) {
			b, o := element(t, f)
			put16(item(f, b, o)[4+4:], 200)
		}},
		{"vector link leads nowhere", "chunks_embedding", hnsw, "leads to no element", func(t *testing.T, f []byte) {
			b, o := element(t, f)
			it := item(f, b, o)
			nb, no := int(binary.LittleEndian.Uint16(it[66:])), int(binary.LittleEndian.Uint16(it[68:]))
			put16(item(f, nb, no)[4+4:], 250)
		}},
		{"vector pages unlinked", "chunks_embedding", hnsw, "", func(_ *testing.T, f []byte) { put32(f[2*page-8:], 5) }},
		{"word index page", "chunks_tsv", gin, "", func(_ *testing.T, f []byte) { put16(f[3*page+12:], 9000) }},
		{"word index entries changed", "chunks_tsv", gin, "", func(_ *testing.T, f []byte) {
			for i := 2 * page; i < len(f)-4; i++ {
				if string(f[i:i+4]) == "word" {
					f[i] = 'x'
				}
			}
		}},
	}
}

func TestDamageIsFoundAndNamed(t *testing.T) {
	damageServer(t)
	clean := testDB(t, "")
	execSQL(t, clean, soundSeed...)
	known := mustRead(t, clean).known
	for _, tc := range damageCases() {
		t.Run(tc.name, func(t *testing.T) {
			dsn := testDB(t, clean)
			damage(t, dsn, tc.relation, func(f []byte) { tc.edit(t, f) })
			found, _ := findings(t, dsn, known)
			if got := found[tc.object]; len(found) != 1 || !strings.Contains(got, tc.says) {
				t.Fatalf("findings %v, want %q alone, saying %q", found, tc.object, tc.says)
			}
			t.Log(found)
		})
	}
}

func TestAnIndexTypeWithoutACheckIsReported(t *testing.T) {
	t.Parallel()
	dsn := testDB(t, "")
	execSQL(t, dsn, `CREATE TABLE t (a int, b int[])`, `CREATE INDEX t_brin ON t USING brin (a)`, `CREATE INDEX t_gin ON t USING gin (b)`)
	found, _ := findings(t, dsn, mustRead(t, dsn).known)
	for _, o := range []string{"index public.t_brin", "index public.t_gin"} {
		if !strings.Contains(found[o], "no check") {
			t.Errorf("findings %v do not say that %s has no check", found, o)
		}
	}
}

// A damaged page can take the server down. The object that does it every time
// is a finding; a server that comes back is not.
func TestALostServerIsRetriedThenBlamedOnTheObject(t *testing.T) {
	t.Parallel()
	dsn := testDB(t, "")
	runs := 0
	flaky := func(lost int) soundCheck {
		return soundCheck{object: "index public.x", run: func(ctx context.Context, conn *pgx.Conn) (string, error) {
			if runs++; runs <= lost {
				_, err := conn.Exec(ctx, `SELECT pg_terminate_backend(pg_backend_pid())`)
				return "", err
			}
			return "", nil
		}}
	}
	for _, tc := range []struct {
		lost, runs int
		found      bool
	}{{1, 2, false}, {100, readTries, true}} {
		runs = 0
		got, err := runSoundChecks(context.Background(), patient(dsn, soundnessParams), []soundCheck{flaky(tc.lost)})
		if err != nil || runs != tc.runs || (len(got) == 1 && strings.Contains(got[0].Restored, "server stopped")) != tc.found {
			t.Errorf("lost %d times: %d runs, findings %v, error %v", tc.lost, runs, got, err)
		}
	}
}

func TestAnObjectIsReportedOnce(t *testing.T) {
	t.Parallel()
	got := withDamage(
		[]model.RestoreMismatch{{Object: "table a", Live: "3 rows", Restored: "cannot be read: invalid page"}, {Object: "table b", Live: "3 rows", Restored: "2 rows"}},
		[]model.RestoreMismatch{{Object: "table a", Live: onlyCopy, Restored: "damaged: invalid page"}, {Object: "index c", Live: onlyCopy, Restored: "damaged: x"}})
	want := []model.RestoreMismatch{{Object: "table a", Live: "3 rows", Restored: "cannot be read: invalid page; damaged: invalid page"},
		{Object: "table b", Live: "3 rows", Restored: "2 rows"}, {Object: "index c", Live: onlyCopy, Restored: "damaged: x"}}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestAFullDiskIsNotDamage(t *testing.T) {
	t.Parallel()
	for code, want := range map[string]bool{"XX001": true, "XX002": true, "XX000": true, "58P01": true, "22008": true,
		"53100": false, "42501": false, "55P03": false, "57P01": false} {
		if got := isDamage(fmt.Errorf("x: %w", &pgconn.PgError{Code: code})); got != want {
			t.Errorf("isDamage(%s) = %v, want %v", code, got, want)
		}
	}
}

// Damage may stop the comparison itself, before the storage is checked.
func TestDamageTheComparisonMeetsIsNamed(t *testing.T) {
	damageServer(t)
	clean := testDB(t, "")
	execSQL(t, clean, soundSeed...)
	want := mustRead(t, clean)
	for _, tc := range []struct {
		name, says string
		edit       func(f []byte)
	}{
		{"unreadable page", "cannot be read: unreadable page, block 2 (XX001", func(f []byte) { binary.LittleEndian.PutUint16(f[2*page+12:], 9000) }},
		{"page that stops the server", "", func(f []byte) { binary.LittleEndian.PutUint32(f[page+24+4*3:], 8000|1<<15|900<<17) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dsn := testDB(t, clean)
			damage(t, dsn, "chunks", tc.edit)
			c, err := readContents(context.Background(), patient(dsn, nil), want.known)
			time.Sleep(time.Second) // a stopped server takes a moment to notice
			if err != nil {
				t.Fatal(err)
			}
			diff := compare(want, c)
			if len(diff) != 1 || diff[0].Object != "table public.chunks" || !strings.Contains(diff[0].Restored, tc.says) {
				t.Fatalf("differences %+v, want the table alone, saying %q", diff, tc.says)
			}
			t.Log(diff[0].Restored)
		})
	}
}

// patient connects as copyConn does: it waits for a server that restarts.
func patient(dsn string, params map[string]string) func(context.Context) (*pgx.Conn, error) {
	return func(ctx context.Context) (conn *pgx.Conn, err error) {
		for range 100 {
			if conn, err = connect(ctx, dsn, params); err == nil {
				return conn, nil
			}
			time.Sleep(100 * time.Millisecond)
		}
		return nil, err
	}
}
