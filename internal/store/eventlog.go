package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

// An event id is taken when the event is written and seen when its transaction
// commits, so a lower id can commit after a higher one. A cursor that passed
// the higher one would never see the lower (WL-REQ-106). Transaction ids do not
// say which event ids are still out: a transaction may get its xid long before
// or after it takes an event id. The locks do say it, exactly:
//
//   - nextval takes a RowExclusiveLock on the sequence before it reads the
//     value, and Postgres keeps that lock until the transaction ends, a
//     savepoint rolled back or not. So a transaction holding an id that may
//     still commit is always in pg_locks, whichever release wrote it.
//   - nextEventID also publishes the first id its transaction took, as a
//     shared advisory lock on that number. Ids only grow, so every event the
//     transaction can still commit is at or above it.
//
// Every id below the lowest one published is therefore settled: committed and
// visible to the next statement, or never to be. Nothing is written or
// remembered for that, so any server process computes the same answer, and a
// restart loses nothing.
//
// This needs events_id_seq to keep CACHE 1. With a larger cache a session
// hands out ids it reserved in an earlier transaction, without the lock.

// eventHoldTag marks the advisory locks nextEventID takes, in the top 16 bits
// of the key; the low 48 are the event id. Every other advisory key here is a
// sign-extended 32-bit hash, whose top 16 bits are all zeros or all ones.
const eventHoldTag = "22359"

// nextEventID is the SQL expression that takes an id for a new event. Every
// insert into events uses it (insertEvent does), because the first id a
// transaction publishes stands for all it takes. The transaction-local setting
// says one is published, so a transaction of many events holds one lock.
const nextEventID = `(WITH next AS MATERIALIZED (
	SELECT n AS id,
	       CASE WHEN coalesce(current_setting('worklode.event_hold', true), '') = ''
	            THEN set_config('worklode.event_hold',
	                 n::text || pg_advisory_xact_lock_shared((` + eventHoldTag + `::bigint << 48) | n)::text, true)
	       END AS hold
	  FROM nextval('events_id_seq') n)
	SELECT id FROM next)`

// insertEvent opens an insert of one event. The source, external id, type,
// payload and time received follow it, and the closing parenthesis.
const insertEvent = `INSERT INTO events (id, source, external_id, type, payload, received_at)
	OVERRIDING SYSTEM VALUE
	VALUES (` + nextEventID + `, `

// ErrEventLogHeld means an open transaction took an event id without
// publishing it, so no position in the log is known to be settled. Only a
// server from before nextEventID, or a hand-run nextval, does that. The read
// is refused, since an empty answer would say there is nothing to read.
var ErrEventLogHeld = errors.New("the event log is waiting for an open transaction, try again")

// EventLogPosition is where the log stands. Settled is the position cursor
// reads stop at: no event at or below it can still appear. Head is the newest
// committed event. Settled below Head means that committed events wait for an
// open transaction that holds a lower id.
type EventLogPosition struct {
	Settled, Head int64
}

// The wait for a transaction that published no id. One of this release is
// between two steps of one statement, so the first retry nearly always
// answers; one of the previous release takes as long as its transaction does.
var (
	eventHoldFirstRetry = time.Millisecond
	eventHoldMaxRetry   = 50 * time.Millisecond
	eventHoldWait       = time.Second
)

// EventLogPosition reads where the log stands. Rows must be read in a later
// statement: a transaction that ended before the locks were read is visible
// only to a snapshot taken after that.
func (s *Store) EventLogPosition(ctx context.Context) (EventLogPosition, error) {
	seen, err := s.eventHolders(ctx)
	if err != nil || len(seen.unpublished) == 0 {
		return seen.position(seen.head), err
	}
	// Any transaction that took an id up to the first head is in the first
	// reading or already over. So waiting for the unpublished ones in it is
	// enough, however many new ones come: a steady load cannot starve this.
	first, waiting := seen.head, seen.unpublished
	deadline := time.Now().Add(eventHoldWait)
	for delay := eventHoldFirstRetry; ; delay = min(2*delay, eventHoldMaxRetry) {
		select {
		case <-ctx.Done():
			return EventLogPosition{Head: seen.head}, ctx.Err()
		case <-time.After(delay):
		}
		if seen, err = s.eventHolders(ctx); err != nil {
			return EventLogPosition{}, err
		}
		if len(seen.unpublished) == 0 {
			return seen.position(seen.head), nil
		}
		waiting = slices.DeleteFunc(waiting, func(tx string) bool { return !slices.Contains(seen.unpublished, tx) })
		if len(waiting) == 0 {
			return seen.position(first), nil
		}
		if time.Now().After(deadline) {
			return EventLogPosition{Head: seen.head}, ErrEventLogHeld
		}
	}
}

// eventHolders is one reading of the open transactions that hold event ids.
type eventHolders struct {
	head        int64    // newest event visible before the locks were read
	lowest      int64    // lowest id published, MaxInt64 when none is
	unpublished []string // virtual transactions holding an id they published nothing for
}

// position is the log's position when every id up to through was taken before
// this reading and none of it is unpublished.
func (h eventHolders) position(through int64) EventLogPosition {
	return EventLogPosition{Settled: min(through, h.lowest-1), Head: h.head}
}

func (s *Store) eventHolders(ctx context.Context) (eventHolders, error) {
	var h eventHolders
	var lowest sql.NullInt64
	var unpublished string
	// One statement is enough for head to be older than the locks: max(id) is
	// as of the statement's snapshot, and pg_locks is read while it runs.
	if err := s.db.QueryRowContext(ctx,
		`WITH holders AS (
		     SELECT virtualtransaction AS tx,
		            min((classid::bigint << 32 | objid::bigint) & ((1::bigint << 48) - 1))
		                FILTER (WHERE locktype = 'advisory') AS first_id
		       FROM pg_locks
		      WHERE granted AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
		        AND ((locktype = 'relation' AND relation = 'events_id_seq'::regclass AND mode = 'RowExclusiveLock')
		          OR (locktype = 'advisory' AND objsubid = 1 AND classid::bigint >> 16 = `+eventHoldTag+`))
		      GROUP BY virtualtransaction)
		 SELECT (SELECT coalesce(max(id), 0) FROM events),
		        min(first_id),
		        coalesce(string_agg(tx, ' ') FILTER (WHERE first_id IS NULL), '')
		   FROM holders`).Scan(&h.head, &lowest, &unpublished); err != nil {
		return h, fmt.Errorf("event log position: %w", err)
	}
	h.lowest = math.MaxInt64
	if lowest.Valid {
		h.lowest = lowest.Int64
	}
	h.unpublished = strings.Fields(unpublished)
	return h, nil
}

// EventLogHorizonID returns the position every cursor read of the log can
// currently reach (EventLogPosition.Settled).
func (s *Store) EventLogHorizonID(ctx context.Context) (int64, error) {
	p, err := s.EventLogPosition(ctx)
	return p.Settled, err
}
