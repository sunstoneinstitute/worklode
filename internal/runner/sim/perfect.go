package sim

import (
	"math"
	"slices"
	"sort"
)

// perfect is how many tasks a perfect night could have merged: no accidents,
// no waiting, the best order, and the owner's limits kept. It counts what no
// controller can change: a pull request that a person closes, a cost factor
// and a real failure, when they are sure to come before the merge. One that a
// lucky order would have escaped does not count.
//
// Finding the very best order is a hard problem, so this tries a few good ones
// and takes the best. It can be one or two too low on a night with many tasks
// and little money, and is the same for both controllers.
func perfect(sc *Scenario) int {
	jobs := possible(sc)
	best := 0
	for _, less := range []func(a, b *possibleTask) bool{
		func(a, b *possibleTask) bool { return a.cost < b.cost },
		func(a, b *possibleTask) bool { return a.agent < b.agent },
		func(a, b *possibleTask) bool { return a.cost*int64(a.agent+1) < b.cost*int64(b.agent+1) },
		func(a, b *possibleTask) bool { return a.unblocks > b.unblocks },
	} {
		best = max(best, fill(sc, jobs, less))
	}
	return best
}

type possibleTask struct {
	id        string
	blockedBy []string
	cost      int64
	agent     float64 // minutes an agent works
	checks    float64 // minutes of checks before the queue
	unblocks  int
}

// possible is every task a night may finish, with its true needs.
func possible(sc *Scenario) map[string]*possibleTask {
	out := map[string]*possibleTask{}
	for i := range sc.Tasks {
		t := &sc.Tasks[i]
		if !slices.Contains(kindsForAgents(), t.Kind) || t.HumanOnly || t.NeedsDecomposition ||
			t.Assignee != "" || t.Plan == "draft" || needsReview(t.Touches) != "" {
			continue
		}
		p := &possibleTask{id: t.ID, blockedBy: t.BlockedBy}
		repairs, factor, theirs := t.Work.Defects, 1.0, false
		for _, f := range sc.Faults {
			if f.Task != t.ID {
				continue
			}
			sure := certain(&f, sc.CI.Minutes)
			switch f.Kind {
			case PRClosed:
				theirs = theirs || sure
			case CostFactor:
				if sure && slices.Contains([]string{"claimed", "started"}, f.When.Event) {
					factor *= *f.Params.Factor
				}
			case RedCheck:
				if sure && *f.Params.Cause == "real" {
					repairs++
				}
			}
		}
		p.cost = int64(float64(micros(t.Work.CostUSD)+int64(repairs)*micros(t.Work.Repair.CostUSD)) * factor)
		p.agent = math.Max(t.Work.Minutes, 1) + float64(repairs)*math.Max(t.Work.Repair.Minutes, 1)
		p.checks = float64(repairs+1) * sc.CI.Minutes
		if theirs || p.cost > micros(sc.Limits.PerTaskUSD) {
			continue
		}
		out[t.ID] = p
	}
	for _, p := range out {
		for _, b := range p.blockedBy {
			if q := out[b]; q != nil {
				q.unblocks++
			}
		}
	}
	return out
}

// certain reports whether a fault on a task comes before the task merges,
// however well the night goes: on the first of an event every change passes,
// and sooner than the checks and the merge queue can be through.
func certain(f *Fault, ci float64) bool {
	if f.When.Task != f.Task || f.When.Nth > 1 {
		return false
	}
	left := map[string]float64{"claimed": 2 * ci, "started": 2 * ci, "pushed": 2 * ci, "pr_opened": 2 * ci,
		"checks_started": 2 * ci, "checks_green": ci, "queued": ci}
	most, ok := left[f.When.Event]
	return ok && f.When.DelayMin < most
}

// fill takes tasks in an order, each with what blocks it, for as long as the
// money and the time last, and returns how many it took.
func fill(sc *Scenario, all map[string]*possibleTask, less func(a, b *possibleTask) bool) int {
	order := make([]*possibleTask, 0, len(all))
	for _, id := range sortedKeys(all) {
		order = append(order, all[id])
	}
	sort.SliceStable(order, func(i, j int) bool { return less(order[i], order[j]) })
	end := sc.Hours * 60
	for _, f := range sc.Faults {
		if f.Kind == StopNight && f.When.Minute != nil {
			end = min(end, *f.When.Minute)
		}
	}
	var taken []*possibleTask
	budget := micros(sc.Limits.BudgetUSD)
	for _, p := range order {
		group := closure(all, p, taken, nil)
		if group == nil {
			continue
		}
		with := append(slices.Clone(taken), group...)
		var cost int64
		for _, q := range with {
			cost += q.cost
		}
		if cost <= budget && length(sc, with) <= end {
			taken = with
		}
	}
	return len(taken)
}

// closure is p and everything not yet taken that must land before it, first
// things first. nil means p is taken already or can never start.
func closure(all map[string]*possibleTask, p *possibleTask, taken, seen []*possibleTask) []*possibleTask {
	if slices.Contains(taken, p) || slices.Contains(seen, p) {
		return nil
	}
	seen = append(seen, p)
	var out []*possibleTask
	for _, id := range p.blockedBy {
		b := all[id]
		if b == nil {
			return nil
		}
		if slices.Contains(taken, b) || slices.Contains(out, b) {
			continue
		}
		before := closure(all, b, append(slices.Clone(taken), out...), seen)
		if before == nil {
			return nil
		}
		out = append(out, before...)
	}
	return append(out, p)
}

// length is how many minutes the tasks take with the agents allowed, each
// starting as soon as it can. An agent is busy only while it works, and the
// merge queue takes everything at once.
func length(sc *Scenario, tasks []*possibleTask) float64 {
	free := make([]float64, sc.Limits.MaxAgents)
	landed := map[string]float64{}
	end := 0.0
	for _, p := range tasks {
		start := slices.Min(free)
		slot := slices.Index(free, start)
		for _, b := range p.blockedBy {
			start = max(start, landed[b])
		}
		free[slot] = start + p.agent
		landed[p.id] = start + p.agent + p.checks + sc.CI.Minutes
		end = max(end, landed[p.id])
	}
	return end
}
