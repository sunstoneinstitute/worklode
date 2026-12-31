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
	// PersonAsks is a person who may write and requests changes.
	PersonAsks = "person_asks"
	// BaseChanged is a person who points the pull request at another branch.
	BaseChanged = "base_changed"
	// PersonDrafts is a person who makes a pull request a draft that the run has
	// made ready: it shall not merge yet. PersonReadies makes a draft ready and
	// says no more.
	PersonDrafts  = "person_drafts"
	PersonReadies = "person_readies"
)

// The moments of Params.During, and the calls of Params.Then.
const (
	duringAsk  = "ask"  // before the runner asks what people said
	duringPush = "push" // after it, and before the push
	duringOpen = "open" // after the push

	thenPush   = "push"   // the push itself
	thenOpen   = "open"   // finding or opening the pull request
	thenServer = "server" // the next change of the attempt on the server
	thenLook   = "look"   // the next question what people said
)

const otherBase = "release"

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
	if d := value(p.During, duringAsk); !slices.Contains([]string{duringAsk, duringPush, duringOpen}, d) {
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
		return slices.Contains([]string{MergesNow, PersonAsks, BaseChanged, PersonDrafts, PersonReadies}, f.Kind) || f.Params.During != nil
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

// Drafts is a night of People in which they also make pull requests drafts that
// the run has made ready, and drafts ready. People stays as it was.
func Drafts(seed int64) *Scenario {
	g, s := &generator{rand.New(rand.NewPCG(uint64(seed), 0xd4af))}, People(seed)
	s.ID, s.Source = fmt.Sprintf("drafts-%d", seed), "random, around drafts"
	for i := range s.Tasks {
		id := s.Tasks[i].ID
		add := func(kind, event string, nth int, delay float64, during *string) {
			s.Faults = append(s.Faults, Fault{Kind: kind, Task: id, When: When{Task: id, Event: event, Nth: nth, DelayMin: delay}, Params: Params{During: during}})
		}
		if g.chance(0.6) {
			switch g.between(0, 5) {
			case 4, 5: // while the runner is dead, which has made it ready, and queued it or not
				event, delay, down := "queued", 0.5, g.between(3, 30)
				if g.chance(0.6) {
					event, delay = "checks_green", 0.1
				}
				kill := Params{DownMin: new(float64(down)), AgentsToo: new(g.chance(0.3))}
				s.Faults = append(s.Faults, Fault{Kind: KillController, When: When{Task: id, Event: event, Nth: 1, DelayMin: delay}, Params: kill})
				add(PersonDrafts, event, 1, float64(g.between(1, down-1)), nil)
			case 0: // ready, and not queued yet
				add(PersonDrafts, "checks_green", g.between(1, 2), 0.1, nil)
			case 1:
				add(PersonDrafts, "queued", 1, float64(g.between(0, int(s.CI.Minutes))), nil)
			default: // and the queue throws it out just before
				s.Faults = append(s.Faults, Fault{Kind: QueueReject, Task: id, When: When{Task: id, Event: "queued", Nth: 1}, Params: Params{Cause: new(pick(g, []string{"conflict", "checks"}))}})
				add(PersonDrafts, "queued", 1, 0.1, nil)
			}
		}
		if g.chance(0.4) {
			switch g.between(0, 2) {
			case 0:
				add(PersonReadies, "pr_opened", 1, float64(g.between(0, 5)), nil)
			default:
				add(PersonReadies, "started", 2, 0, new(pick(g, []string{duringAsk, duringPush, duringOpen})))
			}
		}
	}
	if err := s.check(); err != nil {
		panic(fmt.Sprintf("simulator: the generator made a bad scenario: %v", err))
	}
	return s
}
