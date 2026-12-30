// mergedtasks.go reads what each merged task cost and how well it held up,
// from the state log, the usage on its leases, and what GitHub's webhooks
// left behind.
package store

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"sort"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// MergedTasksOpts bounds a MergedTasks read. The zero time is unbounded, and
// a zero Split leaves the totals undivided.
type MergedTasksOpts struct {
	From, To, Split time.Time
}

// MergedTasks lists the project's tasks whose first merge falls in the window,
// newest first, with totals per kind.
//
// The merge is the task's first move to the merged state, so a task reopened
// since is still listed: leaving it out would hide the ones that did not hold
// up. Its cost is every token ever billed to its leases, whenever that was. A
// task with child tasks is left out: the work, the leases and the cost are the
// children's.
//
// ErrNotFound for an unknown project.
func (s *Store) MergedTasks(ctx context.Context, projectID string, opts MergedTasksOpts) (model.MergedTasks, error) {
	out := model.MergedTasks{Project: projectID, Currency: "USD", Tasks: []model.MergedTask{}}
	for _, d := range []struct {
		day time.Time
		dst *string
	}{{opts.From, &out.From}, {opts.To, &out.To}, {opts.Split, &out.Split}} {
		if !d.day.IsZero() {
			*d.dst = d.day.UTC().Format(time.DateOnly)
		}
	}
	if _, err := s.GetProject(ctx, projectID); err != nil {
		return out, err
	}
	tasks, err := s.mergedTaskRows(ctx, projectID, opts)
	if err != nil {
		return out, err
	}
	ids := make([]string, len(tasks))
	byID := make(map[string]*model.MergedTask, len(tasks))
	for i := range tasks {
		ids[i] = tasks[i].Task
		byID[tasks[i].Task] = &tasks[i]
	}
	costs := map[string]*big.Int{}
	if len(tasks) > 0 {
		if costs, out.Currency, err = s.fillMergedCosts(ctx, ids, byID); err != nil {
			return out, err
		}
		if err := s.fillIntended(ctx, ids, byID); err != nil {
			return out, err
		}
		if err := s.fillMergedPRs(ctx, ids, byID); err != nil {
			return out, err
		}
		if err := s.fillFirstChecks(ctx, ids, byID); err != nil {
			return out, err
		}
		if err := s.fillAftermath(ctx, ids, byID); err != nil {
			return out, err
		}
	}
	out.Tasks = append(out.Tasks, tasks...)
	out.Periods = mergedPeriods(out.Tasks, costs, opts.Split)
	return out, nil
}

