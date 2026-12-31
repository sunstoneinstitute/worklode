package model

import "time"

// CrewMember is the wire form of one Crew member of a project (WL-REQ-1605):
// an actor holding at least one role-labelled participation row,
// folded to one entry per actor. Roles is the sorted set of labels that
// actor holds on the project; at most one member of a project has Lead set
// (WL-REQ-343's accountable human), and at most one has Deputy set: they act
// with the lead's authority whenever the lead does not. AddedAt is the earliest
// of the actor's role rows.
type CrewMember struct {
	Actor       string    `json:"actor"`
	DisplayName string    `json:"display_name"`
	Roles       []string  `json:"roles"`
	Lead        bool      `json:"lead"`
	Deputy      bool      `json:"deputy"`
	AddedAt     time.Time `json:"added_at"`
}

// ParticipantListResponse is the response body of GET
// /api/v1/projects/{id}/participants. An empty roster is an empty list, not
// null. LeadHandoff is the project's pending lead-handoff ceremony, absent
// when none is open: the ceremony is roster state. Invitations are everyone
// invited to the project, those who have not joined yet first, and absent when
// nobody was.
type ParticipantListResponse struct {
	Participants []CrewMember     `json:"participants"`
	LeadHandoff  *LeadHandoff     `json:"lead_handoff,omitempty"`
	Invitations  []CrewInvitation `json:"invitations,omitempty"`
}

// CrewInvitation is one person invited to a project's Crew before they can
// sign in (WL-REQ-1605). LinkedActor is empty until somebody links the
// invitation to an identity; then the person is a Crew member and the
// invitation stays as history. An invited person owns no work and decides
// nothing.
type CrewInvitation struct {
	ID          int64      `json:"id"`
	DisplayName string     `json:"display_name"`
	Email       string     `json:"email,omitempty"`
	Role        string     `json:"role"`
	InvitedAt   time.Time  `json:"invited_at"`
	InvitedBy   string     `json:"invited_by,omitempty"`
	LinkedActor string     `json:"linked_actor,omitempty"`
	LinkedAt    *time.Time `json:"linked_at,omitempty"`
}

// InviteCrewInput is the request body of POST
// /api/v1/projects/{id}/invitations. DisplayName is required; an empty Role
// means "member", as when adding a member.
type InviteCrewInput struct {
	DisplayName string `json:"display_name"`
	Email       string `json:"email"`
	Role        string `json:"role"`
}

// LinkInvitationInput is the request body of POST
// /api/v1/projects/{id}/invitations/{inv}/link: the actor the invited person
// signs in as.
type LinkInvitationInput struct {
	Actor string `json:"actor"`
}

// LeadHandoff is the wire form of one lead-handoff ceremony (WL-REQ-1605).
// A nil time or empty string means that step has not happened. The
// outgoing lead's acceptance, or both authorizations (an editor and a
// science lead standing in for an unavailable outgoing lead), plus the
// incoming lead's acceptance complete it.
type LeadHandoff struct {
	ID                  int64      `json:"id"`
	Project             string     `json:"project"`
	From                string     `json:"from"`
	To                  string     `json:"to"`
	State               string     `json:"state"`
	OutgoingAcceptedAt  *time.Time `json:"outgoing_accepted_at,omitempty"`
	IncomingAcceptedAt  *time.Time `json:"incoming_accepted_at,omitempty"`
	EditorAuthorizedBy  string     `json:"editor_authorized_by,omitempty"`
	ScienceAuthorizedBy string     `json:"science_lead_authorized_by,omitempty"`
	RequestedBy         string     `json:"requested_by,omitempty"`
	RequestedAt         time.Time  `json:"requested_at"`
	// Accept and Authorize say whether the caller may take that step now, by
	// the rules its route applies. Only a project's roster carries them.
	Accept    *LeadHandoffAct `json:"accept,omitempty"`
	Authorize *LeadHandoffAct `json:"authorize,omitempty"`
}

// LeadHandoffAct says whether the caller may take one step of a pending lead
// handoff. Reason is the refusal the step would get, set only when Allowed is
// false.
type LeadHandoffAct struct {
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason,omitempty"`
}

// LeadHandoffStepInput is the request body of POST
// /api/v1/projects/{id}/lead-handoff/accept and .../authorize. Handoff is the
// id of the handoff the person read; an answer to one that is over is
// refused.
type LeadHandoffStepInput struct {
	Handoff int64 `json:"handoff"`
}

// RequestLeadHandoffInput is the request body of POST
// /api/v1/projects/{id}/lead-handoff. To is the Crew member who would become
// lead; the outgoing lead is the project's current one.
type RequestLeadHandoffInput struct {
	To string `json:"to"`
}

// CrewListResponse is the response body of GET /api/v1/crew: every human
// actor on the instance (WL-REQ-1795). Lead, Deputy, Roles and AddedAt are unset.
type CrewListResponse struct {
	Crew []CrewMember `json:"crew"`
}

// AddCrewMemberInput is the request body of POST
// /api/v1/projects/{id}/participants. Actor is required; an empty Role
// defaults to "member" server-side, so adding someone to the Crew without an
// opinion about what they do is one field. Role is drawn from the fixed
// project-role vocabulary (WL-297; store.ParticipantRoles) — an unknown one
// is refused naming the valid set. Deputy marks the member as the project's
// one deputy (WL-REQ-118): full lead authority when the lead does not
// act, without becoming lead. Lead and Deputy are mutually exclusive.
type AddCrewMemberInput struct {
	Actor  string `json:"actor"`
	Role   string `json:"role"`
	Lead   bool   `json:"lead"`
	Deputy bool   `json:"deputy"`
}

// ContributorListResponse is the response body of GET
// /api/v1/projects/{id}/contributors, most tasks first. Never null.
type ContributorListResponse struct {
	Contributors []Contributor `json:"contributors"`
}

// CrewHistoryEntry is one change to a project's Crew, told in a sentence
// (WL-REQ-1605): "Ada added Bob (reporter)". Event is the recorded event the
// sentence comes from. By is who did it, and is empty when nobody signed in
// did.
type CrewHistoryEntry struct {
	Event int64     `json:"event"`
	At    time.Time `json:"at"`
	Text  string    `json:"text"`
	By    string    `json:"by,omitempty"`
}

// CrewHistoryResponse is the response body of GET
// /api/v1/projects/{id}/crew-history, newest first. Never null.
type CrewHistoryResponse struct {
	History []CrewHistoryEntry `json:"history"`
}

// Contributor is one human ever assigned a task in a project (WL-REQ-764,
// WL-REQ-123). It is derived from assignment facts and never stored, so
// someone who did one task gets credit without anyone maintaining a list.
// Tasks counts the distinct live tasks ever assigned to them there.
type Contributor struct {
	Actor       string `json:"actor"`
	DisplayName string `json:"display_name"`
	Tasks       int    `json:"tasks"`
}
