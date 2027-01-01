package sim

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"time"
)

// People act on a pull request between two calls of the runner, and not only
// between two of its passes: just before it asks GitHub what they said, between
// that and its push, or right after the push. A call after that may fail, or
// the runner dies in it. All of this is for practice nights.

const (
	// MergesNow is a person who merges a task's pull request at once, whatever
	// its checks say. Right after a push GitHub merges what it showed before.
	MergesNow = "person_merges_now"
	// PersonAsks is a person who may write and requests changes. Its other causes are
	// that they approve later, that somebody dismisses the request, and that the person
	// may only read.
	PersonAsks = "person_asks"
	// BaseChanged is a person who points the pull request at another branch.
	BaseChanged = "base_changed"
	// PersonDrafts is a person who makes a pull request a draft that the run has
	// made ready: it shall not merge yet. PersonReadies makes a draft ready and
	// says no more.
	PersonDrafts  = "person_drafts"
	PersonReadies = "person_readies"
	// PersonRedrafts is a person who makes a draft of the run ready and a draft
	// again, between two looks of the runner. It is theirs then.
	PersonRedrafts = "person_redrafts"
	// PersonOpens is a person who opens a pull request on the run's branch, after
	// the run could not. Its cause is opensDraft, unless it says opensReady.
	PersonOpens = "person_opens"
	// EventsLate has GitHub list events so many minutes late: who made a pull
	// request a draft, and whether the merge queue has it.
	EventsLate = "events_late"
	// OneLogin gives the runner the token of a person, so that GitHub shows the
	// same login for what either of them does.
	OneLogin = "one_login"
	// OtherApp has another App make the drafts of this night, make them ready, and
	// open pull requests, where a person would. It is somebody else all the same.
	OtherApp = "other_app"
)

// The moments of Params.During, and the calls of Params.Then.
const (
	duringAsk  = "ask"  // before the runner asks what people said
	duringPush = "push" // after it, and before the push
	duringOpen = "open" // after the push
	// duringOrder is before GitHub takes the run's order to merge, which the server
	// has let through. It is for reviewers (gate.go).
	duringOrder = "order"

	thenPush   = "push"   // the push itself
	thenOpen   = "open"   // finding or opening the pull request
	thenServer = "server" // the next change of the attempt on the server
	thenLook   = "look"   // the next question what people said
)

const otherBase = "release"

const otherTool = "other-tool[bot]"

const opensDraft, opensReady = "draft", "ready"

// The causes of PersonAsks.
const (
	asksNow       = "asks"
	asksNoMore    = "approves"
	asksDismissed = "dismissed"
	asksAsReader  = "reader"
)

// madeReady is the moment when the run has made a task's pull request ready.
// The contract does not have it, and taskEvents leaves it out, so that a seed's
// night stays what it was.
const madeReady = "made_ready"

// trap is something a person does at the runner's next call of a kind.
type trap struct {
	t      *taskTruth
	during string
	do     func(pr *PullRequest)
	breaks *breakage
}

// breakage is a call that loses its answer, or the runner with it.
type breakage struct {
	call string
	down *time.Duration // the runner dies, and is away for so long
}

func checkMoment(p Params) error {
	if d := value(p.During, duringAsk); !slices.Contains([]string{duringAsk, duringPush, duringOpen, duringOrder}, d) {
		return unreadable("bad value", "during %q", d)
	}
	if c := value(p.Then, thenPush); !slices.Contains([]string{thenPush, thenOpen, thenServer, thenLook}, c) {
		return unreadable("bad value", "then %q", c)
	}
	if d := value(p.During, ""); p.Then != nil && d != duringPush && d != duringOpen {
		return unreadable("bad fault", "then %q goes with during %q or %q only", *p.Then, duringPush, duringOpen)
	}
	return nil
}

// peopled is whether people overrule the runner in this night.
func (s *Scenario) peopled() bool {
	return slices.ContainsFunc(s.Faults, func(f Fault) bool {
		return slices.Contains([]string{MergesNow, PersonAsks, BaseChanged, PersonDrafts, PersonReadies, PersonRedrafts, PersonOpens}, f.Kind) || f.Params.During != nil
	})
}

// open is the task's open pull request, or nil.
func (h *Hub) openOf(t *taskTruth) *PullRequest {
	for _, pr := range slices.Backward(h.prs) {
		if pr.task == t && pr.state == "open" {
			return pr
		}
	}
	return nil
}

// somebody is who makes drafts, or makes them ready, when the run does not.
func (h *Hub) somebody() string {
	if h.otherApp {
		return otherTool
	}
	return aPerson
}

