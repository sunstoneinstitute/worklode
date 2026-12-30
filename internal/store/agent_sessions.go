package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// validAgent mirrors the agent_sessions.agent CHECK constraint in Go so
// callers get ErrInvalidInput instead of a raw constraint violation. The
// vocabulary itself is model.KnownAgents — clients need it too, to fold an
// unfamiliar harness id onto "other" before it reaches this check.
func validAgent(agent string) bool { return model.AgentKnown(agent) }

// currencyRE mirrors the cost_currency CHECK constraint (ISO 4217).
var currencyRE = regexp.MustCompile(`^[A-Z]{3}$`)

// defaultCurrency is recorded on usage no price covers.
const defaultCurrency = "USD"

const agentSessionColumns = `lease_id, agent, agent_version, external_session_id,
	started_at, last_seen_at, ended_at, input_tokens, output_tokens,
	cost_amount, cost_currency`

// agentSessionColumnsS is agentSessionColumns qualified for a join that also
// selects from leases and tasks, where bare lease_id would be ambiguous.
// Spelled out rather than derived from the string above: a query's column
// list is the one place a clever transform buys nothing and costs the reader
// the ability to check it against the scan.
const agentSessionColumnsS = `s.lease_id, s.agent, s.agent_version, s.external_session_id,
	s.started_at, s.last_seen_at, s.ended_at, s.input_tokens, s.output_tokens,
	s.cost_amount, s.cost_currency`

func scanAgentSession(row rowScanner) (*model.AgentSession, error) {
	return scanAgentSessionWith(row)
}

// scanAgentSessionWith is scanAgentSession for a SELECT that appends columns
// after agentSessionColumns — extra receives one pointer per trailing column,
// in order. Sharing the scan is what keeps a joined query from re-deriving
// the null handling for cost, tokens and ended_at.
func scanAgentSessionWith(row rowScanner, extra ...any) (*model.AgentSession, error) {
	var a model.AgentSession
	var version, costAmount sql.NullString
	var endedAt sql.NullTime
	var inTok, outTok sql.NullInt64
	dest := []any{&a.LeaseID, &a.Agent, &version, &a.SessionID,
		&a.StartedAt, &a.LastSeenAt, &endedAt, &inTok, &outTok,
		&costAmount, &a.CostCurrency}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		return nil, err
	}
	a.AgentVersion = version.String
	a.StartedAt = a.StartedAt.UTC()
	a.LastSeenAt = a.LastSeenAt.UTC()
	if endedAt.Valid {
		t := endedAt.Time.UTC()
		a.EndedAt = &t
	}
	if inTok.Valid {
		a.InputTokens = &inTok.Int64
	}
	if outTok.Valid {
		a.OutputTokens = &outTok.Int64
	}
	if costAmount.Valid {
		a.CostAmount = &costAmount.String
	}
	return &a, nil
}

