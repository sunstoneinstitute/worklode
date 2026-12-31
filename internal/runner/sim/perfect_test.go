package sim

import (
	"math/rand/v2"
	"slices"
	"testing"
)

// TestPerfect works a few nights out by hand.
func TestPerfect(t *testing.T) {
	byID := map[string]int{}
	for _, sc := range practice(t) {
		byID[sc.ID] = perfect(sc, reading{})
	}
	for id, want := range map[string]int{
		"quiet": 5, "not-for-agents": 3, "nothing-to-do": 0, "pr-closed": 3, "tight-budget": 4, "stop-night": 0,
		"order-migration": 1, "order-migration-merged": 5, "order-loop": 1, "order-elsewhere": 2, "order-elsewhere-not-deployed": 1, "order-short-night": 3,
	} {
		if byID[id] != want {
			t.Errorf("%s: a perfect night lands %d, want %d", id, byID[id], want)
		}
	}
}

// TestReadings holds every other reading on the right side of the ceiling: B
// asks for more than A, the rest for less, and none allows more than F.
func TestReadings(t *testing.T) {
	for seed := range int64(200) {
		sc := Hard(seed)
		if seed%2 == 1 {
			sc = InOrder(sc, seed)
		}
		a := perfect(sc, reading{})
		var others []int
		for _, r := range otherReadings {
			others = append(others, perfect(sc, r.reading))
		}
		b, c, d, e, f := others[0], others[1], others[2], others[3], others[4]
		if b > a || c < a || d < b || d > c || e < a || f < c || f < e {
			t.Errorf("%s: A lands %d, and B to F %v", sc.ID, a, others)
		}
	}
}

// TestPerfectIsACeiling plans random nights in random orders. No plan lands
// more than the ceiling says, and nearly always one lands as many.
func TestPerfectIsACeiling(t *testing.T) {
	const nights = 300
	reached, short := 0, 0
	for seed := range int64(nights) {
		sc := Random(seed)
		if seed%2 == 1 {
			sc = Hard(seed)
		}
		if seed%3 == 0 {
			sc = InOrder(sc, seed)
		}
		c := newCeiling(sc, reading{})
		most := 0
		r := rand.New(rand.NewPCG(uint64(seed), 1))
		for range 400 {
			most = max(most, c.planned(r.Perm(len(c.jobs))))
		}
		best := perfect(sc, reading{})
		switch {
		case most > best:
			t.Errorf("%s: a plan lands %d, and the ceiling is %d", sc.ID, most, best)
		case most == best:
			reached++
		default:
			short += best - most
		}
	}
	t.Logf("a plan reaches the ceiling in %d of %d nights, and is %d tasks short in the others", reached, nights, short)
	if reached < nights*8/10 {
		t.Errorf("a plan reaches the ceiling in %d of %d nights only", reached, nights)
	}
}

// planned is how many tasks land when agents take the tasks in an order, each
// as soon as it may start, and go back to repairs first.
func (c *ceiling) planned(order []int) int {
	type job struct {
		task   int
		ready  float64
		length float64
		left   int // repairs after this one
	}
	free := make([]float64, int(c.agents))
	landed := map[int]float64{}
	left, count := c.budget, 0
	var waiting []job
	add := func(i int) {
		at := 0.0
		for _, b := range c.jobs[i].blockedBy {
			at = max(at, landed[b])
		}
		waiting = append(waiting, job{i, at, c.jobs[i].work, c.jobs[i].repairs})
	}
	taken := map[int]bool{}
	for {
		for _, i := range order {
			p := c.jobs[i]
			missing := func(b int) bool { _, ok := landed[b]; return !ok }
			// This plan makes a change only when what it deploys after is on main.
			open := !slices.ContainsFunc(p.blockedBy, missing) && !slices.ContainsFunc(p.after, missing)
			// Something waiting keeps the order: a task is added when an
			// agent has nothing else to go to.
			if !taken[i] && open && p.cost <= left && len(waiting) < len(free) {
				taken[i] = true
				left -= p.cost
				add(i)
			}
		}
		if len(waiting) == 0 {
			return count
		}
		slot := slices.Index(free, slices.Min(free))
		first := 0
		for n, j := range waiting {
			if max(j.ready, free[slot]) < max(waiting[first].ready, free[slot]) {
				first = n
			}
		}
		j := waiting[first]
		waiting = slices.Delete(waiting, first, first+1)
		start := max(j.ready, free[slot])
		free[slot] = start + j.length
		if j.left > 0 {
			waiting = append(waiting, job{j.task, free[slot] + c.ci, c.jobs[j.task].repair, j.left - 1})
			continue
		}
		queued := max(c.after(free[slot]+c.ci), c.jobs[j.task].notBefore)
		if merged := c.after(queued + c.ci); queued <= c.queued && merged <= c.merged {
			landed[j.task] = merged
			count++
		}
	}
}
