package runner_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/runnertest"
)

// The promises of a night in a project with a review gate.
const (
	approvedFirst = "under an enforced review gate nothing merges without the approval of its commit"
	gateKnows     = "the review gate knows why a person has to see a change before anybody else approves it"
	wordsGetThere = "every request for changes in Worklode gets to an agent once, or into the report"
)

// reviewers are those who look at changes in Worklode in some of the random nights,
// with the account of what they asked for. They throw dice of their own, so that a
// night without them stays what it was.
type reviewers struct {
	mode    string
	busy    int // at how many of 100 calls one of them does something
	rnd     *rand.Rand
	asks    []*request
	prompts map[string][]string // of the agents that began, by task
	began   map[int64]bool
}

// request is that somebody wants a change in Worklode.
type request struct {
	a        *account
	by, text string
	head     string // the commit it is about. A thread is about all that come
	thread   bool
	at       time.Time
	over     bool    // taken back
	open     *reason // until then
}

// invite makes it a night with a review gate, or does nothing.
func (n *randomNight) invite() {
	d := rand.New(rand.NewPCG(uint64(n.seed), 3))
	mode := []string{"", "", "", "", "", "enforce", "enforce", "enforce", "enforce", "advisory"}[d.IntN(10)]
	if mode == "" {
		return
	}
	n.reviews = &reviewers{mode: mode, busy: []int{0, 1, 3, 3, 10}[d.IntN(5)], rnd: d, prompts: map[string][]string{}, began: map[int64]bool{}}
	n.server.Gate, n.hub.NeedsReview = mode, d.IntN(2) == 0
	n.server.Began = map[string]time.Time{}
	n.hub.Hears = time.Duration([]int{0, 0, 0, 0, 0, 2, 3, 20}[rand.New(rand.NewPCG(uint64(n.seed), 4)).IntN(8)]) * time.Minute
	if all := number(n.t, "RUNNER_TEST_HEARS", 0); all > 0 {
		n.hub.Hears = time.Duration(all) * time.Minute
	}
	told(n.night)
	n.setup += fmt.Sprintf(", the review gate is %s, GitHub asks for it %t, a reviewer does something at %d of 100 calls, and Worklode hears of a push after %s",
		mode, n.hub.NeedsReview, n.reviews.busy, n.hub.Hears)
	n.prs, _ = n.hub.Look()
	for _, a := range n.tasks {
		if a.before != "" {
			n.server.Began[a.ref] = n.clock.Now().Add(-2 * time.Hour)
			if d.IntN(2) == 0 {
				n.reviewed("the run begins", slices.IndexFunc(n.prs, func(p runnertest.Shown) bool { return p.Branch == a.branch }))
			}
		}
	}
}

// reviewed lets a reviewer do something to the pull request with that index.
func (n *randomNight) reviewed(name string, i int) {
	v := n.reviews
	if i < 0 || !n.prs[i].Open {
		return
	}
	p, a := n.prs[i], n.of(n.prs[i].Branch)
	by := runnertest.Checker
	if v.rnd.IntN(5) == 0 {
		by = "ann"
	}
	if p.Draft && by == runnertest.Checker {
		return // the server asks for no review of a draft
	}
	head := n.hub.Heard(p.Number)
	if head == "" {
		return // nobody can see it yet
	}
	what := []string{"approves", "approves", "approves", "approves", "approves", "wants changes of", "writes a thread on", "adds to the threads on", "closes the threads on", "closes the threads on"}[v.rnd.IntN(10)]
	if strings.HasPrefix(what, "w") && len(v.asks) > 5 {
		return // or the night never ends
	}
	text := fmt.Sprintf("Request %d of %s.", len(v.asks)+1, a.ref)
	r := &request{a: a, by: by, text: text, head: head, at: n.clock.Now().Truncate(time.Second), open: &reason{since: n.call}}
	open := slices.ContainsFunc(v.asks, func(q *request) bool { return q.a == a && q.thread && !q.over })
	switch what {
	case "approves", "wants changes of":
		for _, q := range v.asks { // the newest verdict of each counts
			q.over = q.over || q.a == a && !q.thread && q.by == by
		}
		if what == "approves" {
			n.server.Approve(p.Number, by)
			if by == "ann" {
				for file, text := range n.remote.At(head) {
					a.seen[file+"\n"+text] = true
				}
			}
			break
		}
		v.asks = append(v.asks, r)
		n.server.Ask(p.Number, by, text)
	case "writes a thread on":
		r.thread = true
		v.asks = append(v.asks, r)
		n.server.Discuss(p.Number, by, "a.go", 3, text)
	case "adds to the threads on":
		if !open || len(v.asks) > 5 {
			return
		}
		r.thread = true
		v.asks = append(v.asks, r)
		n.server.Reply(p.Number, by, text)
	default:
		if !open {
			return
		}
		for _, q := range v.asks {
			q.over = q.over || q.a == a && q.thread
		}
		n.server.Resolve(p.Number)
	}
	n.happens("%s %s #%d of %s in Worklode before %s", by, what, p.Number, a.ref, name)
}

