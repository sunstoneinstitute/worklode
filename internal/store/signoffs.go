// signoffs.go holds what every sign-off on a project's deliverables rests on:
// the project is open, and each piece its review flow lays out is there once
// (WL-REQ-1607). It also checks an approval somebody files by hand.

package store

import (
	"cmp"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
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

// flowDeliverable finds what a flow says about the deliverable called name,
// and its place in the flow's order; nil when the flow does not name it.
func flowDeliverable(f model.ApprovalFlow, name string) (*model.FlowDeliverable, int) {
	i := 0
	for _, m := range f.Milestones {
		for _, d := range m.Deliverables {
			if strings.EqualFold(d.Name, name) {
				return &d, i
			}
			i++
		}
	}
	return nil, i
}

// flowPieceNamed says which of the pieces a project's flow lays out is called
// name, whatever its case, and which deliverable of the project already is that
// piece; empty when there is none. The stages count each piece by its name and
// nobody can remove one, so a second would block the project for good. The
// caller holds the project's lock.
func flowPieceNamed(tx *sql.Tx, projectID, name string) (piece, deliverable string, err error) {
	snap, err := ProjectApprovalFlow(tx, projectID)
	if err != nil || snap == nil {
		return "", "", err
	}
	fd, _ := flowDeliverable(snap.Flow, name)
	if fd == nil {
		return "", "", nil
	}
	have, err := deliverablesNamed(tx, projectID, fd.Name)
	if err != nil || len(have) == 0 {
		return "", "", err
	}
	return fd.Name, have[0].id, nil
}

// flowSubject is one deliverable of a project with a flow.
type flowSubject struct{ id, name string }

// deliverablesNamed lists a project's deliverables called name.
func deliverablesNamed(tx *sql.Tx, projectID, name string) ([]flowSubject, error) {
	rows, err := tx.Query(
		`SELECT id, name FROM deliverables WHERE project_id = $1 AND lower(name) = lower($2) ORDER BY id`, projectID, name)
	if err != nil {
		return nil, fmt.Errorf("deliverables called %q: %w", name, err)
	}
	return collectRows(rows, "deliverables called "+name, func(r rowScanner) (flowSubject, error) {
		var d flowSubject
		err := r.Scan(&d.id, &d.name)
		return d, err
	})
}

// AdhocApprovalRevision is the revision an approval filed by hand binds to
// (WL-REQ-124), and the refusal of one that would stand in for an editorial
// sign-off, or that names a reviewer who does not exist.
func AdhocApprovalRevision(tx *sql.Tx, entityKind, entityID, lane, reviewer, asked string) (string, error) {
	if entityKind == "task" && strings.HasPrefix(lane, "editorial/") {
		return "", fmt.Errorf("%w: editorial sign-offs open when an idea passes Gate 2, never by hand", ErrProcess)
	}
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
	if reviewer != "" {
		err = checkNamedReviewer(tx, "actor", reviewer, false)
	}
	return cmp.Or(asked, revision), err
}

// isOpen reports whether a sign-off still waits for its final decision.
func isOpen(a *Approval) bool { return a.State == "awaiting" || a.State == "changes_requested" }
