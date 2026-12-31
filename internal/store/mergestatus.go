// mergestatus.go answers what the merge status of WL-REQ-1901 should say, and
// which tasks reached an environment ahead of one they depend on. Both are
// computed from the stored facts on every read, so no write has to keep them
// up to date.
package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// MergeGroup is one merge queue entry: the commit that puts pull request
// PRNumber on top of BaseSHA, which is the entry ahead or the target branch.
type MergeGroup struct {
	Repo     string
	HeadSHA  string
	BaseSHA  string
	PRNumber int64
}

// mergeGroupKept is how long an entry is kept. It only has to outlast the
// entries queued behind it.
const mergeGroupKept = 7 * 24 * time.Hour

// maxQueueAhead bounds the walk over the entries ahead of one, whatever the
// deliveries said.
const maxQueueAhead = 100

// RecordMergeGroup stores a merge queue entry, ended when it has left the
// queue. An entry that has ended stays ended, whatever order the deliveries
// arrive in. It keeps the head the pull request had then, the commit the entry
// was built from as far as Worklode knows: GitHub's delivery names none.
func RecordMergeGroup(tx *sql.Tx, g MergeGroup, now time.Time, ended bool) error {
	var endedAt sql.NullTime
	if ended {
		endedAt = sql.NullTime{Time: now.UTC(), Valid: true}
	}
	if _, err := tx.Exec(
		`INSERT INTO github_merge_groups (repo, head_sha, base_sha, pr_number, created_at, ended_at, pr_head_sha)
		 VALUES ($1, $2, $3, $4, $5, $6,
		         (SELECT nullif(head_sha, '') FROM github_pull_requests WHERE repo = $1 AND number = $4))
		 ON CONFLICT (repo, head_sha) DO UPDATE SET
		   ended_at = COALESCE(github_merge_groups.ended_at, excluded.ended_at)`,
		g.Repo, g.HeadSHA, g.BaseSHA, g.PRNumber, now.UTC(), endedAt); err != nil {
		return fmt.Errorf("record merge group %s@%s: %w", g.Repo, g.HeadSHA, err)
	}
	if _, err := tx.Exec(`DELETE FROM github_merge_groups WHERE created_at < $1`,
		now.Add(-mergeGroupKept).UTC()); err != nil {
		return fmt.Errorf("prune merge groups: %w", err)
	}
	return nil
}

// MergeStatus is the merge status one commit should have. WaitsFor names the
// tasks its merge waits for, comma separated, and is empty when it waits for
// none.
type MergeStatus struct {
	Repo     string
	SHA      string
	WaitsFor string
}

