package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// LeadHandoff is one lead-handoff ceremony (WL-REQ-1605), a
// crew_lead_handoffs row. The ceremony spans sessions and people, so each
// step is an act against this row. Zero times and empty strings mean the
// step has not happened.
type LeadHandoff struct {
	ID                  int64
	ProjectID           string
	FromActor           string
	ToActor             string
	State               string // pending | completed | cancelled
	OutgoingAcceptedAt  time.Time
	IncomingAcceptedAt  time.Time
	EditorAuthorizedBy  string
	ScienceAuthorizedBy string
	RequestedBy         string
	RequestedAt         time.Time
	ResolvedAt          time.Time
}

const leadHandoffColumns = `id, project_id, from_actor, to_actor, state,
	outgoing_accepted_at, incoming_accepted_at,
	editor_authorized_by, science_lead_authorized_by,
	requested_by, requested_at, resolved_at`

func scanLeadHandoff(row interface{ Scan(...any) error }) (*LeadHandoff, error) {
	var h LeadHandoff
	var outAt, inAt, resolved sql.NullTime
	var editor, science, by sql.NullString
	if err := row.Scan(&h.ID, &h.ProjectID, &h.FromActor, &h.ToActor, &h.State,
		&outAt, &inAt, &editor, &science, &by, &h.RequestedAt, &resolved); err != nil {
		return nil, err
	}
	h.OutgoingAcceptedAt, h.IncomingAcceptedAt, h.ResolvedAt = outAt.Time, inAt.Time, resolved.Time
	h.EditorAuthorizedBy, h.ScienceAuthorizedBy, h.RequestedBy = editor.String, science.String, by.String
	return &h, nil
}

