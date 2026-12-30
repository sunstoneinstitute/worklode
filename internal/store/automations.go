package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/automations"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/workflow"
)

// ErrTaskMoved means the task changed state again after the transition an
// automation reacts to (WL-REQ-156 calls that stale).
var ErrTaskMoved = errors.New("the task has moved since the event")

// ErrAutomationChanged means the automation, or one before it in the list, was
// removed, edited or moved after the transition it reacts to, for example while
// the model was asked.
var ErrAutomationChanged = errors.New("the automations have changed since the event")

// AutomationFacts reads what one pass evaluates (WL-REQ-156 step 2): the
// automations of the task's project that apply to the transition eventID
// recorded, and the task's facts. The list is empty when there is nothing to
// evaluate: the task is deleted, gone or renamed, or its project has no
// automation that applies. changed says the list was cut short at an automation
// that is not as it was at the transition (unchangedSince). A project that
// chose no workflows costs the one read that finds that out.
func (s *Store) AutomationFacts(ctx context.Context, taskID string, eventID int64) (list []model.Automation, changed bool, f automations.Facts, err error) {
	f.ID = taskID
	var project, override string
	var raw []byte
	err = s.db.QueryRowContext(ctx,
		`SELECT p.id, p.workflows, t.title, t.kind, t.state, t.body, coalesce(t.workflow, '')
		   FROM tasks t JOIN projects p ON p.id = t.project_id
		  WHERE t.id = $1 AND t.deleted_at IS NULL AND p.workflows ? 'automations'`,
		taskID).Scan(&project, &raw, &f.Title, &f.Kind, &f.State, &f.Body, &override)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, f, nil
	}
	if err != nil {
		return nil, false, f, fmt.Errorf("automations for task %s: %w", taskID, err)
	}
	pw, err := decodeWorkflows(project, raw)
	if err != nil {
		return nil, false, f, err
	}
	f.Workflow = workflow.Resolve(pw, override).Name
	list, changed, err = automationsInForce(ctx, s.db, project, pw.Automations, eventID)
	if err != nil || len(list) == 0 {
		return nil, changed, f, err
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT coalesce(change->>'old', ''), change->>'new', at FROM state_log
		  WHERE entity_kind = 'task' AND entity_id = $1 AND change->>'field' = 'state'
		  ORDER BY at DESC, id DESC LIMIT $2`, taskID, automations.MaxLogEntries)
	if err != nil {
		return nil, false, f, fmt.Errorf("latest state changes of task %s: %w", taskID, err)
	}
	f.StateLog, err = collectRows(rows, "latest state changes of task "+taskID, func(r rowScanner) (automations.LogEntry, error) {
		var e automations.LogEntry
		err := r.Scan(&e.From, &e.To, &e.At)
		return e, err
	})
	return list, changed, f, err
}

// automationsInForce reads which of the project's automations, now, may answer
// event eventID. A new subscriber replays the whole log (WL-REQ-107) and a
// stalled one catches up on it, so without this an automation written today
// would act on every task that has rested in its trigger state since before.
// The first write after the event carries the object it replaced, which is the
// one the event happened under.
func automationsInForce(ctx context.Context, db queryer, project string, now []model.Automation, eventID int64) (list []model.Automation, changed bool, err error) {
	var raw []byte
	err = db.QueryRowContext(ctx,
		`SELECT payload->'previous' FROM events
		  WHERE id > $1 AND type = $2 AND payload->>'project' = $3
		  ORDER BY id LIMIT 1`, eventID, TypeProjectWorkflowsSet, project).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return now, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("automations of project %s at event %d: %w", project, eventID, err)
	}
	var then model.ProjectWorkflows
	if err := json.Unmarshal(raw, &then); err != nil {
		return nil, false, fmt.Errorf("automations of project %s at event %d: %w", project, eventID, err)
	}
	list, changed = unchangedSince(then.Automations, now)
	return list, changed, nil
}

// unchangedSince lists the automations of then up to the first that now has
// not got in the same place, not counting the ones written since. It stops
// there, and says so, because the order is a priority: with an automation
// edited, removed or moved, the next one down would act in its stead, which
// nobody asked for.
func unchangedSince(then, now []model.Automation) (list []model.Automation, changed bool) {
	kept := slices.DeleteFunc(slices.Clone(now), func(a model.Automation) bool { return !hasAutomation(then, a) })
	for i, a := range then {
		if i == len(kept) || !reflect.DeepEqual(a, kept[i]) {
			return then[:i], true
		}
	}
	return then, false
}

func hasAutomation(list []model.Automation, a model.Automation) bool {
	return slices.ContainsFunc(list, func(b model.Automation) bool { return reflect.DeepEqual(a, b) })
}

// MoveByAutomation makes the state change automation a asks for, inside the
// transaction of its wl:AutomationFired event eventID (WL-REQ-156). trigger is
// the wl:TaskTransitioned event that moved the task into from.
//
// The task is judged as it is now, under its row lock. ErrTaskMoved says it
// left the state trigger put it in, even if it has come back since: that
// return has an event of its own. ErrAutomationChanged says a is not in force
// for trigger any more. ErrNotFound says the task is deleted or
// renamed. ErrBadTransition covers every refusal: the guard's, and those that
// a person making the same move meets outside the guard.
func MoveByAutomation(tx *sql.Tx, now time.Time, trigger Event, a model.Automation, taskID, from, to string, eventID int64) error {
	logID, err := transitionLogID(trigger)
	if err != nil {
		return err
	}
	var project, state, kind, assignee string
	err = tx.QueryRow(
		`SELECT project_id, state, kind, coalesce(assignee, '') FROM tasks
		  WHERE id = $1 AND deleted_at IS NULL FOR NO KEY UPDATE`, taskID).Scan(&project, &state, &kind, &assignee)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("task %s: %w", taskID, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("lock task %s: %w", taskID, err)
	}
	var latest int64
	if err := tx.QueryRow(
		`SELECT coalesce(max(id), 0) FROM state_log
		  WHERE entity_kind = 'task' AND entity_id = $1 AND change->>'field' = 'state'`, taskID).Scan(&latest); err != nil {
		return fmt.Errorf("latest state change of task %s: %w", taskID, err)
	}
	if state != from || latest > logID {
		return fmt.Errorf("task %s, now %s: %w", taskID, state, ErrTaskMoved)
	}
	var raw []byte
	if err := tx.QueryRow(`SELECT workflows FROM projects WHERE id = $1`, project).Scan(&raw); err != nil {
		return fmt.Errorf("automations of project %s: %w", project, err)
	}
	pw, err := decodeWorkflows(project, raw)
	if err != nil {
		return err
	}
	if pw == nil {
		pw = &model.ProjectWorkflows{}
	}
	inForce, _, err := automationsInForce(context.Background(), tx, project, pw.Automations, trigger.ID)
	if err != nil {
		return err
	}
	if !hasAutomation(inForce, a) {
		return fmt.Errorf("automation %s of project %s: %w", a.Name, project, ErrAutomationChanged)
	}

	if to == "in_progress" {
		if err := checkAutomationStart(tx, taskID, kind, assignee); err != nil {
			return err
		}
	}
	if err := checkAutomationMove(tx, taskID, from, to); err != nil {
		return err
	}
	if err := Transition(tx, now, taskID, from, to, eventID); err != nil {
		return err
	}
	// The lease ends with the move, as it does when a person makes it
	// (WL-REQ-136), unless the work goes on or into review.
	if to != "in_progress" && to != "in_review" {
		if err := CloseActiveLease(tx, now, taskID); err != nil {
			return err
		}
	}
	// A reopen voids the previous delivery, as POST /tasks/{id}/reopen does.
	if to == "ready" && deliveredStateSet[from] {
		return ClearTaskCommits(tx, taskID)
	}
	return nil
}

// checkAutomationMove refuses the moves the guard lets through but no person
// can make by hand, or should not make unasked.
func checkAutomationMove(tx *sql.Tx, taskID, from, to string) error {
	// A parent's state follows its children (WL-REQ-90). What is left is what
	// a person may do to one: abandon it, or reopen it.
	if to != "abandoned" && !deliveredStateSet[from] {
		container, err := hasChildren(tx, taskID)
		if err != nil {
			return err
		}
		if container {
			return fmt.Errorf("task %s has children: its state follows them, so no automation moves it %s -> %s: %w",
				taskID, from, to, ErrBadTransition)
		}
	}
	if to == "completed" {
		var open bool
		if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM reviews WHERE task_id = $1 AND closed_at IS NULL)`,
			taskID).Scan(&open); err != nil {
			return fmt.Errorf("open review of task %s: %w", taskID, err)
		}
		if open {
			return fmt.Errorf("task %s has an open change review, so no automation completes it: %w", taskID, ErrBadTransition)
		}
	}
	return nil
}

