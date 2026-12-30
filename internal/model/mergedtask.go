package model

import "time"

// Telemetry says how much of a merged task's cost is known.
const (
	TelemetryComplete = "complete" // every session that worked reported, and every token has a price
	TelemetryPartial  = "partial"  // a session sent no usage, or tokens have no price or another currency
	TelemetryNone     = "none"     // no usage was reported for the task
)

// TelemetryStates lists them.
var TelemetryStates = []string{TelemetryComplete, TelemetryPartial, TelemetryNone}

// First-check results: how the first CI runs on a pull request's first head
// ended.
const (
	FirstChecksPassed  = "passed"
	FirstChecksFailed  = "failed"
	FirstChecksUnknown = "unknown" // the runs, or which head came first, are not on record
)

// FirstChecks lists them.
var FirstChecks = []string{FirstChecksPassed, FirstChecksFailed, FirstChecksUnknown}

// MergedTaskPR is one merged pull request of a task.
type MergedTaskPR struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
	URL    string `json:"url"`
}

// MergedTaskSetup is one setup that worked on a task and what it cost there.
// Effort is "" when the agent reported none.
type MergedTaskSetup struct {
	Setup
	// CostAmount is "" when nothing here is priced, or not in the response's
	// currency. UnpricedTokens are tokens the model had no price on file for.
	CostAmount     string `json:"cost_amount,omitempty"`
	UnpricedTokens int64  `json:"unpriced_tokens,omitempty"`
}

// MergedTask is what one merged task cost and how well it held up.
type MergedTask struct {
	Task     string         `json:"task"`
	Title    string         `json:"title"`
	Kind     string         `json:"kind"`
	MergedAt time.Time      `json:"merged_at"`
	PRs      []MergedTaskPR `json:"prs"`
	// Telemetry says whether CostAmount is the whole cost. CostAmount is ""
	// when nothing is priced, never 0.
	Telemetry  string `json:"telemetry"`
	CostAmount string `json:"cost_amount,omitempty"`
	// Setups did the work, most expensive first.
	Setups []MergedTaskSetup `json:"setups"`
	// Intended is the setup the task was claimed for, absent when no claim
	// recorded one. IntendedChosen is set when the claimer stated it.
	Intended       *Setup `json:"intended,omitempty"`
	IntendedChosen bool   `json:"intended_chosen,omitempty"`
	// FirstChecks is one of the FirstChecks values.
	FirstChecks string `json:"first_checks"`
	// Reopened is set when the task went back to ready after it merged.
	Reopened bool `json:"reopened"`
	// Fixes are the bug tasks filed after the merge as a follow-up to this one.
	Fixes []string `json:"fixes"`
}

// MergedTaskTotals sums the merged tasks of one kind over one period. The
// money figures are about Covered tasks alone, those with complete telemetry.
type MergedTaskTotals struct {
	// Kind is "" on the row for every kind together.
	Kind    string `json:"kind"`
	Tasks   int    `json:"tasks"`
	Covered int    `json:"covered"`
	// Cost sums the covered tasks, CostPerTask is their mean and CostMedian
	// their median. All three are "" when no task is covered.
	Cost        string `json:"cost,omitempty"`
	CostPerTask string `json:"cost_per_task,omitempty"`
	CostMedian  string `json:"cost_median,omitempty"`
	// FirstChecksPassed of FirstChecksKnown tasks passed their checks the first
	// time. A task whose first checks are unknown is in neither.
	FirstChecksPassed int `json:"first_checks_passed"`
	FirstChecksKnown  int `json:"first_checks_known"`
	Reopened          int `json:"reopened"`
	// WithFixes counts the tasks that needed a later fix.
	WithFixes int `json:"with_fixes"`
}

// MergedTaskPeriod is the totals over one period: every kind together first,
// then one row per kind.
type MergedTaskPeriod struct {
	Label  string             `json:"label"` // all, before or after
	Totals []MergedTaskTotals `json:"totals"`
}

// Period labels. Before and after are present when the request names a split.
const (
	PeriodAll    = "all"
	PeriodBefore = "before"
	PeriodAfter  = "after"
)

// MergedTasks is the response of GET /api/v1/projects/{id}/merged-tasks.
type MergedTasks struct {
	Project string `json:"project"`
	From    string `json:"from,omitempty"`
	To      string `json:"to,omitempty"`
	Split   string `json:"split,omitempty"`
	// Currency is the one every amount here is in.
	Currency string             `json:"currency"`
	Periods  []MergedTaskPeriod `json:"periods"`
	// Tasks are newest merge first.
	Tasks []MergedTask `json:"tasks"`
}

// MergedTasksParams is the query string of
// GET /api/v1/projects/{id}/merged-tasks. Each is YYYY-MM-DD in UTC. From and
// To bound the day the task merged, both included; Split divides the totals
// into tasks merged before that day and tasks merged on or after it.
type MergedTasksParams struct {
	From  string `query:"from,omitempty"`
	To    string `query:"to,omitempty"`
	Split string `query:"split,omitempty"`
}
