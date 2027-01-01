package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// Soft delete for tasks and documents (WL-REQ-117).
//
// Delete tombstones a row rather than removing it: the events log is
// append-only, and every event, state_log row, edge and artifact naming a task
// or document has to stay valid. `deleted_at IS NULL` is the whole predicate
// for "live" — deleted_by and delete_justification are payload the tombstone
// carries and are never filtered on.
//
// Whether a justification is required is not decided here. That rule keys off
// the instance environment (WL-REQ-22), which only the API layer knows; the store
// records whatever it is given.

// tombstoneFrom builds the model tombstone from the three columns. The columns
// are all-null or all-set together, so deleted_at alone decides.
func tombstoneFrom(deletedAt sql.NullTime, deletedBy, justification sql.NullString) *model.Tombstone {
	if !deletedAt.Valid {
		return nil
	}
	return &model.Tombstone{
		DeletedAt:     deletedAt.Time.UTC(),
		DeletedBy:     deletedBy.String,
		Justification: justification.String,
	}
}

// lockTaskTombstone reads a task's tombstone flag and state under a row lock,
// so two deletes of one task serialise rather than racing. A missing task is
// ErrNotFound.
func lockTaskTombstone(tx *sql.Tx, id string) (deleted bool, state string, err error) {
	var deletedAt sql.NullTime
	err = tx.QueryRow(
		`SELECT deleted_at, state FROM tasks WHERE id = $1 FOR UPDATE`, id).Scan(&deletedAt, &state)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", fmt.Errorf("task %s: %w", id, ErrNotFound)
	}
	if err != nil {
		return false, "", fmt.Errorf("lock task %s: %w", id, err)
	}
	return deletedAt.Valid, state, nil
}

