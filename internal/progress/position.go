package progress

import (
	"fmt"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// PositionFacts is one task's run-board facts, typed so Position
// stays pure: no store, no HTTP, no clock reads beyond the Now field a
// caller fills.
type PositionFacts struct {
	State     string
	DoneState string // the task's repo done_state, "" when none (TaskClass)
	Assignee  string
	Lease     *LeaseFact // nil when none live
	PR        *PRFact    // nil when no open PR carries the task
	CI        *CIFact    // latest run for PR.HeadSHA, nil when none
	Queued    bool       // part 4 sets this; false until then
	Now       time.Time

	// WL-REQ-1962's stall facts, read by StallReason.
	ApprovalFor []string // actors an open approval on the task or its PR awaits
	DecisionFor []string // actors who may answer an open decision on the task
	BlockedBy   string   // first open blocker task id, "" when none
	PlanBlocked string   // ref of an unfinished plan the task's plan is blockedBy, "" when none
}

// LeaseFact is a live lease on a task (WL-REQ-94).
type LeaseFact struct {
	Actor string
	Since time.Time
}

// PRFact is the open pull request carrying a task.
type PRFact struct {
	Repo   string
	Number int64
	URL    string
	// MergeQueue reports whether the PR's repo runs a merge queue on its
	// base branch, sourced from stored branch rules (WL-REQ-1340).
	// Unknown reads as false — the merge button's fact, not the ladder's:
	// Position decides the queued rung from Queued, not this field.
	MergeQueue bool
}

// CIFact is the latest CI run for a PR's head SHA.
type CIFact struct {
	Status     string
	Conclusion string
}

// deliveryText renders TaskClass's "landed" states per WL-REQ-1782's ladder.
var deliveryText = map[string]string{
	"merged":        "merged",
	"deployed_dev":  "deployed to dev",
	"deployed_prod": "deployed to prod",
	"released":      "released",
	"completed":     "completed",
}

// Position renders a task's position on WL-REQ-1336's ladder: the first
// rung that applies wins. A landed state (TaskClass) always wins over any
// PR or CI fact, so a stale PR row on a merged task can't outrank the
// delivery state that already superseded it.
func Position(f PositionFacts) string {
	if TaskClass(f.State, f.DoneState) == "landed" {
		if text, ok := deliveryText[f.State]; ok {
			return text
		}
	}
	switch {
	case f.Queued:
		return "queued for merge"
	case f.PR != nil && f.CI != nil && f.CI.Conclusion == "failure":
		return fmt.Sprintf("checks failed on PR #%d", f.PR.Number)
	case f.PR != nil && f.CI != nil && (f.CI.Status == "in_progress" || f.CI.Status == "queued"):
		return fmt.Sprintf("checks running on PR #%d", f.PR.Number)
	case f.PR != nil:
		return fmt.Sprintf("PR #%d open", f.PR.Number)
	case f.State == "in_review":
		return "in review"
	case f.State == "in_progress" && f.Lease != nil:
		return fmt.Sprintf("claimed by %s, %s", f.Lease.Actor, humanAge(f.Now.Sub(f.Lease.Since)))
	case f.State == "ready" && f.Assignee != "":
		return fmt.Sprintf("assigned to %s", f.Assignee)
	case f.State == "ready":
		return "ready"
	default:
		return f.State
	}
}

// MergeAct describes WL-REQ-1785's act on a task's open pull request: which PR
// the button posts about, whether the base branch runs a merge queue (which
// decides queue-or-merge), and the reason the act is unavailable. Nil when
// there is nothing to act on — no open PR, or a task whose delivery state
// already outran it.
//
// Merge's own preconditions are the ones worklode holds facts for: a PR
// already in the queue, and a latest CI run that has not concluded success.
// Whether a PR is a draft or mergeable is not stored, so GitHub refuses
// those and its message reaches the page as a 409.
func MergeAct(f PositionFacts) *model.ProgressMerge {
	if f.PR == nil || TaskClass(f.State, f.DoneState) == "landed" {
		return nil
	}
	m := &model.ProgressMerge{Repo: f.PR.Repo, Number: f.PR.Number, Queue: f.PR.MergeQueue}
	switch {
	case f.Queued:
		m.Reason = "already queued for merge"
	case !m.Queue && (f.CI == nil || f.CI.Conclusion != "success"):
		// The queue runs its own checks, so only the plain merge waits for
		// them here.
		m.Reason = "checks have not passed"
	}
	return m
}

// humanAge renders a duration in the coarsest single unit that stays
// legible: minutes under an hour, hours under a day, days beyond that
// ("4m", "2h", "3d").
func humanAge(d time.Duration) string {
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d/time.Hour))
	default:
		return fmt.Sprintf("%dd", int(d/(24*time.Hour)))
	}
}
