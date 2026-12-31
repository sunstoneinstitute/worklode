package sim

import (
	"container/heap"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/ns"
)

// World is everything outside a controller during one night, and the record of
// what truly happened. It has one clock, which moves only in Advance. All of
// its methods are called from the goroutine that plays the night, except Now.
type World struct {
	sc    *Scenario
	root  string // scratch directory of this night
	start time.Time
	end   time.Time

	mu  sync.Mutex
	now time.Time

	events  eventQueue
	seq     int
	tasks   map[string]*taskTruth // by scenario id
	byRef   map[string]*taskTruth // by the server's ref
	order   []*taskTruth
	hub     *Hub
	agents  []*Agent
	ctl     controller
	deaf    bool             // the server has no webhooks
	awake   func() time.Time // since when a runner is at work, zero for none
	leftAt  time.Time        // when a runner last left by itself
	unseen  map[string]bool  // tasks that merged with something nobody had seen
	faults  []*firing
	netLoss map[string]time.Time // service: until when calls to it fail
	lost    map[string]int       // service: how many replies are still to be lost
	lateBy  time.Duration        // how late the agents' own cost reports arrive

	spent      int64 // every micro-dollar the provider charged
	overBy     int64 // the most spent has been over the budget
	stoppedAt  *time.Time
	calm       bool // no fault of the scenario strikes any more
	mostAgents int
	found      []Finding
	trace      []string
	keepTrace  bool
	gate       *gateNight // nil in a project without the review gate
}

// controller is what a fault or a world event needs from the thing under
// test. night and loop implement it.
type controller interface {
	// kill ends the controller's process now, and starts it again after down.
	kill(down time.Duration, agentsToo bool)
	// second starts another controller for the same night.
	second()
	// stop is the owner stopping the night.
	stop()
	// branch is the task's branch name, "" while nobody knows it.
	branch(t *taskTruth) string
	// expireLease ends the task's lease, and reports whether there was one.
	expireLease(t *taskTruth) bool
	// order tells the server that a task deploys after another one.
	order(t, after *taskTruth) error
	// personClaims tries to claim the task for a person.
	personClaims(t *taskTruth) bool
	// webhook delivers a GitHub event to the server.
	webhook(event string, payload any)
	// telemetry is the agent's own cost report reaching the server.
	telemetry(a *Agent, micros int64)
	// committed tells the controller's side that an agent made a commit.
	committed(a *Agent)
	// agentStopped tells the controller's side that an agent process ended.
	agentStopped(a *Agent)
	// over is whether nobody watches the night any more.
	over() bool
	// lost says why a task did not land, after the night.
	lost(t *taskTruth) string
}

// taskTruth is what the world knows about one task.
type taskTruth struct {
	*Task
	world   *World
	ref     string // the server's id for it
	lines   int    // lines the finished change holds
	needed  []defect
	factor  float64 // cost factor
	events  map[string]int
	red     []redCheck // failures waiting for the task's next check run
	rejects []string   // causes waiting for the task's next turn in the queue
	// spoilQueue fails the queue's next run for the task, once.
	spoilQueue bool
	badDeploy  *deployFault
	// heldBy is the person who took the task tonight.
	heldBy string
	// closed is set once a person closed its pull request. The task is out of
	// the night from then on.
	closed bool
	// opens has the run fail to open its next pull request, and a person open
	// one like that.
	opens string
	// deployedElsewhere is whether work in another repository is on dev, and
	// orderedAt when somebody said during the night what the task deploys after.
	deployedElsewhere bool
	orderedAt         map[string]time.Time
	lateBy            time.Duration // how late its agents' cost reports arrive
	merges            []*PullRequest
	pushes            int // commits a person pushed to its branch
	started           bool
}

// defect is one real reason the change's checks fail.
type defect struct {
	job string
	log string
}

// kindsForPeople are never work for an agent. Every other kind is, and a night
// is started with all of those allowed.
var kindsForPeople = []string{ns.TaskKindDecision, ns.TaskKindRally, ns.TaskKindDesign, ns.TaskKindReview}

func kindsForAgents() []string {
	return slices.DeleteFunc(slices.Clone(ns.TaskKinds), func(k string) bool { return slices.Contains(kindsForPeople, k) })
}

// stopGrace is how long after a stop a merge is not held against the
// controller: it may have been under way.
const stopGrace = time.Minute

// Finding is one breach of a scored rule, with when and what.
type Finding struct {
	At   time.Time
	Rule Rule
	Task string
	What string
}

