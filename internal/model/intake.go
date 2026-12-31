package model

import "time"

// Intake phases (WL-REQ-1609). A phase is derived from governed facts on
// read and never stored.
const (
	IntakeIdea      = "idea"      // shared, nobody has adopted it
	IntakeSelection = "selection" // adopted
	IntakeKilled    = "killed"    // stopped; the trace is kept
)

// Intake steps say what the candidate waits for inside its phase.
const (
	StepAdopt          = "adopt"           // a named person takes the idea on
	StepStartSelection = "start_selection" // the adopter opens Selection
	StepDone           = "done"            // killed
)

// IntakeCandidate is one shared idea's intake task with its place in the
// pipeline.
type IntakeCandidate struct {
	Task  Task   `json:"task"`
	Idea  Idea   `json:"idea"`
	Phase string `json:"phase"` // one of the Intake* phases
	Step  string `json:"step"`  // one of the Step* values
	// Round is the pass through Selection the idea is in, 1 at first.
	Round int `json:"round"`
	// Revision is the current dossier revision, ev<N>.
	Revision string `json:"revision"`
	// Facts are what the dossier is made of, oldest first.
	Facts []DossierFact `json:"facts"`
}

// DossierFact is one recorded fact on an intake task. Revision is the
// dossier revision the fact created.
type DossierFact struct {
	Revision string    `json:"revision"`
	Type     string    `json:"type"` // the event type, e.g. idea.updated
	Actor    string    `json:"actor"`
	At       time.Time `json:"at"`
}
