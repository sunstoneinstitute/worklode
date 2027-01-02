package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"
)

// eventHorizon is the commit-horizon predicate every cursor read of events
// carries (WL-RULE-179): a row is only readable once no transaction older
// than its writer can still commit, so an id can never appear behind a
// position a subscriber has already passed. One const, not one literal per
// query — the whole ordered-log guarantee is this line.
const eventHorizon = "txid < pg_snapshot_xmin(pg_current_snapshot())"

// Event is one ingested fact: a webhook delivery, a watcher observation, a
// CLI action, or an internal system event. Events are the append-only log
// that everything else in the store is derived from.
type Event struct {
	ID         int64
	Source     string
	ExternalID string
	Type       string
	Payload    []byte
	ReceivedAt time.Time
	Applied    bool
}

// eventColumns is the SELECT list scanEvent expects, in order.
const eventColumns = `id, source, external_id, type, payload, received_at, applied_at IS NOT NULL`

// scanEvent reads one row selected with eventColumns, normalising the
// timestamp to UTC the way every event reader wants it.
func scanEvent(row rowScanner) (Event, error) {
	var e Event
	if err := row.Scan(&e.ID, &e.Source, &e.ExternalID, &e.Type, &e.Payload, &e.ReceivedAt, &e.Applied); err != nil {
		return Event{}, err
	}
	e.ReceivedAt = e.ReceivedAt.UTC()
	return e, nil
}

// RecordEvent records one event and, on first sight of it, applies its
// effect via apply — all inside a single transaction. (source, externalID)
// identifies the event: if it has already been recorded, RecordEvent
// returns the existing event's id, inserted=false, and does not call apply.
// This makes redelivered webhooks and re-run watcher ticks safe to retry.
//
// If apply returns an error, the whole transaction (including the event
// insert) rolls back and that error is returned. A caller whose applies are
// replay-safe and must not lose the delivery on a failed apply uses
// RecordEventThenApply instead.
//
// An act on a closed project is refused with ErrProjectClosed before apply runs
// (see refuseClosedProject).
//
// apply may be nil to record an event with no side effect.
func (s *Store) RecordEvent(
	ctx context.Context,
	source, externalID, typ string,
	payload []byte,
	apply func(tx *sql.Tx, eventID int64) error,
) (id int64, inserted bool, err error) {
	txErr := s.Tx(ctx, func(tx *sql.Tx) error {
		receivedAt := s.nowFn().UTC()

		// With DO NOTHING, RETURNING yields no row on conflict, so
		// sql.ErrNoRows means the event was already recorded.
		scanErr := tx.QueryRowContext(ctx,
			`INSERT INTO events (source, external_id, type, payload, received_at)
			 VALUES ($1, $2, $3, $4, $5)
			 ON CONFLICT (source, external_id) DO NOTHING
			 RETURNING id`,
			source, externalID, typ, payload, receivedAt,
		).Scan(&id)
		if errors.Is(scanErr, sql.ErrNoRows) {
			// Already recorded: look up the existing id and skip apply.
			existing, lookupErr := recordedEventID(ctx, tx, source, externalID)
			if lookupErr != nil {
				return lookupErr
			}
			id, inserted = existing, false
			return nil
		}
		if scanErr != nil {
			return fmt.Errorf("insert event: %w", scanErr)
		}
		inserted = true
		if err := s.refuseClosedAct(tx, source, typ, payload); err != nil {
			return err
		}

		if apply != nil {
			if err := apply(tx, id); err != nil {
				return err
			}
		}
		return settleIntakeFact(tx, receivedAt, id, source, typ)
	})
	if txErr != nil {
		return 0, false, txErr
	}
	return id, inserted, nil
}

// InsertEventTx records a further event inside a transaction that already
// records one, for an act that has several subjects: a promotion adds a
// project and each of its Crew. It is written once with its act and never
// redelivered, so it takes no external id and has no dedup.
func InsertEventTx(tx *sql.Tx, now time.Time, source, typ string, payload any) (int64, error) {
	ext, err := randomExternalID()
	if err != nil {
		return 0, err
	}
	raw, err := EventPayload(payload)
	if err != nil {
		return 0, err
	}
	var id int64
	if err := tx.QueryRow(
		`INSERT INTO events (source, external_id, type, payload, received_at)
		 VALUES ($1, $2, $3, $4, $5) RETURNING id`,
		source, ext, typ, raw, now.UTC()).Scan(&id); err != nil {
		return 0, fmt.Errorf("insert %s event: %w", typ, err)
	}
	return id, nil
}

// ApplyFailedError reports that RecordEventThenApply durably recorded the
// event but its apply failed. The event row is committed with a NULL
// applied_at, so the replay engine (WL-SPEC-80 engine 1) — or a manual
// redelivery — can re-run the apply; nothing was lost.
type ApplyFailedError struct {
	EventID int64
	Err     error
}

func (e *ApplyFailedError) Error() string {
	return fmt.Sprintf("event %d recorded, apply failed: %v", e.EventID, e.Err)
}

func (e *ApplyFailedError) Unwrap() error { return e.Err }

