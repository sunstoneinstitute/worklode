// crew.go serves a project's Crew (WL-REQ-123, WL-REQ-343) through the JSON
// API: the roster (GET /api/v1/projects/{id}/participants) and its add and
// remove routes (POST /api/v1/projects/{id}/participants, DELETE
// /api/v1/projects/{id}/participants/{actor}), plus the steps of a lead
// handoff (/api/v1/projects/{id}/lead-handoff, WL-REQ-1605). The SPA's Crew
// page (WL-REQ-1802) and the CLI both call them, except that accepting and
// authorizing a handoff are the page's alone.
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
func (s *server) recordCrewAdd(ctx context.Context, source, projectID, actorID, role string, lead, deputy bool, by string) (model.CrewMember, error) {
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
	handoff := toLeadHandoff(pending)
	if pending != nil {
		sub := subjectFrom(r)
		accept, authorize := handoffAct(sub, *pending, crew, checkAccept), handoffAct(sub, *pending, crew, checkAuthorize)
		handoff.Accept, handoff.Authorize = &accept, &authorize
	}
	writeJSON(w, http.StatusOK, model.ParticipantListResponse{Participants: members, LeadHandoff: handoff})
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
	member, err := s.recordCrewAdd(r.Context(), "cli", r.PathValue("id"), req.Actor, req.Role, req.Lead, req.Deputy, actorIDFrom(r))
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
func (s *server) recordCrewRemove(ctx context.Context, source, projectID, actorID, by string) error {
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
		return store.RemoveParticipant(tx, now, projectID, actorID, by, eventID)
	})
}

// removeCrewMember handles DELETE /api/v1/projects/{id}/participants/{actor}:
// drop every role row that actor holds on the project. 204 on success; the
// WL-REQ-1605 guards come back as 422 with the store's message, which names each
// open item the member still owns, so the caller has the responsibility list
// without a second request.
func (s *server) removeCrewMember(w http.ResponseWriter, r *http.Request) {
	err := s.recordCrewRemove(r.Context(), "cli", r.PathValue("id"), r.PathValue("actor"), actorIDFrom(r))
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

// requestLeadHandoff handles POST /api/v1/projects/{id}/lead-handoff: open a
// ceremony moving the project's lead to req.To, recorded under
// "crew.lead_handoff_requested" (WL-REQ-1605). The payload names the
// outgoing lead, so the roster is read first; store.RequestLeadHandoff
// re-reads the lead under FOR UPDATE and stays the authority, so a lead that
// changed between the two leaves at most a payload one lead stale.
//
// Asking is not consenting: the lead moves once both leads have accepted, see
// acceptLeadHandoff.
func (s *server) requestLeadHandoff(w http.ResponseWriter, r *http.Request) {
	var req model.RequestLeadHandoffInput
	if err := readJSON(w, r, &req); err != nil {
		s.observeCrewChange("api", "handoff_request", "rejected")
		writeBodyErr(w, err)
		return
	}
	projectID, to, by := r.PathValue("id"), strings.TrimSpace(req.To), actorIDFrom(r)
	ho, err := s.recordLeadHandoffRequest(r.Context(), projectID, to, by)
	if err != nil {
		s.observeCrewChange("api", "handoff_request", crewOutcome(err))
		s.mapStoreErr(w, err)
		return
	}
	s.observeCrewChange("api", "handoff_request", "ok")
	writeJSON(w, http.StatusCreated, toLeadHandoff(ho))
}

func (s *server) recordLeadHandoffRequest(ctx context.Context, projectID, to, by string) (*store.LeadHandoff, error) {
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
		"project": projectID, "from": from, "to": to, "by": by,
	}, func(tx *sql.Tx, eventID int64) error {
		_, err := store.RequestLeadHandoff(tx, now, projectID, to, by, eventID)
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
	ho, err := s.st.PendingLeadHandoff(ctx, projectID)
	if err != nil {
		return err
	}
	if ho == nil {
		return fmt.Errorf("project %s has no pending lead handoff: %w", projectID, store.ErrNotFound)
	}
	now := s.st.Now()
	return s.recordEvent(ctx, "cli", "crew.lead_handoff_cancelled", map[string]any{
		"project": projectID, "handoff": ho.ID, "from": ho.FromActor, "to": ho.ToActor, "by": by,
	}, func(tx *sql.Tx, eventID int64) error {
		return store.CancelLeadHandoff(tx, now, ho.ID, by, eventID)
	})
}

// handoffCheck is the store's answer to whether actor, holding roles on the
// project, may take one step of h now, and whether that step completes it.
type handoffCheck func(h store.LeadHandoff, actor string, roles []string) (completes bool, err error)

func checkAccept(h store.LeadHandoff, actor string, _ []string) (bool, error) {
	return h.CheckAccept(actor)
}

func checkAuthorize(h store.LeadHandoff, actor string, roles []string) (bool, error) {
	return h.CheckAuthorize(actor, roles)
}

// handoffAct is what a step's route would answer sub about the pending handoff
// h of the project whose roster is crew.
func handoffAct(sub Subject, h store.LeadHandoff, crew []store.Participant, check handoffCheck) model.LeadHandoffAct {
	if sub.Via != authSession {
		return model.LeadHandoffAct{Reason: "sign in to the web app to answer this handoff"}
	}
	completes, err := check(h, sub.ActorID, crewRoles(crew, sub.ActorID))
	if err == nil && completes && crewRoles(crew, h.ToActor) == nil {
		err = store.ErrIncomingLeadLeft
	}
	if err != nil {
		return model.LeadHandoffAct{Reason: err.Error()}
	}
	return model.LeadHandoffAct{Allowed: true, Completes: completes}
}

// crewRoles are the roles actor holds on the roster crew, nil when they are
// not on it.
func crewRoles(crew []store.Participant, actor string) []string {
	for _, p := range crew {
		if p.ActorID == actor {
			return p.Roles
		}
	}
	return nil
}

// handoffStep is one act a person takes on a pending lead handoff.
type handoffStep struct {
	action string // the worklode_crew_changes_total label
	event  string // the event type, unless the act completes the handoff
	check  handoffCheck
	apply  func(tx *sql.Tx, now time.Time, handoffID int64, actingActor string, eventID int64) (completed bool, err error)
}

var (
	acceptStep = handoffStep{"handoff_accept", "crew.lead_handoff_accepted",
		checkAccept, store.AcceptLeadHandoff}
	authorizeStep = handoffStep{"handoff_authorize", "crew.lead_handoff_authorized",
		checkAuthorize, store.AuthorizeLeadHandoff}
)

// acceptLeadHandoff handles POST /api/v1/projects/{id}/lead-handoff/accept:
// the outgoing or the incoming lead agrees to the pending handoff. The act
// that completes it moves the lead. The route takes a live web session and
// refuses bearer tokens: consent to accountability is a person at a browser,
// not a token in a script (WL-REQ-1605).
func (s *server) acceptLeadHandoff(w http.ResponseWriter, r *http.Request) {
	s.takeHandoffStep(w, r, acceptStep)
}

// authorizeLeadHandoff handles POST
// /api/v1/projects/{id}/lead-handoff/authorize: an editor or a science lead
// of the project stands in for an outgoing lead who is unavailable. It takes
// both of them, and a live web session as accepting does.
func (s *server) authorizeLeadHandoff(w http.ResponseWriter, r *http.Request) {
	s.takeHandoffStep(w, r, authorizeStep)
}

// takeHandoffStep answers 200 with the handoff as the step left it: state
// "completed" when the lead has moved, "pending" while others still have to
// answer. A handoff that is not the one the person read is 409.
func (s *server) takeHandoffStep(w http.ResponseWriter, r *http.Request, step handoffStep) {
	var req model.LeadHandoffStepInput
	if err := readJSON(w, r, &req); err != nil {
		s.observeCrewChange("api", step.action, "rejected")
		writeBodyErr(w, err)
		return
	}
	ho, err := s.recordHandoffStep(r.Context(), r.PathValue("id"), req.Handoff, actorIDFrom(r), step)
	s.observeCrewChange("api", step.action, crewOutcome(err))
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toLeadHandoff(ho))
}

