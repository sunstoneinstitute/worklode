package review

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// The values of the project setting review_gate, weakest first.
const (
	GateOff      = "off"
	GateAdvisory = "advisory"
	GateEnforce  = "enforce"
)

// GateModes are the review_gate values, weakest first.
var GateModes = []string{GateOff, GateAdvisory, GateEnforce}

// StricterGate is the stricter of two review_gate values. A value it does not
// know counts as off.
func StricterGate(a, b string) string {
	return GateModes[max(slices.Index(GateModes, a), slices.Index(GateModes, b), 0)]
}

// GateStates are the values of model.ReviewGate.State.
var GateStates = []string{"approved", "rejected", "needs_person", "outdated", "missing"}

// Verdict is one reviewer round of a change, as the gate judges it.
type Verdict struct {
	Actor    string
	Approved bool
	// Person is true when a human cast it in their own session. A verdict that
	// is neither a person's nor a configured reviewer agent's never counts.
	Person bool
	Heads  []model.ReviewHead
	// Judged is false when nobody checked the changed files for what needs a
	// person. An agent's approval counts only when somebody did.
	Judged      bool
	NeedsPerson []string
	// Review holds the round, and At is when it was submitted.
	Review int64
	At     time.Time
}

// Change is what the gate decides on: the open pull requests of one task, or
// one pull request with no task, and the verdicts of its review.
type Change struct {
	Mode  string
	Pulls []model.ReviewHead
	// Verdicts are oldest first.
	Verdicts []Verdict
	// OpenRequests is how many change_request threads are open, and OpenIn the
	// other reviews that hold some of them, sorted.
	OpenRequests int
	OpenIn       []int64
	// Left is why the unattended runs leave the pull requests to a person.
	Left []string
	// OnGitHub is who asks for changes to a run's pull request on GitHub.
	OnGitHub []GitHubRequest
	// Agents are the configured reviewer agents. There is one unless the pull
	// requests are in repositories of several projects, and then all of them
	// must approve.
	Agents []string
}

// GitHubRequest is a person's last review of pull request Number of Repo on GitHub,
// which asks for changes. It stands there until they approve or it is dismissed.
type GitHubRequest struct {
	By     string // a GitHub login
	At     time.Time
	Repo   string
	Number int64
}

// Covers reports whether a verdict on heads still stands: every open pull
// request is at a head it was cast on, into the same base branch. A pull request
// that merged or closed since is not in pulls, and drops out (WL-REQ-1777).
func Covers(heads, pulls []model.ReviewHead) bool {
	if len(heads) == 0 {
		return false
	}
	for _, p := range pulls {
		if p.HeadSHA == "" || p.BaseRef == "" || !slices.Contains(heads, p) {
			return false
		}
	}
	return true
}

// SameHeads reports whether sent names exactly the open pull requests, each at
// its current head and base branch. An unknown head or base branch matches
// nothing.
func SameHeads(sent, pulls []model.ReviewHead) bool {
	return len(sent) == len(pulls) && Covers(sent, pulls)
}

// counts reports whether verdict i counts toward the gate of c now. A person's
// approval from before a person's latest request for changes does not, not even back
// at the commit it was for.
func (c Change) counts(i int) bool {
	v := c.Verdicts[i]
	if !Covers(v.Heads, c.Pulls) {
		return false
	}
	if v.Person {
		return !v.Approved || !slices.ContainsFunc(c.Verdicts[i:], func(r Verdict) bool { return r.Person && !r.Approved })
	}
	return slices.Contains(c.Agents, v.Actor) && (v.Judged || !v.Approved)
}

// Voted reports whether actor has a verdict that counts, as a person or as an
// agent. A person's approval from before a request on GitHub is not enough.
func (c Change) Voted(actor string, person bool) bool {
	for i, v := range c.Verdicts {
		if v.Actor == actor && v.Person == person && c.counts(i) {
			return !person || !v.Approved || len(c.AskedOnGitHub()) == 0
		}
	}
	return false
}

