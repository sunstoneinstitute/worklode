package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/ns"
)

// Lease grants one actor exclusive claim to a task until it expires or is
// released, bound to the worktree the work happens in. At most one active
// (unreleased) lease exists per task, and per (actor, worktree) — the
// leases_active and leases_active_worktree partial unique indexes enforce
// this in the database. The worktree index is scoped to the actor on purpose
// (migration 0016): a worktree identity is "<hostname>:<path>", so two
// operators sharing a hostname would otherwise collide on their conventional
// layout.
//
// Lease is deliberately not model.Lease: ID and ReleasedAt are database
// bookkeeping this package needs internally (primary-key updates, the
// sweeper) that never cross the wire, so they stay outside the six fields
// model.Lease declares (WL-RULE-1349, "store scan plumbing"). api.toLeaseJSON
// is the one conversion point from this type to model.Lease.
type Lease struct {
	ID         int64
	TaskID     string
	ActorID    string
	Worktree   string
	AcquiredAt time.Time
	RenewedAt  time.Time
	ExpiresAt  time.Time
	ReleasedAt *time.Time
}

// DefaultLeaseTTL is used when Claim or Renew is called with ttl <= 0.
const DefaultLeaseTTL = 2 * time.Hour

// randomExternalID returns a random hex id used as the external id for
// server-generated CLI events (claim/renew/release have no upstream
// delivery id, so we mint one).
func randomExternalID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate event external id: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// leaseColumns is the SELECT list scanLease expects, in order.
const leaseColumns = `id, task_id, actor_id, worktree, acquired_at, renewed_at, expires_at, released_at`

func scanLease(row rowScanner) (*Lease, error) {
	var l Lease
	var renewedAt, releasedAt sql.NullTime
	if err := row.Scan(&l.ID, &l.TaskID, &l.ActorID, &l.Worktree,
		&l.AcquiredAt, &renewedAt, &l.ExpiresAt, &releasedAt); err != nil {
		return nil, err
	}
	l.AcquiredAt = l.AcquiredAt.UTC()
	l.ExpiresAt = l.ExpiresAt.UTC()
	if renewedAt.Valid {
		l.RenewedAt = renewedAt.Time.UTC()
	}
	if releasedAt.Valid {
		t := releasedAt.Time.UTC()
		l.ReleasedAt = &t
	}
	return &l, nil
}