// checkAutomationStart refuses putting a task in progress that nobody is working
// on. In progress, a task is held by a lease or by its assignee, and an
// automation takes no lease: with neither, claim, stop and the lease sweeper all
// leave the task alone for good. A task that comes back from review has the
// lease it went there with. The rest is what Claim refuses.
func checkAutomationStart(tx *sql.Tx, taskID, kind, assignee string) error {
	policy, err := taskKindPolicy(kind)
	if err != nil {
		return err
	}
	if !policy.Claimable {
		return fmt.Errorf("task %s is a %s, so no automation starts it: %w", taskID, kind, ErrBadTransition)
	}
	if assignee == "" {
		leased, err := hasActiveLease(tx, taskID)
		if err != nil {
			return err
		}
		if !leased {
			return fmt.Errorf("task %s has no assignee and nobody has claimed it, so no automation starts it: %w", taskID, ErrBadTransition)
		}
	}
	blocked, err := IsBlocked(tx, taskID)
	if err != nil {
		return err
	}
	if blocked {
		return fmt.Errorf("task %s is blocked, so no automation starts it: %w", taskID, ErrBadTransition)
	}
	return nil
}

// transitionLogID reads the state_log id recordTaskTransitioned put in the
// event's external id. Those ids rise with every change of one task, because
// each is taken under the task's row lock.
func transitionLogID(ev Event) (int64, error) {
	id, err := strconv.ParseInt(ev.ExternalID[strings.LastIndexByte(ev.ExternalID, ':')+1:], 10, 64)
	if ev.Type != typeTaskTransitioned || err != nil {
		return 0, fmt.Errorf("event %d (%s) does not name the state change it records", ev.ID, ev.Type)
	}
	return id, nil
}
