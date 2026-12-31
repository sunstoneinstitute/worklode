package restorecheck

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// planted stands for text that only someone who may read the database may see.
const planted = "zebracanary"

// stray fills b with the planted text, as a misplaced write to the disk does.
func stray(b []byte) {
	for i := range b {
		b[i] = planted[i%len(planted)]
	}
}

// leak returns stored data that text shows: part of the planted word, a number
// its bytes make when a page is read, or a digest that a guess could confirm.
func leak(text string) string {
	text = regexp.MustCompile(`\b[0-9A-F]{24}\b`).ReplaceAllString(text, "") // WAL file names
	low := strings.ToLower(text)
	for i := 0; i+5 <= len(planted); i++ {
		if strings.Contains(low, planted[i:i+5]) {
			return planted[i : i+5]
		}
	}
	twice := []byte(planted + planted)
	numbers := map[string]bool{}
	for i := range planted {
		half, whole := binary.LittleEndian.Uint16(twice[i:]), binary.LittleEndian.Uint32(twice[i:])
		for _, n := range []uint32{uint32(half), whole, whole<<16 | whole>>16, whole & 0x7fff, whole >> 17} {
			numbers[strconv.FormatUint(uint64(n), 10)] = true
		}
	}
	for _, n := range regexp.MustCompile(`\d{4,}`).FindAllString(text, -1) {
		if numbers[n] {
			return n
		}
	}
	return regexp.MustCompile(`\b[0-9a-f]{16,}\b`).FindString(text)
}

// published returns everything a run makes public: its log, its error, the
// recorded result, and what lode-server serves from it.
func published(t *testing.T, live, reader, restored string) (string, *fakeCluster) {
	t.Helper()
	f, cfg := newFakeCluster(restored), testConfig(reader)
	cfg.RestoreTimeout = time.Minute
	var out bytes.Buffer
	if err := run(context.Background(), f.start(t), cfg, nil, &out); err != nil {
		fmt.Fprintln(&out, err)
	}
	dir := t.TempDir()
	for key, value := range f.results {
		out.WriteString(value)
		if err := os.WriteFile(filepath.Join(dir, key), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reg := prometheus.NewRegistry()
	RegisterMetrics(reg, dir)
	for _, h := range []http.Handler{Handler(dir), promhttp.HandlerFor(reg, promhttp.HandlerOpts{})} {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
		out.Write(rr.Body.Bytes())
	}
	return out.String(), f
}

var plantedSeed = []string{
	`UPDATE chunks SET body = replace(body, 'word', '` + planted + `') || ' ` + planted + `', note = '` + planted + `'`,
	`CREATE TABLE lone (secret text)`,
	`INSERT INTO lone VALUES ('` + planted + `')`,
	`VACUUM chunks`,
}

func TestDamageIsReportedWithoutStoredText(t *testing.T) {
	damageServer(t)
	live := testDB(t, "")
	execSQL(t, live, soundSeed...)
	execSQL(t, live, plantedSeed...)
	reader := readerDSN(t, live)

	cases := damageCases()
	for i := range cases {
		if cases[i].name == "word index entries changed" {
			cases[i].edit = func(_ *testing.T, f []byte) {
				for i := 2 * page; i < len(f)-len(planted); i++ {
					if string(f[i:i+len(planted)]) == planted {
						f[i] = 'x'
					}
				}
			}
		}
	}
	const heap, btree, hnsw, gin = "table public.chunks", "index public.chunks_pkey", "index public.chunks_embedding", "index public.chunks_tsv"
	at := func(from, size int) func(*testing.T, []byte) {
		return func(_ *testing.T, f []byte) { stray(f[from : from+size]) }
	}
	cases = append(cases,
		damageCase{"text over a heap page", "chunks", heap, "", at(2*page, 512)},
		damageCase{"text over heap line pointers", "chunks", heap, "", at(2*page+24, 40)},
		damageCase{"text over heap rows", "chunks", heap, "", at(3*page-512, 512)},
		damageCase{"text over a b-tree page", "chunks_pkey", btree, "", at(page+4096, 4096)},
		damageCase{"text over the vector metadata", "chunks_embedding", hnsw, "", at(24+8, 6)},
		damageCase{"text over the vector entry point", "chunks_embedding", hnsw, "", at(24+16, 6)},
		damageCase{"text over the vector insert page", "chunks_embedding", hnsw, "", at(24+24, 4)},
		damageCase{"text over a vector page link", "chunks_embedding", hnsw, "", at(3*page-8, 4)},
		damageCase{"text over a vector's links", "chunks_embedding", hnsw, "", func(t *testing.T, f []byte) {
			b, o := element(t, f)
			it := item(f, b, o)
			stray(item(f, int(binary.LittleEndian.Uint16(it[66:])), int(binary.LittleEndian.Uint16(it[68:])))[4:16])
		}},
		damageCase{"text over an element's place of links", "chunks_embedding", hnsw, "", func(t *testing.T, f []byte) {
			b, o := element(t, f)
			stray(item(f, b, o)[64:70])
		}},
		damageCase{"text over a word index page", "chunks_tsv", gin, "", at(4*page-600, 512)},
	)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			restored := testDB(t, live)
			damage(t, restored, tc.relation, func(f []byte) { tc.edit(t, f) })
			text, f := published(t, live, reader, restored)
			time.Sleep(time.Second) // a stopped server takes a moment to notice
			if !strings.Contains(text, tc.object) || f.result(t, lastKey).OK {
				t.Errorf("the run does not name %q", tc.object)
			}
			if l := leak(text); l != "" {
				t.Errorf("the run shows stored data, %q", l)
			}
			if t.Failed() || testing.Verbose() {
				t.Log(text)
			}
		})
	}
}

