package model

import "time"

// ClaimResponse is the response body of POST /api/v1/tasks/{id}/claim.
// StalePlan is set to the plan document's ref when the task was minted from
// a plan that is now stale (WL-REQ-171) — a flag, never a refusal.
type ClaimResponse struct {
	Lease     Lease  `json:"lease"`
	Branch    string `json:"branch"`
	StalePlan string `json:"stale_plan,omitempty"`
}

// ClaimHolder names the lease that made a claim conflict, when it was still
// there to be read: the claim path looks it up best-effort, so a conflict can
// legitimately answer without one.
type ClaimHolder struct {
	ActorID   string    `json:"actor_id"`
	ExpiresAt time.Time `json:"expires_at"`
}

// ClaimConflictResponse is the 409 body of POST /api/v1/tasks/{id}/claim. It
// is an ErrorResponse plus the holder, so a client that only reads "error"
// sees the same shape it sees everywhere else.
type ClaimConflictResponse struct {
	Error  string       `json:"error"`
	Holder *ClaimHolder `json:"holder,omitempty"`
}

// TaskListResponse is the response body of GET /api/v1/tasks.
type TaskListResponse struct {
	Tasks []Task `json:"tasks"`
}

// ClaimNextPickLease is the lease shard of a ClaimNextPick, present only when
// the pick was actually claimed (not a dry run or a no-ready-task response).
type ClaimNextPickLease struct {
	Worktree  string    `json:"worktree"`
	ExpiresAt time.Time `json:"expires_at"`
	// Setup and SetupChosen are as on Lease.
	Setup       *Setup `json:"setup,omitempty"`
	SetupChosen bool   `json:"setup_chosen,omitempty"`
}

// ClaimNextPick is the wire form of a claim-next candidate/claimed task: a
// slimmer projection than Task, matching the ranking-relevant fields (spec
// 005) rather than the full task record.
type ClaimNextPick struct {
	ID   string `json:"id"`
	Slug string `json:"slug"`
	// Branch is the server-authoritative task branch (<prefix><id>-<slug>).
	Branch   string              `json:"branch"`
	Concern  string              `json:"concern"`
	Priority string              `json:"priority"`
	FanOut   int                 `json:"fan_out"`
	Project  string              `json:"project"`
	Lease    *ClaimNextPickLease `json:"lease,omitempty"`
	// StalePlan is the ref of the plan this task was minted from when that
	// plan is stale (WL-REQ-171): the task text may predate an amendment to the
	// spec it covers. A flag on the pick, never a refusal to claim it.
	StalePlan string `json:"stale_plan,omitempty"`
}

// ClaimNextResponse is the response body of POST /api/v1/tasks/claim-next.
// Task is nil only when no ready task exists (Claimed is false and Reason is
// "no-ready-task"). A dry-run hit sets DryRun and Task but leaves Claimed
// false and Task.Lease nil.
type ClaimNextResponse struct {
	Claimed bool           `json:"claimed"`
	Reason  string         `json:"reason,omitempty"`
	DryRun  bool           `json:"dry_run,omitempty"`
	Task    *ClaimNextPick `json:"task,omitempty"`
}

// ClaimInput is the request body for ClaimTask (POST
// /api/v1/tasks/{id}/claim). TTLSeconds <= 0 (the zero value) means the
// server default. Setup states the setup the claimer means to use in place of
// the recommended one.
type ClaimInput struct {
	Worktree   string `json:"worktree"`
	TTLSeconds int    `json:"ttl_seconds"`
	Setup      *Setup `json:"setup,omitempty"`
}

// ClaimNextInput is the request body for ClaimNext (POST
// /api/v1/tasks/claim-next). Worktree is required unless DryRun is set;
// TTLSeconds <= 0 means the server default. Kind narrows the candidate set
// the same way Project does, and takes a comma-separated list of kinds so a
// loop can restrict itself to its own tier (WL-REQ-171): empty matches every
// kind. Setup is as on ClaimInput.
type ClaimNextInput struct {
	Project     string `json:"project"`
	Kind        string `json:"kind"`
	StrictFocus bool   `json:"strict_focus"`
	DryRun      bool   `json:"dry_run"`
	Worktree    string `json:"worktree"`
	TTLSeconds  int    `json:"ttl_seconds"`
	Setup       *Setup `json:"setup,omitempty"`
}

// ReplanInput is the request body for Replan (POST /api/v1/work/replan):
// hand a stale plan out as a claimed design task (WL-REQ-171, S28). Plan is
// optional; empty picks the oldest stale plan in Project.
type ReplanInput struct {
	Project    string `json:"project"`
	Plan       string `json:"plan,omitempty"`
	Worktree   string `json:"worktree,omitempty"`
	TTLSeconds int    `json:"ttl_seconds,omitempty"`
}

// RenewInput is the request body for RenewLease (POST
// /api/v1/tasks/{id}/renew). TTLSeconds <= 0 means the server default.
type RenewInput struct {
	TTLSeconds int `json:"ttl_seconds"`
}

// RebindWorktreeInput is the request body for RebindWorktree (POST
// /api/v1/tasks/{id}/lease/worktree): move the caller's active lease to a
// new worktree.
type RebindWorktreeInput struct {
	Worktree string `json:"worktree"`
}

// AssignInput is the optional request body of POST
// /api/v1/tasks/{id}/assign: an empty or missing assignee defaults to the
// caller.
type AssignInput struct {
	Assignee string `json:"assignee"`
}
