// approvalflow.go is WL-REQ-124's write side: the effective flow snapshot a
// project is stamped with, and the 'awaiting' rows that snapshot demands.
// Everything here is tx-scoped, so the apply and the deliverable-created path
// materialize inside the same event transaction that records what happened
// (WL-REQ-229). The read-side rules — which flow matches, which lanes an entity
// owes — are pure functions in approval_rules.go.

package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// FlowActorID owns every approval row a flow rule mints (WL-REQ-124): the rule
// inserted them, and crediting the policy to whichever human filed the idea
// would misstate who did what.
const FlowActorID = "worklode"

// SetProjectApprovalFlow stamps the effective snapshot on the project.
// Overwrites any previous snapshot: applying is an explicit, event-logged
// act, so this is not the silent change the snapshot exists to prevent.
// A closed project is refused with ErrProjectClosed.
func SetProjectApprovalFlow(tx *sql.Tx, projectID string, snap model.ApprovalFlowSnapshot) error {
	if err := requireOpenProject(tx, projectID); err != nil {
		return err
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return fmt.Errorf("marshal approval flow snapshot: %w", err)
	}
	res, err := tx.Exec(
		`UPDATE projects
		    SET approval_flow = $2, approval_flow_name = $3, approval_flow_rev = $4
		  WHERE id = $1`,
		projectID, raw, snap.Flow.Name, snap.Flow.Rev)
	if err != nil {
		return fmt.Errorf("stamp approval flow on project %s: %w", projectID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("stamp approval flow on project %s: %w", projectID, err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// CheckFlowFits refuses a flow the project cannot follow: reviewers named for
// a sign-off the flow does not have, or who could never give it, and two
// deliverables with the name of one piece, which would block the project for
// good (flowPieceNamed). The caller holds the project's lock.
func CheckFlowFits(tx *sql.Tx, projectID string, snap model.ApprovalFlowSnapshot) error {
	for _, lane := range slices.Sorted(maps.Keys(snap.Reviewers)) {
		i := slices.IndexFunc(snap.Flow.Requirements, func(r model.ApprovalRequirement) bool { return r.Lane == lane })
		if i < 0 {
			return &FieldError{Field: "reviewers", Msg: fmt.Sprintf("The %s flow has no sign-off %q.", snap.Flow.Name, lane)}
		}
		if who := snap.Reviewers[lane]; who != "" {
			if err := checkNamedReviewer(tx, "reviewers", who, snap.Flow.Requirements[i].EntityKind == "deliverable"); err != nil {
				return err
			}
		}
	}
	for _, m := range snap.Flow.Milestones {
		for _, d := range m.Deliverables {
			have, err := deliverablesNamed(tx, projectID, d.Name)
			if err != nil {
				return err
			}
			if len(have) > 1 {
				return plainly(ErrProcess, "the %s flow has one %s, and this project has more: %s and %s. Move one of them to another project first",
					snap.Flow.Name, d.Name, have[0].id, have[1].id)
			}
		}
	}
	return nil
}

// checkNamedReviewer refuses, for one request field, a named reviewer nobody
// knows. personOnly refuses an agent too: it could never give the sign-off.
func checkNamedReviewer(tx *sql.Tx, field, actorID string, personOnly bool) error {
	var kind string
	err := tx.QueryRow(`SELECT kind FROM actors WHERE id = $1`, actorID).Scan(&kind)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return &FieldError{Field: field, Msg: fmt.Sprintf("Worklode knows nobody called %q. A person is known here after their first login.", actorID)}
	case err != nil:
		return fmt.Errorf("look up reviewer %s: %w", actorID, err)
	case personOnly && kind != "human":
		return &FieldError{Field: field, Msg: fmt.Sprintf("%s is an agent. Only a person can sign off a deliverable.", actorID)}
	}
	return nil
}

// ProjectApprovalFlow loads the snapshot; nil when the project has none.
func ProjectApprovalFlow(tx *sql.Tx, projectID string) (*model.ApprovalFlowSnapshot, error) {
	var raw []byte
	err := tx.QueryRow(`SELECT approval_flow FROM projects WHERE id = $1`, projectID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load approval flow of project %s: %w", projectID, err)
	}
	if len(raw) == 0 {
		return nil, nil
	}
	var snap model.ApprovalFlowSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return nil, fmt.Errorf("unmarshal approval flow of project %s: %w", projectID, err)
	}
	return &snap, nil
}

// MaterializeForEntity inserts the 'awaiting' rows the snapshot's flow
// demands of one entity, lane-keyed and idempotent. required_actor comes
// from the reviewer template (snap.Reviewers[lane]) when set, else the
// row carries the lane's required_role. created_by is the system
// 'worklode' actor: the rule inserted these rows (WL-REQ-124). New
// deliverable rows bind subject_revision ” — nothing designated yet.
// Returns how many rows were actually inserted.
func MaterializeForEntity(tx *sql.Tx, now time.Time,
	snap model.ApprovalFlowSnapshot, entityKind, entityID, name string) (int, error) {
	createdBy := FlowActorID
	inserted := 0
	for _, r := range RequirementsForEntity(snap.Flow, entityKind, name) {
		// A named reviewer replaces the role: the template already answers
		// "who owes this decision", so re-demanding the group would refuse a
		// reviewer the project named on purpose.
		role, actor := &r.Role, (*string)(nil)
		if a, ok := snap.Reviewers[r.Lane]; ok && a != "" {
			role, actor = nil, &a
		}
		ok, err := InsertAwaitingApproval(tx, now, entityKind, entityID, "",
			r.Lane, role, actor, &createdBy)
		if err != nil {
			return inserted, err
		}
		if ok {
			inserted++
		}
	}
	return inserted, nil
}

// MaterializeForProject runs MaterializeForEntity over the project's
// existing deliverables — the backfill an apply performs so a flow stamped
// after creation still materializes every requirement (WL-REQ-124: the
// requirement is a visible row, whenever it became a requirement).
func MaterializeForProject(tx *sql.Tx, now time.Time,
	projectID string, snap model.ApprovalFlowSnapshot) (int, error) {
	rows, err := tx.Query(
		`SELECT id, name FROM deliverables WHERE project_id = $1 ORDER BY id`, projectID)
	if err != nil {
		return 0, fmt.Errorf("list deliverables of project %s: %w", projectID, err)
	}
	// Read the whole list before writing: a tx holds one connection, so an
	// INSERT issued with these rows still open would fail.
	type deliverable struct{ id, name string }
	var ds []deliverable
	for rows.Next() {
		var d deliverable
		if err := rows.Scan(&d.id, &d.name); err != nil {
			rows.Close()
			return 0, fmt.Errorf("list deliverables of project %s: %w", projectID, err)
		}
		ds = append(ds, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("list deliverables of project %s: %w", projectID, err)
	}

	total := 0
	for _, d := range ds {
		n, err := MaterializeForEntity(tx, now, snap, "deliverable", d.id, d.name)
		total += n
		if err != nil {
			return total, err
		}
	}
	return total, nil
}
