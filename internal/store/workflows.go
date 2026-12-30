package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/workflow"
)

// TypeProjectWorkflowsSet is events.type of an accepted write of a project's
// workflows (WL-REQ-151).
const TypeProjectWorkflowsSet = "project.workflows_set"

// OpenWorkflowReview returns the id of the open task reviewing a workflow change
// of the project, or "" (WL-REQ-1617). The task's own provenance says so: it was
// minted for a project.workflows_set event, which retention keeps as long as the
// task refers to it.
func (s *Store) OpenWorkflowReview(ctx context.Context, projectID string) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx,
		`SELECT t.id FROM tasks t JOIN events e ON e.id = t.informed_by
		  WHERE t.project_id = $1 AND t.kind = 'review' AND e.type = $2
		    AND t.deleted_at IS NULL AND NOT `+taskClosed("t")+`
		  ORDER BY t.created_at, t.id LIMIT 1`, projectID, TypeProjectWorkflowsSet).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("open workflow review of project %s: %w", projectID, err)
	}
	return id, nil
}

// WorkflowTasks lists the open tasks of the project that workflow.Warnings can
// say something about: those in a delivery state and those that name a workflow
// of their own.
func (s *Store) WorkflowTasks(ctx context.Context, projectID string) ([]model.Task, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT t.id, t.state, coalesce(t.workflow, '') FROM tasks t
		  WHERE t.project_id = $1 AND t.deleted_at IS NULL
		    AND (t.workflow IS NOT NULL OR `+deliveryRank("t.state")+` > 0)
		    AND NOT `+taskClosed("t")+`
		  ORDER BY t.created_at, t.id`, projectID)
	if err != nil {
		return nil, fmt.Errorf("open tasks of project %s: %w", projectID, err)
	}
	return collectRows(rows, "open tasks of project "+projectID, func(r rowScanner) (model.Task, error) {
		var t model.Task
		err := r.Scan(&t.ID, &t.State, &t.Workflow)
		return t, err
	})
}

// decodeWorkflows reads a projects.workflows value; nil for NULL.
func decodeWorkflows(projectID string, raw []byte) (*model.ProjectWorkflows, error) {
	if raw == nil {
		return nil, nil
	}
	var pw model.ProjectWorkflows
	if err := json.Unmarshal(raw, &pw); err != nil {
		return nil, fmt.Errorf("unmarshal workflows of project %s: %w", projectID, err)
	}
	return &pw, nil
}

// GoverningWorkflow resolves the workflow governing taskID (WL-REQ-147) inside
// the caller's transaction: the task's override, else its project's default,
// else the built-in one.
func GoverningWorkflow(tx *sql.Tx, taskID string) (workflow.Governing, error) {
	var project, override string
	var raw []byte
	err := tx.QueryRow(
		`SELECT p.id, coalesce(t.workflow, ''), p.workflows
		   FROM tasks t JOIN projects p ON p.id = t.project_id WHERE t.id = $1`,
		taskID).Scan(&project, &override, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return workflow.Governing{}, fmt.Errorf("task %s: %w", taskID, ErrNotFound)
	}
	if err != nil {
		return workflow.Governing{}, fmt.Errorf("workflow of task %s: %w", taskID, err)
	}
	pw, err := decodeWorkflows(project, raw)
	if err != nil {
		return workflow.Governing{}, err
	}
	return workflow.Resolve(pw, override), nil
}

// undeclaredTransition is the refusal of an edge g, which governs taskID, lacks.
func undeclaredTransition(tx *sql.Tx, g workflow.Governing, taskID, from, to string) error {
	e := &UndeclaredTransitionError{Task: taskID, From: from, To: to, Workflow: g.Name, OnceStarted: g.Declares("in_progress", to)}
	if err := tx.QueryRow(`SELECT project_id FROM tasks WHERE id = $1`, taskID).Scan(&e.Project); err != nil {
		return fmt.Errorf("project of task %s: %w", taskID, err)
	}
	return e
}

// ProjectWorkflows returns the project's stored workflows and automations, nil
// when it chose nothing and runs the built-in workflow (WL-REQ-148).
func (s *Store) ProjectWorkflows(ctx context.Context, projectID string) (*model.ProjectWorkflows, error) {
	var raw []byte
	err := s.db.QueryRowContext(ctx, `SELECT workflows FROM projects WHERE id = $1`, projectID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("project %s: %w", projectID, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("workflows of project %s: %w", projectID, err)
	}
	return decodeWorkflows(projectID, raw)
}

// GetProjectWorkflows is ProjectWorkflows with the implied built-in workflow
// spelled out for a project that chose nothing (WL-REQ-151).
func (s *Store) GetProjectWorkflows(ctx context.Context, projectID string) (model.ProjectWorkflows, error) {
	pw, err := s.ProjectWorkflows(ctx, projectID)
	if err != nil {
		return model.ProjectWorkflows{}, err
	}
	if pw == nil {
		return impliedWorkflows(), nil
	}
	return *pw, nil
}

func impliedWorkflows() model.ProjectWorkflows {
	return model.ProjectWorkflows{
		Default:   workflow.DefaultName,
		Workflows: map[string]model.Workflow{workflow.DefaultName: workflow.BuiltinWorkflow()},
	}
}

// lockProjectWorkflows reads the project's workflows holding its row with lock.
// A write of projects.workflows takes FOR NO KEY UPDATE and a write of
// tasks.workflow FOR SHARE, so an open task can never end up naming a workflow
// a concurrent write removed (WL-REQ-149). CreateTask holds the row already,
// through its id counter.
func lockProjectWorkflows(tx *sql.Tx, projectID, lock string) (*model.ProjectWorkflows, error) {
	var raw []byte
	err := tx.QueryRow(`SELECT workflows FROM projects WHERE id = $1 `+lock, projectID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("project %s: %w", projectID, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("lock workflows of project %s: %w", projectID, err)
	}
	return decodeWorkflows(projectID, raw)
}

// SetProjectWorkflows replaces the project's workflows and automations
// (WL-REQ-151) and returns what a read now answers. An object that breaks a
// rule of WL-REQ-149 or WL-REQ-1620 is ErrInvalidInput, and so is one that
// drops a workflow an open task names. The change is live when this commits
// and moves no task.
//
// An object that says what the built-in workflow already does is stored as
// NULL, so writing back what a read answered leaves the project as it was.
//
// The project.workflows_set event carries the new object, the previous one,
// the actor, and the names of the workflows that differ, for the review rule
// of WL-REQ-1617.
func (s *Store) SetProjectWorkflows(ctx context.Context, projectID string, pw model.ProjectWorkflows, actorID string) (model.ProjectWorkflows, error) {
	if err := workflow.Validate(pw); err != nil {
		return model.ProjectWorkflows{}, fmt.Errorf("%w: %w", err, ErrInvalidInput)
	}
	raw, err := json.Marshal(workflow.WithoutBuiltin(pw))
	if err != nil {
		return model.ProjectWorkflows{}, fmt.Errorf("marshal workflows of project %s: %w", projectID, err)
	}
	// Continue with what a read will decode, where an empty list is absent, so
	// writing the same object twice compares as no change.
	next, err := decodeWorkflows(projectID, raw)
	if err != nil {
		return model.ProjectWorkflows{}, err
	}
	pw = *next
	extID, err := randomExternalID()
	if err != nil {
		return model.ProjectWorkflows{}, err
	}
	// The previous object is known only under the lock, so apply adds the rest.
	payload, err := EventPayload(map[string]any{"project": projectID, "actor": actorID})
	if err != nil {
		return model.ProjectWorkflows{}, err
	}
	var column any
	if pw.Default != workflow.DefaultName || len(pw.Workflows) > 0 || len(pw.Automations) > 0 {
		column = string(raw)
	}
	_, _, err = s.RecordEvent(ctx, "cli", extID, TypeProjectWorkflowsSet, payload,
		func(tx *sql.Tx, eventID int64) error {
			stored, err := lockProjectWorkflows(tx, projectID, "FOR NO KEY UPDATE")
			if err != nil {
				return err
			}
			previous := workflow.WithoutBuiltin(impliedWorkflows())
			if stored != nil {
				previous = *stored
			}
			if err := checkRemovedWorkflows(tx, projectID, previous, pw); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE projects SET workflows = $2::jsonb WHERE id = $1`,
				projectID, column); err != nil {
				return fmt.Errorf("set workflows of project %s: %w", projectID, err)
			}
			return MergeEventPayload(tx, eventID, map[string]any{
				"workflows": pw,
				"previous":  previous,
				"changed":   nonNil(workflow.Compare(previous, pw).Workflows),
			})
		})
	if err != nil {
		return model.ProjectWorkflows{}, err
	}
	if column == nil {
		return impliedWorkflows(), nil
	}
	return pw, nil
}

