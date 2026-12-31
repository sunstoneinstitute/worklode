package model

import "time"

// CrewMember is the wire form of one Crew member of a project (WL-REQ-1605):
// an actor holding at least one role-labelled participation row,
// folded to one entry per actor. Roles is the sorted set of labels that
// actor holds on the project; at most one member of a project has Lead set
// (WL-REQ-343's accountable human). AddedAt is the earliest of the actor's
// role rows.
type CrewMember struct {
	Actor       string    `json:"actor"`
	DisplayName string    `json:"display_name"`
	Roles       []string  `json:"roles"`
	Lead        bool      `json:"lead"`
	AddedAt     time.Time `json:"added_at"`
}

// ParticipantListResponse is the response body of GET
// /api/v1/projects/{id}/participants. An empty roster is an empty list, not
// null. LeadHandoff is the project's pending lead-handoff ceremony, absent
// when none is open: the ceremony is roster state.
type ParticipantListResponse struct {
	Participants []CrewMember `json:"participants"`
	LeadHandoff  *LeadHandoff `json:"lead_handoff,omitempty"`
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
	// Accept and Authorize say whether the caller may take that step now. Only
	// a project's roster carries them, and only for a pending ceremony.
	Accept    *LeadHandoffAct `json:"accept,omitempty"`
	Authorize *LeadHandoffAct `json:"authorize,omitempty"`
}

// LeadHandoffAct is whether one caller may take a step of a pending lead
// handoff, by the rules its route applies. Reason says why not, "" when
// Allowed. Completes is true when the step would move the lead at once.
type LeadHandoffAct struct {
	Allowed   bool   `json:"allowed"`
	Reason    string `json:"reason,omitempty"`
	Completes bool   `json:"completes,omitempty"`
}

// LeadHandoffStepInput is the request body of POST
// /api/v1/projects/{id}/lead-handoff/accept and .../authorize. Handoff is the
// id of the ceremony the person read, so an answer given on an old page never
// counts for a newer one.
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
// actor on the instance (WL-REQ-1795). Lead, Roles and AddedAt are unset.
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

// Contributor is one human ever assigned a task in a project (WL-REQ-764,
// WL-REQ-123). It is derived from assignment facts and never stored, so
// someone who did one task gets credit without anyone maintaining a list.
// Tasks counts the distinct live tasks ever assigned to them there.
type Contributor struct {
	Actor       string `json:"actor"`
	DisplayName string `json:"display_name"`
	Tasks       int    `json:"tasks"`
}
