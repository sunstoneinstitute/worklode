// Package automations decides which of a project's automations a task's
// transition sets off (WL-REQ-155 to WL-REQ-158). It is pure: the event, the
// task facts and the list go in, the steps to take come out. The executor in
// internal/api supplies the facts, asks the model and fires through the store.
package automations

import (
	"slices"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/workflow"
)

const (
	// MaxCalls is how many model calls one pass may make (WL-REQ-156). An Ask
	// past it does not match.
	MaxCalls = 10
	// MaxAnswerTokens is the max_tokens of one call. The longest accepted
	// answer is a dozen characters.
	MaxAnswerTokens = 64
	// MaxLogEntries is how many state_log entries a request carries
	// (WL-REQ-157).
	MaxLogEntries = 5
)

// Event is the wl:TaskTransitioned event a pass evaluates.
type Event struct {
	Task, From, To, Actor string
	EventID               int64
}

// Facts is the snapshot of the task a pass evaluates against.
type Facts struct {
	ID, Title, Kind, State string
	// Workflow is the name of the workflow that governs the task.
	Workflow string
	Body     string
	StateLog []LogEntry // newest first; only MaxLogEntries are used
}

// LogEntry is one state change of the task's history. From is empty when the
// entry records the task's creation.
type LogEntry struct {
	From, To string
	At       time.Time
}

// Step is one automation whose trigger and filters hold. Exactly one of
// Matched and Ask is set.
type Step struct {
	Automation model.Automation
	// Matched says the automation fires as it stands, moving the task to
	// Target.
	Matched bool
	Target  string
	// Ask is the question a prompt automation puts to the model first.
	Ask *Ask
}

// Ask is one model request and what its answer may be.
type Ask struct {
	Frame   string
	Answer  AnswerKind
	Targets []string
}

// Evaluate returns, in list order, the automations whose trigger and filters
// both hold (WL-REQ-156 step 3). The caller walks the steps and fires the
// first that is Matched or whose Ask the model confirms, then stops.
//
// It does not know the engine's own actor: the caller skips an event the
// engine caused (WL-REQ-1619).
func Evaluate(list []model.Automation, ev Event, f Facts) []Step {
	var steps []Step
	for _, a := range list {
		if !triggered(a.On, ev) || !filtered(a.When, f) {
			continue
		}
		targets := workflow.Targets(a)
		switch {
		case a.Prompt != "" && len(targets) > 0:
			steps = append(steps, Step{Automation: a, Ask: &Ask{
				Frame: Frame(a, f, ev), Answer: answerKind(targets), Targets: targets,
			}})
		case a.Prompt == "" && len(targets) == 1:
			steps = append(steps, Step{Automation: a, Matched: true, Target: targets[0]})
		}
		// Anything else names no single target and nothing to pick one by.
		// Validation refuses it, so it never fires.
	}
	return steps
}

func triggered(on model.AutomationTrigger, ev Event) bool {
	return on.To == ev.To &&
		(on.From == "" || on.From == ev.From) &&
		(on.Actor == "" || on.Actor == ev.Actor)
}

func filtered(w *model.AutomationWhen, f Facts) bool {
	return w == nil ||
		(len(w.Kind) == 0 || slices.Contains(w.Kind, f.Kind)) &&
			(len(w.Workflow) == 0 || slices.Contains(w.Workflow, f.Workflow))
}
