package restorecheck

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// moment is an exact point in the live database: the contents a snapshot saw,
// and the WAL position at which recovery reproduces them.
type moment struct {
	lsn      string // recover up to here, excluding the record that starts here
	at       time.Time
	segment  string // the WAL file that must be archived before recovering
	contents *contents
}

var errNotQuiet = errors.New("a write was in progress")

// requireReadOnly refuses to go on with a role that could change the live
// database, whatever the manifests say about the role.
func requireReadOnly(ctx context.Context, conn *pgx.Conn) error {
	var user string
	var privileged, canWrite bool
	err := conn.QueryRow(ctx, `SELECT current_user,
		(SELECT rolsuper OR rolcreaterole OR rolcreatedb OR rolreplication FROM pg_catalog.pg_roles WHERE rolname = current_user),
		EXISTS (SELECT 1 FROM pg_catalog.pg_class c JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
			WHERE c.relkind IN ('r', 'p') AND `+userSchema+`
			AND pg_catalog.has_table_privilege(c.oid, 'INSERT, UPDATE, DELETE, TRUNCATE'))`).Scan(&user, &privileged, &canWrite)
	if err != nil {
		return err
	}
	if privileged || canWrite {
		return fmt.Errorf("role %q can change the live database; the restore check runs only as a read-only role", user)
	}
	return nil
}

// readLive finds a moment with no write in flight, digests the database as it
// was at that moment, and returns the WAL position that reproduces it.
//
// Why equal digests mean equal contents: a transaction is visible to a
// snapshot once it leaves the list of running transactions, which happens just
// after its commit record enters the WAL. So the two can disagree only about a
// transaction that is between those steps. Such a transaction holds the lock
// on its own transaction id, so freezeMoment reads the insert position, sees
// that no transaction id is locked, takes the snapshot, and reads the position
// again. If it did not move, every commit before it is in the snapshot and
// none after it is.
func readLive(ctx context.Context, dsn string, quietTimeout time.Duration, logf func(string, ...any)) (*moment, error) {
	conn, err := connect(ctx, dsn)
	if err != nil {
		return nil, err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	if err := requireReadOnly(ctx, conn); err != nil {
		return nil, err
	}
	// A second session, because a statement in the snapshot's own transaction
	// cannot run before the snapshot exists.
	watch, err := connect(ctx, dsn)
	if err != nil {
		return nil, err
	}
	defer watch.Close(context.WithoutCancel(ctx))

	deadline := time.Now().Add(quietTimeout)
	for attempt := 1; ; attempt++ {
		m, tx, tables, err := freezeMoment(ctx, conn, watch)
		if err == nil {
			defer tx.Rollback(context.WithoutCancel(ctx))
			logf("live database pinned at %s (%s) after %d attempt(s)", m.lsn, m.at.Format(time.RFC3339), attempt)
			if err := readSchema(ctx, tx, m.contents); err != nil {
				return nil, err
			}
			return m, readTables(ctx, tx, tables, m.contents)
		}
		if !errors.Is(err, errNotQuiet) {
			return nil, err
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("no moment without a write in flight within %s", quietTimeout)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func freezeMoment(ctx context.Context, conn, watch *pgx.Conn) (_ *moment, _ pgx.Tx, _ []string, err error) {
	fail := func(err error) (*moment, pgx.Tx, []string, error) { return nil, nil, nil, err }

	// Lock before the snapshot exists: TRUNCATE and table rewrites are not
	// snapshot-safe, and LOCK TABLE does not take a snapshot.
	pre, err := watch.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return fail(err)
	}
	tables, err := listTables(ctx, pre)
	_ = pre.Rollback(ctx)
	if err != nil {
		return fail(err)
	}
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return fail(err)
	}
	defer func() {
		if err != nil {
			_ = tx.Rollback(context.WithoutCancel(ctx))
		}
	}()
	if len(tables) > 0 {
		if _, err = tx.Exec(ctx, `LOCK TABLE ONLY `+strings.Join(tables, ", ONLY ")+` IN ACCESS SHARE MODE`); err != nil {
			return fail(fmt.Errorf("lock tables for reading: %w", err))
		}
	}

	var before, after string
	var writers int
	if err = watch.QueryRow(ctx, `SELECT pg_catalog.pg_current_wal_insert_lsn()::text`).Scan(&before); err != nil {
		return fail(err)
	}
	if err = watch.QueryRow(ctx, `SELECT count(*) FROM pg_catalog.pg_locks
		WHERE locktype = 'transactionid' AND mode = 'ExclusiveLock' AND granted`).Scan(&writers); err != nil {
		return fail(err)
	}
	if writers > 0 {
		err = errNotQuiet
		return fail(err)
	}
	m := &moment{contents: &contents{objects: map[string]string{}}}
	// The first statement of the transaction takes the snapshot.
	if err = tx.QueryRow(ctx, `SELECT pg_catalog.clock_timestamp()`).Scan(&m.at); err != nil {
		return fail(err)
	}
	// Sequences are not covered by the snapshot, so they are read inside the
	// window the two positions enclose.
	if err = readSequences(ctx, tx, m.contents); err != nil {
		return fail(err)
	}
	if err = watch.QueryRow(ctx, `SELECT pg_catalog.pg_current_wal_insert_lsn()::text`).Scan(&after); err != nil {
		return fail(err)
	}
	now, err := listTables(ctx, tx)
	if err != nil {
		return fail(err)
	}
	if before != after || !slices.Equal(tables, now) {
		err = errNotQuiet
		return fail(err)
	}
	m.lsn = after
	// Recovery stops on reaching a record at or past the target, so one has to
	// exist. This message is that record; it changes nothing, needs no
	// transaction id, and makes archive_timeout ship the segment even when the
	// database is otherwise idle.
	if err = watch.QueryRow(ctx, `SELECT pg_catalog.pg_walfile_name(
		pg_catalog.pg_logical_emit_message(false, 'worklode.restore-check', 'target'))`).Scan(&m.segment); err != nil {
		return fail(err)
	}
	return m, tx, tables, nil
}

var walSegment = regexp.MustCompile(`^[0-9A-F]{24}`)

// waitArchived waits until the segment has left the live volume and returns
// the time it was archived. It does not force a switch: how long this takes
// is the exposure being measured.
func waitArchived(ctx context.Context, dsn, segment string, timeout time.Duration) (time.Time, error) {
	conn, err := connect(ctx, dsn)
	if err != nil {
		return time.Time{}, err
	}
	defer conn.Close(context.WithoutCancel(ctx))
	deadline := time.Now().Add(timeout)
	for {
		var last, failed *string
		var at *time.Time
		if err := conn.QueryRow(ctx, `SELECT last_archived_wal, last_archived_time, last_failed_wal
			FROM pg_catalog.pg_stat_archiver`).Scan(&last, &at, &failed); err != nil {
			return time.Time{}, err
		}
		// Segments are archived in name order, and a "<segment>.<n>.backup"
		// file only after its segment, so the prefix is enough.
		if last != nil && at != nil && walSegment.MatchString(*last) && (*last)[:24] >= segment {
			return *at, nil
		}
		if time.Now().After(deadline) {
			msg := fmt.Sprintf("WAL segment %s was not archived within %s", segment, timeout)
			if failed != nil && *failed != "" {
				msg += "; archiving last failed on " + *failed
			}
			return time.Time{}, errors.New(msg)
		}
		select {
		case <-ctx.Done():
			return time.Time{}, ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}
