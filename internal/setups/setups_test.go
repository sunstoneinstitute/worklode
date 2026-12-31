package setups

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// Setup names here are placeholders, so no fixture reads as a finding.
var (
	baseSetup   = model.Setup{Agent: "claude-code", Model: "model-base", Effort: "high"}
	cheapSetup  = model.Setup{Agent: "claude-code", Model: "model-cheap", Effort: "low"}
	midSetup    = model.Setup{Agent: "claude-code", Model: "model-mid", Effort: "medium"}
	dearSetup   = model.Setup{Agent: "codex", Model: "model-dear", Effort: "high"}
	testPolicy  = Policy{Baseline: baseSetup, RiskPoints: 10}
	oneCurrency = "USD"
)

// runsOf gives n tasks T0… one trial each on setup, at cost each, where the
// outcome of task i is outcome(i).
func runsOf(setup model.Setup, n int, dollars float64, outcome func(i int) string) []Trial {
	out := make([]Trial, n)
	for i := range out {
		out[i] = Trial{Task: fmt.Sprintf("T%d", i), Setup: setup, Outcome: outcome(i),
			CostMicros: int64(dollars * 1e6), Currency: oneCurrency}
	}
	return out
}

func allPass(int) string { return model.TrialPass }

// failing fails the tasks from..to-1 and passes the others.
func failing(from, to int) func(int) string {
	return func(i int) string {
		if i >= from && i < to {
			return model.TrialWrong
		}
		return model.TrialPass
	}
}

