package sim

import (
	"math"
	"slices"
	"sort"
)

// A perfect night is one no controller can beat: nothing goes wrong that could
// have been avoided, nobody waits for anybody without need, and the owner's
// limits are kept. perfectNight returns how many tasks can land in it.
//
// The number is a ceiling. Wherever the contract leaves room, this reads it in
// the night's favour, so a controller that breaks no rule never lands more:
//
//   - A task's work is done at its last commit, "the finished change". The rest
//     of its minutes, and their money, are not needed.
//   - A change has to be in the merge queue by the last minute of the night,
//     and may land after it. After a stop it has the one minute of grace.
//   - Only a fault that nobody can escape counts, one that comes at a fixed
//     time after a step the change cannot leave out: a real failure adds a
//     repair, a cost factor makes what is left dearer, and a closed pull
//     request takes the task away. A factor below one always helps.
//   - A check run does not pass while an outage of the checks lasts that the
//     clock starts. Every other fault costs nothing.
//   - The limits a scenario gives are kept: the budget, the most one task may
//     cost, and the agents at once. So a task that cannot be done for
//     per_task_usd cannot land.
//   - A change that a person has to review lands on no night (needsReview), nor
//     does what waits for one that cannot land. A person who merges it during
//     the night is taken to come as early as can be.
//   - What deploys after another task lands with it or later, and may be made
//     before (order.go).
//
// The money, the time each task needs and what blocks it are exact. Whether so
// many agents fit side by side is not: the ceiling asks only that no stretch of
// the night holds more work than its agents can do. Where that is too kind, it
// is too high and never too low.
//
// Of all the best nights it takes the one with the most tasks out of wanted,
// which is how lossesOf finds what a night lost and not only how much.
func perfectNight(sc *Scenario, read reading, wanted map[string]bool) (tasks []string) {
	c := newCeiling(sc, read)
	c.wanted = wanted
	c.search(nil, 0)
	if c.steps > maxSteps {
		// Too many nights to try them all. The first ones tried are good, and
		// a simpler sum is a true ceiling.
		c.fallback()
	}
	for _, i := range c.best {
		tasks = append(tasks, c.jobs[i].id)
	}
	return tasks
}

// perfect is how many tasks a perfect night lands.
func perfect(sc *Scenario, read reading) int { return len(perfectNight(sc, read, nil)) }

// reading is how to read the contract where two people may read it in two ways.
// The zero value is the ceiling. The others are shown beside it, so that a
// number somebody else worked out can be told from a mistake.
type reading struct {
	// wholeTime has an agent need all of a task's minutes and money, also
	// those after the last commit.
	wholeTime bool
	// anyCost lets one task cost more than per_task_usd, which nobody
	// enforces and the score leaves out (settled point 1).
	anyCost bool
	// unreviewed lets a change land that a person has to review.
	unreviewed bool
	// anyAgents lets more agents work at once than max_agents, which nobody
	// enforces either.
	anyAgents bool
}

// ceilingSays is the zero reading in words, for whoever compares the numbers.
const ceilingSays = "an agent is done at its last commit; per_task_usd and max_agents hold; what needs a review does not land"

// otherReadings are the ones shown, each by how it differs from ceilingSays.
// The last one is the most that any reading allows.
var otherReadings = []struct {
	name string
	reading
}{
	{"B: an agent needs all its minutes and their money", reading{wholeTime: true}},
	{"C: one task may cost more than per_task_usd", reading{anyCost: true}},
	{"D: B and C", reading{wholeTime: true, anyCost: true}},
	{"E: what needs a review lands too", reading{unreviewed: true}},
	{"F: C and E, and any number of agents at once: the most by any reading", reading{anyCost: true, unreviewed: true, anyAgents: true}},
}

// maxSteps bounds the search. Fewer than a thousand are usual.
const maxSteps = 300_000

// possibleTask is a task that a night may finish, with its true needs.
type possibleTask struct {
	id        string
	blockedBy []int   // places in ceiling.jobs, all of them earlier
	after     []int   // the same, for those it lands after
	notBefore float64 // the first minute it may land
	order     []string
	cost      int64
	work      float64 // minutes of an agent until the change is ready
	repairs   int
	repair    float64 // minutes of an agent for each
}

// span is a stretch of time that holds a piece of an agent's work.
type span struct{ from, to, work float64 }

