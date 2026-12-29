package store

import (
	"database/sql"
	"fmt"
	"sync/atomic"
	"time"
)

// derivedEdgeMetrics counts derived edge writes. The recompute takes a
// transaction, not the Store, so WithMetrics sets this once per process; nil
// records nothing.
var derivedEdgeMetrics atomic.Pointer[storeMetrics]

// wantedDerivedEdges is the CTE wanted(from_task, to_task): every live task
// under rule A paired with every live, open task under rule B, for each
// A buildDependsOn B. A pair also derived the other way round is left out:
// both tasks are governed by both rules and neither can go first.
var wantedDerivedEdges = `WITH pairs AS (
	SELECT DISTINCT t.id AS from_task, u.id AS to_task
	  FROM rule_edges re
	  JOIN task_governed_by gt ON gt.rule_id = re.from_rule
	  JOIN tasks t ON t.id = gt.task_id AND t.deleted_at IS NULL
	  JOIN task_governed_by gu ON gu.rule_id = re.to_rule
	  JOIN tasks u ON u.id = gu.task_id AND u.deleted_at IS NULL
	 WHERE re.type = 'buildDependsOn' AND t.id <> u.id AND NOT ` + taskClosed("u") + `
), wanted AS (
	SELECT from_task, to_task FROM pairs p
	 WHERE NOT EXISTS (SELECT 1 FROM pairs r WHERE r.from_task = p.to_task AND r.to_task = p.from_task)
)`

// RecomputeDerivedDependencies makes the derived buildDependsOn task edges
// match the governing links and buildDependsOn rule edges (WL-REQ-1901,
// derivation 1). Manual and plan edges are never touched, and one of them on
// a wanted pair stands in for the derived row. Each write is logged on both
// tasks under eventID.
//
// The transaction lock makes concurrent recomputes take turns, so the later
// one reads the links the earlier one committed. It is held until commit.
func RecomputeDerivedDependencies(tx *sql.Tx, now time.Time, eventID int64) (added, removed int, err error) {
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext('worklode-derived-dependencies'))`); err != nil {
		return 0, 0, fmt.Errorf("lock derived dependencies: %w", err)
	}
	removed, err = writeDerivedEdges(tx, "remove", eventID, wantedDerivedEdges+`
		DELETE FROM task_edges e
		 WHERE e.source = 'derived' AND e.type = 'buildDependsOn'
		   AND NOT EXISTS (SELECT 1 FROM wanted w WHERE w.from_task = e.from_task AND w.to_task = e.to_task)
		RETURNING e.from_task, e.to_task`)
	if err != nil {
		return 0, 0, err
	}
	added, err = writeDerivedEdges(tx, "add", eventID, wantedDerivedEdges+`
		INSERT INTO task_edges (from_task, to_task, type, source, created_at)
		SELECT from_task, to_task, 'buildDependsOn', 'derived', $1 FROM wanted
		ON CONFLICT (from_task, to_task, type) DO NOTHING
		RETURNING from_task, to_task`, now.UTC())
	if err != nil {
		return 0, 0, err
	}
	derivedEdgeMetrics.Load().derivedDependencies(added, removed)
	return added, removed, nil
}

// writeDerivedEdges runs one derived edge write and logs every row it returns.
func writeDerivedEdges(tx *sql.Tx, op string, eventID int64, query string, args ...any) (int, error) {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return 0, fmt.Errorf("%s derived dependencies: %w", op, err)
	}
	edges, err := collectRows(rows, op+" derived dependencies", func(r rowScanner) (Edge, error) {
		e := Edge{Type: "buildDependsOn", Source: "derived"}
		return e, r.Scan(&e.FromTask, &e.ToTask)
	})
	if err != nil {
		return 0, err
	}
	for _, e := range edges {
		if err := logTaskEdge(tx, op, e, eventID); err != nil {
			return 0, err
		}
	}
	return len(edges), nil
}