// checkRemovedWorkflows refuses dropping a workflow an open task names, naming
// the tasks (WL-REQ-149). Closed tasks may dangle: a name that resolves to
// nothing means the project default (WL-REQ-147), so one reopened later does
// not hold up a write that never had that workflow to remove.
func checkRemovedWorkflows(tx *sql.Tx, projectID string, from, to model.ProjectWorkflows) error {
	var removed []string
	for name := range from.Workflows {
		if _, ok := to.Workflows[name]; !ok {
			removed = append(removed, name)
		}
	}
	if len(removed) == 0 {
		return nil
	}
	rows, err := tx.Query(
		`SELECT t.id || ' (' || t.workflow || ')' FROM tasks t
		  WHERE t.project_id = $1 AND t.workflow = ANY($2)
		    AND t.deleted_at IS NULL AND NOT `+taskClosed("t")+`
		  ORDER BY t.created_at, t.id`, projectID, removed)
	if err != nil {
		return fmt.Errorf("tasks naming a workflow of project %s: %w", projectID, err)
	}
	tasks, err := collectRows(rows, "tasks naming a removed workflow", scanString)
	if err != nil {
		return err
	}
	if len(tasks) > 0 {
		return fmt.Errorf("%w: %w", workflow.StillNamedError(tasks), ErrInvalidInput)
	}
	return nil
}

