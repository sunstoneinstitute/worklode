package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/sunstoneinstitute/worklode/internal/eventbus"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// reconcilerSpecBody mirrors internal/store/rules_test.go's ruleDocV1
// fixture: sec-1 is rule 1, its child sec-1.1 is rule 2, sec-2 is
// rule 3.
const reconcilerSpecBody = "---\nstatus: draft\n---\n# T\n\nIntro.\n\n## 1. One {#sec-1}\n\nA.\n\n### 1.1 Sub {#sec-1.1}\n\nB.\n\n## 2. Two {#sec-2}\n\nC.\n"

// reconcilerFixture is a store seeded with one project (key WL) and one
// accepted-shape spec carrying three rules, plus a bare *server holding
// just the fields handleSpecReconcile reaches for. Built by hand rather than
// through NewServer, matching docWatchFixture: no background loop runs, and
// the handler is driven one event at a time.
type reconcilerFixture struct {
	st  *store.Store
	srv *server
}

func newReconcilerFixture(t *testing.T) *reconcilerFixture {
	t.Helper()
	ctx := context.Background()
	st := store.OpenTestStore(t)

	if err := st.CreateProject(ctx, "wl", "wl", "WL"); err != nil {
		t.Fatalf("create project: %v", err)
	}
	_, _, err := st.RecordEvent(ctx, "cli", "seed-doc", "doc.created", nil,
		func(tx *sql.Tx, eventID int64) error {
			_, err := store.CreateDoc(tx, st.Now(), store.DocInput{
				Project: "wl", Kind: "spec", Number: 1, Slug: "t", Body: reconcilerSpecBody,
			}, eventID)
			return err
		})
	if err != nil {
		t.Fatalf("seed doc: %v", err)
	}

	reg := prometheus.NewRegistry()
	return &reconcilerFixture{
		st:  st,
		srv: &server{st: st, log: slog.Default(), reconcilerMetrics: newReconcilerMetrics(reg)},
	}
}

// createTask makes a planless task in project WL and returns it, Branch set.
func (f *reconcilerFixture) createTask(t *testing.T) *model.Task {
	t.Helper()
	var task *model.Task
	_, _, err := f.st.RecordEvent(context.Background(), "cli", "seed-task:"+t.Name(), "task.created", nil,
		func(tx *sql.Tx, eventID int64) error {
			var err error
			task, err = store.CreateTask(tx, f.st.Now(), store.TaskInput{
				ProjectID: "wl", Title: "t", Kind: "feature", Priority: "medium",
			}, eventID)
			return err
		})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	return task
}

// governedBy reads a task's governing rule refs and sources.
func (f *reconcilerFixture) governedBy(t *testing.T, taskID string) []model.TaskGovernance {
	t.Helper()
	gov, err := f.st.GovernedBy(context.Background(), taskID)
	if err != nil {
		t.Fatalf("governed by %s: %v", taskID, err)
	}
	return gov
}