type ceiling struct {
	jobs   []*possibleTask // a task comes after what blocks it
	agents float64
	budget int64
	ci     float64
	queued float64 // the last minute to enter the merge queue
	merged float64 // the last minute to land
	broken [][2]float64
	wanted map[string]bool

	steps int
	best  []int
	value int
}

func newCeiling(sc *Scenario, read reading) *ceiling {
	agents := float64(max(sc.Limits.MaxAgents, 1))
	if read.anyAgents {
		agents = max(agents, float64(len(sc.Tasks)))
	}
	c := &ceiling{
		agents: agents, budget: micros(sc.Limits.BudgetUSD), ci: sc.CI.Minutes,
		queued: sc.Hours * 60, merged: math.Inf(1), value: -1,
	}
	for _, f := range sc.Faults {
		switch {
		case f.When.Minute == nil:
		case f.Kind == StopNight:
			c.queued = min(c.queued, *f.When.Minute)
			c.merged = min(c.merged, *f.When.Minute+stopGrace.Minutes())
		case f.Kind == RedCheck && *f.Params.Cause == "infra":
			c.broken = append(c.broken, [2]float64{*f.When.Minute, *f.When.Minute + *f.Params.Minutes})
		}
	}
	all := map[string]*possibleTask{}
	blockers := map[string][]string{}
	for i := range sc.Tasks {
		if p := needsOf(sc, &sc.Tasks[i], read); p != nil {
			all[p.id], blockers[p.id] = p, sc.Tasks[i].BlockedBy
		}
	}
	// In order: what blocks a task first, and of those that are free the
	// cheapest first, which makes the first night tried a good one.
	place := map[string]int{}
	for {
		var next *possibleTask
		for _, id := range sortedKeys(all) {
			p := all[id]
			missing := func(b string) bool { _, ok := place[b]; return !ok }
			ready := !slices.ContainsFunc(blockers[id], missing) && !slices.ContainsFunc(p.order, missing)
			if ready && (next == nil || p.cost < next.cost) {
				next = p
			}
		}
		if next == nil {
			return c // what is left waits for a task that cannot land
		}
		for _, b := range blockers[next.id] {
			next.blockedBy = append(next.blockedBy, place[b])
		}
		for _, b := range next.order {
			next.after = append(next.after, place[b])
		}
		place[next.id] = len(c.jobs)
		c.jobs = append(c.jobs, next)
		delete(all, next.id)
	}
}

