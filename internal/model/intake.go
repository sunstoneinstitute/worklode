package model

import "time"

// Intake phases (WL-REQ-1609). A phase is derived from governed facts on
// read and never stored.
const (
	IntakeIdea      = "idea"      // shared, nobody has adopted it
	IntakeSelection = "selection" // adopted; Gate 1, pre-research and Gate 2
	IntakeEditorial = "editorial" // Gate 2 passed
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
	StepSignOff        = "sign_off"        // Gate 2 passed; the Editor and the Science Lead come next
	StepDone           = "done"            // killed
)

// IntakeCandidate is one shared idea's intake task with its place in the
// pipeline.
type IntakeCandidate struct {
	Task  Task   `json:"task"`
	Idea  Idea   `json:"idea"`
	Phase string `json:"phase"` // one of the Intake* phases
	Step  string `json:"step"`  // one of the Step* values
	// Round is the pass through Selection the idea is in, 1 at first. A round
	// needs its own litmus test and pre-research.
	Round int       `json:"round"`
	Gate1 *Decision `json:"gate1,omitempty"` // newest row of group gate1
	Gate2 *Decision `json:"gate2,omitempty"` // newest row of group gate2
	// Gates is every gate row of every round, oldest first.
	Gates []Decision `json:"gates"`
	// Revision is the current dossier revision, ev<N>.
	Revision string `json:"revision"`
	// Facts are what the dossier is made of, oldest first.
	Facts []DossierFact `json:"facts"`
	// Ended is who stopped a killed idea, and why.
	Ended *IntakeEnd `json:"ended,omitempty"`
}

// IntakeEnd is the act that ended an idea: a stop at Gate 2. Reason is "" when
// nobody wrote one.
type IntakeEnd struct {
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
}

// Gate1Input is the body of POST /api/v1/intake/{id}/gate1. Value is yes, no
// or unsure. Yes accepts the idea and authorizes time-boxed pre-research; no
// and unsure leave it in Selection, where Gate 1 can be asked again.
type Gate1Input struct {
	Value string `json:"value"`
	Notes string `json:"notes,omitempty"`
}

// Gate2Input is the body of POST /api/v1/intake/{id}/gate2. Picked is accept,
// narrow, park or stop. Narrow needs notes that state the narrowed question.
// Park leaves the idea in Selection. Stop ends it.
type Gate2Input struct {
	Picked string `json:"picked"`
	Notes  string `json:"notes,omitempty"`
}