// RecordEventThenApply is RecordEvent with the delivery's durability split
// from its effect: the event row commits in its own transaction first, and
// apply runs in a second one. A failed apply therefore returns
// *ApplyFailedError and leaves the row behind with applied_at NULL — the
// state the replay engine (WL-SPEC-80 engine 1) exists to repair — instead of
// rolling the delivery back and answering an error nothing will redeliver
// (WL-247).
//
// The split changes the dedup contract too: a redelivered event whose row
// exists but was never marked applied gets its apply run (inserted=false),
// so redelivering a failed delivery repairs it. Only an event already
// marked applied skips apply. That makes this method specific to sources
// whose applies set the applied_at marker and are order-safe under replay —
// today the GitHub webhook path. Everything else keeps RecordEvent's
// one-transaction atomicity.
//
// apply may be nil to record an event with no side effect; such a row is
// left awaiting replay exactly as under RecordEvent.
func (s *Store) RecordEventThenApply(
	ctx context.Context,
	source, externalID, typ string,
	payload []byte,
	apply func(tx *sql.Tx, eventID int64) error,
) (id int64, inserted bool, err error) {
	needApply := apply != nil
	txErr := s.Tx(ctx, func(tx *sql.Tx) error {
		receivedAt := s.nowFn().UTC()
		scanErr := tx.QueryRowContext(ctx,
			`INSERT INTO events (source, external_id, type, payload, received_at)
			 VALUES ($1, $2, $3, $4, $5)
			 ON CONFLICT (source, external_id) DO NOTHING
			 RETURNING id`,
			source, externalID, typ, payload, receivedAt,
		).Scan(&id)
		if errors.Is(scanErr, sql.ErrNoRows) {
			// Already recorded. Re-run apply only if no apply ever
			// completed, so a redelivery repairs a failed delivery and a
			// completed one stays a no-op.
			var appliedAt sql.NullTime
			if err := tx.QueryRowContext(ctx,
				`SELECT id, applied_at FROM events WHERE source = $1 AND external_id = $2`,
				source, externalID,
			).Scan(&id, &appliedAt); err != nil {
				return fmt.Errorf("look up existing event: %w", err)
			}
			inserted = false
			needApply = needApply && !appliedAt.Valid
			return nil
		}
		if scanErr != nil {
			return fmt.Errorf("insert event: %w", scanErr)
		}
		inserted = true
		return nil
	})
	if txErr != nil {
		return 0, false, txErr
	}

	if !needApply {
		return id, inserted, nil
	}
	if applyErr := s.Tx(ctx, func(tx *sql.Tx) error {
		return apply(tx, id)
	}); applyErr != nil {
		return id, inserted, &ApplyFailedError{EventID: id, Err: applyErr}
	}
	return id, inserted, nil
}

// RecordEventWithID is RecordEvent for payloads that must embed their own
// event id (WL-RULE-179: the JSON-LD `@id` is `wlid:event/<id>`). It
// reserves the id from the events.id sequence first, then calls payloadFor
// to build the payload before inserting — the reverse of RecordEvent, which
// lets the INSERT assign the id. (source, externalID) still governs
// idempotency, but only for apply: payloadFor runs on every call, including
// replays, because the reserved id is needed to build the payload before
// the INSERT can detect the conflict. On conflict the existing id is
// returned, inserted=false, and apply is not called; the payload just
// built is discarded and its id is burned (see the INSERT comment below).
//
// payloadFor must not be nil.
func (s *Store) RecordEventWithID(
	ctx context.Context,
	source, externalID, typ string,
	payloadFor func(eventID int64) ([]byte, error),
	apply func(tx *sql.Tx, eventID int64) error,
) (id int64, inserted bool, err error) {
	err = s.Tx(ctx, func(tx *sql.Tx) error {
		id, inserted, err = s.RecordEventWithIDTx(ctx, tx, source, externalID, typ, payloadFor, apply)
		return err
	})
	if err != nil {
		return 0, false, err
	}
	return id, inserted, nil
}

