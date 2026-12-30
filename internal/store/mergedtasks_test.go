package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// mergedDay is when the tasks of these tests merge, unless they say otherwise.
var mergedDay = time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)

type mergedFixture struct {
	t *testing.T
	s *Store
	n int // makes generated keys unique
}

func newMergedFixture(t *testing.T) *mergedFixture {
	t.Helper()
	s := openTestStore(t)
	f := &mergedFixture{t: t, s: s}
	for id, key := range map[string]string{"demo": "DEMO", "other": "OTH"} {
		if err := s.CreateProject(context.Background(), id, id, key); err != nil {
			t.Fatal(err)
		}
	}
	f.exec(`INSERT INTO actors (id, kind, display_name) VALUES ('ann', 'human', 'Ann')`)
	return f
}

func (f *mergedFixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.s.db.Exec(q, args...); err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
}

// task adds a task created a month before mergedDay.
func (f *mergedFixture) task(id, kind string) {
	f.t.Helper()
	f.exec(`INSERT INTO tasks (id, project_id, title, priority, kind, state, created_at, updated_at)
	        VALUES ($1, 'demo', $2, 'medium', $3, 'ready', $4, $4)`, id, "Title of "+id, kind, mergedDay.AddDate(0, -1, 0))
}

func (f *mergedFixture) move(id, from, to string, at time.Time) {
	f.t.Helper()
	_, _, err := f.s.RecordEvent(f.t.Context(), "cli", nextExt(f.t), "task.state", nil, func(tx *sql.Tx, eventID int64) error {
		return LogChange(tx, "task", id, eventID, map[string]string{"field": "state", "old": from, "new": to})
	})
	if err != nil {
		f.t.Fatal(err)
	}
	f.exec(`UPDATE state_log SET at = $1 WHERE id = (SELECT max(id) FROM state_log)`, at)
	f.exec(`UPDATE tasks SET state = $2 WHERE id = $1`, id, to)
}

func (f *mergedFixture) merged(id, kind string, at time.Time) {
	f.t.Helper()
	f.task(id, kind)
	f.move(id, "in_review", "merged", at)
}

