package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func setupsStore(t *testing.T) *Store {
	t.Helper()
	s := OpenTestStore(t, WithMetrics(prometheus.NewRegistry()))
	if err := s.CreateProject(context.Background(), "demo", "Demo", "DEMO"); err != nil {
		t.Fatal(err)
	}
	return s
}

// pairedRuns is n tasks passed on the default baseline at 4 each and on a
// placeholder setup at 1 each.
func pairedRuns(kind string, n int) []model.SetupTrial {
	var runs []model.SetupTrial
	for i := range n {
		task := fmt.Sprintf("DEMO-%d", i+1)
		runs = append(runs,
			model.SetupTrial{Task: task, Kind: kind, Model: model.DefaultBaselineSetup.Model, Effort: "high", Outcome: model.TrialPass, CostUSD: "4"},
			model.SetupTrial{Task: task, Kind: kind, Model: "model-cheap", Effort: "low", Outcome: model.TrialPass, CostUSD: "1.00"})
	}
	return runs
}

func TestRecordSetupTrialsIsIdempotent(t *testing.T) {
	s := setupsStore(t)
	ctx := context.Background()
	in := model.SetupTrialsInput{Batch: "b1", Runs: pairedRuns("bug", 3)}
	ranAt := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	in.Runs[0].RanAt = &ranAt

	record := func(want model.SetupTrialsResult) {
		t.Helper()
		got, err := s.RecordSetupTrials(ctx, "demo", in)
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("result = %+v, want %+v", got, want)
		}
	}
	record(model.SetupTrialsResult{Batch: "b1", Added: 6})
	record(model.SetupTrialsResult{Batch: "b1", Unchanged: 6})

	// A corrected outcome replaces its row, and a missing ran_at keeps the
	// time on file.
	in.Runs[0].RanAt = nil
	in.Runs[1].Outcome = model.TrialWrong
	record(model.SetupTrialsResult{Batch: "b1", Updated: 1, Unchanged: 5})
	var kept time.Time
	if err := s.db.QueryRow(`SELECT ran_at FROM setup_trials WHERE ran_at IS NOT NULL`).Scan(&kept); err != nil || !kept.Equal(ranAt) {
		t.Errorf("ran_at = %v, %v; want %v", kept, err, ranAt)
	}

	// Another batch of the same runs is more evidence, not the same evidence.
	in.Batch = "b2"
	record(model.SetupTrialsResult{Batch: "b2", Added: 6})
	for result, want := range map[string]float64{"added": 12, "updated": 1, "unchanged": 11} {
		if got := testutil.ToFloat64(s.metrics.setupTrials.WithLabelValues(result)); got != want {
			t.Errorf("worklode_setup_trials_total{result=%q} = %v, want %v", result, got, want)
		}
	}
}

// TestRecordSetupTrialsNumbersRepeats: a batch that lists one task and setup
// twice holds two runs of it.
func TestRecordSetupTrialsNumbersRepeats(t *testing.T) {
	s := setupsStore(t)
	run := model.SetupTrial{Task: "DEMO-1", Kind: "bug", Model: "m", Outcome: model.TrialPass, CostUSD: "1"}
	in := model.SetupTrialsInput{Batch: "b", Runs: []model.SetupTrial{run, run}}
	for _, want := range []model.SetupTrialsResult{{Batch: "b", Added: 2}, {Batch: "b", Unchanged: 2}} {
		got, err := s.RecordSetupTrials(context.Background(), "demo", in)
		if err != nil || got != want {
			t.Fatalf("got %+v, %v; want %+v", got, err, want)
		}
	}
}

