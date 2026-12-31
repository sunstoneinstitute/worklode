package store

import (
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

const usd = int64(1_000_000)

// runFixture is a store with one project that has one repository, a person, a
// clock to move, and helpers that fail the test on error.
type runFixture struct {
	*testing.T
	s   *Store
	now *time.Time
	n   int
}

func newRunFixture(t *testing.T) *runFixture {
	t.Helper()
	s, now := openLeaseStore(t)
	if err := s.AddRepo(t.Context(), "horndb", "sunstone/horndb"); err != nil {
		t.Fatal(err)
	}
	return &runFixture{T: t, s: s, now: now}
}

func (f *runFixture) task() *model.Task {
	f.Helper()
	return createTask(f.T, f.s, leaseTestNow, defaultTaskInput())
}

func (f *runFixture) limits() model.RunLimits {
	return model.RunLimits{Projects: []string{"horndb"}, MaxAgents: 5, BudgetMicros: 100 * usd, TaskMicros: 10 * usd,
		ExpiresAt: f.now.Add(10 * time.Hour), MaxRestarts: 2, MaxRepairs: 2, MayMerge: true}
}

// start begins a run and takes it over as runner "r1", with epoch 1.
func (f *runFixture) start(change func(*model.RunLimits)) *model.Run {
	f.Helper()
	l := f.limits()
	if change != nil {
		change(&l)
	}
	r, err := f.s.StartRun(f.Context(), "stig", model.StartRunInput{Limits: l, PolicyVersion: "1"})
	if err != nil {
		f.Fatalf("StartRun: %v", err)
	}
	if r, err = f.s.RunnerBeat(f.Context(), r.ID, "stig", model.RunnerInput{Runner: "r1", OnPlan: l.OnPlan}); err != nil {
		f.Fatalf("take over: %v", err)
	}
	return r
}

func (f *runFixture) req() string { f.n++; return fmt.Sprintf("req-%d", f.n) }

func (f *runFixture) next(r *model.Run) *model.NextAttemptResponse {
	f.Helper()
	out, err := f.s.NextAttempt(f.Context(), r.ID, model.NextAttemptInput{Epoch: 1, RequestID: f.req()})
	if err != nil {
		f.Fatalf("NextAttempt: %v", err)
	}
	return out
}

func (f *runFixture) mustNext(r *model.Run) *model.NextAttemptResponse {
	f.Helper()
	out := f.next(r)
	if out.Attempt == nil || out.TaskToken == "" {
		f.Fatalf("NextAttempt = %+v, want an attempt with a token", out)
	}
	return out
}

func (f *runFixture) settle(r *model.Run, agentID, spent int64, o model.AgentOutcome) *model.RunAgent {
	f.Helper()
	g, err := f.s.ReportAgent(f.Context(), r.ID, agentID, model.ReportAgentInput{Epoch: 1, SpentMicros: spent, Outcome: o})
	if err != nil {
		f.Fatalf("ReportAgent: %v", err)
	}
	return g
}

func (f *runFixture) update(r *model.Run, attemptID int64, in model.UpdateAttemptInput) *model.RunAttempt {
	f.Helper()
	in.Epoch = 1
	a, err := f.s.UpdateAttempt(f.Context(), r.ID, attemptID, in)
	if err != nil {
		f.Fatalf("UpdateAttempt: %v", err)
	}
	return a
}

func (f *runFixture) park(r *model.Run, attemptID int64, reason model.ParkReason) *model.RunAttempt {
	f.Helper()
	return f.update(r, attemptID, model.UpdateAttemptInput{State: new(model.AttemptParked), ParkReason: &reason})
}

// end stops the run, as a person does.
func (f *runFixture) end(r *model.Run) {
	f.Helper()
	if _, err := f.s.EndRun(f.Context(), r.ID, "stig", model.EndRunInput{}); err != nil {
		f.Fatalf("EndRun: %v", err)
	}
}

func (f *runFixture) run(id int64) *model.Run {
	f.Helper()
	r, err := f.s.GetRun(f.Context(), id)
	if err != nil {
		f.Fatalf("GetRun: %v", err)
	}
	return r
}

func (f *runFixture) exec(q string, args ...any) {
	f.Helper()
	if _, err := f.s.db.ExecContext(f.Context(), q, args...); err != nil {
		f.Fatalf("%s: %v", q, err)
	}
}

func (f *runFixture) count(q string, args ...any) (n int) {
	f.Helper()
	if err := f.s.db.QueryRowContext(f.Context(), q, args...).Scan(&n); err != nil {
		f.Fatalf("%s: %v", q, err)
	}
	return n
}

// finish moves a task and ends its lease, as done and abandon do.
func (f *runFixture) finish(taskID, from, to string) {
	f.Helper()
	if err := transition(f.T, f.s, *f.now, taskID, from, to); err != nil {
		f.Fatal(err)
	}
	if err := f.s.Tx(f.Context(), func(tx *sql.Tx) error { return CloseActiveLease(tx, *f.now, taskID) }); err != nil {
		f.Fatal(err)
	}
}

func wantErr(t *testing.T, what string, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Errorf("%s: error = %v, want %v", what, got, want)
	}
}

func TestStartRunRefuses(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	if err := f.s.CreateActor(t.Context(), "bot", "agent", "Bot", false); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, field string
		change      func(*model.RunLimits)
	}{
		{"no project", "projects", func(l *model.RunLimits) { l.Projects = []string{" "} }},
		{"unknown project", "projects", func(l *model.RunLimits) { l.Projects = append(l.Projects, "nope") }},
		{"unknown kind", "kinds", func(l *model.RunLimits) { l.Kinds = []string{"nope"} }},
		{"decision", "kinds", func(l *model.RunLimits) { l.Kinds = []string{"bug", "decision"} }},
		{"rally", "kinds", func(l *model.RunLimits) { l.Kinds = []string{"rally"} }},
		{"review", "kinds", func(l *model.RunLimits) { l.Kinds = []string{"review"} }},
		{"design", "kinds", func(l *model.RunLimits) { l.Kinds = []string{"design"} }},
		{"unknown task", "tasks", func(l *model.RunLimits) { l.Tasks = []string{"HDB-99"} }},
		{"no budget", "budget_micros", func(l *model.RunLimits) { l.BudgetMicros = 0 }},
		{"negative budget", "budget_micros", func(l *model.RunLimits) { l.BudgetMicros = -1 }},
		{"budget in the wrong unit", "budget_micros", func(l *model.RunLimits) { l.BudgetMicros = maxRunMicros + 1 }},
		{"no task budget", "task_micros", func(l *model.RunLimits) { l.TaskMicros = 0 }},
		{"budget below half a task", "task_micros", func(l *model.RunLimits) { l.TaskMicros = 2*l.BudgetMicros + 1 }},
		{"no agents", "max_agents", func(l *model.RunLimits) { l.MaxAgents = 0 }},
		{"too many agents", "max_agents", func(l *model.RunLimits) { l.MaxAgents = 21 }},
		{"negative restarts", "max_restarts", func(l *model.RunLimits) { l.MaxRestarts = -1 }},
		{"negative repairs", "max_repairs", func(l *model.RunLimits) { l.MaxRepairs = -1 }},
		{"no expiry", "expires_at", func(l *model.RunLimits) { l.ExpiresAt = time.Time{} }},
		{"expired", "expires_at", func(l *model.RunLimits) { l.ExpiresAt = *f.now }},
		{"too long", "expires_at", func(l *model.RunLimits) { l.ExpiresAt = f.now.Add(24*time.Hour + 2*time.Minute) }},
	} {
		l := f.limits()
		tc.change(&l)
		_, err := f.s.StartRun(t.Context(), "stig", model.StartRunInput{Limits: l, PolicyVersion: "1"})
		var fe *FieldError
		if !errors.As(err, &fe) || fe.Field != tc.field {
			t.Errorf("%s: error = %v, want a refusal of %s", tc.name, err, tc.field)
		}
	}
	for _, actor := range []string{"bot", "nobody", ""} {
		_, err := f.s.StartRun(t.Context(), actor, model.StartRunInput{Limits: f.limits(), PolicyVersion: "1"})
		wantErr(t, "start by "+actor, err, ErrForbidden)
	}
	_, err := f.s.StartRun(t.Context(), "stig", model.StartRunInput{Limits: f.limits()})
	wantErr(t, "no policy version", err, ErrInvalidInput)
	if n := f.count(`SELECT count(*) FROM runs`); n != 0 {
		t.Fatalf("%d runs exist after refusals, want none", n)
	}
}