// openLeasesForTasks reads the unreleased lease of each id in ids, keyed by
// task id — the bulk form of ActiveLease, for a reader that already knows
// which tasks it cares about. Unreleased is the whole filter, the same one
// ActiveLease applies: a lease past its expires_at that the sweeper has not
// closed yet still names its holder. leases_active makes the key unique.
func (s *Store) openLeasesForTasks(ctx context.Context, ids []string) (map[string]*Lease, error) {
	out := map[string]*Lease{}
	if len(ids) == 0 {
		return out, nil
	}
	what := fmt.Sprintf("open leases for %d tasks", len(ids))
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+leaseColumns+` FROM leases WHERE released_at IS NULL AND task_id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	leases, err := collectRows(rows, what, byValue(scanLease))
	if err != nil {
		return nil, err
	}
	for i := range leases {
		out[leases[i].TaskID] = &leases[i]
	}
	return out, nil
}

// activeLeaseTx returns the active (unreleased) lease on taskID inside tx,
// or ErrNotFound if there is none.
func activeLeaseTx(tx *sql.Tx, taskID string) (*Lease, error) {
	row := tx.QueryRow(
		`SELECT `+leaseColumns+` FROM leases WHERE task_id = $1 AND released_at IS NULL`, taskID)
	return scanActiveLeaseRow(row, taskID)
}

// activeLeaseTxForShare is activeLeaseTx with a FOR SHARE row lock, for a
// caller about to insert or update a row keyed on the lease that must not be
// left orphaned by a lease closing underneath it. The lease's own foreign
// keys don't serialize this: an insert referencing lease_id takes FOR KEY
// SHARE (via the FK), but closing a lease only writes released_at, which
// lives in a partial index rather than a key column, so the closing UPDATE
// takes FOR NO KEY UPDATE — a mode that does not conflict with FOR KEY SHARE.
// Taking FOR SHARE here explicitly closes that gap: it blocks a concurrent
// close until this transaction commits, and if the close wins the race
// first, the WHERE released_at IS NULL predicate is re-checked on wakeup and
// correctly returns no rows.
func activeLeaseTxForShare(tx *sql.Tx, taskID string) (*Lease, error) {
	row := tx.QueryRow(
		`SELECT `+leaseColumns+` FROM leases WHERE task_id = $1 AND released_at IS NULL FOR SHARE`, taskID)
	return scanActiveLeaseRow(row, taskID)
}

// hasActiveLease reports whether taskID currently has an active (unreleased)
// lease. It is the boolean-only counterpart to activeLeaseTx, for callers
// that only need to gate on presence; a caller that also needs the holder
// should follow up with activeLeaseTx once presence is confirmed.
func hasActiveLease(tx *sql.Tx, taskID string) (bool, error) {
	var id int64
	err := tx.QueryRow(
		`SELECT id FROM leases WHERE task_id = $1 AND released_at IS NULL`, taskID).Scan(&id)
	if err == nil {
		return true, nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return false, fmt.Errorf("check active lease on %s: %w", taskID, err)
}

func scanActiveLeaseRow(row rowScanner, taskID string) (*Lease, error) {
	l, err := scanLease(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("no active lease on task %s: %w", taskID, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get active lease on %s: %w", taskID, err)
	}
	return l, nil
}

// Claim atomically leases taskID to actorID (bound to worktree) and moves the
// task from ready to in_progress, all inside one recorded "cli" event. Errors:
//
//   - ErrLeased: the task already has an active lease, or actorID already
//     holds an active lease on another task from this worktree (the
//     leases_active and leases_active_worktree unique indexes are the
//     backstop for races).
//   - ErrBlocked: the task has an unsatisfied dependency edge (WL-REQ-1901), or a plan
//     ordered before the task's plan is unfinished (WL-REQ-172).
//   - ErrBadTransition: the task has children, is a decision (WL-REQ-97 as
//     amended — use `lode task assign` instead), or is not in state ready
//     (draft, merged, ...).
//   - ErrNotFound: the task or actor does not exist, or the task is deleted.
//
// ttl <= 0 means DefaultLeaseTTL.
func (s *Store) Claim(ctx context.Context, taskID, actorID, worktree string, ttl time.Duration) (*Lease, error) {
	if ttl <= 0 {
		ttl = DefaultLeaseTTL
	}
	extID, err := randomExternalID()
	if err != nil {
		return nil, err
	}
	payload, err := EventPayload(map[string]any{
		"task": taskID, "actor": actorID, "worktree": worktree,
	})
	if err != nil {
		return nil, err
	}

	var lease *Lease
	_, _, err = s.RecordEvent(ctx, "cli", extID, "lease.claimed", payload,
		func(tx *sql.Tx, eventID int64) error {
			var err error
			lease, err = claimTx(tx, s.nowFn().UTC().Truncate(time.Second), taskID, "ready", actorID, worktree, ttl, eventID)
			return err
		})
	s.metrics.claim("claim", claimOutcome(err))
	if err != nil {
		return nil, err
	}
	return lease, nil
}

// claimTx is Claim's transactional body, shared with an unattended run, which
// claims as one step of paying for its first agent. from is the state the task
// must be in: "ready", or "in_review" for a run that goes on with its pull
// request. That task stays in review: the pull request is open all the while,
// and when the lease ends it waits for a person again.
func claimTx(tx *sql.Tx, now time.Time, taskID, from, actorID, worktree string, ttl time.Duration, eventID int64) (*Lease, error) {
	// Lock the task row first so concurrent claims serialize here.
	// A tombstoned task is outside the claimable universe (WL-REQ-117),
	// so it reads as ErrNotFound rather than as some other refusal.
	var state, kind string
	if err := tx.QueryRow(
		`SELECT state, kind FROM tasks WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, taskID,
	).Scan(&state, &kind); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("task %s: %w", taskID, ErrNotFound)
		}
		return nil, fmt.Errorf("lock task %s: %w", taskID, err)
	}
	// A container has nothing to check out; decomposition work that
	// needs a worktree is a child task (WL-REQ-97). ready ->
	// in_progress is legal for a parent — it is the roll-up trigger —
	// so the ready-set exclusion alone would still let a direct claim
	// through (WL-REQ-88).
	container, err := hasChildren(tx, taskID)
	if err != nil {
		return nil, err
	}
	if container {
		return nil, fmt.Errorf("task %s has children and cannot be claimed: %w", taskID, ErrBadTransition)
	}
	policy, err := taskKindPolicy(kind)
	if err != nil {
		return nil, err
	}
	if !policy.Claimable {
		hint := ""
		switch kind {
		case ns.TaskKindDecision:
			hint = "; use 'lode task assign' instead"
		case ns.TaskKindRally:
			hint = "; claim one of its members instead"
		}
		return nil, fmt.Errorf("task %s is a %s and cannot be claimed%s: %w", taskID, kind, hint, ErrBadTransition)
	}

	if err := requireActor(tx, actorID); err != nil {
		return nil, err
	}

	leased, err := hasActiveLease(tx, taskID)
	if err != nil {
		return nil, err
	}
	if leased {
		return nil, fmt.Errorf("task %s: %w", taskID, ErrLeased)
	}

	blocked, err := IsBlocked(tx, taskID)
	if err != nil {
		return nil, err
	}
	if blocked {
		return nil, fmt.Errorf("task %s: %w", taskID, ErrBlocked)
	}

	// Task not in from → ErrBadTransition. state came from the
	// FOR UPDATE read above, so the transition needs no re-read.
	if from != "in_review" {
		if err := transitionKnown(tx, now, taskID, state, from, "in_progress", eventID); err != nil {
			return nil, err
		}
	} else if state != from {
		return nil, fmt.Errorf("task %s is %s, not in review: %w", taskID, state, ErrBadTransition)
	}

	expires := now.Add(ttl)
	var id int64
	if err := tx.QueryRow(
		`INSERT INTO leases (task_id, actor_id, worktree, acquired_at, renewed_at, expires_at)
		 VALUES ($1, $2, $3, $4, $5, $6)
		 RETURNING id`,
		taskID, actorID, worktree, now, now, expires,
	).Scan(&id); err != nil {
		// Either active-lease index (task or worktree) losing a race
		// means the claim is refused the same way; the message says
		// which backstop fired so the caller knows what to release.
		if isUniqueViolationOn(err, "leases_active_worktree") {
			return nil, fmt.Errorf("%s already holds an active lease on worktree %s: %w", actorID, worktree, ErrLeased)
		}
		if isUniqueViolation(err) {
			return nil, fmt.Errorf("task %s: %w", taskID, ErrLeased)
		}
		return nil, fmt.Errorf("insert lease on %s: %w", taskID, err)
	}
	return &Lease{
		ID:         id,
		TaskID:     taskID,
		ActorID:    actorID,
		Worktree:   worktree,
		AcquiredAt: now,
		RenewedAt:  now,
		ExpiresAt:  expires,
	}, nil
}

