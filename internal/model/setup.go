package model

import (
	"fmt"
	"strings"
	"time"
)

// Setup is what a coding agent runs as: the agent program, the model and the
// effort level. Effort is "" for a model that has none.
type Setup struct {
	Agent  string `json:"agent"`
	Model  string `json:"model"`
	Effort string `json:"effort"`
}

// DefaultBaselineSetup is what a project that names no baseline is compared
// with: the setup its work runs on today.
var DefaultBaselineSetup = Setup{Agent: "claude-code", Model: "claude-opus-5-6", Effort: "high"}

// DefaultSetupRisk is how many percentage points lower a cheaper setup's pass
// rate may be, for every task kind a project sets no limit of its own for.
const DefaultSetupRisk = 10.0

// String is the setup as one word, agent/model/effort: what a person types
// and reads. A setup with no effort has no last part.
func (s Setup) String() string {
	if s.Effort == "" {
		return s.Agent + "/" + s.Model
	}
	return s.Agent + "/" + s.Model + "/" + s.Effort
}

// ParseSetup reads the String form. The first part is the agent and, from
// three parts on, the last is the effort, so a model name may hold a slash
// only when an effort follows it.
func ParseSetup(s string) (Setup, error) {
	parts := strings.Split(strings.TrimSpace(s), "/")
	var out Setup
	switch {
	case len(parts) == 2:
		out = Setup{Agent: parts[0], Model: parts[1]}
	case len(parts) > 2:
		last := len(parts) - 1
		out = Setup{Agent: parts[0], Model: strings.Join(parts[1:last], "/"), Effort: parts[last]}
		if out.Effort == "" {
			return Setup{}, fmt.Errorf("setup %q ends in a slash: want agent/model/effort", s)
		}
	default:
		return Setup{}, fmt.Errorf("setup %q: want agent/model/effort, e.g. %s", s, DefaultBaselineSetup)
	}
	if err := out.Validate(); err != nil {
		return Setup{}, err
	}
	return out, nil
}

// Validate refuses a setup that names no known agent or no model.
func (s Setup) Validate() error {
	if !AgentKnown(s.Agent) {
		return fmt.Errorf("unknown agent %q in setup %q: want one of %s", s.Agent, s, strings.Join(KnownAgents, ", "))
	}
	if strings.TrimSpace(s.Model) == "" {
		return fmt.Errorf("setup %q names no model", s)
	}
	return nil
}

// Trial outcomes. A trial replays a finished task on one setup and is scored
// by the tests that shipped with the original change.
const (
	TrialPass      = "pass"      // the shipped tests pass
	TrialDifferent = "different" // right behaviour under other names; counts as passed
	TrialWrong     = "wrong"     // the behaviour is wrong
	TrialCapped    = "capped"    // stopped at the trial's limit before it finished
)

// TrialOutcomes is the setup_trials.outcome CHECK constraint's value set.
var TrialOutcomes = []string{TrialPass, TrialDifferent, TrialWrong, TrialCapped}

// TrialPassed reports whether an outcome counts as passed.
func TrialPassed(outcome string) bool { return outcome == TrialPass || outcome == TrialDifferent }

// SetupTrial is one replay of a finished task on one setup.
type SetupTrial struct {
	Task string `json:"task"`
	Kind string `json:"kind"`
	// Agent is claude-code when absent.
	Agent   string `json:"agent,omitempty"`
	Model   string `json:"model"`
	Effort  string `json:"effort,omitempty"`
	Outcome string `json:"outcome"`
	// CostUSD is a decimal string, so it reaches the database exactly.
	CostUSD string     `json:"cost_usd"`
	RanAt   *time.Time `json:"ran_at,omitempty"`
	// Run tells repeats of one task on one setup apart. When it is absent the
	// server numbers repeats 1, 2, … in the order they are sent.
	Run int `json:"run,omitempty"`
}

// SetupTrialsInput is the request body of POST
// /api/v1/projects/{id}/setup-trials. Batch names the replay the runs came
// from; sending a run of the same batch, task, setup and run number again
// replaces it.
type SetupTrialsInput struct {
	Batch string       `json:"batch"`
	Runs  []SetupTrial `json:"runs"`
}

// SetupTrialsResult says what a SetupTrialsInput changed.
type SetupTrialsResult struct {
	Batch     string `json:"batch"`
	Added     int    `json:"added"`
	Updated   int    `json:"updated"`
	Unchanged int    `json:"unchanged"`
}

