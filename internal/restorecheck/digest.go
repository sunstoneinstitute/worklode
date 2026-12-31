package restorecheck

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// sessionParams pins every setting that changes how a value prints or which
// rows a query sees, so equal rows give equal text on both databases.
// default_transaction_read_only is a second guard behind the role's grants.
var sessionParams = map[string]string{
	"application_name":              "worklode-restore-check",
	"bytea_output":                  "hex",
	"DateStyle":                     "ISO, YMD",
	"default_transaction_read_only": "on",
	"extra_float_digits":            "1",
	"IntervalStyle":                 "postgres",
	"jit":                           "off",
	"lock_timeout":                  "5s",
	"row_security":                  "off", // a policy that hides rows is an error, not a smaller count
	"search_path":                   "",
	"TimeZone":                      "UTC",
}

// connect opens a session with sessionParams; each map in extra overrides them.
func connect(ctx context.Context, dsn string, extra ...map[string]string) (*pgx.Conn, error) {
	cfg, err := parseDSN(dsn, extra...)
	if err != nil {
		return nil, err
	}
	return pgx.ConnectConfig(ctx, cfg)
}

func parseDSN(dsn string, extra ...map[string]string) (*pgx.ConnConfig, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		// pgx redacts the password from its own message; the DSN is not repeated.
		return nil, failf(err, "parse DSN")
	}
	for _, params := range append([]map[string]string{sessionParams}, extra...) {
		for k, v := range params {
			cfg.RuntimeParams[k] = v
		}
	}
	cfg.ConnectTimeout = 10 * time.Second
	return cfg, nil
}

// object is one thing compared. Two are equal only when their digests are. The
// digest is never reported (report.go).
type object struct {
	rows   int64 // of a table
	digest string
	fault  string // why it cannot be read
}

// contents is everything compared, keyed by object ("table public.tasks").
type contents struct {
	objects   map[string]object
	known     map[string]bool // every table and index by name, system ones too
	tables    int
	sequences int
	schema    int
	rows      int64
	bytes     int64
}

const userSchema = `n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname !~ '^pg_(toast|temp)'`

// listTables returns every ordinary table, partition and materialized view
// outside the system schemas, quoted.
func listTables(ctx context.Context, tx pgx.Tx) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT format('%I.%I', n.nspname, c.relname)
		FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN ('r', 'm') AND `+userSchema+` ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// readSequences records each sequence as the value crash recovery would give
// it. nextval logs WAL once per 32 values and keeps the remainder in log_cnt,
// so last_value alone differs between a live database and its exact restore,
// while last_value + log_cnt * increment is the logged value on both.
func readSequences(ctx context.Context, tx pgx.Tx, c *contents) error {
	rows, err := tx.Query(ctx, `SELECT format('%I.%I', n.nspname, r.relname), s.seqincrement
		FROM pg_catalog.pg_sequence s
		JOIN pg_catalog.pg_class r ON r.oid = s.seqrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = r.relnamespace
		WHERE `+userSchema+` ORDER BY 1`)
	if err != nil {
		return err
	}
	var selects []string
	var name string
	var inc int64
	if _, err := pgx.ForEachRow(rows, []any{&name, &inc}, func() error {
		selects = append(selects, fmt.Sprintf(
			`SELECT %s, (last_value::numeric + log_cnt::numeric * %d)::text || CASE WHEN is_called THEN '' ELSE ' (unused)' END FROM %s`,
			quoteLiteral(name), inc, name))
		return nil
	}); err != nil {
		return err
	}
	c.sequences = len(selects)
	if len(selects) == 0 {
		return nil
	}
	rows, err = tx.Query(ctx, strings.Join(selects, " UNION ALL "))
	if err != nil {
		return err
	}
	var value string
	_, err = pgx.ForEachRow(rows, []any{&name, &value}, func() error {
		c.objects["sequence "+name] = object{digest: value}
		return nil
	})
	return err
}

