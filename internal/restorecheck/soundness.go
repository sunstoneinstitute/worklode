package restorecheck

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// Equal rows do not prove a sound copy: the comparison reads the tables, never
// their indexes. The checks here read every page of every table and index of
// the copy. They need a superuser and take locks, so they never run against
// the live database.

const (
	// soundSchema holds the checking extensions, apart from Worklode's own.
	soundSchema = "wl_restore_check"
	readTries   = 3 // how often an object is read when the server stops during it
	onlyCopy    = "not checked; only the copy is"
)

// soundnessParams adjusts sessionParams for the superuser session. A check may
// wait for the copy's own autovacuum. work_mem keeps a bitmap exact, so a wrong
// index entry is not hidden by a recheck.
var soundnessParams = map[string]string{
	"default_transaction_read_only": "off",
	"lock_timeout":                  "60s",
	"work_mem":                      "128MB",
}

// soundCheck reads one object. The string says what is wrong with it; the
// error is the server's, which isDamage tells apart.
type soundCheck struct {
	object string
	run    func(context.Context, *pgx.Conn) (string, error)
	// table is the table an index belongs to. When that is damaged, the index
	// is not read: the damage would be reported again under each index.
	table string
}

// isDamage reports whether an error met while reading an object says something
// about the object. Classes 42, 53 and 55 are a mistake in the check, a lack of
// room and a lock; class 57 is the server shutting down or starting up.
func isDamage(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || len(pgErr.Code) < 2 {
		return false
	}
	switch pgErr.Code[:2] {
	case "42", "53", "55", "57":
		return false
	}
	return true
}

// checkSoundness checks every table and index of the restored copy, the system
// catalogs included, and returns what is damaged and how many indexes it read.
// open connects as a superuser and waits for a server that is restarting.
func checkSoundness(ctx context.Context, open func(context.Context) (*pgx.Conn, error)) ([]model.RestoreMismatch, int, error) {
	conn, err := open(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	if _, err := conn.Exec(ctx, `CREATE SCHEMA IF NOT EXISTS `+soundSchema+`;
		CREATE EXTENSION IF NOT EXISTS amcheck SCHEMA `+soundSchema+`;
		CREATE EXTENSION IF NOT EXISTS pageinspect SCHEMA `+soundSchema); err != nil {
		return nil, 0, fmt.Errorf("install the checking extensions: %w", err)
	}
	tables, err := tableChecks(ctx, conn)
	if err != nil {
		return nil, 0, err
	}
	indexes, err := indexChecks(ctx, conn)
	if err != nil {
		return nil, 0, err
	}
	found, err := runSoundChecks(ctx, open, append(tables, indexes...))
	return found, len(indexes), err
}

// withDamage adds the damage to the differences, one entry for each object.
func withDamage(diff, damaged []model.RestoreMismatch) []model.RestoreMismatch {
	at := map[string]int{}
	for i, d := range diff {
		at[d.Object] = i
	}
	for _, d := range damaged {
		if i, ok := at[d.Object]; ok {
			diff[i].Restored = strings.TrimPrefix(diff[i].Restored+"; "+d.Restored, "; ")
			continue
		}
		diff = append(diff, d)
	}
	return diff
}

func runSoundChecks(ctx context.Context, open func(context.Context) (*pgx.Conn, error), checks []soundCheck) ([]model.RestoreMismatch, error) {
	var found []model.RestoreMismatch
	r := reader{open: open}
	defer r.close(ctx)
	bad := map[string]bool{}
	for _, c := range checks {
		if bad[c.table] {
			continue
		}
		says, err := r.read(ctx, c)
		if err != nil {
			return nil, err
		}
		if says != "" {
			bad[c.object] = true
			found = append(found, model.RestoreMismatch{Object: c.object, Live: onlyCopy, Restored: "damaged: " + says})
		}
	}
	return found, nil
}

// reader reads the copy one object at a time over one connection. A damaged
// page can take the server down, so it connects again when the server is lost,
// and blames an object that does it every time.
type reader struct {
	open func(context.Context) (*pgx.Conn, error)
	conn *pgx.Conn
}

func (r *reader) close(ctx context.Context) {
	if r.conn != nil {
		_ = r.conn.Close(context.WithoutCancel(ctx))
		r.conn = nil
	}
}

func (r *reader) read(ctx context.Context, c soundCheck) (string, error) {
	for try := 1; ; try++ {
		if r.conn == nil {
			conn, err := r.open(ctx)
			if err != nil {
				return "", fmt.Errorf("read %s: %w", c.object, err)
			}
			r.conn = conn
		}
		says, err := c.run(ctx, r.conn)
		if err == nil {
			return says, nil
		}
		lost := r.conn.IsClosed()
		if lost {
			r.close(ctx)
		}
		if ctx.Err() != nil || !lost && !isDamage(err) {
			return "", fmt.Errorf("read %s: %w", c.object, err)
		}
		if isDamage(err) {
			return damageText(err), nil
		}
		if try == readTries {
			return "the server stopped each time this was read", nil
		}
	}
}

func damageText(err error) string {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return err.Error()
	}
	return fmt.Sprintf("%s (%s)", pgErr.Message, pgErr.Code)
}