// Recommendation statuses: what a SetupRecommendation rests on.
const (
	SetupCheaper  = "cheaper"  // a cheaper setup is shown to pass about as often
	SetupBaseline = "baseline" // trials exist and show no such setup yet
	SetupNone     = "none"     // no trials of this kind, so nothing to recommend
)

// SetupStatuses lists them.
var SetupStatuses = []string{SetupCheaper, SetupBaseline, SetupNone}

// Evidence verdicts: what the trials say about one setup against the baseline.
const (
	EvidencePasses        = "passes"         // cheaper, and shown to stay within the allowed risk
	EvidenceUndecided     = "undecided"      // too few shared tasks to tell
	EvidenceFails         = "fails"          // shown to exceed the allowed risk
	EvidenceDearer        = "dearer"         // costs as much or more per passing task
	EvidenceNotComparable = "not_comparable" // no shared task, or costs in different currencies
)

// SetupEvidence compares one setup with the baseline on the tasks both ran.
type SetupEvidence struct {
	Setup   Setup  `json:"setup"`
	Verdict string `json:"verdict"`
	// Tasks is how many tasks both setups ran; every number below is about
	// those tasks alone. Runs counts this setup's trials of them.
	Tasks int `json:"tasks"`
	Runs  int `json:"runs"`
	// NeitherPassed is how many of Tasks neither setup ever passed. They show
	// no difference between the two, so LowerBound leaves them out.
	NeitherPassed int `json:"neither_passed"`
	// Different is how many of Runs passed under other names.
	Different int `json:"different"`
	// The rates are shares from 0 to 1. A task run more than once counts once,
	// at its own pass rate.
	PassRate         float64 `json:"pass_rate"`
	BaselinePassRate float64 `json:"baseline_pass_rate"`
	// LowerBound is the one-sided 95% lower bound of PassRate less
	// BaselinePassRate.
	LowerBound float64 `json:"lower_bound"`
	// Better is set when that bound is above zero: this setup clearly passes
	// more often than the baseline.
	Better bool `json:"better,omitempty"`
	// CostPerPass is the cost of all runs over the number that passed, "" when
	// none passed or the runs were billed in more than one currency.
	CostPerPass         string `json:"cost_per_pass,omitempty"`
	BaselineCostPerPass string `json:"baseline_cost_per_pass,omitempty"`
	Currency            string `json:"currency,omitempty"`
	// Saving is the share of the baseline's cost per passing task saved,
	// negative when this setup costs more; absent when either cost is.
	Saving *float64 `json:"saving,omitempty"`
	// MoreTasks is about how many more shared tasks would settle an undecided
	// verdict if they went like the ones so far; absent when none would.
	MoreTasks *int `json:"more_tasks,omitempty"`
}

// SetupRecommendation is the setup to use for one task kind, with the reason
// and the evidence. It is computed on read and never stored.
type SetupRecommendation struct {
	Kind   string `json:"kind"`
	Status string `json:"status"`
	// Setup is nil when Status is none.
	Setup    *Setup `json:"setup"`
	Baseline Setup  `json:"baseline"`
	// Reason is one line; Note is a second one when the baseline itself passes
	// clearly less often than another setup.
	Reason string `json:"reason"`
	Note   string `json:"note,omitempty"`
	// RiskPoints is how many percentage points lower a cheaper setup's pass
	// rate may be. RiskDefault is true when the project sets no limit of its
	// own for this kind.
	RiskPoints  float64 `json:"risk_points"`
	RiskDefault bool    `json:"risk_default"`
	// Tasks counts the distinct tasks of this kind with a trial on any setup.
	Tasks int `json:"tasks"`
	// Evidence has one entry per setup tried besides the baseline.
	Evidence []SetupEvidence `json:"evidence"`
}

// Chosen is the evidence for the recommended setup, nil when that is the
// baseline or there is none.
func (r SetupRecommendation) Chosen() *SetupEvidence {
	if r.Status != SetupCheaper || r.Setup == nil {
		return nil
	}
	for i := range r.Evidence {
		if r.Evidence[i].Setup == *r.Setup {
			return &r.Evidence[i]
		}
	}
	return nil
}

// SetupRecommendations is the response of GET /api/v1/projects/{id}/setups:
// one recommendation per task kind.
type SetupRecommendations struct {
	Project string                `json:"project"`
	Kinds   []SetupRecommendation `json:"kinds"`
}