func TestAnErrorIsReducedToItsCode(t *testing.T) {
	t.Parallel()
	pg := &pgconn.PgError{Code: "22P02", Message: "invalid input syntax: " + planted, Detail: planted, Where: planted, Routine: "pg_strtoint32", TableName: planted}
	for want, err := range map[string]error{
		"read table a: Postgres error (22P02, pg_strtoint32)": failf(fmt.Errorf(planted+": %w", pg), "read table a"),
		"unexpected error *errors.errorString":                errors.New(planted),
		"unexpected error pgx.ScanArgError; timed out":        errors.Join(pgx.ScanArgError{FieldName: planted}, context.DeadlineExceeded),
		"unreadable page, block 7 (XX001)":                    &pgconn.PgError{Code: "XX001", Message: "invalid page in block 7 of relation x", Routine: planted + " " + planted},
		"Postgres error":                                      &pgconn.PgError{Code: planted, Message: "invalid page in block 7 of relation x"},
	} {
		if got := publicError(err).Error(); got != want {
			t.Errorf("reported %q, want %q", got, want)
		}
	}
}

func TestDifferencesAreReportedWithoutStoredText(t *testing.T) {
	t.Parallel()
	live := testDB(t, "")
	execSQL(t, live, seed...)
	execSQL(t, live, `CREATE TABLE lone (secret text)`, `INSERT INTO lone VALUES ('one')`)
	reader := readerDSN(t, live)
	for _, tc := range []struct{ name, change, says string }{
		{"changed row", `UPDATE lone SET secret = '` + planted + `'`, "table public.lone"},
		{"missing row", `DELETE FROM lone`, "table public.lone"},
		{"changed definition", `ALTER TABLE lone ALTER secret SET DEFAULT '` + planted + `'`, "column public.lone.secret"},
		// The names in the copy come from its own catalogs, which may be damaged.
		{"unknown objects", `CREATE TABLE ` + planted + ` (` + planted + ` int PRIMARY KEY)`, unknownObjects},
		{"unknown index without a check", `CREATE INDEX ` + planted + ` ON lone USING brin (secret)`, unknownObjects},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restored := testDB(t, live)
			execSQL(t, restored, tc.change)
			text, f := published(t, live, reader, restored)
			if !strings.Contains(text, tc.says) || f.result(t, lastKey).OK {
				t.Errorf("the run does not say %q", tc.says)
			}
			if l := leak(text); l != "" {
				t.Errorf("the run shows stored data, %q", l)
			}
			if t.Failed() {
				t.Log(text)
			}
		})
	}
}