// heldLease returns the active lease on taskID, erroring with ErrNotFound
// unless actorID holds it. A non-holder and an absent lease are deliberately
// indistinguishable, the same probe-resistant policy as Renew and Release.
func (s *Store) heldLease(ctx context.Context, taskID, actorID string) (*Lease, error) {
	l, err := s.ActiveLease(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if l.ActorID != actorID {
		return nil, fmt.Errorf("no active lease on task %s held by %s: %w", taskID, actorID, ErrNotFound)
	}
	return l, nil
}

// TouchAgentSession records that agent/sessionID is working taskID, and is
// both "start" and "heartbeat": the first call inserts the row inside a
// recorded "agent_session.started" event, every call bumps last_seen_at.
//
// The event's external id is deterministic, so repeat calls take RecordEvent's
// already-recorded path and emit no further events, and apply is not called —
// so the in-transaction lease re-check below only ever runs on the inserting
// call. Every later heartbeat is authorized solely by the non-transactional
// heldLease check above.
//
// heldLease is read outside any transaction, so it cannot rule out a lease
// close landing between that read and the write that follows — on the
// inserting call, or on a heartbeat that reopens a closed row (ended_at set
// by EndAgentSession, cleared here because the caller working the lease
// again is still that same session). Both writes guard against this the same
// way: activeLeaseTxForShare and bumpAgentSessionLastSeen each take a
// FOR SHARE lock on the lease before writing, so a concurrent close either
// blocks until this call commits, or wins the race and makes the re-check
// fail.
//
// Errors: ErrInvalidInput for an unknown agent or empty session id,
// ErrNotFound when actorID does not hold an active lease on taskID.
func (s *Store) TouchAgentSession(ctx context.Context, taskID, actorID, agent, agentVersion, sessionID string) (*model.AgentSession, error) {
	if !validAgent(agent) {
		return nil, fmt.Errorf("unknown agent %q: %w", agent, ErrInvalidInput)
	}
	if sessionID == "" {
		return nil, fmt.Errorf("session id is required: %w", ErrInvalidInput)
	}

	lease, err := s.heldLease(ctx, taskID, actorID)
	if err != nil {
		return nil, err
	}
	now := s.nowFn().UTC().Truncate(time.Second)
	extID := fmt.Sprintf("agent-session-%d-%s-%s", lease.ID, agent, sessionID)
	payload, err := EventPayload(map[string]any{
		"task": taskID, "actor": actorID, "agent": agent, "session": sessionID,
	})
	if err != nil {
		return nil, err
	}

	_, inserted, err := s.RecordEvent(ctx, "cli", extID, "agent_session.started", payload,
		func(tx *sql.Tx, eventID int64) error {
			// Re-check inside the tx, with a FOR SHARE lock: the lease may have
			// been released (or released and re-claimed) since heldLease read
			// it, which would either orphan this insert against a closed lease
			// or make extID refer to a different lease than the one being
			// written. This guard only runs here, on the inserting call — see
			// the doc comment above.
			cur, err := activeLeaseTxForShare(tx, taskID)
			if err != nil {
				return err
			}
			if cur.ID != lease.ID || cur.ActorID != actorID {
				return fmt.Errorf("no active lease on task %s held by %s: %w", taskID, actorID, ErrNotFound)
			}
			if _, err := tx.Exec(
				`INSERT INTO agent_sessions
				   (lease_id, agent, agent_version, external_session_id, started_at, last_seen_at)
				 VALUES ($1, $2, $3, $4, $5, $5)
				 ON CONFLICT (lease_id, agent, external_session_id) DO NOTHING`,
				lease.ID, agent, nullText(agentVersion), sessionID, now,
			); err != nil {
				return fmt.Errorf("insert agent session on lease %d: %w", lease.ID, err)
			}
			return nil
		})
	if err != nil {
		return nil, err
	}

	// The inserting call already wrote last_seen_at = now; only a heartbeat
	// on an existing row needs the bump.
	if !inserted {
		if err := s.bumpAgentSessionLastSeen(ctx, lease.ID, agent, sessionID, now); err != nil {
			return nil, err
		}
	}

	return s.AgentSession(ctx, lease.ID, agent, sessionID)
}

// bumpAgentSessionLastSeen advances last_seen_at (and clears ended_at, so a
// heartbeat reopens a closed session). The guard against racing a lease close
// is the FOR SHARE read: it blocks until any concurrent closeLease or
// CloseActiveLease commits, then sees released_at set and skips the UPDATE,
// so a session that close just ended stays ended.
func (s *Store) bumpAgentSessionLastSeen(ctx context.Context, leaseID int64, agent, sessionID string, now time.Time) error {
	return s.Tx(ctx, func(tx *sql.Tx) error {
		var one int
		err := tx.QueryRow(
			`SELECT 1 FROM leases WHERE id = $1 AND released_at IS NULL FOR SHARE`, leaseID,
		).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			// Lease closed (or gone) between heldLease and here: the close
			// already ended this session. Nothing to bump.
			return nil
		}
		if err != nil {
			return fmt.Errorf("lock lease %d for heartbeat: %w", leaseID, err)
		}
		if _, err := tx.Exec(
			`UPDATE agent_sessions SET last_seen_at = $1, ended_at = NULL
			  WHERE lease_id = $2 AND agent = $3 AND external_session_id = $4`,
			now, leaseID, agent, sessionID,
		); err != nil {
			return fmt.Errorf("bump agent session last_seen_at: %w", err)
		}
		return nil
	})
}

// EndAgentSession closes the open session agent/sessionID on taskID's active
// lease, stamping ended_at. Only the lease holder may end a session
// (ErrNotFound otherwise); an unknown or already-closed session is
// ErrNotFound. It carries no usage: that is read from ClickHouse (WL-REQ-279).
//
// Because a session can be closed, reopened by a later heartbeat, and closed
// again, the ended event's external id is minted fresh per call (like
// Claim/Renew/Release), not derived from the session's natural key.
// Idempotency instead comes from the UPDATE's own "AND ended_at IS NULL":
// a repeat close matches zero rows, apply returns ErrNotFound, and the
// whole transaction — including the event insert — rolls back, so a repeat
// close never leaves a duplicate agent_session.ended event.
func (s *Store) EndAgentSession(ctx context.Context, taskID, actorID, agent, sessionID string) error {
	if !validAgent(agent) {
		return fmt.Errorf("unknown agent %q: %w", agent, ErrInvalidInput)
	}
	if sessionID == "" {
		return fmt.Errorf("session id is required: %w", ErrInvalidInput)
	}

	lease, err := s.heldLease(ctx, taskID, actorID)
	if err != nil {
		return err
	}
	now := s.nowFn().UTC().Truncate(time.Second)
	extID, err := randomExternalID()
	if err != nil {
		return err
	}

	payload, err := EventPayload(map[string]any{
		"task": taskID, "actor": actorID, "agent": agent, "session": sessionID,
	})
	if err != nil {
		return err
	}

	_, _, err = s.RecordEvent(ctx, "cli", extID, "agent_session.ended", payload,
		func(tx *sql.Tx, eventID int64) error {
			res, err := tx.Exec(
				`UPDATE agent_sessions SET ended_at = $1
				  WHERE lease_id = $2 AND agent = $3 AND external_session_id = $4
				    AND ended_at IS NULL`,
				now, lease.ID, agent, sessionID)
			if err != nil {
				return fmt.Errorf("end agent session %s/%s: %w", agent, sessionID, err)
			}
			return requireOneAffected(res, "end agent session",
				fmt.Errorf("no open agent session %s/%s on task %s: %w", agent, sessionID, taskID, ErrNotFound))
		})
	return err
}

