package progress

import (
	"slices"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestStallReason covers WL-REQ-1962: one row per reason, then each adjacent
// precedence pair, then the tasks that have no reason.
func TestStallReason(t *testing.T) {
	pr := &PRFact{Number: 7}
	failed := &CIFact{Status: "completed", Conclusion: "failure"}
	running := &CIFact{Status: "in_progress"}
	lease := &LeaseFact{Actor: "bob"}

	cases := []struct {
		name string
		f    PositionFacts
		want string
	}{
		// One row per reason.
		{"approval awaits the subject", PositionFacts{State: "in_review", ApprovalFor: []string{"bob", "me"}}, "your_turn"},
		{"decision is the subject's", PositionFacts{State: "ready", DecisionFor: []string{"me"}}, "your_turn"},
		{"failed check on the PR", PositionFacts{State: "in_review", PR: pr, CI: failed}, "failing"},
		{"open blocker task", PositionFacts{State: "ready", BlockedBy: "WL-1"}, "blocked"},
		{"plan blocked by an unfinished plan", PositionFacts{State: "ready", PlanBlocked: "WL-PLAN-1"}, "blocked"},
		{"checks running", PositionFacts{State: "in_review", PR: pr, CI: running}, "machine"},
		{"in the merge queue", PositionFacts{State: "in_review", PR: pr, Queued: true}, "machine"},
		{"landed short of done_state", PositionFacts{State: "merged", DoneState: "deployed_prod"}, "machine"},
		{"in_progress with a lease", PositionFacts{State: "in_progress", Lease: lease}, "working"},
		{"in_review with a lease", PositionFacts{State: "in_review", Lease: lease}, "working"},
		{"ready and unclaimed", PositionFacts{State: "ready"}, "idle"},
		{"in_progress without a lease", PositionFacts{State: "in_progress"}, "idle"},
		{"approval awaits someone else", PositionFacts{State: "in_review", ApprovalFor: []string{"bob"}}, "idle"},

		// Precedence pairs: the earlier reason wins.
		{"your_turn over failing", PositionFacts{State: "in_review", ApprovalFor: []string{"me"}, PR: pr, CI: failed}, "your_turn"},
		{"failing over blocked", PositionFacts{State: "in_review", PR: pr, CI: failed, BlockedBy: "WL-1"}, "failing"},
		{"blocked over machine", PositionFacts{State: "in_review", PR: pr, CI: running, PlanBlocked: "WL-PLAN-1"}, "blocked"},
		{"machine over working", PositionFacts{State: "in_review", PR: pr, CI: running, Lease: lease}, "machine"},
		{"working over idle", PositionFacts{State: "in_progress", Lease: lease}, "working"},

		// No reason.
		{"landed at done_state", PositionFacts{State: "deployed_prod", DoneState: "deployed_prod", ApprovalFor: []string{"me"}}, ""},
		{"landed with no repo", PositionFacts{State: "merged"}, ""},
		{"abandoned", PositionFacts{State: "abandoned"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := StallReason(c.f, "me"); got != c.want {
				t.Errorf("StallReason(%+v) = %q, want %q", c.f, got, c.want)
			}
		})
	}
}

// TestStallCounts pins WL-REQ-1962's count order, the spec-level items, and
// that reasons without tasks are left out.
func TestStallCounts(t *testing.T) {
	tasks := []Task{
		{ID: "WL-1", Stall: "idle"},
		{ID: "WL-2", Stall: "your_turn"},
		{ID: "WL-3", Stall: ""}, // landed
		{ID: "WL-4", Stall: "idle"},
		{ID: "WL-5", Stall: "failing"},
		{ID: "WL-6", Stall: "idle"},
		{ID: "WL-7", Stall: "your_turn"},
	}
	got := StallCounts(tasks, 1, 2)
	want := []model.ProgressSlice{
		{State: "your_turn", Count: 2},
		{State: "accept", Count: 1},
		{State: "failing", Count: 1},
		{State: "idle", Count: 3},
		{State: "unplanned", Count: 2},
	}
	if !slices.Equal(got, want) {
		t.Errorf("StallCounts = %v, want %v", got, want)
	}
	if got := StallCounts(nil, 0, 0); got != nil {
		t.Errorf("StallCounts with nothing open = %v, want nil", got)
	}
}