// TestStartRunKeepsLimits also covers the clock allowance: a client whose
// clock runs a little ahead may still ask for 24 hours.
func TestStartRunKeepsLimits(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	task := f.task()
	r := f.start(func(l *model.RunLimits) {
		l.ExpiresAt = f.now.Add(24*time.Hour + 30*time.Second)
		l.Tasks = []string{task.ID, task.ID}
	})
	want := f.limits()
	want.ExpiresAt = f.now.Add(24 * time.Hour)
	want.Tasks = []string{task.ID}
	want.Kinds = []string{"bug", "chore", "feature"}
	if fmt.Sprint(r.Limits) != fmt.Sprint(want) {
		t.Errorf("limits = %+v, want %+v", r.Limits, want)
	}
	if r.AuthorizedBy != "stig" || r.PolicyVersion != "1" || r.State != model.RunActive {
		t.Errorf("run = %+v", r)
	}
	if n := f.count(`SELECT count(*) FROM events WHERE type = 'run.started' AND payload->>'authorized_by' = 'stig'
	                 AND payload->>'project' = 'horndb' AND (payload->>'run')::bigint = $1`, r.ID); n != 1 {
		t.Errorf("%d run.started events name the person and the run, want 1", n)
	}
}

func TestOneRunPerProject(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	if err := f.s.CreateProject(t.Context(), "other", "Other", "OTH"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.AddRepo(t.Context(), "other", "sunstone/other"); err != nil {
		t.Fatal(err)
	}
	in := model.StartRunInput{Limits: f.limits(), PolicyVersion: "1"}

	var wg sync.WaitGroup
	errs := make([]error, 10)
	for i := range errs {
		wg.Go(func() { _, errs[i] = f.s.StartRun(t.Context(), "stig", in) })
	}
	wg.Wait()
	wins := 0
	for _, err := range errs {
		if err == nil {
			wins++
		} else {
			wantErr(t, "a start beside another", err, ErrRunExists)
		}
	}
	if live := f.count(`SELECT count(*) FROM runs WHERE live`); wins == 0 || live != 1 {
		t.Fatalf("%d of 10 starts succeeded, and %d runs are live, want one", wins, live)
	}
	f.exec(`UPDATE runs SET epoch = 1, runner = 'r1' WHERE live`)
	_, err := f.s.StartRun(t.Context(), "stig", in)
	wantErr(t, "a start while a runner drives one", err, ErrRunExists)

	f.start(func(l *model.RunLimits) { l.Projects = []string{"other"} }) // another project is free
	runs, err := f.s.ListRuns(t.Context(), model.RunListParams{Project: "horndb", Live: true})
	if err != nil || len(runs) != 1 {
		t.Fatalf("live runs of horndb = %v, %v, want one", runs, err)
	}
	if _, err := f.s.EndRun(t.Context(), runs[0].ID, "stig", model.EndRunInput{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.StartRun(t.Context(), "stig", in); err != nil {
		t.Errorf("start after the first ended: %v", err)
	}
	if runs, _ = f.s.ListRuns(t.Context(), model.RunListParams{}); len(runs) != wins+2 || runs[0].State != model.RunActive || runs[2].State != model.RunEnded {
		t.Errorf("ListRuns = %+v, want %d, newest first", runs, wins+2)
	}
}

// TestStartRunNeedsOneRepository: one runner serves one repository, so the
// projects of a run have to share it. The refusal says what each one has.
func TestStartRunNeedsOneRepository(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	for _, p := range []string{"bare", "far"} {
		if err := f.s.CreateProject(t.Context(), p, p, strings.ToUpper(p)); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.s.AddRepo(t.Context(), "far", "sunstone/far"); err != nil {
		t.Fatal(err)
	}
	start := func(projects ...string) string {
		t.Helper()
		l := f.limits()
		l.Projects = projects
		_, err := f.s.StartRun(t.Context(), "stig", model.StartRunInput{Limits: l, PolicyVersion: "1"})
		var fe *FieldError
		if !errors.As(err, &fe) || fe.Field != "projects" {
			t.Fatalf("start with %v: %v, want a refusal of projects", projects, err)
		}
		return err.Error()
	}
	for _, tc := range []struct{ projects, want []string }{
		{[]string{"horndb", "far"}, []string{"horndb has sunstone/horndb", "far has sunstone/far"}},
		{[]string{"horndb", "bare"}, []string{"horndb has sunstone/horndb", "bare has none"}},
		{[]string{"bare"}, []string{"bare has none"}},
	} {
		msg := start(tc.projects...)
		for _, w := range tc.want {
			if !strings.Contains(msg, w) {
				t.Errorf("start with %v: %q does not say %q", tc.projects, msg, w)
			}
		}
	}
	if err := f.s.AddRepo(t.Context(), "horndb", "sunstone/second"); err != nil {
		t.Fatal(err)
	}
	if msg := start("horndb"); !strings.Contains(msg, "horndb has sunstone/horndb and sunstone/second") {
		t.Errorf("start with two repositories: %q", msg)
	}
}

// TestRunEligibility holds the preview and the claim to one predicate: every
// task left out of the preview is also refused by NextAttempt.
func TestRunEligibility(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	ok := f.task()
	other := f.task() // blocks one of the cases, so it is never closed

	spoil := map[string]func(id string){
		"human-only": func(id string) { f.exec(`UPDATE tasks SET human_only = true WHERE id = $1`, id) },
		"agent-filed": func(id string) {
			if err := f.s.EnsureSandboxActor(t.Context()); err != nil {
				t.Fatal(err)
			}
			f.exec(`UPDATE tasks SET created_by = $2 WHERE id = $1`, id, SandboxActor)
		},
		"secrets":             func(id string) { f.exec(`UPDATE tasks SET secrets = '["NPM_TOKEN"]' WHERE id = $1`, id) },
		"needs-decomposition": func(id string) { f.exec(`UPDATE tasks SET needs_decomposition = true WHERE id = $1`, id) },
		"assigned":            func(id string) { f.exec(`UPDATE tasks SET assignee = 'stig' WHERE id = $1`, id) },
		"kind":                func(id string) { f.exec(`UPDATE tasks SET kind = 'spike' WHERE id = $1`, id) },
		"decision":            func(id string) { seedDecision(t, f.s, id, "which") },
		"blocked": func(id string) {
			if err := addEdge(t, f.s, id, other.ID, "specDependsOn"); err != nil {
				t.Fatal(err)
			}
		},
		"children": func(id string) {
			child := f.task()
			if err := addEdge(t, f.s, child.ID, id, "childOf"); err != nil {
				t.Fatal(err)
			}
			f.exec(`UPDATE tasks SET human_only = true WHERE id = $1`, child.ID)
			f.exec(`UPDATE tasks SET state = 'ready' WHERE id = $1`, id)
		},
		"leased": func(id string) {
			f.exec(`INSERT INTO leases (task_id, actor_id, worktree, acquired_at, expires_at)
			        VALUES ($1, 'stig', 'w' || $1, now(), now())`, id)
		},
		"pull-request": func(id string) {
			f.exec(`INSERT INTO github_pull_requests (repo, number, title, state, task_id, head_ref, head_sha, url, opened_at)
			        VALUES ('sunstone/horndb', 7, 'x', 'open', $1, 'b', 's', 'u', now())`, id)
		},
		"plan": func(id string) {
			f.exec(`WITH d AS (INSERT INTO docs (project_id, kind, number, slug, title, status, version, body, created_at, updated_at)
			                   VALUES ('horndb', 'plan', 1, 'p', 'P', 'draft', 1, '', now(), now()) RETURNING id)
			        UPDATE tasks SET plan_doc = (SELECT id FROM d), plan_task_key = 'k' WHERE id = $1`, id)
		},
	}
	want := map[string]string{}
	for key, do := range spoil {
		id := f.task().ID
		do(id)
		reason := runRefusals[key]
		if key == "kind" {
			reason += ": spike"
		}
		want[id] = reason
	}
	f.exec(`UPDATE tasks SET human_only = true WHERE id = $1`, other.ID)

	p, err := f.s.PreviewRun(t.Context(), "stig", f.limits())
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Eligible) != 1 || p.Eligible[0].ID != ok.ID {
		t.Errorf("eligible = %+v, want only %s", p.Eligible, ok.ID)
	}
	got := map[string]string{}
	for _, l := range p.Left {
		got[l.Task] = l.Reason
	}
	for id, reason := range want {
		if got[id] != reason {
			t.Errorf("%s left out because %q, want %q", id, got[id], reason)
		}
	}

	r := f.start(nil)
	if a := f.mustNext(r); a.Attempt.Task != ok.ID {
		t.Errorf("first task = %s, want %s", a.Attempt.Task, ok.ID)
	}
	if a := f.next(r); a.Reason != model.NoAttemptNoneReady {
		t.Errorf("second task = %+v, want none-ready", a)
	}

	// Naming a task does not make it eligible here, and says why it is not.
	l := f.limits()
	l.Tasks = []string{ok.ID, other.ID}
	if p, err = f.s.PreviewRun(t.Context(), "stig", l); err != nil {
		t.Fatal(err)
	}
	left := []model.RunLeftOut{{Task: ok.ID, Reason: runRefusals["held"]}, {Task: other.ID, Reason: runRefusals["human-only"]}}
	if len(p.Eligible) != 0 || !slices.Equal(p.Left, left) {
		t.Errorf("preview of named tasks = %+v, want left out %+v", p, left)
	}
}

// TestRunLeavesWhatAnAgentFiled: a run takes a task that an agent filed only
// once a person has named it for a run or published it.
func TestRunLeavesWhatAnAgentFiled(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	if err := f.s.EnsureSandboxActor(t.Context()); err != nil {
		t.Fatal(err)
	}
	file := func(draft bool) string {
		t.Helper()
		in := defaultTaskInput()
		in.CreatedBy, in.Draft = SandboxActor, draft
		return createTask(t, f.s, *f.now, in).ID
	}
	eligible := func(tasks ...string) (ids []string) {
		t.Helper()
		l := f.limits()
		l.Tasks = tasks
		p, err := f.s.PreviewRun(t.Context(), "stig", l)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range p.Eligible {
			ids = append(ids, e.ID)
		}
		for _, l := range p.Left {
			if l.Reason != runRefusals["agent-filed"] {
				t.Errorf("%s left out because %q", l.Task, l.Reason)
			}
		}
		return ids
	}
	named, published := file(false), file(true)
	if err := transition(t, f.s, *f.now, published, "draft", "ready"); err != nil {
		t.Fatal(err)
	}
	if got := eligible(); !slices.Equal(got, []string{published}) {
		t.Errorf("eligible = %v, want only the published %s", got, published)
	}
	if got := eligible(named); !slices.Equal(got, []string{named}) {
		t.Errorf("eligible when named = %v, want %s", got, named)
	}

	// The claim follows the preview, and naming it once is enough: the run is
	// stopped before it gets to the task, and the next one may take it.
	r := f.start(nil)
	if n := f.mustNext(r); n.Attempt.Task != published {
		t.Errorf("first task = %s, want %s", n.Attempt.Task, published)
	}
	if n := f.next(r); n.Reason != model.NoAttemptNoneReady {
		t.Errorf("second task = %+v, want none-ready", n)
	}
	stop := func(r *model.Run) {
		t.Helper()
		if _, err := f.s.EndRun(t.Context(), r.ID, "stig", model.EndRunInput{}); err != nil {
			t.Fatal(err)
		}
	}
	stop(r)
	stop(f.start(func(l *model.RunLimits) { l.Tasks = []string{named} }))
	if n := f.mustNext(f.start(nil)); n.Attempt.Task != named {
		t.Errorf("task after it was named = %s, want %s", n.Attempt.Task, named)
	}
}

// TestRunLeavesUnsavedWork: a lease that expired, or that somebody ended by
// force, may leave work on its holder's machine. A run takes such a task only
// once a person has said so. claim-next hands it out as before.
func TestRunLeavesUnsavedWork(t *testing.T) {
	t.Parallel()
	claim := func(f *runFixture, id string) {
		f.Helper()
		if _, err := f.s.Claim(f.Context(), id, "stig", "home:/"+id, 0); err != nil {
			f.Fatal(err)
		}
	}
	release := func(f *runFixture, id string) {
		f.Helper()
		claim(f, id)
		if err := f.s.Release(f.Context(), id, "stig"); err != nil {
			f.Fatal(err)
		}
	}
	expire := func(f *runFixture, id string) {
		f.Helper()
		claim(f, id)
		*f.now = f.now.Add(DefaultLeaseTTL + time.Minute)
		if n, err := f.s.ExpireLeases(f.Context(), *f.now); err != nil || n != 1 {
			f.Fatalf("expired %d leases, %v", n, err)
		}
	}
	name := func(f *runFixture, id string) {
		f.Helper()
		r := f.start(func(l *model.RunLimits) { l.Tasks = []string{id} })
		if _, err := f.s.EndRun(f.Context(), r.ID, "stig", model.EndRunInput{}); err != nil {
			f.Fatal(err)
		}
	}
	for what, tc := range map[string]struct {
		do func(f *runFixture, id string)
		ok bool
	}{
		"released": {ok: true, do: release},
		"expired":  {do: expire},
		"abandoned while it was held": {do: func(f *runFixture, id string) {
			claim(f, id)
			f.finish(id, "in_progress", "abandoned")
			if err := transition(f.T, f.s, *f.now, id, "abandoned", "ready"); err != nil {
				f.Fatal(err)
			}
		}},
		"expired, then claimed and released": {ok: true, do: func(f *runFixture, id string) { expire(f, id); release(f, id) }},
		"released, then expired":             {do: func(f *runFixture, id string) { release(f, id); expire(f, id) }},
		"expired, then named":                {ok: true, do: func(f *runFixture, id string) { expire(f, id); name(f, id) }},
		"named, then expired":                {do: func(f *runFixture, id string) { name(f, id); expire(f, id) }},
		// The server did not write down how a lease ended until it knew runs.
		"expired long ago": {do: func(f *runFixture, id string) {
			expire(f, id)
			f.exec(`UPDATE leases SET released_by_holder = NULL`)
		}},
		"released long ago": {ok: true, do: func(f *runFixture, id string) {
			release(f, id)
			f.exec(`UPDATE leases SET released_by_holder = NULL`)
		}},
		"held by a run that was stopped": {ok: true, do: func(f *runFixture, id string) {
			r := f.start(nil)
			n := f.mustNext(r)
			f.settle(r, n.Agent.ID, usd, model.AgentKilled)
			f.park(r, n.Attempt.ID, model.ParkStopped)
			if _, err := f.s.EndRun(f.Context(), r.ID, "stig", model.EndRunInput{}); err != nil {
				f.Fatal(err)
			}
		}},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			f := newRunFixture(t)
			id := f.task().ID
			tc.do(f, id)
			mustState(t, f.s, id, "ready")
			p, err := f.s.PreviewRun(t.Context(), "stig", f.limits())
			if err != nil {
				t.Fatal(err)
			}
			if tc.ok != (len(p.Eligible) == 1) || !tc.ok && p.Left[0].Reason != runRefusals["unsaved"] {
				t.Errorf("preview = %+v, want eligible = %v", p, tc.ok)
			}
			if n, err := f.s.ClaimNext(t.Context(), ClaimNextOpts{ProjectID: "horndb", ActorID: "stig", Worktree: "w", DryRun: true}); err != nil ||
				n.Task == nil || n.Task.ID != id {
				t.Errorf("claim-next = %+v, %v, want %s", n, err, id)
			}
			// The claim follows the preview, and naming the task is enough.
			r := f.start(nil)
			if n := f.next(r); (n.Attempt != nil) != tc.ok {
				t.Errorf("next = %+v, want an attempt = %v", n, tc.ok)
			}
			if _, err := f.s.EndRun(t.Context(), r.ID, "stig", model.EndRunInput{}); err != nil {
				t.Fatal(err)
			}
			if !tc.ok {
				f.mustNext(f.start(func(l *model.RunLimits) { l.Tasks = []string{id} }))
			}
		})
	}
}

func TestRunNeedsOneRepository(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.task()
	if err := f.s.AddRepo(t.Context(), "horndb", "sunstone/second"); err != nil {
		t.Fatal(err)
	}
	p, err := f.s.PreviewRun(t.Context(), "stig", f.limits())
	if err != nil || len(p.Eligible) != 0 || p.Left[0].Reason != runRefusals["repository"] {
		t.Errorf("preview = %+v, %v, want the task left out for its repositories", p, err)
	}
}

// TestParkedTaskWaitsForAPerson covers what the next run does with a task an
// earlier one parked, for every reason there is. It also proves the schema
// accepts every reason.
func TestParkedTaskWaitsForAPerson(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	r := f.start(func(l *model.RunLimits) { l.MaxAgents = 20; l.BudgetMicros = 1000 * usd })
	byTask := map[string]model.ParkReason{}
	for _, reason := range parkReasons {
		f.task()
		n := f.mustNext(r)
		f.settle(r, n.Agent.ID, usd, model.AgentCrashed)
		f.park(r, n.Attempt.ID, reason)
		byTask[n.Attempt.Task] = reason
		mustState(t, f.s, n.Attempt.Task, "ready")
	}
	p, err := f.s.PreviewRun(t.Context(), "stig", f.limits())
	if err != nil {
		t.Fatal(err)
	}
	again := []model.ParkReason{model.ParkBudget, model.ParkStopped, model.ParkOutage}
	if len(p.Eligible) != len(again) {
		t.Errorf("%d tasks eligible again, want %d", len(p.Eligible), len(again))
	}
	for _, e := range p.Eligible {
		if !slices.Contains(again, byTask[e.ID]) {
			t.Errorf("a task parked for %q is picked up again without a person", byTask[e.ID])
		}
	}
	named := f.limits()
	for id := range byTask {
		named.Tasks = append(named.Tasks, id)
	}
	if p, err = f.s.PreviewRun(t.Context(), "stig", named); err != nil || len(p.Eligible) != len(parkReasons) {
		t.Errorf("%d named tasks eligible, %v, want all %d", len(p.Eligible), err, len(parkReasons))
	}
	// The same run never takes a task twice.
	if n := f.next(r); n.Reason != model.NoAttemptNoneReady {
		t.Errorf("same run again = %+v, want none-ready", n)
	}
}

func TestRunnerTakeover(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.task()
	r := f.start(nil)
	n := f.mustNext(r)
	beat := func(name string, epoch int64) (*model.Run, error) {
		return f.s.RunnerBeat(t.Context(), r.ID, "stig", model.RunnerInput{Runner: name, Epoch: epoch})
	}
	_, err := beat("r2", 0)
	wantErr(t, "a second runner while the first is alive", err, ErrNotRunner)

	// The heartbeat keeps the lease and the token alive.
	*f.now = f.now.Add(90 * time.Minute)
	if _, err := beat("r1", 1); err != nil {
		t.Fatal(err)
	}
	*f.now = f.now.Add(30 * time.Minute)
	if _, _, err := f.s.Authenticate(t.Context(), n.TaskToken); err != nil {
		t.Errorf("token after a heartbeat: %v", err)
	}
	if l, err := f.s.ActiveLease(t.Context(), n.Attempt.Task); err != nil || !l.ExpiresAt.Equal(f.now.Add(90*time.Minute)) {
		t.Errorf("lease after a heartbeat: %+v, %v", l, err)
	}
	_, err = beat("r2", 0)
	wantErr(t, "takeover after exactly 30 minutes", err, ErrNotRunner)
	*f.now = f.now.Add(time.Second)
	if got, err := beat("r2", 0); err != nil || got.Epoch != 2 || got.Runner != "r2" {
		t.Fatalf("takeover after more than 30 minutes = %+v, %v", got, err)
	}

	// Every call of the runner that was replaced is refused.
	ctx := t.Context()
	_, err = beat("r1", 1)
	wantErr(t, "old heartbeat", err, ErrNotRunner)
	_, err = beat("r1", 2)
	wantErr(t, "heartbeat with another's epoch", err, ErrNotRunner)
	_, err = f.s.NextAttempt(ctx, r.ID, model.NextAttemptInput{Epoch: 1, RequestID: "z"})
	wantErr(t, "old next", err, ErrNotRunner)
	_, err = f.s.NextAttempt(ctx, r.ID, model.NextAttemptInput{RequestID: "z"})
	wantErr(t, "next without an epoch", err, ErrNotRunner)
	_, err = f.s.StartAgent(ctx, r.ID, n.Attempt.ID, model.StartAgentInput{Epoch: 1, RequestID: "z", Purpose: model.AgentRepair})
	wantErr(t, "old start", err, ErrNotRunner)
	_, err = f.s.ReportAgent(ctx, r.ID, n.Agent.ID, model.ReportAgentInput{Epoch: 1, SpentMicros: 1})
	wantErr(t, "old report", err, ErrNotRunner)
	_, err = f.s.UpdateAttempt(ctx, r.ID, n.Attempt.ID, model.UpdateAttemptInput{Epoch: 1, Note: new("x")})
	wantErr(t, "old update", err, ErrNotRunner)
	_, err = f.s.EndRun(ctx, r.ID, "bot", model.EndRunInput{Epoch: 1, Reason: model.RunEndIdle})
	wantErr(t, "old end", err, ErrNotRunner)

	// A restarted runner takes its own run back at once.
	if got, err := beat("r2", 0); err != nil || got.Epoch != 3 {
		t.Errorf("restart = %+v, %v", got, err)
	}
}

func TestRunnerTakeoverRace(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	r, err := f.s.StartRun(t.Context(), "stig", model.StartRunInput{Limits: f.limits(), PolicyVersion: "1"})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make([]error, 10)
	for i := range errs {
		wg.Go(func() {
			_, errs[i] = f.s.RunnerBeat(t.Context(), r.ID, "stig", model.RunnerInput{Runner: fmt.Sprint("r", i)})
		})
	}
	wg.Wait()
	wins := 0
	for _, err := range errs {
		if err == nil {
			wins++
		} else {
			wantErr(t, "losing runner", err, ErrNotRunner)
		}
	}
	if wins != 1 || f.run(r.ID).Epoch != 1 {
		t.Errorf("%d runners won, epoch %d, want 1 and 1", wins, f.run(r.ID).Epoch)
	}
}

func TestRunExpires(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.task()
	f.task()
	r := f.start(func(l *model.RunLimits) { l.ExpiresAt = f.now.Add(time.Hour) })
	n := f.mustNext(r)
	*f.now = f.now.Add(time.Hour)
	if got := f.next(r); got.Reason != model.NoAttemptNotActive {
		t.Errorf("next when the time is up = %+v", got)
	}
	got := f.run(r.ID)
	if got.State != model.RunEnded || got.EndReason != model.RunEndExpired || got.EndedAt == nil {
		t.Errorf("run = %+v, want ended as expired", got)
	}
	// The runner still puts its work away, and ending again changes nothing.
	if _, err := f.s.RunnerBeat(t.Context(), r.ID, "stig", model.RunnerInput{Runner: "r1", Epoch: 1}); err != nil {
		t.Errorf("beat after the end: %v", err)
	}
	f.settle(r, n.Agent.ID, usd, model.AgentKilled)
	f.park(r, n.Attempt.ID, model.ParkStopped)
	got, err := f.s.EndRun(t.Context(), r.ID, "sandbox", model.EndRunInput{Epoch: 1, Reason: model.RunEndIdle})
	if err != nil || got.EndReason != model.RunEndExpired {
		t.Errorf("end again = %+v, %v, want the first reason", got, err)
	}
	if n := f.count(`SELECT count(*) FROM events WHERE type = 'run.ended'`); n != 1 {
		t.Errorf("%d run.ended events, want 1", n)
	}
}

func TestEndRunByAPerson(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	r := f.start(nil)
	_, err := f.s.EndRun(t.Context(), r.ID, "stig", model.EndRunInput{Reason: model.RunEndIdle})
	wantErr(t, "a person giving the runner's reason", err, ErrInvalidInput)
	_, err = f.s.EndRun(t.Context(), r.ID, "bot", model.EndRunInput{Epoch: 1})
	wantErr(t, "a runner without a reason", err, ErrInvalidInput)
	got, err := f.s.EndRun(t.Context(), r.ID, "stig", model.EndRunInput{Note: "enough"})
	if err != nil || got.State != model.RunEnded || got.EndReason != model.RunEndStopped || got.EndNote != "enough" {
		t.Errorf("stop = %+v, %v", got, err)
	}
	_, err = f.s.EndRun(t.Context(), 999, "stig", model.EndRunInput{})
	wantErr(t, "stop of no run", err, ErrNotFound)
}

// TestRunnerAddsItsNote: what the runner has to say of the whole run still gets
// onto a run that its time or a person ended first, once, from that runner only
// and for an hour, and changes nothing else about the end.
func TestRunnerAddsItsNote(t *testing.T) {
	t.Parallel()
	const full = "The disk was too full to start an agent."
	send := func(f *runFixture, r *model.Run, epoch int64, note string) (*model.Run, error) {
		return f.s.EndRun(f.Context(), r.ID, "bot", model.EndRunInput{Epoch: epoch, Reason: model.RunEndIdle, Note: note})
	}
	for name, c := range map[string]struct {
		end    func(*runFixture, *model.Run)
		reason model.RunEndReason
		before string
		want   string
	}{
		"its time is up": {func(f *runFixture, r *model.Run) { *f.now = r.Limits.ExpiresAt; f.next(r) }, model.RunEndExpired, "", full},
		"a person stops it": {func(f *runFixture, r *model.Run) {
			if _, err := f.s.EndRun(f.Context(), r.ID, "stig", model.EndRunInput{Note: "enough"}); err != nil {
				f.Fatal(err)
			}
		}, model.RunEndStopped, "enough", "enough. " + full},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRunFixture(t)
			r := f.start(nil)
			c.end(f, r)
			ended := *f.now
			*f.now = f.now.Add(59 * time.Minute)
			_, err := send(f, r, 2, full)
			wantErr(t, "a note of another runner", err, ErrNotRunner)
			_, err = send(f, r, 1, strings.Repeat("x", maxEndNote+1))
			wantErr(t, "a note without an end", err, ErrRunConflict)
			if got, err := send(f, r, 1, " "); err != nil || got.EndNote != c.before {
				t.Fatalf("no note = %+v, %v, want %q", got, err, c.before)
			}
			for range 2 { // the answer may be lost
				got, err := send(f, r, 1, full)
				if err != nil || got.EndNote != c.want || got.EndReason != c.reason || got.State != model.RunEnded || !got.EndedAt.Equal(ended) {
					t.Fatalf("the note = %+v, %v, want %q and the end unchanged", got, err, c.want)
				}
			}
			if n := f.count(`SELECT count(*) FROM events WHERE type = 'run.end_note_added' AND payload->>'note' = $1 AND payload->>'by' = 'bot'`, full); n != 1 {
				t.Errorf("%d events for one note", n)
			}
			*f.now = f.now.Add(2 * time.Minute)
			_, err = send(f, r, 1, "Late.")
			wantErr(t, "a note after an hour", err, ErrRunConflict)
			if got, err := send(f, r, 1, full); err != nil || got.EndNote != c.want {
				t.Errorf("the old note again = %+v, %v", got, err)
			}
			if n := f.count(`SELECT count(*) FROM events WHERE type = 'run.ended'`); n != 1 {
				t.Errorf("%d run.ended events, want 1", n)
			}
		})
	}

	// A person can still stop what the ended run holds, and their note comes first.
	f := newRunFixture(t)
	f.task()
	r := f.start(nil)
	f.mustNext(r)
	*f.now = r.Limits.ExpiresAt
	f.next(r)
	if _, err := send(f, r, 1, full); err != nil {
		t.Fatal(err)
	}
	got, err := f.s.EndRun(t.Context(), r.ID, "stig", model.EndRunInput{Note: "take it out"})
	if err != nil || got.EndReason != model.RunEndStopped || got.EndNote != "take it out. "+full {
		t.Errorf("stop = %+v, %v", got, err)
	}
}

