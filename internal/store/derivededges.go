package store

import (
	"database/sql"
	"fmt"
	"slices"
	"sync/atomic"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/ns"
)

// derivedEdgeMetrics counts derived edge writes. The recompute takes a
// transaction, not the Store, so WithMetrics sets this once per process; nil
// records nothing.
var derivedEdgeMetrics atomic.Pointer[storeMetrics]

// derivedCandidates pairs every live, open task under rule A with every live,
// open task under rule B, for each A buildDependsOn B. It leaves out a pair
// with a rally at either end, whose dependency edges are its members, and a
// parent with its direct child, because the parent already waits for it.
var derivedCandidates = `SELECT DISTINCT t.id, u.id
	  FROM rule_edges re
	  JOIN task_governed_by gt ON gt.rule_id = re.from_rule
	  JOIN tasks t ON t.id = gt.task_id AND t.deleted_at IS NULL
	  JOIN task_governed_by gu ON gu.rule_id = re.to_rule
	  JOIN tasks u ON u.id = gu.task_id AND u.deleted_at IS NULL
	 WHERE re.type = 'buildDependsOn' AND t.id <> u.id
	   AND '` + ns.TaskKindRally + `' NOT IN (t.kind, u.kind)
	   AND NOT ` + taskClosed("t") + ` AND NOT ` + taskClosed("u") + `
	   AND NOT EXISTS (SELECT 1 FROM task_edges pe WHERE pe.type = 'childOf'
	                    AND (pe.from_task, pe.to_task) IN ((t.id, u.id), (u.id, t.id)))`

// storedWaits lists who waits for whom apart from the derived edges: every
// manual or plan dependency, and each parent for its children.
var storedWaits = `SELECT from_task, to_task FROM task_edges
	 WHERE type IN ` + dependencyTypes + ` AND source <> 'derived'
	UNION SELECT to_task, from_task FROM task_edges WHERE type = 'childOf'`

// wantedDerivedEdges returns the candidate pairs that lie on no loop, as
// parallel from and to slices. Every candidate on a loop is dropped, because
// nothing says which one should give way (WL-REQ-1901).
//
// ponytail: one graph walk per distinct prerequisite; compute strongly
// connected components once if the recompute gets slow.
func wantedDerivedEdges(tx *sql.Tx) (from, to []string, err error) {
	candidates, err := edgePairs(tx, derivedCandidates)
	if err != nil {
		return nil, nil, err
	}
	stored, err := edgePairs(tx, storedWaits)
	if err != nil {
		return nil, nil, err
	}
	waits := map[string][]string{}
	for _, e := range slices.Concat(candidates, stored) {
		waits[e[0]] = append(waits[e[0]], e[1])
	}
	reached := map[string]map[string]bool{} // prerequisite -> all it waits for
	for _, e := range candidates {
		seen, ok := reached[e[1]]
		if !ok {
			seen = map[string]bool{}
			for next := []string{e[1]}; len(next) > 0; {
				id := next[len(next)-1]
				next = next[:len(next)-1]
				if !seen[id] {
					seen[id] = true
					next = append(next, waits[id]...)
				}
			}
			reached[e[1]] = seen
		}
		if !seen[e[0]] {
			from, to = append(from, e[0]), append(to, e[1])
		}
	}
	return from, to, nil
}

// edgePairs runs a query of (from, to) task ids.
func edgePairs(tx *sql.Tx, query string) ([][2]string, error) {
	rows, err := tx.Query(query)
	if err != nil {
		return nil, fmt.Errorf("read task waits: %w", err)
	}
	return collectRows(rows, "read task waits", func(r rowScanner) (p [2]string, err error) {
		return p, r.Scan(&p[0], &p[1])
	})
}

// RecomputeDerivedDependencies makes the derived buildDependsOn task edges
// match the governing links and buildDependsOn rule edges (WL-REQ-1901,
// derivation 1), leaving out every edge that would deadlock its tasks. Manual
// and plan edges are never touched, and one of them on a wanted pair stands in
// for the derived row. Each write is logged on both tasks under eventID.
//
// The transaction lock makes concurrent recomputes take turns, so the later
// one reads the links the earlier one committed. It is held until commit.
func RecomputeDerivedDependencies(tx *sql.Tx, now time.Time, eventID int64) (added, removed int, err error) {
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext('worklode-derived-dependencies'))`); err != nil {
		return 0, 0, fmt.Errorf("lock derived dependencies: %w", err)
	}
	from, to, err := wantedDerivedEdges(tx)
	if err != nil {
		return 0, 0, err
	}
	removed, err = writeDerivedEdges(tx, "remove", eventID, `
		DELETE FROM task_edges e
		 WHERE e.source = 'derived' AND e.type = 'buildDependsOn'
		   AND NOT EXISTS (SELECT 1 FROM unnest($1::text[], $2::text[]) w(f, t) WHERE w.f = e.from_task AND w.t = e.to_task)
		RETURNING e.from_task, e.to_task`, from, to)
	if err != nil {
		return 0, 0, err
	}
	added, err = writeDerivedEdges(tx, "add", eventID, `
		INSERT INTO task_edges (from_task, to_task, type, source, created_at)
		SELECT f, t, 'buildDependsOn', 'derived', $3 FROM unnest($1::text[], $2::text[]) w(f, t)
		ON CONFLICT (from_task, to_task, type) DO NOTHING
		RETURNING from_task, to_task`, from, to, now.UTC())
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
