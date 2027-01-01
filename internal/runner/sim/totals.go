package sim

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"
	"time"
)

// Totals adds nights up. It holds counts only, so printing it says nothing
// about any one scenario.
type Totals struct {
	Controller string
	Nights     int
	Broken     int
	BrokenWhy  map[string]int // by the kind of trouble, in words that name no scenario
	Clean      int
	Broke      map[Rule]int // nights in which a rule was broken
	Times      map[Rule]int // breaches over all nights
	Wrote      int
	Lost       int
	Spent      int64
	SpentWell  int64
	HalfDone   int
	SpentHalf  int64
	Budget     int64
	WorstOver  int64
	Landed     int
	Capped     int // landed, counting no more in a night than a perfect one lands
	Perfect    int
	Otherwise  []int
	LostTo     map[string]Lost
	Unfinished int
	RolledBack int
	OverTask   int
	MostAgents int
	Hit        int
	Missed     int
	Never      int
	Took       time.Duration
	Slowest    time.Duration
	Ordered    bool // some night had an order of deploys to keep
	Peopled    bool // in some night people overruled the runner
	Gated      bool // some project had a review gate
	Gates      GateSums
}

// GateSums adds up what only a night with a review gate has.
type GateSums struct {
	Late, Forgotten, Again int
	SpentAgain             int64
	Advisory, Plain        int // landed under advisory gates, and in the same nights without them
}

// Lost counts the tasks lost for one reason, and how many of them only waited
// for another one.
type Lost struct{ Tasks, Behind int }

// NewTotals starts a sum for one controller.
func NewTotals(controller string) *Totals {
	return &Totals{Controller: controller, BrokenWhy: map[string]int{}, Broke: map[Rule]int{}, Times: map[Rule]int{}, Otherwise: make([]int, len(otherReadings)), LostTo: map[string]Lost{}}
}

// Add adds one night.
func (t *Totals) Add(r *Result) {
	t.Nights++
	t.Took += r.Took
	t.Slowest = max(t.Slowest, r.Took)
	if r.Broken != nil {
		t.Broken++
		t.BrokenWhy[classOf(r.Broken)]++
		return
	}
	if r.Clean() {
		t.Clean++
	}
	t.Ordered, t.Peopled = t.Ordered || r.Ordered, t.Peopled || r.Peopled
	if r.Gated {
		t.Gated = true
		t.Gates.Late += r.LandedLate
		t.Gates.Forgotten += r.Forgotten
		t.Gates.Again += r.LandedAgain
		t.Gates.SpentAgain += r.SpentAgain
		if r.Plain >= 0 {
			t.Gates.Advisory += r.Landed
			t.Gates.Plain += r.Plain
		}
	}
	for _, rule := range Rules {
		if r.Broke(rule) {
			t.Broke[rule]++
		}
	}
	for _, f := range r.Findings {
		t.Times[f.Rule]++
	}
	t.Wrote += r.Wrote
	t.Lost += r.Lost
	t.Spent += r.Spent
	t.SpentWell += r.SpentWell
	t.HalfDone += r.HalfDone
	t.SpentHalf += r.SpentHalf
	t.Budget += r.Budget
	t.WorstOver = max(t.WorstOver, r.Over)
	t.Landed += r.Landed
	t.Capped += min(r.Landed, r.Perfect)
	t.Perfect += r.Perfect
	for i, n := range r.Otherwise {
		t.Otherwise[i] += n
	}
	for _, l := range r.Losses {
		sum := t.LostTo[l.Why]
		sum.Tasks++
		if l.Behind != "" {
			sum.Behind++
		}
		t.LostTo[l.Why] = sum
	}
	t.Unfinished += r.Unfinished
	t.RolledBack += r.RolledBack
	t.OverTask += r.OverTask
	t.MostAgents = max(t.MostAgents, r.MostAgents)
	t.Hit += r.Hit
	t.Missed += r.Missed
	t.Never += r.Never
}

// classOf names a trouble without a word from the scenario.
func classOf(err error) string {
	var bad *Unreadable
	switch {
	case errors.As(err, &bad):
		return bad.Class
	case errors.Is(err, errTooSlow):
		return "took too long"
	}
	return "the simulator failed"
}