// TestPersonStopsAnEndedRun: a run that ended by itself still has work open,
// and a person's stop must reach it. The log keeps why it ended first.
func TestPersonStopsAnEndedRun(t *testing.T) {
	t.Parallel()
	type event struct{ By, Reason, Was, Note string }
	log := func(f *runFixture) (out []event) {
		rows, err := f.s.db.QueryContext(f.Context(), `SELECT coalesce(payload->>'by', ''), payload->>'reason',
			coalesce(payload->>'was', ''), payload->>'note' FROM events WHERE type = 'run.ended' ORDER BY id`)
		if err != nil {
			f.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var e event
			if err := rows.Scan(&e.By, &e.Reason, &e.Was, &e.Note); err != nil {
				f.Fatal(err)
			}
			out = append(out, e)
		}
		return out
	}
	for name, end := range map[string]func(*runFixture, *model.Run) model.RunEndReason{
		"nobody has noticed the time": func(f *runFixture, r *model.Run) model.RunEndReason {
			*f.now = r.Limits.ExpiresAt
			return model.RunEndExpired
		},
		"expired": func(f *runFixture, r *model.Run) model.RunEndReason {
			*f.now = r.Limits.ExpiresAt
			f.next(r)
			return model.RunEndExpired
		},
		"out of money": func(f *runFixture, r *model.Run) model.RunEndReason {
			if _, err := f.s.EndRun(f.Context(), r.ID, "bot", model.EndRunInput{Epoch: 1, Reason: model.RunEndBudget}); err != nil {
				f.Fatal(err)
			}
			return model.RunEndBudget
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRunFixture(t)
			f.task()
			r := f.start(nil)
			n := f.mustNext(r)
			f.settle(r, n.Agent.ID, usd, model.AgentDone)
			f.update(r, n.Attempt.ID, model.UpdateAttemptInput{State: new(model.AttemptMerging), PRNumber: new(int64(4))})
			why := end(f, r)
			*f.now = f.now.Add(time.Minute)

			for range 2 { // the answer may be lost
				got, err := f.s.EndRun(t.Context(), r.ID, "stig", model.EndRunInput{Note: "take it out"})
				if err != nil || got.EndReason != model.RunEndStopped || got.EndNote != "take it out" || !got.EndedAt.Equal(*f.now) {
					t.Fatalf("stop = %+v, %v", got, err)
				}
			}
			// The runner learns it on its next heartbeat, and its own reason
			// does not take the person's away.
			beat, err := f.s.RunnerBeat(t.Context(), r.ID, "stig", model.RunnerInput{Runner: "r1", Epoch: 1})
			if err != nil || beat.EndReason != model.RunEndStopped {
				t.Errorf("beat = %+v, %v, want the stop", beat, err)
			}
			got, err := f.s.EndRun(t.Context(), r.ID, "bot", model.EndRunInput{Epoch: 1, Reason: model.RunEndExpired})
			if err != nil || got.EndReason != model.RunEndStopped {
				t.Errorf("the runner's end = %+v, %v, want the stop kept", got, err)
			}
			events := log(f)
			if len(events) != 2 || events[0].Reason != string(why) || events[0].Was != "" ||
				events[1] != (event{"stig", "stopped", string(why), "take it out"}) {
				t.Errorf("run.ended events = %+v, want %s and then the stop", events, why)
			}
		})
	}

	t.Run("nothing open", func(t *testing.T) {
		t.Parallel()
		f := newRunFixture(t)
		f.task()
		r := f.start(nil)
		n := f.mustNext(r)
		*f.now = r.Limits.ExpiresAt
		f.next(r)
		f.settle(r, n.Agent.ID, usd, model.AgentKilled)
		f.park(r, n.Attempt.ID, model.ParkStopped)
		before := f.run(r.ID)
		*f.now = f.now.Add(time.Minute)
		got, err := f.s.EndRun(t.Context(), r.ID, "stig", model.EndRunInput{Note: "late"})
		if err != nil || got.EndReason != model.RunEndExpired || got.EndNote != "" || !got.EndedAt.Equal(*before.EndedAt) {
			t.Errorf("stop = %+v, %v, want nothing changed", got, err)
		}
		if events := log(f); len(events) != 1 {
			t.Errorf("run.ended events = %+v, want one", events)
		}
	})
}

