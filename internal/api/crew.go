// crew.go serves a project's Crew (WL-REQ-123, WL-REQ-343) through the JSON
// API: the roster (GET /api/v1/projects/{id}/participants) and its add and
// remove routes (POST /api/v1/projects/{id}/participants, DELETE
// /api/v1/projects/{id}/participants/{actor}), invitations for people who
// cannot sign in yet (/api/v1/projects/{id}/invitations), the steps of a lead
// handoff (/api/v1/projects/{id}/lead-handoff, WL-REQ-1605), and the two
// derived reads, contributors and Crew history. The SPA's Crew page
// (WL-REQ-1802) and the CLI both call them; accepting a handoff and standing
// in for an unavailable lead are the page's alone.
//
// Each membership change has exactly one write function, recordCrewAdd and
// recordCrewRemove, recorded under event type "crew.member_added" /
// "crew.member_removed" (WL-REQ-1605).
package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// defaultCrewRole is what an add with no role means. Adding someone to the
// Crew without an opinion about what they do is the common case, and spec
// WL-REQ-123 makes the label descriptive rather than load-bearing, so the
// default is a plain word and not a refusal.
const defaultCrewRole = "member"

// recordCrewAdd adds one role-labelled Crew row through RecordEvent under
// event type "crew.member_added" (WL-REQ-126) and returns the member as
// the roster now shows them — every role they hold, not just the one just
// added. source is the event source; by is the acting actor ("" on an open
// instance, stored as NULL).
func (s *server) recordCrewAdd(ctx context.Context, source, projectID, actorID, role string, lead, deputy bool, sub Subject) (model.CrewMember, error) {
	by := sub.ActorID
	actorID = strings.TrimSpace(actorID)
	if actorID == "" {
		return model.CrewMember{}, fmt.Errorf("actor is required: %w", store.ErrInvalidInput)
	}
	role = strings.TrimSpace(role)
	if role == "" {
		role = defaultCrewRole
	}
	now := s.st.Now()

	if err := s.recordEvent(ctx, source, "crew.member_added", map[string]any{
		"project": projectID, "actor": actorID, "roles": []string{role},
		"lead": lead, "deputy": deputy, "by": by,
	}, func(tx *sql.Tx, eventID int64) error {
		if err := requireCrewAuthority(tx, projectID, actorID, deputy, sub); err != nil {
			return err
		}
		return store.AddParticipant(tx, now, projectID, actorID, role, lead, deputy, by, eventID)
	}); err != nil {
		return model.CrewMember{}, err
	}

	// Read the member back off the roster rather than assembling the
	// response from the request: the actor's display name and their other
	// role labels are facts the store holds, and echoing the input would
	// answer with less than what was written.
	crew, err := s.st.ListParticipants(ctx, projectID)
	if err != nil {
		return model.CrewMember{}, err
	}
	for _, p := range crew {
		if p.ActorID == actorID {
			return toCrewMember(p), nil
		}
	}
	return model.CrewMember{}, fmt.Errorf("crew member %s vanished from project %s after the add", actorID, projectID)
}

// requireCrewAuthority is store.RequireCrewAuthority for a request's subject.
func requireCrewAuthority(tx *sql.Tx, projectID, target string, deputy bool, sub Subject) error {
	return store.RequireCrewAuthority(tx, projectID, target, deputy, sub.ActorID, sub.HasRole(RoleAdmin))
}

// requirePlanAuthority is store.RequirePlanAuthority for a request's subject.
func requirePlanAuthority(tx *sql.Tx, kind, id string, sub Subject) error {
	return store.RequirePlanAuthority(tx, kind, id, sub.ActorID, sub.HasRole(RoleAdmin))
}