// checkTaskWorkflow refuses a tasks.workflow value that names neither the
// built-in workflow nor one of the project's (WL-REQ-149). "" is no override.
func checkTaskWorkflow(tx *sql.Tx, projectID, name string) error {
	if name == "" || name == workflow.DefaultName {
		return nil
	}
	pw, err := lockProjectWorkflows(tx, projectID, "FOR SHARE")
	if err != nil {
		return err
	}
	if pw != nil {
		if _, ok := pw.Workflows[name]; ok {
			return nil
		}
	}
	return fmt.Errorf("project %s has no workflow %q; `lode project workflow %s` lists the ones it has: %w",
		projectID, name, projectID, ErrInvalidInput)
}

// SetTaskWorkflow sets the task's own workflow (WL-REQ-147); "" clears it, so
// the project's default governs the task again. It locks the task before the
// project, the order a rename and a decomposition take them in.
func SetTaskWorkflow(tx *sql.Tx, now time.Time, taskID, name string) error {
	if err := LockTaskLines(tx, taskID); err != nil {
		return err
	}
	var project string
	err := tx.QueryRow(`SELECT project_id FROM tasks WHERE id = $1`, taskID).Scan(&project)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("task %s: %w", taskID, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("project of task %s: %w", taskID, err)
	}
	if err := checkTaskWorkflow(tx, project, name); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`UPDATE tasks SET workflow = $1, updated_at = $2 WHERE id = $3`,
		nullText(name), now.UTC(), taskID); err != nil {
		return fmt.Errorf("set workflow of task %s: %w", taskID, err)
	}
	return nil
}