// answers reports whether approval v settles what person r asked for. It must be
// about every pull request r was about that is still open, and come from the same
// person, or from another one after a push to one of them.
func (c Change) answers(v, r Verdict) bool {
	about, moved := 0, false
	for _, was := range r.Heads {
		is := func(h model.ReviewHead) bool { return h.Repo == was.Repo && h.Number == was.Number }
		if !slices.ContainsFunc(c.Pulls, is) {
			continue
		}
		i := slices.IndexFunc(v.Heads, is)
		if i < 0 {
			return false
		}
		about++
		moved = moved || v.Heads[i] != was
	}
	return v.Actor == r.Actor || moved || about == 0
}

// asked returns the people with a request for changes that nobody answered, sorted,
// although the change may have moved on. One person can have several, on different
// pull requests, and each needs its answer. An agent's approval is no answer.
func (c Change) asked() []string {
	var open []Verdict
	for _, v := range c.Verdicts {
		switch {
		case !v.Person:
		case v.Approved:
			open = slices.DeleteFunc(open, func(r Verdict) bool { return c.answers(v, r) })
		default:
			open = append(open, v)
		}
	}
	var who []string
	for _, r := range open {
		who = append(who, r.Actor)
	}
	slices.Sort(who)
	return slices.Compact(who)
}

// AskedOnGitHub returns who still wants changes there, sorted. A push settles none of
// them, and the approval of any person here does when it is later.
func (c Change) AskedOnGitHub() []string {
	var who []string
	for _, r := range c.OnGitHub {
		if !slices.ContainsFunc(c.Verdicts, func(v Verdict) bool {
			return v.Person && v.Approved && v.At.Truncate(time.Second).After(r.At) && // GitHub's times are whole seconds
				slices.ContainsFunc(v.Heads, func(h model.ReviewHead) bool { return h.Repo == r.Repo && h.Number == r.Number })
		}) {
			who = append(who, r.By)
		}
	}
	slices.Sort(who)
	return slices.Compact(who)
}

// latest returns the verdict of each person and each reviewer agent that counts,
// and the people in the order of theirs. earlier reports that others do not count
// any more.
func (c Change) latest() (people, agents map[string]Verdict, order []string, earlier bool) {
	people, agents = map[string]Verdict{}, map[string]Verdict{}
	for i, v := range c.Verdicts {
		switch {
		case !c.counts(i):
			earlier = earlier || v.Person || slices.Contains(c.Agents, v.Actor)
		case v.Person:
			people[v.Actor] = v
			order = slices.DeleteFunc(order, func(a string) bool { return a == v.Actor })
			order = append(order, v.Actor)
		default:
			agents[v.Actor] = v
		}
	}
	return people, agents, order, earlier
}

// Rejections are the verdicts that ask for changes to the commits the pull
// requests are at. Those of an agent do not count beside a person's approval.
func (c Change) Rejections() (out []Verdict) {
	people, agents, order, _ := c.latest()
	for _, a := range order {
		if !people[a].Approved {
			out = append(out, people[a])
		}
	}
	if len(out) < len(order) {
		return out
	}
	for _, a := range c.Agents {
		if v, ok := agents[a]; ok && !v.Approved {
			out = append(out, v)
		}
	}
	return out
}

// Row says which reviewer agent has asked for changes most often in a row, each time
// to other commits than before, and how often. Its approval ends a row, and so does
// whatever a person decides.
func (c Change) Row() (agent string, times int) {
	row, at := map[string]int{}, map[string][]model.ReviewHead{}
	for _, v := range c.Verdicts {
		switch {
		case v.Person:
			clear(row)
		case v.Approved:
			delete(row, v.Actor)
		case row[v.Actor] == 0 || !slices.Equal(at[v.Actor], v.Heads):
			row[v.Actor]++
			at[v.Actor] = v.Heads
		}
	}
	for _, a := range c.Agents {
		if row[a] > times {
			agent, times = a, row[a]
		}
	}
	return agent, times
}