// RecordEventWithIDTx is RecordEventWithID inside the caller's transaction, for
// an event that commits with another one.
func (s *Store) RecordEventWithIDTx(
	ctx context.Context, tx *sql.Tx,
	source, externalID, typ string,
	payloadFor func(eventID int64) ([]byte, error),
	apply func(tx *sql.Tx, eventID int64) error,
) (id int64, inserted bool, err error) {
	if payloadFor == nil {
		return 0, false, fmt.Errorf("record event with id: payloadFor must not be nil")
	}
	receivedAt := s.nowFn().UTC()

	var reservedID int64
	if err := tx.QueryRowContext(ctx,
		`SELECT nextval(pg_get_serial_sequence('events', 'id'))`,
	).Scan(&reservedID); err != nil {
		return 0, false, fmt.Errorf("reserve event id: %w", err)
	}

	payload, err := payloadFor(reservedID)
	if err != nil {
		return 0, false, fmt.Errorf("build payload for event %d: %w", reservedID, err)
	}

	// With DO NOTHING, RETURNING yields no row on conflict, so
	// sql.ErrNoRows means the event was already recorded. The
	// reserved sequence value is burned in that case — fine,
	// offsets are positions, not counts (WL-RULE-179).
	scanErr := tx.QueryRowContext(ctx,
		`INSERT INTO events (id, source, external_id, type, payload, received_at)
		 OVERRIDING SYSTEM VALUE
		 VALUES ($1, $2, $3, $4, $5, $6)
		 ON CONFLICT (source, external_id) DO NOTHING
		 RETURNING id`,
		reservedID, source, externalID, typ, payload, receivedAt,
	).Scan(&id)
	if errors.Is(scanErr, sql.ErrNoRows) {
		existing, lookupErr := recordedEventID(ctx, tx, source, externalID)
		if lookupErr != nil {
			return 0, false, lookupErr
		}
		return existing, false, nil
	}
	if scanErr != nil {
		return 0, false, fmt.Errorf("insert event: %w", scanErr)
	}
	if err := s.refuseClosedAct(tx, source, typ, payload); err != nil {
		return 0, false, err
	}

	if apply != nil {
		if err := apply(tx, id); err != nil {
			return 0, false, err
		}
	}
	return id, true, nil
}

// SetEventPayload rewrites the payload of an event from inside the same
// transaction its apply runs in. RecordEvent inserts the payload before apply,
// so a mutation whose event has to state what it did — doc.patched names the
// sections it changed and how the caller classified them (WL-RULE-179) — cannot
// know it in time. The rewrite commits with the mutation or not at all, so the
// log never carries a payload for a write that rolled back.
func SetEventPayload(tx *sql.Tx, eventID int64, payload []byte) error {
	if _, err := tx.Exec(`UPDATE events SET payload = $2 WHERE id = $1`, eventID, payload); err != nil {
		return fmt.Errorf("set payload of event %d: %w", eventID, err)
	}
	return nil
}

// EventPayload marshals v as an event payload. Every payload is a JSON
// object naming what the event is about; an event about one task names it
// under the "task" key, so GET /api/v1/events attributes the event on its
// own without a second read of state_log (WL-RULE-179).
func EventPayload(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("marshal event payload: %w", err)
	}
	return b, nil
}

// AttributeEventToTask sets "task" on the payload of the event being
// recorded, for the events whose task id does not exist until apply runs:
// task.created mints the id from the project counter
// inside the transaction, after RecordEvent has already marshalled the
// payload (WL-RULE-179).
//
// It must be called from inside that same transaction — the apply callback —
// so the event row becomes visible to any reader already carrying its task
// id. No committed row is ever rewritten: the INSERT and this UPDATE are one
// transaction, and events are read below the commit horizon, so the
// intermediate payload is unobservable. That is what keeps the log
// append-only in the sense that matters (WL-RULE-179's objection is to patching a
// row that has already committed).
func AttributeEventToTask(tx *sql.Tx, eventID int64, taskID string) error {
	what := fmt.Sprintf("attribute event %d to task %s", eventID, taskID)
	return mergeEventPayload(tx, eventID, map[string]any{"task": taskID}, what)
}

// MergeEventPayload folds fields into an already-inserted event's payload,
// for the values that do not exist until the transaction runs: a minted id, a
// position resolved against the rows already there. Same rule and the same
// justification as AttributeEventToTask — call it only from the apply
// callback of the event it names.
func MergeEventPayload(tx *sql.Tx, eventID int64, fields map[string]any) error {
	return mergeEventPayload(tx, eventID, fields, fmt.Sprintf("merge into event %d payload", eventID))
}

// mergeEventPayload is the single writer both forms share; what names the
// operation in every error it returns.
func mergeEventPayload(tx *sql.Tx, eventID int64, fields map[string]any, what string) error {
	extra, err := json.Marshal(fields)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	res, err := tx.Exec(
		`UPDATE events
		    SET payload = CASE WHEN jsonb_typeof(payload) = 'object' THEN payload ELSE '{}'::jsonb END
		                  || $2::jsonb
		  WHERE id = $1`,
		eventID, extra)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return requireOneAffected(res, what, fmt.Errorf("event %d: %w", eventID, ErrNotFound))
}

// recordedEventID reads back the id of the event (source, externalID) already
// names, for the ON CONFLICT DO NOTHING path both RecordEvent forms take when
// the insert finds the event was recorded earlier.
func recordedEventID(ctx context.Context, tx *sql.Tx, source, externalID string) (int64, error) {
	var id int64
	if err := tx.QueryRowContext(ctx,
		`SELECT id FROM events WHERE source = $1 AND external_id = $2`,
		source, externalID,
	).Scan(&id); err != nil {
		return 0, fmt.Errorf("look up existing event: %w", err)
	}
	return id, nil
}

