package model

import "encoding/json"

// RepoMapping is a repo mapped to a project, with the terminal delivery state
// that counts as fully delivered for it (merged, deployed_prod, or released).
type RepoMapping struct {
	Repo      string `json:"repo"`
	DoneState string `json:"done_state"`
}

// Project is the wire form of a project, including its mapped repos and
// ranking focus (the ordered list of concerns claim-next should prioritize).
type Project struct {
	ID    string        `json:"id"`
	Name  string        `json:"name"`
	Key   string        `json:"key"`
	Repos []RepoMapping `json:"repos"`
	Focus []string      `json:"focus"`

	// The approval flow governing the project (WL-REQ-118), so a reader can
	// name it without unmarshalling the stored snapshot. Absent until a
	// flow is applied.
	ApprovalFlowName string `json:"approval_flow_name,omitempty"`
	ApprovalFlowRev  string `json:"approval_flow_rev,omitempty"`

	// Labels are free-form classification stamped at promotion (WL-REQ-118),
	// e.g. kind=sunstone-story. Horizon is "bounded" or "standing"
	// (migration 0074).
	Labels  map[string]string `json:"labels"`
	Horizon string            `json:"horizon"`

	// Settings is the small per-project override set behind the server-side
	// key allowlist (increment 3 R9, migration 0084) — e.g. plan_tokens_soft
	// and plan_tokens_hard (S6, S19). Never nil on the wire; an empty object
	// means no overrides. json.RawMessage per value, not any (WL-RULE-1349: an
	// opaque stored payload passing through, not a shape this package states).
	Settings map[string]json.RawMessage `json:"settings"`

	// DefaultDeliverables is the done declaration a task inherits when it has
	// none of its own (WL-REQ-132): DoneMerge, DoneManual and deliverable ids,
	// in order. Never null on the wire.
	DefaultDeliverables []string `json:"default_deliverables"`
}

// ProjectSettingsInput is the request body for PATCH
// /api/v1/projects/{id}/settings (increment 3 R9): a partial update merged
// into projects.settings. Each key must be one the server's allowlist
// accepts (internal/store/projectsettings.go); a null value removes the key.
// json.RawMessage per value, not any, so a JSON null literal survives
// decoding distinguishable from an absent key, which the store's
// null-removes rule depends on.
type ProjectSettingsInput map[string]json.RawMessage

// ProjectListResponse is the response body of GET /api/v1/projects.
type ProjectListResponse struct {
	Projects []Project `json:"projects"`
}

// ProjectResolveParams is the query string of GET /api/v1/projects/resolve.
type ProjectResolveParams struct {
	// Remote is the git remote URL to resolve to its mapped project.
	Remote string `query:"remote,omitempty"`
}

// ProjectDetailParams is the query string of GET /api/v1/projects/{id}.
type ProjectDetailParams struct {
	// From bounds the cost window's start (YYYY-MM-DD), inclusive; omitted
	// leaves that end unbounded.
	From string `query:"from,omitempty"`
	// To bounds the cost window's end (YYYY-MM-DD), inclusive; omitted
	// leaves that end unbounded.
	To string `query:"to,omitempty"`
}

// CreateProjectInput is the request body for CreateProject (POST
// /api/v1/projects).
type CreateProjectInput struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Key  string `json:"key"`

	// Labels and Horizon are optional (WL-REQ-118); the schema default applies
	// when omitted (labels {}, horizon "standing"). Horizon lets the
	// standing intake project be created with horizon: "standing" over
	// the API.
	Labels  map[string]string `json:"labels,omitempty"`
	Horizon string            `json:"horizon,omitempty"`
}

// PatchProjectInput is the settable-field set of PATCH
// /api/v1/projects/{id}. Every field is a pointer so an absent field (nil)
// is distinguished from one present-but-empty (a clear): sending
// focus_note:"" clears the pinned-focus card, decision_title:"" clears the
// next-decision card. FocusPinnedBy, DecisionAccountable, and
// DecisionReadiness are the companion fields of their trigger (FocusNote /
// DecisionTitle) and are ignored without it.
type PatchProjectInput struct {
	Focus               *[]string `json:"focus"`
	FocusNote           *string   `json:"focus_note"`
	FocusPinnedBy       *string   `json:"focus_pinned_by"`
	DecisionTitle       *string   `json:"decision_title"`
	DecisionAccountable *string   `json:"decision_accountable"`
	DecisionReadiness   *string   `json:"decision_readiness"`
	// DefaultDeliverables, when non-nil, replaces the project's default done
	// declaration (WL-REQ-1614); [] declares nothing.
	DefaultDeliverables *[]string `json:"default_deliverables,omitempty"`
}

// AddRepoInput is the request body for AddRepo (POST
// /api/v1/projects/{id}/repos). DoneState is optional; empty leaves the
// mapping at the schema default.
type AddRepoInput struct {
	Repo      string `json:"repo"`
	DoneState string `json:"done_state"`
}

// SetRepoDoneStateInput is the request body of PATCH
// /api/v1/repos/{owner}/{name}. done_state is the only settable field on an
// already-mapped repo, and it is required.
type SetRepoDoneStateInput struct {
	DoneState string `json:"done_state"`
}

// SetRepoDoneStateResult is the response of that endpoint when it has something
// to say, with status 200. Without a warning it answers 204 and no body.
type SetRepoDoneStateResult struct {
	Repo      string   `json:"repo"`
	DoneState string   `json:"done_state"`
	Warnings  []string `json:"warnings,omitempty"`
}

// AddRepoResult is the response from AddRepo. Warnings are non-fatal setup
// problems — the mapping was created regardless.
type AddRepoResult struct {
	ProjectID string   `json:"project_id"`
	Repo      string   `json:"repo"`
	DoneState string   `json:"done_state"`
	Warnings  []string `json:"warnings,omitempty"`
}