// listCrewMembers handles GET /api/v1/projects/{id}/participants: the whole
// roster, mapped from store.Participant with toCrewMember. An empty roster
// answers with an empty list (never null — a nil []model.CrewMember marshals
// to null, so the slice is always allocated); an unknown project 404s the
// same way store.ListParticipants's own ErrNotFound does everywhere else.
func (s *server) listCrewMembers(w http.ResponseWriter, r *http.Request) {
	crew, err := s.st.ListParticipants(r.Context(), r.PathValue("id"))
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	members := make([]model.CrewMember, 0, len(crew))
	for _, p := range crew {
		members = append(members, toCrewMember(p))
	}
	pending, err := s.st.PendingLeadHandoff(r.Context(), r.PathValue("id"))
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	invited, err := s.st.ListInvitations(r.Context(), r.PathValue("id"))
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	handoff := toLeadHandoff(pending)
	if pending != nil {
		if handoff.Accept, handoff.Authorize, err = s.leadHandoffActs(r.Context(), *pending, subjectFrom(r)); err != nil {
			s.mapStoreErr(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, model.ParticipantListResponse{
		Participants: members, LeadHandoff: handoff, Invitations: invited})
}

// listCrew handles GET /api/v1/crew: the instance roster of human actors
// (WL-REQ-1795). Never null when empty.
func (s *server) listCrew(w http.ResponseWriter, r *http.Request) {
	crew, err := s.st.ListHumanActors(r.Context())
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, model.CrewListResponse{Crew: crew})
}

// toCrewMember is the one conversion point from the store's aggregated
// Participant to the wire shape (WL-RULE-1349).
func toCrewMember(p store.Participant) model.CrewMember {
	return model.CrewMember{
		Actor:       p.ActorID,
		DisplayName: p.DisplayName,
		Roles:       p.Roles,
		Lead:        p.IsLead,
		Deputy:      p.IsDeputy,
		AddedAt:     p.AddedAt,
	}
}

// addCrewMember handles POST /api/v1/projects/{id}/participants: add one
// role-labelled Crew row and answer 201 with the member as the roster now
// shows them.
func (s *server) addCrewMember(w http.ResponseWriter, r *http.Request) {
	var req model.AddCrewMemberInput
	if err := readJSON(w, r, &req); err != nil {
		s.observeCrewChange("api", "add", "rejected")
		writeBodyErr(w, err)
		return
	}
	member, err := s.recordCrewAdd(r.Context(), "cli", r.PathValue("id"), req.Actor, req.Role, req.Lead, req.Deputy, subjectFrom(r))
	if err != nil {
		s.observeCrewChange("api", "add", crewOutcome(err))
		s.mapStoreErr(w, err)
		return
	}
	s.observeCrewChange("api", "add", "ok")
	writeJSON(w, http.StatusCreated, member)
}

// crewMember reads one member off a project's roster. It is how the remove
// path learns the facts only the store holds — the role rows about to be
// deleted — and an actor with no row is ErrNotFound, the same answer
// store.RemoveParticipant gives.
func (s *server) crewMember(ctx context.Context, projectID, actorID string) (model.CrewMember, error) {
	crew, err := s.st.ListParticipants(ctx, projectID)
	if err != nil {
		return model.CrewMember{}, err
	}
	for _, p := range crew {
		if p.ActorID == actorID {
			return toCrewMember(p), nil
		}
	}
	return model.CrewMember{}, fmt.Errorf("actor %s is not on project %s's crew: %w",
		actorID, projectID, store.ErrNotFound)
}

// recordCrewRemove removes one member from a project's Crew — every role row
// they hold, in one act — through RecordEvent under event type
// "crew.member_removed" (WL-REQ-126). source is the event source; by is the
// acting actor ("" on an open instance).
//
// The payload has to name the roles being removed, and s.recordEvent
// marshals the payload before it runs the mutation, so the roster is read
// first and a member that read cannot describe is refused here rather than
// emitting an empty roles array. The mutation stays the authority on whether
// the removal happened: store.RemoveParticipant re-reads the member's rows
// under FOR UPDATE inside the transaction, and its refusal rolls the event
// back with it — so a roster that changed between the two commits nothing.
// The only residue of that race is a payload one role label stale, which
// needs a concurrent add to the very member being removed.
func (s *server) recordCrewRemove(ctx context.Context, source, projectID, actorID string, sub Subject) error {
	by := sub.ActorID
	actorID = strings.TrimSpace(actorID)
	if actorID == "" {
		return fmt.Errorf("actor is required: %w", store.ErrInvalidInput)
	}
	member, err := s.crewMember(ctx, projectID, actorID)
	if err != nil {
		return err
	}
	now := s.st.Now()
	return s.recordEvent(ctx, source, "crew.member_removed", map[string]any{
		"project": projectID, "actor": actorID, "roles": member.Roles,
		"lead": member.Lead, "by": by,
	}, func(tx *sql.Tx, eventID int64) error {
		if err := requireCrewAuthority(tx, projectID, actorID, false, sub); err != nil {
			return err
		}
		return store.RemoveParticipant(tx, now, projectID, actorID, by, eventID)
	})
}

// removeCrewMember handles DELETE /api/v1/projects/{id}/participants/{actor}:
// drop every role row that actor holds on the project. 204 on success; the
// WL-REQ-1605 guards come back as 422 with the store's message, which names each
// open item the member still owns, so the caller has the responsibility list
// without a second request.
func (s *server) removeCrewMember(w http.ResponseWriter, r *http.Request) {
	err := s.recordCrewRemove(r.Context(), "cli", r.PathValue("id"), r.PathValue("actor"), subjectFrom(r))
	if err != nil {
		s.observeCrewChange("api", "remove", crewOutcome(err))
		s.mapStoreErr(w, err)
		return
	}
	s.observeCrewChange("api", "remove", "ok")
	w.WriteHeader(http.StatusNoContent)
}

// toLeadHandoff is the one conversion point from store.LeadHandoff to its
// wire form. A nil ceremony stays nil.
func toLeadHandoff(h *store.LeadHandoff) *model.LeadHandoff {
	if h == nil {
		return nil
	}
	at := func(t time.Time) *time.Time {
		if t.IsZero() {
			return nil
		}
		return &t
	}
	return &model.LeadHandoff{
		ID: h.ID, Project: h.ProjectID, From: h.FromActor, To: h.ToActor, State: h.State,
		OutgoingAcceptedAt: at(h.OutgoingAcceptedAt), IncomingAcceptedAt: at(h.IncomingAcceptedAt),
		EditorAuthorizedBy: h.EditorAuthorizedBy, ScienceAuthorizedBy: h.ScienceAuthorizedBy,
		RequestedBy: h.RequestedBy, RequestedAt: h.RequestedAt,
	}
}

// leadHandoffActs is what the two steps' routes would answer sub about the
// pending handoff h.
func (s *server) leadHandoffActs(ctx context.Context, h store.LeadHandoff, sub Subject) (accept, authorize *model.LeadHandoffAct, err error) {
	if sub.Via != authSession {
		signIn := model.LeadHandoffAct{Reason: "sign in to the web app to answer this handoff"}
		return &signIn, &signIn, nil
	}
	noAccept, noAuthorize, err := s.st.LeadHandoffRefusals(ctx, h, sub.ActorID)
	if err != nil {
		return nil, nil, err
	}
	act := func(refusal error) *model.LeadHandoffAct {
		if refusal != nil {
			return &model.LeadHandoffAct{Reason: refusal.Error()}
		}
		return &model.LeadHandoffAct{Allowed: true}
	}
	return act(noAccept), act(noAuthorize), nil
}

// requestLeadHandoff handles POST /api/v1/projects/{id}/lead-handoff: open a
// ceremony moving the project's lead to req.To, recorded under
// "crew.lead_handoff_requested" (WL-REQ-1605). The payload names the
// outgoing lead, so the roster is read first; store.RequestLeadHandoff
// re-reads the lead under FOR UPDATE and stays the authority, so a lead that
// changed between the two leaves at most a payload one lead stale.
//
// Asking is not consenting: the lead moves when both leads have accepted, see
// acceptLeadHandoff.
func (s *server) requestLeadHandoff(w http.ResponseWriter, r *http.Request) {
	var req model.RequestLeadHandoffInput
	if err := readJSON(w, r, &req); err != nil {
		s.observeCrewChange("api", "handoff_request", "rejected")
		writeBodyErr(w, err)
		return
	}
	projectID, to := r.PathValue("id"), strings.TrimSpace(req.To)
	ho, err := s.recordLeadHandoffRequest(r.Context(), projectID, to, subjectFrom(r))
	if err != nil {
		s.observeCrewChange("api", "handoff_request", crewOutcome(err))
		s.mapStoreErr(w, err)
		return
	}
	s.observeCrewChange("api", "handoff_request", "ok")
	writeJSON(w, http.StatusCreated, toLeadHandoff(ho))
}

func (s *server) recordLeadHandoffRequest(ctx context.Context, projectID, to string, sub Subject) (*store.LeadHandoff, error) {
	if to == "" {
		return nil, fmt.Errorf("to is required: %w", store.ErrInvalidInput)
	}
	crew, err := s.st.ListParticipants(ctx, projectID)
	if err != nil {
		return nil, err
	}
	from := ""
	for _, p := range crew {
		if p.IsLead {
			from = p.ActorID
		}
	}
	now := s.st.Now()
	if err := s.recordEvent(ctx, "cli", "crew.lead_handoff_requested", map[string]any{
		"project": projectID, "from": from, "to": to, "by": sub.ActorID,
	}, func(tx *sql.Tx, eventID int64) error {
		if err := requireCrewAuthority(tx, projectID, "", false, sub); err != nil {
			return err
		}
		_, err := store.RequestLeadHandoff(tx, now, projectID, to, sub.ActorID, eventID)
		return err
	}); err != nil {
		return nil, err
	}
	return s.st.PendingLeadHandoff(ctx, projectID)
}

// cancelLeadHandoff handles DELETE /api/v1/projects/{id}/lead-handoff: close
// the pending ceremony without moving the lead, recorded under
// "crew.lead_handoff_cancelled". 404 when none is pending; the store refuses
// anyone but the outgoing lead, the incoming lead or the requester.
func (s *server) cancelLeadHandoff(w http.ResponseWriter, r *http.Request) {
	err := s.recordLeadHandoffCancel(r.Context(), r.PathValue("id"), actorIDFrom(r))
	if err != nil {
		s.observeCrewChange("api", "handoff_cancel", crewOutcome(err))
		s.mapStoreErr(w, err)
		return
	}
	s.observeCrewChange("api", "handoff_cancel", "ok")
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) recordLeadHandoffCancel(ctx context.Context, projectID, by string) error {
	ho, err := s.pendingHandoff(ctx, projectID)
	if err != nil {
		return err
	}
	now := s.st.Now()
	return s.recordEvent(ctx, "cli", "crew.lead_handoff_cancelled", map[string]any{
		"project": projectID, "handoff": ho.ID, "from": ho.FromActor, "to": ho.ToActor, "by": by,
	}, func(tx *sql.Tx, eventID int64) error {
		return store.CancelLeadHandoff(tx, now, ho.ID, by, eventID)
	})
}

// acceptLeadHandoff handles POST /api/v1/projects/{id}/lead-handoff/accept:
// the outgoing or the incoming lead agrees to the pending handoff. The act
// that completes it moves the lead. The route takes a live web session and
// refuses bearer tokens: consent to accountability is a person at a browser,
// not a token in a script (WL-REQ-1605).
func (s *server) acceptLeadHandoff(w http.ResponseWriter, r *http.Request) {
	s.takeHandoffStep(w, r, "handoff_accept", "crew.lead_handoff_accepted", store.AcceptLeadHandoff)
}

// authorizeLeadHandoff handles POST
// /api/v1/projects/{id}/lead-handoff/authorize: an editor or a science lead
// of the project stands in for an outgoing lead who cannot accept. It takes
// both of them, and a live web session as accepting does.
func (s *server) authorizeLeadHandoff(w http.ResponseWriter, r *http.Request) {
	s.takeHandoffStep(w, r, "handoff_authorize", "crew.lead_handoff_authorized", store.AuthorizeLeadHandoff)
}

// handoffStep is one act on a pending handoff; it reports whether that act
// completed it.
type handoffStep func(tx *sql.Tx, now time.Time, handoffID int64, actingActor string, eventID int64) (bool, error)

// takeHandoffStep answers with the handoff as the step left it: "completed"
// once the lead has moved, "pending" while somebody else still has to answer.
func (s *server) takeHandoffStep(w http.ResponseWriter, r *http.Request, action, eventType string, step handoffStep) {
	var req model.LeadHandoffStepInput
	if err := readJSON(w, r, &req); err != nil {
		s.observeCrewChange("api", action, "rejected")
		writeBodyErr(w, err)
		return
	}
	ho, err := s.recordHandoffStep(r.Context(), r.PathValue("id"), req.Handoff, eventType, actorIDFrom(r), step)
	if err != nil {
		s.observeCrewChange("api", action, crewOutcome(err))
		s.mapStoreErr(w, err)
		return
	}
	s.observeCrewChange("api", action, "ok")
	writeJSON(w, http.StatusOK, toLeadHandoff(ho))
}

// errHandoffStepMisnamed rolls back a step recorded under the wrong event.
var errHandoffStepMisnamed = errors.New("handoff step recorded under the wrong event")

// recordHandoffStep takes one step under eventType, or under
// "crew.lead_changed" when the step completes the handoff. Only the
// transaction knows which of the two it is, so a step that turns out to be the
// other one is rolled back and recorded again under its right name.
func (s *server) recordHandoffStep(ctx context.Context, projectID string, handoffID int64, eventType, by string, step handoffStep) (*store.LeadHandoff, error) {
	if err := s.openForHandoff(ctx, projectID); err != nil {
		return nil, err
	}
	if handoffID == 0 {
		return nil, &store.FieldError{Field: "handoff", Msg: "required, the id of the handoff you read"}
	}
	ho, err := s.st.LeadHandoffAsRead(ctx, projectID, handoffID)
	if err != nil {
		return nil, err
	}
	now := s.st.Now()
	record := func(completing bool) error {
		typ := eventType
		if completing {
			typ = "crew.lead_changed"
		}
		return s.recordEvent(ctx, "web", typ, map[string]any{
			"project": projectID, "handoff": ho.ID, "from": ho.FromActor, "to": ho.ToActor, "by": by,
		}, func(tx *sql.Tx, eventID int64) error {
			completed, err := step(tx, now, ho.ID, by, eventID)
			if err == nil && completed != completing {
				return errHandoffStepMisnamed
			}
			return err
		})
	}
	// Nothing undoes a step, so one that would have completed the handoff
	// still does the second time.
	if err = record(false); errors.Is(err, errHandoffStepMisnamed) {
		err = record(true)
	}
	if err != nil {
		return nil, err
	}
	return s.st.GetLeadHandoff(ctx, ho.ID)
}

// openForHandoff is ErrNotFound for an unknown project. Closing a project
// cancels its handoff, so a closed one says that it is closed.
func (s *server) openForHandoff(ctx context.Context, projectID string) error {
	life, err := s.st.ProjectLifecycleFacts(ctx, projectID)
	if err != nil {
		return err
	}
	if !life.ClosedAt.IsZero() {
		return store.ErrProjectClosed
	}
	return nil
}

// pendingHandoff is the project's open handoff, or ErrNotFound for the project
// or for the handoff.
func (s *server) pendingHandoff(ctx context.Context, projectID string) (*store.LeadHandoff, error) {
	if err := s.openForHandoff(ctx, projectID); err != nil {
		return nil, err
	}
	ho, err := s.st.PendingLeadHandoff(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if ho == nil {
		return nil, fmt.Errorf("project %s has no pending lead handoff: %w", projectID, store.ErrNotFound)
	}
	return ho, nil
}

// inviteToCrew handles POST /api/v1/projects/{id}/invitations: name somebody
// who will join the Crew once they can sign in, recorded under
// "crew.invited" (WL-REQ-1605). 201 with the invitation.
func (s *server) inviteToCrew(w http.ResponseWriter, r *http.Request) {
	var req model.InviteCrewInput
	if err := readJSON(w, r, &req); err != nil {
		s.observeCrewChange("api", "invite", "rejected")
		writeBodyErr(w, err)
		return
	}
	inv, err := s.recordCrewInvite(r.Context(), r.PathValue("id"), req, subjectFrom(r))
	if err != nil {
		s.observeCrewChange("api", "invite", crewOutcome(err))
		s.mapStoreErr(w, err)
		return
	}
	s.observeCrewChange("api", "invite", "ok")
	writeJSON(w, http.StatusCreated, inv)
}

func (s *server) recordCrewInvite(ctx context.Context, projectID string, req model.InviteCrewInput, sub Subject) (*model.CrewInvitation, error) {
	by := sub.ActorID
	role := strings.TrimSpace(req.Role)
	if role == "" {
		role = defaultCrewRole
	}
	now := s.st.Now()
	var id int64
	if err := s.recordEvent(ctx, "cli", "crew.invited", map[string]any{
		"project": projectID, "display_name": strings.TrimSpace(req.DisplayName), "role": role, "by": by,
	}, func(tx *sql.Tx, eventID int64) (err error) {
		if err := requireCrewAuthority(tx, projectID, "", false, sub); err != nil {
			return err
		}
		if id, err = store.InviteParticipant(tx, now, projectID, req.DisplayName, req.Email, role, by, eventID); err != nil {
			return err
		}
		return store.MergeEventPayload(tx, eventID, map[string]any{"invitation": id})
	}); err != nil {
		return nil, err
	}
	return s.crewInvitation(ctx, projectID, id)
}

// crewInvitation reads one invitation of one project. An id from another
// project is ErrNotFound: the path names both.
func (s *server) crewInvitation(ctx context.Context, projectID string, id int64) (*model.CrewInvitation, error) {
	invited, err := s.st.ListInvitations(ctx, projectID)
	if err != nil {
		return nil, err
	}
	for i := range invited {
		if invited[i].ID == id {
			return &invited[i], nil
		}
	}
	return nil, fmt.Errorf("invitation %d of project %s: %w", id, projectID, store.ErrNotFound)
}

// linkCrewInvitation handles POST
// /api/v1/projects/{id}/invitations/{inv}/link: the invited person can sign in
// now, so they join the Crew with the invitation's role ("crew.invite_linked").
// 200 with the member as the roster shows them.
func (s *server) linkCrewInvitation(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt64(w, r, "inv")
	if !ok {
		s.observeCrewChange("api", "link", "rejected")
		return
	}
	var req model.LinkInvitationInput
	if err := readJSON(w, r, &req); err != nil {
		s.observeCrewChange("api", "link", "rejected")
		writeBodyErr(w, err)
		return
	}
	member, err := s.recordCrewInviteLink(r.Context(), r.PathValue("id"), id, strings.TrimSpace(req.Actor), subjectFrom(r))
	if err != nil {
		s.observeCrewChange("api", "link", crewOutcome(err))
		s.mapStoreErr(w, err)
		return
	}
	s.observeCrewChange("api", "link", "ok")
	writeJSON(w, http.StatusOK, member)
}

func (s *server) recordCrewInviteLink(ctx context.Context, projectID string, id int64, actorID string, sub Subject) (model.CrewMember, error) {
	by := sub.ActorID
	inv, err := s.crewInvitation(ctx, projectID, id)
	if err != nil {
		return model.CrewMember{}, err
	}
	if actorID == "" {
		return model.CrewMember{}, fmt.Errorf("actor is required: %w", store.ErrInvalidInput)
	}
	now := s.st.Now()
	if err := s.recordEvent(ctx, "cli", "crew.invite_linked", map[string]any{
		"project": projectID, "invitation": id, "display_name": inv.DisplayName,
		"actor": actorID, "role": inv.Role, "by": by,
	}, func(tx *sql.Tx, eventID int64) error {
		if err := requireCrewAuthority(tx, projectID, actorID, false, sub); err != nil {
			return err
		}
		return store.LinkInvitation(tx, now, id, actorID, by, eventID)
	}); err != nil {
		return model.CrewMember{}, err
	}
	return s.crewMember(ctx, projectID, actorID)
}

// withdrawCrewInvitation handles DELETE
// /api/v1/projects/{id}/invitations/{inv}: take back an invitation nobody has
// used yet ("crew.invite_withdrawn"). 204; one that was used is history and
// is refused.
func (s *server) withdrawCrewInvitation(w http.ResponseWriter, r *http.Request) {
	id, ok := pathInt64(w, r, "inv")
	if !ok {
		s.observeCrewChange("api", "withdraw", "rejected")
		return
	}
	if err := s.recordCrewInviteWithdrawal(r.Context(), r.PathValue("id"), id, subjectFrom(r)); err != nil {
		s.observeCrewChange("api", "withdraw", crewOutcome(err))
		s.mapStoreErr(w, err)
		return
	}
	s.observeCrewChange("api", "withdraw", "ok")
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) recordCrewInviteWithdrawal(ctx context.Context, projectID string, id int64, sub Subject) error {
	by := sub.ActorID
	inv, err := s.crewInvitation(ctx, projectID, id)
	if err != nil {
		return err
	}
	now := s.st.Now()
	return s.recordEvent(ctx, "cli", "crew.invite_withdrawn", map[string]any{
		"project": projectID, "invitation": id, "display_name": inv.DisplayName, "role": inv.Role, "by": by,
	}, func(tx *sql.Tx, eventID int64) error {
		if err := requireCrewAuthority(tx, projectID, "", false, sub); err != nil {
			return err
		}
		return store.WithdrawInvitation(tx, now, id, by, eventID)
	})
}

// listContributors handles GET /api/v1/projects/{id}/contributors: everyone
// who was ever given a task in the project, derived from assignment history
// (WL-REQ-764) and never edited.
func (s *server) listContributors(w http.ResponseWriter, r *http.Request) {
	out, err := s.st.ListContributors(r.Context(), r.PathValue("id"))
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, model.ContributorListResponse{Contributors: out})
}

// listCrewHistory handles GET /api/v1/projects/{id}/crew-history: who joined,
// left, was invited and led, told in sentences, newest first.
func (s *server) listCrewHistory(w http.ResponseWriter, r *http.Request) {
	out, err := s.st.ListCrewHistory(r.Context(), r.PathValue("id"))
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, model.CrewHistoryResponse{History: out})
}

// crewRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var crewRouteDocs = map[string]routeDoc{
	"GET /api/v1/crew": {
		summary:   "List the instance's human actors",
		responses: map[int]any{http.StatusOK: model.CrewListResponse{}},
	},
	"GET /api/v1/projects/{id}/participants": {
		summary:   "List a project's Crew roster",
		responses: map[int]any{http.StatusOK: model.ParticipantListResponse{}},
	},
	"POST /api/v1/projects/{id}/participants": {
		summary:   "Add a member to a project's Crew",
		request:   model.AddCrewMemberInput{},
		responses: map[int]any{http.StatusCreated: model.CrewMember{}},
	},
	"DELETE /api/v1/projects/{id}/participants/{actor}": {
		summary:   "Remove a member from a project's Crew",
		responses: map[int]any{http.StatusNoContent: nil},
	},
	"POST /api/v1/projects/{id}/lead-handoff": {
		summary:   "Request a lead handoff; the lead moves once both leads have accepted",
		request:   model.RequestLeadHandoffInput{},
		responses: map[int]any{http.StatusCreated: model.LeadHandoff{}},
	},
	"DELETE /api/v1/projects/{id}/lead-handoff": {
		summary:   "Cancel the pending lead handoff",
		responses: map[int]any{http.StatusNoContent: nil},
	},
	"POST /api/v1/projects/{id}/lead-handoff/accept": {
		summary:   "Accept the pending lead handoff as its outgoing or incoming lead",
		request:   model.LeadHandoffStepInput{},
		responses: map[int]any{http.StatusOK: model.LeadHandoff{}, http.StatusConflict: model.ErrorResponse{}},
	},
	"POST /api/v1/projects/{id}/lead-handoff/authorize": {
		summary:   "Stand in for an outgoing lead who cannot accept, as editor or science lead",
		request:   model.LeadHandoffStepInput{},
		responses: map[int]any{http.StatusOK: model.LeadHandoff{}, http.StatusConflict: model.ErrorResponse{}},
	},
	"POST /api/v1/projects/{id}/invitations": {
		summary:   "Invite a person to a project's Crew before they can sign in",
		request:   model.InviteCrewInput{},
		responses: map[int]any{http.StatusCreated: model.CrewInvitation{}},
	},
	"POST /api/v1/projects/{id}/invitations/{inv}/link": {
		summary:   "Put an invited person on the Crew as the actor they sign in as",
		request:   model.LinkInvitationInput{},
		responses: map[int]any{http.StatusOK: model.CrewMember{}},
	},
	"DELETE /api/v1/projects/{id}/invitations/{inv}": {
		summary:   "Withdraw an invitation nobody has used yet",
		responses: map[int]any{http.StatusNoContent: nil},
	},
	"GET /api/v1/projects/{id}/contributors": {
		summary:   "List everyone ever given a task in a project",
		responses: map[int]any{http.StatusOK: model.ContributorListResponse{}},
	},
	"GET /api/v1/projects/{id}/crew-history": {
		summary:   "Tell the changes to a project's Crew, newest first",
		responses: map[int]any{http.StatusOK: model.CrewHistoryResponse{}},
	},
}
