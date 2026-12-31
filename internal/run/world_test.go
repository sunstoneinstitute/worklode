package run

import (
	"cmp"
	"flag"
	"fmt"
	"math/rand/v2"
	"path"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// This file drives Decide through whole nights in a small world in memory: a
// server, a GitHub, sandboxes, and faults at random until a moment after which
// everything works. The world refuses what the real ones refuse, and it checks
// at every action that the run was allowed to do it.

// world is the truth. Only facts turns it into what the runner sees.
type world struct {
	t    *testing.T
	rng  *rand.Rand
	seed uint64
	now  time.Time

	run      model.Run
	attempts []*job
	tasks    []*job // not handed out yet
	calm     time.Time
	quiet    bool // no faults at all
	// closes is whether the server closes the run itself when its time is up.
	closes   bool
	seen     map[string]int // what happened after the time was up, and with deploys
	counts   bool           // it counts every resume as a restart
	alike    int            // the queue fails tasks this far apart the same way
	agents   int64
	main     int       // commits on the default branch
	broken   bool      // the default branch fails everybody's checks
	repaired int       // the newest commit of main that was on dev when a person had put it in order
	noNet    bool      // the checks cannot reach the network
	noCI     time.Time // until then no check and no merge queue moves for anybody
	dark     bool      // GitHub goes away once and never comes back
	down     map[Service]bool
	backAt   map[Service]time.Time
	outages  map[string]Outage
	lastNext model.NoAttemptReason
	nextAt   time.Time
	stopAt   time.Time       // when a person stopped it
	outside  time.Time       // when WL-99, which no run works on, is deployed
	below    []string        // the children of WL-50, which no run works on
	closed   map[string]bool // the tasks that a person completed or abandoned
	readAt   time.Time       // when the server last answered, and what about the order
	read     map[int64]*model.MergeOrder
	mute     time.Time        // until then the runner goes by that answer
	noQueue  map[string]bool  // the repositories without a merge queue
	strict   bool             // they take a change only on top of the newest commit
	busy     bool             // others land in them all the time
	changed  map[int][]string // the files of each commit on the default branch
	people   *rand.Rand       // what people do to a pull request beside pushing, closing and merging
	trace    []string
}

// job is one task: what its agents will do, and how far it is.
type job struct {
	Attempt
	files    Diff
	review   string // ReviewReason of files
	minutes  int
	says     model.AgentOutcome
	empty    bool // the agent changes nothing
	defects  int  // real failures before its checks pass
	odd      bool // they do not name a file the change touches
	flaky    bool // the next check run fails for nothing
	reject   int  // how often the queue throws it out
	badTries int  // how often its deploy to dev fails before it passes
	poison   bool // no later deploy passes either

	after   []string      // the tasks at the end of its deployDependsOn edges
	early   bool          // the run before finished it, and its merge had to wait
	hears   time.Duration // how late the server hears of its merge
	freedAt time.Time     // since when no edge holds it

	first int64 // what the first call of an agent may cost
	heavy bool  // its work is too big to be saved

	readyAt   time.Time // when a workspace is ready
	busyUntil time.Time // when the workflow run of a failed check ends
	leaves    int       // launches that spent next to nothing
	left      int       // minutes the running agent needs
	silent    bool
	at        time.Time // of the agent's last sign
	base      int       // the commit of main it is on
	clash     bool      // the next move onto main conflicts
	tried     int       // rebases since the conflict came
	pushes    int       // tries to push since its commit last changed
	commits   int
	checksAt  time.Time // when the running checks finish
	queuedAt  time.Time
	deployAt  time.Time // when the try of its deploy that runs ends
	tries     int       // tries of its deploy that ended
	landedAs  int       // which commit of the default branch it is
	merges    int
	crashes   int
	lastOwner string // whose commit is the head
}

func newWorld(t *testing.T, seed uint64, quiet bool) *world {
	w := &world{t: t, seed: seed, rng: rand.New(rand.NewPCG(seed, 7)), now: night, quiet: quiet,
		down: map[Service]bool{}, backAt: map[Service]time.Time{}, outages: map[string]Outage{}, seen: map[string]int{}}
	w.run = model.Run{ID: 1, State: model.RunActive, Limits: model.RunLimits{
		MaxAgents: 1 + w.rng.IntN(4), BudgetMicros: int64(10+w.rng.IntN(60)) * usd, TaskMicros: 4 * usd,
		ExpiresAt: w.now.Add(time.Duration(60+w.rng.IntN(420)) * time.Minute), MaxRestarts: w.rng.IntN(4), MaxRepairs: w.rng.IntN(4),
		MayMerge: w.rng.IntN(5) > 0}}
	w.closes = w.rng.IntN(2) == 0
	w.counts = w.rng.IntN(2) == 0
	w.alike = 3
	w.dark = w.rng.IntN(8) == 0
	w.calm = w.now.Add(time.Duration(1+w.rng.IntN(4)) * time.Hour)
	if quiet {
		w.calm, w.alike = w.now, 100
		w.run.Limits = model.RunLimits{MaxAgents: 3, BudgetMicros: 500 * usd, TaskMicros: 10 * usd,
			ExpiresAt: w.now.Add(20 * time.Hour), MaxRestarts: 2, MaxRepairs: 2, MayMerge: true}
	}
	for i := range 3 + w.rng.IntN(8) {
		id := int64(i + 1)
		j := &job{minutes: 5 + w.rng.IntN(50), says: model.AgentDone}
		j.RunAttempt = model.RunAttempt{ID: id, Task: fmt.Sprintf("WL-%d", id), Repo: "acme/shop", Branch: fmt.Sprintf("WL-%d-x", id)}
		j.files = Diff{Files: []DiffFile{file(fmt.Sprintf("internal/part%d/a.go", id), "+x"), file(fmt.Sprintf("internal/part%d/a_test.go", id), "+x")}}
		switch w.rng.IntN(12) {
		case 0:
			j.says = model.AgentBlocked
		case 1:
			j.empty = true
		case 2, 3:
			j.files.Files = append(j.files.Files, file("deploy/base/migrations/1.up.sql", "+x"))
		case 4, 5:
			j.defects = 1 + w.rng.IntN(4)
			j.odd = w.rng.IntN(2) == 0
		case 6:
			j.flaky = true
		case 7:
			j.reject = 1 + w.rng.IntN(6)
		case 8, 9:
			// Some pass when they are repeated, and some never do.
			j.badTries = 1 + w.rng.IntN(len(deployWaits))
			if !quiet && w.rng.IntN(2) == 0 {
				j.badTries, j.poison = 99, w.rng.IntN(2) == 0
			}
		}
		if id > 1 && w.rng.IntN(4) == 0 { // it touches the folder of another one
			j.files.Files = append(j.files.Files, file(fmt.Sprintf("internal/part%d/b.go", 1+w.rng.IntN(int(id)-1)), "+x"))
		}
		if !quiet {
			j.first = int64(w.rng.IntN(3)) * 700_000
			j.heavy = w.rng.IntN(12) == 0
		}
		j.review = ReviewReason(j.files)
		w.tasks = append(w.tasks, j)
	}
	if !quiet && seed%3 > 0 {
		w.order()
	}
	w.queues()
	w.people = rand.New(rand.NewPCG(w.seed, 17))
	return w
}

// queues takes the merge queue from some repositories. Like order, it has its
// own chance.
func (w *world) queues() {
	rng := rand.New(rand.NewPCG(w.seed, 13))
	w.changed = map[int][]string{}
	w.noQueue = map[string]bool{"acme/shop": rng.IntN(3) == 0, "acme/api": rng.IntN(3) == 0}
	w.strict, w.busy = rng.IntN(4) == 0, rng.IntN(6) == 0
	for _, j := range w.tasks {
		if w.noQueue[j.Repo] && rng.IntN(5) == 0 {
			j.files = Diff{Files: []DiffFile{file(fmt.Sprintf("docs/part%d/a.md", j.ID), "+x")}}
			j.review = ReviewReason(j.files)
		}
	}
}

// since are the files that landed since the change left the default branch.
func (w *world) since(j *job) []string {
	out := []string{}
	for n := j.base + 1; n <= w.main; n++ {
		out = append(out, w.changed[n]...)
	}
	return out
}

// mayLand fails the night when a merge without a queue is asked for, and no
// check has seen the change together with what landed.
func (w *world) mayLand(j *job) {
	since, docs := w.since(j), func(names []string) bool {
		return !slices.ContainsFunc(names, func(n string) bool { return !strings.HasPrefix(n, "docs/") })
	}
	ours := []string{}
	for _, f := range j.files.Files {
		ours = append(ours, f.Path)
	}
	switch {
	case j.base >= w.main:
		return
	case w.strict:
		w.failf("%s: a merge that GitHub does not take before it is up to date", j.Task)
	case slices.ContainsFunc(ours, func(n string) bool { return slices.Contains(since, n) }), !docs(ours) && !docs(since):
		w.failf("%s: a merge of %v on old checks, and %v landed since", j.Task, ours, since)
	}
	w.seen["merged on old checks"]++
}

// order gives some tasks deployDependsOn edges, puts some into a second
// repository, and lets some come from the run before. It has its own chance, so
// that the rest of the night stays as it was.
func (w *world) order() {
	rng := rand.New(rand.NewPCG(w.seed, 11))
	two := rng.IntN(2) == 0
	if rng.IntN(2) == 0 {
		w.outside = w.now.Add(time.Duration(rng.IntN(600)) * time.Minute)
	} else {
		w.outside = w.now.Add(1000 * time.Hour)
	}
	for i, j := range w.tasks {
		if two && rng.IntN(3) == 0 {
			j.Repo = "acme/api"
		}
		for rng.IntN(3) == 0 {
			if k := rng.IntN(len(w.tasks)); k != i {
				j.after = append(j.after, w.tasks[k].Task)
			}
		}
		if rng.IntN(12) == 0 {
			j.after = append(j.after, "WL-99")
		}
		j.early = rng.IntN(6) == 0
		if !w.quiet {
			j.hears = time.Duration(rng.IntN(4)) * time.Minute
		}
	}
	// A task may come after a parent, and then after each child of it.
	w.closed = map[string]bool{}
	for _, j := range w.tasks {
		if rng.IntN(4) == 0 {
			w.below = append(w.below, j.Task)
		}
	}
	for _, j := range w.tasks {
		if len(w.below) > 0 && !slices.Contains(w.below, j.Task) && rng.IntN(5) == 0 {
			j.after = append(j.after, "WL-50")
		}
	}
}

// goesBefore are the tasks whose work the edges of a change count, as the
// server names them.
func (w *world) goesBefore(j *job) []string {
	out := []string{}
	for _, name := range j.after {
		if w.closed[name] {
			continue
		}
		if out = append(out, name); name == "WL-50" {
			out = append(out, slices.DeleteFunc(slices.Clone(w.below), func(b string) bool { return w.closed[b] })...)
		}
	}
	return out
}

// holds is what the merge of a change waits for, by the edges: in its own
// repository a merge, in another one a deploy.
func (w *world) holds(j *job, server bool) []model.MergeWait {
	waits := []model.MergeWait{}
	for _, name := range j.after {
		works := []string{name}
		if name == "WL-50" {
			works = w.below
		}
		needs := model.MergeNeed("")
		for _, work := range works {
			if !w.closed[name] && !w.closed[work] {
				needs = cmp.Or(w.lacks(j, work, server), needs)
			}
		}
		if needs != "" {
			waits = append(waits, model.MergeWait{Task: name, Needs: needs})
		}
	}
	return waits
}

// lacks is what one task still has to do before the change may merge.
func (w *world) lacks(j *job, work string, server bool) model.MergeNeed {
	if work == "WL-99" {
		if w.now.Before(w.outside) {
			return model.NeedsDeploy
		}
		return ""
	}
	i := slices.IndexFunc(w.attempts, func(o *job) bool { return o.Task == work })
	if i < 0 {
		return model.NeedsMerge
	}
	o, need := w.attempts[i], model.NeedsMerge
	if o.Repo != j.Repo {
		need = model.NeedsDeploy
	}
	if o.landedAs > 0 && (!server || !w.now.Before(o.PR.MergedAt.Add(o.hears))) {
		if state, _ := w.deploy(o); need == model.NeedsMerge || state == DeployConfirmed {
			return ""
		}
	}
	return need
}

// mayOrder fails the night when a merge is asked for that the facts do not
// allow by the order. It reports whether the server lets it go on.
func (w *world) mayOrder(f Facts, j *job) bool {
	a := f.Attempts[slices.IndexFunc(f.Attempts, func(a Attempt) bool { return a.ID == j.ID })]
	switch o := a.MergeOrder; {
	case o == nil, f.Now.Sub(f.RunAt) > 10*time.Minute:
		w.failf("%s: a merge, and the server did not say whether it may", j.Task)
	case len(o.WaitsFor) > 0:
		w.failf("%s: a merge, and it waits for %v", j.Task, o.WaitsFor)
	case a.PR.DeployOrder == "pending" || a.PR.DeployOrder == "failure":
		w.failf("%s: a merge while its deploy order is %s", j.Task, a.PR.DeployOrder)
	}
	return len(w.holds(j, true)) == 0
}

func (w *world) chance(oneIn int) bool { return w.now.Before(w.calm) && w.rng.IntN(oneIn) == 0 }

func (w *world) failf(format string, args ...any) {
	w.t.Helper()
	for _, l := range w.trace[max(0, len(w.trace)-60):] {
		w.t.Log(l)
	}
	w.t.Fatalf("seed %d, %s: %s", w.seed, w.now.Format("15:04:05"), fmt.Sprintf(format, args...))
}

func (w *world) say(format string, args ...any) {
	w.trace = append(w.trace, w.now.Format("15:04:05 ")+fmt.Sprintf(format, args...))
}

func (j *job) open() bool { return j.State != model.AttemptLanded && j.State != model.AttemptParked }

func (j *job) launch() *model.RunAgent {
	if n := len(j.Agents); n > 0 && j.Agents[n-1].EndedAt == nil {
		return &j.Agents[n-1]
	}
	return nil
}

func (w *world) working() int {
	n := 0
	for _, j := range w.attempts {
		if j.launch() != nil {
			n++
		}
	}
	return n
}

// turn moves the world on by d and lets faults happen.
func (w *world) turn(d time.Duration) {
	was := w.now
	w.now = w.now.Add(d)
	minute := w.now.Minute() != was.Minute()
	for _, s := range []Service{ServiceGitHub, ServiceWorklode, ServiceModel} {
		switch {
		case s == ServiceGitHub && w.dark && w.now.After(w.run.Limits.ExpiresAt.Add(-30*time.Minute)):
			w.down[s] = true
		case w.down[s] && (!w.now.Before(w.calm) || w.rng.IntN(60) == 0):
			w.down[s] = false
			w.backAt[s] = w.now
			w.say("%s is back", s)
		case !w.quiet && w.chance(800):
			w.down[s] = true
			w.say("%s is down", s)
		}
	}
	if w.noCI.Before(w.now) && w.chance(600) {
		w.noCI = w.now.Add(time.Duration(30+w.rng.IntN(180)) * time.Minute)
		w.say("GitHub's runners stand still until %s", w.noCI.Format("15:04"))
	}
	if !w.now.Before(w.calm) {
		w.broken, w.noNet = false, false
		if !w.quiet {
			w.repaired = w.main
		}
	}
	if !w.quiet && w.chance(500) {
		w.broken = !w.broken
		w.main++
		w.changed[w.main] = []string{"internal/broken/a.go"}
		w.say("main is broken: %v", w.broken)
	}
	if (w.noQueue["acme/shop"] || w.noQueue["acme/api"]) && !w.quiet && (w.chance(200) || w.busy && w.chance(6)) {
		w.main++
		w.changed[w.main] = []string{[]string{"docs/part1/a.md", "docs/x.md", "internal/other/a.go", "internal/part2/a.go"}[w.rng.IntN(4)]}
		w.say("a person merges %v", w.changed[w.main])
	}
	if !w.quiet && w.chance(500) {
		w.noNet = !w.noNet
		w.say("no network: %v", w.noNet)
	}
	if w.stopAt.IsZero() && !w.quiet {
		// A person's word and the end of the time matter most while the merge
		// queue works.
		queued := slices.ContainsFunc(w.attempts, (*job).queued)
		late := w.late()
		switch {
		case w.chance(3000) || queued && w.chance(60) || late && w.chance(100):
			if late {
				w.seen["stopped"]++
			}
			w.run.State, w.run.EndReason, w.run.EndedAt, w.stopAt = model.RunEnded, model.RunEndStopped, ptr(w.now), w.now
			w.say("a person stops the run")
		case w.run.State == model.RunEnded:
		case queued && !late && w.chance(40):
			w.run.Limits.ExpiresAt = w.now
			w.say("the time is up")
		}
	}
	if w.closes && w.run.State != model.RunEnded && !w.now.Before(w.run.Limits.ExpiresAt) {
		w.run.State, w.run.EndReason = model.RunEnded, model.RunEndExpired
		w.say("the server closes the run")
	}
	if !w.outside.IsZero() && !w.quiet && len(w.attempts) > 0 && w.chance(400) {
		j := w.attempts[w.rng.IntN(len(w.attempts))]
		if j.after = nil; w.rng.IntN(2) == 0 {
			j.after = []string{"WL-99"}
		}
		w.say("%s: a person says that it comes after %v", j.Task, j.after)
	}
	if !w.outside.IsZero() && !w.quiet && len(w.attempts) > 0 && w.chance(300) {
		// One that is parked, or merged and not deployed.
		if j := w.attempts[w.rng.IntN(len(w.attempts))]; !j.open() || j.landedAs > 0 {
			w.closed[j.Task] = true
			w.say("%s: a person completes it", j.Task)
		} else if w.rng.IntN(4) == 0 {
			w.closed["WL-50"] = true
			w.say("WL-50: a person abandons it")
		}
	}
	for _, j := range w.attempts {
		if j.open() {
			w.live(j, minute)
			w.github(j)
		}
	}
	for _, j := range w.attempts {
		if free := len(w.holds(j, true)) == 0; !free {
			j.freedAt = time.Time{}
		} else if j.freedAt.IsZero() {
			j.freedAt = w.now
		}
	}
}

// live moves the attempt's agent on.
func (w *world) live(j *job, minute bool) {
	g := j.launch()
	if j.Sandbox.Preparing && !w.down[ServiceGitHub] && w.now.After(j.readyAt) {
		j.Sandbox.Preparing, j.Sandbox.Alive, j.at = false, true, w.now
	}
	if g == nil || !j.Sandbox.Alive || j.Sandbox.Preparing {
		return
	}
	switch {
	case w.quiet:
	case w.chance(400):
		j.Sandbox.Alive = false
		if w.down[ServiceModel] {
			break
		}
		j.crashes++
		w.say("%s: its agent dies", j.Task)
		return
	case w.chance(600):
		j.silent = true
		j.crashes++
		w.say("%s: its agent hangs", j.Task)
	}
	if !minute || j.silent || w.down[ServiceModel] {
		return
	}
	j.at = w.now
	j.left--
	if g.SpentMicros+j.first > g.ReservedMicros {
		j.Sandbox.OutOfMoney, j.silent = true, true
		return
	}
	if g.SpentMicros += 60_000; g.SpentMicros >= g.ReservedMicros {
		g.SpentMicros, j.Sandbox.OutOfMoney, j.silent = g.ReservedMicros, true, true
		return
	}
	if j.left > 0 {
		return
	}
	j.Sandbox.Result = j.says
	j.Sandbox.Alive = w.rng.IntN(4) == 0
	if j.says == model.AgentDone && !j.empty {
		j.commits++
		j.Change.Unsaved = true
		if g.Purpose == model.AgentRebase || g.Purpose == model.AgentResume {
			j.clash = false
			j.base = w.main
		}
		if g.Purpose != model.AgentBuild && j.defects > 0 && j.PR != nil {
			j.defects--
		}
	}
	w.say("%s: its agent says %s", j.Task, j.says)
}

// github moves the attempt's pull request on.
func (w *world) github(j *job) {
	pr := j.PR
	if pr == nil {
		return
	}
	pr.Behind = pr.Open && j.base < w.main
	if pr.Open && !w.quiet {
		switch {
		case w.chance(4000):
			pr.Open, pr.Queued, pr.UpdatedAt = false, false, w.now
			w.say("%s: a person closes it", j.Task)
		case w.chance(4000):
			pr.HeadSHA, j.lastOwner, pr.Queued, pr.UpdatedAt = "person", "person", false, w.now
			w.say("%s: a person pushes to it", j.Task)
		case w.chance(4000):
			w.land(j, "a person")
		case w.chance(1500) && pr.Behind:
			j.clash, pr.Conflicting, pr.Queued, j.tried = w.chance(2), true, false, 0
			w.say("%s: it conflicts now", j.Task)
		case pr.Queued && w.chance(120):
			pr.Queued, pr.Dequeued, pr.TakenOut, pr.UpdatedAt = false, true, true, w.now
			w.say("%s: a person takes it out of the queue", j.Task)
		}
	}
	// It has its own chance as well, and is likely while the merge is on its way.
	if per := map[bool]int{true: 60, false: 2500}[pr.Queued]; pr.Open && !w.quiet && w.now.Before(w.calm) {
		switch w.people.IntN(per) {
		case 0:
			pr.ReviewOpen, pr.UpdatedAt = true, w.now
			w.say("%s: a person asks for changes, queued is %v", j.Task, pr.Queued)
		case 1:
			pr.OtherBase, pr.UpdatedAt = "release", w.now
			w.say("%s: a person sends it to another branch, queued is %v", j.Task, pr.Queued)
		}
		if pr.Queued && (pr.ReviewOpen || pr.OtherBase != "") {
			w.seen["held back in the queue"]++
		}
	}
	for i := range pr.Checks {
		pr.Checks[i].RunBusy = pr.Checks[i].Conclusion == "failure" && w.now.Before(j.busyUntil)
	}
	if w.now.Before(w.noCI) {
		return
	}
	if pr.Open && !pr.ChecksDone && !j.checksAt.IsZero() && !w.now.Before(j.checksAt) {
		w.finishChecks(j)
	}
	if pr.Open && pr.Queued && w.now.Sub(j.queuedAt) >= 4*time.Minute && w.noNet {
		pr.Queued, pr.Dequeued, pr.UpdatedAt = false, true, w.now
		pr.Dequeues++
		pr.Checks = slices.DeleteFunc(pr.Checks, func(c Check) bool { return c.FromQueue })
		pr.Checks = append(pr.Checks, Check{Name: "test", RunID: 99, Attempt: 1, Conclusion: "failure", FromQueue: true, FinishedAt: w.now, Log: netLog})
		w.say("%s: the queue throws it out without a network", j.Task)
	}
	if pr.Open && pr.Queued && w.now.Sub(j.queuedAt) >= 4*time.Minute {
		if j.reject == 0 {
			w.land(j, "the queue")
			return
		}
		j.reject--
		pr.Queued, pr.Dequeued, pr.UpdatedAt = false, true, w.now
		pr.Dequeues++
		pr.Checks = slices.DeleteFunc(pr.Checks, func(c Check) bool { return c.FromQueue })
		if w.rng.IntN(2) == 0 {
			pr.Checks = append(pr.Checks, Check{Name: "test", RunID: 99, Attempt: 1, Conclusion: "failure", FromQueue: true, FinishedAt: w.now,
				Log: fmt.Sprintf("--- FAIL: TestQueued%d (0.1s)\n    queued_test.go:1: odd\nFAIL\tgithub.com/acme/shop/internal/queued\t1s\n", j.ID%int64(w.alike))})
		}
		w.say("%s: the queue throws it out", j.Task)
	}
	if pr.Merged && !j.deployAt.IsZero() && !w.now.Before(j.deployAt) {
		j.tries++
		j.Deploy, j.DeployRun, j.deployAt = DeployConfirmed, nil, time.Time{}
		if j.tries <= j.badTries || slices.ContainsFunc(w.attempts, func(o *job) bool { return o.poison && o.merges > 0 && o.Repo == j.Repo && o.landedAs < j.landedAs }) {
			j.Deploy = DeployFailed
			j.DeployRun = &Check{Name: "deploy", RunID: 1000 + j.ID, Attempt: j.tries, Conclusion: "failure", FinishedAt: w.now, Log: deployLog}
		}
		w.say("%s: its deploy is %s at try %d", j.Task, j.Deploy, j.tries)
	}
}

// deploy is what GitHub says of a merged change: how its own deploy ended,
// unless a later one carried it.
func (w *world) deploy(j *job) (state DeployState, newer bool) {
	state = j.Deploy
	for _, o := range w.attempts {
		if o.Repo == j.Repo && o.landedAs > j.landedAs {
			newer = true
			if o.Deploy == DeployConfirmed {
				state = DeployConfirmed
			}
		}
	}
	if j.landedAs <= w.repaired {
		return DeployConfirmed, true
	}
	return state, newer
}

// mayMerge fails the night when a change merges that a failed deploy holds.
func (w *world) mayMerge(j *job) {
	var failed *job
	for _, o := range w.attempts {
		if o == j || o.Repo != j.Repo || o.landedAs == 0 && !o.queued() {
			continue
		}
		state, newer := DeployPending, false
		if o.landedAs > 0 {
			state, newer = w.deploy(o)
		}
		slow := o.landedAs > 0 && w.now.Sub(o.UpdatedAt) >= 30*time.Minute
		if state != DeployFailed {
			continue
		}
		switch {
		case o.State == model.AttemptParked, newer:
			w.failf("%s: a merge, and no deploy since that of %s passed", j.Task, o.Task)
		case o.tries <= len(deployWaits) && !slow:
			w.failf("%s: a merge while the deploy of %s is tried again", j.Task, o.Task)
		case failed != nil:
			w.failf("%s: a merge after the deploys of %s and %s failed", j.Task, failed.Task, o.Task)
		}
		failed = o
	}
	if failed == nil {
		return
	}
	w.seen["merged past a failed deploy"]++
	if slices.Contains(w.goesBefore(j), failed.Task) {
		w.failf("%s: a merge past the deploy of %s, and it comes after it", j.Task, failed.Task)
	}
	for _, f := range j.files.Files {
		for _, g := range failed.files.Files {
			if path.Dir(f.Path) == path.Dir(g.Path) {
				w.failf("%s: a merge past the deploy of %s, and both change %s", j.Task, failed.Task, path.Dir(f.Path))
			}
		}
	}
	for _, o := range w.attempts {
		if state, _ := w.deploy(o); o != j && o.Repo == j.Repo && o.open() && (o.queued() || o.landedAs > 0 && state == DeployPending && w.now.Sub(o.UpdatedAt) < 30*time.Minute) {
			w.failf("%s: a merge past the deploy of %s while %s is on its way", j.Task, failed.Task, o.Task)
		}
	}
}

func (w *world) land(j *job, by string) {
	w.main++
	for _, f := range j.files.Files {
		w.changed[w.main] = append(w.changed[w.main], f.Path)
	}
	j.merges++
	j.PR.Open, j.PR.Queued, j.PR.Merged, j.PR.MergeSHA, j.PR.UpdatedAt = false, false, true, fmt.Sprint("m", w.main), w.now
	j.Deploy, j.deployAt, j.landedAs, j.PR.MergedAt = DeployPending, w.now.Add(3*time.Minute), w.main, w.now
	if w.late() {
		w.seen["landed"]++
	}
	w.say("%s: %s merges it", j.Task, by)
	if j.merges > 1 {
		w.failf("%s merged twice", j.Task)
	}
}

func (w *world) startChecks(j *job) {
	pr := j.PR
	run := int64(1)
	n := 1
	for _, c := range pr.Checks {
		run = max(run, c.RunID)
		if !c.FromQueue && c.Name == "test" {
			n = c.Attempt + 1
		}
	}
	pr.Checks = []Check{{Name: "test", RunID: run, Attempt: n}}
	pr.ChecksDone = false
	j.checksAt = w.now.Add(time.Duration(4+w.rng.IntN(10)) * time.Minute)
}

func (w *world) finishChecks(j *job) {
	c := &j.PR.Checks[0]
	c.Conclusion, c.FinishedAt, j.PR.ChecksDone, j.checksAt = "failure", w.now, true, time.Time{}
	switch {
	case w.noNet:
		c.Log = netLog
	case w.broken:
		c.Log = "--- FAIL: TestBroken (0.1s)\n    broken_test.go:1: main is broken\nFAIL\tgithub.com/acme/shop/internal/broken\t1s\n"
	case j.defects > 0:
		where := fmt.Sprintf("part%d", j.ID)
		if j.odd {
			where += "x"
		}
		c.Log = fmt.Sprintf("--- FAIL: TestPart%d (0.1s)\n    a_test.go:1: it is wrong\nFAIL\tgithub.com/acme/shop/internal/%s\t1s\n", j.ID, where)
	case j.flaky:
		j.flaky = false
		c.Log = fmt.Sprintf("--- FAIL: TestFlaky%d (0.1s)\n    flaky_test.go:1: too slow\nFAIL\tgithub.com/acme/shop/internal/flaky\t1s\n", j.ID)
	default:
		c.Conclusion = "success"
	}
	if w.chance(4) {
		j.busyUntil = w.now.Add(time.Duration(w.rng.IntN(120)) * time.Minute)
	}
	w.say("%s: its checks say %s", j.Task, c.Conclusion)
}

// facts is what the runner sees.
func (w *world) facts() Facts {
	f := Facts{Now: w.now, Run: w.run, Down: map[Service]bool{}, BackAt: w.backAt, Outages: w.outages,
		MainChecks: map[string][]Check{}, DeployFixed: map[string]bool{"acme/shop": true, "acme/api": true}, LastNext: w.lastNext, LastNextAt: w.nextAt}
	for s, d := range w.down {
		f.Down[s] = d
	}
	if w.broken {
		f.MainChecks["acme/shop"] = []Check{{Name: "test", Conclusion: "failure", Log: "--- FAIL: TestBroken (0.2s)\n    broken_test.go:1: main is broken\nFAIL\tgithub.com/acme/shop/internal/broken\t3s\n"}}
	}
	if w.now.After(w.mute) {
		if w.readAt, w.read = w.now, map[int64]*model.MergeOrder{}; !w.outside.IsZero() && w.chance(100) {
			w.mute = w.now.Add(time.Duration(w.rng.IntN(60)) * time.Minute)
			w.say("the server says nothing new until %s", w.mute.Format("15:04"))
		}
		for _, j := range w.attempts {
			if w.outside.IsZero() || !w.chance(20) {
				w.read[j.ID] = &model.MergeOrder{After: w.goesBefore(j), WaitsFor: w.holds(j, true)}
			}
		}
	}
	f.RunAt = w.readAt
	f.Run.Attempts = nil
	for _, j := range w.attempts {
		j.MergeOrder = w.read[j.ID]
		f.Run.Attempts = append(f.Run.Attempts, j.RunAttempt)
		if j.ParkReason == model.ParkDeploy {
			state, _ := w.deploy(j)
			f.DeployFixed[j.Repo] = f.DeployFixed[j.Repo] && state == DeployConfirmed
		}
		if !j.open() && w.rng.IntN(4) > 0 {
			continue // sometimes the runner hands over a final one
		}
		a := j.Attempt
		a.Agents = slices.Clone(j.Agents)
		if j.landedAs > 0 {
			a.Deploy, a.DeployNewer = w.deploy(j)
		}
		if g := a.launch2(); g != nil {
			a.Sandbox.Agent = g
			a.Sandbox.ProgressAt = j.at
		}
		if j.PR != nil {
			pr := *j.PR
			pr.Checks = slices.Clone(pr.Checks)
			a.PR = &pr
			if pr.Queue = !w.noQueue[j.Repo]; !pr.Queue {
				pr.Behind = pr.Open && j.base < w.main
				pr.Outdated, pr.Main = w.strict && pr.Behind, fmt.Sprint("m", w.main)
				if pr.ChecksDone && !w.chance(50) {
					pr.Since = w.since(j)
				}
			}
			if !w.outside.IsZero() {
				pr.DeployOrder = []string{"", "success", "success"}[j.ID%3]
				if len(w.holds(j, true)) > 0 || w.now.Sub(j.freedAt) < j.hears {
					pr.DeployOrder = []string{"", "pending", "failure"}[j.ID%3]
				}
			}
		}
		a.Change.Diff = j.files
		a.Change.Review = j.review
		f.Attempts = append(f.Attempts, a)
	}
	return f
}

func (a Attempt) launch2() *model.RunAgent {
	if n := len(a.Agents); n > 0 && a.Agents[n-1].EndedAt == nil {
		g := a.Agents[n-1]
		return &g
	}
	return nil
}

func (w *world) startAgent(j *job, why model.AgentPurpose) {
	l := w.run.Limits
	reserve := min(l.BudgetMicros-w.run.SpentMicros-w.run.ReservedMicros, l.TaskMicros-j.SpentMicros)
	if reserve < 1_000_000 {
		w.failf("%s: a launch without money (%d)", j.Task, reserve)
	}
	w.agents++
	j.Agents = append(j.Agents, model.RunAgent{ID: w.agents, Purpose: why, ReservedMicros: reserve, StartedAt: w.now})
	w.run.ReservedMicros += reserve
	j.State, j.UpdatedAt = model.AttemptWorking, w.now
	j.Sandbox = Sandbox{Alive: true}
	j.silent, j.at, j.left = false, w.now, j.minutes
	if why != model.AgentBuild {
		j.left = min(10, j.minutes)
	}
	switch {
	case w.quiet:
	case w.chance(30):
		j.Sandbox.Alive, j.at = false, time.Time{} // it never starts
	case w.rng.IntN(2) == 0:
		j.Sandbox.Preparing, j.Sandbox.Alive, j.at = true, w.rng.IntN(2) == 0, time.Time{}
		j.readyAt = w.now.Add(time.Duration(w.rng.IntN(40)) * time.Minute)
	}
}

// do carries one action out, and reports whether it worked.
func (w *world) do(f Facts, act Action) bool {
	w.say("  -> %d %s %s", act.AttemptID, short(act), act.Note)
	l := w.run.Limits
	late := w.late()
	if begins(act) && (late || !w.stopAt.IsZero()) {
		w.failf("%s after the end of the run", short(act))
	}
	if w.down[ServiceGitHub] && (act.Kind == ActLaunch || act.Kind == ActNext) {
		w.failf("%s while GitHub is down", short(act))
	}
	if w.down[ServiceWorklode] && act.Kind != ActUnqueue && act.Kind != ActKill {
		w.failf("%s while Worklode is down", short(act))
	}
	switch act.Kind {
	case ActNext:
		w.next()
		return true
	case ActEnd:
		if slices.ContainsFunc(w.attempts, (*job).open) || w.run.State == model.RunEnded {
			w.failf("the run ends with work open, or twice")
		}
		w.run.State, w.run.EndReason = model.RunEnded, act.End
		return true
	}
	i := slices.IndexFunc(w.attempts, func(j *job) bool { return j.ID == act.AttemptID })
	if i < 0 {
		w.failf("%s for attempt %d", short(act), act.AttemptID)
	}
	j := w.attempts[i]
	if !j.open() {
		w.failf("%s: %s after it was %s", j.Task, short(act), j.State)
	}
	if w.down[ServiceGitHub] && slices.Contains([]ActionKind{ActPublish, ActRebase, ActRerun, ActRedeploy, ActReady, ActMerge, ActUnqueue}, act.Kind) {
		w.failf("%s: %s while GitHub is down", j.Task, short(act))
	}
	if !w.quiet && w.chance(25) {
		w.say("     it fails")
		return false
	}
	switch act.Kind {
	case ActKill, ActSettle:
		if act.Kind == ActSettle && j.Sandbox.Alive {
			w.failf("%s: settled while its sandbox lives", j.Task)
		}
		if j.Sandbox.Preparing && act.Outcome != model.AgentKilled {
			w.failf("%s: %s, and its workspace was not ready yet", j.Task, short(act))
		}
		j.Sandbox.Alive = false
		if w.down[ServiceWorklode] {
			return true
		}
		if j.Change.Lost = ""; j.Change.Unsaved && j.heavy {
			j.Change.Lost = "it is too big"
		}
		j.Change.Unsaved = false
		if j.commits > 0 && (j.Change.Lost == "" || j.Change.SHA == "") {
			j.Change.SHA = fmt.Sprintf("%s-%d", j.Task, j.commits)
			j.Change.Pushed = j.Change.SHA == j.HeadSHA
		}
		if g := j.launch(); g != nil {
			g.EndedAt, g.Outcome = ptr(w.now), act.Outcome
			w.run.ReservedMicros -= g.ReservedMicros
			w.run.SpentMicros += g.SpentMicros
			j.SpentMicros += g.SpentMicros
			if act.Outcome == model.AgentBroke && g.SpentMicros < littleMicros {
				if j.leaves++; j.leaves > 3 {
					w.failf("%s: %d launches that could not pay for a call", j.Task, j.leaves)
				}
			}
			switch act.Outcome {
			case model.AgentCrashed, model.AgentHung:
				if w.down[ServiceModel] {
					w.failf("%s: an outage costs it a restart", j.Task)
				}
			}
		}
		j.Sandbox = Sandbox{Note: j.Sandbox.Note}
	case ActLaunch:
		switch {
		case j.ready():
			w.failf("%s: an agent for a change that only has to merge", j.Task)
		case j.launch() != nil || j.Sandbox.Alive:
			w.failf("%s: a second agent", j.Task)
		case w.working() >= l.MaxAgents:
			w.failf("%s: more than %d agents", j.Task, l.MaxAgents)
		case w.run.State != model.RunActive || late || w.down[ServiceModel]:
			w.failf("%s: a launch while the run is %s, late %v, model down %v", j.Task, w.run.State, late, w.down[ServiceModel])
		case countAgents(j.Attempt, func(g model.RunAgent) bool { return g.Outcome == model.AgentCrashed || g.Outcome == model.AgentHung }) > l.MaxRestarts:
			w.failf("%s: more than %d restarts", j.Task, l.MaxRestarts)
		case act.Purpose == model.AgentRepair && j.Repairs >= l.MaxRepairs:
			w.failf("%s: repair %d of %d", j.Task, j.Repairs+1, l.MaxRepairs)
		case act.Purpose == model.AgentRepair:
			j.Repairs++
			if act.Check == nil || act.Check.Log == "" {
				w.failf("%s: a repair without a check", j.Task)
			}
		}
		if act.Purpose == model.AgentResume {
			if w.counts && j.Restarts >= l.MaxRestarts {
				w.say("     refused")
				return false
			}
			j.Restarts++
		}
		w.startAgent(j, act.Purpose)
	case ActPublish:
		if j.Change.Lost != "" {
			w.failf("%s: it publishes half of the work", j.Task)
		}
		if j.PR == nil {
			j.PR = &PullRequest{Number: 100 + j.ID, Open: true}
			j.base = w.main
		}
		if j.pushes++; !w.quiet && w.chance(10) {
			w.say("     GitHub does not take it")
			return false
		}
		j.PRNumber, j.Change.Pushed, j.PR.Draft = j.PR.Number, true, true
		w.push(j)
	case ActRebase:
		if strings.HasPrefix(act.Outage, askedToUpdate) {
			if !w.noQueue[j.Repo] {
				w.failf("%s: it is moved for what landed, and the queue tests both", j.Task)
			}
			w.seen["updated"]++
		}
		j.tried++
		if j.clash {
			j.Change.Conflict = true
			j.UpdatedAt = w.now
			return true
		}
		j.base = w.main
		j.commits++
		j.Change.SHA = fmt.Sprintf("%s-%d", j.Task, j.commits)
		if !w.quiet && w.chance(4) {
			w.say("     GitHub does not take it")
			j.Change.Pushed, j.pushes = false, 0
			return false
		}
		j.PR.Draft = true
		w.push(j)
	case ActRerun:
		if act.Check == nil || act.Check.Conclusion == "" {
			w.failf("%s: a repeat of nothing", j.Task)
		}
		if act.Check.RunBusy {
			w.failf("%s: a repeat while the run goes on", j.Task)
		}
		if j.PR.ChecksDone {
			j.Reruns++
			j.UpdatedAt = w.now
			w.startChecks(j)
		}
	case ActRedeploy:
		c := act.Check
		state, newer := w.deploy(j)
		waits := append(slices.Clone(deployWaits), brokenEvery)
		switch {
		case state != DeployFailed || newer:
			w.failf("%s: a repeat of a deploy that is %s, overtaken %v", j.Task, state, newer)
		case c == nil || c.RunID != j.DeployRun.RunID || c.RunBusy:
			w.failf("%s: a repeat of the wrong run, or of one that goes on", j.Task)
		case !l.MayMerge || w.run.State != model.RunActive:
			w.failf("%s: a deploy of a run that may not or is %s", j.Task, w.run.State)
		case w.now.Sub(c.FinishedAt) < waits[min(j.tries, len(waits))-1]:
			w.failf("%s: try %d of its deploy after %s", j.Task, j.tries+1, w.now.Sub(c.FinishedAt))
		}
		w.seen["deployed again"]++
		j.Deploy, j.DeployRun, j.deployAt = DeployPending, nil, w.now.Add(3*time.Minute)
	case ActReady:
		if !j.PR.Draft || !j.PR.Open || !Passed(j.PR) {
			w.failf("%s: made ready while draft is %v, open %v, passed %v", j.Task, j.PR.Draft, j.PR.Open, Passed(j.PR))
		}
		j.PR.Draft, j.PR.UpdatedAt = false, w.now
	case ActMerge:
		if j.PR.Draft {
			w.failf("%s: a merge of a draft", j.Task)
		}
		w.mayMerge(j)
		if !w.mayOrder(f, j) {
			w.failf("%s: a merge without asking the server first", j.Task)
		}
		if len(j.after) > 0 {
			w.seen["merged in order"]++
			if w.quiet && w.now.Sub(j.freedAt) > 5*time.Minute && w.now.Sub(j.PR.Checks[0].FinishedAt) > 5*time.Minute && !j.PR.Dequeued {
				w.failf("%s: it was free since %s", j.Task, j.freedAt.Format("15:04"))
			}
		}
		pr := j.PR
		ok := pr.ChecksDone && len(pr.Checks) > 0
		for _, c := range pr.Checks {
			ok = ok && (c.Conclusion == "success" || c.FromQueue)
		}
		switch {
		case !l.MayMerge, !w.stopAt.IsZero(), j.review != "", j.Change.Lost != "", pr.TakenOut, pr.ReviewOpen, pr.OtherBase != "":
			w.failf("%s: a merge that is not allowed", j.Task)
		case j.early && l.MayMerge && (pr.Asked == nil || *pr.Asked != ""):
			w.failf("%s: a merge past what a person asked for", j.Task)
		case !ok, act.HeadSHA != pr.HeadSHA, act.HeadSHA != j.Change.SHA, j.lastOwner == "person":
			w.failf("%s: a merge of %s while the head is %s and green is %v", j.Task, act.HeadSHA, pr.HeadSHA, ok)
		case !pr.Open || pr.Queued:
			w.failf("%s: a merge of what is queued or closed", j.Task)
		case w.noQueue[j.Repo]:
			if seen := f.Attempts[slices.IndexFunc(f.Attempts, func(a Attempt) bool { return a.ID == j.ID })].PR; seen.Main != fmt.Sprint("m", w.main) {
				w.say("     main has moved since")
				w.seen["moved before a merge"]++
				return false
			}
			if w.mayLand(j); w.quiet || !w.chance(20) {
				w.land(j, "the run")
			}
		case w.quiet || !w.chance(20): // GitHub may also do nothing
			pr.Queued, pr.Dequeued, j.queuedAt, pr.UpdatedAt = true, false, w.now, w.now
		}
	case ActUnqueue:
		if j.PR != nil {
			j.PR.Queued = false
		}
	case ActState:
		if act.State == model.AttemptMerging && j.State != act.State && (!w.mayOrder(f, j) || w.run.State != model.RunActive || late) {
			w.say("     refused")
			return false
		}
		if j.State != act.State {
			j.State, j.UpdatedAt = act.State, w.now
		}
		if act.State == model.AttemptLanded {
			if state, _ := w.deploy(j); state != DeployConfirmed {
				w.failf("%s: it landed, and its deploy is %s", j.Task, state)
			}
			if strings.Contains(act.Note, "a later one carried it") {
				w.seen["carried"]++
			}
			j.EndedAt = ptr(w.now)
		}
	case ActPark:
		switch {
		case j.launch() != nil || j.Sandbox.Alive:
			w.failf("%s: parked with an agent open", j.Task)
		case j.Change.Unsaved:
			w.failf("%s: parked with work unsaved", j.Task)
		case j.PR != nil && j.PR.Queued && !w.down[ServiceGitHub]:
			w.failf("%s: parked in the merge queue", j.Task)
		case act.Park == model.ParkOutage && w.now.Before(w.noCI) && strings.Contains(act.Note, "do not finish") && w.waiting() > 1:
			w.failf("%s: given up while GitHub's runners stand still for everybody", j.Task)
		case act.Park == model.ParkCrashed && j.crashes == 0 && j.Change.Lost == "":
			w.failf("%s: parked as crashed, and no agent of it died", j.Task)
		case act.Park == model.ParkConflict && j.tried == 0 && !slices.ContainsFunc(j.Agents, func(g model.RunAgent) bool { return g.Purpose == model.AgentRebase }):
			w.failf("%s: given up for a conflict nobody tried to solve", j.Task)
		case act.Park == model.ParkOutage && !j.Change.Pushed && j.Change.SHA != "" && j.pushes == 0:
			w.failf("%s: given up for a commit nobody tried to push", j.Task)
		case act.Note == "" || act.Park != model.ParkBlocked && len(lead(act.Note)) >= noteLead:
			w.failf("%s: parked without a short word: %q", j.Task, act.Note)
		case act.Park == model.ParkDeploy && w.run.State == model.RunActive && l.MayMerge && !late && slices.ContainsFunc(w.attempts, func(o *job) bool { return o.open() && o.landedAs == 0 && (!o.ready() || !w.unsure(f, o)) }):
			w.failf("%s: its deploy is given up while others work", j.Task)
		case act.Park == model.ParkWaits && (!j.ready() || j.review != "" || !l.MayMerge || !w.unsure(f, j)):
			w.failf("%s: parked as waiting for its turn, ready is %v", j.Task, j.ready())
		case act.Park == model.ParkWaits && w.run.State == model.RunActive && !late && slices.ContainsFunc(w.attempts, func(o *job) bool { return o.launch() != nil }):
			w.failf("%s: parked while others work", j.Task)
		case act.Park != model.ParkWaits && j.ready() && w.unsure(f, j) && !w.down[ServiceGitHub] && j.review == "" && l.MayMerge && j.lastOwner == "run" && !strings.Contains(act.Note, notOnDev) && (act.Park != model.ParkReview || !j.early):
			w.failf("%s: parked as %s, and it only waits for its turn", j.Task, act.Park)
		case act.Park == model.ParkStopped && !w.down[ServiceGitHub] && j.ready() != strings.Contains(act.Note, onlyMerge):
			w.failf("%s: parked with a wrong word, ready is %v", j.Task, j.ready())
		}
		if last := lastAgent(j.Attempt); act.Park == model.ParkStopped && j.review != "" && !w.down[ServiceGitHub] && j.PR == nil && j.Change.SHA != "" && last.Outcome == model.AgentDone {
			w.failf("%s: a finished change that only a person can let through goes to the next run", j.Task)
		} else if act.Park == model.ParkReview && !j.ready() {
			w.seen["parked for a review unpublished or unchecked"]++
		}
		if j.ready() && late {
			w.seen["parked ready"]++
		}
		j.State, j.ParkReason, j.Note, j.EndedAt, j.UpdatedAt = model.AttemptParked, act.Park, act.Note, ptr(w.now), w.now
	}
	return true
}

func (w *world) push(j *job) {
	pr := j.PR
	j.HeadSHA, pr.HeadSHA, j.UpdatedAt, pr.UpdatedAt, j.lastOwner = j.Change.SHA, j.Change.SHA, w.now, w.now, "run"
	pr.Conflicting, pr.Dequeued, j.Change.Conflict, j.clash = false, false, false, false
	pr.Checks = nil
	w.startChecks(j)
}

func (w *world) next() {
	l := w.run.Limits
	left := l.BudgetMicros - w.run.SpentMicros - w.run.ReservedMicros
	reason := model.NoAttemptReason("")
	switch {
	case w.run.State != model.RunActive:
		reason = model.NoAttemptNotActive
	case !w.now.Before(l.ExpiresAt):
		reason = model.NoAttemptExpired
	case w.working() >= l.MaxAgents:
		w.failf("asks for a task with every agent at work")
	case left < l.TaskMicros/2:
		w.failf("asks for a task without money")
	case len(w.tasks) == 0:
		reason = model.NoAttemptNoneReady
	}
	if w.down[ServiceModel] {
		w.failf("asks for a task without a model")
	}
	w.lastNext, w.nextAt = reason, w.now
	if reason != "" {
		return
	}
	j := w.tasks[0]
	w.tasks = w.tasks[1:]
	j.StartedAt = w.now
	w.attempts = append(w.attempts, j)
	if !j.early || !l.MayMerge {
		w.startAgent(j, model.AgentBuild)
		return
	}
	at := w.now.Add(-10 * time.Hour)
	j.State, j.UpdatedAt, j.commits, j.base, j.lastOwner = model.AttemptWaiting, w.now, 1, w.main-w.rng.IntN(2), "run"
	j.Change.SHA, j.Change.Pushed, j.HeadSHA, j.PRNumber = "early", true, "early", 100+j.ID
	j.Earlier = &model.EarlierWork{Branch: j.Branch, HeadSHA: "early", PRNumber: j.PRNumber, Finished: true}
	j.PR = &PullRequest{Number: j.PRNumber, HeadSHA: "early", Open: true, ChecksDone: true, UpdatedAt: at, Asked: ptr(""),
		Checks: []Check{{Name: "test", RunID: 1, Attempt: 1, Conclusion: "success", FinishedAt: at}}}
	w.seen["taken up again"]++
	if !w.quiet && w.rng.IntN(4) == 0 {
		j.PR.Asked = []*string{nil, ptr("use the other table")}[w.rng.IntN(2)]
	}
}

// unsure is whether the order, as the runner sees it, holds a change.
func (w *world) unsure(f Facts, j *job) bool {
	i := slices.IndexFunc(f.Attempts, func(a Attempt) bool { return a.ID == j.ID })
	return i >= 0 && newPass(f).order(f.Attempts[i]) != ""
}

// waiting is how many changes wait for their checks or the queue.
func (w *world) waiting() int {
	n := 0
	for _, j := range w.attempts {
		if j.open() && j.launch() == nil && j.PR != nil && j.PR.Open && (j.PR.Queued || !j.PR.ChecksDone) {
			n++
		}
	}
	return n
}

// late is whether the run's time is up.
func (w *world) late() bool { return !w.now.Before(w.run.Limits.ExpiresAt) }

// ready is whether only the merge is missing.
func (j *job) ready() bool {
	pr := j.PR
	return pr != nil && pr.Open && pr.ChecksDone && !pr.Dequeued && !pr.Conflicting && pr.HeadSHA == j.Change.SHA && !pr.ReviewOpen && pr.OtherBase == "" &&
		!slices.ContainsFunc(pr.Checks, func(c Check) bool { return !c.FromQueue && c.Conclusion != "success" })
}

func (j *job) queued() bool { return j.open() && j.PR != nil && j.PR.Queued }

// quietQueue is whether the merge queue must be empty after a pass: the run
// is stopped or an hour past its time, and everything answers.
func (w *world) quietQueue() bool {
	halted := !w.stopAt.IsZero() || !w.now.Before(w.run.Limits.ExpiresAt.Add(time.Hour))
	return halted && !w.down[ServiceGitHub] && !w.down[ServiceWorklode]
}

func (w *world) settled() bool {
	return w.run.State == model.RunEnded && !slices.ContainsFunc(w.attempts, (*job).open)
}

// night runs until the run has ended and nothing is open.
func (w *world) night() {
	defer func() {
		for _, j := range w.attempts {
			if n := len(j.Agents); n > 20 {
				w.failf("%s: %d launches", j.Task, n)
			}
		}
	}()
	for pass := 0; !w.settled(); pass++ {
		w.turn(time.Duration(20+w.rng.IntN(60)) * time.Second)
		f := w.facts()
		acts := Decide(f)
		if pass%8 == 0 {
			if again := Decide(f); !reflect.DeepEqual(acts, again) {
				w.failf("the same facts give %s and %s", shorts(acts), shorts(again))
			}
		}
		var done []Action
		lost := map[int64]bool{}
		for _, act := range acts {
			if act.AttemptID != 0 && lost[act.AttemptID] {
				continue
			}
			if w.do(f, act) {
				done = append(done, act)
			} else {
				lost[act.AttemptID] = true
			}
		}
		w.outages = Remember(f, done)
		if i := slices.IndexFunc(w.attempts, (*job).queued); i >= 0 && len(lost) == 0 && w.quietQueue() {
			w.failf("%s: left in the merge queue of a halted run", w.attempts[i].Task)
		}
		for _, j := range w.attempts {
			if j.queued() && len(lost) == 0 && w.unsure(f, j) && !w.down[ServiceGitHub] && !w.down[ServiceWorklode] {
				w.failf("%s: left in the merge queue before its turn", j.Task)
			}
			if j.queued() && len(lost) == 0 && (j.PR.ReviewOpen || j.PR.OtherBase != "") && !w.down[ServiceGitHub] {
				w.failf("%s: left in the merge queue against the word of a person", j.Task)
			}
		}
		if w.late() && len(lost) == 0 && !w.down[ServiceGitHub] && !w.down[ServiceWorklode] {
			for _, j := range w.attempts {
				if j.open() && j.ready() && !j.PR.Queued && j.State == model.AttemptWaiting && j.UpdatedAt.Before(w.now) && j.launch() == nil && !j.Sandbox.Alive {
					w.failf("%s: ready to merge after the end, and not parked at once", j.Task)
				}
			}
		}

		// What was carried out is not asked for again.
		if !w.now.Before(w.calm) && len(lost) == 0 && len(done) > 0 {
			for _, act := range Decide(w.facts()) {
				if act.Kind != ActNext && slices.ContainsFunc(done, func(d Action) bool { return short(d) == short(act) && d.AttemptID == act.AttemptID }) {
					w.failf("asks again for %d %s", act.AttemptID, short(act))
				}
			}
		}
		end := w.run.Limits.ExpiresAt
		if !w.stopAt.IsZero() {
			end = w.stopAt
		}
		if end.Before(w.calm) {
			end = w.calm
		}
		if w.now.After(end.Add(2 * time.Hour)) {
			w.failf("the run does not end")
		}
	}
	if w.run.ReservedMicros != 0 || w.run.SpentMicros > w.run.Limits.BudgetMicros {
		w.failf("money: %d held, %d spent", w.run.ReservedMicros, w.run.SpentMicros)
	}
}

var (
	nights     = flag.Uint64("nights", 15, "how many random nights TestRandomNights plays")
	firstNight = flag.Uint64("first-night", 0, "the seed of the first of them")
)

func TestRandomNights(t *testing.T) {
	n := *nights
	ends := map[string]int{}
	for i := range n {
		w := newWorld(t, *firstNight+i, false)
		w.night()
		for _, j := range w.attempts {
			ends[string(j.State)+" "+string(j.ParkReason)]++
		}
		for k, v := range w.seen {
			ends["seen: "+k] += v
		}
	}
	t.Log(ends)
	for _, what := range []string{"landed", "stopped", "parked ready", "deployed again", "carried", "merged in order", "taken up again", "updated", "merged on old checks", "held back in the queue"} {
		if n >= 100 && ends["seen: "+what] == 0 {
			t.Errorf("no night had %q, so they do not test it", what)
		}
	}
	for _, why := range []model.ParkReason{model.ParkReview, model.ParkMergeOff, model.ParkChecks, model.ParkConflict, model.ParkCrashed,
		model.ParkTaskBudget, model.ParkBlocked, model.ParkClosed, model.ParkTaken, model.ParkDeploy, model.ParkStopped, model.ParkWaits, model.ParkNoChange, model.ParkOutage} {
		if n >= 1000 && ends["parked "+string(why)] == 0 {
			t.Errorf("no night parked a task as %s, so they do not test it", why)
		}
	}
}

// A night without faults finishes everything a run can finish.
func TestQuietNights(t *testing.T) {
	for seed := range uint64(10) {
		w := newWorld(t, seed, true)
		w.night()
		if len(w.tasks) > 0 {
			w.failf("%d tasks were never started", len(w.tasks))
		}
		for _, j := range w.attempts {
			want := model.ParkReason("")
			switch {
			case j.says == model.AgentBlocked:
				want = model.ParkBlocked
			case j.empty:
				want = model.ParkNoChange
			case j.review != "":
				want = model.ParkReview
			case j.defects > 0: // more than two repairs could mend
				want = model.ParkChecks
			case j.PR != nil && j.PR.Dequeues > maxDequeues:
				want = model.ParkChecks
			}
			if j.ParkReason != want || want == "" && j.State != model.AttemptLanded {
				w.failf("%s ends as %s %s, want %q", j.Task, j.State, j.ParkReason, want)
			}
		}
	}
}

// In a night in which nothing but deploys to dev goes wrong, only what depends
// on a broken one is left. Everything may be left when dev itself is broken, or
// when two deploys failed one after the other.
func TestDeployNights(t *testing.T) {
	seen := map[string]int{}
	for seed := range *nights {
		w := newWorld(t, *firstNight+seed, true)
		w.run.Limits.ExpiresAt = w.now.Add(12 * time.Hour)
		broken := false
		for _, j := range w.tasks {
			j.says, j.empty, j.defects, j.flaky, j.reject, j.badTries = model.AgentDone, false, 0, false, 0, 0
			j.files.Files = slices.DeleteFunc(j.files.Files, func(f DiffFile) bool { return strings.HasPrefix(f.Path, "deploy/") })
			j.review = ReviewReason(j.files)
			switch w.rng.IntN(6) {
			case 0:
				j.badTries = 1 + w.rng.IntN(len(deployWaits))
			case 1:
				j.badTries, j.poison = 99, w.rng.IntN(4) == 0
				broken = broken || j.poison
			}
		}
		w.night()
		undeployed := 0
		for _, j := range w.attempts {
			if j.ParkReason == model.ParkDeploy {
				undeployed++
			}
		}
		for _, j := range w.attempts {
			seen[string(j.State)+" "+string(j.ParkReason)]++
			switch {
			case undeployed > 1 && strings.Contains(j.Note, "until a deploy is confirmed"):
			case strings.Contains(j.Note, "GitHub could not be reached"): // at the end, whatever held it before
			case strings.Contains(j.Note, "while it is tried again"): // the end came during a repeat
			case j.State == model.AttemptLanded, broken, j.ParkReason == model.ParkDeploy:
			case j.ParkReason != model.ParkStopped, !strings.Contains(j.Note, "depend on it"):
				w.failf("%s ends as %s %s: %s", j.Task, j.State, j.ParkReason, j.Note)
			}
		}
		for k, v := range w.seen {
			seen[k] += v
		}
	}
	t.Log(seen)
	for _, what := range []string{"deployed again", "carried", "merged past a failed deploy", "parked deploy", "updated", "merged on old checks", "moved before a merge"} {
		if seen[what] == 0 {
			t.Errorf("no night had %q, so they do not test it", what)
		}
	}
}

// In a night in which nothing goes wrong, everything merges in its order, and
// what can never have its turn is parked for the next run, without waiting for
// the end of the night.
func TestOrderNights(t *testing.T) {
	seen := map[string]int{}
	for seed := range *nights {
		w := newWorld(t, *firstNight+seed, true)
		for _, j := range w.tasks {
			j.says, j.empty, j.defects, j.flaky, j.reject, j.badTries = model.AgentDone, false, 0, false, 0, 0
			j.files.Files = slices.DeleteFunc(j.files.Files, func(f DiffFile) bool { return strings.HasPrefix(f.Path, "deploy/") })
			j.review = ReviewReason(j.files)
		}
		if w.order(); w.outside.Before(w.now.Add(24 * time.Hour)) {
			w.outside = w.now
		}
		w.night()
		// What is on the main branch in the end can free others.
		left := func(j *job) bool { return len(w.holds(j, true)) > 0 }
		last := time.Time{}
		for _, j := range w.attempts {
			seen[string(j.State)+" "+string(j.ParkReason)]++
			switch {
			case j.State == model.AttemptLanded && j.UpdatedAt.After(last):
				last = j.UpdatedAt
			case j.State == model.AttemptLanded:
			case j.ParkReason != model.ParkWaits, !left(j):
				w.failf("%s ends as %s %s: %s", j.Task, j.State, j.ParkReason, j.Note)
			case strings.Contains(j.Note, "in turn"):
				seen["loops"]++
			}
			for _, g := range j.Agents {
				if g.EndedAt != nil && g.EndedAt.After(last) {
					last = *g.EndedAt
				}
			}
			if j.early && len(j.Agents) > 0 {
				w.failf("%s: %d agents for a change that was finished", j.Task, len(j.Agents))
			}
		}
		if len(w.attempts) == 0 || w.run.EndReason != model.RunEndIdle || !last.IsZero() && w.now.Sub(last) > 90*time.Minute {
			w.failf("the run ends as %s, %s after the last agent or merge", w.run.EndReason, w.now.Sub(last))
		}
		for k, v := range w.seen {
			seen[k] += v
		}
	}
	t.Log(seen)
	for _, what := range []string{"merged in order", "taken up again", "parked waits", "loops"} {
		if seen[what] == 0 {
			t.Errorf("no night had %q, so they do not test it", what)
		}
	}
}