// review is asked before every call.
func (n *randomNight) review(name string) {
	if v := n.reviews; v != nil && v.rnd.IntN(100) < v.busy && len(n.prs) > 0 {
		n.reviewed(name, v.rnd.IntN(len(n.prs)))
		n.look()
	}
}

// lookAtGate notes since when the gate would let each change merge, or not.
func (n *randomNight) lookAtGate() {
	if n.reviews == nil || n.reviews.mode != "enforce" {
		return
	}
	for _, at := range n.server.Record().Attempts {
		a := n.of(at.Branch)
		i := slices.IndexFunc(n.prs, func(p runnertest.Shown) bool { return p.Branch == at.Branch })
		if at.EndedAt != nil || i < 0 || !n.prs[i].Open {
			continue
		}
		// GitHub merges only the commit it is asked for, so one that somebody has
		// pushed since, and that Worklode has not heard of, does no harm.
		yes := at.Gate != nil && at.Gate.State == "approved" && at.Gate.HeadSHA == at.HeadSHA
		n.since(&a.unapproved, !yes)
		n.since(&a.approved, yes && at.HeadSHA == n.prs[i].HeadSHA)
	}
}

// attemptOf is the attempt on a branch as the server has it, or nil.
func (n *randomNight) attemptOf(branch string) *model.RunAttempt {
	r := n.server.Record()
	i := slices.IndexFunc(r.Attempts, func(a model.RunAttempt) bool { return a.Branch == branch })
	if i < 0 {
		return nil
	}
	return &r.Attempts[i]
}

// madeReady holds a change that the run makes ready against what the gate was told.
func (n *randomNight) madeReady(m *machine, p runnertest.Shown) {
	if n.reviews == nil || m.frozen {
		return
	}
	a, at := n.of(p.Branch), n.attemptOf(p.Branch)
	switch {
	case a.hers || at == nil:
	case at.NeedsPerson == nil || at.HeadSHA != p.HeadSHA:
		n.breaks(gateKnows, "the run makes #%d of %s ready, and has not said whether a person has to see it", p.Number, a.ref)
	case len(*at.NeedsPerson) == 0 && n.unseenIn(a, p.HeadSHA) != "":
		n.breaks(gateKnows, "the run makes #%d of %s ready, and says that nobody has to see %s", p.Number, a.ref, n.unseenIn(a, p.HeadSHA))
	}
}

// begins holds the prompt of an agent against what was asked for.
func (n *randomNight) begins(spec runner.Spec) {
	v := n.reviews
	if v == nil {
		return
	}
	a, head := n.of(spec.Branch), n.remote.Head(spec.Branch)
	gone := slices.ContainsFunc(n.prs, func(p runnertest.Shown) bool { return p.Branch == spec.Branch && !p.Open })
	if a.everClosed || gone {
		return // nobody asks for changes of what is closed or has merged, as it may have been a moment ago
	}
	for _, q := range v.asks {
		if q.a == a && !q.over && (q.thread || q.head == head) && !q.at.After(spec.Agent.StartedAt) && !a.hers && !strings.Contains(spec.Prompt, q.text) {
			n.breaks(wordsGetThere, "an agent begins (%s) on %s, and is not told: %s", spec.Agent.Purpose, a.ref, q.text)
		}
	}
	if v.began[spec.Agent.ID] {
		return
	}
	if words, only := strings.CutPrefix(spec.Prompt, string(model.AgentRepair)+"; "); only {
		if fresh := slices.ContainsFunc(strings.Split(words, "; "), func(w string) bool {
			return !slices.ContainsFunc(v.prompts[a.ref], func(p string) bool { return strings.Contains(p, w) })
		}); !fresh {
			n.breaks(wordsGetThere, "%s pays for another agent for what one was told already: %q", a.ref, words)
		}
		if v.mode == "advisory" {
			n.breaks(wordsGetThere, "%s pays for an agent for an advisory verdict", a.ref)
		}
	}
	v.began[spec.Agent.ID] = true
	v.prompts[a.ref] = append(v.prompts[a.ref], spec.Prompt)
}

