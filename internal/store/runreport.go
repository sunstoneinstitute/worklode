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
// that went wrong, then what the next run picks up by itself.
var parkOrder = []model.ParkReason{model.ParkDeploy, model.ParkReview, model.ParkMergeOff, model.ParkBlocked,
	model.ParkChecks, model.ParkConflict, model.ParkClosed, model.ParkTaken, model.ParkCrashed, model.ParkUnsaved, model.ParkNoChange,
	model.ParkTaskBudget, model.ParkOutage, model.ParkBudget, model.ParkStopped}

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

	rep := &model.RunReport{NeedsYou: []model.RunReportItem{}, Landed: []model.RunReportItem{}, Underway: []model.RunReportItem{}}
	for _, a := range run.Attempts {
		item := model.RunReportItem{
			Task: a.Task, Title: a.TaskTitle, State: a.State, Reason: a.ParkReason, Note: a.Note,
			PRNumber: a.PRNumber, Repo: a.Repo, SavedAt: a.SavedAt, SpentMicros: a.SpentMicros,
			UnconfirmedMicros: a.UnconfirmedMicros,
		}
		switch where := reportList(a, states[a.Task]); where {
		case "landed":
			item.State, item.Reason = model.AttemptLanded, ""
			rep.Landed = append(rep.Landed, item)
		case "needs-you":
			rep.NeedsYou = append(rep.NeedsYou, item)
		case "underway":
			rep.Underway = append(rep.Underway, item)
		}
	}
	slices.SortStableFunc(rep.NeedsYou, func(a, b model.RunReportItem) int {
		return cmp.Compare(slices.Index(parkOrder, a.Reason), slices.Index(parkOrder, b.Reason))
	})

	left, err := eligibleForRun(ctx, s.db, run.ID, run.Limits)
	if err != nil {
		return nil, err
	}
	rep.LeftOver = len(left)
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
