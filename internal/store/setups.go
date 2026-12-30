// setups.go stores the trials of agent setups and reads them, with the
// project's settings, into the recommendation internal/setups computes.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/ns"
	"github.com/sunstoneinstitute/worklode/internal/setups"
)

// Project settings behind a recommendation. setupRiskPrefix takes a task kind:
// setup_risk_bug.
const (
	settingSetupBaseline = "setup_baseline"
	setupRiskPrefix      = "setup_risk_"
)

func init() {
	allowedProjectSettings[settingSetupBaseline] = setupValue
	for _, kind := range ns.TaskKinds {
		allowedProjectSettings[setupRiskPrefix+kind] = percentPoints
	}
}

// setupValue validates a setting that names a setup as agent/model/effort.
func setupValue(v json.RawMessage) error {
	var s string
	if err := json.Unmarshal(v, &s); err != nil {
		return fmt.Errorf("want agent/model/effort, got %s", string(v))
	}
	_, err := model.ParseSetup(s)
	return err
}

// percentPoints validates a setting that is a number from 0 to 100.
func percentPoints(v json.RawMessage) error {
	var n float64
	if err := json.Unmarshal(v, &n); err != nil || n < 0 || n > 100 {
		return fmt.Errorf("want percentage points from 0 to 100, got %s", string(v))
	}
	return nil
}

// setupPolicy reads one task kind's policy from a project's settings. The
// allowlist refused a malformed value on write, so one that does not parse
// falls back to the default like one that is not set.
func setupPolicy(settings map[string]json.RawMessage, kind string) setups.Policy {
	p := setups.DefaultPolicy()
	var baseline string
	if json.Unmarshal(settings[settingSetupBaseline], &baseline) == nil {
		if s, err := model.ParseSetup(baseline); err == nil {
			p.Baseline = s
		}
	}
	var risk float64
	if json.Unmarshal(settings[setupRiskPrefix+kind], &risk) == nil {
		p.RiskPoints, p.RiskDefault = risk, false
	}
	return p
}

// checkTrials validates runs and fills in what a caller may leave out: the
// agent, and the number of a repeated run.
func checkTrials(in model.SetupTrialsInput) ([]model.SetupTrial, error) {
	if strings.TrimSpace(in.Batch) == "" {
		return nil, fmt.Errorf("batch is required: %w", ErrInvalidInput)
	}
	if len(in.Runs) == 0 {
		return nil, fmt.Errorf("runs is empty: %w", ErrInvalidInput)
	}
	type key struct {
		task  string
		setup model.Setup
	}
	type runKey struct {
		key
		run int
	}
	repeats := map[key]int{}
	seen := map[runKey]bool{}
	runs := slices.Clone(in.Runs)
	for i := range runs {
		r := &runs[i]
		bad := func(format string, args ...any) error {
			return fmt.Errorf("runs[%d] (%s): %s: %w", i, r.Task, fmt.Sprintf(format, args...), ErrInvalidInput)
		}
		if r.Agent == "" {
			r.Agent = model.DefaultBaselineSetup.Agent
		}
		setup := model.Setup{Agent: r.Agent, Model: r.Model, Effort: r.Effort}
		if strings.TrimSpace(r.Task) == "" {
			return nil, bad("task is required")
		}
		if err := setup.Validate(); err != nil {
			return nil, bad("%v", err)
		}
		if !validTaskKinds[r.Kind] {
			return nil, bad("unknown kind %q, want one of %s", r.Kind, strings.Join(ns.TaskKinds, ", "))
		}
		if !slices.Contains(model.TrialOutcomes, r.Outcome) {
			return nil, bad("unknown outcome %q, want one of %s", r.Outcome, strings.Join(model.TrialOutcomes, ", "))
		}
		cost, err := parseMicros(r.CostUSD)
		if err != nil {
			return nil, bad("cost_usd: %v", err)
		}
		if cost.Sign() < 0 || !cost.IsInt64() || cost.Int64() >= maxTrialMicros {
			return nil, bad("cost_usd %q is out of range", r.CostUSD)
		}
		if r.Run < 0 {
			return nil, bad("run must be 1 or more")
		}
		k := key{r.Task, setup}
		repeats[k]++
		if r.Run == 0 {
			r.Run = repeats[k]
		}
		if seen[runKey{k, r.Run}] {
			return nil, bad("run %d of %s is named twice", r.Run, setup)
		}
		seen[runKey{k, r.Run}] = true
	}
	return runs, nil
}

// maxTrialMicros is one million units of currency, far above any trial and
// inside numeric(14,6).
const maxTrialMicros = 1_000_000 * 1_000_000

