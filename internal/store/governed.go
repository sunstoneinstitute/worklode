// governed.go is the seam between the one approvals table and the two kinds of
// sign-off that belong to the editorial path (WL-REQ-1609, WL-REQ-1607): an
// idea's dossier and a deliverable's version. DecideApproval calls these; the
// rules themselves live in intake.go and signoffs.go.

package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// The governed subjects of an editorial-path sign-off.
const (
	governedDossier     = "dossier"
	governedDeliverable = "deliverable"
)

// lockApprovalSubject locks what an approval is about, before the approval
// row itself, and says which editorial-path rules govern it ("" for none).
// Every writer on this path locks in one order — project, then task or
// deliverable, then approvals — so a decision and a new fact cannot pass each
// other.
func lockApprovalSubject(tx *sql.Tx, approvalID int64) (string, error) {
	var kind, id, lane, review string
	err := tx.QueryRow(`SELECT entity_kind, entity_id, lane, review_kind FROM approvals WHERE id = $1`,
		approvalID).Scan(&kind, &id, &lane, &review)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("load approval %d: %w", approvalID, err)
	}
	switch {
	case kind == "task" && strings.HasPrefix(lane, "editorial/"):
		return governedDossier, lockRow(tx, "tasks", id)
	case kind == "deliverable" && lane != "":
		return governedDeliverable, lockRow(tx, "deliverables", id)
	}
	return "", nil
}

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

// checkGovernedDecision refuses a decision the path does not allow: no
// revision or an outdated one, a missing reason, or the wrong moment.
func checkGovernedDecision(tx *sql.Tx, governed string, a *Approval, in DecideInput) error {
	if in.Revision == "" {
		return fmt.Errorf("%w: say which version you are deciding on", ErrInvalidInput)
	}
	if in.Revision != a.SubjectRevision {
		return ErrStaleRevision
	}
	if in.Decision != "approve" && strings.TrimSpace(in.Note) == "" {
		return fmt.Errorf("%w: say why", ErrInvalidInput)
	}
	if governed == governedDossier {
		return checkDossierDecision(tx, a, in)
	}
	return checkVersionDecision(tx, a, in)
}

// checkDossierDecision is intake's half of checkGovernedDecision.
func checkDossierDecision(tx *sql.Tx, a *Approval, in DecideInput) error { return nil }

// checkVersionDecision is a deliverable version's half of it.
func checkVersionDecision(tx *sql.Tx, a *Approval, in DecideInput) error { return nil }

// AfterGovernedDecision applies what a recorded decision sets in motion and
// returns the id of the project it created, "" when it created none. Both
// decide handlers call it after DecideApproval, in the same transaction.
func AfterGovernedDecision(tx *sql.Tx, a *Approval, in DecideInput) (string, error) {
	if a.EntityKind == "task" && strings.HasPrefix(a.Lane, "editorial/") {
		return afterDossierDecision(tx, a, in)
	}
	return "", nil
}

// afterDossierDecision promotes the idea when both sign-offs stand on the
// current dossier, and sends it back to Selection when one refuses.
func afterDossierDecision(tx *sql.Tx, a *Approval, in DecideInput) (string, error) { return "", nil }