func quoteLiteral(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// digestTable counts a table's rows and adds up two independent 64-bit hashes
// of each row's text. The sums do not depend on row order, and unlike XOR they
// notice a row that is duplicated an even number of times.
func digestTable(ctx context.Context, tx pgx.Tx, table string) (object, error) {
	var n int64
	var a, b string
	err := tx.QueryRow(ctx, `SELECT count(*),
			coalesce(sum(pg_catalog.hashtextextended(r.wl_row, 0)::numeric), 0)::text,
			coalesce(sum(pg_catalog.hashtextextended(r.wl_row, 7919)::numeric), 0)::text
		FROM (SELECT wl_t::text AS wl_row FROM ONLY `+table+` AS wl_t OFFSET 0) r`).Scan(&n, &a, &b)
	if err != nil {
		return object{}, err
	}
	return object{rows: n, digest: a + "/" + b}, nil
}

// schemaQueries each return (object, definition). They catch a restore whose
// rows match but whose constraints, indexes or functions do not.
var schemaQueries = []string{
	`SELECT format('column %I.%I.%I', n.nspname, c.relname, a.attname),
		concat_ws('|', pg_catalog.format_type(a.atttypid, a.atttypmod), a.attnotnull, a.attidentity, a.attgenerated,
			(SELECT pg_catalog.pg_get_expr(d.adbin, d.adrelid) FROM pg_catalog.pg_attrdef d WHERE d.adrelid = a.attrelid AND d.adnum = a.attnum))
		FROM pg_catalog.pg_attribute a JOIN pg_catalog.pg_class c ON c.oid = a.attrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE a.attnum > 0 AND NOT a.attisdropped AND c.relkind IN ('r', 'p', 'm', 'v') AND ` + userSchema,
	`SELECT format('constraint %I.%I.%I', n.nspname, c.relname, o.conname),
		concat_ws('|', pg_catalog.pg_get_constraintdef(o.oid), o.convalidated)
		FROM pg_catalog.pg_constraint o JOIN pg_catalog.pg_class c ON c.oid = o.conrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace WHERE ` + userSchema,
	`SELECT format('index %I.%I', n.nspname, c.relname), concat_ws('|', pg_catalog.pg_get_indexdef(i.indexrelid), i.indisvalid)
		FROM pg_catalog.pg_index i JOIN pg_catalog.pg_class c ON c.oid = i.indexrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace WHERE ` + userSchema,
	`SELECT format('trigger %I.%I.%I', n.nspname, c.relname, t.tgname), concat_ws('|', pg_catalog.pg_get_triggerdef(t.oid), t.tgenabled)
		FROM pg_catalog.pg_trigger t JOIN pg_catalog.pg_class c ON c.oid = t.tgrelid
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace WHERE NOT t.tgisinternal AND ` + userSchema,
	`SELECT format('view %I.%I', n.nspname, c.relname), pg_catalog.pg_get_viewdef(c.oid)
		FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN ('v', 'm') AND ` + userSchema,
	`SELECT format('function %s', p.oid::regprocedure), pg_catalog.pg_get_functiondef(p.oid)
		FROM pg_catalog.pg_proc p JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
		WHERE p.prokind IN ('f', 'p') AND ` + userSchema,
	`SELECT 'extension ' || extname, extversion FROM pg_catalog.pg_extension`,
}

func readSchema(ctx context.Context, tx pgx.Tx, c *contents) error {
	for _, q := range schemaQueries {
		rows, err := tx.Query(ctx, q)
		if err != nil {
			return err
		}
		var name, def string
		if _, err := pgx.ForEachRow(rows, []any{&name, &def}, func() error {
			c.objects[name] = object{digest: def}
			c.schema++
			return nil
		}); err != nil {
			return err
		}
	}
	rows, err := tx.Query(ctx, `SELECT format('%I.%I', n.nspname, c.relname)
		FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace`)
	if err != nil {
		return err
	}
	c.known = map[string]bool{}
	var name string
	_, err = pgx.ForEachRow(rows, []any{&name}, func() error {
		c.known[name] = true
		return nil
	})
	return err
}

func (c *contents) add(table string, o object) {
	c.objects["table "+table] = o
	c.tables++
	c.rows += o.rows
}

func readTables(ctx context.Context, tx pgx.Tx, tables []string, c *contents) error {
	for _, t := range tables {
		o, err := digestTable(ctx, tx, t)
		if err != nil {
			return failf(err, "read table %s", t)
		}
		c.add(t, o)
	}
	return tx.QueryRow(ctx, `SELECT pg_catalog.pg_database_size(pg_catalog.current_database())`).Scan(&c.bytes)
}

// readContents digests a database that nothing else writes to: the copy. A
// table that cannot be read is recorded as such, so it shows as a difference.
// known holds the names that may be reported.
func readContents(ctx context.Context, open func(context.Context) (*pgx.Conn, error), known map[string]bool) (*contents, error) {
	r := reader{open: open}
	defer r.close(ctx)
	var c *contents
	var tables []string
	says, err := r.read(ctx, soundCheck{object: "the definitions", run: func(ctx context.Context, conn *pgx.Conn) (string, error) {
		c = &contents{objects: map[string]object{}}
		return "", inTx(ctx, conn, pgx.ReadOnly, func(tx pgx.Tx) (err error) {
			if tables, err = listTables(ctx, tx); err != nil {
				return err
			}
			if err := readSequences(ctx, tx, c); err != nil {
				return err
			}
			return readSchema(ctx, tx, c)
		})
	}})
	if err != nil {
		return nil, err
	}
	if says != "" {
		return nil, failf(nil, "the restored copy's definitions cannot be read: %s", says)
	}
	for _, t := range tables {
		var o object
		says, err := r.read(ctx, soundCheck{object: publicName(known, "table", t), run: func(ctx context.Context, conn *pgx.Conn) (string, error) {
			return "", inTx(ctx, conn, pgx.ReadOnly, func(tx pgx.Tx) (err error) {
				o, err = digestTable(ctx, tx, t)
				return err
			})
		}})
		if err != nil {
			return nil, err
		}
		if says != "" {
			o = object{fault: "cannot be read: " + says}
		}
		c.add(t, o)
	}
	return c, nil
}

// inTx runs a read that needs one snapshot, or settings or locks of its own.
func inTx(ctx context.Context, conn *pgx.Conn, mode pgx.TxAccessMode, run func(pgx.Tx) error) error {
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: mode})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	return run(tx)
}

// compare lists every object that differs, sorted by name, and counts the ones
// only the copy has.
func compare(live, restored *contents) []model.RestoreMismatch {
	var out []model.RestoreMismatch
	for name, l := range live.objects {
		r, ok := restored.objects[name]
		if ok && r == l {
			continue
		}
		d := model.RestoreMismatch{Object: name, Live: l.summary(name)}
		if ok {
			d.Restored = r.summary(name)
		}
		if d.Live == d.Restored {
			d.Restored += ", not the same"
		}
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Object < out[j].Object })
	extra := 0
	for name := range restored.objects {
		if _, ok := live.objects[name]; !ok {
			extra++
		}
	}
	if extra > 0 {
		out = append(out, model.RestoreMismatch{Object: unknownObjects, Restored: strconv.Itoa(extra)})
	}
	return out
}

// summary says what may be reported about an object.
func (o object) summary(name string) string {
	switch {
	case o.fault != "":
		return o.fault
	case strings.HasPrefix(name, "table "):
		return fmt.Sprintf("%d rows", o.rows)
	}
	return "present"
}