// governedEvents counts the task.governed events the reconciler recorded for
// a task, which is what tells a per-link external id from a per-delivery one.
func (f *reconcilerFixture) governedEvents(t *testing.T, taskID string) int {
	t.Helper()
	var n int
	if err := f.st.Tx(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT count(*) FROM events WHERE type = 'task.governed' AND payload->>'task' = $1`, taskID).Scan(&n)
	}); err != nil {
		t.Fatalf("count task.governed for %s: %v", taskID, err)
	}
	return n
}

// govern links taskID to rule number in project WL with the given source,
// bypassing the gate — used to set up the "a plan already governs this task"
// case.
func (f *reconcilerFixture) govern(t *testing.T, taskID string, ruleNumber int64, source string) {
	t.Helper()
	extID := fmt.Sprintf("test-govern-%s-%d", taskID, ruleNumber)
	if _, _, err := f.st.RecordEvent(context.Background(), "cli", extID, "task.governed", nil, func(tx *sql.Tx, eventID int64) error {
		id, err := store.RuleIDByRef(tx, "WL", ruleNumber)
		if err != nil {
			return err
		}
		return store.Govern(tx, taskID, id, source, false, eventID)
	}); err != nil {
		t.Fatalf("govern %s by rule %d: %v", taskID, ruleNumber, err)
	}
}

// prEvent builds a github pull_request.opened event for a branch and body.
func prEvent(id int64, headRef, body string) store.Event {
	payload, _ := json.Marshal(map[string]any{
		"action":       "opened",
		"pull_request": map[string]any{"body": body, "head": map[string]any{"ref": headRef}},
	})
	return store.Event{ID: id, Source: "github", Type: "pull_request.opened", Payload: payload}
}

// pushEvent builds a github push event naming ref and carrying commits in
// the order the payload lists them (oldest first, matching GitHub's own
// ordering).
func pushEvent(id int64, ref string, commitMessages ...string) store.Event {
	commits := make([]map[string]any, len(commitMessages))
	for i, m := range commitMessages {
		commits[i] = map[string]any{"id": fmt.Sprintf("c%d", i), "message": m}
	}
	payload, _ := json.Marshal(map[string]any{"ref": "refs/heads/" + ref, "commits": commits})
	return store.Event{ID: id, Source: "github", Type: "push", Payload: payload}
}

func TestSpecReconcilerGovernsAPlanlessTask(t *testing.T) {
	f := newReconcilerFixture(t)
	task := f.createTask(t)
	ctx := context.Background()

	out, err := f.srv.handleSpecReconcile(ctx, prEvent(1001, task.Branch, "Adds it.\n\nSpec: WL-REQ-1\n"))
	if err != nil || out != eventbus.OutcomeApplied {
		t.Fatalf("first delivery: %v %v", out, err)
	}
	gov := f.governedBy(t, task.ID)
	if len(gov) != 1 || gov[0].Rule != "WL-REQ-1" || gov[0].Source != "gate" {
		t.Fatalf("governed_by = %+v", gov)
	}

	// Redelivery of the same event is absorbed.
	out, err = f.srv.handleSpecReconcile(ctx, prEvent(1001, task.Branch, "Spec: WL-REQ-1\n"))
	if err != nil || out != eventbus.OutcomeSuppressed {
		t.Fatalf("redelivery: %v %v", out, err)
	}
	if got := testutil.ToFloat64(f.srv.reconcilerMetrics.outcomes.WithLabelValues("already")); got != 1 {
		t.Errorf("already metric = %v, want 1", got)
	}

	// A section value is counted and logged and writes nothing (WL-REQ-1552).
	for i, trailer := range []string{"Spec: WL-SPEC-1 sec-1.1\n", "Spec: WL-SPEC-1#sec-2 amended\n"} {
		out, err = f.srv.handleSpecReconcile(ctx, prEvent(int64(1002+i), task.Branch, trailer))
		if err != nil || out != eventbus.OutcomeSuppressed {
			t.Fatalf("section value %q: %v %v", trailer, out, err)
		}
	}
	if got := testutil.ToFloat64(f.srv.reconcilerMetrics.outcomes.WithLabelValues("section")); got != 2 {
		t.Errorf("section metric = %v, want 2", got)
	}
	if gov = f.governedBy(t, task.ID); len(gov) != 1 {
		t.Fatalf("a section value must write no link: %+v", gov)
	}
}

// TestSpecReconcilerLinksOncePerTrailer covers the case that made the log
// grow: two different deliveries (a push after the pull request opened)
// carrying the same trailer for the same task. The second is counted as
// already governed and writes no second task.governed event.
func TestSpecReconcilerLinksOncePerTrailer(t *testing.T) {
	f := newReconcilerFixture(t)
	task := f.createTask(t)
	ctx := context.Background()

	out, err := f.srv.handleSpecReconcile(ctx, prEvent(7001, task.Branch, "Adds it.\n\nSpec: WL-REQ-1\n"))
	if err != nil || out != eventbus.OutcomeApplied {
		t.Fatalf("pull request: %v %v", out, err)
	}
	out, err = f.srv.handleSpecReconcile(ctx, pushEvent(7002, task.Branch, "more\n\nSpec: WL-REQ-1\n"))
	if err != nil || out != eventbus.OutcomeSuppressed {
		t.Fatalf("later push with the same trailer: %v %v", out, err)
	}
	if got := testutil.ToFloat64(f.srv.reconcilerMetrics.outcomes.WithLabelValues("already")); got != 1 {
		t.Errorf("already metric = %v, want 1", got)
	}
	if gov := f.governedBy(t, task.ID); len(gov) != 1 || gov[0].Rule != "WL-REQ-1" {
		t.Fatalf("governed_by = %+v", gov)
	}
	if n := f.governedEvents(t, task.ID); n != 1 {
		t.Errorf("task.governed events = %d, want 1", n)
	}
}

// A qualifier does not change the linked rule, so a later delivery that
// differs only by "amended" is already governed and writes no second event.
func TestSpecReconcilerIgnoresQualifierForIdempotency(t *testing.T) {
	f := newReconcilerFixture(t)
	task := f.createTask(t)
	ctx := context.Background()

	if out, err := f.srv.handleSpecReconcile(ctx, prEvent(7101, task.Branch, "Spec: WL-REQ-1\n")); err != nil || out != eventbus.OutcomeApplied {
		t.Fatalf("first: %v %v", out, err)
	}
	out, err := f.srv.handleSpecReconcile(ctx, pushEvent(7102, task.Branch, "more\n\nSpec: WL-REQ-1 amended\n"))
	if err != nil || out != eventbus.OutcomeSuppressed {
		t.Fatalf("qualified trailer: %v %v", out, err)
	}
	if got := testutil.ToFloat64(f.srv.reconcilerMetrics.outcomes.WithLabelValues("already")); got != 1 {
		t.Errorf("already metric = %v, want 1", got)
	}
	if n := f.governedEvents(t, task.ID); n != 1 {
		t.Errorf("task.governed events = %d, want 1", n)
	}

}

func TestSpecReconcilerLeavesPlannedAndNoneAlone(t *testing.T) {
	f := newReconcilerFixture(t)
	task := f.createTask(t)
	ctx := context.Background()

	out, _ := f.srv.handleSpecReconcile(ctx, prEvent(2001, task.Branch, "Spec: none refactor\n"))
	if out != eventbus.OutcomeSuppressed {
		t.Errorf("none: %v", out)
	}
	out, _ = f.srv.handleSpecReconcile(ctx, prEvent(2002, task.Branch, "no trailer\n"))
	if out != eventbus.OutcomeSuppressed {
		t.Errorf("no trailer: %v", out)
	}
	out, _ = f.srv.handleSpecReconcile(ctx, prEvent(2003, "feature/no-task", "Spec: WL-REQ-1\n"))
	if out != eventbus.OutcomeSuppressed {
		t.Errorf("no task: %v", out)
	}
	out, _ = f.srv.handleSpecReconcile(ctx, prEvent(2004, task.Branch, "Spec: WL-REQ-999\n"))
	if out != eventbus.OutcomeSuppressed {
		t.Errorf("unknown rule: %v", out)
	}
	if gov := f.governedBy(t, task.ID); len(gov) != 0 {
		t.Fatalf("nothing should be linked yet: %+v", gov)
	}

	// A plan link blocks the gate.
	f.govern(t, task.ID, 1, "plan")
	out, _ = f.srv.handleSpecReconcile(ctx, prEvent(2005, task.Branch, "Spec: WL-REQ-2\n"))
	if out != eventbus.OutcomeSuppressed {
		t.Errorf("planned task: %v", out)
	}
	if gov := f.governedBy(t, task.ID); len(gov) != 1 {
		t.Fatalf("plan link only: %+v", gov)
	}

	for _, o := range []string{"none", "no_trailer", "no_task", "unknown_target", "planned"} {
		if got := testutil.ToFloat64(f.srv.reconcilerMetrics.outcomes.WithLabelValues(o)); got != 1 {
			t.Errorf("%s metric = %v, want 1", o, got)
		}
	}
}

func TestSpecReconcilerReadsPushCommits(t *testing.T) {
	f := newReconcilerFixture(t)
	task := f.createTask(t)
	ctx := context.Background()

	out, err := f.srv.handleSpecReconcile(ctx, pushEvent(3001, task.Branch,
		"first\n\nSpec: WL-REQ-1\n", "second\n\nSpec: WL-REQ-2\n"))
	if err != nil || out != eventbus.OutcomeApplied {
		t.Fatalf("push: %v %v", out, err)
	}
	gov := f.governedBy(t, task.ID)
	if len(gov) != 1 || gov[0].Rule != "WL-REQ-2" {
		t.Fatalf("the final commit's trailer wins: %+v", gov)
	}
}

// TestSpecReconcilerKeepsARunToItsProject: a trailer from the work of an
// unattended run links no rule of another project, whoever pushes that work, and
// also after the run. So it neither shows the agent that rule nor holds up a
// task there. Everybody else's trailers link what they name.
func TestSpecReconcilerKeepsARunToItsProject(t *testing.T) {
	f := newReconcilerFixture(t)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(f.st.CreateActor(ctx, "ann", "human", "Ann", false))
	must(f.st.AddRepo(ctx, "wl", "acme/wl"))
	must(f.st.CreateProject(ctx, "elsewhere", "elsewhere", "EW"))
	var theirs *model.Task
	_, _, err := f.st.RecordEvent(ctx, "cli", "seed-elsewhere", "doc.created", nil, func(tx *sql.Tx, eventID int64) error {
		if _, err := store.CreateDoc(tx, f.st.Now(), store.DocInput{Project: "elsewhere", Kind: "spec", Number: 1, Slug: "e", Body: reconcilerSpecBody}, eventID); err != nil {
			return err
		}
		named, err := store.RuleIDByRef(tx, "EW", 1)
		if err != nil {
			return err
		}
		builds, err := store.RuleIDByRef(tx, "EW", 3)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO rule_edges (from_rule, to_rule, type, source) VALUES ($1, $2, 'buildDependsOn', 'manual')`, builds, named); err != nil {
			return err
		}
		if theirs, err = store.CreateTask(tx, f.st.Now(), store.TaskInput{ProjectID: "elsewhere", Title: "t", Kind: "feature", Priority: "low"}, eventID); err != nil {
			return err
		}
		return store.Govern(tx, theirs.ID, builds, "manual", false, eventID)
	})
	must(err)
	task := f.createTask(t)
	run, err := f.st.StartRun(ctx, "ann", model.StartRunInput{PolicyVersion: "1", Limits: model.RunLimits{Projects: []string{"wl"},
		Tasks: []string{task.ID}, MaxAgents: 1, BudgetMicros: 2_000_000, TaskMicros: 1_000_000, ExpiresAt: f.st.Now().Add(time.Hour)}})
	must(err)
	run, err = f.st.RunnerBeat(ctx, run.ID, "ann", model.RunnerInput{Runner: "r"})
	must(err)
	next, err := f.st.NextAttempt(ctx, run.ID, model.NextAttemptInput{Epoch: run.Epoch, RequestID: "1"})
	must(err)
	if next.Attempt == nil || next.Attempt.Branch != task.Branch {
		t.Fatalf("next = %+v, want %s on %s", next, task.ID, task.Branch)
	}

	id := int64(5000)
	handle := func(ev store.Event, rules ...string) {
		t.Helper()
		_, err := f.srv.handleSpecReconcile(ctx, ev)
		must(err)
		var got []string
		for _, g := range f.governedBy(t, task.ID) {
			got = append(got, g.Rule)
		}
		slices.Sort(got)
		if !slices.Equal(got, rules) {
			t.Errorf("event %d: the task is governed by %v, want %v", ev.ID, got, rules)
		}
		blocked, err := f.st.IsTaskBlocked(ctx, theirs.ID)
		must(err)
		if want := slices.Contains(rules, "EW-REQ-1"); blocked != want {
			t.Errorf("event %d: the task elsewhere is blocked: %v, want %v", ev.ID, blocked, want)
		}
		id++
	}
	const theirRule = "Do it\n\nSpec: EW-REQ-1"
	handle(pushEvent(id, task.Branch, theirRule))
	handle(prEvent(id, task.Branch, theirRule))
	handle(pushEvent(id, task.Branch, "Do it\n\nSpec: WL-REQ-1"), "WL-REQ-1")

	// The run ends, and a person puts its commit on a branch of their own.
	_, err = f.st.UpdateAttempt(ctx, run.ID, next.Attempt.ID, model.UpdateAttemptInput{Epoch: run.Epoch, HeadSHA: new("c0")})
	must(err)
	_, err = f.st.EndRun(ctx, run.ID, "ann", model.EndRunInput{})
	must(err)
	own := task.ID + "-by-hand"
	handle(prEvent(id, task.Branch, theirRule), "WL-REQ-1")
	handle(pushEvent(id, own, theirRule, "Mend it"), "WL-REQ-1")
	if got := testutil.ToFloat64(f.srv.reconcilerMetrics.outcomes.WithLabelValues("run_outside")); got != 4 {
		t.Errorf("run_outside counted %v, want 4", got)
	}

	// The person's own commit.
	ev := pushEvent(id, own, theirRule)
	ev.Payload = []byte(strings.Replace(string(ev.Payload), `"c0"`, `"d0"`, 1))
	handle(ev, "EW-REQ-1", "WL-REQ-1")
}

