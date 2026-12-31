// approvalwithdraw.go takes back a sign-off somebody asked for by hand
// (WL-REQ-1607). It holds up publishing like the ones the review flow asks
// for, so there has to be a way out when nobody needs it any more.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// WithdrawalFacts are what CheckWithdrawal reads beside the approval itself,
// for one actor.
type WithdrawalFacts struct {
	askedBy string // the name of whoever asked for the sign-off
	ofFlow  bool   // the project's review flow asks for this lane too
	closed  bool   // the project is closed
	leads   bool   // the actor is the project's lead or deputy
	newer   string // the state of the newest later row of the same sign-off, "" for none
}

// Withdrawable reports whether a is a sign-off somebody could withdraw,
// whoever asks: added by hand, not given, and the newest of its kind.
func Withdrawable(a *Approval, f WithdrawalFacts) bool {
	return f.newer == "" && !f.closed && refuseWithdrawal(a, f) == nil
}

// CheckWithdrawal refuses, in words for the person who asked, the withdrawal
// of a by actorID: ErrProcess for a row that is not somebody's own addition or
// has been given, ErrProjectClosed, and ErrForbidden for anybody but the one
// who asked for it, the project's lead or deputy, and an administrator.
func CheckWithdrawal(a *Approval, f WithdrawalFacts, actorID string, admin bool) error {
	if err := refuseWithdrawal(a, f); err != nil {
		return err
	}
	switch {
	case f.closed:
		return ErrProjectClosed
	case admin, f.leads, actorID != "" && a.CreatedBy != nil && *a.CreatedBy == actorID:
		return nil
	case f.askedBy == "":
		return plainly(ErrForbidden, "only the project's lead or deputy or an administrator can withdraw this sign-off")
	}
	return plainly(ErrForbidden, "only %s, who asked for this sign-off, the project's lead or deputy, or an administrator can withdraw it", f.askedBy)
}

// refuseWithdrawal is the part of CheckWithdrawal that is true of the row
// whoever asks. A deliverable's row that names nobody predates the column and
// was filed by hand; on anything else GitHub or a reviewer list wrote it.
func refuseWithdrawal(a *Approval, f WithdrawalFacts) error {
	switch {
	case a.ReviewKind == "impact":
		return plainly(ErrProcess, "this asks whether an earlier approval still holds, so somebody has to answer it")
	case f.ofFlow, !addedByHand(*a):
		return plainly(ErrProcess, "the review flow asks for this sign-off, so nobody can withdraw it")
	case a.CreatedBy == nil && a.EntityKind != "deliverable":
		return plainly(ErrProcess, "nobody asked for this review by hand, so it cannot be withdrawn")
	case a.State == "approved", f.newer == "approved":
		return plainly(ErrProcess, "this sign-off has been given: it stays as the record of that, and holds nothing up")
	}
	return nil
}

// WithdrawalFacts reads the facts of each approval in ids for actorID, in one
// query however many there are.
func (s *Store) WithdrawalFacts(ctx context.Context, actorID string, ids []int64) (map[int64]WithdrawalFacts, error) {
	return withdrawalFacts(ctx, s.db, actorID, ids)
}