// endOpenAgentSessionsOnLease stamps ended_at on every still-open session for
// leaseID. Called whenever a lease closes: a released, swept, or completed
// task must never leave a session that reads as live.
func endOpenAgentSessionsOnLease(tx *sql.Tx, now time.Time, leaseID int64) error {
	if _, err := tx.Exec(
		`UPDATE agent_sessions SET ended_at = $1 WHERE lease_id = $2 AND ended_at IS NULL`,
		now.UTC(), leaseID,
	); err != nil {
		return fmt.Errorf("end open agent sessions on lease %d: %w", leaseID, err)
	}
	return nil
}

// AgentSessionsForLease returns every session recorded against leaseID,
// oldest-started-first, or an empty slice for a lease with none.
func (s *Store) AgentSessionsForLease(ctx context.Context, leaseID int64) ([]model.AgentSession, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+agentSessionColumns+` FROM agent_sessions
		  WHERE lease_id = $1 ORDER BY started_at`,
		leaseID)
	if err != nil {
		return nil, fmt.Errorf("list agent sessions for lease %d: %w", leaseID, err)
	}
	sessions, err := collectRows(rows, fmt.Sprintf("list agent sessions for lease %d", leaseID), byValue(scanAgentSession))
	if err != nil {
		return nil, err
	}
	return nonNil(sessions), nil
}

// AgentSession returns one session row by its natural key, or ErrNotFound.
// A session is one coding-agent session's work on one lease: a lease outlives
// many sessions (restarts, /clear, next-day resumption), and a session can
// span several leases when it moves between worktrees, so the key is
// (lease_id, agent, external_session_id), not the lease alone. Only the usage
// ledger handles the row's surrogate id (SessionWindow), which is why this
// returns model.AgentSession unadorned.
func (s *Store) AgentSession(ctx context.Context, leaseID int64, agent, sessionID string) (*model.AgentSession, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+agentSessionColumns+` FROM agent_sessions
		  WHERE lease_id = $1 AND agent = $2 AND external_session_id = $3`,
		leaseID, agent, sessionID)
	a, err := scanAgentSession(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("agent session %s/%s on lease %d: %w", agent, sessionID, leaseID, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get agent session %s/%s: %w", agent, sessionID, err)
	}
	return a, nil
}

// ProjectAgentSession is one open agent session together with the task its
// lease is on. The task fields are what make a session legible on a project
// page — a bare session names only a lease id, which no reader can place.
//
// Scan plumbing, so package-local (WL-RULE-1349): internal/api maps it to
// model.CockpitAgentSession, which is what crosses the wire.
type ProjectAgentSession struct {
	model.AgentSession
	TaskID    string
	TaskTitle string
	ActorID   string
}

// OpenAgentSessionsForProject returns every still-running agent session on a
// task in projectID, most-recently-seen first.
//
// "Open" is ended_at IS NULL on a lease that is itself unreleased. Both
// conditions are needed: releasing a lease stamps its open sessions
// (endOpenAgentSessionsOnLease), but a session on a lease that was expired
// out from under it can still be sitting unstamped, and reporting one of
// those as running would be a lie on a page whose whole job is to say what is
// running now.
func (s *Store) OpenAgentSessionsForProject(ctx context.Context, projectID string) ([]ProjectAgentSession, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+agentSessionColumnsS+`, t.id, t.title, l.actor_id
		   FROM agent_sessions s
		   JOIN leases l ON l.id = s.lease_id
		   JOIN tasks  t ON t.id = l.task_id
		  WHERE t.project_id = $1
		    AND s.ended_at IS NULL
		    AND l.released_at IS NULL
		  ORDER BY s.last_seen_at DESC, t.id`,
		projectID)
	if err != nil {
		return nil, fmt.Errorf("list open agent sessions for project %s: %w", projectID, err)
	}
	what := fmt.Sprintf("list open agent sessions for project %s", projectID)
	sessions, err := collectRows(rows, what, byValue(scanProjectAgentSession))
	if err != nil {
		return nil, err
	}
	return nonNil(sessions), nil
}

func scanProjectAgentSession(row rowScanner) (*ProjectAgentSession, error) {
	var p ProjectAgentSession
	a, err := scanAgentSessionWith(row, &p.TaskID, &p.TaskTitle, &p.ActorID)
	if err != nil {
		return nil, err
	}
	p.AgentSession = *a
	return &p, nil
}
