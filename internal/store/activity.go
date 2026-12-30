package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// SessionWindow is a span of time in which an agent session's telemetry
// belongs to one task (WL-REQ-1730).
type SessionWindow struct {
	Session string // agent_sessions.external_session_id
	// RowID is the agent_sessions row of the lease that owns the span. Usage
	// hangs off it.
	RowID int64
	Agent string
	Actor string    // the lease's actor
	From  time.Time // inclusive
	To    time.Time // exclusive; zero while the lease is held
}

// Contains reports whether at lies in the window.
func (w SessionWindow) Contains(at time.Time) bool {
	return !at.Before(w.From) && (w.To.IsZero() || at.Before(w.To))
}

// sessionWindowsSQL is a WITH clause whose relation windows divides the time
// of the sessions that the subquery sessions selects. A session can be on
// leases of several tasks at once. A moment covered by more than one goes to
// the lease whose agent session started most recently at or before it, so
// windows never overlap and a record is counted once. Before any of them
// started, the earliest wins. The task page's activity and the usage ledger
// both read it, so they cannot disagree on a record's task.
//
// The query cuts each session's timeline at every claim, start and release,
// then picks one owner per piece.
func sessionWindowsSQL(sessions string) string {
	return `WITH w AS (
		   SELECT a.id, a.external_session_id AS sid, a.agent, a.started_at,
		          l.task_id, l.actor_id, l.acquired_at,
		          COALESCE(l.released_at, 'infinity') AS released_at
		     FROM agent_sessions a
		     JOIN leases l ON l.id = a.lease_id
		    WHERE a.external_session_id IN (` + sessions + `)
		 ), cuts AS (
		   SELECT sid, acquired_at AS at FROM w
		   UNION SELECT sid, released_at FROM w
		   UNION SELECT sid, GREATEST(started_at, acquired_at) FROM w
		 ), pieces AS (
		   SELECT sid, at AS from_at, lead(at) OVER (PARTITION BY sid ORDER BY at) AS to_at FROM cuts
		 ), windows AS (
		   SELECT p.sid, o.id AS row_id, o.agent, o.actor_id, o.task_id, p.from_at, NULLIF(p.to_at, 'infinity') AS to_at
		     FROM pieces p
		    CROSS JOIN LATERAL (
		          SELECT * FROM w
		           WHERE w.sid = p.sid AND w.acquired_at <= p.from_at AND w.released_at >= p.to_at
		           ORDER BY w.started_at <= p.from_at DESC,
		                    CASE WHEN w.started_at <= p.from_at THEN w.started_at END DESC,
		                    w.started_at, w.id DESC
		           LIMIT 1) o
		 )
		 `
}

const sessionWindowColumns = `sid, row_id, agent, actor_id, from_at, to_at`

func scanSessionWindow(r rowScanner) (SessionWindow, error) {
	var w SessionWindow
	var to sql.NullTime
	err := r.Scan(&w.Session, &w.RowID, &w.Agent, &w.Actor, &w.From, &to)
	w.From = w.From.UTC()
	if to.Valid {
		w.To = to.Time.UTC()
	}
	return w, err
}

// TaskSessionWindows returns the spans whose telemetry belongs to taskID: the
// time between claim and release of each of its leases that a session is
// registered on, less what belongs to another task.
func (s *Store) TaskSessionWindows(ctx context.Context, taskID string) ([]SessionWindow, error) {
	what := "list session windows of " + taskID
	rows, err := s.db.QueryContext(ctx,
		sessionWindowsSQL(`SELECT a2.external_session_id
		                     FROM agent_sessions a2
		                     JOIN leases l2 ON l2.id = a2.lease_id
		                    WHERE l2.task_id = $1`)+
			`SELECT `+sessionWindowColumns+` FROM windows WHERE task_id = $1 ORDER BY from_at, sid`, taskID)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return collectRows(rows, what, scanSessionWindow)
}

// SessionWindows returns the spans of each session that belong to a task, of
// any task, keyed by the session's own id. A session on no lease is absent.
func (s *Store) SessionWindows(ctx context.Context, sessionIDs []string) (map[string][]SessionWindow, error) {
	what := fmt.Sprintf("list windows of %d sessions", len(sessionIDs))
	rows, err := s.db.QueryContext(ctx,
		sessionWindowsSQL(`SELECT unnest($1::text[])`)+
			`SELECT `+sessionWindowColumns+` FROM windows ORDER BY sid, from_at`, sessionIDs)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return groupRows(rows, what, func(r rowScanner) (string, SessionWindow, error) {
		w, err := scanSessionWindow(r)
		return w.Session, w, err
	})
}