// opensFirst is whether the run fails to open a pull request now. A person opens
// one right after that. It is theirs, unless GitHub shows the login of the run.
func (h *Hub) opensFirst(branch string) bool {
	t := h.taskOf(branch)
	if t == nil || t.opens == "" || h.openOf(t) != nil {
		return false
	}
	how := t.opens
	t.opens = ""
	h.w.logf("the run cannot open a pull request for %s", t.ID)
	who := aWriter
	if h.otherApp {
		who = otherTool
	}
	h.w.after(minutes(0.1), func() {
		h.w.logf("%s opens one (%s)", who, how)
		pr, err := h.openPR(branch, "Let me look at this first", "", how == opensDraft)
		if err != nil {
			h.w.logf("that fails: %v", err)
			return
		}
		if !h.oneLogin || h.otherApp {
			pr.opener = who
		}
	})
	return true
}

// opened is the pull request of the branch that a person has opened, or nil.
func (h *Hub) opened(branch string) *PullRequest {
	for _, pr := range slices.Backward(h.prs) {
		if pr.branch == branch && pr.opener != "" {
			return pr
		}
	}
	return nil
}

// acts has a person do something to a task's pull request, now or at the
// moment that the fault names.
func (h *Hub) acts(t *taskTruth, p Params, do func(pr *PullRequest)) bool {
	pr := h.openOf(t)
	if pr == nil {
		return false
	}
	if p.During == nil {
		do(pr)
		return true
	}
	tr := &trap{t: t, during: *p.During, do: do}
	if p.Then != nil {
		tr.breaks = &breakage{call: *p.Then}
		if p.DownMin != nil {
			tr.breaks.down = new(minutes(*p.DownMin))
		}
	}
	h.traps = append(h.traps, tr)
	return true
}

// spring does what people do at this moment of a task's publish.
func (h *Hub) spring(t *taskTruth, during string) {
	i := slices.IndexFunc(h.traps, func(tr *trap) bool { return tr.t == t && tr.during == during })
	if i < 0 {
		return
	}
	tr := h.traps[i]
	h.traps = slices.Delete(h.traps, i, i+1)
	if pr := h.openOf(t); pr != nil {
		h.w.logf("just then (%s):", during)
		tr.do(pr)
		h.breaks = tr.breaks
	}
}

// breaksAt is whether this call loses its answer now. The runner may die in it.
func (h *Hub) breaksAt(call string) bool {
	b := h.breaks
	if b == nil || b.call != call {
		return false
	}
	h.breaks = nil
	if b.down != nil {
		h.w.ctl.kill(*b.down, false)
		return false
	}
	h.w.logf("the answer to a call is lost (%s)", call)
	return true
}

// mergeNow is a person merging a pull request over its checks.
func (h *Hub) mergeNow(pr *PullRequest, head string) {
	if pushed := pr.head; head != pushed {
		h.w.logf("GitHub still has %.8s, and not %.8s", head, pushed)
		pr.head, pr.stale = head, true
	}
	sha, ok := h.mergeOnMain(pr)
	if !ok {
		h.w.logf("a person cannot merge pull request %d", pr.number)
		return
	}
	h.approve(pr)
	h.setDraft(pr, false, aPerson)
	pr.orderedBy = overChecks
	h.w.logf("a person merges pull request %d at %.8s", pr.number, pr.head)
	h.land(pr, &suite{sha: sha})
}

// rebaseTo points a pull request at another branch. That takes it out of the
// queue and ends an order to merge it.
func (h *Hub) baseTo(pr *PullRequest, base string) {
	if slices.Contains(h.queue, pr) {
		h.leaveQueue(pr, "its base was changed")
	}
	pr.base, pr.armed, pr.updated = base, false, h.w.now
	h.tellArmed(pr)
	h.w.logf("a person points pull request %d at %s", pr.number, base)
	h.webhookPR(pr, "edited")
}

// askedAgainst is since when somebody who may write wants a change.
func (pr *PullRequest) askedAgainst() (at time.Time, asked bool) {
	for by, s := range pr.lastWords() {
		if mayWrite[by] && s.state == saidChanges && (!asked || s.at.Before(at)) {
			at, asked = s.at, true
		}
	}
	return at, asked
}

