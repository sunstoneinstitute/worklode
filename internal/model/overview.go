package model

// The WL-SPEC-82 read surface: drift, gaps, the frontier mirror and the
// estimate-free critical path. internal/overview computes these,
// internal/api serializes them and internal/cli decodes them, so WL-RULE-1349
// puts the one declaration here.

// DriftEdge is one dct:requires edge present in exactly one layer.
type DriftEdge struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Deviation is one wl:AcceptedDeviation (WL-REQ-244).
type Deviation struct {
	From         string `json:"from"`
	To           string `json:"to"`
	SanctionedBy string `json:"sanctioned_by"`
	ValidUntil   string `json:"valid_until,omitempty"`
	Expired      bool   `json:"expired"`
}

// Gap is a 4.2 finding: a component with no governing doc, or an unmatched
// repo path.
type Gap struct {
	Component string `json:"component,omitempty"`
	Repo      string `json:"repo,omitempty"`
	Path      string `json:"path,omitempty"`
}

// GapList is the response envelope of the gap report.
type GapList struct {
	Gaps []Gap `json:"gaps"`
}

// FrontierTask is one row of the frontier mirror, annotated with the
// overview-only critical-path measures (never consumed by claim --next).
type FrontierTask struct {
	ID         string `json:"id"`
	Title      string `json:"title"`
	Project    string `json:"project"`
	Priority   string `json:"priority"`
	Concern    string `json:"concern,omitempty"`
	FanOut     int    `json:"fan_out"`
	Depth      int    `json:"depth"`
	IsCritical bool   `json:"is_critical"`
}

// CriticalPath is the `lode task critical-path` payload.
type CriticalPath struct {
	MaxDepth int `json:"max_depth"`
	// Tasks are the critical tasks by depth. The rows come from the DAG, not
	// from a task read, so Title, Project and Priority are always zero here —
	// only ID, Depth, FanOut and IsCritical are populated. Callers wanting the
	// other three read the task itself.
	Tasks  []FrontierTask `json:"tasks"`
	Cycles [][]string     `json:"cycles,omitempty"`
}

// Drift bundles the three 4.1 reads.
type Drift struct {
	Violations   []DriftEdge `json:"violations"`
	StaleIntent  []DriftEdge `json:"stale_intent"`
	Acknowledged []Deviation `json:"acknowledged,omitempty"`
}

// DriftParams is the query string of GET /api/v1/drift.
type DriftParams struct {
	// Acknowledged also returns the accepted deviations, active and expired.
	Acknowledged bool `query:"acknowledged,omitempty"`
}

// How the knowledge graph answered a drift board read.
const (
	DriftGraphOK            = "ok"
	DriftGraphNotConfigured = "not_configured"
	DriftGraphUnavailable   = "unavailable"
)

// DriftBoard is the response body of GET /api/v1/drift/board, the four reads
// of the Drift page (WL-REQ-1362) in one. Frontier and CriticalPath come from
// the backbone and are always there. Violations, StaleIntent and Gaps come
// from the knowledge graph and mean something only when Graph is "ok": with
// "not_configured" or "unavailable" nothing looked, which is not "none found".
type DriftBoard struct {
	Frontier     []FrontierTask `json:"frontier"`
	CriticalPath CriticalPath   `json:"critical_path"`
	Graph        string         `json:"graph"`
	Violations   []DriftEdge    `json:"violations"`
	StaleIntent  []DriftEdge    `json:"stale_intent"`
	Gaps         []Gap          `json:"gaps"`
}

// DeriveResult reports one deriver run (WL-SPEC-82). internal/derive aliases
// this as derive.Result; the shape is declared here because a handler
// serializes it (WL-RULE-1349).
type DeriveResult struct {
	Graph   string `json:"graph"`
	Hash    string `json:"hash"`
	Skipped bool   `json:"skipped"`
	Bytes   int    `json:"bytes"`
	// Empty reports that the deriver produced no triples at all. Legitimate
	// for some sources (worklode's own go-imports: one whole-repo component,
	// so every import edge is intra-component and dropped by design), and the
	// signature of a broken input for the rest — so it is reported, never
	// inferred from Bytes by each caller.
	Empty bool `json:"empty"`
}

// DeriveResponse is the response envelope of a deriver run.
type DeriveResponse struct {
	Results []DeriveResult `json:"results"`
}