// Renew extends the active lease on taskID held by actorID: renewed_at is
// set to now and expires_at to now+ttl (ttl <= 0 means DefaultLeaseTTL).
//
// If there is no active lease held by actorID — either no lease at all, or
// the task is leased by a different actor — Renew returns ErrNotFound. The
// two cases are deliberately indistinguishable so a renewal attempt does not
// leak who holds the task; use ActiveLease to inspect the holder. An expired
// lease that the sweeper has not yet closed can still be renewed.
//
// The lease of an unattended run's open attempt is returned as it is: the
// runner's heartbeat renews it, by lease id, because every run claims as the
// same actor.
func (s *Store) Renew(ctx context.Context, taskID, actorID string, ttl time.Duration) (*Lease, error) {
	if ttl <= 0 {
		ttl = DefaultLeaseTTL
	}
	extID, err := randomExternalID()
	if err != nil {
		return nil, err
	}

	payload, err := EventPayload(map[string]any{"task": taskID, "actor": actorID})
	if err != nil {
		return nil, err
	}

	var lease *Lease
	_, _, err = s.RecordEvent(ctx, "cli", extID, "lease.renewed", payload,
		func(tx *sql.Tx, eventID int64) error {
			l, err := activeLeaseTx(tx, taskID)
			if err != nil {
				return err
			}
			if l.ActorID != actorID {
				return fmt.Errorf("no active lease on task %s held by %s: %w", taskID, actorID, ErrNotFound)
			}
			lease = l
			if held, err := runHoldsLease(tx, l.ID); err != nil {
				return err
			} else if held {
				return errRunUnchanged
			}
			now := s.nowFn().UTC().Truncate(time.Second)
			expires := now.Add(ttl)
			if _, err := tx.Exec(
				`UPDATE leases SET renewed_at = $1, expires_at = $2 WHERE id = $3`,
				now, expires, l.ID,
			); err != nil {
				return fmt.Errorf("renew lease %d: %w", l.ID, err)
			}
			// The lease grew, so its task's scoped tokens grow with it
			// (WL-REQ-48, WL-306) — extended, never shortened, so a token
			// minted with a longer deliberate expiry keeps it.
			if _, err := tx.Exec(
				`UPDATE tokens SET expires_at = $1
				  WHERE task_id = $2 AND revoked_at IS NULL
				    AND expires_at IS NOT NULL AND expires_at < $1`,
				expires, taskID,
			); err != nil {
				return fmt.Errorf("extend task tokens for %s: %w", taskID, err)
			}
			l.RenewedAt = now
			l.ExpiresAt = expires
			return nil
		})
	if errors.Is(err, errRunUnchanged) {
		err = nil
	}
	s.metrics.renew(outcome(err))
	if err != nil {
		return nil, err
	}
	return lease, nil
}

