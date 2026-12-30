package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// requireActor refuses an actor id that names no row in actors. Every path
// that writes an actor into tasks.assignee checks this first: without it an
// unknown actor surfaces as a raw foreign-key violation, which poisons the
// caller's transaction instead of returning ErrNotFound.
func requireActor(tx *sql.Tx, actorID string) error {
	var one int
	err := tx.QueryRow(`SELECT 1 FROM actors WHERE id = $1`, actorID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("actor %s: %w", actorID, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("check actor %s: %w", actorID, err)
	}
	return nil
}

// lockTaskOwnership reads a task's project, state and assignee under a row
// lock, the opening move of every ownership change in this file. The project
// comes along because requireCrewMember needs it and the row is already
// being read. A missing task is ErrNotFound.
func lockTaskOwnership(tx *sql.Tx, id string) (project, state, assignee string, err error) {
	err = tx.QueryRow(
		`SELECT project_id, state, COALESCE(assignee, '') FROM tasks WHERE id = $1 FOR UPDATE`, id,
	).Scan(&project, &state, &assignee)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", fmt.Errorf("task %s: %w", id, ErrNotFound)
	}
	if err != nil {
		return "", "", "", fmt.Errorf("lock task %s: %w", id, err)
	}
	return project, state, assignee, nil
}

// requireCrewMember refuses to hand a task to an actor who holds no Crew row
// on the task's project (WL-REQ-123): work belongs to the people on the
// investigation, and an assignee who is not one of them cannot be reached by
// the roster, the removal guard, or the responsibility listing.
//
// FOR SHARE is what makes RemoveParticipant's open-work guard race-safe.
// That guard reads tasks inside its own transaction, and assignment writes
// no row it contends on, so before this lock two transactions could commit
// at the same instant and leave a removed non-member owning open work. Both
// sides now touch the member's project_participants rows — RemoveParticipant
// takes FOR UPDATE on them — so one waits for the other: a removal that goes
// second sees the new assignment, and an assignment that goes second finds
// the rows gone and is refused here.
func requireCrewMember(tx *sql.Tx, projectID, actorID string) error {
	var one int
	err := tx.QueryRow(
		`SELECT 1 FROM project_participants
		  WHERE project_id = $1 AND actor_id = $2
		  LIMIT 1
		    FOR SHARE`,
		projectID, actorID,
	).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return plainly(ErrInvalidInput, "%s is not on this project's Crew: add them to the Crew first", actorName(tx, actorID))
	}
	if err != nil {
		return fmt.Errorf("check crew membership of %s on project %s: %w", actorID, projectID, err)
	}
	return nil
}

// isCrewMember is requireCrewMember as a question rather than a refusal, for
// a caller who has somewhere else to go when the answer is no —
// MintAcceptDecision, which assigns its prompt to a plan's owner when it can
// and mints it unassigned when it cannot. Only the crew refusal becomes
// false; every other error is still an error.
func isCrewMember(tx *sql.Tx, projectID, actorID string) (bool, error) {
	err := requireCrewMember(tx, projectID, actorID)
	if errors.Is(err, ErrInvalidInput) {
		return false, nil
	}
	return err == nil, err
}

// AssignTask sets taskID's assignee to assignee inside the given
// transaction, recording provenance via LogChange. assignee must name an
// existing actor (ErrNotFound otherwise) who is on the task project's Crew
// (ErrInvalidInput otherwise, see requireCrewMember); a missing task is also
// ErrNotFound. A task with children, or one in a closed state (see
// deliveredStateSet), cannot be assigned (ErrInvalidInput) — a container's
// ownership follows its children, and a closed task has nothing left to own.
//
// An idea in intake is ErrProcess here: assigning it is adopting it, which
// AssignTaskAs decides.
func AssignTask(tx *sql.Tx, now time.Time, id, assignee string, eventID int64) error {
	if err := refuseIntakeTask(tx, id); err != nil {
		return err
	}
	if err := requireActor(tx, assignee); err != nil {
		return err
	}

	project, state, prev, err := lockTaskOwnership(tx, id)
	if err != nil {
		return err
	}
	if err := requireCrewMember(tx, project, assignee); err != nil {
		return err
	}
	container, err := hasChildren(tx, id)
	if err != nil {
		return err
	}
	if container {
		return fmt.Errorf("task %s has children and cannot be assigned: %w", id, ErrInvalidInput)
	}
	if deliveredStateSet[state] {
		return fmt.Errorf("task %s is %s: cannot assign: %w", id, state, ErrInvalidInput)
	}

	if _, err := tx.Exec(
		`UPDATE tasks SET assignee = $1, updated_at = $2 WHERE id = $3`,
		assignee, now.UTC(), id,
	); err != nil {
		return fmt.Errorf("assign task %s: %w", id, err)
	}
	return LogChange(tx, "task", id, eventID,
		map[string]string{"field": "assignee", "old": prev, "new": assignee})
}

