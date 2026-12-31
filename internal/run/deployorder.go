package run

import (
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

const (
	// orderFresh is how old the server's answer about the order may be.
	orderFresh = 10 * time.Minute
	// orderLimit is how long a change goes on waiting for its turn when nothing
	// else is under way in the run. The server hears of a merge or a deploy
	// from others, and later than the runner.
	orderLimit = 15 * time.Minute
)

// order says why a change has to wait until another task is merged or deployed
// (WL-REQ-1901), or nothing. The server judges that: in one repository the
// merge frees a change, across two the deploy does. What it did not say counts
// as a reason to wait.
//
// The commit status can only add a wait. It follows the server's answer after
// some seconds, and where a ruleset requires it, GitHub refuses the merge until
// then.
func (p *pass) order(a Attempt) string {
	switch o := a.MergeOrder; {
	// While Worklode is down its last answer stands, and nothing new merges.
	case o == nil || p.Now.Sub(p.RunAt) > orderFresh && !p.Down[ServiceWorklode]:
		return "Worklode did not say whether another task has to be deployed first"
	case len(o.WaitsFor) > 0:
		var needs []string
		for _, w := range o.WaitsFor {
			switch w.Needs {
			case model.NeedsMerge:
				needs = append(needs, w.Task+" to merge")
			case model.NeedsLook:
				needs = append(needs, "somebody to look whether "+w.Task+" is deployed")
			default:
				needs = append(needs, "the deploy of "+w.Task)
			}
		}
		return "it waits for " + strings.Join(needs, ", and for ")
	case a.PR != nil && a.PR.DeployOrder != "" && a.PR.DeployOrder != "success":
		return "the status worklode/deploy-order is " + a.PR.DeployOrder + " on GitHub"
	}
	return ""
}

// goesAfter is whether the work of a task goes before a change. A parent's work is
// that of all its children, so the task need not be the one an edge names.
func goesAfter(a Attempt, task string) bool {
	return a.MergeOrder != nil && slices.Contains(a.MergeOrder.After, task)
}

// waitsInVain is whether nothing that this run still does can free a change
// that waits for its turn: the run did nothing for a while, and no deploy that
// the change waits for is being repeated.
func (p *pass) waitsInVain(a Attempt) bool {
	return p.since(hubNeeds, p.changedAt(), a.UpdatedAt) >= orderLimit &&
		!slices.ContainsFunc(p.open, func(b Attempt) bool { return isMerged(b) && goesAfter(a, b.Task) })
}

// orderNote is what the report says about a change that still waits for its
// turn when the run ends.
func (p *pass) orderNote(a Attempt, why string) string {
	more := ""
	if a.MergeOrder != nil {
		for _, w := range a.MergeOrder.WaitsFor {
			if p.waitsBack(w.Task, a.Task) {
				more = w.Task + " waits for it in turn, so a person has to take one of the edges away"
				break
			}
			if more == "" && slices.ContainsFunc(p.Run.Attempts, func(b model.RunAttempt) bool {
				return b.Task == w.Task && b.State == model.AttemptParked && b.ParkReason != model.ParkWaits
			}) {
				more = "this run left " + w.Task + " to a person"
			}
		}
	}
	return sentences(because("its checks pass, and only the merge is left", why), more, "once nothing holds it, the next run merges it")
}

// waitsBack is whether one task waits for another, also through others.
func (p *pass) waitsBack(from, to string) bool {
	seen, next := map[string]bool{}, []string{from}
	for ; len(next) > 0; next = next[1:] {
		if next[0] == to {
			return true
		}
		if seen[next[0]] {
			continue
		}
		seen[next[0]] = true
		for _, b := range p.open {
			if b.Task == next[0] && b.MergeOrder != nil {
				for _, w := range b.MergeOrder.WaitsFor {
					next = append(next, w.Task)
				}
			}
		}
	}
	return false
}