// judgeReview holds one attempt of the finished night against the promises.
func (n *randomNight) judgeReview(at *model.RunAttempt) {
	v, a := n.reviews, n.of(at.Branch)
	i := slices.IndexFunc(n.prs, func(p runnertest.Shown) bool { return p.Branch == at.Branch })
	if v == nil || at.EndedAt == nil || at.State != model.AttemptParked || i < 0 || !n.prs[i].Open || at.PRNumber == 0 || a.hers || a.late || a.everClosed {
		return
	}
	if at.ParkReason == model.ParkOutage && n.trouble == 0 {
		n.breaks(wordsGetThere, "%s is left as an outage in a night without one: %q", a.ref, at.Note)
	}
	if at.NeedsPerson == nil {
		n.breaks(gateKnows, "%s is left (%s), and the gate does not know whether a person has to see it", a.ref, at.ParkReason)
		return
	}
	needs, last := len(*at.NeedsPerson) > 0, model.RunAgent{Outcome: model.AgentDone}
	for _, g := range at.Agents {
		last = g
	}
	unseen := n.unseenIn(a, n.prs[i].HeadSHA)
	switch {
	case !needs && unseen != "":
		n.breaks(gateKnows, "%s is left (%s), and the gate thinks that nobody has to see %s", a.ref, at.ParkReason, unseen)
	case !needs && at.ParkReason != model.ParkWaits && at.ParkReason != model.ParkStopped:
		n.breaks(gateKnows, "%s is left to a person (%s), and the gate thinks that an agent may approve it", a.ref, at.ParkReason)
	case !needs && last.Outcome != model.AgentDone:
		n.breaks(gateKnows, "%s is left (%s) after an agent that was %s, and the gate thinks that an agent may approve it", a.ref, at.ParkReason, last.Outcome)
	case needs && at.ParkReason == model.ParkWaits:
		n.breaks(gateKnows, "%s only waits, and the gate thinks that a person has to see it: %q", a.ref, *at.NeedsPerson)
	}
	if a.approved != nil && !a.approved.known.IsZero() && at.ParkReason == model.ParkWaits && strings.Contains(at.Note, "waits for its review") && at.EndedAt.After(a.approved.known.Add(20*time.Minute)) {
		n.breaks(trueReport, "%s is approved, and is left to wait for that: %q", a.ref, at.Note)
	}
	for _, q := range v.asks {
		if known := q.open.known; q.a != a || known.IsZero() || !known.Before(*at.EndedAt) {
			continue // it came as the run left it, or while nobody could be asked
		}
		if q.over || !q.thread && q.head != n.prs[i].HeadSHA || strings.Contains(at.Note, "still open") || strings.Contains(at.Note, "No commit answers") {
			continue
		}
		if !slices.ContainsFunc(v.prompts[a.ref], func(p string) bool { return strings.Contains(p, q.text) }) && v.mode == "enforce" {
			n.breaks(wordsGetThere, "%s is left (%s), and neither an agent nor the report was told: %s %q", a.ref, at.ParkReason, q.text, at.Note)
		}
	}
}

// mergeAsked holds an order to merge against what the process has read of the gate.
func (n *randomNight) mergeAsked(m *machine, a *account) {
	if n.reviews != nil && a.unapproved != nil && m.run >= a.unapproved.since {
		n.breaks(approvedFirst, "the run asks for the merge of %s, and has read that nobody has approved it", a.ref)
	}
}
