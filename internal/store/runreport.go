package store

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// parkOrder is how soon a person should look at what a run left, most urgent
// first: a broken deploy, then a change that waits only for them, then work
// that went wrong, then what waits for another task, then what the next run
// picks up by itself.
var parkOrder = []model.ParkReason{model.ParkDeploy, model.ParkReview, model.ParkMergeOff, model.ParkBlocked,
	model.ParkChecks, model.ParkConflict, model.ParkClosed, model.ParkTaken, model.ParkCrashed, model.ParkUnsaved, model.ParkNoChange,
	model.ParkTaskBudget, model.ParkWaits, model.ParkOutage, model.ParkBudget, model.ParkStopped}

// RunReport is the morning report, worked out from the run's rows and where
// its tasks are now (WL-SPEC-86). A task a person has dealt with since is not
// listed as needing them: one that has merged is listed as landed, and one
// that was abandoned, completed or deleted is left out.
func (s *Store) RunReport(ctx context.Context, runID int64) (*model.RunReport, error) {
	run, err := s.GetRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(run.Attempts))
	for i, a := range run.Attempts {
		ids[i] = a.Task
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, CASE WHEN deleted_at IS NULL THEN state ELSE 'deleted' END FROM tasks WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("tasks of run %d: %w", runID, err)
	}
	type taskState struct{ id, state string }
	found, err := collectRows(rows, "tasks of a run", func(r rowScanner) (t taskState, err error) {
		err = r.Scan(&t.id, &t.state)
		return t, err
	})
	if err != nil {
		return nil, err
	}
	states := make(map[string]string, len(found))
	for _, t := range found {
		states[t.id] = t.state
	}

	pulls := make([]string, len(run.Attempts))
	for i, a := range run.Attempts {
		pulls[i] = prKey{a.Repo, a.PRNumber}.String()
	}
	anyway, err := mergedAnyway(ctx, s.db, pulls)
	if err != nil {
		return nil, err
	}
	failed, err := s.failedDeploysByPull(ctx)
	if err != nil {
		return nil, err
	}

	rep := &model.RunReport{NeedsYou: []model.RunReportItem{}, Landed: []model.RunReportItem{}, Underway: []model.RunReportItem{}}
	for _, a := range run.Attempts {
		item := model.RunReportItem{
			Task: a.Task, Title: a.TaskTitle, State: a.State, Reason: a.ParkReason, Note: a.Note,
			PRNumber: a.PRNumber, Repo: a.Repo, Branch: a.Branch, SavedAt: a.SavedAt, SpentMicros: a.SpentMicros,
			UnconfirmedMicros: a.UnconfirmedMicros, WaitsFor: a.MergeOrder.WaitsFor, Gate: a.Gate,
			DeployFailed: failed[prKey{a.Repo, a.PRNumber}],
		}
		if g := anyway[prKey{a.Repo, a.PRNumber}]; g != nil {
			item.Gate = g
		}
		where := reportList(a, states[a.Task])
		if len(item.DeployFailed) > 0 && a.ParkReason != model.ParkDeploy && (where == "landed" || where == "needs-you") {
			// Its note is about what it waited for before it merged.
			where, item.Reason, item.Note = "deploy-failed", model.ParkDeploy, ""
		}
		switch where {
		case "landed":
			if a.State == model.AttemptParked && a.ParkReason != model.ParkDeploy {
				item.Note = "" // it says what to do about a change that has not merged
				if a.SavedAt != "" {
					item.Note = "Work that may not have landed is in " + a.SavedAt + "."
				}
			}
			item.State, item.Reason = model.AttemptLanded, ""
			rep.Landed = append(rep.Landed, item)
		case "needs-you", "deploy-failed":
			rep.NeedsYou = append(rep.NeedsYou, item)
		case "underway":
			rep.Underway = append(rep.Underway, item)
		}
	}
	slices.SortStableFunc(rep.NeedsYou, func(a, b model.RunReportItem) int {
		return cmp.Compare(slices.Index(parkOrder, a.Reason), slices.Index(parkOrder, b.Reason))
	})

	left, err := eligibleForRun(ctx, s.db, takesOf(run))
	if err != nil {
		return nil, err
	}
	rep.LeftOver = len(left)
	if rep.NotTaken, err = s.namedNotTaken(ctx, run); err != nil {
		return nil, err
	}
	if rep.StillOpen, err = s.leftBefore(ctx, run, failed); err != nil {
		return nil, err
	}
	run.Attempts = nil
	rep.Run = *run
	return rep, nil
}

