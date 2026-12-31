// signoffs.go checks a sign-off somebody asks for by hand.

package store

import (
	"cmp"
	"database/sql"
	"errors"
	"fmt"
)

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
