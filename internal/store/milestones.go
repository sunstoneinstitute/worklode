// milestones.go implements WL-REQ-120's milestone: one ordered container in
// a project, holding tasks and deliverables. A milestone stores identity,
// title and ordering only — its progress is a query over its children
// (milestone_progress.go), never a column.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/refkind"
)

// milestoneSeqKind is the milestone's row key in project_entity_seq and the
// type segment of its id (WL-REQ-122's COW-MILE-2).
const milestoneSeqKind = refkind.MILE

// maxMilestoneTitle bounds a title in runes, matching a deliverable's name.
// It keeps a stray paste out of the row and out of a list cell; WL-REQ-120 puts
// no length on the field itself.
const maxMilestoneTitle = 200

// milestoneColumns is the list scanMilestone reads, in order.
const milestoneColumns = `id, project_id, title, position, COALESCE(due_on::text, ''), created_by, created_at, updated_at`

// CreateMilestone allocates the next <KEY>-MILE-<n> id from the project's
// MILE counter and inserts the milestone inside the given transaction. Like
// CreateDeliverable it is meant to be called from a RecordEvent apply
// callback with the store's clock as now. position 0 appends after the
// project's current last position. A blank or over-long title is
// ErrInvalidInput and an unknown project ErrNotFound, both checked before
// the id is allocated so a rejected input never burns an ordinal.
func CreateMilestone(tx *sql.Tx, now time.Time, projectID, title string, position int, createdBy string) (*model.Milestone, error) {
	title = strings.TrimSpace(title)
	switch {
	case title == "":
		return nil, fmt.Errorf("milestone title is empty: %w", ErrInvalidInput)
	case utf8.RuneCountInString(title) > maxMilestoneTitle:
		return nil, fmt.Errorf("milestone title is too long: %w", ErrInvalidInput)
	case position < 0:
		return nil, fmt.Errorf("milestone position is negative: %w", ErrInvalidInput)
	}

	if err := requireOpenProject(tx, projectID); err != nil {
		return nil, err
	}
	var key string
	if err := tx.QueryRow(`SELECT key FROM projects WHERE id = $1`, projectID).Scan(&key); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("project %s: %w", projectID, ErrNotFound)
		}
		return nil, fmt.Errorf("look up project %s: %w", projectID, err)
	}

	if position == 0 {
		// Resolved in the same transaction as the insert, so two concurrent
		// appends cannot both read the same last position.
		if err := tx.QueryRow(
			`SELECT COALESCE(MAX(position), 0) + 1 FROM milestones WHERE project_id = $1`,
			projectID,
		).Scan(&position); err != nil {
			return nil, fmt.Errorf("resolve milestone position for %s: %w", projectID, err)
		}
	}

	// The upsert both creates the counter row on a project's first milestone
	// (next = 2, ordinal 1) and advances it afterwards, holding the row lock
	// for the rest of the transaction so two concurrent creates cannot draw
	// the same ordinal.
	var n int64
	if err := tx.QueryRow(
		`INSERT INTO project_entity_seq (project_id, kind, next) VALUES ($1, $2, 2)
		 ON CONFLICT (project_id, kind) DO UPDATE SET next = project_entity_seq.next + 1
		 RETURNING next - 1`,
		projectID, milestoneSeqKind,
	).Scan(&n); err != nil {
		return nil, fmt.Errorf("allocate milestone id: %w", err)
	}

	ts := now.UTC().Truncate(time.Second)
	var creator sql.NullString
	if createdBy != "" {
		creator = sql.NullString{String: createdBy, Valid: true}
	}
	m := &model.Milestone{
		ID:        fmt.Sprintf("%s-%s-%d", key, milestoneSeqKind, n),
		Project:   projectID,
		Title:     model.Markdown(title),
		Position:  position,
		CreatedBy: createdBy,
		CreatedAt: ts,
		UpdatedAt: ts,
	}
	if _, err := tx.Exec(
		`INSERT INTO milestones (id, project_id, title, position, created_by, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		m.ID, m.Project, m.Title, m.Position, creator, m.CreatedAt, m.UpdatedAt,
	); err != nil {
		return nil, fmt.Errorf("insert milestone %s: %w", m.ID, err)
	}
	return m, deriveNodeRefs(tx, "milestone", m.ID, nil)
}

// scanMilestone reads one row selected with milestoneColumns. Progress is not
// in the row — it is derived by the callers below and by nothing else.
func scanMilestone(row rowScanner) (*model.Milestone, error) {
	var m model.Milestone
	var createdBy sql.NullString
	if err := row.Scan(&m.ID, &m.Project, &m.Title, &m.Position, &m.DueOn,
		&createdBy, &m.CreatedAt, &m.UpdatedAt); err != nil {
		return nil, err
	}
	m.CreatedBy = createdBy.String
	m.CreatedAt = m.CreatedAt.UTC()
	m.UpdatedAt = m.UpdatedAt.UTC()
	return &m, nil
}

// ListMilestones returns a project's milestones ordered by position then id,
// each with derived progress. An unknown project yields an empty slice, not
// an error — callers that need the project to exist load it first, as
// ListDeliverables' callers do.
//
// The children come back in two bulk queries, one per kind, grouped in Go:
// the alternative is a query per milestone, and a milestone's progress is
// only ever read as part of a list.
func (s *Store) ListMilestones(ctx context.Context, projectID string) ([]model.Milestone, error) {
	what := "list milestones for " + projectID
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+milestoneColumns+` FROM milestones WHERE project_id = $1
		 ORDER BY position, id`, projectID)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	out, err := collectRows(rows, what, byValue(scanMilestone))
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return []model.Milestone{}, nil
	}

	taskStates, err := s.milestoneTaskStates(ctx, projectID)
	if err != nil {
		return nil, err
	}
	deliverableStates, err := s.milestoneDeliverableStates(ctx, projectID)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Progress = ComputeMilestoneProgress(
			taskStates[out[i].ID], deliverableStates[out[i].ID])
	}
	return out, nil
}

// milestoneTaskStates reads the states of every attached task in a project,
// keyed by milestone. A tombstoned task is out of the counts for the reason
// it is out of every listing (WL-REQ-117).
func (s *Store) milestoneTaskStates(ctx context.Context, projectID string) (map[string][]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT milestone_id, state FROM tasks
		  WHERE project_id = $1 AND milestone_id IS NOT NULL AND deleted_at IS NULL`, projectID)
	if err != nil {
		return nil, fmt.Errorf("milestone task states for %s: %w", projectID, err)
	}
	return groupRows(rows, "milestone task states for "+projectID,
		func(r rowScanner) (string, string, error) {
			var milestoneID, state string
			err := r.Scan(&milestoneID, &state)
			return milestoneID, state, err
		})
}

