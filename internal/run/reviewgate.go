package run

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	gate "github.com/sunstoneinstitute/worklode/internal/review"
)

// Worklode's review gate (WL-REQ-1777) says whether a reviewer has approved the
// commit a pull request is at. Where a project enforces it, a run merges only what
// is approved, beside its own rules. The verdict is no check: nothing about it is
// an outage, and only what somebody asks for is worth an agent. Without a gate, and
// where it is advisory, a run does as if there were none.

// reviewLimit is how long a change goes on waiting for its reviewer when nothing
// else is under way in the run. Worklode merges it once it is approved, so nothing
// is lost with the end of the run.
const reviewLimit = orderLimit

func enforced(a model.RunAttempt) bool { return a.Gate != nil && a.Gate.Mode == gate.GateEnforce }

// atHead is whether what the gate says is about the attempt's own commit. The
// server hears of a push from GitHub, and later than the runner.
func atHead(a model.RunAttempt) bool { return a.HeadSHA != "" && a.Gate.HeadSHA == a.HeadSHA }

// GateHolds reports whether the review gate keeps an attempt from its merge. The
// server refuses the state merging then.
func GateHolds(a model.RunAttempt) bool {
	return enforced(a) && (a.Gate.State != "approved" || !atHead(a))
}

// reviewed says what a change whose checks passed still waits for from the review
// gate, or nothing.
func (p *pass) reviewed(a Attempt, pr *PullRequest) string {
	switch {
	case !GateHolds(a.RunAttempt):
	case atHead(a.RunAttempt):
		return because("it waits for its review", a.Gate.Summary)
	default:
		return "Worklode has not seen its newest commit yet, and then somebody has to approve it"
	}
	if s := pr.ReviewStatus; s != "" && s != "success" {
		return "the status worklode/review is " + s + " on GitHub, which merges nothing without it"
	}
	return ""
}

// objects says why the review gate takes a change out of the merge queue, or
// nothing. Somebody who asks for changes does, whoever queued it. One that is only
// not approved any more leaves when the run ordered its merge: a person may queue
// what nobody has approved.
func (p *pass) objects(a Attempt) string {
	switch {
	case !GateHolds(a.RunAttempt) || !atHead(a.RunAttempt):
	case a.Gate.State == "rejected":
		return because("changes are asked for in Worklode", a.Gate.Summary)
	case a.State == model.AttemptMerging:
		return because("it is not approved any more", a.Gate.Summary)
	}
	return ""
}

// needsPerson says why the gate leaves a change to a person, or nothing. Until the
// run has said that its own rules let the change merge, that alone can be why.
func (p *pass) needsPerson(a Attempt) string {
	if !enforced(a.RunAttempt) || a.Gate.State != "needs_person" || !atHead(a.RunAttempt) || a.NeedsPerson == nil {
		return ""
	}
	return because("a person has to approve it", cmp.Or(strings.Join(a.Gate.NeedsPerson, ", "), a.Gate.Summary))
}

// holds says what keeps a change from its merge that nobody looks at once the run has
// left it, or nothing. Worklode merges what is approved after the run, and knows
// neither how a deploy to dev went nor whose review GitHub still waits for. It hears
// of changes that people ask for there, later than the runner. The order of deploys it
// knows.
func (p *pass) holds(a Attempt) (why string) {
	defer func() {
		if recover() != nil { // guarded has parked it for that
			why = "the runner's own rules failed on it"
		}
	}()
	d, pr := p.deploys[a.Repo], a.PR
	switch {
	case isMerged(a) || a.PRNumber == 0 && pr == nil:
	case d != nil:
		return cmp.Or(p.held(a), d.String()+", so changes go one at a time, and the run does not see to that any more")
	case p.Down[ServiceGitHub] || pr == nil:
		return "GitHub could not be asked about it at the end"
	case pr.ReviewOpen:
		return reviewOpen
	case broughtBack(a) && pr.Asked == nil:
		return "it is not known whether somebody has asked for a change on GitHub since an earlier run finished it"
	}
	return ""
}

// AnsweredAt is when the newest agent on the attempt's task began, of any run. It
// was given every request there was, so a request is answered unless it is later.
// The server leaves out an agent of an earlier run that was cut short. So
// Earlier.AnsweredAt, which knows nothing of that, does not count.
func AnsweredAt(a model.RunAttempt) (at time.Time) {
	if a.Gate != nil && a.Gate.AnsweredAt != nil {
		at = *a.Gate.AnsweredAt
	}
	for _, g := range a.Agents {
		if g.StartedAt.After(at) {
			at = g.StartedAt
		}
	}
	return at
}

// NewRequest is the last of the requests for changes that the gate names and no
// agent was given, or nil.
func NewRequest(g *model.RunGate, answered time.Time) (last *model.GateRequest) {
	if g == nil || g.State != "rejected" {
		return nil
	}
	for i := range g.Asked {
		if q := &g.Asked[i]; q.At.After(answered) && (last == nil || q.At.After(last.At)) {
			last = q
		}
	}
	return last
}

// answer has an agent do what somebody asks for in Worklode, once for each
// request. It does nothing for a change that goes to a person in any case.
func (p *pass) answer(a Attempt, pr *PullRequest) []Action {
	if !enforced(a.RunAttempt) || !atHead(a.RunAttempt) || a.Change.Review != "" || pr.ReviewOpen || broughtBack(a) && pr.Asked == nil {
		return nil
	}
	q := NewRequest(a.Gate, AnsweredAt(a.RunAttempt))
	if q == nil {
		return nil
	}
	why := q.By + " asks for changes in Worklode"
	if n := repairs(a); n >= p.Run.Limits.MaxRepairs {
		return park(a, model.ParkReview, because(why, fmt.Sprintf("the run has no repair left for it after %d repairs", n)))
	}
	return p.relaunch(a, model.AgentRepair, why, nil)
}

// reviewedInVain is whether a change has waited for its reviewer for long enough
// while the run did nothing else.
func (p *pass) reviewedInVain(a Attempt) bool {
	return p.since(hubNeeds, p.changedAt(), a.UpdatedAt, a.PR.UpdatedAt) >= reviewLimit
}

// reviewNote is what the report says about a change that still waits for its
// review when the run ends.
func reviewNote(why string) string {
	return sentences(because("its checks pass, and only the merge is left", why), "once it is approved, Worklode or the next run merges it")
}