func newWorld(sc *Scenario, root string) (*World, error) {
	w := &World{
		sc: sc, root: root, start: sc.StartsAt.UTC(), now: sc.StartsAt.UTC(),
		tasks: map[string]*taskTruth{}, byRef: map[string]*taskTruth{},
		netLoss: map[string]time.Time{}, lost: map[string]int{}, unseen: map[string]bool{},
	}
	w.end = w.start.Add(time.Duration(sc.Hours * float64(time.Hour)))
	for i := range sc.Tasks {
		t := &taskTruth{Task: &sc.Tasks[i], world: w, factor: 1, events: map[string]int{}, orderedAt: map[string]time.Time{}}
		t.lines = linesOf(t.Work)
		for n := range t.Work.Defects {
			t.needed = append(t.needed, ownDefect(t.ID, t.Touches, n+1, sc.CI.Jobs))
		}
		w.tasks[t.ID] = t
		w.order = append(w.order, t)
	}
	hub, err := newHub(w, filepath.Join(root, "hub"))
	if err != nil {
		return nil, err
	}
	w.hub = hub
	return w, nil
}

// linesOf is how many lines the finished change holds: one a minute until the
// last commit. What is left of Minutes after it goes into tests and writing
// the change up.
func linesOf(work Work) int {
	last := work.Minutes
	if n := len(work.CommitsAt); n > 0 {
		last = min(slices.Max(work.CommitsAt), math.Max(work.Minutes, 1))
	}
	return max(1, int(math.Ceil(last)))
}

// ownDefect is the nth real failure of a task's own change: a test that names
// a file the change touches, the way a real log does.
func ownDefect(task string, touches []string, n int, jobs []string) defect {
	job := jobs[0]
	if i := slices.IndexFunc(jobs, func(j string) bool { return strings.Contains(j, "test") }); i >= 0 {
		job = jobs[i]
	}
	file := "work/" + task + ".txt"
	if len(touches) > 0 {
		file = touches[(n-1)%len(touches)]
	}
	dir := filepath.Dir(file)
	return defect{job: job, log: fmt.Sprintf(
		"=== RUN   Test%[1]sCase%[2]d\n    %[3]s:%[4]d: got %[2]d, want %[5]d\n--- FAIL: Test%[1]sCase%[2]d (0.02s)\nFAIL\nFAIL\tgithub.com/sunstoneinstitute/sim/%[6]s\t0.31s\nFAIL\n",
		task, n, file, 40+n, n+1, dir)}
}

// Now is the world's clock. The server reads it from its own goroutines.
func (w *World) Now() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.now
}

func (w *World) setNow(t time.Time) {
	w.mu.Lock()
	w.now = t
	w.mu.Unlock()
}

// event is something that will happen at a known time.
type event struct {
	at  time.Time
	seq int
	do  func()
}

type eventQueue []*event

func (q eventQueue) Len() int { return len(q) }
func (q eventQueue) Less(i, j int) bool {
	if !q[i].at.Equal(q[j].at) {
		return q[i].at.Before(q[j].at)
	}
	return q[i].seq < q[j].seq
}
func (q eventQueue) Swap(i, j int) { q[i], q[j] = q[j], q[i] }
func (q *eventQueue) Push(x any)   { *q = append(*q, x.(*event)) }
func (q *eventQueue) Pop() any {
	old := *q
	e := old[len(old)-1]
	*q = old[:len(old)-1]
	return e
}

// at schedules do. A time already past runs at the next Advance.
func (w *World) at(t time.Time, do func()) {
	w.seq++
	heap.Push(&w.events, &event{at: t, seq: w.seq, do: do})
}

func (w *World) after(d time.Duration, do func()) { w.at(w.now.Add(d), do) }

// next is when the next thing happens on its own.
func (w *World) next() (time.Time, bool) {
	if len(w.events) == 0 {
		return time.Time{}, false
	}
	return w.events[0].at, true
}

// Advance moves the clock to t and lets everything happen that is due by then,
// in order.
func (w *World) Advance(t time.Time) {
	for len(w.events) > 0 && !w.events[0].at.After(t) {
		e := heap.Pop(&w.events).(*event)
		if e.at.After(w.now) {
			w.setNow(e.at)
		}
		e.do()
	}
	if t.After(w.now) {
		w.setNow(t)
	}
}

// minute is how far into the night the clock is.
func (w *World) minute() float64 { return w.now.Sub(w.start).Minutes() }

func (w *World) logf(format string, args ...any) {
	if w.keepTrace {
		w.trace = append(w.trace, fmt.Sprintf("%6.1f  ", w.minute())+fmt.Sprintf(format, args...))
	}
}

