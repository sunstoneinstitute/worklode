package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// DeployResult is how one deployment of a commit ended.
type DeployResult struct {
	Repo, Environment, SHA string
	Failed                 bool
	At                     time.Time
}

// RecordDeployResult keeps d as the last result of its commit in its environment,
// unless a later one is known.
func RecordDeployResult(tx *sql.Tx, d DeployResult) error {
	if _, err := tx.Exec(
		`INSERT INTO github_deploy_results (repo, environment, sha, failed, at) VALUES ($1, $2, $3, $4, $5)
		 ON CONFLICT (repo, environment, sha) DO UPDATE SET failed = excluded.failed, at = excluded.at
		 WHERE excluded.at >= github_deploy_results.at`,
		d.Repo, d.Environment, d.SHA, d.Failed, d.At.UTC()); err != nil {
		return fmt.Errorf("record deployment of %s@%s to %s: %w", d.Repo, d.SHA, d.Environment, err)
	}
	return nil
}

// DeployedEnvironments lists where the last deployment of a commit succeeded.
func DeployedEnvironments(tx *sql.Tx, repo, sha string) ([]string, error) {
	rows, err := tx.Query(
		`SELECT environment FROM github_deploy_results WHERE repo = $1 AND sha = $2 AND NOT failed ORDER BY environment`, repo, sha)
	if err != nil {
		return nil, fmt.Errorf("deployments of %s@%s: %w", repo, sha, err)
	}
	return collectRows(rows, fmt.Sprintf("deployments of %s@%s", repo, sha), scanString)
}

// FailedDeploy is a merged pull request whose deployment to Environment failed, with
// nothing deployed there since that contains it.
type FailedDeploy struct {
	Repo        string
	Number      int64
	Task        string // "" for a pull request without one
	Project     string
	Environment string
	// Ours is that Worklode landed it: the review gate's loop, or an unattended run.
	Ours bool
}

// FailedDeploys lists every failed deployment that still stands, oldest first.
func (s *Store) FailedDeploys(ctx context.Context) ([]FailedDeploy, error) {
	// A commit without a place on the default branch is one whose push was lost. Then
	// the time of a success has to say whether it is about something newer.
	rows, err := s.db.QueryContext(ctx,
		`SELECT f.repo, pr.number, coalesce(pr.task_id, ''), coalesce(t.project_id, p.project_id, ''), f.environment,
		        EXISTS (SELECT 1 FROM review_landings l
		                 WHERE l.repo = pr.repo AND l.pr_number = pr.number AND l.head_sha = pr.head_sha
		                   AND l.outcome IN ('requested', 'ok', 'error'))
		        OR EXISTS (SELECT 1 FROM run_attempts a
		                    WHERE a.repo = pr.repo AND a.pr_number = pr.number AND a.merge_sha = pr.merge_sha)
		   FROM github_deploy_results f
		   JOIN github_pull_requests pr ON pr.repo = f.repo AND pr.merge_sha = f.sha AND pr.state = 'merged'
		   LEFT JOIN tasks t ON t.id = pr.task_id
		   LEFT JOIN project_repos p ON p.repo = f.repo
		   LEFT JOIN main_commits m ON m.repo = f.repo AND m.sha = f.sha
		  WHERE f.failed AND t.deleted_at IS NULL
		    AND NOT EXISTS (SELECT 1 FROM github_deploy_results o JOIN main_commits om ON om.repo = o.repo AND om.sha = o.sha
		                     WHERE o.repo = f.repo AND o.environment = f.environment AND NOT o.failed
		                       AND CASE WHEN m.id IS NULL THEN o.at > f.at ELSE om.id > m.id END)
		  ORDER BY f.at, f.repo, pr.number, f.environment`)
	if err != nil {
		return nil, fmt.Errorf("list failed deployments: %w", err)
	}
	return collectRows(rows, "list failed deployments", func(r rowScanner) (d FailedDeploy, err error) {
		err = r.Scan(&d.Repo, &d.Number, &d.Task, &d.Project, &d.Environment, &d.Ours)
		return d, err
	})
}

// failedDeploysByPull is FailedDeploys as the environments of each pull request.
func (s *Store) failedDeploysByPull(ctx context.Context) (map[prKey][]string, error) {
	failed, err := s.FailedDeploys(ctx)
	if err != nil {
		return nil, err
	}
	of := map[prKey][]string{}
	for _, d := range failed {
		of[prKey{d.Repo, d.Number}] = append(of[prKey{d.Repo, d.Number}], d.Environment)
	}
	return of, nil
}