// UnassignTask clears taskID's assignee inside the given transaction,
// recording provenance via LogChange. A closed task (see deliveredStateSet)
// rejects the change with ErrInvalidInput — it has nothing left to own.
// Unlike AssignTask/StartTask there is no container guard: a task with
// children is never assigned by this package, but clearing a stray assignee
// (e.g. left over from before the task took children) must not be blocked by
// the very fact that needs cleaning up. A missing task is ErrNotFound. An idea
// in intake goes through UnassignTaskAs.
func UnassignTask(tx *sql.Tx, now time.Time, id string, eventID int64) error {
	if err := refuseIntakeTask(tx, id); err != nil {
		return err
	}
	_, state, prev, err := lockTaskOwnership(tx, id)
	if err != nil {
		return err
	}
	if deliveredStateSet[state] {
		return fmt.Errorf("task %s is %s: cannot unassign: %w", id, state, ErrInvalidInput)
	}

	if _, err := tx.Exec(
		`UPDATE tasks SET assignee = NULL, updated_at = $1 WHERE id = $2`,
		now.UTC(), id,
	); err != nil {
		return fmt.Errorf("unassign task %s: %w", id, err)
	}
	return LogChange(tx, "task", id, eventID,
		map[string]string{"field": "assignee", "old": prev, "new": ""})
}

// StartTask moves taskID from ready to in_progress on behalf of actorID
// without taking a lease: a human owns the task by assignment instead.
// actorID must name an existing actor (ErrNotFound otherwise, the same check
// AssignTask makes — without it an unknown actor would surface as a raw
// tasks.assignee foreign-key violation and poison the caller's transaction)
// and be on the task project's Crew (ErrInvalidInput otherwise, see
// requireCrewMember) — starting a task assigns it, so it is an assignment.
// If the task is unassigned, actorID is assigned to it first (recorded via
// LogChange); if it is already assigned to someone else, StartTask refuses
// with ErrInvalidInput rather than silently reassigning. A task with
// children, a closed task (see deliveredStateSet), or a blocked task are rejected the same way
// (ErrInvalidInput) — see IsBlocked and Claim for the equivalent lease-based
// guards. A missing task is ErrNotFound. Returns the assignee the task
// settled on (actorID, whether it was already assigned or just
// auto-assigned here), so a caller that auto-assigned can tell.
func StartTask(tx *sql.Tx, now time.Time, id, actorID string, eventID int64) (string, error) {
	if err := refuseIntakeTask(tx, id); err != nil {
		return "", err
	}
	if err := requireActor(tx, actorID); err != nil {
		return "", err
	}

	project, state, assignee, err := lockTaskOwnership(tx, id)
	if err != nil {
		return "", err
	}
	if err := requireCrewMember(tx, project, actorID); err != nil {
		return "", err
	}
	container, err := hasChildren(tx, id)
	if err != nil {
		return "", err
	}
	if container {
		return "", fmt.Errorf("task %s has children and cannot be started: %w", id, ErrInvalidInput)
	}
	if deliveredStateSet[state] {
		return "", fmt.Errorf("task %s is %s: cannot start: %w", id, state, ErrInvalidInput)
	}
	if assignee != "" && assignee != actorID {
		return "", fmt.Errorf("task %s: assigned to %s; unassign first: %w", id, actorName(tx, assignee), ErrInvalidInput)
	}

	blocked, err := IsBlocked(tx, id)
	if err != nil {
		return "", err
	}
	if blocked {
		return "", fmt.Errorf("task %s is blocked: %w", id, ErrInvalidInput)
	}

	if assignee == "" {
		if _, err := tx.Exec(
			`UPDATE tasks SET assignee = $1, updated_at = $2 WHERE id = $3`,
			actorID, now.UTC(), id,
		); err != nil {
			return "", fmt.Errorf("assign task %s: %w", id, err)
		}
		// old is always "" here: this branch only runs when the task was
		// unassigned.
		if err := LogChange(tx, "task", id, eventID,
			map[string]string{"field": "assignee", "old": "", "new": actorID}); err != nil {
			return "", err
		}
		assignee = actorID
	}

	// state came from lockTaskOwnership's FOR UPDATE read, so the transition
	// needs no re-read.
	if err := transitionKnown(tx, now, id, state, "ready", "in_progress", eventID); err != nil {
		return "", err
	}
	return assignee, nil
}

// StopTask moves taskID from in_progress back to ready on behalf of actorID,
// the assignment-based counterpart to Release. actorID must be the task's
// current assignee and the task must be in_progress, or StopTask refuses
// with ErrInvalidInput (the two conditions are checked and reported
// separately, so the error names the actual state/assignee rather than just
// echoing the caller). A task with an active lease must be released through
// Release instead (ErrInvalidInput) — StopTask never touches a lease. A
// missing task is ErrNotFound.
func StopTask(tx *sql.Tx, now time.Time, id, actorID string, eventID int64) error {
	_, state, assignee, err := lockTaskOwnership(tx, id)
	if err != nil {
		return err
	}
	if state != "in_progress" {
		return fmt.Errorf("task %s is %s, not in_progress: %w", id, state, ErrInvalidInput)
	}
	if assignee != actorID {
		return fmt.Errorf("task %s is assigned to %q, not %s: %w", id, assignee, actorID, ErrInvalidInput)
	}

	leased, err := hasActiveLease(tx, id)
	if err != nil {
		return err
	}
	if leased {
		return fmt.Errorf("task %s: held by an active lease; use release: %w", id, ErrInvalidInput)
	}

	return transitionKnown(tx, now, id, state, "in_progress", "ready", eventID)
}