// PendingLeadHandoff returns projectID's open ceremony, or nil when there
// is none.
func (s *Store) PendingLeadHandoff(ctx context.Context, projectID string) (*LeadHandoff, error) {
	h, err := scanLeadHandoff(s.db.QueryRowContext(ctx,
		`SELECT `+leadHandoffColumns+` FROM crew_lead_handoffs
		  WHERE project_id = $1 AND state = 'pending'`, projectID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("pending lead handoff for project %s: %w", projectID, err)
	}
	return h, nil
}

// GetLeadHandoff returns one ceremony in whatever state it is, which is how
// the act that completed it reads it back. ErrNotFound if there is none.
func (s *Store) GetLeadHandoff(ctx context.Context, id int64) (*LeadHandoff, error) {
	h, err := scanLeadHandoff(s.db.QueryRowContext(ctx,
		`SELECT `+leadHandoffColumns+` FROM crew_lead_handoffs WHERE id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("lead handoff %d: %w", id, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("read lead handoff %d: %w", id, err)
	}
	return h, nil
}

// LeadHandoffAsRead returns projectID's pending ceremony when it is still
// ceremony id, the one the caller read. Otherwise it says what became of that
// one, so consent given on an old page never counts for a newer handoff.
func (s *Store) LeadHandoffAsRead(ctx context.Context, projectID string, id int64) (*LeadHandoff, error) {
	pending, err := s.PendingLeadHandoff(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if pending != nil && pending.ID == id {
		return pending, nil
	}
	read, err := s.GetLeadHandoff(ctx, id)
	switch {
	case err != nil:
		return nil, err
	case read.ProjectID != projectID:
		return nil, fmt.Errorf("lead handoff %d of project %s: %w", id, projectID, ErrNotFound)
	case pending != nil:
		return nil, plainly(ErrStaleRevision, "this handoff is over and another one is under way; read that one before you answer it")
	}
	return nil, read.over()
}

// over refuses a step on a ceremony that is no longer pending. Somebody may
// have finished or cancelled it after the caller read it, so it is
// ErrStaleRevision, and to a caller that read nothing ErrInvalidInput.
func (h *LeadHandoff) over() error {
	kind := errors.Join(ErrStaleRevision, ErrInvalidInput)
	if h.State == "completed" {
		return plainly(kind, "this handoff is finished: the lead has already changed")
	}
	return plainly(kind, "this handoff was cancelled, so the lead stays as it was")
}

// ready reports whether the ceremony is satisfied: the incoming lead accepted,
// and either the outgoing lead did or both authorizations stand in for them.
func (h *LeadHandoff) ready() bool {
	return !h.IncomingAcceptedAt.IsZero() &&
		(!h.OutgoingAcceptedAt.IsZero() || (h.EditorAuthorizedBy != "" && h.ScienceAuthorizedBy != ""))
}

// accept records actor's acceptance on h, or refuses it. column is where it
// is stored.
func (h *LeadHandoff) accept(tx *sql.Tx, actor string, now time.Time) (column string, err error) {
	var at *time.Time
	switch actor {
	case h.FromActor:
		column, at = "outgoing_accepted_at", &h.OutgoingAcceptedAt
	case h.ToActor:
		column, at = "incoming_accepted_at", &h.IncomingAcceptedAt
	default:
		return "", plainly(ErrInvalidInput, "only %s, who leads now, and %s, who would lead next, can accept this handoff",
			actorName(tx, h.FromActor), actorName(tx, h.ToActor))
	}
	if !at.IsZero() {
		return "", plainly(ErrInvalidInput, "you already accepted this handoff")
	}
	*at = now
	return column, nil
}

// authorize records actor's authorization on h, or refuses it. slot is the
// role it is given in; an actor holding both roles fills the editor slot
// first. Standing in is for an outgoing lead who is unavailable
// (WL-REQ-1605), so nobody does it for one who accepted or who is acting.
func (h *LeadHandoff) authorize(tx *sql.Tx, actor string) (slot string, err error) {
	switch {
	case !h.OutgoingAcceptedAt.IsZero():
		return "", plainly(ErrInvalidInput, "%s has accepted, so nobody has to stand in", actorName(tx, h.FromActor))
	case actor == h.FromActor:
		return "", plainly(ErrInvalidInput, "you lead this project, so accept the handoff instead")
	case actor == h.ToActor:
		return "", plainly(ErrInvalidInput, "you would lead next, so somebody else has to stand in for the current lead")
	case actor != "" && (actor == h.EditorAuthorizedBy || actor == h.ScienceAuthorizedBy):
		return "", plainly(ErrInvalidInput, "you already stood in for the current lead; the second person has to be somebody else")
	}
	var editor, science bool
	if err := tx.QueryRow(`SELECT count(*) FILTER (WHERE role = 'editor') > 0,
	                              count(*) FILTER (WHERE role = 'science-lead') > 0
	                         FROM project_participants WHERE project_id = $1 AND actor_id = $2`,
		h.ProjectID, actor).Scan(&editor, &science); err != nil {
		return "", fmt.Errorf("read roles of %s: %w", actor, err)
	}
	if !editor && !science {
		return "", plainly(ErrInvalidInput, "only an editor and a science lead on this project's Crew can stand in for the current lead")
	}
	// A Crew role is a label anyone on the Crew can give. On an investigation
	// the people who speak for the institute are the ones who sign ideas off.
	mayEdit, mayLead, err := editorialStanding(tx, h.ProjectID, actor)
	if err != nil {
		return "", err
	}
	if editor, science = editor && mayEdit, science && mayLead; !editor && !science {
		return "", plainly(ErrForbidden, "your login does not carry the Editor or Science Lead role, so you cannot stand in for the current lead")
	}
	switch {
	case editor && h.EditorAuthorizedBy == "":
		slot, h.EditorAuthorizedBy = "editor", actor
	case science && h.ScienceAuthorizedBy == "":
		slot, h.ScienceAuthorizedBy = "science_lead", actor
	default:
		return "", plainly(ErrInvalidInput, "somebody with your role on this project already stood in for the current lead")
	}
	return slot, nil
}

// incomingLeft refuses the act that would complete h once its incoming lead
// has left the Crew.
func (h *LeadHandoff) incomingLeft(tx *sql.Tx) error {
	return plainly(ErrInvalidInput, "%s. Cancel this handoff and start a new one", notOnCrew(tx, h.ToActor))
}

// LeadHandoffRefusals says why actor cannot accept, or cannot authorize, the
// pending ceremony h now; nil means that they can. AcceptLeadHandoff and
// AuthorizeLeadHandoff refuse by the same rules, so a page offers exactly
// what the write takes.
func (s *Store) LeadHandoffRefusals(ctx context.Context, h LeadHandoff, actor string) (accept, authorize, err error) {
	err = s.Tx(ctx, func(tx *sql.Tx) error {
		var member bool
		if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM project_participants WHERE project_id = $1 AND actor_id = $2)`,
			h.ProjectID, h.ToActor).Scan(&member); err != nil {
			return fmt.Errorf("check crew member %s: %w", h.ToActor, err)
		}
		// Each act is tried on a copy
		try := func(act func(h *LeadHandoff) error) (refusal, err error) {
			after := h
			switch refusal = act(&after); {
			case refusal == nil && after.ready() && !member:
				return h.incomingLeft(tx), nil
			case refusal != nil && !errors.Is(refusal, ErrInvalidInput) && !errors.Is(refusal, ErrForbidden):
				return nil, refusal
			}
			return refusal, nil
		}
		var err error
		if accept, err = try(func(h *LeadHandoff) error { _, err := h.accept(tx, actor, s.Now()); return err }); err != nil {
			return err
		}
		authorize, err = try(func(h *LeadHandoff) error { _, err := h.authorize(tx, actor); return err })
		return err
	})
	return accept, authorize, err
}