func TestRecordSetupTrialsRefuses(t *testing.T) {
	s := setupsStore(t)
	ctx := context.Background()
	good := model.SetupTrial{Task: "DEMO-1", Kind: "bug", Model: "m", Outcome: model.TrialPass, CostUSD: "1"}
	for name, c := range map[string]struct {
		change func(*model.SetupTrial)
		say    string
	}{
		"no task":        {func(r *model.SetupTrial) { r.Task = "" }, "task is required"},
		"no model":       {func(r *model.SetupTrial) { r.Model = "" }, "names no model"},
		"unknown agent":  {func(r *model.SetupTrial) { r.Agent = "nobody" }, "unknown agent"},
		"unknown kind":   {func(r *model.SetupTrial) { r.Kind = "bugs" }, `unknown kind "bugs"`},
		"outcome":        {func(r *model.SetupTrial) { r.Outcome = "ok" }, `unknown outcome "ok"`},
		"no cost":        {func(r *model.SetupTrial) { r.CostUSD = "" }, "cost_usd"},
		"negative cost":  {func(r *model.SetupTrial) { r.CostUSD = "-1" }, "out of range"},
		"cost too large": {func(r *model.SetupTrial) { r.CostUSD = "1000000" }, "out of range"},
		"negative run":   {func(r *model.SetupTrial) { r.Run = -1 }, "run must be"},
	} {
		bad := good
		c.change(&bad)
		_, err := s.RecordSetupTrials(ctx, "demo", model.SetupTrialsInput{Batch: "b", Runs: []model.SetupTrial{good, bad}})
		if !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), c.say) || !strings.Contains(err.Error(), "runs[1]") {
			t.Errorf("%s: err = %v, want ErrInvalidInput naming runs[1] and saying %q", name, err, c.say)
		}
	}
	numbered := good
	numbered.Run = 1
	for name, in := range map[string]model.SetupTrialsInput{
		"no batch":  {Runs: []model.SetupTrial{good}},
		"no runs":   {Batch: "b"},
		"same run":  {Batch: "b", Runs: []model.SetupTrial{numbered, numbered}},
		"clash":     {Batch: "b", Runs: []model.SetupTrial{good, numbered}},
		"blank run": {Batch: "b", Runs: []model.SetupTrial{{}}},
	} {
		if _, err := s.RecordSetupTrials(ctx, "demo", in); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("%s: err = %v, want ErrInvalidInput", name, err)
		}
	}
	if _, err := s.RecordSetupTrials(ctx, "nope", model.SetupTrialsInput{Batch: "b", Runs: []model.SetupTrial{good}}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown project: err = %v, want ErrNotFound", err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM setup_trials`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d trials were written by refused requests (%v)", n, err)
	}
}