// lockDocTombstone is lockTaskTombstone for a document.
func lockDocTombstone(tx *sql.Tx, id int64) (deleted bool, err error) {
	var deletedAt sql.NullTime
	err = tx.QueryRow(`SELECT deleted_at FROM docs WHERE id = $1 FOR UPDATE`, id).Scan(&deletedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("doc %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return false, fmt.Errorf("lock doc %d: %w", id, err)
	}
	return deletedAt.Valid, nil
}

// DeleteTask tombstones a task inside the given transaction, closes any active
// lease on it, and appends a state_log row attributed to eventID. Call it from
// a RecordEvent apply callback with the store's clock as now.
//
// actorID must name an existing actor. justification is stored verbatim and may
// be empty — WL-REQ-117's requirement is the API layer's to enforce. Deleting an
// already-deleted task is ErrInvalidInput, not a silent success: the caller
// asked to hide a row that is already hidden, and the tombstone it would
// overwrite names someone else.
//
// The delete does not cascade (WL-REQ-117). Children, covering plans and edges keep
// naming a row that still exists.
//
// An idea in intake is ErrProcess: DeleteIdea decides who may delete one, and
// when.
func DeleteTask(tx *sql.Tx, now time.Time, id, actorID, justification string, eventID int64) error {
	if err := refuseIntakeTask(tx, id); err != nil {
		return err
	}
	return tombstoneTask(tx, now, id, actorID, justification, eventID)
}

func tombstoneTask(tx *sql.Tx, now time.Time, id, actorID, justification string, eventID int64) error {
	if err := requireActor(tx, actorID); err != nil {
		return err
	}
	deleted, state, err := lockTaskTombstone(tx, id)
	if err != nil {
		return err
	}
	if err := RefuseStageTask(tx, id); err != nil {
		return err
	}
	if deleted {
		return fmt.Errorf("task %s is already deleted: %w", id, ErrInvalidInput)
	}
	if _, err := tx.Exec(
		`UPDATE tasks SET deleted_at = $1, deleted_by = $2, delete_justification = $3, updated_at = $1
		  WHERE id = $4`,
		now.UTC(), actorID, nullText(justification), id,
	); err != nil {
		return fmt.Errorf("delete task %s: %w", id, err)
	}
	// A hidden task cannot be worked, and leaving the lease would leave the
	// sweeper tending a row nothing can see (WL-REQ-117).
	if err := CloseActiveLease(tx, now, id); err != nil {
		return err
	}
	if err := LogChange(tx, "task", id, eventID, map[string]string{
		"field": "deleted", "old": "false", "new": "true", "justification": justification,
	}); err != nil {
		return err
	}
	// CloseActiveLease never touches task state — its callers do. Without this
	// an in_progress task would be left with no lease and no sweeper watching
	// it, so undelete would hand back a row Claim refuses forever. Same move
	// closeLease makes, and it must precede the roll-up below so the parent
	// resolves against the state the child actually ends on.
	if state == "in_progress" {
		// state came from lockTaskTombstone's FOR UPDATE read; nothing since
		// has moved it, so the transition needs no re-read.
		if err := transitionKnown(tx, now, id, state, "in_progress", "ready", eventID); err != nil {
			return err
		}
	}
	// The in_progress rollback above settles the plan through transitionKnown;
	// a ready or draft task reaches no transition, so settle it here too. A
	// second call after the rollback is a no-op.
	if err := settlePlan(tx, now, id, eventID); err != nil {
		return err
	}
	// The child just left its parent's roll-up (childStates reads live children
	// only), and only Transition otherwise re-runs the resolver — so deleting
	// the last unfinished child would leave the parent where that child put it
	// until some unrelated transition happened along.
	return resolveParent(tx, now, id, eventID)
}

// UndeleteTask clears a task's tombstone inside the given transaction and
// appends a state_log row attributed to eventID. Undeleting a task that is not
// deleted is ErrInvalidInput. No justification is required on either instance
// (WL-REQ-117): deleting hides the record, undeleting restores it, and only the
// first is worth making someone stop and type.
//
// The task of a deleted idea stays deleted: without its idea it would be an
// intake task nobody can act on.
func UndeleteTask(tx *sql.Tx, now time.Time, id string, eventID int64) error {
	deleted, _, err := lockTaskTombstone(tx, id)
	if err != nil {
		return err
	}
	var ideaDeleted bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM ideas WHERE task = $1 AND deleted_at IS NOT NULL)`,
		id).Scan(&ideaDeleted); err != nil {
		return fmt.Errorf("look up the idea of task %s: %w", id, err)
	}
	if ideaDeleted {
		return intakeRefusal(ErrProcess, "%s was deleted together with its idea, so it cannot be restored alone.", id)
	}
	if !deleted {
		return fmt.Errorf("task %s: %w", id, ErrNotDeleted)
	}
	if _, err := tx.Exec(
		`UPDATE tasks SET deleted_at = NULL, deleted_by = NULL, delete_justification = NULL,
		        updated_at = $1 WHERE id = $2`, now.UTC(), id,
	); err != nil {
		if mapped := rallyUniqueConflict(err, id); mapped != err {
			return mapped
		}
		return fmt.Errorf("undelete task %s: %w", id, err)
	}
	if err := LogChange(tx, "task", id, eventID,
		map[string]string{"field": "deleted", "old": "true", "new": "false"}); err != nil {
		return err
	}
	// The parent's roll-up gains a child back, which is the mirror of the
	// re-resolve DeleteTask does: a parent closed while this child was hidden
	// has to reopen.
	return resolveParent(tx, now, id, eventID)
}

// DeleteDoc tombstones a document inside the given transaction and appends a
// state_log row attributed to eventID. See DeleteTask for the semantics; a
// document holds no lease, so there is nothing to close.
func DeleteDoc(tx *sql.Tx, now time.Time, id int64, actorID, justification string, eventID int64) error {
	if err := requireActor(tx, actorID); err != nil {
		return err
	}
	deleted, err := lockDocTombstone(tx, id)
	if err != nil {
		return err
	}
	if deleted {
		return fmt.Errorf("doc %d is already deleted: %w", id, ErrInvalidInput)
	}
	if _, err := tx.Exec(
		`UPDATE docs SET deleted_at = $1, deleted_by = $2, delete_justification = $3, updated_at = $1
		  WHERE id = $4`,
		now.UTC(), actorID, nullText(justification), id,
	); err != nil {
		return fmt.Errorf("delete doc %d: %w", id, err)
	}
	return logDocChange(tx, id, eventID, map[string]string{
		"field": "deleted", "old": "false", "new": "true", "justification": justification,
	})
}

// UndeleteDoc clears a document's tombstone inside the given transaction. See
// UndeleteTask. A deleted spec does not follow its rules, so this moves it to
// the versions accepted meanwhile (WL-REQ-1298).
func UndeleteDoc(tx *sql.Tx, now time.Time, id int64, eventID int64) error {
	deleted, err := lockDocTombstone(tx, id)
	if err != nil {
		return err
	}
	if !deleted {
		return fmt.Errorf("doc %d: %w", id, ErrNotDeleted)
	}
	if _, err := tx.Exec(
		`UPDATE docs SET deleted_at = NULL, deleted_by = NULL, delete_justification = NULL,
		        updated_at = $1 WHERE id = $2`, now.UTC(), id,
	); err != nil {
		// A deleted document stops reserving its number and slug (WL-REQ-117),
		// so a live one may hold either by now.
		if isUniqueViolationOn(err, "docs_project_kind_number") || isUniqueViolationOn(err, "docs_project_slug") {
			return fmt.Errorf("doc %d: a live document has its number or slug: %w", id, ErrDocExists)
		}
		return fmt.Errorf("undelete doc %d: %w", id, err)
	}
	if err := lockRules(tx, id); err != nil {
		return err
	}
	if err := moveSpecToAcceptedRules(tx, id); err != nil {
		return err
	}
	return logDocChange(tx, id, eventID,
		map[string]string{"field": "deleted", "old": "true", "new": "false"})
}
