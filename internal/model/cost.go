package model

// TokenCounts is the per-class token breakdown, shared by a cost report's
// daily rows and its window totals. See store.TokenCounts for why the
// classes travel separately rather than as one total.
type TokenCounts struct {
	InputTokens        int64 `json:"input_tokens"`
	CacheWrite5mTokens int64 `json:"cache_write_5m_tokens"`
	CacheWrite1hTokens int64 `json:"cache_write_1h_tokens"`
	CacheReadTokens    int64 `json:"cache_read_tokens"`
	OutputTokens       int64 `json:"output_tokens"`
}

// Total is every token of the breakdown.
func (t TokenCounts) Total() int64 {
	return t.InputTokens + t.CacheWrite5mTokens + t.CacheWrite1hTokens + t.CacheReadTokens + t.OutputTokens
}

// CostOverhead is the portion of a CostDay/CostTotals' combined figures that
// came from usage with no task to bill to (WL-SPEC-73): a main-checkout
// orchestration session, or a worktree whose lease the reporting actor no
// longer held. Nested under its own "overhead" key on the wire rather than
// flattened, so its fields cannot collide with the combined totals'.
type CostOverhead struct {
	TokenCounts
	CostAmount     string `json:"cost_amount"`
	UnpricedTokens int64  `json:"unpriced_tokens"`
}

// CostDay is one day of a project's accounted usage in one currency.
// CostAmount is a decimal string for the same reason the agent session
// endpoints use one: numeric(14,6) does not survive a float64.
type CostDay struct {
	Day      string `json:"day"`
	Currency string `json:"currency"`
	TokenCounts
	CostAmount string `json:"cost_amount"`
	// UnpricedTokens are tokens whose model had no rate on file, so
	// CostAmount understates the bill by whatever they were worth.
	UnpricedTokens int64        `json:"unpriced_tokens"`
	Overhead       CostOverhead `json:"overhead"`
}

// CostTotals is the window total for one currency. Totals are per currency
// because summing across them needs a dated conversion rate the server does
// not own.
type CostTotals struct {
	Currency string `json:"currency"`
	TokenCounts
	CostAmount     string       `json:"cost_amount"`
	UnpricedTokens int64        `json:"unpriced_tokens"`
	Overhead       CostOverhead `json:"overhead"`
}

// CostReport is a cost over a window: one row per day (ascending) plus
// per-currency totals. Currencies are never summed together. Shared by a
// project's cost (ProjectDetail) and a task's (TaskCost).
type CostReport struct {
	Days   []CostDay    `json:"days"`
	Totals []CostTotals `json:"totals"`
}

// ProjectDetail is the wire form of GET /api/v1/projects/{id}: a Project
// plus its accounted cost. The list-shape fields are embedded so the two
// endpoints cannot drift apart.
type ProjectDetail struct {
	Project
	Cost CostReport `json:"cost"`
	// HasSpecs is whether the project has a live spec, and so a Progress page
	// (WL-REQ-332).
	HasSpecs bool `json:"has_specs"`
	// FieldAccess names the fields the caller may not change (WL-REQ-1890).
	FieldAccess FieldAccess `json:"field_access,omitempty"`
}

// TaskCost is the wire form of GET /api/v1/tasks/{id}/cost.
type TaskCost struct {
	Task             string     `json:"task"`
	IncludesChildren bool       `json:"includes_children"`
	Sessions         int        `json:"sessions"`
	Cost             CostReport `json:"cost"`
	// Models splits Cost by the model and reasoning effort that did the work,
	// most expensive first.
	Models []ModelCost `json:"models"`
}

// ModelCost is usage on one model at one reasoning effort and billing speed,
// in one currency. Effort is "" when the agent reported none.
type ModelCost struct {
	Model    string `json:"model"`
	Effort   string `json:"effort"`
	Speed    string `json:"speed"` // "standard" or "fast"
	Currency string `json:"currency"`
	TokenCounts
	CostAmount     string `json:"cost_amount"`
	UnpricedTokens int64  `json:"unpriced_tokens"`
}

// TaskCostParams is the query string of GET /api/v1/tasks/{id}/cost?from=&to=&children=.
// From and To are YYYY-MM-DD, inclusive on both ends; either may be omitted
// for unbounded. Children widens the scope to the task's childOf
// descendants (WL-RULE-179, AC31).
type TaskCostParams struct {
	From     string `query:"from,omitempty"`
	To       string `query:"to,omitempty"`
	Children bool   `query:"children,omitempty"`
}
