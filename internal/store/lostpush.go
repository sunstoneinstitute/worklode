package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// LostPush is a merge into the default branch of Repo whose push Worklode has not
// heard of: pull request Number, merged as SHA into Branch.
type LostPush struct {
	Repo, SHA, Branch, Title string
	Number                   int64
	MergedAt                 time.Time
}

// AwaitPush notes that pull request number of repo has merged into the default
// branch, unless the push that brings its commit has been heard of.
func AwaitPush(tx *sql.Tx, now time.Time, repo string, number int64) error {
	if _, err := tx.Exec(
		`UPDATE github_pull_requests pr SET push_awaited_since = $3
		  WHERE repo = $1 AND number = $2 AND state = 'merged' AND merge_sha <> '' AND push_awaited_since IS NULL
		    AND NOT EXISTS (SELECT 1 FROM main_commits m WHERE m.repo = pr.repo AND m.sha = pr.merge_sha)`,
		repo, number, now.UTC()); err != nil {
		return fmt.Errorf("await the push of %s#%d: %w", repo, number, err)
	}
	return nil
}

// LostPushes lists the merges that have waited for their push since before, in the
// order in which they landed. It forgets those whose push has come.
func (s *Store) LostPushes(ctx context.Context, before time.Time) ([]LostPush, error) {
	if _, err := s.db.ExecContext(ctx,
		`UPDATE github_pull_requests pr SET push_awaited_since = NULL
		  WHERE push_awaited_since IS NOT NULL
		    AND EXISTS (SELECT 1 FROM main_commits m WHERE m.repo = pr.repo AND m.sha = pr.merge_sha)`); err != nil {
		return nil, fmt.Errorf("forget the pushes that came: %w", err)
	}
	// Merges of one push have one time. The order of the merge queue tells them apart.
	rows, err := s.db.QueryContext(ctx,
		`SELECT pr.repo, pr.merge_sha, coalesce(pr.base_ref, ''), coalesce(pr.title, ''), pr.number,
		        coalesce(pr.merged_at, pr.push_awaited_since) AS at
		   FROM github_pull_requests pr
		   LEFT JOIN github_merge_groups g ON g.repo = pr.repo AND g.head_sha = pr.merge_sha
		  WHERE pr.push_awaited_since <= $1
		  ORDER BY pr.repo, at, g.created_at, pr.number`, before.UTC())
	if err != nil {
		return nil, fmt.Errorf("list lost pushes: %w", err)
	}
	return collectRows(rows, "list lost pushes", func(r rowScanner) (l LostPush, err error) {
		err = r.Scan(&l.Repo, &l.SHA, &l.Branch, &l.Title, &l.Number, &l.MergedAt)
		return l, err
	})
}

// ForgetPush ends the wait for the push of pull request number of repo.
func ForgetPush(tx *sql.Tx, repo string, number int64) error {
	if _, err := tx.Exec(
		`UPDATE github_pull_requests SET push_awaited_since = NULL WHERE repo = $1 AND number = $2`, repo, number); err != nil {
		return fmt.Errorf("forget the push of %s#%d: %w", repo, number, err)
	}
	return nil
}

// MainCommitAfter returns the first commit on the default branch of repo that landed
// after at, or "" when none did.
func MainCommitAfter(tx *sql.Tx, repo string, at time.Time) (sha string, err error) {
	err = tx.QueryRow(
		`SELECT m.sha FROM main_commits m
		  WHERE m.repo = $1 AND coalesce((SELECT max(pr.merged_at) FROM github_pull_requests pr
		                                   WHERE pr.repo = m.repo AND pr.merge_sha = m.sha), m.pushed_at) > $2
		  ORDER BY m.id LIMIT 1`, repo, at.UTC()).Scan(&sha)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("commit on %s after %s: %w", repo, at, err)
	}
	return sha, nil
}
