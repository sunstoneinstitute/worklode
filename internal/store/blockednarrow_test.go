package store

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// wholeBlockerTree is the blocker walk over the relation of the whole instance,
// which BlockerForest still uses. BlockerTree follows the relation from its root
// alone, and has to give the same rows.
func wholeBlockerTree(ctx context.Context, s *Store, rootID string) ([]model.BlockerNode, error) {
	rows, err := s.db.QueryContext(ctx, `
WITH RECURSIVE blockers(`+blockerColumns+`) AS (`+blockerRelation+`),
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
		return nil, err
	}
	return collectRows(rows, "whole blocker tree", func(r rowScanner) (model.BlockerNode, error) {
		var n model.BlockerNode
		err := r.Scan(&n.ID, &n.Title, &n.State, &n.Project, &n.Via, &n.Depth, &n.Cycle, &n.Kind, &n.Source)
		return n, err
	})
}

// TestNarrowedBlockersAgreeWithTheWholeGraph builds graphs of every kind of
// edge, across two projects, with cycles, deleted and finished tasks, plans
// ordered behind plans and repositories with their own done state, and asks for
// each task whether the narrow reads answer as the ones over the whole instance.
func TestNarrowedBlockersAgreeWithTheWholeGraph(t *testing.T) {
	t.Parallel()
	for seed := range uint64(4) {
		t.Run(fmt.Sprint("graph ", seed), func(t *testing.T) {
			t.Parallel()
			s := openTaskStore(t)
			ctx := t.Context()
			mapRepo(t, s, "horndb", "acme/one", "merged")
			mapRepo(t, s, "other", "acme/two", "deployed_prod")
			exec := func(q string, args ...any) {
				t.Helper()
				if _, err := s.db.ExecContext(ctx, q, args...); err != nil {
					t.Fatalf("%s %v: %v", q, args, err)
				}
			}

			rnd := rand.New(rand.NewPCG(seed, 7))
			pick := func(of ...string) string { return of[rnd.IntN(len(of))] }
			var plans []int64
			for i := range 8 {
				var id int64
				if err := s.db.QueryRowContext(ctx,
					`INSERT INTO docs (project_id, kind, number, slug, title, body, status, created_at, updated_at)
					 VALUES ($1, 'plan', $2, $3, 'Made-up plan', '', $4, now(), now()) RETURNING id`,
					pick("horndb", "other"), i+1, fmt.Sprint("plan-", i), pick("draft", "accepted", "accepted", "accepted")).Scan(&id); err != nil {
					t.Fatalf("insert plan: %v", err)
				}
				plans = append(plans, id)
			}
			for range 7 {
				exec(`INSERT INTO doc_edges (from_doc, type, to_doc) VALUES ($1, 'blockedBy', $2) ON CONFLICT DO NOTHING`,
					plans[rnd.IntN(len(plans))], plans[rnd.IntN(len(plans))])
			}

			var ids []string
			for i := range 70 {
				project, key := "horndb", "HDB"
				if rnd.IntN(4) == 0 {
					project, key = "other", "OTHER"
				}
				id := fmt.Sprintf("%s-%d", key, i+1)
				ids = append(ids, id)
				state := pick("ready", "ready", "ready", "draft", "in_progress", "in_review", "merged", "merged",
					"deployed_dev", "deployed_prod", "released", "abandoned", "completed")
				exec(`INSERT INTO tasks (id, project_id, title, priority, kind, state, created_at, updated_at)
				      VALUES ($1, $2, 'Task ' || $1, 'medium', $3, $4, now(), now())`,
					id, project, pick("feature", "chore", "bug"), state)
				if rnd.IntN(4) == 0 {
					exec(`UPDATE tasks SET plan_doc = $2, plan_task_key = id WHERE id = $1`, id, plans[rnd.IntN(len(plans))])
				}
				if rnd.IntN(8) == 0 {
					exec(`UPDATE tasks SET deleted_at = now(), deleted_by = 'stig', delete_justification = 'made up' WHERE id = $1`, id)
				}
				if rnd.IntN(2) == 0 {
					repo := pick("acme/one", "acme/two")
					exec(`INSERT INTO task_commits (task_id, repo, sha, source, seen_at) VALUES ($1, $2, $1, 'pr', now())`, id, repo)
					if rnd.IntN(2) == 0 {
						exec(`INSERT INTO main_commits (repo, sha, pushed_at) VALUES ($1, $2, now())`, repo, id)
					}
				}
			}
			for range 80 {
				from, to := pick(ids...), pick(ids...)
				if from != to {
					exec(`INSERT INTO task_edges (from_task, to_task, type, source, created_at)
					      VALUES ($1, $2, $3, $4, now()) ON CONFLICT DO NOTHING`, from, to,
						pick("dependsOn", "specDependsOn", "buildDependsOn", "deployDependsOn", "childOf", "followUpTo", "duplicateOf"),
						pick("manual", "plan", "derived"))
				}
			}
			// One sure loop, whatever the dice gave.
			for i, id := range []string{"HDB-201", "OTHER-202", "HDB-203"} {
				project := "horndb"
				if i == 1 {
					project = "other"
				}
				exec(`INSERT INTO tasks (id, project_id, title, priority, kind, state, created_at, updated_at)
				      VALUES ($1, $2, 'Loop', 'medium', 'feature', 'ready', now(), now())`, id, project)
				ids = append(ids, id)
			}
			insertEdgeRaw(t, s, "HDB-201", "OTHER-202", "buildDependsOn")
			insertEdgeRaw(t, s, "OTHER-202", "HDB-203", "specDependsOn")
			insertEdgeRaw(t, s, "HDB-203", "HDB-201", "buildDependsOn")

			all, err := s.BlockedTaskIDs(ctx)
			if err != nil {
				t.Fatalf("BlockedTaskIDs: %v", err)
			}
			if !all["HDB-201"] || len(all) == len(ids) {
				t.Fatalf("fixture: %d of %d tasks blocked", len(all), len(ids))
			}
			among, err := s.BlockedAmong(ctx, ids)
			if err != nil {
				t.Fatalf("BlockedAmong: %v", err)
			}
			if fmt.Sprint(among) != fmt.Sprint(all) {
				t.Errorf("BlockedAmong(every id) = %v, BlockedTaskIDs = %v", among, all)
			}
			var cycles, deep int
			for _, id := range ids {
				one, err := s.BlockedAmong(ctx, []string{id})
				if err != nil {
					t.Fatalf("BlockedAmong(%s): %v", id, err)
				}
				if one[id] != all[id] || len(one) > 1 {
					t.Errorf("BlockedAmong(%s) = %v, BlockedTaskIDs says %v", id, one, all[id])
				}
				want, err := wholeBlockerTree(ctx, s, id)
				if err != nil {
					t.Fatalf("whole tree of %s: %v", id, err)
				}
				got, err := s.BlockerTree(ctx, id)
				if err != nil {
					t.Fatalf("BlockerTree(%s): %v", id, err)
				}
				if !slices.Equal(got.Blockers, want) {
					t.Errorf("BlockerTree(%s)\n got %+v\nwant %+v", id, got.Blockers, want)
				}
				for _, n := range want {
					if n.Cycle {
						cycles++
					}
					deep = max(deep, n.Depth)
				}
			}
			if cycles == 0 || deep < 3 {
				t.Errorf("fixture: %d cycle marks, deepest blocker at %d", cycles, deep)
			}
		})
	}
}
