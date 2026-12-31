package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// InviteParticipant records one invitation (event "crew.invited"). The
// project must exist (ErrNotFound); displayName must be non-blank and role
// valid (ErrInvalidInput). An empty email stores NULL. A second open
// invitation for the same email on the project is ErrInvalidInput.
func InviteParticipant(tx *sql.Tx, now time.Time, projectID, displayName, email, role, invitedBy string, eventID int64) (int64, error) {
	displayName = strings.TrimSpace(displayName)
	email = strings.TrimSpace(email)
	role = strings.TrimSpace(role)
	if displayName == "" {
		return 0, plainly(ErrInvalidInput, "say who is invited: a name is missing")
	}
	if !validParticipantRoles[role] {
		return 0, plainly(ErrInvalidInput, "%q is not a role; the roles are %s",
			role, strings.Join(ParticipantRoles(), ", "))
	}
	if err := requireOpenProject(tx, projectID); err != nil {
		return 0, err
	}
	var by sql.NullString
	if invitedBy != "" {
		if err := requireActor(tx, invitedBy); err != nil {
			return 0, err
		}
		by = sql.NullString{String: invitedBy, Valid: true}
	}
	var id int64
	err := tx.QueryRow(
		`INSERT INTO crew_invitations (project_id, display_name, email, role, invited_at, invited_by)
		 VALUES ($1, $2, NULLIF($3, ''), $4, $5, $6) RETURNING id`,
		projectID, displayName, email, role, now, by).Scan(&id)
	if err != nil {
		if isUniqueViolationOn(err, "crew_invitations_open_email") {
			return 0, plainly(ErrInvalidInput, "%s is already invited to this project", email)
		}
		return 0, fmt.Errorf("invite %s to project %s: %w", displayName, projectID, err)
	}
	return id, LogChange(tx, "project", projectID, eventID, map[string]any{
		"field": "crew", "op": "invite", "invitation": id,
		"display_name": displayName, "email": email, "role": role, "by": invitedBy,
	})
}

// getOpenInvitation reads an invitation for update, the project row first as
// everywhere. ErrNotFound if absent, ErrProjectClosed when its project is,
// ErrInvalidInput if already linked.
func getOpenInvitation(tx *sql.Tx, id int64) (projectID, name, role string, invitedAt time.Time, err error) {
	fail := func(err error) (string, string, string, time.Time, error) {
		if errors.Is(err, sql.ErrNoRows) {
			err = fmt.Errorf("invitation %d: %w", id, ErrNotFound)
		}
		return "", "", "", time.Time{}, err
	}
	if err := tx.QueryRow(`SELECT project_id FROM crew_invitations WHERE id = $1`, id).Scan(&projectID); err != nil {
		return fail(err)
	}
	if err := requireOpenProject(tx, projectID); err != nil {
		return fail(err)
	}
	var linked sql.NullString
	if err := tx.QueryRow(
		`SELECT display_name, role, invited_at, linked_actor FROM crew_invitations WHERE id = $1 FOR UPDATE`, id,
	).Scan(&name, &role, &invitedAt, &linked); err != nil {
		return fail(err)
	}
	if linked.Valid {
		return fail(plainly(ErrInvalidInput, "%s has already joined the Crew as %s", name, actorName(tx, linked.String)))
	}
	return projectID, name, role, invitedAt, nil
}

// LinkInvitation attaches an invitation to an authenticated identity (event
// "crew.invite_linked"). The actor joins the Crew with the invitation's role
// through AddParticipant, so validation, the agent refusal and the
// duplicate-role refusal are shared. The invitation row survives with
// linked_actor and linked_at set (WL-REQ-1605).
func LinkInvitation(tx *sql.Tx, now time.Time, invitationID int64, actorID, by string, eventID int64) error {
	projectID, _, role, invitedAt, err := getOpenInvitation(tx, invitationID)
	if err != nil {
		return err
	}
	if err := AddParticipant(tx, now, projectID, actorID, role, false, false, by, eventID); err != nil {
		return err
	}
	if _, err := tx.Exec(
		`UPDATE crew_invitations SET linked_actor = $2, linked_at = $3 WHERE id = $1`,
		invitationID, actorID, now); err != nil {
		return fmt.Errorf("link invitation %d: %w", invitationID, err)
	}
	return LogChange(tx, "project", projectID, eventID, map[string]any{
		"field": "crew", "op": "invite_link", "invitation": invitationID,
		"actor": actorID, "role": role, "invited_at": invitedAt, "by": by,
	})
}

// WithdrawInvitation deletes an open invitation (event
// "crew.invite_withdrawn"); the event is its history. A linked invitation is
// history itself and is refused (ErrInvalidInput).
func WithdrawInvitation(tx *sql.Tx, now time.Time, invitationID int64, by string, eventID int64) error {
	projectID, name, role, _, err := getOpenInvitation(tx, invitationID)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM crew_invitations WHERE id = $1`, invitationID); err != nil {
		return fmt.Errorf("withdraw invitation %d: %w", invitationID, err)
	}
	return LogChange(tx, "project", projectID, eventID, map[string]any{
		"field": "crew", "op": "invite_withdraw", "invitation": invitationID,
		"display_name": name, "role": role, "by": by,
	})
}

// ListInvitations returns a project's invitations, open first, then by
// invited_at. ErrNotFound if the project does not exist.
func (s *Store) ListInvitations(ctx context.Context, projectID string) ([]model.CrewInvitation, error) {
	if _, err := s.GetProject(ctx, projectID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, display_name, COALESCE(email, ''), role, invited_at,
		        COALESCE(invited_by, ''), COALESCE(linked_actor, ''), linked_at
		   FROM crew_invitations
		  WHERE project_id = $1
		  ORDER BY (linked_actor IS NOT NULL), invited_at, id`, projectID)
	if err != nil {
		return nil, fmt.Errorf("list invitations for project %s: %w", projectID, err)
	}
	defer rows.Close()
	out := []model.CrewInvitation{}
	for rows.Next() {
		var i model.CrewInvitation
		var linkedAt sql.NullTime
		if err := rows.Scan(&i.ID, &i.DisplayName, &i.Email, &i.Role, &i.InvitedAt,
			&i.InvitedBy, &i.LinkedActor, &linkedAt); err != nil {
			return nil, fmt.Errorf("list invitations for project %s: %w", projectID, err)
		}
		if linkedAt.Valid {
			i.LinkedAt = &linkedAt.Time
		}
		out = append(out, i)
	}
	return out, rows.Err()
}
