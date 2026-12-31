// governed.go is the seam between the one approvals table and the sign-offs
// that belong to the editorial path (WL-REQ-1609): those of an idea's dossier.
// CheckDecision asks governedRules who may decide one, and DecideApproval
// locks what it is about first. The rules themselves live in promotion.go.

package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// governedRules are the editorial path's own rules on one approval, read for
// one decider. mayDecide returns the refusal the decide call gives, nil when
// the path has nothing against it.
type governedRules interface {
	mayDecide(a *Approval, actorID string, groups []string, humanSession bool) error
}

// governedColumns are what decisionFacts reads for governedRules, scanned by
// governedScan. They need approvalEntityJoins and me (the decider, $1).
const governedColumns = `coalesce(me.kind = 'human', false),
		        CASE WHEN a.entity_kind = 'task' AND a.lane LIKE '` + editorialLane + `%' THEN a.entity_id ELSE '' END`

// governedScan holds one row of governedColumns.
type governedScan struct {
	human     bool
	dossierOf string // the task whose dossier the row signs off
}

func (g *governedScan) dest() []any {
	return []any{&g.human, &g.dossierOf}
}

// lockApprovalSubject locks what an approval on the editorial path is about,
// before the approval row itself. Every writer on this path locks in one
// order (project, then task, then approvals), so a decision and a new fact
// cannot pass each other. Any other approval locks nothing here.
func lockApprovalSubject(tx *sql.Tx, approvalID int64) error {
	var kind, id, lane string
	err := tx.QueryRow(`SELECT entity_kind, entity_id, lane FROM approvals WHERE id = $1`,
		approvalID).Scan(&kind, &id, &lane)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("load approval %d: %w", approvalID, err)
	}
	if kind == "task" && strings.HasPrefix(lane, editorialLane) {
		return lockRow(tx, "tasks", id)
	}
	return nil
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

// AfterGovernedDecision applies what a recorded decision sets in motion and
// returns the id of the project it created, "" when it created none. Both
// decide handlers call it after DecideApproval, in the same transaction.
func AfterGovernedDecision(tx *sql.Tx, a *Approval, in DecideInput) (string, error) {
	if IsEditorialSignOff(a) {
		return afterDossierDecision(tx, a, in)
	}
	return "", nil
}
