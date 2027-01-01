package progress

import (
	"slices"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// StallOrder is WL-REQ-1962's reason order. The spec-level items sit beside
// the reason they count as: accept is the subject's turn, unplanned is grey.
var StallOrder = []string{"your_turn", "accept", "failing", "blocked", "machine", "working", "idle", "unplanned"}

// StallReason is WL-REQ-1962: why an open task is not landed, for subject.
// The first reason that holds wins. A landed or abandoned task has none.
func StallReason(f PositionFacts, subject string) string {
	class := TaskClass(f.State, f.DoneState)
	switch {
	case class == "landed" || class == "abandoned":
		return ""
	case subject != "" && (slices.Contains(f.ApprovalFor, subject) || slices.Contains(f.DecisionFor, subject)):
		return "your_turn"
	case f.PR != nil && f.CI != nil && f.CI.Conclusion == "failure":
		return "failing"
	case f.BlockedBy != "" || f.PlanBlocked != "":
		return "blocked"
	case f.Queued,
		f.PR != nil && f.CI != nil && (f.CI.Status == "in_progress" || f.CI.Status == "queued"),
		model.DeliveryRanks[f.State] > 0: // landed short of done_state
		return "machine"
	case (f.State == "in_progress" || f.State == "in_review") && f.Lease != nil:
		return "working"
	default:
		return "idle"
	}
}

// TurnKind is what awaits subject on a your_turn task: "approval" or
// "decision", approval first when both do. It is "" when neither does.
func TurnKind(f PositionFacts, subject string) string {
	switch {
	case subject == "":
		return ""
	case slices.Contains(f.ApprovalFor, subject):
		return "approval"
	case slices.Contains(f.DecisionFor, subject):
		return "decision"
	default:
		return ""
	}
}

// StallCounts counts tasks per stall reason plus a spec's accept items (draft
// plans the subject owns) and unplanned requirements, in StallOrder. Items with no
// count are left out (WL-REQ-1962).
func StallCounts(tasks []Task, accept, unplanned int) []model.ProgressSlice {
	n := map[string]int{"accept": accept, "unplanned": unplanned}
	for _, t := range tasks {
		if t.Stall != "" {
			n[t.Stall]++
		}
	}
	var out []model.ProgressSlice
	for _, r := range StallOrder {
		if n[r] > 0 {
			out = append(out, model.ProgressSlice{State: r, Count: n[r]})
		}
	}
	return out
}