// DueMergeStatuses returns the statuses that differ from the last one posted
// (WL-REQ-1901), pending ones first so that a caller with a limit posts those
// before any success. In a repo of a project, a commit has one when it is the
// head of an open pull request or a merge queue entry. A commit that belongs to
// no task waits for none, so it can merge where the status is required. An entry
// whose pull request is not stored has no status, because its task is unknown. A
// task waits for each prerequisite of its deployDependsOn edges that does not pass
// deploySatisfied for the repo the commit merges into. On a queue entry, a pull
// request ahead of it counts as merged. The walk ahead stops at an entry that is
// on main, where the stored facts say what merged and what was reopened since.
func (s *Store) DueMergeStatuses(ctx context.Context) ([]MergeStatus, error) {
	rows, err := s.db.QueryContext(ctx, `
WITH RECURSIVE queue(repo, sha, pr_number, next, ahead) AS (
    SELECT repo, head_sha, pr_number, base_sha, '{}'::integer[]
      FROM github_merge_groups WHERE ended_at IS NULL
  UNION ALL
    SELECT q.repo, q.sha, q.pr_number, g.base_sha, q.ahead || g.pr_number
      FROM queue q JOIN github_merge_groups g ON g.repo = q.repo AND g.head_sha = q.next
     WHERE cardinality(q.ahead) < $1
       AND NOT EXISTS (SELECT 1 FROM main_commits mc WHERE mc.repo = g.repo AND mc.sha = g.head_sha)
), entries AS (
    SELECT DISTINCT ON (repo, sha) * FROM queue ORDER BY repo, sha, cardinality(ahead) DESC
), commits(repo, sha, task_id, ahead) AS (
    SELECT repo, head_sha, task_id, '{}'::integer[] FROM github_pull_requests
     WHERE state = 'open' AND head_sha <> ''
  UNION ALL
    SELECT q.repo, q.sha, pr.task_id, q.ahead
      FROM entries q JOIN github_pull_requests pr ON pr.repo = q.repo AND pr.number = q.pr_number
), wanted AS (
    SELECT c.repo, c.sha, COALESCE(string_agg(DISTINCT w.id, ', ' ORDER BY w.id), '') AS waits_for
      FROM commits c
      LEFT JOIN LATERAL (
          SELECT b.id FROM task_edges e
            JOIN tasks a ON a.id = e.from_task AND a.deleted_at IS NULL
            JOIN tasks b ON b.id = e.to_task AND b.deleted_at IS NULL
           WHERE e.from_task = c.task_id AND e.type = 'deployDependsOn'
             AND NOT `+deploySatisfiedIn("b", "c.repo", mergeEnvironment("c.repo"), "c.ahead")+`
      ) w ON true
     WHERE EXISTS (SELECT 1 FROM project_repos m WHERE m.repo = c.repo)
     GROUP BY c.repo, c.sha
)
SELECT w.repo, w.sha, w.waits_for
  FROM wanted w LEFT JOIN merge_statuses p ON p.repo = w.repo AND p.sha = w.sha
 WHERE p.waits_for IS DISTINCT FROM w.waits_for
 ORDER BY w.waits_for = '', w.repo, w.sha`, maxQueueAhead)
	if err != nil {
		return nil, fmt.Errorf("due merge statuses: %w", err)
	}
	return collectRows(rows, "due merge statuses", func(r rowScanner) (MergeStatus, error) {
		var m MergeStatus
		return m, r.Scan(&m.Repo, &m.SHA, &m.WaitsFor)
	})
}

// LockMergeStatuses lets one server at a time post statuses, because a slower one
// could overwrite a newer status with an older one. ok is false when another
// holds the lock; otherwise the caller calls unlock.
func (s *Store) LockMergeStatuses(ctx context.Context) (unlock func(), ok bool, err error) {
	return s.tryLock(ctx, "worklode-merge-status")
}

// tryLock takes the advisory lock called name, if nobody holds it. The lock is held
// on its own connection until unlock, as ExpireLeases does.
func (s *Store) tryLock(ctx context.Context, name string) (unlock func(), ok bool, err error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("get connection for lock %s: %w", name, err)
	}
	if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock(hashtext($1))`, name).Scan(&ok); err != nil {
		conn.Close()
		return nil, false, fmt.Errorf("try advisory lock %s: %w", name, err)
	}
	if !ok {
		return nil, false, conn.Close()
	}
	return func() {
		// Not cancellable, or the lock would leak into the pool.
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtext($1))`, name)
		conn.Close()
	}, true, nil
}

