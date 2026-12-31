package model

import "time"

// Intake phases (WL-REQ-1609). A phase is derived from governed facts on
// read and never stored.
const (
	IntakeIdea      = "idea"      // shared, nobody has adopted it
	IntakeSelection = "selection" // adopted; Gate 1, pre-research and Gate 2
	IntakeEditorial = "editorial" // Gate 2 passed; Editor and Science Lead decide
	IntakePromoted  = "promoted"  // both approved; the project exists
	IntakeKilled    = "killed"    // stopped; the trace is kept
)

// Intake steps say what the candidate waits for inside its phase.
const (
	StepAdopt          = "adopt"           // a named person takes the idea on
	StepStartSelection = "start_selection" // the adopter opens Selection
	StepLitmus         = "litmus"          // record the litmus test of this round
	StepGate1          = "gate1"           // accept and authorize pre-research
	StepPreResearch    = "pre_research"    // record pre-research findings of this round
	StepGate2          = "gate2"           // accept, narrow, park or stop
	StepSignOff        = "sign_off"        // Editor and Science Lead approve the exact dossier
	StepRefused        = "refused"         // one of them refused; that role revises, parks or closes
	StepDone           = "done"            // promoted or killed
)

// IntakeCandidate is one shared idea's intake task with its place in the
// pipeline.
type IntakeCandidate struct {
	Task  Task   `json:"task"`
	Idea  Idea   `json:"idea"`
	Phase string `json:"phase"` // one of the Intake* phases
	Step  string `json:"step"`  // one of the Step* values
	// Round counts passes through Selection: 1 at first, one more each time the
	// role that sent the idea back has it revised. A round needs its own litmus
	// test and pre-research.
	Round int       `json:"round"`
	Gate1 *Decision `json:"gate1,omitempty"` // newest row of group gate1
	Gate2 *Decision `json:"gate2,omitempty"` // newest row of group gate2
	// Gates is every gate row of every round, oldest first.
	Gates []Decision `json:"gates"`
	// Approvals is every editorial sign-off row, newest revision first. One
	// whose subject_revision is not Revision covers an outdated dossier.
	Approvals []Approval `json:"approvals"`
	// Revision is the current dossier revision, ev<N>. Sending it with a
	// decision proves which dossier the approver saw.
	Revision string `json:"revision"`
	// Facts are what the dossier is made of, oldest first.
	Facts      []DossierFact `json:"facts"`
	PromotedTo string        `json:"promoted_to,omitempty"` // project id
	// Signers is, for each editorial sign-off that is still to be given, who
	// can give it. Empty once the idea has ended.
	Signers []EditorialSigners `json:"signers"`
	// Refusal is the sign-off that sent the idea back, while the role behind it
	// has yet to say what happens next. Set at step refused only.
	Refusal *IntakeRefusal `json:"refusal,omitempty"`
	// Ended is who stopped or closed a killed idea, and why.
	Ended *IntakeEnd `json:"ended,omitempty"`
	// Adopters is everybody who ever adopted the idea. None of them may sign it
	// off; Signers already leaves them out, so the wire does not carry it.
	Adopters []string `json:"-"`
}

// EditorialSigners is who can give one editorial sign-off as things stand:
// their login holds the role, and they neither wrote the idea, nor ever
// adopted it, nor gave the other sign-off.
type EditorialSigners struct {
	Lane   string   `json:"lane"`
	Role   string   `json:"role"` // the login group the sign-off asks for
	People []Person `json:"people"`
}

// Person is one actor by name.
type Person struct {
	Actor       string `json:"actor"`
	DisplayName string `json:"display_name"`
}

// IntakeEnd is the act that ended an idea without a project: a stop at Gate 2
// or a close after it was sent back. Reason is "" when nobody wrote one.
type IntakeEnd struct {
	By     string    `json:"by"`
	At     time.Time `json:"at"`
	Reason string    `json:"reason"`
}

// IntakeRefusal is a refused editorial sign-off that waits for its role's next
// move (WL-REQ-1609): whoever holds Role now revises, parks or closes the idea,
// also when somebody else refused it.
type IntakeRefusal struct {
	Lane   string    `json:"lane"`
	Role   string    `json:"role"` // the login group that takes the next step
	By     string    `json:"by"`
	At     time.Time `json:"at"`
	Reason string    `json:"reason"`
	// Parked is set once the role parked the idea. It can still revise or close it.
	Parked *IntakeParked `json:"parked,omitempty"`
}

