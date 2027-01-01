package model

import "time"

// StageDecision is one recorded stage transition, oldest first.
type StageDecision struct {
	Stage     string    `json:"stage"`  // research | report | story | distribution
	Reason    string    `json:"reason"` // the decision's notes
	DecidedAt time.Time `json:"decided_at"`
}

// StageView is the derived stage (WL-REQ-119). Stage is "" before Research is
// entered. Carryover lists the ids of open tasks created before the latest
// transition; on an investigation, then those of the deliverables an earlier
// stage left unfinished. RecommendClosure is a recommendation the lead confirms.
type StageView struct {
	Stage            string          `json:"stage"`
	History          []StageDecision `json:"history"`
	Carryover        []string        `json:"carryover"`
	RecommendClosure bool            `json:"recommend_closure"`
}

// Stages are the bounded project's stages in order. A project with none
// entered is an approved launch.
var Stages = []string{"research", "report", "story", "distribution"}

// ProjectStage is the response body of GET /api/v1/projects/{id}/stage: where
// an investigation stands and what its lead, or their deputy, may confirm next.
type ProjectStage struct {
	Project string `json:"project"`
	// SeededBy is the intake task the project came from, "" for a project
	// that did not come from an idea.
	SeededBy string `json:"seeded_by"`
	// Lead and Deputy are the two people who may enter a stage or close the
	// project (WL-REQ-1605), "" for none.
	Lead   string `json:"lead"`
	Deputy string `json:"deputy"`
	StageView
	// Deliverables is the publish gate of every deliverable, in the order
	// the flow names them.
	Deliverables []PublishGate `json:"deliverables"`
	// Published is true when every deliverable is live.
	Published bool `json:"published"`
	// Next is the stage the lead may confirm next, "" when there is none.
	Next string `json:"next"`
	// NextBlocked says why Next cannot be entered yet, "" when it can.
	NextBlocked string `json:"next_blocked"`
	// NeedsReason is true when entering Next, or closing, leaves work
	// unfinished, so the lead must say why. Unfinished lists that work: open
	// tasks, deliverables of this stage and, at the last step, open questions
	// whether an approval still holds.
	NeedsReason bool     `json:"needs_reason"`
	Unfinished  []string `json:"unfinished"`
	// CloseBlocked says why the project cannot be closed yet, "" when it can.
	CloseBlocked string     `json:"close_blocked"`
	ClosedAt     *time.Time `json:"closed_at"`
	ClosedBy     string     `json:"closed_by"`
}

// EnterStageInput is the body of POST /api/v1/projects/{id}/stage. Notes is
// the reason, required when work is left unfinished and when going back.
type EnterStageInput struct {
	Stage string `json:"stage"`
	Notes string `json:"notes,omitempty"`
}

// CloseProjectInput is the body of POST /api/v1/projects/{id}/close. Notes is
// what was decided about unfinished work, required when there is any.
type CloseProjectInput struct {
	Notes string `json:"notes,omitempty"`
}