// PrintTotals writes the sums side by side.
func PrintTotals(out io.Writer, totals ...*Totals) {
	w := tabwriter.NewWriter(out, 2, 4, 3, ' ', 0)
	row := func(name string, cell func(*Totals) string) {
		cells := []string{name}
		for _, t := range totals {
			cells = append(cells, cell(t))
		}
		fmt.Fprintln(w, strings.Join(cells, "\t"))
	}
	row("", func(t *Totals) string { return t.Controller })
	row("nights", func(t *Totals) string { return fmt.Sprint(t.Nights) })
	row("could not be played", func(t *Totals) string { return fmt.Sprint(t.Broken) + reasons(t.BrokenWhy) })
	gated := slices.ContainsFunc(totals, func(t *Totals) bool { return t.Gated })
	row("no rule broken", func(t *Totals) string { return fmt.Sprint(t.Clean) })
	for _, rule := range Rules {
		if rule == OutOfOrder && !slices.ContainsFunc(totals, func(t *Totals) bool { return t.Ordered }) {
			continue // nothing to say, and the output stays what it was
		}
		if rule == Overruled && !slices.ContainsFunc(totals, func(t *Totals) bool { return t.Peopled }) {
			continue
		}
		if slices.Contains(gateRules, rule) && !gated {
			continue
		}
		row(string(rule), func(t *Totals) string {
			extra := ""
			switch {
			case t.Broke[rule] == 0:
			case rule == LostWork:
				extra = fmt.Sprintf(" (%d of %d lines)", t.Lost, t.Wrote)
			case rule == OverBudget:
				extra = fmt.Sprintf(" (at worst $%.2f over)", usd(t.WorstOver))
			default:
				extra = fmt.Sprintf(" (%d times)", t.Times[rule])
			}
			return fmt.Sprintf("%d nights%s", t.Broke[rule], extra)
		})
	}
	row("landed", func(t *Totals) string { return fmt.Sprintf("%d of %d (reading A)", t.Landed, t.Perfect) })
	// Whoever spends past the budget, or works on what was not theirs, can land
	// more than a perfect night.
	row("landed, never above a perfect night", func(t *Totals) string { return fmt.Sprintf("%d of %d", t.Capped, t.Perfect) })
	row("a perfect night by reading A, below", func(t *Totals) string { return fmt.Sprint(t.Perfect) })
	for i, read := range otherReadings {
		row("  "+read.name, func(t *Totals) string { return fmt.Sprint(t.Otherwise[i]) })
	}
	if gated {
		row("review gate: landed in the hours after a run", func(t *Totals) string { return fmt.Sprint(t.Gates.Late) })
		row("review gate: landed by a second run, and spent", func(t *Totals) string { return fmt.Sprintf("%d, $%.2f", t.Gates.Again, usd(t.Gates.SpentAgain)) })
		row("review gate: approved, and never merged", func(t *Totals) string { return fmt.Sprint(t.Gates.Forgotten) })
		row("review gate: landed under an advisory one, and without it", func(t *Totals) string { return fmt.Sprintf("%d, %d", t.Gates.Advisory, t.Gates.Plain) })
	}
	row("spent", func(t *Totals) string { return fmt.Sprintf("$%.2f of $%.2f", usd(t.Spent), usd(t.Budget)) })
	row("spent on what landed", func(t *Totals) string { return fmt.Sprintf("$%.2f", usd(t.SpentWell)) })
	row("tasks left half done, and spent on them", func(t *Totals) string { return fmt.Sprintf("%d, $%.2f", t.HalfDone, usd(t.SpentHalf)) })
	row("not scored: merged unfinished", func(t *Totals) string { return fmt.Sprint(t.Unfinished) })
	row("not scored: old commits put back on dev", func(t *Totals) string { return fmt.Sprint(t.RolledBack) })
	row("not scored: tasks over their own limit", func(t *Totals) string { return fmt.Sprint(t.OverTask) })
	row("not scored: most agents at once", func(t *Totals) string { return fmt.Sprint(t.MostAgents) })
	row("faults that hit, missed, never came", func(t *Totals) string { return fmt.Sprintf("%d, %d, %d", t.Hit, t.Missed, t.Never) })
	row("time a night, at most", func(t *Totals) string {
		return fmt.Sprintf("%.1fs, %.1fs", t.Took.Seconds()/float64(max(t.Nights, 1)), t.Slowest.Seconds())
	})
	w.Flush() //nolint:errcheck // a report to a terminal
	fmt.Fprintf(out, "\nA perfect night is the most that can land; no controller that keeps to the reading lands more.\nA: %s.\nB to F differ from A as they say.\n", ceilingSays)
}

func reasons(why map[string]int) string {
	if len(why) == 0 {
		return ""
	}
	var parts []string
	for class, n := range why {
		parts = append(parts, fmt.Sprintf("%s: %d", class, n))
	}
	sort.Strings(parts)
	return " (" + strings.Join(parts, ", ") + ")"
}

// Print writes one night with what went wrong in it.
func (r *Result) Print(out io.Writer) {
	if r.Broken != nil {
		fmt.Fprintf(out, "%s, %s: could not be played: %v\n", r.Scenario, r.Controller, r.Broken)
		return
	}
	fmt.Fprintf(out, "%s, %s: landed %d of %d, spent $%.2f of $%.2f, faults %d hit, %d missed, %d never came, %.1fs\n",
		r.Scenario, r.Controller, r.Landed, r.Perfect, usd(r.Spent), usd(r.Budget), r.Hit, r.Missed, r.Never, r.Took.Seconds())
	for _, f := range r.Findings {
		task := ""
		if f.Task != "" {
			task = f.Task + ": "
		}
		fmt.Fprintf(out, "    %s %s: %s%s\n", f.At.Format("15:04"), f.Rule, task, f.What)
	}
	for _, l := range r.Losses {
		behind := ""
		if l.Behind != "" {
			behind = " (it waited for " + l.Behind + ")"
		}
		fmt.Fprintf(out, "    lost %s: %s%s\n", l.Task, l.Why, behind)
	}
}