func withdrawalFacts(ctx context.Context, q rowsQueryer, actorID string, ids []int64) (map[int64]WithdrawalFacts, error) {
	out := make(map[int64]WithdrawalFacts, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := q.QueryContext(ctx,
		`SELECT a.id, a.entity_kind, a.lane, coalesce(del.name, ''), p.approval_flow, p.closed_at IS NOT NULL,
		        coalesce(nullif(by.display_name, ''), a.created_by, ''),
		        EXISTS (SELECT 1 FROM project_participants pp
		                 WHERE pp.project_id = p.id AND pp.actor_id = $1 AND (pp.is_lead OR pp.is_deputy)),
		        coalesce((SELECT n.state FROM approvals n
		                   WHERE n.entity_kind = a.entity_kind AND n.entity_id = a.entity_id
		                     AND n.lane = a.lane AND n.review_kind = a.review_kind AND n.id > a.id
		                   ORDER BY n.id DESC LIMIT 1), '')
		   FROM approvals a `+approvalEntityJoins+`
		   LEFT JOIN projects p ON p.id = `+approvalProjectID+`
		   LEFT JOIN actors by ON by.id = a.created_by
		  WHERE a.id = ANY($2)`, actorID, ids)
	if err != nil {
		return nil, fmt.Errorf("who may withdraw a sign-off: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var kind, lane, name string
		var flow []byte
		var f WithdrawalFacts
		if err := rows.Scan(&id, &kind, &lane, &name, &flow, &f.closed, &f.askedBy, &f.leads, &f.newer); err != nil {
			return nil, fmt.Errorf("who may withdraw a sign-off: %w", err)
		}
		snap, err := flowSnapshot(flow)
		if err != nil {
			return nil, err
		}
		if snap != nil && kind == "deliverable" {
			f.ofFlow = slices.ContainsFunc(RequirementsForEntity(snap.Flow, kind, name),
				func(l model.ApprovalRequirement) bool { return strings.EqualFold(l.Lane, lane) })
		}
		out[id] = f
	}
	return out, rows.Err()
}

// GateActs fills in, on publish gates that belong to one project, what
// actorID may do about sign-offs asked for by hand: ask for one more, and
// withdraw one again. Nothing waits for one where no flow governs the
// deliverable, so nothing is offered there.
func (s *Store) GateActs(ctx context.Context, actorID string, admin bool, gates ...*model.PublishGate) error {
	if len(gates) == 0 {
		return nil
	}
	var projectID string
	if err := s.db.QueryRowContext(ctx, `SELECT project_id FROM deliverables WHERE id = $1`,
		gates[0].Deliverable).Scan(&projectID); err != nil {
		return fmt.Errorf("look up deliverable %s: %w", gates[0].Deliverable, err)
	}
	f, err := lifecycleIdentity(ctx, s.db, projectID)
	if err != nil {
		return err
	}
	snap, err := ProjectApprovalFlow(s.db, projectID)
	if err != nil {
		return err
	}
	member, err := inCrew(s.db, projectID, actorID)
	if err != nil {
		return err
	}
	add := model.ApprovalAct{Allowed: true}
	if !f.ClosedAt.IsZero() {
		add = model.ApprovalAct{Reason: ErrProjectClosed.Error()}
	} else if err := checkPlanAuthority(f, member, actorID, admin); err != nil {
		add = model.ApprovalAct{Reason: err.Error()}
	}

	var ids []int64
	for _, g := range gates {
		if flowGoverns(snap, g.Name) {
			act := add
			g.AddSignOff = &act
		}
		for _, a := range g.SignOffs {
			ids = append(ids, a.ID)
		}
	}
	facts, err := s.WithdrawalFacts(ctx, actorID, ids)
	if err != nil {
		return err
	}
	for _, g := range gates {
		g.Withdrawable = []int64{}
		for _, a := range g.SignOffs {
			// Somebody has to be named as who withdrew it
			if actorID != "" && Withdrawable(&a, facts[a.ID]) && CheckWithdrawal(&a, facts[a.ID], actorID, admin) == nil {
				g.Withdrawable = append(g.Withdrawable, a.ID)
			}
		}
	}
	return nil
}

// WithdrawInput is one withdrawal: EventID is the approval.withdrawn event it
// is recorded as.
type WithdrawInput struct {
	ApprovalID int64
	ActorID    string
	Admin      bool // the actor is an administrator
	Reason     string
	Now        time.Time
	EventID    int64
}

// WithdrawSignOff withdraws a sign-off somebody added by hand, on every
// version: its rows are deleted, except that an approval already given stays
// as the record it is, marked so that no later version asks for it again. The
// event keeps what was withdrawn, why, and by whom.
//
// Errors: ErrNotFound; those of CheckWithdrawal; a FieldError without a reason.
func WithdrawSignOff(tx *sql.Tx, in WithdrawInput) (*model.WithdrawnSignOff, error) {
	if err := lockApprovalSubject(tx, in.ApprovalID); err != nil {
		return nil, err
	}
	// A decision on any version of it waits, or is seen below.
	if _, err := tx.Exec(
		`SELECT n.id FROM approvals a
		   JOIN approvals n ON n.entity_kind = a.entity_kind AND n.entity_id = a.entity_id
		        AND n.lane = a.lane AND n.review_kind = a.review_kind
		  WHERE a.id = $1 ORDER BY n.id FOR UPDATE OF n`, in.ApprovalID); err != nil {
		return nil, fmt.Errorf("lock approval %d: %w", in.ApprovalID, err)
	}
	a, err := scanApproval(tx.QueryRow(`SELECT `+approvalColumns+` FROM approvals WHERE id = $1`, in.ApprovalID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load approval %d: %w", in.ApprovalID, err)
	}
	facts, err := withdrawalFacts(context.Background(), tx, in.ActorID, []int64{a.ID})
	if err != nil {
		return nil, err
	}
	if err := CheckWithdrawal(a, facts[a.ID], in.ActorID, in.Admin); err != nil {
		return nil, err
	}
	reason := strings.TrimSpace(in.Reason)
	if reason == "" {
		return nil, &FieldError{Field: "reason", Msg: "Say why this sign-off is no longer needed."}
	}

	out := model.WithdrawnSignOff{
		Approval: a.ID, EntityKind: a.EntityKind, EntityID: a.EntityID, Revision: a.SubjectRevision, Lane: a.Lane,
		RequiredRole: a.RequiredRole, RequiredActor: a.RequiredActor, RequestedBy: a.CreatedBy,
		State: a.State, DecidedBy: a.ResolvingActor, WithdrawnBy: in.ActorID, WithdrawnAt: in.Now.UTC(), Reason: reason,
	}
	// What the event is about is read off the row, so before the row is gone.
	if err := AttributeEventToApproval(tx, in.EventID, a.ID); err != nil {
		return nil, err
	}
	if err := MergeEventPayload(tx, in.EventID, map[string]any{"withdrawn": out, "lane": a.Lane, "revision": a.SubjectRevision}); err != nil {
		return nil, err
	}
	rows, err := ListApprovalsForEntity(tx, a.EntityKind, a.EntityID)
	if err != nil {
		return nil, err
	}
	var given *Approval // at the withdrawn row's version, on another lane
	for _, r := range rows {
		if r.Lane != a.Lane || r.ReviewKind != a.ReviewKind || !addedByHand(r) {
			if r.State == "approved" && r.SubjectRevision == a.SubjectRevision {
				given = &r
			}
			continue
		}
		if r.State != "approved" {
			err = withdrawApproval(tx, in.EventID, &r, reason)
		} else {
			err = logWithdrawal(tx, in.EventID, &r, reason)
		}
		if err != nil {
			return nil, err
		}
	}
	if given != nil {
		// The reviewers who are left may all have approved the document.
		return &out, clearPatchedOnFullApproval(tx, given, given.State)
	}
	return &out, nil
}

// logWithdrawal records on an approval's entity that the approval is no longer
// asked for, and why. approvalNotWithdrawn reads it.
func logWithdrawal(tx *sql.Tx, eventID int64, a *Approval, why string) error {
	return LogChange(tx, a.EntityKind, a.EntityID, eventID, map[string]any{
		"field": "approval", "op": "withdraw", "old": a.SubjectRevision, "new": why, "approval": a.ID, "lane": a.Lane,
	})
}

// approvalNotWithdrawn leaves out, in a query on approvals, an approval that
// was given before its sign-off was withdrawn: it is a record, and nothing is
// asked for because of it.
const approvalNotWithdrawn = `NOT EXISTS (
	SELECT 1 FROM state_log l
	 WHERE l.entity_kind = approvals.entity_kind AND l.entity_id = approvals.entity_id
	   AND l.change ->> 'field' = 'approval' AND l.change ->> 'op' = 'withdraw'
	   AND l.change ->> 'approval' = approvals.id::text)`

// isWithdrawn reports whether an approval was given before its sign-off was
// withdrawn.
func isWithdrawn(tx *sql.Tx, approvalID int64) (bool, error) {
	var kept bool
	if err := tx.QueryRow(`SELECT `+approvalNotWithdrawn+` FROM approvals WHERE id = $1`, approvalID).Scan(&kept); err != nil {
		return false, fmt.Errorf("was approval %d withdrawn: %w", approvalID, err)
	}
	return !kept, nil
}

// withdrawnSignOffs reads the sign-offs people withdrew on a project's
// deliverables, by deliverable, newest first.
func withdrawnSignOffs(q queryer, projectID string) (map[string][]model.WithdrawnSignOff, error) {
	what := "withdrawn sign-offs of project " + projectID
	rows, err := q.QueryContext(context.Background(),
		`SELECT d.id, e.payload -> 'withdrawn'
		   FROM deliverables d
		   JOIN state_log l ON l.entity_kind = 'deliverable' AND l.entity_id = d.id
		        AND l.change ->> 'field' = 'approval' AND l.change ->> 'op' = 'withdraw'
		   JOIN events e ON e.id = l.event_id AND e.type = 'approval.withdrawn'
		        AND e.payload ->> 'approval_id' = l.change ->> 'approval'
		  WHERE d.project_id = $1 ORDER BY e.id DESC`, projectID)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return groupRows(rows, what, func(r rowScanner) (string, model.WithdrawnSignOff, error) {
		var id string
		var raw []byte
		var out model.WithdrawnSignOff
		if err := r.Scan(&id, &raw); err != nil {
			return "", out, err
		}
		return id, out, json.Unmarshal(raw, &out)
	})
}