func join(parts ...[]Trial) []Trial {
	var out []Trial
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func evidenceFor(t *testing.T, rec model.SetupRecommendation, s model.Setup) model.SetupEvidence {
	t.Helper()
	for _, e := range rec.Evidence {
		if e.Setup == s {
			return e
		}
	}
	t.Fatalf("no evidence for %s in %+v", s, rec.Evidence)
	return model.SetupEvidence{}
}

func TestRecommendNoTrials(t *testing.T) {
	rec := Recommend("bug", nil, DefaultPolicy())
	if rec.Status != model.SetupNone || rec.Setup != nil {
		t.Errorf("no trials: got %s %v, want none and no setup", rec.Status, rec.Setup)
	}
	if rec.RiskPoints != 10 || !rec.RiskDefault {
		t.Errorf("risk = %v, default %v; want 10, true", rec.RiskPoints, rec.RiskDefault)
	}
}

// TestRecommendAllPass pins how many clean shared tasks a 10 point limit
// takes: 25, and one less is not enough.
func TestRecommendAllPass(t *testing.T) {
	for _, c := range []struct {
		n      int
		status string
		more   int
	}{{1, model.SetupBaseline, 24}, {10, model.SetupBaseline, 15}, {24, model.SetupBaseline, 1}, {25, model.SetupCheaper, 0}} {
		rec := Recommend("bug", join(runsOf(baseSetup, c.n, 4, allPass), runsOf(cheapSetup, c.n, 1, allPass)), testPolicy)
		if rec.Status != c.status {
			t.Errorf("n=%d: status %s, want %s (%s)", c.n, rec.Status, c.status, rec.Reason)
			continue
		}
		e := rec.Evidence[0]
		if c.status == model.SetupBaseline {
			if *rec.Setup != baseSetup {
				t.Errorf("n=%d: recommended %s, want the baseline", c.n, rec.Setup)
			}
			if e.MoreTasks == nil || *e.MoreTasks != c.more {
				t.Errorf("n=%d: more tasks = %v, want %d", c.n, e.MoreTasks, c.more)
			}
			if want := fmt.Sprintf("about %d more shared task", c.more); !strings.Contains(rec.Reason, want) {
				t.Errorf("n=%d: reason %q lacks %q", c.n, rec.Reason, want)
			}
			continue
		}
		if *rec.Setup != cheapSetup || rec.Chosen() == nil || *rec.Chosen().Saving != 0.75 {
			t.Errorf("n=%d: got %s saving %v, want %s saving 0.75", c.n, rec.Setup, e.Saving, cheapSetup)
		}
		if e.CostPerPass != "1.000000" || e.BaselineCostPerPass != "4.000000" || e.Currency != "USD" {
			t.Errorf("n=%d: cost per pass %s vs %s %s", c.n, e.CostPerPass, e.BaselineCostPerPass, e.Currency)
		}
		if strings.Contains(rec.Reason, "\n") {
			t.Errorf("reason is not one line: %q", rec.Reason)
		}
	}
}

func TestRecommendNoOverlap(t *testing.T) {
	other := runsOf(cheapSetup, 40, 1, allPass)
	for i := range other {
		other[i].Task = "U" + other[i].Task
	}
	rec := Recommend("bug", join(runsOf(baseSetup, 40, 4, allPass), other), testPolicy)
	if rec.Status != model.SetupBaseline || *rec.Setup != baseSetup {
		t.Fatalf("no shared task: got %s %s, want the baseline", rec.Status, rec.Setup)
	}
	e := rec.Evidence[0]
	if e.Verdict != model.EvidenceNotComparable || e.Tasks != 0 || e.Saving != nil {
		t.Errorf("evidence = %+v, want not_comparable on 0 tasks", e)
	}
	if !strings.Contains(rec.Reason, "at least 25 shared tasks") {
		t.Errorf("reason %q does not say how many shared tasks are needed", rec.Reason)
	}
	if rec.Tasks != 80 {
		t.Errorf("tasks = %d, want 80", rec.Tasks)
	}
}

func TestRecommendWithoutBaselineTrials(t *testing.T) {
	rec := Recommend("bug", runsOf(cheapSetup, 60, 1, allPass), testPolicy)
	if rec.Status != model.SetupBaseline || *rec.Setup != baseSetup ||
		!strings.Contains(rec.Reason, "no bug task has been tried on the baseline") {
		t.Errorf("got %s %s %q", rec.Status, rec.Setup, rec.Reason)
	}
	rec = Recommend("bug", runsOf(baseSetup, 60, 1, allPass), testPolicy)
	if rec.Status != model.SetupBaseline || !strings.Contains(rec.Reason, "only the baseline") {
		t.Errorf("got %s %q", rec.Status, rec.Reason)
	}
}

// TestRecommendPairsOnSharedTasks: the cheap setup's extra, easier tasks must
// not lift its pass rate or lower its cost.
func TestRecommendPairsOnSharedTasks(t *testing.T) {
	extra := runsOf(cheapSetup, 200, 0.01, allPass)
	for i := range extra {
		extra[i].Task = "EASY" + extra[i].Task
	}
	rec := Recommend("bug", join(
		runsOf(baseSetup, 40, 4, allPass),
		runsOf(cheapSetup, 40, 1, failing(0, 20)),
		extra), testPolicy)
	e := evidenceFor(t, rec, cheapSetup)
	if e.Tasks != 40 || e.PassRate != 0.5 || e.BaselinePassRate != 1 || e.CostPerPass != "2.000000" {
		t.Errorf("evidence = %+v, want 40 shared tasks, 50%% against 100%%, 2.00 per pass", e)
	}
	if e.Verdict != model.EvidenceFails || rec.Status != model.SetupBaseline {
		t.Errorf("verdict %s status %s, want fails and the baseline", e.Verdict, rec.Status)
	}
	if !strings.Contains(rec.Reason, "passes too few tasks") {
		t.Errorf("reason = %q", rec.Reason)
	}
}

func TestRecommendOutcomes(t *testing.T) {
	cheap := func(i int) string {
		switch {
		case i < 10:
			return model.TrialDifferent
		case i == 10:
			return model.TrialCapped
		}
		return model.TrialPass
	}
	rec := Recommend("bug", join(runsOf(baseSetup, 100, 4, allPass), runsOf(cheapSetup, 100, 1, cheap)), testPolicy)
	e := evidenceFor(t, rec, cheapSetup)
	if e.PassRate != 0.99 || e.Different != 10 {
		t.Errorf("pass rate %v with %d different, want 0.99 with 10: different counts as passed, capped does not", e.PassRate, e.Different)
	}
	if rec.Status != model.SetupCheaper {
		t.Errorf("status = %s (%s)", rec.Status, rec.Reason)
	}
}

func TestRecommendPicksLowestCostPerPass(t *testing.T) {
	// mid is dearer per run than cheap but passes more, and both qualify.
	trials := join(
		runsOf(baseSetup, 200, 4, allPass),
		runsOf(cheapSetup, 200, 2, failing(0, 4)),
		runsOf(midSetup, 200, 1.9, failing(4, 6)))
	rec := Recommend("chore", trials, testPolicy)
	if rec.Status != model.SetupCheaper || *rec.Setup != midSetup {
		t.Fatalf("got %s %s, want %s", rec.Status, rec.Setup, midSetup)
	}
	if len(rec.Evidence) != 2 || rec.Evidence[0].Setup != midSetup {
		t.Errorf("evidence is not best first: %+v", rec.Evidence)
	}
}

// TestRecommendRanksOnSharedCost: a setup tried only on cheap tasks has the
// lowest cost per pass, yet saves less than one tried on dear tasks.
func TestRecommendRanksOnSharedCost(t *testing.T) {
	var trials []Trial
	for i := range 80 {
		easy := i < 40
		base, tried, setup := int64(10e6), int64(3e6), midSetup // saves 70%
		if easy {
			base, tried, setup = 2e6, 1e6, cheapSetup // saves 50%
		}
		task := fmt.Sprintf("T%d", i)
		trials = append(trials,
			Trial{Task: task, Setup: baseSetup, Outcome: model.TrialPass, CostMicros: base, Currency: "USD"},
			Trial{Task: task, Setup: setup, Outcome: model.TrialPass, CostMicros: tried, Currency: "USD"})
	}
	if rec := Recommend("bug", trials, testPolicy); *rec.Setup != midSetup {
		t.Errorf("recommended %s, want the setup that saves more on its own tasks", rec.Setup)
	}
}

func TestRecommendDearerSetup(t *testing.T) {
	// The dearer setup passes everything, the baseline 60%.
	rec := Recommend("feature", join(
		runsOf(baseSetup, 100, 1, failing(0, 40)),
		runsOf(dearSetup, 100, 5, allPass)), testPolicy)
	if rec.Status != model.SetupBaseline || *rec.Setup != baseSetup {
		t.Fatalf("a dearer setup was picked on cost: %s %s", rec.Status, rec.Setup)
	}
	if e := rec.Evidence[0]; e.Verdict != model.EvidenceDearer || !e.Better {
		t.Errorf("evidence = %+v, want dearer and better", e)
	}
	if !strings.Contains(rec.Note, dearSetup.String()) || !strings.Contains(rec.Note, "more per passing task") {
		t.Errorf("note = %q, want it to name the setup that passes more", rec.Note)
	}
	// With a cheaper qualifier the note still stands beside the pick.
	rec = Recommend("feature", join(
		runsOf(baseSetup, 100, 1, failing(0, 40)),
		runsOf(cheapSetup, 100, 0.5, failing(0, 40)),
		runsOf(dearSetup, 100, 5, allPass)), testPolicy)
	if *rec.Setup != cheapSetup || rec.Note == "" {
		t.Errorf("got %s note %q", rec.Setup, rec.Note)
	}
}

// With several setups undecided, the reason names the one the fewest more tasks
// would settle, not the cheapest.
func TestReasonNamesTheSetupNearestSettled(t *testing.T) {
	rec := Recommend("feature", join(
		runsOf(baseSetup, 63, 4, allPass),
		runsOf(cheapSetup, 63, 0.5, failing(0, 8)),
		runsOf(midSetup, 63, 1, failing(0, 3))), testPolicy)
	cheap, mid := evidenceFor(t, rec, cheapSetup), evidenceFor(t, rec, midSetup)
	if rec.Status != model.SetupBaseline || cheap.Verdict != model.EvidenceUndecided || mid.Verdict != model.EvidenceUndecided {
		t.Fatalf("got %s, %s and %s; want the baseline and two undecided", rec.Status, cheap.Verdict, mid.Verdict)
	}
	if rec.Evidence[0].Setup != cheapSetup || mid.MoreTasks == nil || cheap.MoreTasks == nil || *mid.MoreTasks >= *cheap.MoreTasks {
		t.Fatalf("fixture no longer has a cheaper setup further from settled: %+v", rec.Evidence)
	}
	want := fmt.Sprintf("%s passed 95%% against 100%% on 63 shared tasks; about %d more shared tasks", midSetup, *mid.MoreTasks)
	if !strings.Contains(rec.Reason, want) {
		t.Errorf("reason = %q, want it to hold %q", rec.Reason, want)
	}
}

func TestRecommendZeroPasses(t *testing.T) {
	none := failing(0, 1000)
	// Nobody passes: nothing qualifies, however many tasks.
	rec := Recommend("bug", join(runsOf(baseSetup, 100, 4, none), runsOf(cheapSetup, 100, 1, none)), testPolicy)
	if rec.Status != model.SetupBaseline {
		t.Fatalf("a setup that passed nothing was recommended: %s", rec.Reason)
	}
	if e := rec.Evidence[0]; e.CostPerPass != "" || e.Saving != nil || e.MoreTasks != nil || e.Verdict != model.EvidenceUndecided {
		t.Errorf("evidence = %+v", e)
	}
	// Only the cheap one passes: its cost per pass beats none at all.
	rec = Recommend("bug", join(runsOf(baseSetup, 100, 4, none), runsOf(cheapSetup, 100, 1, allPass)), testPolicy)
	if rec.Status != model.SetupCheaper || !strings.Contains(rec.Reason, "the baseline passed none") {
		t.Errorf("got %s %q", rec.Status, rec.Reason)
	}
	// Only the baseline passes.
	rec = Recommend("bug", join(runsOf(baseSetup, 100, 4, allPass), runsOf(cheapSetup, 100, 1, none)), testPolicy)
	if e := rec.Evidence[0]; rec.Status != model.SetupBaseline || e.Verdict != model.EvidenceFails {
		t.Errorf("got %s %+v", rec.Status, e)
	}
}

// Tasks both setups fail add no certainty: failing alongside the baseline must
// not qualify a cheap setup.
func TestTasksNeitherPassedProveNothing(t *testing.T) {
	// 40 shared tasks without one disagreement would settle it, but both passed
	// only 10 of them.
	hard := failing(10, 40)
	rec := Recommend("bug", join(runsOf(baseSetup, 40, 4, hard), runsOf(cheapSetup, 40, 1, hard)), testPolicy)
	e := rec.Evidence[0]
	if rec.Status != model.SetupBaseline || e.Verdict != model.EvidenceUndecided {
		t.Fatalf("recommended %v on 10 telling tasks: %s", rec.Setup, rec.Reason)
	}
	if e.Tasks != 40 || e.NeitherPassed != 30 || e.PassRate != 0.25 {
		t.Errorf("evidence = %+v", e)
	}
	// The same ten alone say exactly as much.
	alone := Recommend("bug", join(runsOf(baseSetup, 10, 4, allPass), runsOf(cheapSetup, 10, 1, allPass)), testPolicy).Evidence[0]
	if e.LowerBound != alone.LowerBound {
		t.Errorf("lower bound = %v, want %v as on the ten tasks alone", e.LowerBound, alone.LowerBound)
	}
	// 25 clean tasks settle it. A quarter of these are telling, so four times
	// the 15 missing are needed.
	if e.MoreTasks == nil || *e.MoreTasks != 60 {
		t.Errorf("more tasks = %v, want 60", e.MoreTasks)
	}
	if !strings.Contains(rec.Reason, "40 shared tasks (neither passed 30)") {
		t.Errorf("reason = %q", rec.Reason)
	}
	// What the failures cost still counts.
	if e.CostPerPass != "4.000000" || e.BaselineCostPerPass != "16.000000" {
		t.Errorf("cost per pass = %s against %s", e.CostPerPass, e.BaselineCostPerPass)
	}
	hard = failing(30, 40)
	if rec = Recommend("bug", join(runsOf(baseSetup, 40, 4, hard), runsOf(cheapSetup, 40, 1, hard)), testPolicy); rec.Status != model.SetupCheaper {
		t.Errorf("30 telling tasks did not settle it: %s", rec.Reason)
	}
}

func TestRecommendMixedCurrency(t *testing.T) {
	cheap := runsOf(cheapSetup, 100, 1, allPass)
	for i := range cheap {
		cheap[i].Currency = "EUR"
	}
	rec := Recommend("bug", join(runsOf(baseSetup, 100, 4, allPass), cheap), testPolicy)
	if e := rec.Evidence[0]; rec.Status != model.SetupBaseline || e.Verdict != model.EvidenceNotComparable || e.Saving != nil {
		t.Errorf("costs in two currencies were compared: %s %+v", rec.Status, e)
	}
	if !strings.Contains(rec.Reason, "different currencies") {
		t.Errorf("reason = %q", rec.Reason)
	}
}

// TestRepeatsAreNotMoreTasks: ten replays of three tasks are three tasks of
// evidence, not thirty.
func TestRepeatsAreNotMoreTasks(t *testing.T) {
	var trials []Trial
	for range 10 {
		trials = append(trials, join(runsOf(baseSetup, 3, 4, allPass), runsOf(cheapSetup, 3, 1, allPass))...)
	}
	rec := Recommend("bug", trials, testPolicy)
	if e := rec.Evidence[0]; rec.Status != model.SetupBaseline || e.Tasks != 3 || e.Runs != 30 {
		t.Errorf("got %s on %d tasks, %d runs; want the baseline on 3 tasks, 30 runs", rec.Status, e.Tasks, e.Runs)
	}
}

func TestRiskSettingMovesTheVerdict(t *testing.T) {
	trials := join(runsOf(baseSetup, 60, 4, allPass), runsOf(cheapSetup, 60, 1, failing(0, 3)))
	for risk, want := range map[float64]string{20: model.SetupCheaper, 5: model.SetupBaseline, 0: model.SetupBaseline} {
		p := testPolicy
		p.RiskPoints = risk
		if rec := Recommend("bug", trials, p); rec.Status != want {
			t.Errorf("risk %v: status %s, want %s (%s)", risk, rec.Status, want, rec.Reason)
		}
	}
	// With no risk allowed, a level setup can never be proven level.
	p := testPolicy
	p.RiskPoints = 0
	rec := Recommend("bug", join(runsOf(baseSetup, 60, 4, allPass), runsOf(cheapSetup, 60, 1, allPass)), p)
	if e := rec.Evidence[0]; rec.Status != model.SetupBaseline || e.MoreTasks != nil {
		t.Errorf("risk 0: got %s, more %v", rec.Status, e.MoreTasks)
	}
}

// TestRecommendIsStable: the answer does not depend on the trials' order.
func TestRecommendIsStable(t *testing.T) {
	trials := join(
		runsOf(baseSetup, 50, 4, allPass), runsOf(cheapSetup, 50, 1, failing(0, 5)),
		runsOf(midSetup, 50, 1, failing(0, 5)), runsOf(dearSetup, 50, 9, allPass))
	want, err := json.Marshal(Recommend("bug", trials, testPolicy))
	if err != nil {
		t.Fatal(err)
	}
	for range 20 {
		rand.Shuffle(len(trials), func(i, j int) { trials[i], trials[j] = trials[j], trials[i] })
		if got, _ := json.Marshal(Recommend("bug", trials, testPolicy)); string(got) != string(want) {
			t.Fatalf("the answer changed with the order of the trials:\n%s\n%s", want, got)
		}
	}
}

func TestLowerBoundEdges(t *testing.T) {
	for _, c := range []struct {
		name             string
		worse, better, n float64
		lo, hi           float64
	}{
		{"nothing", 0, 0, 0, -1, -1},
		{"one task, both pass", 0, 0, 1, -0.74, -0.72},
		{"one task, worse", 1, 0, 1, -1, -1},
		{"one task, better", 0, 1, 1, -0.74, 1},
		{"level on 25", 0, 0, 25, -0.0999, -0.097},
		{"always worse", 30, 0, 30, -1, -0.9},
		{"always better", 0, 30, 30, 0.8, 1},
		{"even split", 10, 10, 100, -0.08, -0.06},
	} {
		got := lowerBound(c.worse, c.better, c.n)
		if math.IsNaN(got) || got < c.lo || got > c.hi {
			t.Errorf("%s: lower bound %v, want within [%v, %v]", c.name, got, c.lo, c.hi)
		}
		if c.n > 0 && got > (c.better-c.worse)/c.n+1e-9 {
			t.Errorf("%s: lower bound %v is above the observed difference", c.name, got)
		}
	}
}

// TestLowerBoundAgreesWithScore: the bound shown and the test the verdict uses
// are one interval.
func TestLowerBoundAgreesWithScore(t *testing.T) {
	for n := 1.0; n <= 60; n += 7 {
		for worse := 0.0; worse <= n; worse += 2.5 {
			for better := 0.0; worse+better <= n; better += 3.5 {
				for _, margin := range []float64{0.02, 0.1, 0.25} {
					bound := lowerBound(worse, better, n)
					if math.Abs(bound+margin) < 1e-6 {
						continue
					}
					if (bound >= -margin) != (score(worse, better, n, -margin) >= z95) {
						t.Errorf("worse %v better %v n %v margin %v: bound %v disagrees with the score", worse, better, n, margin, bound)
					}
				}
			}
		}
	}
}

// TestWronglyAcceptedShare computes, over every possible result, how often a
// setup that truly passes exactly 10 points less is accepted under a 10 point
// limit. The interval promises about 5%; no size may exceed 7.5%.
func TestWronglyAcceptedShare(t *testing.T) {
	const margin = 0.1
	logFact := make([]float64, 101)
	for i := 1; i < len(logFact); i++ {
		logFact[i] = logFact[i-1] + math.Log(float64(i))
	}
	for _, n := range []int{5, 10, 15, 20, 25, 26, 30, 40, 60, 100} {
		for _, pBetter := range []float64{0, 0.02, 0.05, 0.1, 0.2} {
			pWorse := pBetter + margin
			wrong := 0.0
			for w := 0; w <= n; w++ {
				for b := 0; w+b <= n; b++ {
					if score(float64(w), float64(b), float64(n), -margin) < z95 {
						continue
					}
					if pBetter == 0 && b > 0 {
						continue
					}
					same := n - w - b
					logP := logFact[n] - logFact[w] - logFact[b] - logFact[same] +
						float64(w)*math.Log(pWorse) + float64(same)*math.Log(1-pWorse-pBetter)
					if b > 0 {
						logP += float64(b) * math.Log(pBetter)
					}
					wrong += math.Exp(logP)
				}
			}
			if wrong > 0.075 {
				t.Errorf("n=%d, better share %v: accepted %.1f%% of the time, want about 5%%", n, pBetter, wrong*100)
			}
		}
	}
}