// Gate says whether the change may merge (WL-REQ-1777). It is computed on every
// read and never stored as the truth. In order: a person who asks for changes
// rejects it, an open change_request thread rejects it, a person's approval
// approves it, and then the reviewer agent decides, except that a change that
// needs a person waits for one. A change a person asked to change needs one, also
// after a push. What people ask for on GitHub rejects nothing: it needs a person who
// approves after it.
func (c Change) Gate() model.ReviewGate {
	g := model.ReviewGate{Mode: StricterGate(c.Mode, GateOff)}
	if len(c.Pulls) == 0 {
		g.State, g.Summary = "missing", "No open pull request"
		return g
	}
	people, agents, order, earlier := c.latest()
	// Whatever the state, so that a reader knows a person must approve before the
	// agent's own requests are settled.
	var why []string
	for _, a := range c.Agents {
		why = append(why, agents[a].NeedsPerson...)
	}
	for _, r := range append(why, c.Left...) {
		if !slices.Contains(g.NeedsPerson, r) {
			g.NeedsPerson = append(g.NeedsPerson, r)
		}
	}
	asked := c.asked()
	for _, a := range asked {
		if p, ok := people[a]; !ok || p.Approved {
			g.NeedsPerson = append(g.NeedsPerson, a+" asked for changes earlier")
		}
	}
	onGitHub := c.AskedOnGitHub()
	for _, a := range onGitHub {
		g.NeedsPerson = append(g.NeedsPerson, a+" asked for changes on GitHub")
	}
	var approver string
	for _, a := range order {
		if !people[a].Approved {
			g.State, g.Summary = "rejected", a+" asks for changes"
			return g
		}
		approver = a
	}
	if c.OpenRequests > 0 {
		g.State, g.Summary = "rejected", "1 change request is open"
		if c.OpenRequests > 1 {
			g.Summary = fmt.Sprintf("%d change requests are open", c.OpenRequests)
		}
		for i, id := range c.OpenIn {
			g.Summary += fmt.Sprintf("%s review %d", []string{", see", " and"}[min(i, 1)], id)
		}
		return g
	}
	if approver != "" && len(asked) > 0 { // on one of the pull requests, at the commit it is still at
		g.State, g.Summary = "needs_person", "Approved by "+approver+", but not by "+strings.Join(asked, ", ")+", who asked for changes"
		return g
	}
	if approver != "" && len(onGitHub) > 0 {
		g.State, g.Summary = "needs_person", "Approved by "+approver+" before "+strings.Join(onGitHub, ", ")+" asked for changes on GitHub"
		return g
	}
	if approver != "" {
		g.State, g.Summary = "approved", "Approved by "+approver
		return g
	}
	var waiting []string
	for _, a := range c.Agents {
		v, ok := agents[a]
		if !ok {
			waiting = append(waiting, a)
			continue
		}
		if !v.Approved {
			g.State, g.Summary = "rejected", a+" asks for changes"
			return g
		}
	}
	switch names := strings.Join(c.Agents, ", "); {
	case len(c.Agents) > 0 && len(waiting) == 0 && len(g.NeedsPerson) == 0:
		g.State, g.Summary = "approved", "Approved by "+names
	case len(c.Agents) > 0 && len(waiting) == 0:
		g.State = "needs_person"
		g.Summary = "Approved by " + names + ". A person must approve too: " + strings.Join(g.NeedsPerson, ", ")
	case earlier:
		g.State, g.Summary = "outdated", "Changed since its last review"
	case len(waiting) > 0:
		g.State, g.Summary = "missing", "Waits for a review by "+strings.Join(waiting, ", ")
	default:
		g.State, g.Summary = "missing", "Waits for a review by a person"
	}
	return g
}

// Status is the commit status a pull request of a change should show, in a
// repository whose project asks for mode. Under advisory it blocks nothing and
// only says what the gate says.
func Status(mode string, g model.ReviewGate, draft bool) (state, description string) {
	switch {
	case mode != GateEnforce:
		return "success", "Advisory: " + g.Summary
	case g.State == "rejected":
		return "failure", g.Summary
	case draft:
		return "pending", "Draft. " + g.Summary
	case g.State == "approved":
		return "success", g.Summary
	}
	return "pending", g.Summary
}

// WorseStatus reports whether status state a holds a merge more than b does.
func WorseStatus(a, b string) bool {
	order := []string{"success", "pending", "failure"}
	return slices.Index(order, a) > slices.Index(order, b)
}

// maxStatusDescription is how many characters GitHub takes in the description
// of a commit status.
const maxStatusDescription = 140

// StatusDescription fits s in the description of a GitHub commit status.
func StatusDescription(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= maxStatusDescription {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:maxStatusDescription-1])) + "…"
}
