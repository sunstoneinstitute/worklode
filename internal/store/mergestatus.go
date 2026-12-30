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