// RecordSetupTrials writes one batch of trials. A run already on file under
// the same batch, task, setup and run number is replaced, so sending a batch
// again changes nothing and sending corrected outcomes corrects them. Either
// every run is written or none is.
//
// ErrInvalidInput for a run that does not validate, naming it; ErrNotFound for
// an unknown project.
func (s *Store) RecordSetupTrials(ctx context.Context, projectID string, in model.SetupTrialsInput) (model.SetupTrialsResult, error) {
	res := model.SetupTrialsResult{Batch: in.Batch}
	runs, err := checkTrials(in)
	if err != nil {
		return res, err
	}
	if _, err := s.GetProject(ctx, projectID); err != nil {
		return res, err
	}
	now := s.nowFn().UTC()
	err = s.Tx(ctx, func(tx *sql.Tx) error {
		for _, r := range runs {
			var ranAt sql.NullTime
			if r.RanAt != nil {
				ranAt = sql.NullTime{Time: r.RanAt.UTC(), Valid: true}
			}
			// xmax is 0 on a row this statement inserted. A conflict that
			// changes nothing returns no row at all.
			var added bool
			err := tx.QueryRowContext(ctx,
				`INSERT INTO setup_trials AS t
				   (project_id, batch, task_id, agent, model, effort, run, kind, outcome,
				    cost_amount, ran_at, recorded_at)
				 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::numeric, $11, $12)
				 ON CONFLICT (project_id, batch, task_id, agent, model, effort, run) DO UPDATE SET
				   kind = excluded.kind, outcome = excluded.outcome,
				   cost_amount = excluded.cost_amount,
				   ran_at = COALESCE(excluded.ran_at, t.ran_at),
				   recorded_at = excluded.recorded_at
				 WHERE (t.kind, t.outcome, t.cost_amount, t.ran_at) IS DISTINCT FROM
				       (excluded.kind, excluded.outcome, excluded.cost_amount, COALESCE(excluded.ran_at, t.ran_at))
				 RETURNING xmax = 0`,
				projectID, in.Batch, r.Task, r.Agent, r.Model, r.Effort, r.Run, r.Kind, r.Outcome,
				r.CostUSD, ranAt, now).Scan(&added)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				res.Unchanged++
			case err != nil:
				return fmt.Errorf("record trial of %s on %s/%s: %w", r.Task, r.Agent, r.Model, err)
			case added:
				res.Added++
			default:
				res.Updated++
			}
		}
		return nil
	})
	if err != nil {
		return model.SetupTrialsResult{Batch: in.Batch}, err
	}
	s.metrics.setupTrial("added", res.Added)
	s.metrics.setupTrial("updated", res.Updated)
	s.metrics.setupTrial("unchanged", res.Unchanged)
	return res, nil
}

// SetupRecommendations recommends a setup for every task kind an agent can
// claim, in ns.TaskKinds order. ErrNotFound for an unknown project.
func (s *Store) SetupRecommendations(ctx context.Context, projectID string) (model.SetupRecommendations, error) {
	out := model.SetupRecommendations{Project: projectID, Kinds: []model.SetupRecommendation{}}
	var kinds []string
	for _, kind := range ns.TaskKinds {
		if ns.TaskKindDescriptors[kind].Claimable {
			kinds = append(kinds, kind)
		}
	}
	recs, err := setupRecommendations(ctx, s.db, projectID, kinds)
	if err != nil {
		return out, err
	}
	out.Kinds = append(out.Kinds, recs...)
	return out, nil
}

// SetupRecommendation is SetupRecommendations for one task kind.
func (s *Store) SetupRecommendation(ctx context.Context, projectID, kind string) (model.SetupRecommendation, error) {
	recs, err := setupRecommendations(ctx, s.db, projectID, []string{kind})
	if err != nil {
		return model.SetupRecommendation{}, err
	}
	return recs[0], nil
}

// setupRecommendations runs on a transaction too, so a claim records the
// recommendation it was made under.
func setupRecommendations(ctx context.Context, q rowsQueryer, projectID string, kinds []string) ([]model.SetupRecommendation, error) {
	var raw []byte
	err := q.QueryRowContext(ctx, `SELECT settings FROM projects WHERE id = $1`, projectID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("project %s: %w", projectID, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("read settings of project %s: %w", projectID, err)
	}
	var settings map[string]json.RawMessage
	if err := json.Unmarshal(raw, &settings); err != nil {
		return nil, fmt.Errorf("parse settings of project %s: %w", projectID, err)
	}

	what := fmt.Sprintf("setup trials of project %s", projectID)
	rows, err := q.QueryContext(ctx,
		`SELECT kind, task_id, agent, model, effort, outcome,
		        (cost_amount * 1000000)::bigint, cost_currency
		   FROM setup_trials WHERE project_id = $1 AND kind = ANY($2)`, projectID, kinds)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	trials, err := groupRows(rows, what, func(r rowScanner) (string, setups.Trial, error) {
		var kind string
		var t setups.Trial
		err := r.Scan(&kind, &t.Task, &t.Setup.Agent, &t.Setup.Model, &t.Setup.Effort,
			&t.Outcome, &t.CostMicros, &t.Currency)
		return kind, t, err
	})
	if err != nil {
		return nil, err
	}
	out := make([]model.SetupRecommendation, 0, len(kinds))
	for _, kind := range kinds {
		out = append(out, setups.Recommend(kind, trials[kind], setupPolicy(settings, kind)))
	}
	return out, nil
}