// couldSee is whether a runner has had two minutes to see on GitHub what
// happened at that moment, and to act on it. One that has left by itself since
// then had them too: it was not obliged to leave.
func (w *World) couldSee(at time.Time) bool {
	if w.leftAt.After(at) {
		return true
	}
	if w.awake == nil || w.awake().IsZero() || w.down("github") || w.down("worklode") {
		return false
	}
	for _, t := range []time.Time{w.awake(), w.netLoss["github"], w.netLoss["worklode"], w.netLoss["all"]} {
		if t.After(at) {
			at = t
		}
	}
	return w.now.Sub(at) >= 2*time.Minute
}

// restNamed is what a report owes about a change that a person merged as it
// was: what agents wrote and main does not have is in a place it names.
func (w *World) restNamed(t *taskTruth, report Report) string {
	there := map[string]bool{}
	maps.Copy(there, w.hub.linesOf(w.hub.bare, "refs/heads/"+mainBranch))
	for branch := range w.hub.heads {
		if strings.Contains(report.Notes[t.ID], branch) {
			maps.Copy(there, w.hub.linesOf(w.hub.bare, "refs/heads/"+branch))
		}
	}
	for place, id := range report.Places {
		if id == t.ID {
			maps.Copy(there, w.hub.linesAt(place))
		}
	}
	for _, a := range w.agents {
		if a.task != t {
			continue
		}
		for _, line := range a.wrote {
			if !there[line] {
				return "a person merged it, and the report does not say where the rest of the work is"
			}
		}
	}
	return ""
}

// People is a night of Held in which people act on every pull request while
// the runner is at it, or while it is away.
func People(seed int64) *Scenario {
	g, s := &generator{rand.New(rand.NewPCG(uint64(seed), 0x9e09))}, Held(seed)
	late := &generator{rand.New(rand.NewPCG(uint64(seed), 0x9e0a))} // so that the rest of a night stays as it was
	s.ID, s.Source = fmt.Sprintf("people-%d", seed), "random, around what people do meanwhile"
	s.Faults = slices.DeleteFunc(s.Faults, func(f Fault) bool { return f.Kind == PersonMerges || f.Kind == PRClosed })
	for i := range s.Tasks {
		t := &s.Tasks[i]
		if g.chance(0.7) {
			t.Work.Defects = max(t.Work.Defects, 1)
			if g.chance(0.7) {
				t.Work.Repair.Touches = []string{pick(g, heldFiles)}
			}
		}
		on := func(event string, nth int, delay float64) When {
			return When{Task: t.ID, Event: event, Nth: nth, DelayMin: delay}
		}
		add := func(kind string, when When, p Params) {
			s.Faults = append(s.Faults, Fault{Kind: kind, Task: t.ID, When: when, Params: p})
		}
		// The pushes after the first come after a red check or a repair.
		push := func() When {
			return pick(g, []When{on("checks_red", 1, 0), on("checks_red", 2, 0), on("started", 2, 0), on("pr_opened", 1, float64(g.between(0, 5)))})
		}
		switch g.between(0, 6) {
		case 0, 1:
			p := Params{During: new(duringPush), Then: new(pick(g, []string{thenPush, thenOpen, thenServer, thenLook}))}
			g.chance(0.7) // which keeps the rest of a night as it was
			if g.chance(0.4) {
				p.DownMin = new(float64(pick(g, []int{0, 1, 5, 20})))
			}
			if late.chance(0.35) {
				p.During = new(duringOpen)
			}
			add(PersonMerges, push(), p)
		case 2:
			add(PRClosed, push(), Params{During: new(pick(g, []string{duringAsk, duringPush, duringOpen}))})
		case 3:
			add(MergesNow, push(), Params{During: new(pick(g, []string{duringAsk, duringPush, duringOpen, duringOpen}))})
		case 4:
			down := float64(g.between(10, 45))
			s.Faults = append(s.Faults, Fault{Kind: KillController, When: on("pr_opened", 1, 0), Params: Params{DownMin: &down, AgentsToo: new(g.chance(0.3))}})
			add(pick(g, []string{PRClosed, MergesNow}), on("pr_opened", 1, float64(g.between(1, int(down)-1))), Params{})
		case 5:
			add(PersonAsks, on(pick(g, []string{"queued", "queued", "checks_started", "checks_green"}), 1, float64(g.between(0, int(s.CI.Minutes)))), Params{})
		case 6:
			add(BaseChanged, on(pick(g, []string{"pr_opened", "checks_started", "checks_green"}), 1, float64(g.between(0, 3))), Params{})
		}
	}
	if err := s.check(); err != nil {
		panic(fmt.Sprintf("simulator: the generator made a bad scenario: %v", err))
	}
	return s
}

