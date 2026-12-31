package hooks

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// applyDeploymentStatus records how a GitHub deployment ended. A success is the
// gh-side watermark for the normalized environment, and advances every task covered
// by the new confirmed frontier. A failure moves nothing: it is kept for the people
// who read what became of the change (WL-REQ-1768), and named on the event.
func (a *applier) applyDeploymentStatus(tx *sql.Tx, eventID int64, repo string, body []byte) error {
	var p struct {
		DeploymentStatus struct {
			State     string    `json:"state"`
			CreatedAt time.Time `json:"created_at"`
		} `json:"deployment_status"`
		Deployment struct {
			Environment string `json:"environment"`
			SHA         string `json:"sha"`
		} `json:"deployment"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return fmt.Errorf("parse deployment_status payload: %w", err)
	}
	failed := p.DeploymentStatus.State == "failure" || p.DeploymentStatus.State == "error"
	if !failed && p.DeploymentStatus.State != "success" {
		return nil
	}
	env := model.NormalizeEnvironment(p.Deployment.Environment)
	if env == "" {
		return nil
	}
	now := a.st.Now()
	mainID, err := store.MainIDForSHA(tx, repo, p.Deployment.SHA)
	if err != nil {
		return err
	}
	sha := p.Deployment.SHA
	if mainID != nil { // a deploy branch has commits of its own
		if sha, err = store.MainSHAForID(tx, *mainID); err != nil {
			return err
		}
	}
	at := p.DeploymentStatus.CreatedAt
	if at.IsZero() {
		at = now
	}
	if err := store.RecordDeployResult(tx, store.DeployResult{Repo: repo, Environment: env, SHA: sha, Failed: failed, At: at}); err != nil {
		return err
	}
	a.metrics.deployment(env, failed)
	if failed {
		tasks, err := store.TaskIDsForSHA(tx, repo, sha)
		if err != nil {
			return err
		}
		fields := map[string]any{"deploy_failed": env}
		if len(tasks) > 0 {
			fields["tasks"] = tasks
		}
		return store.MergeEventPayload(tx, eventID, fields)
	}
	if mainID == nil {
		// The deployed sha has no main commit to anchor the watermark to. If its
		// push was lost, the result counts once the merge is taken for one
		// (applyLostPush). Otherwise it self-heals: the next deploy of this repo
		// carries a sha we have seen and re-establishes the frontier, which covers
		// this one too. Logged because a repo that drops every deploy is otherwise
		// indistinguishable from one that never deploys.
		a.log.Info("deployment_status moves nothing: unknown sha",
			"repo", repo, "environment", env, "sha", p.Deployment.SHA)
		return nil
	}
	if err := store.BumpEnvDeployGH(tx, now, repo, env, *mainID); err != nil {
		return err
	}
	return resolveFrontier(tx, now, repo, env, eventID)
}

// resolveFrontier re-reads the confirmed frontier for repo/env and resolves
// every task at or below it. Shared with the Flux handler.
func resolveFrontier(tx *sql.Tx, now time.Time, repo, env string, eventID int64) error {
	tasks, err := tasksDeployed(tx, repo, env)
	if err != nil {
		return err
	}
	return resolveTasks(tx, now, repo, eventID, tasks)
}

// tasksDeployed lists the tasks at or below the confirmed frontier for repo/env whose
// state can still advance.
func tasksDeployed(tx *sql.Tx, repo, env string) ([]string, error) {
	frontier, err := store.ConfirmedFrontier(tx, repo, env)
	if err != nil || frontier == nil {
		return nil, err
	}
	return store.TasksBelowFrontier(tx, repo, *frontier)
}

// resolveTasksBelow resolves the delivery state of every task whose work is
// at or below frontier in repo. The release handler calls it with the
// release's own frontier.
func resolveTasksBelow(tx *sql.Tx, now time.Time, repo string, frontier, eventID int64) error {
	tasks, err := store.TasksBelowFrontier(tx, repo, frontier)
	if err != nil {
		return err
	}
	return resolveTasks(tx, now, repo, eventID, tasks)
}
