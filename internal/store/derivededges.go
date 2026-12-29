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

// taskWait is one task waiting for another, and the edge type that says so.
type taskWait struct{ from, to, typ string }

// derivedCandidates pairs every live, open task under rule A with every live
// task under rule B that does not satisfy the edge yet, for each A
// buildDependsOn or deployDependsOn B. A build edge drops a closed task. A
// deploy edge drops one that holds no merge of the dependent's (deployHolds),
// so a merged task still counts until it is deployed. It leaves out a pair with
// a rally at either end, whose dependency edges are its members, and a parent
// with its direct child, because the parent already waits for it.
var derivedCandidates = `SELECT DISTINCT t.id, b.id, re.type
	  FROM rule_edges re
	  JOIN task_governed_by gt ON gt.rule_id = re.from_rule
	  JOIN tasks t ON t.id = gt.task_id AND t.deleted_at IS NULL
	  JOIN task_governed_by gb ON gb.rule_id = re.to_rule
	  JOIN tasks b ON b.id = gb.task_id AND b.deleted_at IS NULL
	  CROSS JOIN LATERAL (SELECT t.id AS from_task, re.type) e
	 WHERE re.type IN ` + derivedTypes + ` AND t.id <> b.id
	   AND '` + ns.TaskKindRally + `' NOT IN (t.kind, b.kind)
	   AND NOT ` + taskClosed("t") + `
	   AND ((e.type = 'buildDependsOn' AND NOT ` + taskClosed("b") + `) OR ` + deployHolds + `)
	   AND NOT EXISTS (SELECT 1 FROM task_edges pe WHERE pe.type = 'childOf'
	                    AND (pe.from_task, pe.to_task) IN ((t.id, b.id), (b.id, t.id)))`

// derivedTypes lists the edge types a rule edge passes on to the tasks its
// rules govern, as an SQL IN list.
const derivedTypes = `('buildDependsOn','deployDependsOn')`

// storedWaits lists who waits for whom apart from the derived edges: every
// manual or plan dependency, and each parent for its children.
var storedWaits = `SELECT from_task, to_task, type FROM task_edges
	 WHERE type IN ` + dependencyTypes + ` AND source <> 'derived'
	UNION SELECT to_task, from_task, type FROM task_edges WHERE type = 'childOf'`

// wantedDerivedEdges returns the candidates that lie on no loop of either
// type, as parallel from, to and type slices. Every candidate on a loop is
// dropped, because nothing says which one should give way (WL-REQ-1901).
//
// ponytail: one graph walk per distinct prerequisite; compute strongly
// connected components once if the recompute gets slow.
func wantedDerivedEdges(tx *sql.Tx) (from, to, types []string, err error) {
	candidates, err := readWaits(tx, derivedCandidates)
	if err != nil {
		return nil, nil, nil, err
	}
	stored, err := readWaits(tx, storedWaits)
	if err != nil {
		return nil, nil, nil, err
	}
	waits := map[string][]string{}
	for _, e := range slices.Concat(candidates, stored) {
		waits[e.from] = append(waits[e.from], e.to)
	}
	reached := map[string]map[string]bool{} // prerequisite -> all it waits for
	for _, e := range candidates {
		seen, ok := reached[e.to]
		if !ok {
			seen = map[string]bool{}
			for next := []string{e.to}; len(next) > 0; {
				id := next[len(next)-1]
				next = next[:len(next)-1]
				if !seen[id] {
					seen[id] = true
					next = append(next, waits[id]...)
				}
			}
			reached[e.to] = seen
		}
		if !seen[e.from] {
			from, to, types = append(from, e.from), append(to, e.to), append(types, e.typ)
		}
	}
	return from, to, types, nil
}

// readWaits runs a query of (from, to, type) rows.
func readWaits(tx *sql.Tx, query string) ([]taskWait, error) {
	rows, err := tx.Query(query)
	if err != nil {
		return nil, fmt.Errorf("read task waits: %w", err)
	}
	return collectRows(rows, "read task waits", func(r rowScanner) (e taskWait, err error) {
		return e, r.Scan(&e.from, &e.to, &e.typ)
	})
}

// RecomputeDerivedDependencies makes the derived buildDependsOn and
// deployDependsOn task edges match the governing links and the rule edges of
// the same types (WL-REQ-1901, derivations 1 and 3), leaving out every edge that
// would deadlock its tasks. Manual and plan edges are never touched, and one of
// the same type on a wanted pair stands in for the derived row. Each write is
// logged on both tasks under eventID.
//
// The transaction lock makes concurrent recomputes take turns, so the later
// one reads the links the earlier one committed. It is held until commit.
func RecomputeDerivedDependencies(tx *sql.Tx, now time.Time, eventID int64) (added, removed int, err error) {
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext('worklode-derived-dependencies'))`); err != nil {
		return 0, 0, fmt.Errorf("lock derived dependencies: %w", err)
	}
	from, to, types, err := wantedDerivedEdges(tx)
	if err != nil {
		return 0, 0, err
	}
	removed, err = writeDerivedEdges(tx, "remove", eventID, `
		DELETE FROM task_edges e
		 WHERE e.source = 'derived' AND e.type IN `+derivedTypes+`
		   AND NOT EXISTS (SELECT 1 FROM unnest($1::text[], $2::text[], $3::text[]) w(f, t, k)
		                    WHERE w.f = e.from_task AND w.t = e.to_task AND w.k = e.type)
		RETURNING e.from_task, e.to_task, e.type`, from, to, types)
	if err != nil {
		return 0, 0, err
	}
	added, err = writeDerivedEdges(tx, "add", eventID, `
		INSERT INTO task_edges (from_task, to_task, type, source, created_at)
		SELECT f, t, k, 'derived', $4 FROM unnest($1::text[], $2::text[], $3::text[]) w(f, t, k)
		ON CONFLICT (from_task, to_task, type) DO NOTHING
		RETURNING from_task, to_task, type`, from, to, types, now.UTC())
	if err != nil {
		return 0, 0, err
	}
	return added, removed, nil
}

// writeDerivedEdges runs one derived edge write, then logs and counts every row
// it returns.
func writeDerivedEdges(tx *sql.Tx, op string, eventID int64, query string, args ...any) (int, error) {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return 0, fmt.Errorf("%s derived dependencies: %w", op, err)
	}
	edges, err := collectRows(rows, op+" derived dependencies", func(r rowScanner) (Edge, error) {
		e := Edge{Source: "derived"}
		return e, r.Scan(&e.FromTask, &e.ToTask, &e.Type)
	})
	if err != nil {
		return 0, err
	}
	for _, e := range edges {
		if err := logTaskEdge(tx, op, e, eventID); err != nil {
			return 0, err
		}
		derivedEdgeMetrics.Load().derivedDependency(e.Type, op)
	}
	return len(edges), nil
}
