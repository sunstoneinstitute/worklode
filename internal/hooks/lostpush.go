package hooks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/store"
)

// pushLostAfter is how long the push of a merge may take after the merge was heard
// of. GitHub sends both within seconds, and sends neither again.
const pushLostAfter = 5 * time.Minute

// errPushCame is that a push arrived while it was being taken as lost.
var errPushCame = errors.New("the push has come")

// TakeLostPushes does what the push would have done for every merge into a default
// branch whose push did not come in time. The merge says all that is needed, so
// GitHub is not asked. A push that comes after all changes nothing any more. One that
// cannot be taken does not hold back the others.
func TakeLostPushes(ctx context.Context, st *store.Store, log *slog.Logger, m *Metrics) error {
	lost, err := st.LostPushes(ctx, st.Now().Add(-pushLostAfter))
	if err != nil {
		return err
	}
	var errs []error
	for _, p := range lost {
		switch taken, err := takeLostPush(ctx, st, p); {
		case errors.Is(err, errPushCame):
		case err != nil:
			m.lostPush("error")
			errs = append(errs, fmt.Errorf("push of %s#%d: %w", p.Repo, p.Number, err))
		case taken:
			m.lostPush("taken")
			log.Warn("no push has brought a merged pull request, so its merge counts as one",
				"repo", p.Repo, "number", p.Number, "sha", p.SHA, "merged_at", p.MergedAt)
		}
	}
	return errors.Join(errs...)
}

// takeLostPush records the push of p and applies it, once however often it is called.
func takeLostPush(ctx context.Context, st *store.Store, p store.LostPush) (taken bool, err error) {
	body, err := json.Marshal(map[string]any{
		"ref": "refs/heads/" + p.Branch, "after": p.SHA, "number": p.Number,
		"commits":    []any{map[string]any{"id": p.SHA, "message": p.Title}},
		"repository": map[string]any{"full_name": p.Repo, "default_branch": p.Branch},
	})
	if err != nil {
		return false, fmt.Errorf("encode push: %w", err)
	}
	_, taken, err = st.RecordEvent(ctx, "system", "lost-push:"+p.Repo+"@"+p.SHA, "push", body,
		markApplied(st, func(tx *sql.Tx, eventID int64) error { return applyLostPush(tx, st.Now(), p, eventID) }))
	if err == nil && !taken { // the merge was delivered once more
		err = st.Tx(ctx, func(tx *sql.Tx) error { return store.ForgetPush(tx, p.Repo, p.Number) })
	}
	return taken, err
}

func applyLostPush(tx *sql.Tx, now time.Time, p store.LostPush, eventID int64) error {
	known, err := store.MainIDForSHA(tx, p.Repo, p.SHA)
	if err != nil {
		return err
	}
	if known != nil {
		return errPushCame
	}
	if err := store.ForgetPush(tx, p.Repo, p.Number); err != nil {
		return err
	}
	tasks, err := store.TaskIDsForSHA(tx, p.Repo, p.SHA)
	if err != nil {
		return err
	}
	// The ids of main_commits are the order of the branch, and for good. Where the
	// branch has gone on, this commit cannot get its place any more: at the end, its
	// deployment would count as one of all that came after it. So its tasks land with
	// the next commit, which contains it.
	next, err := store.MainCommitAfter(tx, p.Repo, p.MergedAt)
	if err != nil {
		return err
	}
	if next != "" {
		for _, id := range tasks {
			if err := store.InsertTaskCommit(tx, store.TaskCommit{TaskID: id, Repo: p.Repo, SHA: next, Source: "pr", SeenAt: now}); err != nil {
				return err
			}
		}
		return resolveTasks(tx, now, p.Repo, eventID, tasks)
	}
	mainID, err := store.AppendMainCommit(tx, p.Repo, p.SHA, p.MergedAt)
	if err != nil {
		return err
	}
	environments, err := store.DeployedEnvironments(tx, p.Repo, p.SHA)
	if err != nil {
		return err
	}
	for _, env := range environments {
		if err := store.BumpEnvDeployGH(tx, now, p.Repo, env, mainID); err != nil {
			return err
		}
		covered, err := tasksDeployed(tx, p.Repo, env)
		if err != nil {
			return err
		}
		tasks = append(tasks, covered...)
	}
	return resolveTasks(tx, now, p.Repo, eventID, tasks)
}