// milestoneDeliverableStates reads the reported state of every attached
// deliverable in a project, keyed by milestone. It goes through the
// deliverable projection rather than joining artifact_evidence itself, so
// "the newest fact reported about the declared address" has one spelling.
func (s *Store) milestoneDeliverableStates(ctx context.Context, projectID string) (map[string][]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+deliverableSelect+` `+deliverableFrom+`
		  WHERE project_id = $1 AND milestone_id IS NOT NULL`, projectID)
	if err != nil {
		return nil, fmt.Errorf("milestone deliverable states for %s: %w", projectID, err)
	}
	return groupRows(rows, "milestone deliverable states for "+projectID,
		func(r rowScanner) (string, string, error) {
			d, err := scanDeliverable(r)
			if err != nil {
				return "", "", err
			}
			return d.Milestone, d.ReportedState, nil
		})
}

// GetMilestone returns one milestone with its tasks, its deliverables, and
// the progress derived from exactly those children. ErrNotFound when the id
// names no milestone.
func (s *Store) GetMilestone(ctx context.Context, id string) (*model.MilestoneDetail, error) {
	m, err := scanMilestone(s.db.QueryRowContext(ctx,
		`SELECT `+milestoneColumns+` FROM milestones WHERE id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		if to, ok := s.renamedTo(ctx, "milestone", id); ok {
			return s.GetMilestone(ctx, to)
		}
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get milestone %s: %w", id, err)
	}
	detail := &model.MilestoneDetail{Milestone: *m}

	if detail.Tasks, err = s.milestoneTasks(ctx, id); err != nil {
		return nil, err
	}
	what := "deliverables of milestone " + id
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+deliverableSelect+` `+deliverableFrom+`
		  WHERE milestone_id = $1 ORDER BY created_at, id`, id)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	if detail.Deliverables, err = collectRows(rows, what, byValue(scanDeliverable)); err != nil {
		return nil, err
	}

	taskStates := make([]string, len(detail.Tasks))
	for i, t := range detail.Tasks {
		taskStates[i] = t.State
	}
	deliverableStates := make([]string, len(detail.Deliverables))
	for i, d := range detail.Deliverables {
		deliverableStates[i] = d.ReportedState
	}
	detail.Progress = ComputeMilestoneProgress(taskStates, deliverableStates)
	detail.Tasks = nonNil(detail.Tasks)
	detail.Deliverables = nonNil(detail.Deliverables)
	return detail, nil
}

// milestoneTasks lists a milestone's live tasks in ListTasks' order, with the
// same derived closedness — the detail's task list has to look like every
// other task list.
func (s *Store) milestoneTasks(ctx context.Context, id string) ([]model.Task, error) {
	what := "tasks of milestone " + id
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+taskColumns+` FROM tasks
		  WHERE milestone_id = $1 AND deleted_at IS NULL`+taskListOrder("tasks"), id)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	out, err := collectRows(rows, what, byValue(scanTask))
	if err != nil {
		return nil, err
	}
	// A second query for the reason ListTasks gives: taskClosed binds aliases
	// that would collide with the column list above.
	ids := make([]string, len(out))
	for i, t := range out {
		ids[i] = t.ID
	}
	closed, err := s.ClosedTaskIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	for i := range out {
		out[i].Closed = closed[out[i].ID]
	}
	return out, nil
}

// ListMilestoneChildren returns every attached task and deliverable in a
// project, grouped by milestone id, in the same order and with the same
// derived fields their own listings carry. Work attached to no milestone is
// grouped nowhere, and an unknown project yields empty maps.
//
// This is the Milestones page's reader: one page shows every milestone with
// its children, and calling GetMilestone once per milestone would be a query
// per section. The shape matches ListMilestones' own — two bulk queries, one
// per kind, grouped in Go.
func (s *Store) ListMilestoneChildren(ctx context.Context, projectID string) (map[string][]model.Task, map[string][]model.Deliverable, error) {
	what := "milestone tasks for " + projectID
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+taskColumns+` FROM tasks
		  WHERE project_id = $1 AND milestone_id IS NOT NULL AND deleted_at IS NULL`+
			taskListOrder("tasks"), projectID)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", what, err)
	}
	tasks, err := groupRows(rows, what, func(r rowScanner) (string, model.Task, error) {
		t, err := scanTask(r)
		if err != nil {
			return "", model.Task{}, err
		}
		return t.Milestone, *t, nil
	})
	if err != nil {
		return nil, nil, err
	}

	// Closedness is derived, not stored, and taskClosed binds aliases that
	// would collide with the column list above — the same second query
	// ListTasks and milestoneTasks each run.
	var ids []string
	for _, list := range tasks {
		for _, t := range list {
			ids = append(ids, t.ID)
		}
	}
	closed, err := s.ClosedTaskIDs(ctx, ids)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", what, err)
	}
	for _, list := range tasks {
		for i := range list {
			list[i].Closed = closed[list[i].ID]
		}
	}

	what = "milestone deliverables for " + projectID
	rows, err = s.db.QueryContext(ctx,
		`SELECT `+deliverableSelect+` `+deliverableFrom+`
		  WHERE project_id = $1 AND milestone_id IS NOT NULL
		  ORDER BY created_at, id`, projectID)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", what, err)
	}
	deliverables, err := groupRows(rows, what, func(r rowScanner) (string, model.Deliverable, error) {
		d, err := scanDeliverable(r)
		if err != nil {
			return "", model.Deliverable{}, err
		}
		return d.Milestone, *d, nil
	})
	if err != nil {
		return nil, nil, err
	}
	return tasks, deliverables, nil
}

// DeleteMilestone removes one milestone inside the given transaction, called
// from a RecordEvent apply callback the way CreateMilestone is. It returns
// what the delete let go of: the row itself, the tasks it detached, the
// deliverables it deleted, and the references it dropped.
//
// This is a real delete, not WL-REQ-117's tombstone. That spec covers tasks and
// documents, whose rows carry history a hidden row keeps addressable; a
// milestone carries a title, a position, and progress derived from children
// that either survive it or are named in the returned record.
//
// A milestone that still holds tasks or deliverables is refused. `milestone_id`
// is ON DELETE SET NULL, so the delete would otherwise detach them silently,
// and the grouping is derivable from nothing else — not from project, state or
// dates — so a silent detach cannot be undone or even seen.
//
// cascade is the one override, and it is not symmetric. Deliverables are
// outputs of the milestone, so they go with it through DeleteDeliverable and
// its refusals. Tasks are work with a state machine, a lease and blocking
// edges, so they are only detached: a grouping decision must not destroy work
// records. The milestone's own outbound references (WL-REQ-122) are dropped either
// way — no surface can remove an entity_edges row, and one hanging off a
// deleted milestone can never be read again.
func DeleteMilestone(tx *sql.Tx, id string, cascade bool) (*model.MilestoneDeletion, error) {
	// No context in the signature, matching CreateMilestone: RecordEvent
	// opened the transaction against the caller's context already.
	ctx := context.Background()

	// The project row is locked before the milestone, the order every writer
	// of a project's plan takes. A closed project keeps its plan as it was.
	var projectID string
	err := tx.QueryRowContext(ctx, `SELECT project_id FROM milestones WHERE id = $1`, id).Scan(&projectID)
	if err == nil {
		err = requireOpenProject(tx, projectID)
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	m, err := scanMilestone(tx.QueryRowContext(ctx,
		`SELECT `+milestoneColumns+` FROM milestones WHERE id = $1 FOR UPDATE`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("milestone %s: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("get milestone %s: %w", id, err)
	}
	if err := keepFlowPiece(tx, "milestones", id); err != nil {
		return nil, err
	}
	out := &model.MilestoneDeletion{Milestone: *m}

	if !cascade {
		// Counted on this transaction, behind the row lock above, so an
		// attach racing the delete either loses the lock or is seen here.
		// Tombstoned tasks are not counted, for the reason they are in no
		// other listing (WL-REQ-117): a caller cannot detach what it cannot see.
		var tasks, deliverables int
		if err := tx.QueryRowContext(ctx,
			`SELECT (SELECT count(*) FROM tasks
			          WHERE milestone_id = $1 AND deleted_at IS NULL),
			        (SELECT count(*) FROM deliverables WHERE milestone_id = $1)`, id,
		).Scan(&tasks, &deliverables); err != nil {
			return nil, fmt.Errorf("count children of milestone %s: %w", id, err)
		}
		if tasks > 0 || deliverables > 0 {
			return nil, fmt.Errorf(
				"milestone %s still holds %d task(s) and %d deliverable(s); detach them first "+
					"with `lode task edit --milestone none` and `lode milestone detach`, "+
					"or pass --cascade: %w",
				id, tasks, deliverables, ErrInvalidInput)
		}
	}

	// Written here rather than left to the FK so the ids come back in the
	// RETURNING clause. Without cascade the guard has established there is
	// nothing visible left, and this still reports a tombstoned task the
	// count above skipped rather than letting the FK null it in silence.
	if out.Tasks, err = detachFromMilestone(ctx, tx, "tasks", id); err != nil {
		return nil, err
	}
	deliverables, err := detachFromMilestone(ctx, tx, "deliverables", id)
	if err != nil {
		return nil, err
	}
	// Detached first, so each delete works on a row that no longer names the
	// milestone and the FK has nothing left to null.
	for _, d := range deliverables {
		if err := keepFlowPiece(tx, "deliverables", d); err != nil {
			return nil, err
		}
		if err := keepFlowDeliverable(tx, d); err != nil {
			return nil, err
		}
		if err := DeleteDeliverable(tx, d); err != nil {
			return nil, err
		}
	}
	out.Deleted = deliverables

	what := "drop references of milestone " + id
	rows, err := tx.QueryContext(ctx,
		`DELETE FROM entity_edges WHERE from_kind = 'milestone' AND from_id = $1
		 RETURNING to_id`, id)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	if out.References, err = collectRows(rows, what, scanID); err != nil {
		return nil, err
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM milestones WHERE id = $1`, id); err != nil {
		return nil, fmt.Errorf("delete milestone %s: %w", id, err)
	}
	return out, deleteInlineRefs(tx, "milestone", id)
}

// detachFromMilestone clears milestone_id on every row of table that names the
// milestone, returning the ids it detached in id order. table is a literal
// from DeleteMilestone, never caller input.
func detachFromMilestone(ctx context.Context, tx *sql.Tx, table, milestoneID string) ([]string, error) {
	what := "detach " + table + " from milestone " + milestoneID
	rows, err := tx.QueryContext(ctx,
		`UPDATE `+table+` SET milestone_id = NULL WHERE milestone_id = $1 RETURNING id`,
		milestoneID)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	out, err := collectRows(rows, what, scanID)
	if err != nil {
		return nil, err
	}
	slices.Sort(out)
	return out, nil
}

// scanID reads a single-column id row, for the RETURNING clauses above.
func scanID(row rowScanner) (string, error) {
	var id string
	err := row.Scan(&id)
	return id, err
}