// Release closes the active lease on taskID held by actorID (released_at =
// now) and, if the task is still in_progress, moves it back to ready. If the
// task has already moved on (e.g. to in_review), only the lease is closed —
// task state is left alone. A non-holder gets ErrNotFound, same policy as
// Renew. The lease of an unattended run's open attempt is ErrForbidden: only
// the run ends it.
func (s *Store) Release(ctx context.Context, taskID, actorID string) error {
	extID, err := randomExternalID()
	if err != nil {
		return err
	}

	payload, err := EventPayload(map[string]any{"task": taskID, "actor": actorID})
	if err != nil {
		return err
	}

	_, _, err = s.RecordEvent(ctx, "cli", extID, "lease.released", payload,
		func(tx *sql.Tx, eventID int64) error {
			return releaseLeaseTx(tx, s.nowFn().UTC().Truncate(time.Second), taskID, actorID, eventID)
		})
	s.metrics.release(outcome(err))
	return err
}

// releaseLeaseTx is Release's transactional body: the holder check, the lease
// close, and closeLease's back-to-ready transition. It is a function of its
// own so a caller that releases as one step of a larger transaction —
// EscalateTask (WL-REQ-171) — reuses the ownership policy rather than restating
// it. A non-holder gets ErrNotFound, same as Release.
func releaseLeaseTx(tx *sql.Tx, now time.Time, taskID, actorID string, eventID int64) error {
	l, err := activeLeaseTx(tx, taskID)
	if err != nil {
		return err
	}
	if l.ActorID != actorID {
		return fmt.Errorf("no active lease on task %s held by %s: %w", taskID, actorID, ErrNotFound)
	}
	if held, err := runHoldsLease(tx, l.ID); err != nil {
		return err
	} else if held {
		return fmt.Errorf("an unattended run holds task %s and releases it itself: %w", taskID, ErrForbidden)
	}
	return closeLease(tx, now, l.ID, taskID, true, eventID)
}