// IntakeParked is who parked an idea that was sent back, when and why.
type IntakeParked struct {
	By     string    `json:"by"`
	At     time.Time `json:"at"`
	Reason string    `json:"reason"`
}

// DossierFact is one recorded fact on an intake task. Revision is the
// dossier revision the fact created.
type DossierFact struct {
	Revision string    `json:"revision"`
	Type     string    `json:"type"` // the event type, e.g. idea.updated
	Actor    string    `json:"actor"`
	At       time.Time `json:"at"`
	Reason   string    `json:"reason,omitempty"` // why, for the act that parked or closed the idea
}

// IntakeListParams are the query parameters of GET /api/v1/intake.
type IntakeListParams struct {
	// Ended lists the ideas that became projects or were stopped, in place of
	// those that still wait for something.
	Ended bool `query:"ended,omitempty"`
}

// IntakeListResponse is the response body of GET /api/v1/intake.
type IntakeListResponse struct {
	Candidates []IntakeRow `json:"candidates"`
}

// IntakeRow is one shared idea on the intake list: where it stands and whom it
// waits for. What it has in common with IntakeCandidate, the whole dossier,
// carries the same name.
type IntakeRow struct {
	Task  IntakeRowTask `json:"task"`
	Idea  IntakeRowIdea `json:"idea"`
	Phase string        `json:"phase"` // one of the Intake* phases
	Step  string        `json:"step"`  // one of the Step* values
	Round int           `json:"round"`
	// WaitsFor is the login groups the idea waits for: those of the open
	// sign-offs, or the one that sent it back. Empty while it waits for the
	// person who adopts it.
	WaitsFor []string `json:"waits_for"`
	// YourTurn says that the caller is one of the people who take the next step.
	YourTurn   bool           `json:"your_turn"`
	ChangedAt  time.Time      `json:"changed_at"`            // the newest fact in the dossier
	PromotedTo string         `json:"promoted_to,omitempty"` // project id
	Refusal    *IntakeRefusal `json:"refusal,omitempty"`     // at step refused only
	Ended      *IntakeEnd     `json:"ended,omitempty"`
}

// IntakeRowTask is the intake task of a row. Assignee is who adopted the idea,
// "" while nobody has.
type IntakeRowTask struct {
	ID       string `json:"id"`
	Assignee string `json:"assignee"`
}

// IntakeRowIdea is the idea of a row.
type IntakeRowIdea struct {
	ID     string   `json:"id"`
	Title  Markdown `json:"title"`
	Author string   `json:"author"`
	Shared string   `json:"shared"` // YYYY-MM-DD
}

// Gate1Input is the body of POST /api/v1/intake/{id}/gate1. Value is yes, no
// or unsure. Yes accepts the idea and authorizes time-boxed pre-research; no
// and unsure leave it in Selection, where Gate 1 can be asked again.
type Gate1Input struct {
	Value string `json:"value"`
	Notes string `json:"notes,omitempty"`
}

// Gate2Input is the body of POST /api/v1/intake/{id}/gate2. Picked is accept,
// narrow, park or stop. Accept and narrow need a proposal and open the two
// editorial sign-offs; narrow also needs notes that state the narrowed
// question. Park leaves the idea in Selection. Stop ends it.
type Gate2Input struct {
	Picked   string          `json:"picked"`
	Notes    string          `json:"notes,omitempty"`
	Proposal *LaunchProposal `json:"proposal,omitempty"`
}

// ParkIntakeInput is the body of POST /api/v1/intake/{id}/park: leaving an idea
// that Editorial Evaluation sent back where it is, for now.
type ParkIntakeInput struct {
	Reason string `json:"reason"`
}

// CloseIntakeInput is the body of POST /api/v1/intake/{id}/close: ending an
// idea that Editorial Evaluation sent back.
type CloseIntakeInput struct {
	Reason string `json:"reason"`
}

// LaunchProposal is the project an approved idea becomes.
type LaunchProposal struct {
	Key  string `json:"key"`
	Name string `json:"name"`
	Lead string `json:"lead"` // actor id
	// Crew is the rest of the initial Crew; the lead may be named here with a
	// role.
	Crew []ProposedMember `json:"crew,omitempty"`
	// ReviewDue and PublicationDue are the two milestones' dates, YYYY-MM-DD.
	ReviewDue      string `json:"review_due"`
	PublicationDue string `json:"publication_due"`
}

// ProposedMember is one initial Crew member with a Crew role.
type ProposedMember struct {
	Actor string `json:"actor"`
	Role  string `json:"role"`
}
