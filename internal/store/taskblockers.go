// taskblockers.go walks the blocker relation transitively: what is holding a
// task, what is holding those, all the way down. The one-hop answer lives in
// brief.go (openBlockers, blockingPlans); this is the same relation with the
// same open predicate, followed to the bottom.
package store

import (
	"context"
	"fmt"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// blockerColumns is blockerRelation's column list, for the CTEs that name it.
const blockerColumns = `blocked, id, title, state, project_id, kind, source`

// blockerRelation is "(blocked, blocker)" over open blockers: the to_task of
// an unsatisfied dependency edge (edgeBlocks, or deployHolds for a
// deployDependsOn edge, which holds only the merge), and the open tasks of a plan
// ordered before the blocked task's plan (WL-REQ-172). It is openBlockers' and
// mergeHeldBy's body with the blocked task left free instead of bound to one
// id, so the surfaces cannot disagree about what blocks what. A pair has a row per edge
// joining it, with that edge's kind and source, both empty for a plan's task.
//
// It binds `e`, `b`, `dep` and `de` on top of the aliases taskClosed and
// deployHolds bind.
var blockerRelation = blockerRelationWhere("true", "true")

// blockersOf is blockerRelation for the one blocked task id names, an SQL
// expression.
func blockersOf(id string) string {
	return blockerRelationWhere("e.from_task = "+id, "dep.id = "+id)
}

// blockerRelationWhere is blockerRelation narrowed by a condition on the edge `e`
// for its first half and one on the blocked task `dep` for its second.
func blockerRelationWhere(ofEdge, ofDep string) string {
	return `
	SELECT e.from_task AS blocked, b.id, b.title, b.state, b.project_id, ` + dependencyKind + ` AS kind, e.source
	  FROM task_edges e
	  JOIN tasks b ON b.id = e.to_task
	 WHERE ` + ofEdge + ` AND (` + edgeBlocks + ` OR ` + deployHolds + `)
	UNION
	SELECT dep.id AS blocked, b.id, b.title, b.state, b.project_id, '', ''
	  FROM tasks dep
	  JOIN doc_edges de ON de.type = 'blockedBy' AND de.from_doc = dep.plan_doc
	  JOIN tasks b ON b.plan_doc = de.to_doc
	 WHERE ` + ofDep + `
	   AND dep.deleted_at IS NULL
	   AND b.deleted_at IS NULL
	   AND NOT ` + taskClosed("b") + `
	   AND ` + planOnlyBlocks
}

// BlockerTree returns every open task transitively blocking rootID, plus the
// unfinished plans ordered before rootID's own plan. ErrNotFound when rootID
// names no live task.
//
// Each row carries the task it blocks (Via) and its hop count from the root,
// so a caller renders the tree without a second pass. A blocker reachable by
// two routes appears once per route — that is the tree, not a duplicate — but
// only once per edge, which is why the rows are grouped: the same edge reached
// by two paths would otherwise print its whole subtree twice. For the same
// reason the walk carries no kind and is UNION, which collapses a pair joined by
// two dependency kinds; the final join gives such a pair a row per edge
// (WL-REQ-1901). A cycle stops at its
// repeat, marked Cycle: AddEdge refuses a new dependency cycle, but rows
// written before that check may hold one, so this query must survive one, and
// a renderer must not expand a node it marks.
//
// The blocker relation is followed from rootID, a task at a time, and not
// computed whole: what the tree costs depends on the tree, not on how many
// tasks the instance holds.
func (s *Store) BlockerTree(ctx context.Context, rootID string) (model.BlockerTree, error) {
	out := model.BlockerTree{
		Root:     rootID,
		Blockers: []model.BlockerNode{},
	}
	if _, err := s.GetTask(ctx, rootID); err != nil {
		return model.BlockerTree{}, err
	}

	rows, err := s.db.QueryContext(ctx, `
WITH RECURSIVE blockers(`+blockerColumns+`) AS (
    SELECT * FROM (`+blockersOf("$1")+`) direct
  UNION
    SELECT next.* FROM blockers p CROSS JOIN LATERAL (`+blockersOf("p.id")+`) next
),
tree(id, title, state, project_id, via, depth) AS (
    SELECT id, title, state, project_id, blocked, 1
      FROM blockers WHERE blocked = $1
  UNION
    SELECT b.id, b.title, b.state, b.project_id, b.blocked, t.depth + 1
      FROM tree t JOIN blockers b ON b.blocked = t.id
) CYCLE id SET is_cycle USING path
SELECT t.id, t.title, t.state, t.project_id, t.via, MIN(t.depth), bool_or(t.is_cycle), b.kind, b.source
  FROM tree t JOIN blockers b ON b.blocked = t.via AND b.id = t.id
 GROUP BY t.id, t.title, t.state, t.project_id, t.via, b.kind, b.source
 ORDER BY MIN(t.depth), t.via, CAST(split_part(t.id, '-', 2) AS INTEGER), t.id, b.kind, b.source`, rootID)
	if err != nil {
		return model.BlockerTree{}, fmt.Errorf("blocker tree of %s: %w", rootID, err)
	}
	nodes, err := collectRows(rows, fmt.Sprintf("blocker tree of %s", rootID),
		func(r rowScanner) (model.BlockerNode, error) {
			var n model.BlockerNode
			err := r.Scan(&n.ID, &n.Title, &n.State, &n.Project, &n.Via, &n.Depth, &n.Cycle, &n.Kind, &n.Source)
			return n, err
		})
	if err != nil {
		return model.BlockerTree{}, err
	}
	if len(nodes) > 0 {
		out.Blockers = nodes
	}

	plans, err := s.blockingPlans(ctx, rootID)
	if err != nil {
		return model.BlockerTree{}, err
	}
	out.BlockingPlans = plans
	if out.BlockingPlans == nil {
		out.BlockingPlans = []model.DocRef{}
	}
	return out, nil
}

// BlockerForest returns one blocker tree per blocked or merge-held task in projectID
// ("" for every project), for the id-less form of `lode task blockers`.
//
// The seed set is waitingTaskIDsIn, and every seed is walked in one query
// rather than one per task. A seed that turns up inside another seed's tree is dropped, so a
// chain prints once from its top instead of once per task on it. When every
// seed is covered but seeds exist, the blocker graph is one or more cycles
// among the seeds themselves; all of them are kept rather than reporting
// nothing, and `lode task critical-path` is what names the cycle.
func (s *Store) BlockerForest(ctx context.Context, projectID string) ([]model.BlockerTree, error) {
	seeds, err := s.waitingTaskIDsIn(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if len(seeds) == 0 {
		return []model.BlockerTree{}, nil
	}

	rows, err := s.db.QueryContext(ctx, `
WITH RECURSIVE blockers(`+blockerColumns+`) AS (`+blockerRelation+`),
tree(root, id, title, state, project_id, via, depth) AS (
    SELECT s.id, b.id, b.title, b.state, b.project_id, s.id, 1
      FROM unnest($1::text[]) AS s(id) JOIN blockers b ON b.blocked = s.id
  UNION
    SELECT t.root, b.id, b.title, b.state, b.project_id, b.blocked, t.depth + 1
      FROM tree t JOIN blockers b ON b.blocked = t.id
) CYCLE id SET is_cycle USING path
SELECT t.root, t.id, t.title, t.state, t.project_id, t.via, MIN(t.depth), bool_or(t.is_cycle), b.kind, b.source
  FROM tree t JOIN blockers b ON b.blocked = t.via AND b.id = t.id
 GROUP BY t.root, t.id, t.title, t.state, t.project_id, t.via, b.kind, b.source
 ORDER BY t.root, MIN(t.depth), t.via, CAST(split_part(t.id, '-', 2) AS INTEGER), t.id, b.kind, b.source`, seeds)
	if err != nil {
		return nil, fmt.Errorf("blocker forest of %q: %w", projectID, err)
	}
	type rooted struct {
		root string
		node model.BlockerNode
	}
	all, err := collectRows(rows, fmt.Sprintf("blocker forest of %q", projectID),
		func(r rowScanner) (rooted, error) {
			var x rooted
			err := r.Scan(&x.root, &x.node.ID, &x.node.Title, &x.node.State,
				&x.node.Project, &x.node.Via, &x.node.Depth, &x.node.Cycle,
				&x.node.Kind, &x.node.Source)
			return x, err
		})
	if err != nil {
		return nil, err
	}

	byRoot := map[string][]model.BlockerNode{}
	covered := map[string]bool{}
	for _, x := range all {
		byRoot[x.root] = append(byRoot[x.root], x.node)
		if x.node.ID != x.root {
			covered[x.node.ID] = true
		}
	}
	roots := make([]string, 0, len(seeds))
	for _, id := range seeds {
		if !covered[id] {
			roots = append(roots, id)
		}
	}
	if len(roots) == 0 {
		roots = seeds
	}

	plans, err := s.blockingPlansFor(ctx, roots)
	if err != nil {
		return nil, err
	}
	out := make([]model.BlockerTree, 0, len(roots))
	for _, id := range roots {
		t := model.BlockerTree{Root: id, Blockers: byRoot[id], BlockingPlans: plans[id]}
		if t.Blockers == nil {
			t.Blockers = []model.BlockerNode{}
		}
		if t.BlockingPlans == nil {
			t.BlockingPlans = []model.DocRef{}
		}
		out = append(out, t)
	}
	return out, nil
}

// waitingTaskIDsIn is BlockedTaskIDs narrowed to one project, plus the tasks
// whose merge a deployDependsOn edge holds (deployHolds), returned in the
// ranked order every other task list uses (priority, then id), so the
// forest's trees come out in the order the board and `lode task list` would
// put their roots in. projectID == "" spans every project.
func (s *Store) waitingTaskIDsIn(ctx context.Context, projectID string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT t.id FROM tasks t
		  WHERE t.deleted_at IS NULL
		    AND ($1 = '' OR t.project_id = $1)
		    AND (EXISTS (SELECT 1 FROM task_edges e JOIN tasks b ON b.id = e.to_task
		                  WHERE e.from_task = t.id AND (`+edgeBlocks+` OR `+deployHolds+`))
		         OR `+planBlockedCondition+`)`+
			taskListOrder("t"), projectID)
	if err != nil {
		return nil, fmt.Errorf("waiting tasks in %q: %w", projectID, err)
	}
	return collectRows(rows, fmt.Sprintf("waiting tasks in %q", projectID),
		func(r rowScanner) (string, error) {
			var id string
			return id, r.Scan(&id)
		})
}