// GetEvent looks up one event by id. Returns ErrNotFound if it does not
// exist.
//
// It reads by primary key and is deliberately not eventHorizon-bounded — it
// is not a cursor read, and a caller that already has an id (from
// RecordEvent/RecordEventWithID/Emit) would otherwise have to wait out the
// commit horizon to read its own write back. Do not add the predicate here.
func (s *Store) GetEvent(ctx context.Context, id int64) (Event, error) {
	e, err := scanEvent(s.db.QueryRowContext(ctx,
		`SELECT `+eventColumns+` FROM events WHERE id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Event{}, ErrNotFound
	}
	if err != nil {
		return Event{}, fmt.Errorf("get event %d: %w", id, err)
	}
	return e, nil
}

// EventSubscriber mirrors one event_subscribers row (WL-RULE-179).
type EventSubscriber struct {
	Name      string
	LastRead  int64
	LastAcked int64
	UpdatedAt time.Time
}

// EnsureEventSubscriber creates the subscriber row if absent. Offset 0
// means a new subscriber replays the whole log — the right default for a
// rule set that should have been running all along (WL-RULE-179).
func (s *Store) EnsureEventSubscriber(ctx context.Context, name string) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO event_subscribers (name, updated_at) VALUES ($1, $2)
		 ON CONFLICT (name) DO NOTHING`, name, s.nowFn().UTC())
	if err != nil {
		return fmt.Errorf("ensure event subscriber %s: %w", name, err)
	}
	return nil
}

// ResetEventRead rewinds last_read_offset to last_acked_offset. Called
// once when a consumer acquires the subscriber lock: everything read but
// unacked by the previous holder is redelivered (at-least-once).
func (s *Store) ResetEventRead(ctx context.Context, name string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE event_subscribers SET last_read_offset = last_acked_offset, updated_at = $2
		 WHERE name = $1`, name, s.nowFn().UTC())
	if err != nil {
		return fmt.Errorf("reset event read for %s: %w", name, err)
	}
	return requireOneAffected(res, "reset event read for "+name,
		fmt.Errorf("event subscriber %s: %w", name, ErrNotFound))
}

// ReadEventBatch returns up to limit events after the subscriber's
// last_read_offset that are below the commit horizon, in id order, and
// advances last_read_offset to the last id returned — one transaction.
func (s *Store) ReadEventBatch(ctx context.Context, name string, limit int) ([]Event, error) {
	var events []Event
	txErr := s.Tx(ctx, func(tx *sql.Tx) error {
		var lastRead int64
		if err := tx.QueryRowContext(ctx,
			`SELECT last_read_offset FROM event_subscribers WHERE name = $1 FOR UPDATE`,
			name,
		).Scan(&lastRead); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("event subscriber %s: %w", name, ErrNotFound)
			}
			return fmt.Errorf("lock event subscriber %s: %w", name, err)
		}

		rows, err := tx.QueryContext(ctx,
			`SELECT `+eventColumns+`
			   FROM events
			  WHERE id > $1
			    AND `+eventHorizon+`
			  ORDER BY id
			  LIMIT $2`,
			lastRead, limit,
		)
		if err != nil {
			return fmt.Errorf("read events for %s: %w", name, err)
		}
		events, err = collectRows(rows, fmt.Sprintf("read events for %s", name), scanEvent)
		if err != nil {
			return err
		}

		if len(events) == 0 {
			return nil
		}
		lastID := events[len(events)-1].ID
		if _, err := tx.ExecContext(ctx,
			`UPDATE event_subscribers SET last_read_offset = $2, updated_at = $3
			 WHERE name = $1 AND last_read_offset < $2`,
			name, lastID, s.nowFn().UTC(),
		); err != nil {
			return fmt.Errorf("advance read offset for %s: %w", name, err)
		}
		return nil
	})
	if txErr != nil {
		return nil, txErr
	}
	return events, nil
}

// AckEvents advances last_acked_offset to upTo, forward only: a late or
// replayed lower ack is a silent no-op. Acking past last_read_offset is an
// error (the CHECK backstops it), and an unknown subscriber is ErrNotFound —
// like ResetEventRead and SeekEventSubscriber, because a consumer whose row
// was deleted underneath it must not believe its acks are landing.
//
// The existence check rides in the same statement as the update precisely
// because both a missing row and a non-advancing ack update zero rows, so
// RowsAffected alone cannot tell them apart. The data-modifying CTE runs
// whether or not the outer SELECT reads it.
func (s *Store) AckEvents(ctx context.Context, name string, upTo int64) error {
	var exists bool
	err := s.db.QueryRowContext(ctx,
		`WITH acked AS (
		   UPDATE event_subscribers SET last_acked_offset = $2, updated_at = $3
		    WHERE name = $1 AND $2 > last_acked_offset
		   RETURNING 1
		 )
		 SELECT EXISTS (SELECT 1 FROM event_subscribers WHERE name = $1)`,
		name, upTo, s.nowFn().UTC(),
	).Scan(&exists)
	if err != nil {
		if isCheckViolationOn(err, "event_subscribers_acked_le_read") {
			return fmt.Errorf("ack %s past last_read_offset: %w", name, err)
		}
		return fmt.Errorf("ack events for %s: %w", name, err)
	}
	if !exists {
		return fmt.Errorf("event subscriber %s: %w", name, ErrNotFound)
	}
	return nil
}

// EventSubscribers lists all subscriber rows (offsets only; Task 7 adds
// the lag/holder view).
func (s *Store) EventSubscribers(ctx context.Context) ([]EventSubscriber, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT name, last_read_offset, last_acked_offset, updated_at
		   FROM event_subscribers ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list event subscribers: %w", err)
	}
	return collectRows(rows, "list event subscribers", func(r rowScanner) (EventSubscriber, error) {
		var sub EventSubscriber
		err := r.Scan(&sub.Name, &sub.LastRead, &sub.LastAcked, &sub.UpdatedAt)
		sub.UpdatedAt = sub.UpdatedAt.UTC()
		return sub, err
	})
}

// EventFilter narrows ListEvents. Zero values do not filter.
type EventFilter struct {
	Type  string
	Since time.Time
	After int64 // exclusive id cursor, for cursor-based paging
	Limit int   // default/cap 200
	// Before is an exclusive upper id cursor; Latest orders newest first.
	// Both serve the newest-page read (WL-REQ-1921).
	Before int64
	Latest bool
	// Families keeps the events whose type starts with one of these words, up
	// to its first dot; NotTypes drops whole types. Both serve the project
	// Activity page.
	Families []string
	NotTypes []string
	// Project keeps the events whose payload names the project or something in
	// it, by way of an index, so old events cost no more than new ones. It can
	// let through an event AttributeEvents gives to another project, and it
	// drops none of this one's: AttributeEvents still decides.
	Project string
}

// MaxEventListLimit is both the default and the cap for ListEvents: a
// caller that omits Limit gets it, and a caller that asks for more than it
// is silently truncated to it rather than erroring.
//
// Exported because a caller that pages ListEvents has to know it. Paging
// stops on a short page, so a pager whose own page size exceeds this cap
// would read every page as short and stop after the first —
// internal/api/eventstream.go's streamHead is exactly that pager, and it
// pins the relationship at compile time.
const MaxEventListLimit = 200

// ListEvents returns matching events in id order (newest last, WL-REQ-182;
// newest first when f.Latest),
// horizon-bounded like every subscriber read so the tail never shows an id
// that later reads would order before.
func (s *Store) ListEvents(ctx context.Context, f EventFilter) ([]Event, error) {
	query, args := listEventsSQL(f)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list events: %w", err)
	}
	return collectRows(rows, "list events", scanEvent)
}

// listEventsSQL is ListEvents' query and its arguments.
func listEventsSQL(f EventFilter) (string, []any) {
	where := eventHorizon
	var args sqlArgs
	if f.Type != "" {
		where += " AND type = " + args.next(f.Type)
	}
	if !f.Since.IsZero() {
		where += " AND received_at >= " + args.next(f.Since.UTC())
	}
	if f.After != 0 {
		where += " AND id > " + args.next(f.After)
	}
	if f.Before != 0 {
		where += " AND id < " + args.next(f.Before)
	}
	skip := ""
	if len(f.NotTypes) > 0 {
		skip = " AND type <> ALL(" + args.next(f.NotTypes) + ")"
	}
	order := "id"
	if f.Latest {
		order = "id DESC"
	}
	limit := f.Limit
	if limit <= 0 || limit > MaxEventListLimit {
		limit = MaxEventListLimit
	}
	page := " ORDER BY " + order + " LIMIT " + args.next(limit)
	if f.Project != "" {
		if len(f.Families) > 0 {
			where += " AND split_part(type, '.', 1) = ANY(" + args.next(f.Families) + ")"
		}
		// One index probe for each thing in the project. The OFFSET holds the
		// planner to that, and the other conditions stay outside it, because every
		// other plan takes minutes for a project of ten thousand tasks: one probe
		// for them all, each event held against each of them, or a walk of the
		// ids below Before for each of them.
		return `SELECT ` + eventColumns + ` FROM events WHERE id IN (
		    SELECT DISTINCT id FROM (` + projectSubjects(args.next(f.Project)) + `) s(subject)
		     CROSS JOIN LATERAL (SELECT id, type, txid, received_at FROM events
		                          WHERE event_subjects(payload) @> ARRAY[left(s.subject, 200)] OFFSET 0) e
		     WHERE ` + where + skip + page + `)
		 ORDER BY ` + order, args.vals
	}
	if len(f.Families) == 0 {
		return `SELECT ` + eventColumns + ` FROM events WHERE ` + where + skip + page, args.vals
	}
	// The types in the log, one index probe each, and then a page of each type
	// that matches. Read by id, a family with few events costs the whole log.
	return `WITH RECURSIVE types(name) AS (
		    (SELECT type FROM events ORDER BY type LIMIT 1)
		    UNION ALL
		    SELECT (SELECT type FROM events WHERE type > types.name ORDER BY type LIMIT 1) FROM types WHERE types.name IS NOT NULL
		)
		SELECT ` + eventColumns + ` FROM events WHERE id IN (
		    SELECT e.id FROM (SELECT name AS type FROM types) t
		     CROSS JOIN LATERAL (SELECT id FROM events WHERE type = t.type AND ` + where + page + `) e
		     WHERE split_part(t.type, '.', 1) = ANY(` + args.next(f.Families) + `)` + skip + page + `)
		 ORDER BY ` + order, args.vals
}

// EventSubscriberStatus is the lode event subscribers row (WL-REQ-182): the
// durable offsets plus two derived, point-in-time facts — how far the
// subscriber trails the commit horizon, and which Postgres backend (if any)
// currently holds its advisory lock.
type EventSubscriberStatus struct {
	EventSubscriber
	Lag       int64
	HolderPID int64 // Postgres backend pid holding the lock; 0 = none
}

// EventSubscriberStatuses lists every subscriber with its lag and lock
// holder. The pg_locks join splits the 64-bit advisory key into classid
// (high 32 bits) / objid (low 32 bits) — the same split
// pg_try_advisory_lock's single-bigint form uses internally, so it must
// match exactly for the join to find the right lock. It is also scoped to
// the current database: advisory lock pids are visible cluster-wide in
// pg_locks, and a same-named subscriber on a different database must not be
// reported as this one's holder.
func (s *Store) EventSubscriberStatuses(ctx context.Context) ([]EventSubscriberStatus, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT s.name, s.last_read_offset, s.last_acked_offset, s.updated_at,
		       GREATEST(h.max_id - s.last_acked_offset, 0) AS lag,
		       COALESCE(l.pid, 0) AS holder_pid
		  FROM event_subscribers s
		 CROSS JOIN (SELECT COALESCE(MAX(id), 0) AS max_id
		               FROM events
		              WHERE `+eventHorizon+`) h
		  LEFT JOIN LATERAL (
		       SELECT pid FROM pg_locks
		        WHERE locktype = 'advisory' AND granted AND objsubid = 1
		          AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
		          AND classid = ((hashtext('wl:subscriber:' || s.name)::bigint >> 32) & 4294967295)::oid
		          AND objid   = (hashtext('wl:subscriber:' || s.name)::bigint & 4294967295)::oid
		        LIMIT 1) l ON true
		 ORDER BY s.name`)
	if err != nil {
		return nil, fmt.Errorf("event subscriber statuses: %w", err)
	}
	return collectRows(rows, "event subscriber statuses", func(r rowScanner) (EventSubscriberStatus, error) {
		var st EventSubscriberStatus
		err := r.Scan(&st.Name, &st.LastRead, &st.LastAcked, &st.UpdatedAt, &st.Lag, &st.HolderPID)
		st.UpdatedAt = st.UpdatedAt.UTC()
		return st, err
	})
}

