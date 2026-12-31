package model

import "time"

// Decision is one question posed on a task (WL-REQ-176). A task carries one
// or more; Key is stable within the task and (Task, Key) is the address
// people use, e.g. "WL-643/x-distribution".
type Decision struct {
	ID           int64            `json:"id"`
	Task         string           `json:"task"`
	Key          string           `json:"key"`
	Position     int              `json:"position"`
	Group        string           `json:"group,omitempty"`
	Question     Markdown         `json:"question"`
	Context      Markdown         `json:"context,omitempty"`
	ResponseType string           `json:"response_type"`
	Options      []DecisionOption `json:"options,omitempty"`
	MinPicks     *int             `json:"min_picks,omitempty"`
	MaxPicks     *int             `json:"max_picks,omitempty"`
	Answer       *DecisionAnswer  `json:"answer,omitempty"`
	DecidedBy    string           `json:"decided_by,omitempty"`
	DecidedAt    *time.Time       `json:"decided_at,omitempty"`
}

type DecisionOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// DecisionAnswer is WL-REQ-1671's answer JSON; Value is the yes_no third field
// ("yes" | "no" | "unsure").
type DecisionAnswer struct {
	Picked   []string `json:"picked,omitempty"`
	Notes    string   `json:"notes,omitempty"`
	Freetext string   `json:"freetext,omitempty"`
	Value    string   `json:"value,omitempty"`
}

// AnswerDecisionInput is the body of POST
// /api/v1/tasks/{id}/decisions/{key}/decide: the answer, and in SHA256 the
// ProjectDecision.SHA256 of the question as the caller read it. An answer to a
// question that was changed since is refused with a 409. Without SHA256 there is
// no check.
type AnswerDecisionInput struct {
	DecisionAnswer
	SHA256 string `json:"sha256,omitempty"`
}

// DecisionInput is the body of a pose (POST /api/v1/tasks/{id}/decisions)
// and of an edit (PATCH .../decisions/{key}).
//
// On a pose every field the response type needs must be present. On an edit
// only what is sent changes, with one grouping rule: response_type,
// options, min_picks and max_picks move together, so an edit that sends
// response_type replaces all four and an edit that does not leaves all four
// alone. Without that, retyping a multi_select to freetext would strand
// min_picks on a row that may not carry it. The merged row is revalidated
// as a whole, so an edit cannot leave a row a pose would have refused.
type DecisionInput struct {
	// Task re-parents the row to another task. Edit only; a pose takes its
	// task from the path.
	Task         string           `json:"task,omitempty"`
	Key          string           `json:"key,omitempty"`
	Group        *string          `json:"group,omitempty"`
	Question     Markdown         `json:"question,omitempty"`
	Context      *Markdown        `json:"context,omitempty"`
	ResponseType string           `json:"response_type,omitempty"`
	Options      []DecisionOption `json:"options,omitempty"`
	MinPicks     *int             `json:"min_picks,omitempty"`
	MaxPicks     *int             `json:"max_picks,omitempty"`
}

// DecisionStatuses are the values of ProjectDecision.Status: open while its
// task can still be decided, answered, or lapsed when the task closed first.
var DecisionStatuses = []string{"open", "answered", "lapsed"}

// ProjectDecision is one question in GET /api/v1/projects/{id}/decisions: the
// question with its answer, the task that poses it, who decides it, and
// whether the caller may.
type ProjectDecision struct {
	Decision
	Status string `json:"status"`
	// QuestionBlocks and ContextBlocks are the two Markdown fields for
	// reading: references in them are links (BodyParams.Reading).
	QuestionBlocks []EditorBlock `json:"question_blocks,omitempty"`
	ContextBlocks  []EditorBlock `json:"context_blocks,omitempty"`
	TaskTitle      string        `json:"task_title"`
	TaskState      string        `json:"task_state"`
	// Decider is the task's assignee, the one who decides; empty while the
	// task is unassigned, when the first of the crew to answer decides.
	Decider       string `json:"decider,omitempty"`
	DeciderName   string `json:"decider_name,omitempty"`
	DecidedByName string `json:"decided_by_name,omitempty"`
	// Accepts is the draft document the question asks to accept, set for the one
	// a rally poses (WL-REQ-1337): an answer records the decision and leaves the
	// document a draft.
	Accepts *SentencePart `json:"accepts,omitempty"`
	// HoldsUp are the tasks that cannot go on until this one closes.
	HoldsUp []string `json:"holds_up,omitempty"`
	// Decide says whether the caller may answer an open question now, by the
	// same rules the decide route applies.
	Decide *DecisionAct `json:"decide,omitempty"`
	// SHA256 is the hash of what the question asks and the answers it takes,
	// which an answer sends back (AnswerDecisionInput).
	SHA256 string `json:"sha256"`
}

// DecisionAct says whether the caller may answer a question. Reason is why
// not, set only when Allowed is false. Assigns is true when answering also
// assigns the task to the caller, Closes when it also closes the task.
type DecisionAct struct {
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason,omitempty"`
	Assigns bool   `json:"assigns,omitempty"`
	Closes  bool   `json:"closes,omitempty"`
}
