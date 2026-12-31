package model

// ReplayResult is one reconcile replay run's report (WL-REQ-297). It is
// the "replay" section of the POST /api/v1/reconcile response body, so ADR
// 036 puts it here rather than in internal/hooks.
// Truncated and ErrorsOmitted report the two caps the run works under: the
// candidate batch is bounded so a large backlog is not read into memory at
// once, and the error list is bounded so a bad backlog cannot produce an
// unboundedly large response body. Both are re-run signals, not failures —
// replay is re-runnable, and applied events leave the candidate set.
type ReplayResult struct {
	DryRun        bool     `json:"dry_run"`
	Candidates    int      `json:"candidates"`
	Replayed      int      `json:"replayed"`
	StillUnmapped int      `json:"still_unmapped"`
	Truncated     bool     `json:"truncated,omitempty"`
	Errors        []string `json:"errors,omitempty"`
	ErrorsOmitted int      `json:"errors_omitted,omitempty"`
}

// WhoAmI is the response of GET /api/v1/whoami (WL-SPEC-80): the calling
// actor's identity, as internal/api resolves it from the request's Subject
// and internal/cli decodes it back — one declaration per WL-RULE-1349, not a
// same-shaped struct in each package.
//
// Groups are the Keycloak groups the actor held at their last login, the names
// an approval's required_role is matched against: they are what lets a page
// say who may decide before anyone tries (WL-REQ-1608). Never null.
type WhoAmI struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	// Name is the actor's display name, "" when none is set.
	Name   string   `json:"name,omitempty"`
	Admin  bool     `json:"admin"`
	Groups []string `json:"groups"`
}

// ReconcileInput is the request body of POST /api/v1/reconcile, and what
// the CLI (`lode task reconcile`) sends. Repo and Task are mutually exclusive
// bounds; Since accepts RFC 3339 or a Go duration, resolved against the
// server clock.
type ReconcileInput struct {
	Repo   string `json:"repo,omitempty"`
	Task   string `json:"task,omitempty"`
	Since  string `json:"since,omitempty"`
	DryRun bool   `json:"dry_run,omitempty"`
}

// ReconcileResponse is one reconcile run's report, one section per engine.
// Replay is null when --task bounded the run (replay cannot be task-scoped).
// Poll is null when polling did not run: PollSkipped says the App was not
// configured, PollError says the poll ran and failed. Either way the replay
// section stands on its own — engine 1 has already written by then.
type ReconcileResponse struct {
	RunID       string        `json:"run_id"`
	DryRun      bool          `json:"dry_run"`
	Replay      *ReplayResult `json:"replay"`
	Poll        *PollResult   `json:"poll"`
	PollSkipped string        `json:"poll_skipped,omitempty"`
	PollError   string        `json:"poll_error,omitempty"`
}

// PollResult is one reconcile poll run's report (WL-SPEC-80 engine 2). Like
// ReplayResult it is a section of the POST /api/v1/reconcile response body,
// so WL-RULE-1349 puts it here rather than in internal/reconcile. Repaired is what
// the run observed, not what it changed — see `lode task reconcile --help`.
type PollResult struct {
	RunID      string       `json:"run_id"`
	DryRun     bool         `json:"dry_run"`
	Candidates int          `json:"candidates"`
	Repaired   []TaskRepair `json:"repaired,omitempty"`
	Errors     []string     `json:"errors,omitempty"`
}

// TaskRepair is what the run did (or would do) for one task.
type TaskRepair struct {
	TaskID        string   `json:"task_id"`
	Repo          string   `json:"repo"`
	State         string   `json:"state"` // state before the run
	PRsUpdated    []int64  `json:"prs_updated,omitempty"`
	CommitsLanded []string `json:"commits_landed,omitempty"`
}