// SeekEventSubscriber moves both offsets to the given position — the only
// path that moves an offset backwards (admin replay/skip, WL-REQ-182). Setting
// last_read_offset and last_acked_offset to the same value keeps the
// event_subscribers_acked_le_read CHECK satisfied by construction. Safe
// precisely because handlers are idempotent.
func (s *Store) SeekEventSubscriber(ctx context.Context, name string, to int64) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE event_subscribers SET last_read_offset = $2, last_acked_offset = $2, updated_at = $3
		 WHERE name = $1`, name, to, s.nowFn().UTC())
	if err != nil {
		return fmt.Errorf("seek event subscriber %s: %w", name, err)
	}
	return requireOneAffected(res, "seek event subscriber "+name,
		fmt.Errorf("event subscriber %s: %w", name, ErrNotFound))
}

// SubscriberLock pins one pool connection holding the pg_try_advisory_lock
// for a subscriber (WL-RULE-179: one active consumer). The connection is
// held for the consumer's lifetime; a crashed process drops it and
// Postgres releases the lock — failover with no lease table.
type SubscriberLock struct {
	conn *sql.Conn
	name string
}

// TryLockSubscriber takes a dedicated connection from the pool and
// attempts the advisory lock. ok=false means another consumer holds it;
// the connection is returned to the pool (safe: no lock was granted).
func (s *Store) TryLockSubscriber(ctx context.Context, name string) (l *SubscriberLock, ok bool, err error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, false, err
	}
	var got bool
	err = conn.QueryRowContext(ctx,
		`SELECT pg_try_advisory_lock(hashtext('wl:subscriber:' || $1)::bigint)`,
		name).Scan(&got)
	if err != nil || !got {
		conn.Close()
		return nil, false, err
	}
	return &SubscriberLock{conn: conn, name: name}, true, nil
}

// Healthy reports whether the lock is still held, by pinging the session
// that holds it. A session-scoped advisory lock dies exactly with its
// session and nothing but Release unlocks it, so a live connection is proof
// of the lock and a dead one is proof it is gone.
//
// A consumer needs this because the lock connection sits idle between
// polls, which is precisely when an idle_session_timeout, a pooler reap or
// a pg_terminate_backend takes it — and no query through the pool would
// notice: the pool stays healthy while the advisory lock is already
// released and a standby is free to take the stream.
func (l *SubscriberLock) Healthy(ctx context.Context) error {
	return l.conn.PingContext(ctx)
}

// Release unlocks and then discards the underlying session instead of
// pooling it. driver.ErrBadConn from Raw marks the connection broken, so
// database/sql closes the real TCP session — Postgres then guarantees the
// lock is gone even if the unlock round-trip failed.
func (l *SubscriberLock) Release(ctx context.Context) error {
	_, unlockErr := l.conn.ExecContext(ctx,
		`SELECT pg_advisory_unlock(hashtext('wl:subscriber:' || $1)::bigint)`, l.name)
	l.conn.Raw(func(any) error { return driver.ErrBadConn })
	l.conn.Close()
	return unlockErr
}

// StateLogEntry is one recorded field-level change to an entity, as written
// by LogChange. Change is the raw JSON of the change object.
type StateLogEntry struct {
	ID      int64
	Change  string
	EventID int64
	At      time.Time
}

// StateLogForEntity returns the state_log entries for one entity, oldest
// first (ties broken by insertion order).
func (s *Store) StateLogForEntity(ctx context.Context, entityKind, entityID string) ([]StateLogEntry, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, change, event_id, at FROM state_log
		 WHERE entity_kind = $1 AND entity_id = $2 ORDER BY at, id`,
		entityKind, entityID)
	if err != nil {
		return nil, fmt.Errorf("state log for %s %s: %w", entityKind, entityID, err)
	}
	return collectRows(rows, fmt.Sprintf("state log for %s %s", entityKind, entityID), func(r rowScanner) (StateLogEntry, error) {
		var e StateLogEntry
		err := r.Scan(&e.ID, &e.Change, &e.EventID, &e.At)
		e.At = e.At.UTC()
		return e, err
	})
}

