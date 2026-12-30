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
	Agent   string
	Actor   string    // the lease's actor
	From    time.Time // inclusive
	To      time.Time // exclusive; zero while the lease is held
}

// TaskSessionWindows returns the spans whose telemetry belongs to taskID: the
// time between claim and release of each of its leases that a session is
// registered on. A session can be on leases of several tasks at once. A moment
// covered by more than one goes to the task whose agent session started most
// recently at or before it, so windows of different tasks never overlap and a
// record is counted once. Before any of them started, the earliest wins.
//
// The query cuts each session's timeline at every claim, start and release,
// then picks one owner per piece.
func (s *Store) TaskSessionWindows(ctx context.Context, taskID string) ([]SessionWindow, error) {
	rows, err := s.db.QueryContext(ctx,
		`WITH w AS (
		   SELECT a.id, a.external_session_id AS sid, a.agent, a.started_at,
		          l.task_id, l.actor_id, l.acquired_at,
		          COALESCE(l.released_at, 'infinity') AS released_at
		     FROM agent_sessions a
		     JOIN leases l ON l.id = a.lease_id
		    WHERE a.external_session_id IN (
		          SELECT a2.external_session_id
		            FROM agent_sessions a2
		            JOIN leases l2 ON l2.id = a2.lease_id
		           WHERE l2.task_id = $1)
		 ), cuts AS (
		   SELECT sid, acquired_at AS at FROM w
		   UNION SELECT sid, released_at FROM w
		   UNION SELECT sid, GREATEST(started_at, acquired_at) FROM w
		 ), pieces AS (
		   SELECT sid, at AS from_at, lead(at) OVER (PARTITION BY sid ORDER BY at) AS to_at FROM cuts
		 )
		 SELECT p.sid, o.agent, o.actor_id, p.from_at, NULLIF(p.to_at, 'infinity')
		   FROM pieces p
		  CROSS JOIN LATERAL (
		        SELECT * FROM w
		         WHERE w.sid = p.sid AND w.acquired_at <= p.from_at AND w.released_at >= p.to_at
		         ORDER BY w.started_at <= p.from_at DESC,
		                  CASE WHEN w.started_at <= p.from_at THEN w.started_at END DESC,
		                  w.started_at, w.id DESC
		         LIMIT 1) o
		  WHERE o.task_id = $1
		  ORDER BY p.from_at, p.sid`, taskID)
	if err != nil {
		return nil, fmt.Errorf("list session windows of %s: %w", taskID, err)
	}
	defer rows.Close()
	var out []SessionWindow
	for rows.Next() {
		var w SessionWindow
		var to sql.NullTime
		if err := rows.Scan(&w.Session, &w.Agent, &w.Actor, &w.From, &to); err != nil {
			return nil, fmt.Errorf("scan session window: %w", err)
		}
		w.From = w.From.UTC()
		if to.Valid {
			w.To = to.Time.UTC()
		}
		out = append(out, w)
	}
	return out, rows.Err()
}
