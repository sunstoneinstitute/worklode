// signoffs.go holds what a sign-off rests on: the project is open. It also
// checks a sign-off somebody asks for by hand.

package store

import (
	"cmp"
	"database/sql"
	"errors"
	"fmt"
)

// requireOpenProject locks the project row and refuses a closed project with
// ErrProjectClosed. The lock leaves room for the key-share locks other
// inserts take on the row, so filing a task never waits on a sign-off.
func requireOpenProject(tx *sql.Tx, projectID string) error {
	var closed bool
	err := tx.QueryRow(`SELECT closed_at IS NOT NULL FROM projects WHERE id = $1 FOR NO KEY UPDATE`,
		projectID).Scan(&closed)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("project %s: %w", projectID, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("lock project %s: %w", projectID, err)
	}
	if closed {
		return ErrProjectClosed
	}
	return nil
}

// AdhocApprovalRevision is the revision an approval filed by hand binds to
// (WL-REQ-124): the one asked for, or else DefaultSubjectRevision.
func AdhocApprovalRevision(tx *sql.Tx, entityKind, entityID, asked string) (string, error) {
	revision, err := DefaultSubjectRevision(tx, entityKind, entityID)
	if err != nil {
		return "", err
	}
	if entityKind == "pr" {
		// So asking again finds a sign-off from before it had its own lane.
		if _, err := lockReviews(tx, entityKind, entityID); err != nil {
			return "", err
		}
	}
	return cmp.Or(asked, revision), nil
}

// isOpen reports whether a sign-off still waits for its final decision.
func isOpen(a *Approval) bool { return a.State == "awaiting" || a.State == "changes_requested" }

// lockRow takes a row lock on one entity of a fixed table. A row that does not
// exist locks nothing: the caller's own reads decide what that means.
func lockRow(tx *sql.Tx, table, id string) error {
	var one int
	err := tx.QueryRow(`SELECT 1 FROM `+table+` WHERE id = $1 FOR UPDATE`, id).Scan(&one)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("lock %s %s: %w", table, id, err)
	}
	return nil
}