// ForgetMergeStatus drops what was last posted on a commit, so its status is due
// until RecordMergeStatus. Call it before posting: a post whose answer is lost
// leaves it unknown what GitHub shows.
func (s *Store) ForgetMergeStatus(ctx context.Context, m MergeStatus) error {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM merge_statuses WHERE repo = $1 AND sha = $2`, m.Repo, m.SHA); err != nil {
		return fmt.Errorf("forget merge status %s@%s: %w", m.Repo, m.SHA, err)
	}
	return nil
}

// RecordMergeStatus stores the status posted on a commit, and forgets commits
// that no longer need one.
func (s *Store) RecordMergeStatus(ctx context.Context, m MergeStatus) error {
	return s.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO merge_statuses (repo, sha, waits_for, posted_at) VALUES ($1, $2, $3, $4)
			 ON CONFLICT (repo, sha) DO UPDATE SET
			   waits_for = excluded.waits_for, posted_at = excluded.posted_at`,
			m.Repo, m.SHA, m.WaitsFor, s.Now().UTC()); err != nil {
			return fmt.Errorf("record merge status %s@%s: %w", m.Repo, m.SHA, err)
		}
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM merge_statuses p
			  WHERE NOT EXISTS (SELECT 1 FROM github_pull_requests pr
			                     WHERE pr.repo = p.repo AND pr.head_sha = p.sha AND pr.state = 'open')
			    AND NOT EXISTS (SELECT 1 FROM github_merge_groups g
			                     WHERE g.repo = p.repo AND g.head_sha = p.sha AND g.ended_at IS NULL)`); err != nil {
			return fmt.Errorf("prune merge statuses: %w", err)
		}
		return nil
	})
}

// DeployWarnings returns the prerequisites of taskID's deployDependsOn edges
// that are not deployed in an environment taskID has already reached, by
// environment (WL-REQ-1901). It covers only a prerequisite from another repo:
// one with work in a repo other than the one deployed or, before it has any
// pull request or commit, one whose project has another repo. A warning ends
// when the prerequisite gets there.
func (s *Store) DeployWarnings(ctx context.Context, taskID string) ([]model.DeployWarning, error) {
	rows, err := s.db.QueryContext(ctx, `