// lockPendingHandoff reads a ceremony under a row lock and refuses one that
// is no longer pending. The project row is locked first, so moving the lead
// and an act only the lead may take cannot pass each other, and a closed
// project refuses every step.
func lockPendingHandoff(tx *sql.Tx, handoffID int64) (*LeadHandoff, error) {
	var projectID string
	err := tx.QueryRow(`SELECT project_id FROM crew_lead_handoffs WHERE id = $1`, handoffID).Scan(&projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("lead handoff %d: %w", handoffID, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("read lead handoff %d: %w", handoffID, err)
	}
	if err := requireOpenProject(tx, projectID); err != nil {
		return nil, err
	}
	h, err := scanLeadHandoff(tx.QueryRow(
		`SELECT `+leadHandoffColumns+` FROM crew_lead_handoffs WHERE id = $1 FOR UPDATE`, handoffID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("lead handoff %d: %w", handoffID, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("read lead handoff %d: %w", handoffID, err)
	}
	if h.State != "pending" {
		return nil, h.over()
	}
	return h, nil
}

func logHandoff(tx *sql.Tx, h *LeadHandoff, eventID int64, op, by string, extra map[string]any) error {
	change := map[string]any{
		"field": "lead_handoff", "op": op, "handoff": h.ID,
		"from": h.FromActor, "to": h.ToActor, "by": by,
	}
	for k, v := range extra {
		change[k] = v
	}
	return LogChange(tx, "project", h.ProjectID, eventID, change)
}

// RequestLeadHandoff opens a ceremony moving projectID's lead to toActor
// (WL-REQ-1605). The project must have a lead (a leadless project sets its
// first lead through AddParticipant), toActor must be a human Crew member
// other than the lead, and only one ceremony per project may be pending.
// An empty by stores NULL, the AddParticipant convention.
func RequestLeadHandoff(tx *sql.Tx, now time.Time, projectID, toActor, by string, eventID int64) (int64, error) {
	if err := requireOpenProject(tx, projectID); err != nil {
		return 0, err
	}
	var from string
	err := tx.QueryRow(`SELECT actor_id FROM project_participants
	                    WHERE project_id = $1 AND is_lead FOR UPDATE`, projectID).Scan(&from)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, plainly(ErrInvalidInput, "this project has no lead to hand off; add someone to the Crew as lead instead")
	}
	if err != nil {
		return 0, fmt.Errorf("read lead of project %s: %w", projectID, err)
	}
	if toActor == from {
		return 0, plainly(ErrInvalidInput, "%s already leads this project", actorName(tx, toActor))
	}
	var member bool
	if err := tx.QueryRow(`SELECT EXISTS (
	        SELECT 1 FROM project_participants pp JOIN actors a ON a.id = pp.actor_id
	         WHERE pp.project_id = $1 AND pp.actor_id = $2 AND a.kind = 'human')`,
		projectID, toActor).Scan(&member); err != nil {
		return 0, fmt.Errorf("check crew member %s: %w", toActor, err)
	}
	if !member {
		return 0, plainly(ErrInvalidInput, "%s. Add them to the Crew first", notOnCrew(tx, toActor))
	}
	var requestedBy sql.NullString
	if by != "" {
		if err := requireActor(tx, by); err != nil {
			return 0, err
		}
		requestedBy = sql.NullString{String: by, Valid: true}
	}

	h := &LeadHandoff{ProjectID: projectID, FromActor: from, ToActor: toActor}
	if err := tx.QueryRow(
		`INSERT INTO crew_lead_handoffs (project_id, from_actor, to_actor, state, requested_by, requested_at)
		 VALUES ($1, $2, $3, 'pending', $4, $5) RETURNING id`,
		projectID, from, toActor, requestedBy, now.UTC()).Scan(&h.ID); err != nil {
		if isUniqueViolationOn(err, "crew_lead_handoffs_one_pending") {
			return 0, plainly(ErrInvalidInput, "a handoff of the lead is already under way; finish or cancel it first")
		}
		return 0, fmt.Errorf("request lead handoff on project %s: %w", projectID, err)
	}
	return h.ID, logHandoff(tx, h, eventID, "request", by, nil)
}

// AcceptLeadHandoff records the outgoing or incoming lead's acceptance and
// completes the ceremony when that satisfies it.
func AcceptLeadHandoff(tx *sql.Tx, now time.Time, handoffID int64, actingActor string, eventID int64) (bool, error) {
	h, err := lockPendingHandoff(tx, handoffID)
	if err != nil {
		return false, err
	}
	column, err := h.accept(tx, actingActor, now)
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE crew_lead_handoffs SET `+column+` = $2 WHERE id = $1`,
		handoffID, now.UTC()); err != nil {
		return false, fmt.Errorf("accept lead handoff %d: %w", handoffID, err)
	}
	return completeIfReady(tx, now, h, eventID, "accept", actingActor)
}

// AuthorizeLeadHandoff is the outgoing-lead-unavailable path: an editor
// and a science lead of the project jointly stand in for the outgoing
// lead's acceptance. The two slots must be filled by different actors, and
// neither lead can fill one.
func AuthorizeLeadHandoff(tx *sql.Tx, now time.Time, handoffID int64, actingActor string, eventID int64) (bool, error) {
	h, err := lockPendingHandoff(tx, handoffID)
	if err != nil {
		return false, err
	}
	slot, err := h.authorize(tx, actingActor)
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE crew_lead_handoffs SET `+slot+`_authorized_by = $2, `+slot+`_authorized_at = $3
	                       WHERE id = $1`, handoffID, actingActor, now.UTC()); err != nil {
		return false, fmt.Errorf("authorize lead handoff %d: %w", handoffID, err)
	}
	return completeIfReady(tx, now, h, eventID, "authorize", actingActor, "slot", slot)
}

// editorialStanding reports whether an actor's login groups hold the roles of
// the project's two editorial sign-offs. A project whose flow names none asks
// for none.
func editorialStanding(tx *sql.Tx, projectID, actorID string) (editor, science bool, err error) {
	var raw, groups []byte
	if err := tx.QueryRow(`SELECT p.approval_flow, a.groups FROM projects p, actors a WHERE p.id = $1 AND a.id = $2`,
		projectID, actorID).Scan(&raw, &groups); err != nil {
		return false, false, fmt.Errorf("read the login groups of %s: %w", actorID, err)
	}
	editor, science = true, true
	if raw == nil {
		return editor, science, nil
	}
	var snap model.ApprovalFlowSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return false, false, fmt.Errorf("approval flow of project %s: %w", projectID, err)
	}
	var held []string
	if err := json.Unmarshal(groups, &held); err != nil && groups != nil {
		return false, false, fmt.Errorf("login groups of %s: %w", actorID, err)
	}
	for _, r := range snap.Flow.Requirements {
		switch r.Lane {
		case editorialLane + "editor":
			editor = QualifiedForRole(&r.Role, held)
		case editorialLane + "science-lead":
			science = QualifiedForRole(&r.Role, held)
		}
	}
	return editor, science, nil
}

