package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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
		return nil, plainly(ErrInvalidInput, "this handoff is already %s", h.State)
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
		return 0, plainly(ErrInvalidInput, "%s is not on the Crew of this project; add them to the Crew first", actorName(tx, toActor))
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
	var column string
	var already bool
	switch actingActor {
	case h.FromActor:
		column, already = "outgoing_accepted_at", !h.OutgoingAcceptedAt.IsZero()
		h.OutgoingAcceptedAt = now
	case h.ToActor:
		column, already = "incoming_accepted_at", !h.IncomingAcceptedAt.IsZero()
		h.IncomingAcceptedAt = now
	default:
		return false, plainly(ErrInvalidInput, "only %s, who leads now, and %s, who would lead next, can accept this handoff",
			actorName(tx, h.FromActor), actorName(tx, h.ToActor))
	}
	if already {
		return false, plainly(ErrInvalidInput, "you already accepted this handoff")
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
// the incoming lead cannot authorize their own handoff. An actor holding
// both roles fills the editor slot first.
func AuthorizeLeadHandoff(tx *sql.Tx, now time.Time, handoffID int64, actingActor string, eventID int64) (bool, error) {
	h, err := lockPendingHandoff(tx, handoffID)
	if err != nil {
		return false, err
	}
	if actingActor == h.ToActor {
		return false, plainly(ErrInvalidInput, "you would lead next, so somebody else has to stand in for the current lead")
	}
	if actingActor == h.EditorAuthorizedBy || actingActor == h.ScienceAuthorizedBy {
		return false, plainly(ErrInvalidInput, "you already stood in for the current lead; the second person has to be somebody else")
	}
	rows, err := tx.Query(`SELECT role FROM project_participants WHERE project_id = $1 AND actor_id = $2`,
		h.ProjectID, actingActor)
	if err != nil {
		return false, fmt.Errorf("read roles of %s: %w", actingActor, err)
	}
	var roles []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			rows.Close()
			return false, fmt.Errorf("read roles of %s: %w", actingActor, err)
		}
		roles = append(roles, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("read roles of %s: %w", actingActor, err)
	}
	editor, science := slices.Contains(roles, "editor"), slices.Contains(roles, "science-lead")
	if editor || science {
		// A Crew role is a label anyone on the Crew can give. On an investigation
		// the people who speak for the institute are the ones who sign ideas off.
		mayEdit, mayLead, err := editorialStanding(tx, h.ProjectID, actingActor)
		if err != nil {
			return false, err
		}
		if editor, science = editor && mayEdit, science && mayLead; !editor && !science {
			return false, plainly(ErrForbidden, "your login does not carry the Editor or Science Lead role, so you cannot stand in for the current lead")
		}
	}

	var slot string
	switch {
	case editor && h.EditorAuthorizedBy == "":
		slot, h.EditorAuthorizedBy = "editor", actingActor
	case science && h.ScienceAuthorizedBy == "":
		slot, h.ScienceAuthorizedBy = "science_lead", actingActor
	case !editor && !science:
		return false, plainly(ErrInvalidInput, "only an editor and a science lead on this project's Crew can stand in for the current lead")
	default:
		return false, plainly(ErrInvalidInput, "somebody with your role on this project already stood in for the current lead")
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
	ready := !h.IncomingAcceptedAt.IsZero() &&
		(!h.OutgoingAcceptedAt.IsZero() || (h.EditorAuthorizedBy != "" && h.ScienceAuthorizedBy != ""))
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
		return false, plainly(ErrInvalidInput, "%s is no longer on the Crew; cancel this handoff and start a new one", actorName(tx, h.ToActor))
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
// derived contributions. The caller is CloseProject, whose transaction holds
// the project row; from then on every other function here refuses the project
// through requireOpenProject. The close row is written once per project; a
// repeat call finds it and writes nothing.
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