// LogChange appends a row to state_log recording one field-level change to
// an entity, attributed to eventID. It must be called from inside an
// ingest transaction (e.g. from a RecordEvent apply callback) so the log
// entry commits or rolls back atomically with the change it describes.
func LogChange(tx *sql.Tx, entityKind, entityID string, eventID int64, change any) error {
	changeJSON, err := json.Marshal(change)
	if err != nil {
		return fmt.Errorf("marshal change: %w", err)
	}
	_, err = tx.Exec(
		`INSERT INTO state_log (entity_kind, entity_id, change, event_id, at)
		 VALUES ($1, $2, $3, $4, $5)`,
		entityKind, entityID, changeJSON, eventID, time.Now().UTC(),
	)
	if err != nil {
		return fmt.Errorf("insert state_log: %w", err)
	}
	return nil
}

// EventLogHorizonID returns the highest event id below the commit horizon —
// the position every cursor read of the log can currently reach. It stops
// advancing while any long-running transaction anywhere on the instance holds
// pg_snapshot_xmin back, which is this design's characteristic failure and is
// otherwise indistinguishable from a quiet log.
//
// It is the max-id half of EventSubscriberLags' query, without subtracting an
// offset: a backward index scan that stops at the first row below the horizon.
func (s *Store) EventLogHorizonID(ctx context.Context) (int64, error) {
	var id int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(id), 0) FROM events WHERE `+eventHorizon).Scan(&id); err != nil {
		return 0, fmt.Errorf("event log horizon id: %w", err)
	}
	return id, nil
}

// SubscriberLag is how far one subscriber trails the log: the highest event
// id below the commit horizon minus what it has acked (WL-RULE-179).
type SubscriberLag struct {
	Name string
	Lag  int64
}

// EventSubscriberLags returns the lag of every subscriber, by name. The
// horizon tail is shared by all of them, which is what makes the gauge read
// two pathologies at once: a stuck subscriber lags alone, a long transaction
// holding the horizon back (WL-RULE-179) lags every subscriber together.
func (s *Store) EventSubscriberLags(ctx context.Context) ([]SubscriberLag, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT s.name, GREATEST(h.max_id - s.last_acked_offset, 0)
		   FROM event_subscribers s,
		        (SELECT COALESCE(MAX(id), 0) AS max_id
		           FROM events
		          WHERE `+eventHorizon+`) h
		  ORDER BY s.name`)
	if err != nil {
		return nil, fmt.Errorf("event subscriber lags: %w", err)
	}
	return collectRows(rows, "event subscriber lags", func(r rowScanner) (SubscriberLag, error) {
		var l SubscriberLag
		if err := r.Scan(&l.Name, &l.Lag); err != nil {
			return SubscriberLag{}, err
		}
		return l, nil
	})
}