// RebindLeaseWorktree moves the active lease on taskID held by actorID to a
// new worktree (e.g. the agent re-checked-out the task in a different
// directory). Only the worktree changes; the lease's expiry is untouched.
//
// The lease of an unattended run's open attempt is returned as it is. All runs
// claim as one actor, so a worktree name an agent could choose would stand in
// the way of the run's next claim.
//
// A non-holder — no active lease at all, or one held by a different actor —
// gets ErrNotFound, the same probe-resistant policy as Renew and Release: the
// two cases are deliberately indistinguishable so a rebind attempt does not
// leak who holds the task. If actorID already holds another active lease on
// the target worktree, the leases_active_worktree unique index fires and
// RebindLeaseWorktree returns ErrLeased. Recorded as a "lease.rebound" cli event. On success it
// returns the updated lease (with the new worktree) so the caller confirms the
// rebind without a separate read that could race a release/expiry.
func (s *Store) RebindLeaseWorktree(ctx context.Context, taskID, actorID, worktree string) (*Lease, error) {
	extID, err := randomExternalID()
	if err != nil {
		return nil, err
	}

	payload, err := EventPayload(map[string]any{
		"task": taskID, "actor": actorID, "worktree": worktree,
	})
	if err != nil {
		return nil, err
	}

	var lease *Lease
	_, _, err = s.RecordEvent(ctx, "cli", extID, "lease.rebound", payload,
		func(tx *sql.Tx, eventID int64) error {
			l, err := activeLeaseTx(tx, taskID)
			if err != nil {
				return err
			}
			if l.ActorID != actorID {
				return fmt.Errorf("no active lease on task %s held by %s: %w", taskID, actorID, ErrNotFound)
			}
			lease = l
			if held, err := runHoldsLease(tx, l.ID); err != nil {
				return err
			} else if held {
				return errRunUnchanged
			}
			if _, err := tx.Exec(
				`UPDATE leases SET worktree = $1 WHERE id = $2`,
				worktree, l.ID,
			); err != nil {
				if isUniqueViolationOn(err, "leases_active_worktree") {
					return fmt.Errorf("%s already holds an active lease on worktree %s: %w", actorID, worktree, ErrLeased)
				}
				return fmt.Errorf("rebind lease %d worktree: %w", l.ID, err)
			}
			l.Worktree = worktree
			return nil
		})
	if err != nil && !errors.Is(err, errRunUnchanged) {
		return nil, err
	}
	return lease, nil
}

// closeLease sets released_at on the lease and, when the task is still
// in_progress, transitions it back to ready. Shared by Release and
// ExpireLeases. A lease that somebody else has closed meanwhile is
// ErrNotFound. byHolder is whether its holder ends it.
//
// Whoever changes a lease locks the task, then the lease, then its sessions
// and tokens. Two changes in different orders could each wait for the other.
func closeLease(tx *sql.Tx, now time.Time, leaseID int64, taskID string, byHolder bool, eventID int64) error {
	var state string
	if err := tx.QueryRow(`SELECT state FROM tasks WHERE id = $1 FOR UPDATE`, taskID).Scan(&state); err != nil {
		return fmt.Errorf("lock task %s: %w", taskID, err)
	}
	if err := endLease(tx, now, byHolder, `id = $3`, leaseID); errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("lease %d on task %s has ended: %w", leaseID, taskID, ErrNotFound)
	} else if err != nil {
		return fmt.Errorf("close lease %d: %w", leaseID, err)
	}
	// The lease is ending, so the task's scoped tokens end with it
	// (WL-REQ-48, WL-306) — release, expiry sweep, and delete-parking alike.
	if err := revokeTaskTokens(tx, now, taskID); err != nil {
		return err
	}
	if state == "in_progress" {
		return transitionKnown(tx, now, taskID, state, "in_progress", "ready", eventID)
	}
	return nil
}

// CloseActiveLease sets released_at on the active lease on taskID, no matter
// who holds it, inside the given transaction. A task with no active lease is
// a no-op. Unlike closeLease it never touches task state — callers (done,
// abandon) set the task's state themselves in the same transaction, before
// this, which also locks the task first (see closeLease). Delivery
// is not a caller: a merge or deploy leaves the lease alone. Its holder may not
// know, so the lease does not count as released by them.
func CloseActiveLease(tx *sql.Tx, now time.Time, taskID string) error {
	if err := endLease(tx, now, false, `task_id = $3`, taskID); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("close active lease on %s: %w", taskID, err)
	}
	// done/abandon end the lease here, so the task's scoped tokens end too
	// (WL-REQ-48, WL-306) — revoked even when no lease was active, because a
	// finished task must not keep a live credential either way.
	return revokeTaskTokens(tx, now, taskID)
}

