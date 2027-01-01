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
	askedBy  string // the name of whoever asked for the sign-off
	ofFlow   bool   // the project's review flow asks for this lane too
	governed bool   // the review flow says how versions of the deliverable are signed off
	closed   bool   // the project is closed
	leads    bool   // the actor is the project's lead or deputy
	newer    string // the state of the newest later row of the same sign-off, "" for none
	moved    bool   // the row is at another version than the one it was last answered on
}

// Withdrawable reports whether a is a sign-off a person can expect to
// withdraw, on this version or the next, whoever asks: added by hand, not
// given, and the newest of its kind.
func Withdrawable(a *Approval, f WithdrawalFacts) bool {
	return f.newer == "" && !f.closed && refuseWithdrawal(a, f) == nil
}

// CheckWithdrawal refuses, in words for the person who asked, the withdrawal
// of a by actorID: ErrProcess for a row that is not somebody's own addition or
// has been answered on its version, ErrProjectClosed, and ErrForbidden for
// anybody but the one who asked for it, the project's lead or deputy, and an
// administrator.
func CheckWithdrawal(a *Approval, f WithdrawalFacts, actorID string, admin bool) error {
	if err := refuseWithdrawal(a, f); err != nil {
		return err
	}
	switch {
	case f.closed:
		return ErrProjectClosed
	case a.State != "awaiting" && !f.moved:
		return refusalStays(a, f)
	case admin, f.leads, actorID != "" && a.CreatedBy != nil && *a.CreatedBy == actorID:
		return nil
	case f.askedBy == "":
		return plainly(ErrForbidden, "only the project's lead or deputy or an administrator can withdraw this sign-off")
	}
	return plainly(ErrForbidden, "only %s, who asked for this sign-off, the project's lead or deputy, or an administrator can withdraw it", f.askedBy)
}

// refusalStays says that a version keeps a refusal, or withdrawing the
// sign-off would undo it, and what helps.
func refusalStays(a *Approval, f WithdrawalFacts) error {
	answer, next := "this sign-off was turned down", "Change it, and ask again if you still need the sign-off."
	if a.State == "changes_requested" {
		answer = "changes were asked for"
	}
	switch {
	case f.newer != "":
		next = "A newer version has asked for this sign-off again."
	case f.governed:
		next = "Submit a new version: it asks for this sign-off again, and there you can withdraw it until somebody answers."
	case a.EntityKind == "deliverable":
		next = "It holds nothing up."
	case a.EntityKind == "pr":
		next = "A new commit asks for this sign-off again, and there you can withdraw it until somebody answers."
	}
	return plainly(ErrProcess, "%s, and that stays with this version. %s", answer, next)
}

// refuseWithdrawal is the part of CheckWithdrawal that is true of a sign-off
// on every version, whoever asks.
func refuseWithdrawal(a *Approval, f WithdrawalFacts) error {
	switch {
	case a.ReviewKind == "impact":
		return plainly(ErrProcess, "this asks whether an earlier approval still holds, so somebody has to answer it")
	case f.ofFlow, a.CreatedBy != nil && *a.CreatedBy == FlowActorID:
		return plainly(ErrProcess, "the review flow asks for this sign-off, so nobody can withdraw it")
	case !addedByHand(*a):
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
		                     AND `+sameSignOffSQL+` AND n.id > a.id
		                   ORDER BY n.id DESC LIMIT 1), ''),
		        coalesce(a.answered_revision <> a.subject_revision, false)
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
		if err := rows.Scan(&id, &kind, &lane, &name, &flow, &f.closed, &f.askedBy, &f.leads, &f.newer, &f.moved); err != nil {
			return nil, fmt.Errorf("who may withdraw a sign-off: %w", err)
		}
		snap, err := flowSnapshot(flow)
		if err != nil {
			return nil, err
		}
		if kind == "deliverable" {
			f.governed = flowGoverns(snap, name)
		}
		if f.governed {
			f.ofFlow = slices.ContainsFunc(RequirementsForEntity(snap.Flow, kind, name),
				func(l model.ApprovalRequirement) bool { return strings.EqualFold(l.Lane, lane) })
		}
		out[id] = f
	}
	return out, rows.Err()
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
// version: a row that waits is deleted, and one that was answered, given or
// refused, stays as the record it is, marked so that no later version asks for
// it again. A refusal newer than the row is left alone, and so is a row of its
// lane that nobody asked for by hand or that asks somebody else (sameSignOff).
// The event keeps what was withdrawn, why, and by whom.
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
	var given *Approval // at the withdrawn row's version, of another sign-off
	for _, r := range rows {
		if !sameSignOff(&r, a) {
			if r.State == "approved" && r.SubjectRevision == a.SubjectRevision {
				given = &r
			}
			continue
		}
		switch {
		case r.ID == a.ID || r.State == "awaiting":
			err = withdrawApproval(tx, in.EventID, &r, reason)
		case r.ID < a.ID || r.State == "approved":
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
// was answered before its sign-off was withdrawn: it is a record, and nothing
// is asked for because of it.
const approvalNotWithdrawn = `NOT EXISTS (
	SELECT 1 FROM state_log l
	 WHERE l.entity_kind = approvals.entity_kind AND l.entity_id = approvals.entity_id
	   AND l.change ->> 'field' = 'approval' AND l.change ->> 'op' = 'withdraw'
	   AND l.change ->> 'approval' = approvals.id::text)`

// isWithdrawn reports whether an approval was answered before its sign-off was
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