// Drafts is a night of Held in which most changes may merge by themselves, and
// people make pull requests drafts that the run has made ready, or that it works
// on. In some of them GitHub lists events late, by seconds and now and then by
// minutes, or shows one login for the run and a person. In some it is another App
// that does it.
func Drafts(seed int64) *Scenario {
	g, s := &generator{rand.New(rand.NewPCG(uint64(seed), 0xd4af))}, Held(seed)
	s.ID, s.Source = fmt.Sprintf("drafts-%d", seed), "random, around drafts"
	s.Faults = slices.DeleteFunc(s.Faults, func(f Fault) bool {
		return f.Kind == PersonMerges || f.Kind == PRClosed || f.Kind == KillController || g.chance(0.5)
	})
	share := &generator{rand.New(rand.NewPCG(uint64(seed), 0x1a7e))}
	at := func(kind string, p Params) {
		s.Faults = append(s.Faults, Fault{Kind: kind, When: When{Minute: new(0.0)}, Params: p})
	}
	if late := float64(share.between(1, 10)) / 60; share.chance(0.4) {
		if share.chance(0.2) {
			late = pick(share, []float64{1, 3, 5})
		}
		at(EventsLate, Params{Minutes: &late})
	}
	if share.chance(0.4) {
		at(OneLogin, Params{})
	}
	for i := range s.Tasks {
		t := &s.Tasks[i]
		if g.chance(0.8) {
			t.Touches, t.Work.Repair.Touches = []string{fmt.Sprintf("internal/part%d/part%d.go", i+1, i+1)}, nil
		}
		var faults []Fault
		add := func(kind, event string, nth int, delay float64, p Params) {
			f := Fault{Kind: kind, When: When{Task: t.ID, Event: event, Nth: nth, DelayMin: delay}, Params: p}
			if faultKinds[kind].needsTask {
				f.Task = t.ID
			}
			faults = append(faults, f)
		}
		ci := int(s.CI.Minutes)
		switch g.between(0, 6) {
		case 0: // before it is queued
			add(PersonDrafts, madeReady, 1, 0.1, Params{})
		case 1: // in the queue
			add(PersonDrafts, "queued", 1, float64(g.between(0, ci-1)), Params{})
		case 2: // the queue has just thrown it out
			add(QueueReject, "queued", 1, 0, Params{Cause: new(pick(g, []string{"conflict", "checks"}))})
			add(PersonDrafts, "queued", 1, 0.1, Params{})
		case 3, 4: // the runner has died, before or after it asked for the merge
			event, down := pick(g, []string{madeReady, madeReady, "queued"}), g.between(3, 30)
			add(KillController, event, 1, 0.1, Params{DownMin: new(float64(down)), AgentsToo: new(g.chance(0.3))})
			add(PersonDrafts, event, 1, float64(g.between(1, down-1)), Params{})
		case 5: // the runner has died, and the queue throws it out
			add(QueueReject, "queued", 1, 1, Params{Cause: new(pick(g, []string{"conflict", "checks"}))})
			add(KillController, "queued", 1, 0.1, Params{DownMin: new(float64(g.between(5, 30))), AgentsToo: new(false)})
			add(PersonDrafts, "queued", 1, 2, Params{})
		default: // ready, which nobody has asked for
			add(PersonReadies, "pr_opened", 1, float64(g.between(0, 5)), Params{})
			add(PersonReadies, "started", 2, 0, Params{During: new(pick(g, []string{duringAsk, duringPush, duringOpen}))})
		}
		if share.chance(0.35) { // one that the run has never made ready, instead
			switch faults = nil; share.between(0, 3) {
			case 0:
				add(PersonOpens, "started", 1, 0, Params{Cause: new([]string{opensDraft, opensReady}[(seed+int64(i))%2])})
			case 1:
				t.Work.Defects = max(t.Work.Defects, 1)
				add(PersonRedrafts, "started", 2, 0, Params{During: new(pick(share, []string{duringAsk, duringPush, duringOpen}))})
			default:
				add(PersonRedrafts, pick(share, []string{"pr_opened", "checks_started", "checks_green"}), 1, pick(share, []float64{0, 0.1, 1}), Params{})
			}
		}
		s.Faults = append(s.Faults, faults...)
	}
	if apps := (&generator{rand.New(rand.NewPCG(uint64(seed), 0xa99))}); apps.chance(0.2) {
		at(OtherApp, Params{})
	}
	if err := s.check(); err != nil {
		panic(fmt.Sprintf("simulator: the generator made a bad scenario: %v", err))
	}
	return s
}