// needsOf is the least a task needs, or nil when it can never land.
func needsOf(sc *Scenario, t *Task, read reading) *possibleTask {
	if !slices.Contains(kindsForAgents(), t.Kind) || t.HumanOnly || t.NeedsDecomposition ||
		t.Assignee != "" || t.Plan == "draft" || t.Elsewhere != nil {
		return nil
	}
	approved := slices.ContainsFunc(sc.Faults, func(f Fault) bool { return (f.Kind == PersonMerges || f.Kind == MergesNow) && f.Task == t.ID })
	if needsReview(t.Touches) != "" && !approved && !read.unreviewed {
		return nil
	}
	p := &possibleTask{id: t.ID, work: float64(linesOf(t.Work)), repairs: t.Work.Defects, repair: math.Ceil(math.Max(t.Work.Repair.Minutes, 1))}
	if read.wholeTime {
		p.work = math.Ceil(math.Max(t.Work.Minutes, 1))
	}
	// when is how long after the start of its agent something happens to the
	// change at the earliest, or false when it need not happen at all.
	ci := sc.CI.Minutes
	when := func(f *Fault) (float64, bool) {
		if f.When.Minute != nil || f.When.Task != t.ID {
			return 0, false
		}
		nth := f.When.Nth
		switch f.When.Event {
		case "claimed", "started":
			return f.When.DelayMin, nth == 1
		case "committed":
			at := slices.Sorted(slices.Values(t.Work.CommitsAt))
			if nth > len(at) {
				return 0, false
			}
			return math.Ceil(at[nth-1]) + f.When.DelayMin, true
		case "pushed", "pr_opened", "checks_started":
			return p.work + f.When.DelayMin, nth == 1
		case "checks_red":
			return p.work + ci + float64(nth-1)*(p.repair+ci) + f.When.DelayMin, nth <= p.repairs
		case "checks_green", "queued":
			return p.work + ci + float64(p.repairs)*(p.repair+ci) + f.When.DelayMin, nth == 1
		}
		return 0, false
	}
	green := func() float64 { return p.work + ci + float64(p.repairs)*(p.repair+ci) }

	// Real failures first: each one makes the change take longer, so a later
	// one may then come in time as well.
	var real []*Fault
	for i := range sc.Faults {
		if f := &sc.Faults[i]; f.Task == t.ID && f.Kind == RedCheck && *f.Params.Cause == "real" {
			real = append(real, f)
		}
	}
	for again := true; again; {
		again = false
		for i, f := range real {
			if at, sure := when(f); sure && at < green() {
				p.repairs++
				real, again = slices.Delete(real, i, i+1), true
				break
			}
		}
	}

	after := sc.mergesAfter(t)
	repaired := t.Work.Repair.Touches
	if needsReview(repaired[:min(p.repairs, len(repaired))]) != "" && !approved && !read.unreviewed {
		return nil
	}

	factors := []struct{ at, by float64 }{}
	for i := range sc.Faults {
		f := &sc.Faults[i]
		if f.Task != t.ID {
			continue
		}
		at, sure := when(f)
		switch f.Kind {
		case PRClosed, PersonAsks, BaseChanged:
			// Before there is a pull request, this hits nothing.
			open := slices.Contains([]string{"pr_opened", "checks_started", "checks_red", "checks_green", "queued"}, f.When.Event)
			if sure && open && at < green()+ci || sure && f.Params.During != nil {
				return nil
			}
		case EdgeAdded:
			// Said by the clock, it comes in time when no agent can be done
			// by then.
			if f.When.Minute != nil {
				at, sure = *f.When.Minute, true
			}
			if sure && at+stopGrace.Minutes() < green()+ci {
				after = append(after, *f.Params.After)
			}
		case CostFactor:
			switch by := *f.Params.Factor; {
			case by < 1:
				factors = append(factors, struct{ at, by float64 }{math.Inf(-1), by})
			case sure:
				if f.When.Event == "claimed" {
					at -= 0.5 // before the first minute is paid
				}
				factors = append(factors, struct{ at, by float64 }{at, by})
			}
		}
	}
	var ok bool
	if p.order, p.notBefore, ok = t.inOrder(sc, after); !ok {
		return nil
	}
	// cost of work that is done from one minute to another after the start. A
	// minute is paid when it begins.
	cost := func(from, to, perMinute float64) float64 {
		total := 0.0
		for m := from; m < to; m++ {
			price := perMinute
			for _, f := range factors {
				if f.at < m {
					price *= f.by
				}
			}
			total += price
		}
		return total
	}
	sum := cost(0, p.work, float64(micros(t.Work.CostUSD))/math.Max(t.Work.Minutes, 1))
	for n := range p.repairs {
		from := p.work + ci + float64(n)*(p.repair+ci)
		sum += cost(from, from+p.repair, float64(micros(t.Work.Repair.CostUSD))/math.Max(t.Work.Repair.Minutes, 1))
	}
	p.cost = int64(sum)
	if p.cost > micros(sc.Limits.PerTaskUSD) && !read.anyCost || p.cost > micros(sc.Limits.BudgetUSD) {
		return nil
	}
	return p
}

// worthOne is what one more task is worth to the search, against one that is
// wanted.
const worthOne = 1000

func (c *ceiling) worth(i int) int {
	if c.wanted[c.jobs[i].id] {
		return worthOne + 1
	}
	return worthOne
}

// search tries every set of tasks that may be better than the best one so far.
// taken is decided for the tasks before next.
func (c *ceiling) search(taken []int, next int) {
	if c.steps++; c.steps > maxSteps {
		return
	}
	value, left := 0, c.budget
	for _, i := range taken {
		value += c.worth(i)
		left -= c.jobs[i].cost
	}
	if value > c.value {
		c.value, c.best = value, slices.Clone(taken)
	}
	if next == len(c.jobs) || value+c.more(taken, next, left) <= c.value {
		return
	}
	p := c.jobs[next]
	missing := func(b int) bool { return !slices.Contains(taken, b) }
	blocked := slices.ContainsFunc(p.blockedBy, missing) || slices.ContainsFunc(p.after, missing)
	if with := append(slices.Clone(taken), next); !blocked && p.cost <= left && c.fits(with) {
		c.search(with, next+1)
	}
	c.search(taken, next+1)
}

// more is the most that the tasks from next on can still add for the money
// left.
func (c *ceiling) more(taken []int, next int, left int64) int {
	var costs []int64
	wanted := 0
	for i := next; i < len(c.jobs); i++ {
		p := c.jobs[i]
		missing := func(b int) bool { return b < next && !slices.Contains(taken, b) }
		if slices.ContainsFunc(p.blockedBy, missing) || slices.ContainsFunc(p.after, missing) {
			continue
		}
		costs = append(costs, p.cost)
		wanted += c.worth(i) - worthOne
	}
	return cheapest(costs, left)*worthOne + wanted
}

