// approvalbyhand.go is the asking side of a sign-off somebody adds by hand
// (WL-REQ-1607); approvalwithdraw.go takes one back.
package store

import (
	"database/sql"
	"strconv"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// RequireByHand files the sign-off that in asks for in the name of by, and
// returns it and whether it is new. One that names no lane is known by whom it
// asks: the same role or person again is the sign-off already there, anybody
// else gets one of their own (byHandLane). A lane that in names is asked of one
// role or person at a version; for another one it is ErrProcess. The other
// refusals are adhocApprovalRevision's.
func RequireByHand(tx *sql.Tx, now time.Time, in model.RequireApprovalInput, by string) (*Approval, bool, error) {
	revision, err := adhocApprovalRevision(tx, in.EntityKind, in.EntityID, in.Lane, in.Actor, in.Revision)
	if err != nil {
		return nil, false, err
	}
	lane, role, actor := in.Lane, textPtr(in.Role), textPtr(in.Actor)
	if lane == "" {
		rows, err := ListApprovalsForEntity(tx, in.EntityKind, in.EntityID)
		if err != nil {
			return nil, false, err
		}
		for _, a := range rows {
			if a.SubjectRevision == revision && unnamed(&a) && asksOf(&a, role, actor) {
				return &a, false, nil
			}
		}
		lane = byHandLane(rows, in.EntityKind, role, actor)
	}
	added, err := InsertAwaitingApproval(tx, now, in.EntityKind, in.EntityID, revision, lane, role, actor, textPtr(by))
	if err != nil {
		return nil, false, err
	}
	a, err := ApprovalByKey(tx, in.EntityKind, in.EntityID, revision, lane)
	if err != nil {
		return nil, false, err
	}
	// Whoever names nobody means the lane, whoever it asks.
	if !added && (role != nil || actor != nil) && !asksOf(a, role, actor) {
		asked := "nobody in particular"
		if a.RequiredRole != nil {
			asked = "the " + strings.ReplaceAll(*a.RequiredRole, "-", " ")
		} else if a.RequiredActor != nil {
			asked = actorName(tx, *a.RequiredActor)
		}
		return nil, false, plainly(ErrProcess, "this version already has a sign-off called “%s”, asked of %s: choose another name for yours", lane, asked)
	}
	return a, added, nil
}

// textPtr maps "" to NULL, for the approvals columns where absent and empty
// are the same thing.
func textPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// asksOf reports whether a asks exactly this role or person.
func asksOf(a *Approval, role, actor *string) bool {
	return deref(a.RequiredRole) == deref(role) && deref(a.RequiredActor) == deref(actor)
}

// unnamed reports whether a is a sign-off in a lane nobody named. The review
// the GitHub ingest opens with a pull request is not one of these.
func unnamed(a *Approval) bool {
	return a.ReviewKind == "review" && (model.LaneByHand(a.Lane) || a.Lane == "" && (a.EntityKind != "pr" || a.CreatedBy != nil))
}

// byHandLane is the lane of a sign-off somebody asks of a role or a person
// without naming one. rows are the entity's approvals. A lane stays with whom
// it asks, on every version: they keep the one they have. The first gets the
// plain lane, "", or ApprovalLaneByHand on a pull request, whose own review
// has "". Anybody after them gets one that says whom it asks.
func byHandLane(rows []Approval, kind string, role, actor *string) string {
	plain := ""
	if kind == "pr" {
		plain = model.ApprovalLaneByHand
	}
	lanes, others := []string{}, map[string]bool{"": kind == "pr"}
	for _, a := range rows {
		switch {
		case !unnamed(&a):
		case asksOf(&a, role, actor):
			lanes = append(lanes, a.Lane)
		default:
			others[a.Lane] = true
		}
	}
	for _, lane := range append(lanes, plain) {
		if !others[lane] {
			return lane
		}
	}
	switch {
	case role != nil:
		return model.ApprovalLaneByHand + "/role:" + *role
	case actor != nil:
		return model.ApprovalLaneByHand + "/person:" + *actor
	}
	return model.ApprovalLaneByHand + "/anybody"
}

// sameSignOff reports whether two approvals of one entity are the same
// sign-off at two versions, both asked for by hand. Rows of an unnamed lane
// from before it stayed with whom it asks (byHandLane) are, when they ask the
// same role or person.
func sameSignOff(a, b *Approval) bool {
	return a.Lane == b.Lane && a.ReviewKind == b.ReviewKind && addedByHand(*a) && addedByHand(*b) &&
		(!unnamed(a) || asksOf(a, b.RequiredRole, b.RequiredActor))
}

// sameSignOffSQL is sameSignOff in a query, for the approvals row n and a row a
// asked for by hand.
const sameSignOffSQL = `(n.lane = a.lane AND n.review_kind = a.review_kind AND ` + addedByHandSQL + `
	AND ((a.lane <> '' AND a.lane <> '` + model.ApprovalLaneByHand + `' AND a.lane NOT LIKE '` + model.ApprovalLaneByHand + `/%')
	     OR (n.required_role, n.required_actor) IS NOT DISTINCT FROM (a.required_role, a.required_actor)))`

// lockSubject locks what a sign-off is asked for on, so that two people who
// ask at once are told apart by what the other one asked. A pull request is
// locked where its head is read (DefaultSubjectRevision).
func lockSubject(tx *sql.Tx, kind, id string) error {
	switch kind {
	case "deliverable":
		return lockRow(tx, "deliverables", id)
	case "task":
		return lockRow(tx, "tasks", id)
	case "doc":
		if doc, ok := model.DocIDFromEntityID(id); ok {
			return lockRow(tx, "docs", strconv.FormatInt(doc, 10))
		}
	}
	return nil
}