WITH landed AS (
    SELECT tc.repo, max(mc.id) AS main_id
      FROM task_commits tc JOIN main_commits mc ON mc.repo = tc.repo AND mc.sha = tc.sha
     WHERE tc.task_id = $1
     GROUP BY tc.repo
), work(task_id, repo) AS NOT MATERIALIZED (
    SELECT task_id, repo FROM github_pull_requests
  UNION
    SELECT task_id, repo FROM task_commits
)
SELECT DISTINCT de.environment, b.id, b.title, b.state, CAST(split_part(b.id, '-', 2) AS INTEGER) AS n
  FROM landed l
  JOIN env_deploys de ON de.repo = l.repo AND `+deployCovers("de", "l.main_id")+`
  JOIN task_edges e ON e.from_task = $1 AND e.type = 'deployDependsOn'
  JOIN tasks b ON b.id = e.to_task AND b.deleted_at IS NULL
 WHERE NOT `+deploySatisfiedIn("b", "l.repo", "de.environment", "'{}'::integer[]")+`
   AND (EXISTS (SELECT 1 FROM work w WHERE w.task_id = b.id AND w.repo <> l.repo)
        OR (NOT EXISTS (SELECT 1 FROM work w WHERE w.task_id = b.id)
            AND EXISTS (SELECT 1 FROM project_repos m WHERE m.project_id = b.project_id AND m.repo <> l.repo)))
 ORDER BY de.environment, n, b.id`, taskID)
	if err != nil {
		return nil, fmt.Errorf("deploy warnings of %s: %w", taskID, err)
	}
	return collectRows(rows, fmt.Sprintf("deploy warnings of %s", taskID),
		func(r rowScanner) (model.DeployWarning, error) {
			var d model.DeployWarning
			var n int
			return d, r.Scan(&d.Environment, &d.ID, &d.Title, &d.State, &n)
		})
}

// mergeOrder renders, as a JSON model.MergeOrder, what the deployDependsOn edges
// of task say about the merge of its change into repo, both SQL expressions. A
// prerequisite holds the merge as long as it does not pass deploySatisfied,
// which is also what the merge status goes by. Where merged holds, nothing does.
//
// It is more careful than the status in two cases:
//
//   - To deploySatisfied a repository without an env_deploys row deploys
//     nowhere. Where the project says that its repository deploys, the row is
//     missing because this server has heard of no deploy, and that is no reason
//     to merge what depends on one.
//   - An edge of a task above this one, at any level, holds it like its own. One
//     that points at a task this one is part of does not: the change would wait
//     for itself.
//
// The work of a prerequisite is its own and that of every live childOf
// descendant, without a completed or abandoned task and what is below it, as in
// deploySatisfied.
//
// It binds `wa`, `we`, `wb`, `wp`, `wr`, `ws`, `ww`, `wd`, `wt`, `wc` and `wk`.
func mergeOrder(task, repo, merged string) string {
	const open = `wt.state NOT IN ('abandoned','completed')`
	// The tasks of the seed, a query for id and state, and those below them.
	below := func(seed string) string {
		return `(WITH RECURSIVE wt(id, state) AS (` + seed + `
	       UNION
	       SELECT wc.id, wc.state FROM wt JOIN task_edges wk ON wk.to_task = wt.id AND wk.type = 'childOf'
	         JOIN tasks wc ON wc.id = wk.from_task AND wc.deleted_at IS NULL
	        WHERE ` + open + `)
	     SELECT wt.id FROM wt WHERE ` + open + `)`
	}
	all := `ANY (ARRAY` + below(`SELECT wb.id, wb.state`) + `)`
	work := `(SELECT ww.repo FROM github_pull_requests ww WHERE ww.task_id = ` + all + `
	          UNION SELECT ww.repo FROM task_commits ww WHERE ww.task_id = ` + all + `)`
	elsewhere := `EXISTS (SELECT 1 FROM project_repos wr WHERE wr.repo <> ` + repo + ` AND `
	heard := `EXISTS (SELECT 1 FROM env_deploys wd WHERE wd.repo = wr.repo)`
	number := func(alias string) string {
		return `CAST(split_part(` + alias + `.id, '-', 2) AS INTEGER), ` + alias + `.id`
	}
	// wp is the task and all above it, and we each prerequisite of theirs once,
	// by the task's own edge if there is one.
	return `(WITH RECURSIVE wp(id) AS (SELECT ` + task + `
	    UNION
	    SELECT wc.id FROM wp JOIN task_edges wk ON wk.from_task = wp.id AND wk.type = 'childOf'
	      JOIN tasks wc ON wc.id = wk.to_task AND wc.deleted_at IS NULL),
	  we AS (SELECT DISTINCT ON (wk.to_task) wk.to_task, nullif(wk.from_task, ` + task + `) AS parent
	    FROM task_edges wk
	   WHERE wk.type = 'deployDependsOn' AND wk.from_task IN (SELECT id FROM wp)
	     AND (wk.from_task = ` + task + ` OR wk.to_task NOT IN (SELECT id FROM wp))
	   ORDER BY wk.to_task, wk.from_task <> ` + task + `, wk.from_task)
	  SELECT jsonb_build_object(
	     'after', (SELECT coalesce(jsonb_agg(wa.id ORDER BY ` + number("wa") + `), '[]') FROM ` + below(`
	       SELECT wc.id, wc.state FROM we JOIN tasks wc ON wc.id = we.to_task AND wc.deleted_at IS NULL`) + ` wa),
	     'waits_for', coalesce(jsonb_agg(jsonb_build_object(
	          'task', wb.id, 'title', wb.title, 'state', wb.state, 'needs', ws.needs, 'parent', we.parent) ORDER BY ` + number("wb") + `)
	        FILTER (WHERE ws.needs IS NOT NULL), '[]'))
	  FROM we JOIN tasks wb ON wb.id = we.to_task AND wb.deleted_at IS NULL
	  CROSS JOIN LATERAL (SELECT CASE
	        WHEN ` + merged + ` THEN NULL
	        WHEN ` + deploySatisfied("wb", repo) + ` THEN
	             CASE WHEN ` + elsewhere + `wr.repo IN ` + work + ` AND wr.done_state = 'deployed_prod' AND NOT ` + heard + `)
	                  THEN '` + string(model.NeedsLook) + `' END
	        -- Before a prerequisite has any work, that of its project's repositories.
	        WHEN ` + elsewhere + `CASE WHEN EXISTS ` + work + ` THEN wr.repo IN ` + work + ` ELSE wr.project_id = wb.project_id END
	             AND (wr.done_state = 'deployed_prod' OR ` + heard + `)) THEN '` + string(model.NeedsDeploy) + `'
	        ELSE '` + string(model.NeedsMerge) + `' END AS needs) ws)`
}