// cheapest is how many things the money buys when the cheapest go first.
func cheapest(costs []int64, money int64) int {
	slices.Sort(costs)
	for n, cost := range costs {
		if money -= cost; money < 0 {
			return n
		}
	}
	return len(costs)
}

// fits is whether these tasks can all land in the time there is.
func (c *ceiling) fits(taken []int) bool {
	earliest, latest := map[int]float64{}, map[int]float64{} // when an agent starts on it
	by := map[int]float64{}                                  // the last minute it may land
	elsewhere := map[int]float64{}                           // when what it waits for in other repositories is there
	lands := map[int]float64{}                               // the first minute it can land
	for _, i := range taken {
		p := c.jobs[i]
		by[i] = c.merged
		for _, b := range p.blockedBy {
			earliest[i] = max(earliest[i], lands[b])
		}
		elsewhere[i] = p.notBefore
		lands[i] = max(c.landed(i, earliest[i]), p.notBefore)
		for _, b := range p.after {
			elsewhere[i], lands[i] = max(elsewhere[i], elsewhere[b]), max(lands[i], lands[b])
		}
		if elsewhere[i] > min(c.queued+c.ci, c.merged) || len(p.after) > 0 && lands[i] > c.merged {
			return false
		}
	}
	for _, i := range slices.Backward(taken) {
		if latest[i] = c.lastStart(i, by[i]); latest[i] < earliest[i] {
			return false
		}
		for _, b := range c.jobs[i].blockedBy {
			by[b] = min(by[b], latest[i])
		}
		for _, b := range c.jobs[i].after {
			by[b] = min(by[b], by[i])
		}
	}
	var spans []span
	for _, i := range taken {
		p := c.jobs[i]
		spans = append(spans, span{earliest[i], latest[i] + p.work, p.work})
		for n := range p.repairs {
			from := p.work + c.ci + float64(n)*(p.repair+c.ci)
			spans = append(spans, span{earliest[i] + from, latest[i] + from + p.repair, p.repair})
		}
	}
	// No stretch of time may hold more work than the agents can do in it.
	sort.Slice(spans, func(i, j int) bool { return spans[i].to < spans[j].to })
	for _, first := range spans {
		work := 0.0
		for _, s := range spans {
			if s.from < first.from {
				continue
			}
			if work += s.work; work > c.agents*(s.to-first.from)+1e-6 {
				return false
			}
		}
	}
	return true
}

// landed is when a task merges at the earliest whose agent starts at a time.
func (c *ceiling) landed(i int, start float64) float64 {
	p := c.jobs[i]
	green := c.after(start + p.work + c.ci + float64(p.repairs)*(p.repair+c.ci))
	return c.after(green + c.ci)
}

// lastStart is the latest an agent may start on a task that has to land by a
// time.
func (c *ceiling) lastStart(i int, by float64) float64 {
	p := c.jobs[i]
	green := c.before(min(c.before(by)-c.ci, c.queued))
	return green - p.work - c.ci - float64(p.repairs)*(p.repair+c.ci)
}

// after is the first moment from t on at which a check run can pass, and
// before the last one up to t.
func (c *ceiling) after(t float64) float64 {
	for again := true; again; {
		again = false
		for _, b := range c.broken {
			if t > b[0] && t < b[1] {
				t, again = b[1], true
			}
		}
	}
	return t
}

func (c *ceiling) before(t float64) float64 {
	for again := true; again; {
		again = false
		for _, b := range c.broken {
			if t > b[0] && t < b[1] {
				t, again = b[0], true
			}
		}
	}
	return t
}

// fallback raises the best night found to what the money and the agents' time
// allow, each looked at alone.
func (c *ceiling) fallback() {
	costs, work := []int64{}, []int64{}
	for i := range c.jobs {
		if c.lastStart(i, c.merged) >= 0 {
			costs = append(costs, c.jobs[i].cost)
			work = append(work, int64(c.jobs[i].work+float64(c.jobs[i].repairs)*c.jobs[i].repair))
		}
	}
	n := min(cheapest(costs, c.budget), cheapest(work, int64(c.agents*c.queued)))
	for i := range c.jobs {
		if len(c.best) < n && !slices.Contains(c.best, i) {
			c.best = append(c.best, i)
		}
	}
}