// reportList names the list an attempt belongs in, given its task's state
// now, or "" for none.
func reportList(a model.RunAttempt, task string) string {
	deployed := task == "deployed_dev" || task == "deployed_prod" || task == "released"
	switch {
	case a.State == model.AttemptLanded, deployed:
		return "landed"
	case a.State != model.AttemptParked:
		return "underway"
	case task == "abandoned" || task == "completed" || task == "deleted":
		return ""
	case task == "merged" && a.ParkReason != model.ParkDeploy:
		return "landed"
	}
	return "needs-you"
}

// namedNotTaken says of each task the person named, and the run never took,
// why. The reason is the one that holds now: in the night it may have been
// another. A task the run may still take is left out.
func (s *Store) namedNotTaken(ctx context.Context, run *model.Run) ([]model.RunLeftOut, error) {
	out := []model.RunLeftOut{}
	if len(run.Limits.Tasks) == 0 {
		return out, nil
	}
	cands, err := runCandidates(ctx, s.db, takesOf(run), "")
	if err != nil {
		return nil, err
	}
	for _, task := range run.Limits.Tasks {
		if slices.ContainsFunc(run.Attempts, func(a model.RunAttempt) bool { return a.Task == task }) {
			continue
		}
		reason := "it is deleted, or in another project now"
		if i := slices.IndexFunc(cands, func(c runCandidate) bool { return c.Task.ID == task }); i >= 0 {
			reason = cands[i].why()
			if reason == "" && run.State == model.RunEnded {
				reason = "the run ended before it got to it"
			}
		}
		if reason != "" {
			out = append(out, model.RunLeftOut{Task: task, Reason: reason})
		}
	}
	return out, nil
}

// leftBefore lists what the runs before this one left to a person in its
// projects, as long as nobody has seen to it: nobody has claimed or been given
// the task, no later run has tried it, and it is not done. A review that asks for
// changes is not somebody seeing to it. What the next run goes on with unasked is
// not a person's. A change whose deployment failed is not done.
func (s *Store) leftBefore(ctx context.Context, run *model.Run, failed map[prKey][]string) ([]model.RunLeftBefore, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT a.run_id, a.task_id, a.state, a.park_reason, t.state, a.repo, a.pr_number
		   FROM run_attempts a JOIN tasks t ON t.id = a.task_id
		  WHERE a.run_id < $1 AND a.state = 'parked' AND t.project_id = ANY ($2) AND t.deleted_at IS NULL
		    AND NOT (a.park_reason IN (`+nextRunGoesOn+`) AND a.pr_number = 0)
		    AND coalesce(t.assignee, '') = '' AND (t.state <> 'in_progress' OR `+sentBackInWorklode+`)
		    AND NOT EXISTS (SELECT 1 FROM run_attempts later WHERE later.task_id = a.task_id AND later.id > a.id)
		    AND NOT EXISTS (SELECT 1 FROM leases l WHERE l.task_id = a.task_id AND l.id > a.lease_id)
		  ORDER BY a.run_id, a.id`, run.ID, run.Limits.Projects)
	if err != nil {
		return nil, fmt.Errorf("tasks left before run %d: %w", run.ID, err)
	}
	type leftTask struct {
		model.RunLeftBefore
		attempt model.RunAttempt
		state   string
	}
	found, err := collectRows(rows, "tasks earlier runs left", func(r rowScanner) (l leftTask, err error) {
		err = r.Scan(&l.Run, &l.Task, &l.attempt.State, &l.attempt.ParkReason, &l.state, &l.attempt.Repo, &l.attempt.PRNumber)
		return l, err
	})
	if err != nil {
		return nil, err
	}
	out := []model.RunLeftBefore{}
	for _, l := range found {
		where := reportList(l.attempt, l.state)
		if where == "needs-you" || where == "landed" && len(failed[prKey{l.attempt.Repo, l.attempt.PRNumber}]) > 0 {
			out = append(out, l.RunLeftBefore)
		}
	}
	return out, nil
}