// TestRunsCountOpenAttempts: a list of runs says which still hold a task,
// also after their end.
func TestRunsCountOpenAttempts(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.task()
	f.task()
	r := f.start(nil)
	first := f.mustNext(r)
	f.mustNext(r)
	f.settle(r, first.Agent.ID, usd, model.AgentDone)
	f.park(r, first.Attempt.ID, model.ParkReview)
	if _, err := f.s.EndRun(t.Context(), r.ID, "stig", model.EndRunInput{}); err != nil {
		t.Fatal(err)
	}
	runs, err := f.s.ListRuns(t.Context(), model.RunListParams{})
	if err != nil || len(runs) != 1 || runs[0].OpenAttempts != 1 || f.run(r.ID).OpenAttempts != 1 {
		t.Errorf("runs = %+v, %v, want one with one open attempt", runs, err)
	}
}

func TestSweepRuns(t *testing.T) {
	t.Parallel()
	sweep := func(f *runFixture) int {
		f.Helper()
		if _, err := f.s.ExpireLeases(f.Context(), *f.now); err != nil {
			f.Fatal(err)
		}
		n, err := f.s.SweepRuns(f.Context(), *f.now)
		if err != nil {
			f.Fatal(err)
		}
		return n
	}
	t.Run("a live run whose runner is gone", func(t *testing.T) {
		t.Parallel()
		f := newRunFixture(t)
		task := f.task()
		r := f.start(nil)
		n := f.mustNext(r)
		f.exec(`UPDATE leases SET expires_at = $1`, f.now.Add(-time.Minute)) // ran out, but the runner is alive
		if got := sweep(f); got != 0 {
			t.Fatalf("parked %d while the runner is alive", got)
		}
		mustState(t, f.s, task.ID, "in_progress")
		f.exec(`UPDATE leases SET expires_at = $1`, f.now.Add(2*time.Hour))
		*f.now = f.now.Add(time.Hour)
		if got := sweep(f); got != 0 {
			t.Fatalf("parked %d while the runner may still come back", got)
		}
		*f.now = f.now.Add(time.Hour + time.Second)
		if got := sweep(f); got != 1 {
			t.Fatalf("parked %d, want 1", got)
		}
		mustState(t, f.s, task.ID, "ready")
		got := f.run(r.ID)
		a := got.Attempts[0]
		if got.State != model.RunActive || got.SpentMicros != 10*usd || got.ReservedMicros != 0 ||
			a.ParkReason != model.ParkOutage || a.Agents[0].Outcome != model.AgentCrashed || !strings.Contains(a.Note, "12:00 UTC") {
			t.Errorf("run = %+v", got)
		}
		if _, _, err := f.s.Authenticate(t.Context(), n.TaskToken); !errors.Is(err, ErrNotFound) {
			t.Errorf("the token still works: %v", err)
		}
		if got := sweep(f); got != 0 {
			t.Errorf("a second sweep parked %d", got)
		}
	})
	t.Run("a stopped run", func(t *testing.T) {
		t.Parallel()
		f := newRunFixture(t)
		task := f.task()
		r := f.start(nil)
		f.mustNext(r)
		if _, err := f.s.EndRun(t.Context(), r.ID, "stig", model.EndRunInput{}); err != nil {
			t.Fatal(err)
		}
		*f.now = f.now.Add(30 * time.Minute)
		if got := sweep(f); got != 0 {
			t.Fatalf("parked %d after exactly 30 minutes", got)
		}
		*f.now = f.now.Add(time.Second)
		if got := sweep(f); got != 1 {
			t.Fatalf("parked %d, want 1", got)
		}
		mustState(t, f.s, task.ID, "ready")
		if a := f.run(r.ID).Attempts[0]; a.ParkReason != model.ParkStopped || a.Agents[0].Outcome != model.AgentKilled {
			t.Errorf("attempt = %+v", a)
		}
	})
	t.Run("a run nobody drove", func(t *testing.T) {
		t.Parallel()
		f := newRunFixture(t)
		r, err := f.s.StartRun(t.Context(), "stig", model.StartRunInput{Limits: f.limits(), PolicyVersion: "1"})
		if err != nil {
			t.Fatal(err)
		}
		*f.now = r.Limits.ExpiresAt
		sweep(f)
		if got := f.run(r.ID); got.EndReason != model.RunEndExpired {
			t.Errorf("run = %+v, want expired", got)
		}
		f.start(nil) // the project is free again
	})
}