// completeIfReady logs the act and, when the ceremony is satisfied
// (incoming acceptance plus the outgoing acceptance or both
// authorizations), moves the lead flag and closes the ceremony in the same
// transaction.
func completeIfReady(tx *sql.Tx, now time.Time, h *LeadHandoff, eventID int64, op, by string, kv ...string) (bool, error) {
	extra := map[string]any{}
	for i := 0; i+1 < len(kv); i += 2 {
		extra[kv[i]] = kv[i+1]
	}
	ready := h.ready()
	extra["completed"] = ready
	if !ready {
		return false, logHandoff(tx, h, eventID, op, by, extra)
	}

	// Lock both parties' Crew rows, then find the incoming lead's earliest.
	var firstRole string
	rows, err := tx.Query(`SELECT actor_id, role FROM project_participants
	                        WHERE project_id = $1 AND actor_id IN ($2, $3)
	                        ORDER BY added_at, role FOR UPDATE`, h.ProjectID, h.FromActor, h.ToActor)
	if err != nil {
		return false, fmt.Errorf("lock crew rows for lead handoff %d: %w", h.ID, err)
	}
	for rows.Next() {
		var actor, role string
		if err := rows.Scan(&actor, &role); err != nil {
			rows.Close()
			return false, fmt.Errorf("lock crew rows for lead handoff %d: %w", h.ID, err)
		}
		if actor == h.ToActor && firstRole == "" {
			firstRole = role
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("lock crew rows for lead handoff %d: %w", h.ID, err)
	}
	if firstRole == "" {
		return false, h.incomingLeft(tx)
	}

	// Clear the old lead first (project_participants_one_lead). A deputy
	// becoming lead drops the deputy flag
	// (project_participants_one_flag_per_actor).
	if _, err := tx.Exec(`UPDATE project_participants SET is_lead = false
	                       WHERE project_id = $1 AND is_lead`, h.ProjectID); err != nil {
		return false, fmt.Errorf("clear lead of project %s: %w", h.ProjectID, err)
	}
	if _, err := tx.Exec(`UPDATE project_participants SET is_deputy = false
	                       WHERE project_id = $1 AND actor_id = $2`, h.ProjectID, h.ToActor); err != nil {
		return false, fmt.Errorf("clear deputy flag of %s: %w", h.ToActor, err)
	}
	if _, err := tx.Exec(`UPDATE project_participants SET is_lead = true
	                       WHERE project_id = $1 AND actor_id = $2 AND role = $3`,
		h.ProjectID, h.ToActor, firstRole); err != nil {
		return false, fmt.Errorf("set lead of project %s: %w", h.ProjectID, err)
	}
	if _, err := tx.Exec(`UPDATE crew_lead_handoffs SET state = 'completed', resolved_at = $2 WHERE id = $1`,
		h.ID, now.UTC()); err != nil {
		return false, fmt.Errorf("complete lead handoff %d: %w", h.ID, err)
	}
	return true, logHandoff(tx, h, eventID, op, by, extra)
}

// CancelLeadHandoff closes a pending ceremony without moving the lead. Only
// the outgoing lead, the incoming lead, or the requester may cancel.
func CancelLeadHandoff(tx *sql.Tx, now time.Time, handoffID int64, by string, eventID int64) error {
	h, err := lockPendingHandoff(tx, handoffID)
	if err != nil {
		return err
	}
	if by != h.FromActor && by != h.ToActor && (by == "" || by != h.RequestedBy) {
		return plainly(ErrInvalidInput, "only %s, %s or the person who asked for this handoff can cancel it",
			actorName(tx, h.FromActor), actorName(tx, h.ToActor))
	}
	return cancelLeadHandoff(tx, now, h, by, eventID)
}

// cancelLeadHandoff is the cancel core without the party check, for project
// close, which cancels whatever ceremony is open.
func cancelLeadHandoff(tx *sql.Tx, now time.Time, h *LeadHandoff, by string, eventID int64) error {
	if _, err := tx.Exec(`UPDATE crew_lead_handoffs SET state = 'cancelled', resolved_at = $2 WHERE id = $1`,
		h.ID, now.UTC()); err != nil {
		return fmt.Errorf("cancel lead handoff %d: %w", h.ID, err)
	}
	return logHandoff(tx, h, eventID, "cancel", by, nil)
}

// CloseCrew is the crew half of closing a project (WL-REQ-1605): it
// cancels any pending lead-handoff ceremony and records the crew as closed
// in the change log. It deletes nothing: the participant rows, linked
// invitations, and events are the preserved roster, role history, and
// derived contributions. The caller is the project-close transaction
// (WL-PLAN-101), which also owns refusing new crew mutations on a closed
// project; this function is written to be callable from that transaction
// and idempotent when nothing is pending. The refusal needs WL-PLAN-101's
// project-state fact and gates before the crew functions are called, so
// they need no change for it. The close row is written once per project;
// a repeat call finds it and writes nothing.
func CloseCrew(tx *sql.Tx, now time.Time, projectID, by string, eventID int64) error {
	h, err := scanLeadHandoff(tx.QueryRow(
		`SELECT `+leadHandoffColumns+` FROM crew_lead_handoffs
		  WHERE project_id = $1 AND state = 'pending' FOR UPDATE`, projectID))
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return fmt.Errorf("read pending lead handoff of project %s: %w", projectID, err)
	default:
		if err := cancelLeadHandoff(tx, now, h, by, eventID); err != nil {
			return err
		}
	}
	var closed bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM state_log
	        WHERE entity_kind = 'project' AND entity_id = $1
	          AND change @> '{"field":"crew","op":"close"}')`, projectID).Scan(&closed); err != nil {
		return fmt.Errorf("check crew close of project %s: %w", projectID, err)
	}
	if closed {
		return nil
	}
	return LogChange(tx, "project", projectID, eventID, map[string]any{"field": "crew", "op": "close", "by": by})
}