// session adds a lease and an agent session on the task and returns the
// session's id.
func (f *mergedFixture) session(task string) int64 {
	f.t.Helper()
	f.n++
	var id int64
	err := f.s.db.QueryRow(
		`WITH l AS (
		   INSERT INTO leases (task_id, actor_id, worktree, acquired_at, expires_at, released_at)
		   VALUES ($1, 'ann', $2, $3, $3, $3) RETURNING id)
		 INSERT INTO agent_sessions (lease_id, agent, external_session_id, started_at, last_seen_at)
		 SELECT id, 'claude-code', $2, $3, $3 FROM l RETURNING id`,
		task, fmt.Sprintf("s%d", f.n), mergedDay).Scan(&id)
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

// usage bills 100 tokens; cost "" is a model with no price.
func (f *mergedFixture) usage(session int64, modelName, effort, cost, currency string) {
	f.t.Helper()
	f.exec(`INSERT INTO agent_session_usage (agent_session_id, usage_day, model, effort, input_tokens, cost_amount, cost_currency)
	        VALUES ($1, $2, $3, $4, 100, NULLIF($5, '')::numeric, $6)`, session, mergedDay, modelName, effort, cost, currency)
}

func (f *mergedFixture) pr(task string, number int, head string, opened, merged time.Time) {
	f.t.Helper()
	f.exec(`INSERT INTO github_pull_requests (repo, number, state, task_id, head_sha, url, opened_at, merged_at)
	        VALUES ('acme/widgets', $1, 'merged', $2, $3, $4, $5, $6)`,
		number, task, head, fmt.Sprintf("https://example.com/pr/%d", number), opened, merged)
}

func (f *mergedFixture) push(task string, shas ...string) {
	f.t.Helper()
	for _, sha := range shas {
		f.exec(`INSERT INTO task_commits (task_id, repo, sha, source, seen_at)
		        VALUES ($1, 'acme/widgets', $2, 'branch_push', $3)`, task, sha, mergedDay)
	}
}

func (f *mergedFixture) ci(sha, workflow, conclusion string, at time.Time) {
	f.t.Helper()
	f.exec(`INSERT INTO github_ci_runs (repo, head_sha, workflow, status, conclusion, started_at)
	        VALUES ('acme/widgets', $1, $2, 'completed', NULLIF($3, ''), $4)`, sha, workflow, conclusion, at)
}

func (f *mergedFixture) read(opts MergedTasksOpts) (model.MergedTasks, map[string]model.MergedTask) {
	f.t.Helper()
	got, err := f.s.MergedTasks(f.t.Context(), "demo", opts)
	if err != nil {
		f.t.Fatal(err)
	}
	byID := map[string]model.MergedTask{}
	for _, t := range got.Tasks {
		byID[t.Task] = t
	}
	return got, byID
}

func TestMergedTasksWindow(t *testing.T) {
	f := newMergedFixture(t)
	f.merged("DEMO-1", "bug", mergedDay.AddDate(0, 0, -10))
	f.merged("DEMO-2", "bug", mergedDay)
	// Reopened and merged again: it counts once, at its first merge.
	f.merged("DEMO-3", "chore", mergedDay.Add(-time.Hour))
	f.move("DEMO-3", "merged", "ready", mergedDay.AddDate(0, 0, 3))
	f.move("DEMO-3", "in_review", "merged", mergedDay.AddDate(0, 0, 5))
	f.task("DEMO-4", "bug") // never merged
	f.merged("DEMO-5", "bug", mergedDay)
	f.exec(`UPDATE tasks SET deleted_at = now() WHERE id = 'DEMO-5'`)
	f.merged("DEMO-6", "feature", mergedDay) // a parent: its child holds the work
	f.exec(`INSERT INTO task_edges (from_task, to_task, type, created_at) VALUES ('DEMO-2', 'DEMO-6', 'childOf', now())`)
	f.merged("DEMO-7", "bug", mergedDay)
	f.exec(`UPDATE tasks SET project_id = 'other' WHERE id = 'DEMO-7'`)

	ids := func(m model.MergedTasks) (out []string) {
		for _, t := range m.Tasks {
			out = append(out, t.Task)
		}
		return out
	}
	all, _ := f.read(MergedTasksOpts{})
	if got, want := ids(all), []string{"DEMO-2", "DEMO-3", "DEMO-1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("tasks = %v, want %v", got, want)
	}
	day := mergedDay.Truncate(24 * time.Hour)
	one, _ := f.read(MergedTasksOpts{From: day, To: day})
	if got, want := ids(one), []string{"DEMO-2", "DEMO-3"}; !reflect.DeepEqual(got, want) {
		t.Errorf("tasks merged on the day = %v, want %v", got, want)
	}
	if one.From != "2026-05-10" || one.To != "2026-05-10" || one.Split != "" {
		t.Errorf("window = %q..%q split %q", one.From, one.To, one.Split)
	}
	empty, _ := f.read(MergedTasksOpts{To: day.AddDate(-1, 0, 0)})
	if len(empty.Tasks) != 0 || empty.Tasks == nil ||
		!reflect.DeepEqual(empty.Periods, []model.MergedTaskPeriod{{Label: "all", Totals: []model.MergedTaskTotals{{}}}}) {
		t.Errorf("empty window = %+v", empty)
	}
	if _, err := f.s.MergedTasks(t.Context(), "nope", MergedTasksOpts{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown project: err = %v, want ErrNotFound", err)
	}
}

func TestMergedTasksCost(t *testing.T) {
	f := newMergedFixture(t)
	for i, kind := range []string{"bug", "bug", "bug", "chore", "chore", "bug"} {
		f.merged(fmt.Sprintf("DEMO-%d", i+1), kind, mergedDay)
	}
	// DEMO-1: two leases, two setups, a dated snapshot of one among them.
	a, b := f.session("DEMO-1"), f.session("DEMO-1")
	f.usage(a, "model-a", "high", "1.000001", "USD")
	f.usage(b, "model-a-20260101", "high", "0.5", "USD")
	f.usage(b, "model-b", "", "2", "USD")
	// DEMO-2: one model has no price. DEMO-3: nothing has. DEMO-4: no usage,
	// though an agent worked on it. DEMO-5: another currency.
	c := f.session("DEMO-2")
	f.usage(c, "model-a", "low", "3", "USD")
	f.usage(c, "model-new", "low", "", "USD")
	f.usage(f.session("DEMO-3"), "model-new", "low", "", "USD")
	f.session("DEMO-4")
	f.usage(f.session("DEMO-5"), "model-a", "low", "9", "EUR")
	f.usage(f.session("DEMO-6"), "model-a", "low", "0.5", "USD")

	got, byID := f.read(MergedTasksOpts{})
	if got.Currency != "USD" {
		t.Errorf("currency = %s", got.Currency)
	}
	for id, want := range map[string]struct{ telemetry, cost string }{
		"DEMO-1": {"complete", "3.500001"},
		"DEMO-2": {"partial", "3.000000"},
		"DEMO-3": {"partial", ""},
		"DEMO-4": {"none", ""},
		"DEMO-5": {"partial", ""},
		"DEMO-6": {"complete", "0.500000"},
	} {
		if g := byID[id]; g.Telemetry != want.telemetry || g.CostAmount != want.cost {
			t.Errorf("%s = %s %q, want %s %q", id, g.Telemetry, g.CostAmount, want.telemetry, want.cost)
		}
	}
	setup := func(m, effort, cost string) model.MergedTaskSetup {
		return model.MergedTaskSetup{Setup: model.Setup{Agent: "claude-code", Model: m, Effort: effort}, CostAmount: cost}
	}
	if want := []model.MergedTaskSetup{setup("model-b", "", "2.000000"), setup("model-a", "high", "1.500001")}; !reflect.DeepEqual(byID["DEMO-1"].Setups, want) {
		t.Errorf("DEMO-1 setups = %+v, want %+v", byID["DEMO-1"].Setups, want)
	}
	unpriced := setup("model-new", "low", "")
	unpriced.UnpricedTokens = 100
	if want := []model.MergedTaskSetup{setup("model-a", "low", "3.000000"), unpriced}; !reflect.DeepEqual(byID["DEMO-2"].Setups, want) {
		t.Errorf("DEMO-2 setups = %+v, want %+v", byID["DEMO-2"].Setups, want)
	}
	for id, want := range map[string]int64{"DEMO-1": 0, "DEMO-2": 100, "DEMO-3": 100} {
		var unpriced int64
		for _, s := range byID[id].Setups {
			unpriced += s.UnpricedTokens
		}
		if unpriced != want {
			t.Errorf("%s: %d unpriced tokens, want %d", id, unpriced, want)
		}
	}
	// Only the two complete tasks are averaged, and the rows say so.
	want := []model.MergedTaskTotals{
		{Tasks: 6, Covered: 2, Cost: "4.000001", CostPerTask: "2.000001", CostMedian: "2.000001"},
		{Kind: "bug", Tasks: 4, Covered: 2, Cost: "4.000001", CostPerTask: "2.000001", CostMedian: "2.000001"},
		{Kind: "chore", Tasks: 2},
	}
	if !reflect.DeepEqual(got.Periods[0].Totals, want) {
		t.Errorf("totals = %+v\nwant     %+v", got.Periods[0].Totals, want)
	}
}

// TestMergedTasksIntended: the latest stated setup wins over a recommendation
// made since, the latest recommendation over an earlier one.
// A task is only fully covered when every session that worked on it sent usage.
func TestMergedTasksSilentSession(t *testing.T) {
	f := newMergedFixture(t)
	worked := func(session int64) {
		f.exec(`UPDATE agent_sessions SET last_seen_at = started_at + interval '1 hour' WHERE id = $1`, session)
	}
	for _, id := range []string{"DEMO-1", "DEMO-2", "DEMO-3", "DEMO-4"} {
		f.merged(id, "bug", mergedDay)
		f.usage(f.session(id), "m1", "high", "2.00", "USD")
	}
	worked(f.session("DEMO-1")) // an hour of work, no usage
	f.session("DEMO-2")         // opened and closed at once
	// The same session held DEMO-3 and DEMO-4, and all it used billed to DEMO-4.
	idle, busy := f.session("DEMO-3"), f.session("DEMO-4")
	f.exec(`UPDATE agent_sessions SET external_session_id = 'both' WHERE id = ANY($1)`, []int64{idle, busy})
	worked(idle)
	worked(busy)
	f.usage(busy, "m1", "high", "1.00", "USD")

	got, byID := f.read(MergedTasksOpts{})
	for id, want := range map[string]string{
		"DEMO-1": model.TelemetryPartial, "DEMO-2": model.TelemetryComplete,
		"DEMO-3": model.TelemetryComplete, "DEMO-4": model.TelemetryComplete,
	} {
		if byID[id].Telemetry != want {
			t.Errorf("%s telemetry = %s, want %s", id, byID[id].Telemetry, want)
		}
	}
	if all := got.Periods[0].Totals[0]; all.Covered != 3 || all.Cost != "7.000000" {
		t.Errorf("totals = %d covered, cost %s; want 3 and 7.000000", all.Covered, all.Cost)
	}
}

func TestMergedTasksIntended(t *testing.T) {
	f := newMergedFixture(t)
	claim := func(task, setupModel string, chosen bool) {
		f.exec(`UPDATE leases SET setup_agent = 'claude-code', setup_model = $2, setup_effort = 'low', setup_chosen = $3
		         WHERE id = (SELECT lease_id FROM agent_sessions WHERE id = $1)`, f.session(task), setupModel, chosen)
	}
	for _, id := range []string{"DEMO-1", "DEMO-2", "DEMO-3"} {
		f.merged(id, "bug", mergedDay)
	}
	claim("DEMO-1", "model-a", true)
	claim("DEMO-1", "model-b", true)
	claim("DEMO-1", "model-c", false)
	claim("DEMO-2", "model-a", false)
	claim("DEMO-2", "model-b", false)
	f.session("DEMO-2")
	f.session("DEMO-3")

	_, byID := f.read(MergedTasksOpts{})
	for id, want := range map[string]string{"DEMO-1": "model-b", "DEMO-2": "model-b"} {
		if got := byID[id]; got.Intended == nil || got.Intended.Model != want || got.IntendedChosen != (id == "DEMO-1") {
			t.Errorf("%s = %+v, chosen %v; want %s", id, got.Intended, got.IntendedChosen, want)
		}
	}
	if got := byID["DEMO-3"].Intended; got != nil {
		t.Errorf("DEMO-3 = %+v, want none: its claim recorded none", got)
	}
}

func TestMergedTasksSplit(t *testing.T) {
	f := newMergedFixture(t)
	split := mergedDay.Truncate(24 * time.Hour)
	for i, at := range []time.Time{split.Add(-time.Second), split, split.AddDate(0, 0, 1)} {
		id := fmt.Sprintf("DEMO-%d", i+1)
		f.merged(id, "bug", at)
		f.usage(f.session(id), "model-a", "low", fmt.Sprint(i+1), "USD")
	}
	got, _ := f.read(MergedTasksOpts{Split: split})
	if len(got.Periods) != 3 || got.Split != "2026-05-10" {
		t.Fatalf("periods = %+v split %q", got.Periods, got.Split)
	}
	for i, want := range []struct {
		label        string
		tasks        int
		mean, median string
	}{{"all", 3, "2.000000", "2.000000"}, {"before", 1, "1.000000", "1.000000"}, {"after", 2, "2.500000", "2.500000"}} {
		p := got.Periods[i]
		if p.Label != want.label || p.Totals[0].Tasks != want.tasks || p.Totals[0].CostPerTask != want.mean || p.Totals[0].CostMedian != want.median {
			t.Errorf("period %d = %+v, want %+v", i, p, want)
		}
	}
}

func TestMergedTasksFirstChecks(t *testing.T) {
	opened, merged := mergedDay.Add(-2*time.Hour), mergedDay
	for name, c := range map[string]struct {
		pushes []string
		runs   func(f *mergedFixture)
		want   string
	}{
		"passed": {[]string{"a"}, func(f *mergedFixture) {
			f.ci("a", "ci", "success", opened.Add(5*time.Second))
			f.ci("a", "docs", "skipped", opened.Add(5*time.Second))
		}, "passed"},
		"failed, then fixed": {[]string{"a", "b"}, func(f *mergedFixture) {
			f.ci("a", "ci", "failure", opened.Add(5*time.Second))
			f.ci("b", "ci", "success", opened.Add(time.Hour))
		}, "failed"},
		"passed, a later push failed": {[]string{"a", "b", "c"}, func(f *mergedFixture) {
			f.ci("a", "ci", "success", opened.Add(5*time.Second))
			f.ci("b", "ci", "failure", opened.Add(time.Hour))
			f.ci("c", "ci", "success", opened.Add(90*time.Minute))
		}, "passed"},
		"passed only when run again": {[]string{"a"}, func(f *mergedFixture) {
			f.ci("a", "ci", "failure", opened.Add(5*time.Second))
			f.ci("a", "ci", "success", opened.Add(time.Hour))
		}, "failed"},
		"one workflow failed": {[]string{"a"}, func(f *mergedFixture) {
			f.ci("a", "ci", "success", opened.Add(5*time.Second))
			f.ci("a", "lint", "timed_out", opened.Add(6*time.Second))
		}, "failed"},
		"pushed and checked before it opened": {[]string{"a", "b"}, func(f *mergedFixture) {
			f.ci("a", "ci", "failure", opened.Add(-time.Hour))
			f.ci("b", "ci", "success", opened.Add(-time.Minute))
		}, "passed"},
		"an early push, then the head it opened with": {[]string{"a", "b"}, func(f *mergedFixture) {
			f.ci("a", "ci", "failure", opened.Add(-time.Hour))
			f.ci("b", "ci", "success", opened.Add(10*time.Second))
		}, "passed"},
		"checks queued for a while": {[]string{"a", "b"}, func(f *mergedFixture) {
			f.ci("a", "ci", "failure", opened.Add(10*time.Minute))
			f.ci("b", "ci", "success", opened.Add(20*time.Minute))
		}, "failed"},
		"cancelled": {[]string{"a", "b"}, func(f *mergedFixture) {
			f.ci("a", "ci", "cancelled", opened.Add(5*time.Second))
			f.ci("b", "ci", "success", opened.Add(time.Hour))
		}, "unknown"},
		"still running": {[]string{"a"}, func(f *mergedFixture) { f.ci("a", "ci", "", opened.Add(5*time.Second)) }, "unknown"},
		"only skipped":  {[]string{"a"}, func(f *mergedFixture) { f.ci("a", "ci", "skipped", opened.Add(5*time.Second)) }, "unknown"},
		"no runs":       {[]string{"a"}, func(*mergedFixture) {}, "unknown"},
		"run after the merge": {[]string{"a"}, func(f *mergedFixture) {
			f.ci("a", "ci", "success", merged.Add(time.Minute))
		}, "unknown"},
		"pushes not on record": {nil, func(f *mergedFixture) { f.ci("a", "ci", "success", opened.Add(5*time.Second)) }, "unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newMergedFixture(t)
			f.merged("DEMO-1", "bug", merged)
			head := "a"
			if n := len(c.pushes); n > 0 {
				head = c.pushes[n-1]
			}
			f.pr("DEMO-1", 7, head, opened, merged)
			f.push("DEMO-1", c.pushes...)
			c.runs(f)
			got, byID := f.read(MergedTasksOpts{})
			if byID["DEMO-1"].FirstChecks != c.want {
				t.Errorf("first checks = %s, want %s", byID["DEMO-1"].FirstChecks, c.want)
			}
			total := got.Periods[0].Totals[0]
			known, passed := 1, 0
			switch c.want {
			case "unknown":
				known = 0
			case "passed":
				passed = 1
			}
			if total.FirstChecksKnown != known || total.FirstChecksPassed != passed {
				t.Errorf("totals = %d of %d, want %d of %d", total.FirstChecksPassed, total.FirstChecksKnown, passed, known)
			}
			if want := []model.MergedTaskPR{{Repo: "acme/widgets", Number: 7, URL: "https://example.com/pr/7"}}; !reflect.DeepEqual(byID["DEMO-1"].PRs, want) {
				t.Errorf("PRs = %+v", byID["DEMO-1"].PRs)
			}
		})
	}
}

func TestMergedTasksAftermath(t *testing.T) {
	f := newMergedFixture(t)
	f.merged("DEMO-1", "bug", mergedDay)
	f.move("DEMO-1", "deployed_dev", "ready", mergedDay.AddDate(0, 0, 1))
	// An abandoned task taken up again before its merge did not come back
	// after one.
	f.task("DEMO-2", "bug")
	f.move("DEMO-2", "abandoned", "ready", mergedDay.AddDate(0, 0, -2))
	f.move("DEMO-2", "in_review", "merged", mergedDay)

	follow := func(id, kind string, created time.Time) {
		f.task(id, kind)
		f.exec(`UPDATE tasks SET created_at = $2 WHERE id = $1`, id, created)
		f.exec(`INSERT INTO task_edges (from_task, to_task, type, created_at) VALUES ($1, 'DEMO-2', 'followUpTo', now())`, id)
	}
	follow("DEMO-10", "bug", mergedDay.AddDate(0, 0, 2))
	follow("DEMO-11", "bug", mergedDay.Add(-time.Hour)) // filed while the work was going on
	follow("DEMO-12", "chore", mergedDay.AddDate(0, 0, 2))
	follow("DEMO-13", "bug", mergedDay.AddDate(0, 0, 1))
	f.exec(`UPDATE tasks SET deleted_at = now() WHERE id = 'DEMO-13'`)

	got, byID := f.read(MergedTasksOpts{})
	if a, b := byID["DEMO-1"], byID["DEMO-2"]; !a.Reopened || b.Reopened {
		t.Errorf("reopened = %v and %v, want true and false", a.Reopened, b.Reopened)
	}
	if want := []string{"DEMO-10"}; !reflect.DeepEqual(byID["DEMO-2"].Fixes, want) || len(byID["DEMO-1"].Fixes) != 0 {
		t.Errorf("fixes = %v and %v, want none and %v", byID["DEMO-1"].Fixes, byID["DEMO-2"].Fixes, want)
	}
	if total := got.Periods[0].Totals[0]; total.Reopened != 1 || total.WithFixes != 1 {
		t.Errorf("totals = %+v, want 1 reopened and 1 with fixes", total)
	}
}