// endLease ends the active lease that where selects by arg, and its open agent
// sessions. It returns sql.ErrNoRows when there is none.
func endLease(tx *sql.Tx, now time.Time, byHolder bool, where string, arg any) error {
	var id int64
	if err := tx.QueryRow(
		`UPDATE leases SET released_at = $1, released_by_holder = $2 WHERE released_at IS NULL AND `+where+` RETURNING id`,
		now.UTC(), byHolder, arg,
	).Scan(&id); err != nil {
		return err
	}
	return endOpenAgentSessionsOnLease(tx, now, id)
}

// ActiveLease returns the active (unreleased) lease on taskID, or
// ErrNotFound if there is none.
func (s *Store) ActiveLease(ctx context.Context, taskID string) (*Lease, error) {
	return scanActiveLeaseRow(s.db.QueryRowContext(ctx,
		`SELECT `+leaseColumns+` FROM leases WHERE task_id = $1 AND released_at IS NULL`, taskID), taskID)
}

// ExpireLeases closes every active lease whose expires_at is before now and
// moves each affected task back from in_progress to ready (a task that has
// already left in_progress keeps its state; the lease is still closed).
// A "worklode-sweeper" advisory lock lets only one replica sweep at a time;
// a caller that loses the lock returns (0, nil) immediately. The lock is an
// optimization only — every expiry is its own "system" event with external
// id "lease-expired-<leaseID>", so concurrent or re-run sweeps never
// double-apply. Returns the number of leases newly expired. Callers pass
// now explicitly (the serve loop passes s.nowFn()) so sweeps are testable
// and comparisons are consistent within one run.
//
// The lease of an unattended run's open attempt is not swept here: its agent
// may still be spending, so SweepRuns ends the attempt, its money and its
// lease together.
func (s *Store) ExpireLeases(ctx context.Context, now time.Time) (int, error) {
	// Hold a session-scoped advisory lock on a pinned connection for the
	// whole sweep. A transaction-scoped pg_try_advisory_xact_lock cannot
	// work here: the per-lease work below runs in separate RecordEvent
	// transactions on other pooled connections, so the lock must outlive
	// any single transaction.
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return 0, fmt.Errorf("get sweeper connection: %w", err)
	}
	defer conn.Close()
	var locked bool
	if err := conn.QueryRowContext(ctx,
		`SELECT pg_try_advisory_lock(hashtext('worklode-sweeper'))`,
	).Scan(&locked); err != nil {
		return 0, fmt.Errorf("try sweeper advisory lock: %w", err)
	}
	if !locked {
		// Another replica is sweeping.
		return 0, nil
	}
	// Unlock with an uncancelable context: the session lock must be
	// released even when ctx is canceled, or it would leak with the
	// connection back into the pool. If the unlock itself fails the
	// connection is broken and Postgres drops the lock with the session.
	defer conn.ExecContext(context.WithoutCancel(ctx),
		`SELECT pg_advisory_unlock(hashtext('worklode-sweeper'))`)

	count := 0
	defer func() { s.metrics.expire(count) }()

	rows, err := s.db.QueryContext(ctx,
		`SELECT id, task_id FROM leases l WHERE released_at IS NULL AND expires_at < $1
		    AND NOT `+heldByRun+` ORDER BY id`,
		now.UTC())
	if err != nil {
		return 0, fmt.Errorf("find expired leases: %w", err)
	}
	type expired struct {
		leaseID int64
		taskID  string
	}
	var candidates []expired
	for rows.Next() {
		var e expired
		if err := rows.Scan(&e.leaseID, &e.taskID); err != nil {
			rows.Close()
			return 0, fmt.Errorf("scan expired lease: %w", err)
		}
		candidates = append(candidates, e)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, fmt.Errorf("find expired leases: %w", err)
	}
	rows.Close()

	for _, e := range candidates {
		extID := fmt.Sprintf("lease-expired-%d", e.leaseID)
		payload, err := EventPayload(map[string]any{"task": e.taskID, "lease": e.leaseID})
		if err != nil {
			return count, err
		}
		_, inserted, err := s.RecordEvent(ctx, "system", extID, "lease.expired", payload,
			func(tx *sql.Tx, eventID int64) error {
				// A release may have won the race.
				if err := closeLease(tx, now, e.leaseID, e.taskID, false, eventID); !errors.Is(err, ErrNotFound) {
					return err
				}
				return nil
			})
		if err != nil {
			return count, err
		}
		if inserted {
			count++
		}
	}
	return count, nil
}