// TestRunMoneyNeverPassesTheBudget drives several runners' worth of random
// calls at once and checks, after every step, what must hold whatever
// happened: the money, one agent per task, one holder per task.
func TestRunMoneyNeverPassesTheBudget(t *testing.T) {
	t.Parallel()
	seed := uint64(time.Now().UnixNano())
	t.Logf("seed %d", seed)
	f := newRunFixture(t)
	for range 15 {
		f.task()
	}
	r := f.start(func(l *model.RunLimits) {
		l.BudgetMicros, l.TaskMicros, l.MaxAgents, l.MaxRestarts, l.MaxRepairs = 20*usd, 3*usd, 6, 100, 100
	})
	check := func() {
		var bad string
		err := f.s.db.QueryRowContext(t.Context(), `
SELECT concat_ws('; ',
  (SELECT 'over budget' FROM runs WHERE spent_micros + reserved_micros > budget_micros),
  (SELECT 'reserved is not the open agents' FROM runs r WHERE reserved_micros <>
     (SELECT coalesce(sum(reserved_micros), 0) FROM run_agents WHERE ended_at IS NULL)),
  (SELECT 'spent is not the ended agents' FROM runs r WHERE spent_micros <>
     (SELECT coalesce(sum(spent_micros), 0) FROM run_agents WHERE ended_at IS NOT NULL)),
  (SELECT 'too many agents' WHERE (SELECT count(*) FROM run_agents WHERE ended_at IS NULL) > (SELECT max_agents FROM runs)),
  (SELECT 'two agents on ' || min(attempt_id) FROM run_agents WHERE ended_at IS NULL GROUP BY attempt_id HAVING count(*) > 1 LIMIT 1),
  (SELECT 'two leases on ' || task_id FROM leases WHERE released_at IS NULL GROUP BY task_id HAVING count(*) > 1 LIMIT 1),
  (SELECT 'an open attempt without its lease: ' || a.task_id FROM run_attempts a JOIN leases l ON l.id = a.lease_id
     WHERE (a.ended_at IS NULL) <> (l.released_at IS NULL) LIMIT 1))`).Scan(&bad)
		if err != nil || bad != "" {
			t.Errorf("invariant broken: %s %v", bad, err)
		}
	}
	var wg sync.WaitGroup
	for w := range 4 {
		wg.Go(func() {
			rng := rand.New(rand.NewPCG(seed, uint64(w)))
			allowed := []error{ErrRunConflict, ErrOverReservation, ErrInvalidInput}
			for i := range 60 {
				req := fmt.Sprintf("%d-%d", w, i)
				if rng.IntN(5) == 0 {
					req = fmt.Sprintf("%d-%d", w, max(0, i-1)) // a repeat
				}
				run, err := f.s.GetRun(t.Context(), r.ID)
				if err != nil {
					t.Error(err)
					return
				}
				var a *model.RunAttempt
				if len(run.Attempts) > 0 {
					a = &run.Attempts[rng.IntN(len(run.Attempts))]
				}
				switch op := rng.IntN(10); {
				case op < 3 || a == nil:
					_, err = f.s.NextAttempt(t.Context(), r.ID, model.NextAttemptInput{Epoch: 1, RequestID: req})
				case op < 5:
					p := []model.AgentPurpose{model.AgentResume, model.AgentRepair, model.AgentRebase}[rng.IntN(3)]
					_, err = f.s.StartAgent(t.Context(), r.ID, a.ID, model.StartAgentInput{Epoch: 1, RequestID: req, Purpose: p})
				case op < 9:
					g := a.Agents[len(a.Agents)-1]
					in := model.ReportAgentInput{Epoch: 1, SpentMicros: rng.Int64N(g.ReservedMicros + g.ReservedMicros/10)}
					if rng.IntN(2) == 0 {
						in.Outcome = agentOutcomes[rng.IntN(len(agentOutcomes))]
					}
					_, err = f.s.ReportAgent(t.Context(), r.ID, g.ID, in)
				default:
					in := model.UpdateAttemptInput{Epoch: 1, State: &attemptStates[rng.IntN(len(attemptStates))]}
					if *in.State == model.AttemptParked {
						in.ParkReason = &parkReasons[rng.IntN(len(parkReasons))]
					}
					_, err = f.s.UpdateAttempt(t.Context(), r.ID, a.ID, in)
				}
				if err != nil && !slices.ContainsFunc(allowed, func(want error) bool { return errors.Is(err, want) }) {
					t.Errorf("worker %d step %d: %v", w, i, err)
				}
				check()
			}
		})
	}
	wg.Wait()
	run := f.run(r.ID)
	t.Logf("%d attempts, spent %d, reserved %d, overspent %d of %d",
		len(run.Attempts), run.SpentMicros, run.ReservedMicros, run.OverspentMicros, run.Limits.BudgetMicros)
	if len(run.Attempts) < 3 {
		t.Errorf("only %d attempts: the test did not reach what it checks", len(run.Attempts))
	}
}