const notTemporary = `n.nspname !~ '^pg_(toast_)?temp'`

// tableChecks has amcheck read every page of every table, materialized view
// and TOAST table, and follow each reference to a value stored out of line.
func tableChecks(ctx context.Context, conn *pgx.Conn) ([]soundCheck, error) {
	rows, err := conn.Query(ctx, `SELECT format('%I.%I', n.nspname, c.relname)
		FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN ('r', 'm', 't') AND `+notTemporary+` ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	var checks []soundCheck
	for _, name := range names {
		checks = append(checks, soundCheck{object: "table " + name, run: func(ctx context.Context, conn *pgx.Conn) (string, error) {
			var says string
			err := conn.QueryRow(ctx, `SELECT coalesce(format('%s problem(s), first in block %s: %s', count(*),
					(array_agg(blkno))[1], (array_agg(msg))[1]), '') FROM `+soundSchema+`.verify_heapam($1::regclass, check_toast => true)
				HAVING count(*) > 0`, name).Scan(&says)
			if errors.Is(err, pgx.ErrNoRows) {
				return "", nil
			}
			return says, err
		}})
	}
	return checks, nil
}

// soundIndex is what a check needs to know about one index.
type soundIndex struct {
	name, table, method string
	column, typ         string // empty unless the index is on one plain column
	opclass             string
	ext                 string // the schema of the operator class, quoted
	normalizes          bool   // hnsw: the index holds unit vectors
}

// indexChecks picks the check for each index. The definitions, whether an
// index is valid among them, were already compared with the live database.
func indexChecks(ctx context.Context, conn *pgx.Conn) ([]soundCheck, error) {
	rows, err := conn.Query(ctx, `SELECT format('%I.%I', n.nspname, c.relname), format('%I.%I', tn.nspname, t.relname), am.amname,
			coalesce(quote_ident(a.attname), ''), coalesce(a.atttypid::regtype::text, ''), o.opcname, quote_ident(opn.nspname),
			EXISTS (SELECT FROM pg_catalog.pg_amproc p WHERE p.amprocfamily = o.opcfamily AND p.amproclefttype = o.opcintype AND p.amprocnum = 2)
		FROM pg_catalog.pg_index i JOIN pg_catalog.pg_class c ON c.oid = i.indexrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		JOIN pg_catalog.pg_class t ON t.oid = i.indrelid JOIN pg_catalog.pg_namespace tn ON tn.oid = t.relnamespace
		JOIN pg_catalog.pg_am am ON am.oid = c.relam
		JOIN pg_catalog.pg_opclass o ON o.oid = i.indclass[0]
		JOIN pg_catalog.pg_namespace opn ON opn.oid = o.opcnamespace
		LEFT JOIN pg_catalog.pg_attribute a ON i.indnatts = 1 AND i.indpred IS NULL AND a.attrelid = i.indrelid AND a.attnum = i.indkey[0] AND a.attnum > 0
		WHERE c.relkind = 'i' AND i.indisvalid AND `+notTemporary+` ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	var checks []soundCheck
	var ix soundIndex
	_, err = pgx.ForEachRow(rows, []any{&ix.name, &ix.table, &ix.method, &ix.column, &ix.typ, &ix.opclass, &ix.ext, &ix.normalizes}, func() error {
		check := unchecked(ix)
		switch {
		case ix.method == "btree":
			check = checkBTree(ix)
		case ix.method == "gin" && ix.opclass == "tsvector_ops" && ix.column != "":
			check = checkWords(ix)
		case ix.method == "hnsw" && (ix.typ == "vector" || strings.HasSuffix(ix.typ, ".vector")) && ix.column != "":
			check = checkVectors(ix)
		}
		checks = append(checks, soundCheck{"index " + ix.name, check, "table " + ix.table})
		return nil
	})
	return checks, err
}

// unchecked fails the run: a new kind of index needs a check of its own before
// a passing result may speak for it.
func unchecked(ix soundIndex) func(context.Context, *pgx.Conn) (string, error) {
	return func(context.Context, *pgx.Conn) (string, error) {
		return fmt.Sprintf("the restore check has no check for this index (%s, %s)", ix.method, ix.opclass), nil
	}
}

// checkBTree has amcheck verify the order and the links between all pages,
// find each entry again from the root, find every row of the table in the
// index, and look for duplicates in a unique index.
func checkBTree(ix soundIndex) func(context.Context, *pgx.Conn) (string, error) {
	return func(ctx context.Context, conn *pgx.Conn) (string, error) {
		_, err := conn.Exec(ctx, `SELECT `+soundSchema+`.bt_index_parent_check($1::regclass,
			heapallindexed => true, rootdescend => true, checkunique => true)`, ix.name)
		return "", err
	}
}

// checkWords checks a text search index (GIN over tsvector). amcheck reads
// GIN only from Postgres 18 on, so this asks the index for every word the
// table holds, and compares the rows it answers with the rows that have it.
func checkWords(ix soundIndex) func(context.Context, *pgx.Conn) (string, error) {
	return func(ctx context.Context, conn *pgx.Conn) (string, error) {
		// Entries of recent writes wait in a list that every search reads whole.
		if _, err := conn.Exec(ctx, `SELECT pg_catalog.gin_clean_pending_list($1::regclass)`, ix.name); err != nil {
			return "", err
		}
		var words, wrong int64
		var first *string
		if err := inTx(ctx, conn, pgx.ReadOnly, func(tx pgx.Tx) error {
			// The search must go through the index.
			if _, err := tx.Exec(ctx, `SET LOCAL enable_seqscan = off`); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `WITH words AS MATERIALIZED (
					SELECT w.lexeme, count(*) AS n, sum(pg_catalog.hashtextextended(t.ctid::text, 0)::numeric) AS rows
					FROM ONLY `+ix.table+` t, pg_catalog.unnest(t.`+ix.column+`) w GROUP BY w.lexeme)
				SELECT count(*), count(*) FILTER (WHERE bad), min(lexeme) FILTER (WHERE bad) FROM (
					SELECT w.lexeme, (w.n, w.rows) IS DISTINCT FROM (f.n, f.rows) AS bad
					FROM words w CROSS JOIN LATERAL (
						SELECT count(*) AS n, sum(pg_catalog.hashtextextended(t.ctid::text, 0)::numeric) AS rows
						FROM ONLY `+ix.table+` t
						WHERE t.`+ix.column+` @@ ('''' || replace(replace(w.lexeme, '\', '\\'), '''', '''''') || '''')::pg_catalog.tsquery
					) f) c`).Scan(&words, &wrong, &first)
		}); err != nil || wrong == 0 {
			return "", err
		}
		return fmt.Sprintf("the index finds the wrong rows for %d of %d words, first %q", wrong, words, *first), nil
	}
}