// DefaultEventRetention is the retention list used when LODE_EVENT_RETENTION
// is unset (WL-REQ-1895): GitHub deliveries, `*.ignored` ones included, live
// 30 days.
const DefaultEventRetention = "github:*=720h"

// RetentionRule gives events whose `<source>:<type>` matches Pattern (a
// path.Match glob) a time to live of TTL (WL-REQ-1895).
type RetentionRule struct {
	Pattern string
	TTL     time.Duration
}

// ParseEventRetention parses a comma-separated `<glob>=<duration>` list,
// keeping its order because the first matching rule wins. Empty means
// DefaultEventRetention. A malformed entry is an error, so a typo refuses
// server start instead of deleting by the wrong rule.
func ParseEventRetention(v string) ([]RetentionRule, error) {
	if strings.TrimSpace(v) == "" {
		v = DefaultEventRetention
	}
	var rules []RetentionRule
	for _, entry := range strings.Split(v, ",") {
		entry = strings.TrimSpace(entry)
		i := strings.LastIndex(entry, "=")
		if i < 0 {
			return nil, fmt.Errorf("event retention entry %q: want <glob>=<duration>", entry)
		}
		r := RetentionRule{Pattern: strings.TrimSpace(entry[:i])}
		if err := r.validPattern(); err != nil {
			return nil, err
		}
		d, err := time.ParseDuration(strings.TrimSpace(entry[i+1:]))
		if err != nil || d <= 0 {
			return nil, fmt.Errorf("event retention entry %q: want a positive Go duration (e.g. 720h)", entry)
		}
		r.TTL = d
		rules = append(rules, r)
	}
	return rules, nil
}