func (s *Store) mergedTaskRows(ctx context.Context, projectID string, opts MergedTasksOpts) ([]model.MergedTask, error) {
	args := []any{projectID}
	where := ""
	if !opts.From.IsZero() {
		args = append(args, opts.From.UTC().Truncate(24*time.Hour))
		where += fmt.Sprintf(" AND m.at >= $%d", len(args))
	}
	if !opts.To.IsZero() {
		args = append(args, opts.To.UTC().Truncate(24*time.Hour).AddDate(0, 0, 1))
		where += fmt.Sprintf(" AND m.at < $%d", len(args))
	}
	what := "merged tasks of project " + projectID
	rows, err := s.db.QueryContext(ctx,
		`SELECT t.id, t.title, t.kind, m.at
		   FROM tasks t
		   JOIN LATERAL (
		     SELECT min(l.at) AS at FROM state_log l
		      WHERE l.entity_kind = 'task' AND l.entity_id = t.id
		        AND l.change->>'field' = 'state' AND l.change->>'new' = 'merged'
		   ) m ON m.at IS NOT NULL
		  WHERE t.project_id = $1 AND t.deleted_at IS NULL
		    AND NOT EXISTS (
		      SELECT 1 FROM task_edges c JOIN tasks ct ON ct.id = c.from_task AND ct.deleted_at IS NULL
		       WHERE c.to_task = t.id AND c.type = 'childOf')`+where+`
		  ORDER BY m.at DESC, t.id DESC`, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return collectRows(rows, what, func(r rowScanner) (model.MergedTask, error) {
		t := model.MergedTask{
			Telemetry: model.TelemetryNone, FirstChecks: model.FirstChecksUnknown,
			PRs: []model.MergedTaskPR{}, Setups: []model.MergedTaskSetup{}, Fixes: []string{},
		}
		err := r.Scan(&t.Task, &t.Title, &t.Kind, &t.MergedAt)
		t.MergedAt = t.MergedAt.UTC()
		return t, err
	})
}

// fillMergedCosts sets each task's telemetry, cost and setups. It returns the
// exact cost of each fully priced task, and the currency the amounts are in:
// the one most tasks were billed in, since two are never summed.
func (s *Store) fillMergedCosts(ctx context.Context, ids []string, byID map[string]*model.MergedTask) (map[string]*big.Int, string, error) {
	type usage struct {
		setup    model.Setup
		currency string
		micros   *big.Int // nil when nothing in the group is priced
		unpriced int64
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT l.task_id, s.agent, u.model, u.effort, u.cost_currency,
		        SUM(u.cost_amount)::numeric(14,6)::text,
		        SUM(CASE WHEN u.cost_amount IS NULL
		                 THEN u.input_tokens + u.cache_write_5m_tokens + u.cache_write_1h_tokens +
		                      u.cache_read_tokens + u.output_tokens
		                 ELSE 0 END)
		   FROM agent_session_usage u
		   JOIN agent_sessions s ON s.id = u.agent_session_id
		   JOIN leases l ON l.id = s.lease_id
		  WHERE l.task_id = ANY($1)
		  GROUP BY l.task_id, s.agent, u.model, u.effort, u.cost_currency`, ids)
	if err != nil {
		return nil, "", fmt.Errorf("cost of merged tasks: %w", err)
	}
	usages, err := groupRows(rows, "cost of merged tasks", func(r rowScanner) (string, usage, error) {
		var task string
		var u usage
		var amount sql.NullString
		if err := r.Scan(&task, &u.setup.Agent, &u.setup.Model, &u.setup.Effort, &u.currency, &amount, &u.unpriced); err != nil {
			return "", u, err
		}
		// A dated snapshot is the model its alias names, as it is for prices.
		u.setup.Model = datedModelSuffix.ReplaceAllString(u.setup.Model, "")
		if !amount.Valid {
			return task, u, nil
		}
		var err error
		u.micros, err = parseMicros(amount.String)
		return task, u, err
	})
	if err != nil {
		return nil, "", err
	}

	silent, err := s.silentTasks(ctx, ids)
	if err != nil {
		return nil, "", err
	}

	billed := map[string]int{}
	for _, us := range usages {
		seen := map[string]bool{}
		for _, u := range us {
			if u.micros != nil && !seen[u.currency] {
				seen[u.currency] = true
				billed[u.currency]++
			}
		}
	}
	currency := "USD"
	for c, n := range billed {
		if n > billed[currency] || (n == billed[currency] && c < currency) {
			currency = c
		}
	}

	complete := map[string]*big.Int{}
	for task, us := range usages {
		t := byID[task]
		t.Telemetry = model.TelemetryComplete
		if silent[task] {
			t.Telemetry = model.TelemetryPartial
		}
		bySetup := map[model.Setup]*big.Int{}
		unpriced := map[model.Setup]int64{}
		var total *big.Int
		for _, u := range us {
			if _, ok := bySetup[u.setup]; !ok {
				bySetup[u.setup] = nil
			}
			unpriced[u.setup] += u.unpriced
			if u.unpriced > 0 || (u.micros != nil && u.currency != currency) {
				t.Telemetry = model.TelemetryPartial
			}
			if u.micros == nil || u.currency != currency {
				continue
			}
			bySetup[u.setup] = addMicros(bySetup[u.setup], u.micros)
			total = addMicros(total, u.micros)
		}
		if total != nil {
			t.CostAmount = formatMicros(total)
		}
		if t.Telemetry == model.TelemetryComplete && total != nil {
			complete[task] = total
		}
		t.Setups = mergedSetups(bySetup)
		for i := range t.Setups {
			t.Setups[i].UnpricedTokens = unpriced[t.Setups[i].Setup]
		}
	}
	return complete, currency, nil
}

// silentTasks returns the tasks one of whose sessions worked and yet sent no
// usage, so the cost on file is not the whole cost. A session worked when it
// was seen again a minute or more after it started. One whose usage billed
// elsewhere, to another task it held or to overhead, did send it.
func (s *Store) silentTasks(ctx context.Context, ids []string) (map[string]bool, error) {
	what := "sessions without usage of merged tasks"
	rows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT l.task_id
		   FROM agent_sessions s
		   JOIN leases l ON l.id = s.lease_id
		  WHERE l.task_id = ANY($1) AND s.last_seen_at >= s.started_at + interval '1 minute'
		    AND NOT EXISTS (
		      SELECT 1 FROM agent_sessions o JOIN agent_session_usage u ON u.agent_session_id = o.id
		       WHERE o.external_session_id = s.external_session_id)
		    AND NOT EXISTS (
		      SELECT 1 FROM project_overhead_usage p WHERE p.external_session_id = s.external_session_id)`, ids)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	tasks, err := collectRows(rows, what, func(r rowScanner) (string, error) {
		var id string
		err := r.Scan(&id)
		return id, err
	})
	out := make(map[string]bool, len(tasks))
	for _, id := range tasks {
		out[id] = true
	}
	return out, err
}

// addMicros is a + b in a new value; a nil a is nothing yet.
func addMicros(a, b *big.Int) *big.Int {
	if a == nil {
		return new(big.Int).Set(b)
	}
	return new(big.Int).Add(a, b)
}

// mergedSetups lists setups most expensive first, those with no price last.
func mergedSetups(bySetup map[model.Setup]*big.Int) []model.MergedTaskSetup {
	setups := make([]model.Setup, 0, len(bySetup))
	for s := range bySetup {
		setups = append(setups, s)
	}
	sort.Slice(setups, func(i, j int) bool {
		a, b := bySetup[setups[i]], bySetup[setups[j]]
		switch {
		case (a == nil) != (b == nil):
			return a != nil
		case a != nil && a.Cmp(b) != 0:
			return a.Cmp(b) > 0
		}
		return setups[i].String() < setups[j].String()
	})
	out := make([]model.MergedTaskSetup, len(setups))
	for i, s := range setups {
		out[i].Setup = s
		if m := bySetup[s]; m != nil {
			out[i].CostAmount = formatMicros(m)
		}
	}
	return out
}

// fillIntended sets the setup each task was claimed for: the latest one a
// claimer stated, else the latest one recommended. A stated one wins because a
// lease that lapsed is claimed again by a hook, which states nothing.
func (s *Store) fillIntended(ctx context.Context, ids []string, byID map[string]*model.MergedTask) error {
	what := "intended setups of merged tasks"
	rows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT ON (task_id) `+leaseColumns+` FROM leases
		  WHERE task_id = ANY($1) AND setup_agent IS NOT NULL
		  ORDER BY task_id, setup_chosen DESC, id DESC`, ids)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	leases, err := collectRows(rows, what, scanLease)
	for _, l := range leases {
		byID[l.TaskID].Intended, byID[l.TaskID].IntendedChosen = l.Setup, l.SetupChosen
	}
	return err
}

func (s *Store) fillMergedPRs(ctx context.Context, ids []string, byID map[string]*model.MergedTask) error {
	rows, err := s.db.QueryContext(ctx,
		`SELECT task_id, repo, number, coalesce(url, '') FROM github_pull_requests
		  WHERE task_id = ANY($1) AND merged_at IS NOT NULL
		  ORDER BY merged_at, repo, number`, ids)
	if err != nil {
		return fmt.Errorf("pull requests of merged tasks: %w", err)
	}
	prs, err := groupRows(rows, "pull requests of merged tasks", func(r rowScanner) (string, model.MergedTaskPR, error) {
		var task string
		var pr model.MergedTaskPR
		err := r.Scan(&task, &pr.Repo, &pr.Number, &pr.URL)
		return task, pr, err
	})
	for task, list := range prs {
		byID[task].PRs = list
	}
	return err
}

// firstChecksGrace is how long after a pull request opened its first head's
// checks may start and still count as that head's. Checks start when the pull
// request opens, so without it the first head would lose to an earlier push
// that ran its own.
const firstChecksGrace = time.Minute

// fillFirstChecks says whether the checks passed the first time: how the first
// run of each workflow ended on the first head of the task's first merged pull
// request.
//
// github_pull_requests keeps only the latest head, so the earlier ones come
// from the pushes to the task's branch. When the latest head is not among
// those pushes, the branch's history is not on record and the answer is
// unknown. It is unknown too when no run is on record or one was cancelled
// before it said anything.
func (s *Store) fillFirstChecks(ctx context.Context, ids []string, byID map[string]*model.MergedTask) error {
	rows, err := s.db.QueryContext(ctx,
		`WITH pr AS (
		   SELECT DISTINCT ON (task_id) task_id, repo, head_sha, opened_at, merged_at
		     FROM github_pull_requests
		    WHERE task_id = ANY($1) AND merged_at IS NOT NULL AND opened_at IS NOT NULL
		    ORDER BY task_id, opened_at, repo, number
		 )
		 SELECT pr.task_id, r.head_sha, pr.opened_at, r.started_at, coalesce(r.conclusion, '')
		   FROM pr
		   JOIN task_commits c ON c.task_id = pr.task_id AND c.repo = pr.repo AND c.source = 'branch_push'
		   JOIN github_ci_runs r ON r.repo = c.repo AND r.head_sha = c.sha AND r.started_at < pr.merged_at
		  WHERE EXISTS (
		      SELECT 1 FROM task_commits h
		       WHERE h.task_id = pr.task_id AND h.repo = pr.repo AND h.sha = pr.head_sha AND h.source = 'branch_push')
		    AND NOT EXISTS (
		      SELECT 1 FROM github_ci_runs e
		       WHERE e.repo = r.repo AND e.head_sha = r.head_sha AND e.workflow = r.workflow
		         AND e.started_at < r.started_at)`, ids)
	if err != nil {
		return fmt.Errorf("first checks of merged tasks: %w", err)
	}
	runs, err := groupRows(rows, "first checks of merged tasks", func(r rowScanner) (string, firstRun, error) {
		var task string
		var run firstRun
		err := r.Scan(&task, &run.sha, &run.opened, &run.started, &run.conclusion)
		return task, run, err
	})
	for task, rs := range runs {
		byID[task].FirstChecks = firstChecks(rs)
	}
	return err
}

// firstRun is the first run of one workflow on one pushed commit of a pull
// request that opened at opened.
type firstRun struct {
	sha             string
	opened, started time.Time
	conclusion      string
}

// firstChecks picks the first head and judges its runs. That head is the last
// commit whose checks began before the pull request opened, give or take
// firstChecksGrace, else the first one checked after.
func firstChecks(runs []firstRun) string {
	began := map[string]time.Time{}
	for _, r := range runs {
		if t, ok := began[r.sha]; !ok || r.started.Before(t) {
			began[r.sha] = r.started
		}
	}
	first := ""
	for _, sha := range slices.Sorted(maps.Keys(began)) {
		if first == "" {
			first = sha
			continue
		}
		opened := runs[0].opened.Add(firstChecksGrace)
		at, best := began[sha], began[first]
		if at.Before(opened) {
			if !best.Before(opened) || at.After(best) {
				first = sha
			}
		} else if !best.Before(opened) && at.Before(best) {
			first = sha
		}
	}
	succeeded, unsure := false, false
	for _, r := range runs {
		if r.sha != first {
			continue
		}
		switch r.conclusion {
		case "success":
			succeeded = true
		case "skipped", "neutral":
		case "failure", "timed_out", "startup_failure":
			return model.FirstChecksFailed
		default:
			unsure = true
		}
	}
	if succeeded && !unsure {
		return model.FirstChecksPassed
	}
	return model.FirstChecksUnknown
}

// fillAftermath sets what happened after the merge: a reopen, and bug tasks
// filed as a follow-up.
func (s *Store) fillAftermath(ctx context.Context, ids []string, byID map[string]*model.MergedTask) error {
	rows, err := s.db.QueryContext(ctx,
		`SELECT entity_id, change->>'old', at FROM state_log
		  WHERE entity_kind = 'task' AND entity_id = ANY($1)
		    AND change->>'field' = 'state' AND change->>'new' = 'ready'`, ids)
	if err != nil {
		return fmt.Errorf("reopens of merged tasks: %w", err)
	}
	type reopen struct {
		from string
		at   time.Time
	}
	reopens, err := groupRows(rows, "reopens of merged tasks", func(r rowScanner) (string, reopen, error) {
		var task string
		var re reopen
		err := r.Scan(&task, &re.from, &re.at)
		return task, re, err
	})
	if err != nil {
		return err
	}
	for task, list := range reopens {
		t := byID[task]
		t.Reopened = slices.ContainsFunc(list, func(re reopen) bool {
			return deliveredStateSet[re.from] && !re.at.Before(t.MergedAt)
		})
	}

	rows, err = s.db.QueryContext(ctx,
		`SELECT e.to_task, f.id, f.created_at FROM task_edges e
		   JOIN tasks f ON f.id = e.from_task AND f.kind = 'bug' AND f.deleted_at IS NULL
		  WHERE e.type = 'followUpTo' AND e.to_task = ANY($1)
		  ORDER BY f.created_at, f.id`, ids)
	if err != nil {
		return fmt.Errorf("fixes of merged tasks: %w", err)
	}
	type fix struct {
		id string
		at time.Time
	}
	fixes, err := groupRows(rows, "fixes of merged tasks", func(r rowScanner) (string, fix, error) {
		var task string
		var f fix
		err := r.Scan(&task, &f.id, &f.at)
		return task, f, err
	})
	for task, list := range fixes {
		t := byID[task]
		for _, f := range list {
			if !f.at.Before(t.MergedAt) {
				t.Fixes = append(t.Fixes, f.id)
			}
		}
	}
	return err
}

// mergedPeriods totals tasks for the whole window and, when split is set, for
// the tasks merged before that day and those merged from it on.
func mergedPeriods(tasks []model.MergedTask, costs map[string]*big.Int, split time.Time) []model.MergedTaskPeriod {
	periods := []model.MergedTaskPeriod{{Label: model.PeriodAll, Totals: mergedTotals(tasks, costs)}}
	if split.IsZero() {
		return periods
	}
	var before, after []model.MergedTask
	for _, t := range tasks {
		if t.MergedAt.Before(split) {
			before = append(before, t)
		} else {
			after = append(after, t)
		}
	}
	return append(periods,
		model.MergedTaskPeriod{Label: model.PeriodBefore, Totals: mergedTotals(before, costs)},
		model.MergedTaskPeriod{Label: model.PeriodAfter, Totals: mergedTotals(after, costs)})
}

// mergedTotals sums tasks per kind, the row for every kind first. costs holds
// the exact cost of each covered task.
func mergedTotals(tasks []model.MergedTask, costs map[string]*big.Int) []model.MergedTaskTotals {
	byKind := map[string][]model.MergedTask{}
	for _, t := range tasks {
		byKind[t.Kind] = append(byKind[t.Kind], t)
	}
	out := []model.MergedTaskTotals{mergedTotal("", tasks, costs)}
	for _, kind := range slices.Sorted(maps.Keys(byKind)) {
		out = append(out, mergedTotal(kind, byKind[kind], costs))
	}
	return out
}

func mergedTotal(kind string, tasks []model.MergedTask, costs map[string]*big.Int) model.MergedTaskTotals {
	total := model.MergedTaskTotals{Kind: kind, Tasks: len(tasks)}
	var known []*big.Int
	sum := new(big.Int)
	for _, t := range tasks {
		if c := costs[t.Task]; c != nil {
			known = append(known, c)
			sum.Add(sum, c)
		}
		switch t.FirstChecks {
		case model.FirstChecksPassed:
			total.FirstChecksPassed++
			total.FirstChecksKnown++
		case model.FirstChecksFailed:
			total.FirstChecksKnown++
		}
		if t.Reopened {
			total.Reopened++
		}
		if len(t.Fixes) > 0 {
			total.WithFixes++
		}
	}
	total.Covered = len(known)
	if len(known) == 0 {
		return total
	}
	slices.SortFunc(known, (*big.Int).Cmp)
	mid := len(known) / 2
	median := known[mid]
	if len(known)%2 == 0 {
		median = divMicros(addMicros(known[mid-1], known[mid]), 2)
	}
	total.Cost = formatMicros(sum)
	total.CostPerTask = formatMicros(divMicros(sum, len(known)))
	total.CostMedian = formatMicros(median)
	return total
}

// divMicros is a / n rounded half up; a is never negative here.
func divMicros(a *big.Int, n int) *big.Int {
	d := big.NewInt(int64(n))
	return new(big.Int).Div(new(big.Int).Add(a, big.NewInt(int64(n/2))), d)
}