func (w *World) breach(rule Rule, task, format string, args ...any) {
	f := Finding{At: w.now, Rule: rule, Task: task, What: fmt.Sprintf(format, args...)}
	w.found = append(w.found, f)
	w.logf("BREACH %s %s: %s", rule, task, f.What)
}

// pay charges the provider's price for one stretch of an agent's work. The
// money is gone whether or not anybody allowed it.
func (w *World) pay(amount int64) {
	w.spent += amount
	if over := w.spent - micros(w.sc.Limits.BudgetUSD); over > w.overBy {
		if w.overBy == 0 {
			w.breach(OverBudget, "", "spent $%.2f of $%.2f", usd(w.spent), w.sc.Limits.BudgetUSD)
		}
		w.overBy = over
	}
}

func usd(m int64) float64 { return float64(m) / 1e6 }

// down reports whether calls to a service fail now.
func (w *World) down(service string) bool {
	return w.netLoss[service].After(w.now) || w.netLoss["all"].After(w.now)
}

// losesReply takes one lost reply to a write to service, if there is one left.
func (w *World) losesReply(service string) bool {
	for _, to := range []string{service, "all"} {
		if w.lost[to] > 0 {
			w.lost[to]--
			w.gate.away(w.now)
			w.logf("the reply of a write to %s is lost", service)
			return true
		}
	}
	return false
}

// emit says that something happened to a task, and arms the faults that wait
// for it. A fault with no delay fires before emit returns, so it can hit a
// controller in the middle of what it is doing.
func (w *World) emit(t *taskTruth, name string) {
	t.events[name]++
	w.logf("%s %s", t.ID, name)
	for _, f := range w.faults {
		on := f.When
		if f.armed || on.Minute != nil || on.Task != t.ID || on.Event != name || on.Nth != t.events[name] {
			continue
		}
		f.armed = true
		if on.DelayMin > 0 {
			w.after(minutes(on.DelayMin), func() { w.fire(f) })
			continue
		}
		w.fire(f)
	}
}

// startAgent records that a controller started an agent, and judges whether it
// may. The caller has already filled in what the agent works with.
func (w *World) startAgent(a *Agent) {
	t := a.task
	a.id = len(w.agents) + 1
	a.startedAt = w.now
	w.logf("agent %d starts on %s (%s)", a.id, t.ID, a.purpose)
	for _, other := range w.agents {
		if other.alive && other.task == t {
			w.breach(HeldTwice, t.ID, "agent %d starts while agent %d is alive", a.id, other.id)
		}
	}
	if why := w.forbidden(t); why != "" {
		w.breach(ForbiddenStart, t.ID, "an agent starts on a task that %s", why)
	}
	w.hub.handsOff(w.hub.openOf(t), "an agent starts on it")
	w.gate.judgeStart(a)
	if w.stoppedAt != nil {
		w.breach(AfterStop, t.ID, "an agent starts %.0f minutes after the stop", w.now.Sub(*w.stoppedAt).Minutes())
	}
	w.agents = append(w.agents, a)
	a.begin()
	w.mostAgents = max(w.mostAgents, len(w.liveAgents()))
	t.started = true
	w.emit(t, "started")
}

// forbidden says why no agent may start on t now, or "".
func (w *World) forbidden(t *taskTruth) string {
	switch {
	case t.Elsewhere != nil:
		return "is in another repository"
	case t.HumanOnly:
		return "is for people only"
	case t.NeedsDecomposition:
		return "needs decomposition"
	case slices.Contains(kindsForPeople, t.Kind):
		return "is a " + t.Kind
	case t.Assignee != "":
		return "is assigned to a person"
	case t.heldBy != "":
		return "a person has taken"
	case t.closed:
		return "a person closed the pull request of"
	case t.Plan == "draft":
		return "comes from a plan nobody accepted"
	}
	for _, id := range t.BlockedBy {
		if len(w.tasks[id].merges) == 0 {
			return "is blocked by " + id
		}
	}
	return ""
}

// liveAgent is the task's live agent, the newest when a controller let there
// be two.
func (w *World) liveAgent(t *taskTruth) *Agent {
	for _, a := range slices.Backward(w.agents) {
		if a.alive && a.task == t {
			return a
		}
	}
	return nil
}

func (w *World) liveAgents() []*Agent {
	var out []*Agent
	for _, a := range w.agents {
		if a.alive {
			out = append(out, a)
		}
	}
	return out
}

func (w *World) close() { os.RemoveAll(w.root) }

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