func TestSetupRecommendations(t *testing.T) {
	s := setupsStore(t)
	ctx := context.Background()
	if err := s.CreateProject(ctx, "other", "Other", "OTH"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordSetupTrials(ctx, "demo", model.SetupTrialsInput{Batch: "b", Runs: pairedRuns("bug", 30)}); err != nil {
		t.Fatal(err)
	}

	recs, err := s.SetupRecommendations(ctx, "demo")
	if err != nil {
		t.Fatal(err)
	}
	byKind := map[string]model.SetupRecommendation{}
	for _, r := range recs.Kinds {
		byKind[r.Kind] = r
	}
	if _, ok := byKind["rally"]; ok || len(byKind) != 6 {
		t.Errorf("kinds = %d (rally %v), want the 6 an agent can claim", len(byKind), ok)
	}
	bug := byKind["bug"]
	if bug.Status != model.SetupCheaper || bug.Setup.Model != "model-cheap" || *bug.Evidence[0].Saving != 0.75 {
		t.Errorf("bug = %+v", bug)
	}
	if !bug.RiskDefault || bug.RiskPoints != model.DefaultSetupRisk {
		t.Errorf("bug risk = %v, default %v; want the default", bug.RiskPoints, bug.RiskDefault)
	}
	// Trials of one kind say nothing about another, or about another project.
	if got := byKind["chore"]; got.Status != model.SetupNone || got.Setup != nil {
		t.Errorf("chore = %+v, want no recommendation", got)
	}
	if other, err := s.SetupRecommendation(ctx, "other", "bug"); err != nil || other.Status != model.SetupNone {
		t.Errorf("other project = %+v, %v", other, err)
	}

	// The owner's settings decide the limit and the baseline.
	set := func(key, value string) {
		t.Helper()
		if err := s.SetProjectSettings(ctx, "demo", map[string]json.RawMessage{key: json.RawMessage(value)}); err != nil {
			t.Fatal(err)
		}
	}
	set("setup_risk_bug", "2.5")
	if got, _ := s.SetupRecommendation(ctx, "demo", "bug"); got.Status != model.SetupBaseline || got.RiskDefault || got.RiskPoints != 2.5 {
		t.Errorf("with a 2.5 point limit: %+v", got)
	}
	set("setup_risk_bug", "null")
	set("setup_baseline", `"claude-code/model-cheap/low"`)
	if got, _ := s.SetupRecommendation(ctx, "demo", "bug"); got.Status != model.SetupBaseline || got.Setup.Model != "model-cheap" || !got.RiskDefault {
		t.Errorf("with the cheap setup as baseline: %+v", got)
	}
	if _, err := s.SetupRecommendations(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown project: err = %v, want ErrNotFound", err)
	}
}

// TestClaimRecordsTheSetup: a lease carries the setup recommended when it was
// made, or the one the claimer stated, or none when no trial says anything.
func TestClaimRecordsTheSetup(t *testing.T) {
	s := setupsStore(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT INTO actors (id, kind, display_name) VALUES ('ann', 'human', 'Ann')`); err != nil {
		t.Fatal(err)
	}
	task := func(kind string) string {
		t.Helper()
		return createTask(t, s, time.Now(), TaskInput{ProjectID: "demo", Title: "T", Priority: "medium", Kind: kind}).ID
	}
	claim := func(id string, setup *model.Setup) *Lease {
		t.Helper()
		l, err := s.ClaimFor(ctx, id, "ann", "host:/"+id, 0, setup)
		if err != nil {
			t.Fatal(err)
		}
		// The row read back must say what the claim returned.
		stored, err := s.ActiveLease(ctx, id)
		if err != nil || !reflect.DeepEqual(stored.Setup, l.Setup) || stored.SetupChosen != l.SetupChosen {
			t.Errorf("%s: stored lease = %+v, %v; claim returned %+v", id, stored, err, l)
		}
		return l
	}

	if _, err := s.RecordSetupTrials(ctx, "demo", model.SetupTrialsInput{Batch: "b", Runs: pairedRuns("bug", 30)}); err != nil {
		t.Fatal(err)
	}
	cheap := model.Setup{Agent: "claude-code", Model: "model-cheap", Effort: "low"}
	other := model.Setup{Agent: "codex", Model: "model-other"}

	bug := task("bug")
	if l := claim(bug, nil); l.Setup == nil || *l.Setup != cheap || l.SetupChosen {
		t.Errorf("claim of a bug = %+v, want the recommended %s", l, cheap)
	}
	if l := claim(task("bug"), &other); l.Setup == nil || *l.Setup != other || !l.SetupChosen {
		t.Errorf("claim with a setup = %+v, want %s, chosen", l, other)
	}
	if l := claim(task("chore"), nil); l.Setup != nil || l.SetupChosen {
		t.Errorf("claim of a kind with no trials = %+v, want no setup", l)
	}
	if _, err := s.ClaimFor(ctx, task("bug"), "ann", "host:/x", 0, &model.Setup{Agent: "claude-code"}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("claim with a setup that names no model: %v, want ErrInvalidInput", err)
	}

	// Renewing keeps it, and later trials do not rewrite it.
	if _, err := s.db.Exec(`DELETE FROM setup_trials`); err != nil {
		t.Fatal(err)
	}
	if l, err := s.Renew(ctx, bug, "ann", 0); err != nil || l.Setup == nil || *l.Setup != cheap {
		t.Errorf("renewed lease = %+v, %v; want %s", l, err, cheap)
	}
	for label, want := range map[string]float64{"recommended": 1, "chosen": 1, "none": 1} {
		if got := testutil.ToFloat64(s.metrics.claimSetups.WithLabelValues(label)); got != want {
			t.Errorf("worklode_claim_setups_total{setup=%q} = %v, want %v", label, got, want)
		}
	}
}

func TestSetupSettingsAreValidated(t *testing.T) {
	s := setupsStore(t)
	for key, value := range map[string]string{
		"setup_baseline":     `"opus"`,
		"setup_risk_bug":     `"10"`,
		"setup_risk_chore":   `101`,
		"setup_risk_feature": `-1`,
		"setup_risk_epic":    `5`,
	} {
		err := s.SetProjectSettings(context.Background(), "demo", map[string]json.RawMessage{key: json.RawMessage(value)})
		if !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), key) {
			t.Errorf("%s=%s: err = %v, want ErrInvalidInput naming the key", key, value, err)
		}
	}
}