// errHandoffMoved rolls back a step whose event type no longer fits: somebody
// else took a step between the read and the write.
var errHandoffMoved = errors.New("lead handoff moved between the read and the write")

// recordHandoffStep takes one step as by, recorded under step.event, or under
// "crew.lead_changed" when the step completes the handoff. The event type is
// chosen before the transaction, from the pending handoff as read; the store
// re-checks under FOR UPDATE and is the authority on what happened. When the
// two disagree nothing is kept, and the step is taken again from a new read.
func (s *server) recordHandoffStep(ctx context.Context, projectID string, handoffID int64, by string, step handoffStep) (*store.LeadHandoff, error) {
	if handoffID == 0 {
		return nil, &store.FieldError{Field: "handoff", Msg: "required, the id of the handoff you read"}
	}
	// Steps are only ever added, so a handoff can move under this one no more
	// often than it has other steps.
	for range 4 {
		// The roster comes first: it is ErrNotFound for an unknown project.
		crew, err := s.st.ListParticipants(ctx, projectID)
		if err != nil {
			return nil, err
		}
		ho, err := s.st.LeadHandoffAsRead(ctx, projectID, handoffID)
		if err != nil {
			return nil, err
		}
		completes, err := step.check(*ho, by, crewRoles(crew, by))
		if err != nil {
			return nil, err
		}
		eventType := step.event
		if completes {
			eventType = "crew.lead_changed"
		}
		now := s.st.Now()
		err = s.recordEvent(ctx, "web", eventType, map[string]any{
			"project": projectID, "handoff": ho.ID, "from": ho.FromActor, "to": ho.ToActor, "by": by,
		}, func(tx *sql.Tx, eventID int64) error {
			completed, err := step.apply(tx, now, ho.ID, by, eventID)
			if err == nil && completed != completes {
				return errHandoffMoved
			}
			return err
		})
		if errors.Is(err, errHandoffMoved) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return s.st.GetLeadHandoff(ctx, ho.ID)
	}
	return nil, errHandoffMoved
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
		summary:   "Request a lead handoff; the lead moves once both leads have accepted on the Crew page",
		request:   model.RequestLeadHandoffInput{},
		responses: map[int]any{http.StatusCreated: model.LeadHandoff{}},
	},
	"DELETE /api/v1/projects/{id}/lead-handoff": {
		summary:   "Cancel the pending lead handoff",
		responses: map[int]any{http.StatusNoContent: nil},
	},
	"POST /api/v1/projects/{id}/lead-handoff/accept": {
		summary: "Accept the pending lead handoff as its outgoing or incoming lead",
		request: model.LeadHandoffStepInput{},
		responses: map[int]any{
			http.StatusOK:                  model.LeadHandoff{},
			http.StatusConflict:            model.ErrorResponse{},
			http.StatusUnprocessableEntity: model.ErrorResponse{},
		},
	},
	"POST /api/v1/projects/{id}/lead-handoff/authorize": {
		summary: "Stand in for an unavailable outgoing lead, as an editor or a science lead of the project",
		request: model.LeadHandoffStepInput{},
		responses: map[int]any{
			http.StatusOK:                  model.LeadHandoff{},
			http.StatusConflict:            model.ErrorResponse{},
			http.StatusUnprocessableEntity: model.ErrorResponse{},
		},
	},
}