func TestSpecReconcilerMalformedTrailer(t *testing.T) {
	f := newReconcilerFixture(t)
	task := f.createTask(t)
	ctx := context.Background()

	out, err := f.srv.handleSpecReconcile(ctx, prEvent(4001, task.Branch, "Spec: not-a-ref\n"))
	if err != nil || out != eventbus.OutcomeSuppressed {
		t.Fatalf("malformed: %v %v", out, err)
	}
	if got := testutil.ToFloat64(f.srv.reconcilerMetrics.outcomes.WithLabelValues("malformed")); got != 1 {
		t.Errorf("malformed metric = %v, want 1", got)
	}
	if gov := f.governedBy(t, task.ID); len(gov) != 0 {
		t.Fatalf("nothing should be linked: %+v", gov)
	}
}

// TestSpecReconcilerIgnoresNonGithub confirms the loop is a no-op on the
// doc-lifecycle events flowing through the same log.
func TestSpecReconcilerIgnoresNonGithub(t *testing.T) {
	f := newReconcilerFixture(t)
	ctx := context.Background()
	out, err := f.srv.handleSpecReconcile(ctx, store.Event{ID: 5001, Source: "cli", Type: "task.created", Payload: []byte(`{}`)})
	if err != nil || out != eventbus.OutcomeSuppressed {
		t.Fatalf("non-github event: %v %v", out, err)
	}
}

// TestSpecReconcilerIgnoresUnmappedRepo confirms a delivery from a repo with
// no project mapping (typed "pull_request.opened.ignored" by
// internal/hooks/github.go) governs nothing, even when its branch happens to
// look like a real task's.
func TestSpecReconcilerIgnoresUnmappedRepo(t *testing.T) {
	f := newReconcilerFixture(t)
	task := f.createTask(t)
	ctx := context.Background()

	ev := prEvent(6001, task.Branch, "Spec: WL-REQ-1\n")
	ev.Type = "pull_request.opened.ignored"
	out, err := f.srv.handleSpecReconcile(ctx, ev)
	if err != nil || out != eventbus.OutcomeSuppressed {
		t.Fatalf("ignored delivery: %v %v", out, err)
	}
	if gov := f.governedBy(t, task.ID); len(gov) != 0 {
		t.Fatalf("nothing should be linked: %+v", gov)
	}
}