func TestRunReport(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	r := f.start(func(l *model.RunLimits) { l.MaxAgents = 20; l.BudgetMicros = 1000 * usd })
	park := func(reason model.ParkReason, pr int64) string {
		f.task()
		n := f.mustNext(r)
		f.settle(r, n.Agent.ID, usd, model.AgentDone)
		in := model.UpdateAttemptInput{State: new(model.AttemptParked), ParkReason: &reason, Note: new("why " + string(reason))}
		if pr > 0 {
			in.PRNumber = &pr
		}
		f.update(r, n.Attempt.ID, in)
		return n.Attempt.Task
	}
	stopped := park(model.ParkStopped, 0)
	review := park(model.ParkReview, 1)
	mergedSince := park(model.ParkReview, 2)
	abandoned := park(model.ParkBlocked, 0)
	deploy := park(model.ParkDeploy, 3)

	f.task()
	n := f.mustNext(r)
	f.settle(r, n.Agent.ID, 2*usd, model.AgentDone)
	f.update(r, n.Attempt.ID, model.UpdateAttemptInput{State: new(model.AttemptMerged), MergeSHA: new("x"), PRNumber: new(int64(4))})
	f.update(r, n.Attempt.ID, model.UpdateAttemptInput{State: new(model.AttemptLanded)})
	landed := n.Attempt.Task
	f.task()
	working := f.mustNext(r).Attempt.Task
	f.task()
	f.task() // two tasks nobody reached

	for id, to := range map[string]string{mergedSince: "merged", abandoned: "abandoned", deploy: "merged"} {
		task, err := f.s.GetTask(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if err := transition(t, f.s, *f.now, id, task.State, to); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := f.s.RunReport(t.Context(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	list := func(items []model.RunReportItem) (ids []string) {
		for _, i := range items {
			ids = append(ids, i.Task)
		}
		return ids
	}
	if got, want := list(rep.NeedsYou), []string{deploy, review, stopped}; !slices.Equal(got, want) {
		t.Errorf("needs you = %v, want %v", got, want)
	}
	if got, want := list(rep.Landed), []string{mergedSince, landed}; !slices.Equal(got, want) {
		t.Errorf("landed = %v, want %v", got, want)
	}
	if got := list(rep.Underway); !slices.Equal(got, []string{working}) {
		t.Errorf("under way = %v, want %s", got, working)
	}
	if rep.LeftOver != 2 || rep.Run.Attempts != nil || rep.Run.SpentMicros != 7*usd {
		t.Errorf("report = %+v", rep)
	}
	if i := rep.NeedsYou[1]; i.Note != "why review" || i.PRNumber != 1 || i.Repo != "sunstone/horndb" || i.SpentMicros != usd {
		t.Errorf("item = %+v", i)
	}
}

// TestReportSaysWhatIsNotDeployed: a change that merged after its run let go of it,
// and whose deployment failed, needs a person until something that contains it is
// deployed. So do the reports of the runs after it.
func TestReportSaysWhatIsNotDeployed(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.task()
	r := f.start(nil)
	n := f.mustNext(r)
	f.settle(r, n.Agent.ID, usd, model.AgentDone)
	f.update(r, n.Attempt.ID, model.UpdateAttemptInput{State: new(model.AttemptParked), ParkReason: new(model.ParkWaits), PRNumber: new(int64(7)), Note: new("it waits for its review")})
	f.end(r)
	later := f.start(nil)
	f.end(later)
	merged := strings.Repeat("e", 40)
	putPR(t, f.s, n.Attempt.Task, prHead(runRepo, 7, headA), func(pr *PullRequest) {
		pr.State, pr.MergeSHA, pr.MergedAt = "merged", &merged, f.now
	})
	if err := transition(t, f.s, *f.now, n.Attempt.Task, "in_review", "merged"); err != nil {
		t.Fatal(err)
	}
	deployed := func(sha string, failed bool, after time.Duration) {
		t.Helper()
		if err := f.s.Tx(t.Context(), func(tx *sql.Tx) error {
			if _, err := AppendMainCommit(tx, runRepo, sha, *f.now); err != nil {
				return err
			}
			return RecordDeployResult(tx, DeployResult{Repo: runRepo, Environment: "dev", SHA: sha, Failed: failed, At: f.now.Add(after)})
		}); err != nil {
			t.Fatal(err)
		}
	}
	report := func(r *model.Run) *model.RunReport {
		t.Helper()
		rep, err := f.s.RunReport(t.Context(), r.ID)
		if err != nil {
			t.Fatal(err)
		}
		return rep
	}
	fine := func(when string) {
		t.Helper()
		if rep := report(r); len(rep.NeedsYou) != 0 || len(rep.Landed) != 1 || rep.Landed[0].DeployFailed != nil {
			t.Errorf("%s: report = %+v, want it landed", when, rep)
		}
		if rep := report(later); len(rep.StillOpen) != 0 {
			t.Errorf("%s: the next report has %+v open", when, rep.StillOpen)
		}
	}
	fine("merged")
	deployed(merged, true, 0)
	rep := report(r)
	if len(rep.Landed) != 0 || len(rep.NeedsYou) != 1 {
		t.Fatalf("not deployed: report = %+v, want it to need a person", rep)
	}
	if i := rep.NeedsYou[0]; i.Reason != model.ParkDeploy || !slices.Equal(i.DeployFailed, []string{"dev"}) || i.Note != "" {
		t.Errorf("not deployed: item = %+v", i)
	}
	if rep := report(later); !slices.Equal(rep.StillOpen, []model.RunLeftBefore{{Run: r.ID, Task: n.Attempt.Task}}) {
		t.Errorf("not deployed: the next report has %+v open", rep.StillOpen)
	}
	deployed(strings.Repeat("f", 40), false, time.Minute)
	fine("the next commit is deployed")
}

// TestReportSaysWhyANamedTaskWasNotTaken: a person who named a task finds it in
// the report, whatever became of it.
func TestReportSaysWhyANamedTaskWasNotTaken(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	taken, assigned, done, gone, late := f.task().ID, f.task().ID, f.task().ID, f.task().ID, f.task().ID
	f.task() // nobody names it
	f.exec(`UPDATE tasks SET assignee = 'stig' WHERE id = $1`, assigned)
	f.exec(`UPDATE tasks SET state = 'completed' WHERE id = $1`, done)
	r := f.start(func(l *model.RunLimits) { l.Tasks = []string{taken, assigned, done, gone, late}; l.MaxAgents = 1 })
	n := f.mustNext(r)
	if n.Attempt.Task != taken {
		t.Fatalf("took %s first, want %s", n.Attempt.Task, taken)
	}
	f.exec(`UPDATE tasks SET deleted_at = now() WHERE id = $1`, gone)

	why := func() map[string]string {
		t.Helper()
		rep, err := f.s.RunReport(t.Context(), r.ID)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, n := range rep.NotTaken {
			got[n.Task] = n.Reason
		}
		return got
	}
	want := map[string]string{
		assigned: "it is assigned to a person",
		done:     "it is not ready: it is completed",
		gone:     "it is deleted, or in another project now",
	}
	if got := why(); !maps.Equal(got, want) {
		t.Errorf("while the run goes on: %v, want %v", got, want)
	}
	f.end(r)
	want[late] = "the run ended before it got to it"
	if got := why(); !maps.Equal(got, want) {
		t.Errorf("after the run: %v, want %v", got, want)
	}

	// Without named tasks nobody expects one in particular.
	f.settle(r, n.Agent.ID, usd, model.AgentKilled)
	f.park(r, n.Attempt.ID, model.ParkStopped)
	r = f.start(nil)
	if got := why(); len(got) > 0 {
		t.Errorf("no task was named, and the report explains %v", got)
	}
}

// TestReportListsWhatEarlierRunsLeft: a task an earlier run left to a person
// stays in every later report until somebody has seen to it.
func TestReportListsWhatEarlierRunsLeft(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	many := func(l *model.RunLimits) { l.MaxAgents = 20; l.BudgetMicros = 1000 * usd }
	left := func(r *model.Run, reason model.ParkReason, pr int64) string {
		t.Helper()
		f.task()
		n := f.mustNext(r)
		f.settle(r, n.Agent.ID, usd, model.AgentDone)
		f.update(r, n.Attempt.ID, model.UpdateAttemptInput{State: new(model.AttemptParked), ParkReason: &reason, PRNumber: &pr})
		return n.Attempt.Task
	}
	first := f.start(many)
	review := left(first, model.ParkReview, 1)
	blocked := left(first, model.ParkBlocked, 0)
	short := left(first, model.ParkBudget, 2) // no run goes on with it unasked: it has a pull request
	merged, abandoned := left(first, model.ParkReview, 3), left(first, model.ParkChecks, 4)
	claimed, assigned := left(first, model.ParkCrashed, 0), left(first, model.ParkCrashed, 0)
	again := left(first, model.ParkCrashed, 0)
	left(first, model.ParkOutage, 0) // the next run goes on with it unasked
	f.end(first)

	for id, to := range map[string]string{merged: "merged", abandoned: "abandoned"} {
		if err := transition(t, f.s, *f.now, id, "in_review", to); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.s.Claim(t.Context(), claimed, "stig", "mine", 0); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE tasks SET assignee = 'stig' WHERE id = $1`, assigned)

	second := f.start(func(l *model.RunLimits) { many(l); l.Tasks = []string{again} })
	n := f.mustNext(second)
	f.settle(second, n.Agent.ID, usd, model.AgentCrashed)
	f.park(second, n.Attempt.ID, model.ParkCrashed)
	f.end(second)
	third := f.start(many)
	own := left(third, model.ParkReview, 9)

	open := func(r *model.Run) (got []model.RunLeftBefore) {
		t.Helper()
		rep, err := f.s.RunReport(t.Context(), r.ID)
		if err != nil {
			t.Fatal(err)
		}
		return rep.StillOpen
	}
	want := []model.RunLeftBefore{{Run: first.ID, Task: review}, {Run: first.ID, Task: blocked},
		{Run: first.ID, Task: short}, {Run: second.ID, Task: again}}
	if got := open(third); !slices.Equal(got, want) {
		t.Errorf("left before the third run = %v, want %v (its own is %s)", got, want, own)
	}
	if got := open(second); !slices.Equal(got, want[:3]) {
		t.Errorf("left before the second run = %v, want %v", got, want[:3])
	}
	if got := open(first); len(got) != 0 {
		t.Errorf("left before the first run = %v", got)
	}
}

func TestRunMetrics(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	s := OpenTestStore(t, WithMetrics(reg))
	now := leaseTestNow
	s.SetNowFunc(func() time.Time { return now })
	for _, err := range []error{
		s.CreateProject(t.Context(), "horndb", "HornDB", "HDB"),
		s.CreateActor(t.Context(), "stig", "human", "Stig", false),
		s.AddRepo(t.Context(), "horndb", "sunstone/horndb"),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	f := &runFixture{T: t, s: s, now: &now}
	f.task()
	r := f.start(nil)
	n := f.mustNext(r)
	f.next(r) // none
	if _, err := s.NextAttempt(t.Context(), r.ID, model.NextAttemptInput{Epoch: 9, RequestID: "x"}); err == nil {
		t.Fatal("an unknown epoch was accepted")
	}
	if _, err := s.ReportAgent(t.Context(), r.ID, n.Agent.ID,
		model.ReportAgentInput{Epoch: 1, SpentMicros: 11 * usd}); !errors.Is(err, ErrOverReservation) {
		t.Fatal(err)
	}
	f.settle(r, n.Agent.ID, usd, model.AgentBlocked)
	f.park(r, n.Attempt.ID, model.ParkBlocked)
	if err := testutil.GatherAndCompare(reg, strings.NewReader(`
# HELP worklode_run_attempts_ended_total Tasks an unattended run has finished with, by result: landed, or the reason it was parked.
# TYPE worklode_run_attempts_ended_total counter
worklode_run_attempts_ended_total{result="blocked"} 1
# HELP worklode_run_agents_ended_total Agent launches ended, by purpose (build|resume|repair|rebase) and outcome (done|blocked|crashed|hung|budget|killed).
# TYPE worklode_run_agents_ended_total counter
worklode_run_agents_ended_total{outcome="blocked",purpose="build"} 1
# HELP worklode_run_overspends_total Agent launches that reported more than their reservation. Anything above zero means the runner's meter is wrong.
# TYPE worklode_run_overspends_total counter
worklode_run_overspends_total 1
# HELP worklode_run_spent_micros_total Money settled on unattended runs, in millionths of a USD.
# TYPE worklode_run_spent_micros_total counter
worklode_run_spent_micros_total 1e+07
`), "worklode_run_attempts_ended_total", "worklode_run_agents_ended_total",
		"worklode_run_overspends_total", "worklode_run_spent_micros_total"); err != nil {
		t.Error(err)
	}
	for labels, want := range map[[2]string]float64{
		{"start", "ok"}: 1, {"takeover", "ok"}: 1, {"next", "ok"}: 1, {"next", "none"}: 1, {"next", "refused"}: 1, {"attempt", "ok"}: 1,
	} {
		if got := testutil.ToFloat64(s.metrics.runs.ops.WithLabelValues(labels[0], labels[1])); got != want {
			t.Errorf("worklode_run_operations_total%v = %v, want %v", labels, got, want)
		}
	}
}

// TestRunOfToken: a token a run gave an agent stays the token of that run's
// agent, also in the moment after the run has let go of the task.
func TestRunOfToken(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	task, other := f.task(), f.task()
	r := f.start(nil)
	n := f.mustNext(r)
	byHand := func(taskID string) string {
		t.Helper()
		token, err := f.s.CreateTaskToken(t.Context(), SandboxActor, taskID, "by hand", f.now.Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	check := func(when, token, taskID, want string) {
		t.Helper()
		if got, err := f.s.TokenRunProject(t.Context(), token, taskID); err != nil || got != want {
			t.Errorf("%s: project = %q, %v, want %q", when, got, err, want)
		}
	}
	mine, others := byHand(task.ID), byHand(other.ID)
	check("the agent's token", n.TaskToken, task.ID, task.Project)
	check("another token for a task the run holds", mine, task.ID, task.Project)
	check("a token for a task no run holds", others, other.ID, "")
	f.settle(r, n.Agent.ID, usd, model.AgentDone)
	f.park(r, n.Attempt.ID, model.ParkReview)
	check("the agent's token after the run let go", n.TaskToken, task.ID, task.Project)
	check("another token after the run let go", mine, task.ID, "")
}