func (r RetentionRule) validPattern() error {
	if r.Pattern == "" {
		return errors.New("event retention: empty glob")
	}
	if _, err := path.Match(r.Pattern, ""); err != nil {
		return fmt.Errorf("event retention glob %q: %w", r.Pattern, err)
	}
	return nil
}

// globRegex translates a well-formed path.Match glob into an anchored
// regular expression that Postgres (and Go's regexp) match the same way, so
// the sweep can select by pattern in SQL.
func globRegex(glob string) string {
	var b strings.Builder
	lit := func(r rune) {
		if r < 0x80 && !('a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9') {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	rs := []rune(glob)
	b.WriteByte('^')
	for i := 0; i < len(rs); i++ {
		switch rs[i] {
		case '*':
			b.WriteString("[^/]*")
		case '?':
			b.WriteString("[^/]")
		case '\\':
			i++
			lit(rs[i])
		case '[':
			b.WriteByte('[')
			i++
			if rs[i] == '^' {
				b.WriteByte('^')
				i++
			}
			for first := true; first || rs[i] != ']'; first = false {
				if rs[i] == '\\' {
					i++
				}
				lit(rs[i])
				i++
				if rs[i] == '-' {
					b.WriteByte('-')
					i++
					if rs[i] == '\\' {
						i++
					}
					lit(rs[i])
					i++
				}
			}
			b.WriteByte(']')
		default:
			lit(rs[i])
		}
	}
	b.WriteByte('$')
	return b.String()
}

// sweepEventsBatch is the most rows one retention transaction deletes
// (WL-REQ-1895). A var so a test can lower it.
var sweepEventsBatch = 10000

// SweepEvents deletes old events nothing references (WL-REQ-1895). For each
// rule in order it deletes events whose `<source>:<type>` the rule matches
// and no earlier rule matches, whose received_at is older than now minus the
// rule's TTL, that no state_log, artifact_evidence or tasks.informed_by row
// references (WL-REQ-105), and whose id is at or below every subscriber's
// last_acked_offset (none when there are no subscribers). An event about an
// intake task stays too: an idea's dossier is made of them (WL-REQ-1609).
// Each statement is its own transaction of at most sweepEventsBatch rows. It
// returns the rows deleted per pattern, including on error.
func (s *Store) SweepEvents(ctx context.Context, rules []RetentionRule, now time.Time) (map[string]int64, error) {
	deleted := map[string]int64{}
	earlier := []string{} // never nil: ~ ANY(NULL) would exclude every row
	for _, r := range rules {
		if err := r.validPattern(); err != nil {
			return deleted, err
		}
		re := globRegex(r.Pattern)
		for {
			res, err := s.db.ExecContext(ctx,
				`DELETE FROM events WHERE id IN (
				   SELECT e.id FROM events e
				    WHERE e.id <= (SELECT min(last_acked_offset) FROM event_subscribers)
				      AND e.received_at < $1
				      AND (e.source || ':' || e.type) ~ $2
				      AND NOT (e.source || ':' || e.type) ~ ANY($3::text[])
				      AND NOT EXISTS (SELECT 1 FROM state_log l WHERE l.event_id = e.id)
				      AND NOT EXISTS (SELECT 1 FROM artifact_evidence a WHERE a.event_id = e.id)
				      AND NOT EXISTS (SELECT 1 FROM tasks t WHERE t.informed_by = e.id)
				      AND NOT EXISTS (SELECT 1 FROM ideas i WHERE i.task = e.payload ->> 'task')
				    LIMIT $4
				    FOR UPDATE SKIP LOCKED)`,
				now.Add(-r.TTL).UTC(), re, earlier, sweepEventsBatch)
			if err != nil {
				return deleted, fmt.Errorf("sweep events %s: %w", r.Pattern, err)
			}
			n, err := res.RowsAffected()
			if err != nil {
				return deleted, fmt.Errorf("sweep events %s: %w", r.Pattern, err)
			}
			deleted[r.Pattern] += n
			if n < int64(sweepEventsBatch) {
				break
			}
		}
		earlier = append(earlier, re)
	}
	return deleted, nil
}
