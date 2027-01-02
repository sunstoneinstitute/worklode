// governed.go is the seam between the one approvals table and the two kinds of
// sign-off that belong to the editorial path (WL-REQ-1609, WL-REQ-1607): an
// idea's dossier and a deliverable's version. CheckDecision asks governedRules
// who may decide one, and DecideApproval locks what it is about first. The
// rules themselves live in promotion.go and signoffs.go.

package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// governedRules are the editorial path's own rules on one approval, read for
// one decider. mayDecide returns the refusal the decide call gives, nil when
// the path has nothing against it.
type governedRules interface {
	mayDecide(a *Approval, actorID string, groups []string, humanSession bool) error
}

// governedColumns are what decisionFacts reads for governedRules, scanned by
// governedScan. They need approvalEntityJoins, p (the project), me (the
// decider, $1) and governedJoin.
const (
	governedColumns = `coalesce(me.kind = 'human', false),
		        CASE WHEN a.entity_kind = 'task' AND a.lane LIKE '` + editorialLane + `%' THEN a.entity_id ELSE '' END,
		        CASE WHEN a.entity_kind = 'deliverable' THEN p.approval_flow END,
		        coalesce(del.name, ''), p.closed_at IS NOT NULL, coalesce(ver.current, ''),
		        ARRAY(SELECT coalesce(h.required_role, '') FROM approvals h
		               WHERE h.entity_kind = 'deliverable' AND h.entity_id = del.id AND h.subject_revision = ver.current
		                 AND h.review_kind <> 'impact' AND h.state = 'approved' AND h.resolving_actor = $1)::text`
	governedJoin = `LEFT JOIN LATERAL (
		     SELECT 'v' || max(dv.n) AS current FROM deliverable_versions dv WHERE dv.deliverable_id = del.id
		 ) ver ON true`
)

// governedScan holds one row of governedColumns.
type governedScan struct {
	human                         bool
	dossierOf                     string // the task whose dossier the row signs off
	flow                          []byte
	name                          string
	closed                        bool
	currentVersion, approvedRoles string
}

func (g *governedScan) dest() []any {
	return []any{&g.human, &g.dossierOf, &g.flow, &g.name, &g.closed, &g.currentVersion, &g.approvedRoles}
}

// version returns the rules on a deliverable's version, nil when no flow
// governs the deliverable.
func (g *governedScan) version() (*versionRules, error) {
	snap, err := flowSnapshot(g.flow)
	if err != nil || !flowGoverns(snap, g.name) {
		return nil, err
	}
	roles, err := scanTextArray(g.approvedRoles)
	return &versionRules{current: g.currentVersion, closed: g.closed, approvedAs: roles}, err
}

// flowSnapshot decodes projects.approval_flow; nil for a project without one.
func flowSnapshot(raw []byte) (*model.ApprovalFlowSnapshot, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var snap model.ApprovalFlowSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return nil, fmt.Errorf("decode approval flow: %w", err)
	}
	return &snap, nil
}

// lockApprovalSubject locks what an approval on the editorial path or of a
// document is about, before the approval row itself. Every writer on these
// paths locks in one order (project, then task, deliverable, or document and
// its rules, then approvals), so a decision and a new fact cannot pass each
// other, and the later of two decisions on a document knows that it is the last
// (DraftSettledBy). Any other approval locks nothing here. ErrProjectClosed, with the project locked, on a deliverable of a
// closed project.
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
	switch {
	case kind == "task" && strings.HasPrefix(lane, editorialLane):
		return lockRow(tx, "tasks", id)
	case kind == "deliverable":
		if _, err := lockFlowDeliverable(tx, id); !errors.Is(err, ErrNotFound) {
			return err
		}
	case kind == "doc":
		if doc, ok := model.DocIDFromEntityID(id); ok {
			return LockDocForAccept(tx, doc)
		}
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
