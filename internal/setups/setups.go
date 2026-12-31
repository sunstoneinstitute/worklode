// Package setups recommends the cheapest agent setup that passes, per task
// kind. A setup is agent + model + effort. The evidence is trials: finished
// tasks replayed on several setups and scored by the tests that shipped.
//
// Everything here is a pure function over trials and the owner's settings,
// computed on each read and never stored, so a recommendation cannot lag
// behind the trials it rests on. It never pools task kinds: how a setup does
// on chores says little about bugs, and a pooled number would hide that. A
// kind with no trials gets no recommendation.
package setups

import (
	"cmp"
	"fmt"
	"math"
	"slices"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// Trial is one replay as this package reads it.
type Trial struct {
	Task       string
	Setup      model.Setup
	Outcome    string
	CostMicros int64 // millionths of one unit of Currency
	Currency   string
}

// Policy is what the project's owner decides about one task kind.
type Policy struct {
	// Baseline is the setup every other one is compared with.
	Baseline model.Setup
	// RiskPoints is how many percentage points lower a cheaper setup's pass
	// rate may be. RiskDefault is true when the project sets none itself.
	RiskPoints  float64
	RiskDefault bool
}

// DefaultPolicy is the policy of a project with no settings.
func DefaultPolicy() Policy {
	return Policy{Baseline: model.DefaultBaselineSetup, RiskPoints: model.DefaultSetupRisk, RiskDefault: true}
}

// maxProjected bounds the search for how many tasks would settle a verdict.
// Past it the honest answer is "too close to call", not a number.
const maxProjected = 2000

// Recommend picks the setup for one task kind. trials are that kind's alone.
//
// Another setup is compared with the baseline on the tasks both ran, so a
// setup tried only on easy tasks gains nothing by it. A task neither passed
// says nothing about which is better, so it adds no certainty: a setup must
// not qualify by failing alongside the baseline. It qualifies when it costs less per passing task and lowerBound says it passes at most
// p.RiskPoints fewer percentage points. Of those that qualify, the one with
// the lowest cost per passing task relative to the baseline's on the same
// tasks wins; when every setup ran the same tasks, that is the lowest cost per
// passing task. When none qualifies the baseline stands.
func Recommend(kind string, trials []Trial, p Policy) model.SetupRecommendation {
	rec := model.SetupRecommendation{
		Kind: kind, Status: model.SetupBaseline, Baseline: p.Baseline,
		RiskPoints: p.RiskPoints, RiskDefault: p.RiskDefault,
		Evidence: []model.SetupEvidence{},
	}
	bySetup := map[model.Setup]results{}
	tasks := map[string]bool{}
	for _, t := range trials {
		if bySetup[t.Setup] == nil {
			bySetup[t.Setup] = results{}
		}
		bySetup[t.Setup].add(t)
		tasks[t.Task] = true
	}
	rec.Tasks = len(tasks)
	if len(trials) == 0 {
		rec.Status = model.SetupNone
		rec.Reason = fmt.Sprintf("no trials of %s tasks yet", kind)
		return rec
	}

	margin := p.RiskPoints / 100
	base := bySetup[p.Baseline]
	var ranked []compared
	for setup, r := range bySetup {
		if setup != p.Baseline {
			ranked = append(ranked, compare(setup, r, base, margin))
		}
	}
	slices.SortFunc(ranked, compareRank)
	for _, c := range ranked {
		rec.Evidence = append(rec.Evidence, c.SetupEvidence)
	}

	chosen := p.Baseline
	if len(ranked) > 0 && ranked[0].Verdict == model.EvidencePasses {
		chosen = ranked[0].Setup
		rec.Status = model.SetupCheaper
		rec.Reason = cheaperReason(ranked[0].SetupEvidence)
	} else {
		rec.Reason = baselineReason(kind, base, rec.Evidence, margin)
	}
	rec.Setup = &chosen
	rec.Note = betterNote(rec.Evidence, chosen)
	return rec
}

// taskResult is one setup's trials of one task.
type taskResult struct {
	runs, passed, different int
	micros                  int64
	currency                string // "" once the runs disagree
}

type results map[string]*taskResult

func (r results) add(t Trial) {
	tr := r[t.Task]
	if tr == nil {
		tr = &taskResult{currency: t.Currency}
		r[t.Task] = tr
	}
	tr.runs++
	if model.TrialPassed(t.Outcome) {
		tr.passed++
	}
	if t.Outcome == model.TrialDifferent {
		tr.different++
	}
	tr.micros += t.CostMicros
	if tr.currency != t.Currency {
		tr.currency = ""
	}
}

func (t taskResult) rate() float64 { return float64(t.passed) / float64(t.runs) }

// spend totals the shared tasks' trials on one setup.
type spend struct {
	runs, passed, different int
	micros                  int64
	currency                string
	mixed                   bool
}

func (s *spend) add(t *taskResult) {
	s.runs += t.runs
	s.passed += t.passed
	s.different += t.different
	s.micros += t.micros
	if t.currency == "" || (s.currency != "" && s.currency != t.currency) {
		s.mixed = true
	}
	s.currency = t.currency
}

// perPass is the cost per passing trial in micros; ok is false when none
// passed or the currencies differ.
func (s spend) perPass() (micros float64, ok bool) {
	if s.passed == 0 || s.mixed {
		return 0, false
	}
	return float64(s.micros) / float64(s.passed), true
}

// compared is one setup's evidence plus what ranking needs.
type compared struct {
	model.SetupEvidence
	perPass  float64 // +Inf when unknown
	relative float64 // perPass over the baseline's; +Inf when unknown
}

func compare(setup model.Setup, r, base results, margin float64) compared {
	c := compared{
		SetupEvidence: model.SetupEvidence{Setup: setup, Verdict: model.EvidenceNotComparable},
		perPass:       math.Inf(1), relative: math.Inf(1),
	}
	var mine, theirs spend
	var rate, baseRate, worse, better float64
	for task, t := range r {
		b := base[task]
		if b == nil {
			continue
		}
		c.Tasks++
		if t.passed+b.passed == 0 {
			c.NeitherPassed++
		}
		mine.add(t)
		theirs.add(b)
		rate += t.rate()
		baseRate += b.rate()
		if d := t.rate() - b.rate(); d < 0 {
			worse -= d
		} else {
			better += d
		}
	}
	if c.Tasks == 0 {
		return c
	}
	all, n := float64(c.Tasks), float64(c.Tasks-c.NeitherPassed)
	c.Runs, c.Different = mine.runs, mine.different
	c.PassRate, c.BaselinePassRate = round4(rate/all), round4(baseRate/all)
	stat := 0.0
	c.LowerBound = -1
	if n > 0 {
		stat = score(worse, better, n, -margin)
		c.LowerBound = round4(lowerBound(worse, better, n))
		c.Better = score(worse, better, n, 0) >= z95
	}

	perPass, ok := mine.perPass()
	basePerPass, baseOK := theirs.perPass()
	sameMoney := !mine.mixed && !theirs.mixed && mine.currency == theirs.currency
	if ok {
		c.Currency = mine.currency
		c.CostPerPass = decimal(perPass)
		c.perPass = perPass
	}
	if baseOK && sameMoney {
		c.BaselineCostPerPass = decimal(basePerPass)
		c.Currency = theirs.currency
	}
	cheaper := false
	if ok && sameMoney {
		switch {
		case baseOK && basePerPass > 0:
			saving := round4(1 - perPass/basePerPass)
			c.Saving = &saving
			c.relative = perPass / basePerPass
			cheaper = perPass < basePerPass
		case !baseOK:
			// The baseline passed none of these tasks: any pass is cheaper.
			c.relative = 0
			cheaper = true
		}
	}

	switch {
	case !sameMoney:
		c.Verdict = model.EvidenceNotComparable
	case mine.passed > 0 && !cheaper:
		c.Verdict = model.EvidenceDearer
	case mine.passed > 0 && stat >= z95:
		c.Verdict = model.EvidencePasses
	case stat <= -z95:
		c.Verdict = model.EvidenceFails
	default:
		c.Verdict = model.EvidenceUndecided
		// With no pass on either side, no number of such tasks settles it. The
		// tasks to come are taken to be as often failed by both as these.
		if n > 0 {
			if total, ok := settledAt(worse, better, n, margin); ok {
				more := int(math.Ceil((float64(total) - n) * all / n))
				c.MoreTasks = &more
			}
		}
	}
	return c
}

var verdictOrder = []string{
	model.EvidencePasses, model.EvidenceUndecided, model.EvidenceFails,
	model.EvidenceDearer, model.EvidenceNotComparable,
}

// compareRank orders setups best first: by verdict, then by cost relative to
// the baseline. The name breaks ties so the answer never depends on map order.
func compareRank(a, b compared) int {
	return cmp.Or(
		cmp.Compare(slices.Index(verdictOrder, a.Verdict), slices.Index(verdictOrder, b.Verdict)),
		cmp.Compare(a.relative, b.relative),
		cmp.Compare(a.perPass, b.perPass),
		cmp.Compare(b.PassRate, a.PassRate),
		cmp.Compare(a.Setup.String(), b.Setup.String()),
	)
}

func cheaperReason(e model.SetupEvidence) string {
	s := fmt.Sprintf("passes %s against the baseline's %s on %s", percent(e.PassRate),
		percent(e.BaselinePassRate), sharedTasks(e))
	if e.Saving == nil {
		return s + ", where the baseline passed none"
	}
	return s + fmt.Sprintf(", %s cheaper per passing task", percent(*e.Saving))
}

// baselineReason says in one line why no cheaper setup is recommended and,
// when more trials would change that, about how many.
func baselineReason(kind string, base results, evidence []model.SetupEvidence, margin float64) string {
	if len(base) == 0 {
		return fmt.Sprintf("no %s task has been tried on the baseline, so nothing can be compared with it", kind)
	}
	if len(evidence) == 0 {
		return fmt.Sprintf("only the baseline has been tried on %s tasks", kind)
	}
	e := evidence[0]
	switch e.Verdict {
	case model.EvidenceUndecided:
		e = nearestSettled(evidence)
		s := fmt.Sprintf("no cheaper setup is proven yet: %s", comparison(e))
		if e.MoreTasks == nil {
			return s + "; too close to the limit for more tasks to settle"
		}
		return s + fmt.Sprintf("; about %d more shared %s would settle it", *e.MoreTasks, plural(*e.MoreTasks, "task"))
	case model.EvidenceFails:
		return "every cheaper setup tried passes too few tasks: " + comparison(e)
	case model.EvidenceDearer:
		return "no setup tried costs less per passing task: " + comparison(e)
	default:
		if e.Tasks > 0 {
			return "the trials of the baseline and of other setups were billed in different currencies"
		}
		s := "no task has been tried on both the baseline and another setup"
		if first, ok := settledAt(0, 0, 0, margin); ok {
			s += fmt.Sprintf("; at least %d shared tasks are needed", first)
		}
		return s
	}
}

// nearestSettled is the undecided setup the fewest more tasks would settle, so
// the reason names the trial most worth running. Setups no number of tasks
// settles come last; ties keep the order of evidence.
func nearestSettled(evidence []model.SetupEvidence) model.SetupEvidence {
	best := evidence[0]
	for _, e := range evidence[1:] {
		if e.Verdict == model.EvidenceUndecided && e.MoreTasks != nil &&
			(best.MoreTasks == nil || *e.MoreTasks < *best.MoreTasks) {
			best = e
		}
	}
	return best
}

// betterNote names the setup that clearly passes more often than the baseline,
// when it is not the one recommended. Cost alone never picks it, so a person
// has to weigh it.
func betterNote(evidence []model.SetupEvidence, chosen model.Setup) string {
	var best *model.SetupEvidence
	for i, e := range evidence {
		if e.Better && e.Setup != chosen &&
			(best == nil || e.PassRate-e.BaselinePassRate > best.PassRate-best.BaselinePassRate) {
			best = &evidence[i]
		}
	}
	if best == nil {
		return ""
	}
	s := "the baseline passes clearly fewer tasks than another setup: " + comparison(*best)
	if best.Saving != nil && *best.Saving < 0 {
		s += fmt.Sprintf(", at %s more per passing task", percent(-*best.Saving))
	}
	return s
}

func comparison(e model.SetupEvidence) string {
	return fmt.Sprintf("%s passed %s against %s on %s", e.Setup, percent(e.PassRate),
		percent(e.BaselinePassRate), sharedTasks(e))
}

func percent(share float64) string { return fmt.Sprintf("%.0f%%", share*100) }

func sharedTasks(e model.SetupEvidence) string {
	s := fmt.Sprintf("%d shared %s", e.Tasks, plural(e.Tasks, "task"))
	if e.NeitherPassed > 0 {
		s += fmt.Sprintf(" (neither passed %d)", e.NeitherPassed)
	}
	return s
}

func plural(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}

// decimal renders micros as the six-digit decimal string money travels as.
func decimal(micros float64) string {
	m := int64(math.Round(micros))
	return fmt.Sprintf("%d.%06d", m/1_000_000, m%1_000_000)
}

func round4(f float64) float64 { return math.Round(f*1e4) / 1e4 }
