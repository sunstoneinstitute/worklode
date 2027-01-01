package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/sunstoneinstitute/worklode/internal/eventbus"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
	"github.com/sunstoneinstitute/worklode/internal/watcher"
)

// watchSpecBody is the minimum a spec must be to pass CreateDoc's lint: an
// H1 for the title and numbered sections carrying {#sec-N} anchors.
const watchSpecBody = `---
status: draft
issued: 2026-08-01
---

# Documents in the backbone

Intro prose.

## 1. Scope {#sec-1}

Scope body.
`

// docWatchFixture is a store with one draft spec and a server holding just
// the two fields the handler reaches for. The server is built by hand rather
// than through NewServer: BackgroundCtx stays nil so no real loop runs, and
// the handler is then driven one event at a time, which takes every poll
// interval and every ack out of the test.
type docWatchFixture struct {
	st  *store.Store
	srv *server
	doc *model.Doc
	reg *prometheus.Registry
}

func newDocWatchFixture(t *testing.T) *docWatchFixture {
	t.Helper()
	ctx := t.Context()
	st := store.OpenTestStore(t)

	if err := st.CreateProject(ctx, "proj", "proj", "WL"); err != nil {
		t.Fatalf("create project: %v", err)
	}
	if err := st.CreateActor(ctx, "alice", "human", "Alice", false); err != nil {
		t.Fatalf("create actor: %v", err)
	}
	// The mint's created_by; NewServer asserts this at boot, and a
	// hand-built server has to do the same.
	if err := st.EnsureServiceActor(ctx, watcherActorID, "doc-lifecycle watcher"); err != nil {
		t.Fatalf("ensure watcher actor: %v", err)
	}

	var doc *model.Doc
	_, _, err := st.RecordDocEvent(ctx, "create", "cli", "seed-doc", "doc.created", nil,
		func(tx *sql.Tx, eventID int64) error {
			var err error
			doc, err = store.CreateDoc(tx, st.Now(), store.DocInput{
				Project: "proj", Kind: "spec", Number: 25,
				Slug: "025-documents-in-the-backbone", Body: watchSpecBody,
				Owner: "alice", CreatedBy: "alice",
			}, eventID)
			return err
		})
	if err != nil {
		t.Fatalf("seed doc: %v", err)
	}

	reg := prometheus.NewRegistry()
	return &docWatchFixture{
		st:  st,
		srv: &server{st: st, log: slog.Default(), watcherMetrics: watcher.NewMetrics(reg)},
		doc: doc,
		reg: reg,
	}
}

// emit records one typed document event the way the API's own handlers do,
// through eventbus.Emit, so the payload the handler parses is the real shape
// rather than a hand-written row. version is what makes the external id
// distinct: two acceptances at the same version are one event by design.
func (f *docWatchFixture) emit(t *testing.T, ev eventbus.DomainEvent) store.Event {
	t.Helper()
	id, inserted, err := eventbus.Emit(t.Context(), f.st, "cli", ev, nil)
	if err != nil {
		t.Fatalf("emit %s: %v", ev.EventType(), err)
	}
	if !inserted {
		t.Fatalf("emit %s: external id %q already recorded", ev.EventType(), ev.ExternalID())
	}
	row, err := f.st.GetEvent(t.Context(), id)
	if err != nil {
		t.Fatalf("get event %d: %v", id, err)
	}
	return row
}

func (f *docWatchFixture) submitted(t *testing.T, version int) store.Event {
	t.Helper()
	return f.emit(t, eventbus.DocumentSubmitted{
		Doc: store.DocIRI(*f.doc), Actor: "alice", At: f.st.Now(), Version: version,
	})
}

func (f *docWatchFixture) accepted(t *testing.T, version int) store.Event {
	t.Helper()
	return f.emit(t, eventbus.DocumentAccepted{
		Doc: store.DocIRI(*f.doc), Actor: "alice", At: f.st.Now(),
		Version: version, From: "wlc:draft", To: "wlc:accepted",
	})
}

// patched records the doc.patched event patchDoc writes (WL-REQ-171): a dotted
// backbone type, so it goes through RecordEvent rather than eventbus.Emit,
// and it names its document by numeric id with no wl:subject.
func (f *docWatchFixture) patched(t *testing.T, version int, classification string, anchors ...string) store.Event {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"doc": f.doc.ID, "actor": "alice",
		"anchors": anchors, "classification": classification, "rule": "judged",
	})
	if err != nil {
		t.Fatal(err)
	}
	id, inserted, err := f.st.RecordEvent(t.Context(), "cli",
		fmt.Sprintf("doc-patch-%d", version), watcher.TypeDocPatched, payload, nil)
	if err != nil {
		t.Fatalf("record patch event: %v", err)
	}
	if !inserted {
		t.Fatalf("record patch event: version %d already recorded", version)
	}
	row, err := f.st.GetEvent(t.Context(), id)
	if err != nil {
		t.Fatalf("get event %d: %v", id, err)
	}
	return row
}

// handle runs the handler on one event and fails on any error.
func (f *docWatchFixture) handle(t *testing.T, ev store.Event) eventbus.Outcome {
	t.Helper()
	outcome, err := f.srv.handleDocLifecycle(t.Context(), ev)
	if err != nil {
		t.Fatalf("handler on event %d (%s): %v", ev.ID, ev.Type, err)
	}
	return outcome
}

// tasksAbout is the doc's review/design task set — the query WL-RULE-162 says the
// set is, rather than a stored list.
func (f *docWatchFixture) tasksAbout(t *testing.T) []model.Task {
	t.Helper()
	tasks, err := f.st.ListTasks(t.Context(), store.TaskFilter{AboutDoc: f.doc.ID})
	if err != nil {
		t.Fatalf("list tasks about doc %d: %v", f.doc.ID, err)
	}
	return tasks
}

// abandon closes a task the way the state machine does, so OpenTaskForDoc
// stops counting it.
func (f *docWatchFixture) abandon(t *testing.T, taskID string) {
	t.Helper()
	_, _, err := f.st.RecordEvent(t.Context(), "cli", "abandon-"+taskID, "task.updated", nil,
		func(tx *sql.Tx, eventID int64) error {
			return store.Transition(tx, f.st.Now(), taskID, "ready", "abandoned", eventID)
		})
	if err != nil {
		t.Fatalf("abandon %s: %v", taskID, err)
	}
}

// wantActions asserts one cell of worklode_watcher_actions_total.
func (f *docWatchFixture) wantActions(t *testing.T, rule, outcome string, want float64) {
	t.Helper()
	got := testutil.ToFloat64(f.srv.watcherMetrics.Actions().WithLabelValues(rule, outcome))
	if got != want {
		t.Errorf("worklode_watcher_actions_total{rule=%q,outcome=%q} = %v, want %v", rule, outcome, got, want)
	}
}

func TestDocWatchMintsReviewOnSubmit(t *testing.T) {
	t.Parallel()
	f := newDocWatchFixture(t)

	if got := f.handle(t, f.submitted(t, 1)); got != eventbus.OutcomeApplied {
		t.Errorf("outcome = %q, want %q", got, eventbus.OutcomeApplied)
	}

	tasks := f.tasksAbout(t)
	if len(tasks) != 1 {
		t.Fatalf("tasks about the doc = %d, want 1: %+v", len(tasks), tasks)
	}
	got := tasks[0]
	for _, c := range []struct{ name, got, want string }{
		{"kind", got.Kind, "review"},
		{"state", got.State, "ready"},
		{"project", got.Project, f.doc.Project},
		{"created_by", got.CreatedBy, watcherActorID},
	} {
		if c.got != c.want {
			t.Errorf("%s = %q, want %q", c.name, c.got, c.want)
		}
	}
	if got.AboutDoc != f.doc.ID {
		t.Errorf("about_doc = %d, want %d", got.AboutDoc, f.doc.ID)
	}
	if !strings.Contains(string(got.Title), string(f.doc.Title)) {
		t.Errorf("title = %q, want it to name the document %q", got.Title, f.doc.Title)
	}
	f.wantActions(t, "review-on-submit", "applied", 1)
	f.wantActions(t, "review-on-submit", "suppressed", 0)
}

// TestDocWatchRedeliveryMintsOnce is idempotency layer 1 on its own: the same
// event row handled twice. The open-task guard would also stop the second
// mint, so the assertion is deliberately about the event, not the task —
// the second run's RecordEvent hits (source, external_id) and skips apply
// before any guard is consulted.
func TestDocWatchRedeliveryMintsOnce(t *testing.T) {
	t.Parallel()
	f := newDocWatchFixture(t)
	ev := f.submitted(t, 1)

	f.handle(t, ev)
	f.handle(t, ev)

	tasks := f.tasksAbout(t)
	if len(tasks) != 1 {
		t.Fatalf("tasks about the doc = %d, want 1: %+v", len(tasks), tasks)
	}
	// One state_log entry means apply ran once, which is the layer being
	// tested: two RecordEvent calls, one insert. The entry also names the
	// mint event, so the assertions below reach it without listing the log
	// (ListEvents is horizon-bounded; GetEvent by id is not).
	entries, err := f.st.StateLogForEntity(t.Context(), "task", tasks[0].ID)
	if err != nil {
		t.Fatalf("state log for %s: %v", tasks[0].ID, err)
	}
	if len(entries) != 1 {
		t.Fatalf("state log for %s = %+v, want exactly the mint entry", tasks[0].ID, entries)
	}
	mint, err := f.st.GetEvent(t.Context(), entries[0].EventID)
	if err != nil {
		t.Fatalf("get mint event %d: %v", entries[0].EventID, err)
	}
	wantExtID := "doc-lifecycle:review-on-submit:" + strconv.FormatInt(ev.ID, 10)
	if mint.Source != watcherEventSource || mint.ExternalID != wantExtID {
		t.Errorf("mint event = (%q, %q), want (%q, %q)",
			mint.Source, mint.ExternalID, watcherEventSource, wantExtID)
	}
	if !strings.Contains(string(mint.Payload), eventIRI(ev.ID)) {
		t.Errorf("payload %s does not carry prov:wasInformedBy %s", mint.Payload, eventIRI(ev.ID))
	}
	if tasks[0].InformedBy != ev.ID {
		t.Errorf("minted task InformedBy = %d, want the submission event %d", tasks[0].InformedBy, ev.ID)
	}
}

// TestDocWatchMaterializesApprovalOnSubmit is WL-REQ-170 / WL-REQ-124 at its
// source: submitting a document opens one unlaned awaiting approvals row
// bound to the submitted version, and the /reviews queue lists it. The row
// lands exactly once whether the same event is redelivered or a second,
// genuinely new submission arrives while it is still open: the
// OpenApprovalBound guard stops both, with the log's (source, external_id)
// key and InsertAwaitingApproval's ON CONFLICT behind it.
func TestDocWatchMaterializesApprovalOnSubmit(t *testing.T) {
	t.Parallel()
	f := newDocWatchFixture(t)
	ev := f.submitted(t, 1)

	f.handle(t, ev)
	f.handle(t, ev)

	rows, err := f.st.ListAwaitingApprovals(t.Context())
	if err != nil {
		t.Fatalf("list awaiting approvals: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("awaiting approvals = %d, want exactly 1: %+v", len(rows), rows)
	}
	got := rows[0]
	for _, c := range []struct{ name, got, want string }{
		{"entity_kind", got.EntityKind, "doc"},
		{"entity_id", got.EntityID, store.DocEntityID(f.doc.ID)},
		{"subject_revision", got.SubjectRevision, strconv.Itoa(f.doc.Version)},
		{"lane", got.Lane, ""},
		{"title", got.Title, string(f.doc.Title)},
		{"project", got.Project, f.doc.Project},
	} {
		if c.got != c.want {
			t.Errorf("%s = %q, want %q", c.name, c.got, c.want)
		}
	}
	if got.RequiredActor != nil || got.RequiredRole != nil {
		t.Errorf("row names a reviewer (%v/%v), want the unassigned row: named reviewers are separate lanes",
			got.RequiredActor, got.RequiredRole)
	}
	f.wantActions(t, "approval-on-submit", "applied", 1)
	f.wantActions(t, "approval-on-submit", "suppressed", 1)

	// A second submission — a new event, so the log's dedup does not apply —
	// while the row is still open: the guard suppresses it, and suppresses
	// only it. The review task's own guard is what stops the review mint.
	if got := f.handle(t, f.submitted(t, 2)); got != eventbus.OutcomeSuppressed {
		t.Errorf("outcome of the second submission = %q, want %q", got, eventbus.OutcomeSuppressed)
	}
	rows, err = f.st.ListAwaitingApprovals(t.Context())
	if err != nil {
		t.Fatalf("list awaiting approvals: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("awaiting approvals after a second submission = %d, want still 1: %+v", len(rows), rows)
	}
	f.wantActions(t, "approval-on-submit", "applied", 1)
	f.wantActions(t, "approval-on-submit", "suppressed", 2)
}

// TestDocWatchSuppressionCycle walks WL-RULE-179's whole cycle for the
// plan-on-accept rule: mint, suppress-with-a-note while the design task is
// open, and mint again once it closes — because sections accepted since the
// last plan do need planning.
func TestDocWatchSuppressionCycle(t *testing.T) {
	t.Parallel()
	f := newDocWatchFixture(t)

	f.handle(t, f.accepted(t, 1))
	tasks := f.tasksAbout(t)
	if len(tasks) != 1 || tasks[0].Kind != "design" {
		t.Fatalf("after the first acceptance: %+v, want one design task", tasks)
	}
	design := tasks[0].ID

	// A second acceptance while it is open: absorbed, not minted.
	second := f.accepted(t, 2)
	if got := f.handle(t, second); got != eventbus.OutcomeSuppressed {
		t.Errorf("outcome = %q, want %q", got, eventbus.OutcomeSuppressed)
	}
	if tasks := f.tasksAbout(t); len(tasks) != 1 {
		t.Fatalf("after the suppressed acceptance: %d tasks, want still 1: %+v", len(tasks), tasks)
	}
	entries, err := f.st.StateLogForEntity(t.Context(), "task", design)
	if err != nil {
		t.Fatalf("state log for %s: %v", design, err)
	}
	// jsonb round-trips with a space after the colon.
	wantAbsorbed := fmt.Sprintf(`"absorbed_event": %d`, second.ID)
	if !slicesContainsSubstring(entries, wantAbsorbed) {
		t.Errorf("state log for %s = %+v, want an entry containing %s", design, entries, wantAbsorbed)
	}
	f.wantActions(t, "plan-on-accept", "suppressed", 1)

	// Closed guard, so the next acceptance is real work again.
	f.abandon(t, design)
	if got := f.handle(t, f.accepted(t, 3)); got != eventbus.OutcomeApplied {
		t.Errorf("outcome after abandon = %q, want %q", got, eventbus.OutcomeApplied)
	}
	tasks = f.tasksAbout(t)
	if len(tasks) != 2 {
		t.Fatalf("after the third acceptance: %d tasks, want 2: %+v", len(tasks), tasks)
	}
	f.wantActions(t, "plan-on-accept", "applied", 2)
}

// TestDocWatchIgnoresVendorEvents: the log's dotted population is not RDF
// (WL-RULE-179) and no rule speaks about it, so it is acked untouched.
func TestDocWatchIgnoresVendorEvents(t *testing.T) {
	t.Parallel()
	f := newDocWatchFixture(t)

	id, _, err := f.st.RecordEvent(t.Context(), "github", "delivery-1", "push",
		[]byte(`{"ref":"refs/heads/main"}`), nil)
	if err != nil {
		t.Fatalf("record push event: %v", err)
	}
	ev, err := f.st.GetEvent(t.Context(), id)
	if err != nil {
		t.Fatalf("get event: %v", err)
	}

	if got := f.handle(t, ev); got != eventbus.OutcomeApplied {
		t.Errorf("outcome = %q, want %q", got, eventbus.OutcomeApplied)
	}
	if tasks := f.tasksAbout(t); len(tasks) != 0 {
		t.Fatalf("tasks about the doc = %d, want 0: %+v", len(tasks), tasks)
	}
	f.wantActions(t, "review-on-submit", "applied", 0)
	f.wantActions(t, "plan-on-accept", "applied", 0)
}

// TestDocWatchUnknownSubjectIsAnError: a wl:subject naming no document is
// returned as an error, not swallowed as an applied no-op. The loop then
// retries it head-of-line, which is right while the row is merely not
// visible yet; a genuinely deleted document is `lode event seek`'s problem.
func TestDocWatchUnknownSubjectIsAnError(t *testing.T) {
	t.Parallel()
	f := newDocWatchFixture(t)

	ev := f.emit(t, eventbus.DocumentSubmitted{
		Doc: "wlid:doc/spec-proj-999", Actor: "alice", At: f.st.Now(), Version: 1,
	})
	_, err := f.srv.handleDocLifecycle(t.Context(), ev)
	if !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("err = %v, want store.ErrNotFound", err)
	}
	if tasks := f.tasksAbout(t); len(tasks) != 0 {
		t.Fatalf("tasks about the doc = %d, want 0: %+v", len(tasks), tasks)
	}
}

func slicesContainsSubstring(entries []store.StateLogEntry, want string) bool {
	for _, e := range entries {
		if strings.Contains(e.Change, want) {
			return true
		}
	}
	return false
}

// TestDocWatchMintsReviewOnPatch is WL-REQ-170's re-review: a substantive
// in-place amendment left approved text modified since, so the rule mints one
// review task naming the sections it touched — once, however often the event
// is redelivered.
func TestDocWatchMintsReviewOnPatch(t *testing.T) {
	t.Parallel()
	f := newDocWatchFixture(t)
	ev := f.patched(t, 2, "substantive", "sec-1")

	if got := f.handle(t, ev); got != eventbus.OutcomeApplied {
		t.Errorf("outcome = %q, want %q", got, eventbus.OutcomeApplied)
	}
	f.handle(t, ev)

	tasks := f.tasksAbout(t)
	if len(tasks) != 1 {
		t.Fatalf("tasks about the doc = %d, want 1: %+v", len(tasks), tasks)
	}
	got := tasks[0]
	if got.Kind != "review" {
		t.Errorf("kind = %q, want review", got.Kind)
	}
	// The ref, not the title: §7.3's task names the document the way a
	// reader cites it, and the sections that need looking at.
	if want := "Re-review patched sections of WL-SPEC-25: sec-1"; string(got.Title) != want {
		t.Errorf("title = %q, want %q", got.Title, want)
	}

	entries, err := f.st.StateLogForEntity(t.Context(), "task", got.ID)
	if err != nil {
		t.Fatalf("state log for %s: %v", got.ID, err)
	}
	if len(entries) != 1 {
		t.Fatalf("state log for %s = %+v, want exactly the mint entry", got.ID, entries)
	}
	mint, err := f.st.GetEvent(t.Context(), entries[0].EventID)
	if err != nil {
		t.Fatalf("get mint event %d: %v", entries[0].EventID, err)
	}
	wantExtID := "doc-lifecycle:review-on-patch:" + strconv.FormatInt(ev.ID, 10)
	if mint.Source != watcherEventSource || mint.ExternalID != wantExtID {
		t.Errorf("mint event = (%q, %q), want (%q, %q)",
			mint.Source, mint.ExternalID, watcherEventSource, wantExtID)
	}
	f.wantActions(t, "review-on-patch", "applied", 1)
}

// TestDocWatchIgnoresNonSubstantivePatch: §8.5's note is the whole record of a
// non-substantive amendment, so there is nothing to re-review and the rule
// does not fire at all — not even as a suppression.
func TestDocWatchIgnoresNonSubstantivePatch(t *testing.T) {
	t.Parallel()
	f := newDocWatchFixture(t)

	if got := f.handle(t, f.patched(t, 2, "non-substantive", "sec-1")); got != eventbus.OutcomeApplied {
		t.Errorf("outcome = %q, want %q", got, eventbus.OutcomeApplied)
	}
	if tasks := f.tasksAbout(t); len(tasks) != 0 {
		t.Fatalf("tasks about the doc = %d, want 0: %+v", len(tasks), tasks)
	}
	f.wantActions(t, "review-on-patch", "applied", 0)
	f.wantActions(t, "review-on-patch", "suppressed", 0)
}

// watchPlanBody is the minimum a plan must be to pass CreateDoc's lint. It
// declares no tasks: this test drives the subscriber, not the mint pass.
const watchPlanBody = `---
status: draft
covers:
  - 025-documents-in-the-backbone.md#sec-1
---

# Cockpit progress page, part 1

Body.
`

// seedPlan adds an accepted plan to the fixture — the document a doc.stale
// event is about (§8.6 marks plans, never specs).
func (f *docWatchFixture) seedPlan(t *testing.T) *model.Doc {
	t.Helper()
	var plan *model.Doc
	_, _, err := f.st.RecordDocEvent(t.Context(), "create", "cli", "seed-plan", "doc.created", nil,
		func(tx *sql.Tx, eventID int64) error {
			var err error
			plan, err = store.CreateDoc(tx, f.st.Now(), store.DocInput{
				Project: "proj", Kind: "plan", Number: 66, Slug: "066-progress-1",
				Body: watchPlanBody, Owner: "alice", CreatedBy: "alice", Status: "accepted",
			}, eventID)
			return err
		})
	if err != nil {
		t.Fatalf("seed plan: %v", err)
	}
	return plan
}

// stale records the doc.stale event store.MarkPlansStale writes (WL-REQ-171):
// a dotted backbone type naming its document by numeric id, with the cause
// that tells the rule which sentence its body gets.
func (f *docWatchFixture) stale(t *testing.T, plan *model.Doc, version int) store.Event {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"doc": plan.ID, "cause": "amended", "spec": "025-documents-in-the-backbone",
		"anchors": []string{"sec-1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	id, inserted, err := f.st.RecordEvent(t.Context(), "system",
		store.StaleExternalID(plan.Slug, version), watcher.TypeDocStale, payload, nil)
	if err != nil {
		t.Fatalf("record stale event: %v", err)
	}
	if !inserted {
		t.Fatalf("record stale event: version %d already recorded", version)
	}
	row, err := f.st.GetEvent(t.Context(), id)
	if err != nil {
		t.Fatalf("get event %d: %v", id, err)
	}
	return row
}

// TestDocWatchMintsReplanOnStale: the doc.stale event the patch path records
// reaches the groom-on-stale rule (WL-REQ-109), which mints one "Re-plan" design task for the
// plan (WL-REQ-171). A second stale event while that task is open is
// suppressed onto it.
func TestDocWatchMintsReplanOnStale(t *testing.T) {
	t.Parallel()
	f := newDocWatchFixture(t)
	plan := f.seedPlan(t)

	if got := f.handle(t, f.stale(t, plan, 1)); got != eventbus.OutcomeApplied {
		t.Errorf("outcome = %q, want %q", got, eventbus.OutcomeApplied)
	}
	tasks, err := f.st.ListTasks(t.Context(), store.TaskFilter{AboutDoc: plan.ID})
	if err != nil {
		t.Fatalf("list tasks about plan %d: %v", plan.ID, err)
	}
	if len(tasks) != 1 {
		t.Fatalf("tasks about the plan = %d, want 1: %+v", len(tasks), tasks)
	}
	if tasks[0].Kind != "design" {
		t.Errorf("kind = %q, want design", tasks[0].Kind)
	}
	if want := "Re-plan: " + plan.Title; tasks[0].Title != want {
		t.Errorf("title = %q, want %q", tasks[0].Title, want)
	}
	// The plan is stale because the spec moved under it.
	if !strings.Contains(string(tasks[0].Body), "amended in") {
		t.Errorf("body = %q, want it to name the amendment as the cause", tasks[0].Body)
	}
	f.wantActions(t, "groom-on-stale", "applied", 1)

	// A second, genuinely new event while the design task is open mints
	// nothing and notes itself on the open task instead.
	if got := f.handle(t, f.stale(t, plan, 2)); got != eventbus.OutcomeSuppressed {
		t.Errorf("outcome = %q, want %q", got, eventbus.OutcomeSuppressed)
	}
	again, err := f.st.ListTasks(t.Context(), store.TaskFilter{AboutDoc: plan.ID})
	if err != nil {
		t.Fatalf("list tasks about plan %d: %v", plan.ID, err)
	}
	if len(again) != 1 {
		t.Fatalf("tasks about the plan = %d after a second stale event, want 1: %+v", len(again), again)
	}
	f.wantActions(t, "groom-on-stale", "suppressed", 1)
}

// TestDocWatchCompletesSettledReview: an accept completes the review task the
// submission minted, once, and an event that names no document runs the same
// check (WL-REQ-1929).
func TestDocWatchCompletesSettledReview(t *testing.T) {
	t.Parallel()
	f := newDocWatchFixture(t)
	f.handle(t, f.submitted(t, 1))
	review := f.tasksAbout(t)[0]

	record := func(ext, typ string, apply func(tx *sql.Tx, eventID int64) error) store.Event {
		t.Helper()
		id, _, err := f.st.RecordEvent(t.Context(), "cli", ext, typ, []byte(`{}`), apply)
		if err != nil {
			t.Fatal(err)
		}
		ev, err := f.st.GetEvent(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return ev
	}
	state := func() string {
		t.Helper()
		got, err := f.st.GetTask(t.Context(), review.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.State
	}

	f.handle(t, record("rule-1", watcher.TypeRuleAccepted, nil))
	if got := state(); got != "ready" {
		t.Fatalf("state with the approval awaiting = %s, want ready", got)
	}
	decided := record("decide-1", watcher.TypeApprovalDecided, func(tx *sql.Tx, _ int64) error {
		a, err := store.OpenApprovalForLane(tx, "doc", store.DocEntityID(f.doc.ID), "")
		if err != nil {
			return err
		}
		actor := "alice"
		return store.ResolveApproval(tx, a.ID, "approved", &actor, f.st.Now())
	})
	f.handle(t, decided)
	if got := state(); got != "completed" {
		t.Errorf("state after the approval = %s, want completed", got)
	}
	f.handle(t, decided)
	f.wantActions(t, "complete-review-on-settle", "applied", 1)
	f.wantActions(t, "complete-review-on-settle", "error", 0)
}

// TestDocWatchRejectionCompletesReview: a rejection completes the review task,
// and submitting the revised document mints a new review task and a new
// approval (WL-REQ-1929).
func TestDocWatchRejectionCompletesReview(t *testing.T) {
	t.Parallel()
	f := newDocWatchFixture(t)
	f.handle(t, f.submitted(t, 1))
	review := f.tasksAbout(t)[0]
	// Alice wrote the document, so somebody else decides on it.
	if err := f.st.CreateActor(t.Context(), "bob", "human", "Bob", false); err != nil {
		t.Fatal(err)
	}

	id, _, err := f.st.RecordEvent(t.Context(), "cli", "reject-1", watcher.TypeApprovalDecided, []byte(`{}`),
		func(tx *sql.Tx, _ int64) error {
			a, err := store.OpenApprovalForLane(tx, "doc", store.DocEntityID(f.doc.ID), "")
			if err != nil {
				return err
			}
			_, err = store.DecideApproval(tx, store.DecideInput{ApprovalID: a.ID, Decision: "reject",
				ActorID: "bob", HumanSession: true, Note: "no", Now: f.st.Now()})
			return err
		})
	if err != nil {
		t.Fatal(err)
	}
	ev, err := f.st.GetEvent(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	f.handle(t, ev)
	got, err := f.st.GetTask(t.Context(), review.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "completed" {
		t.Fatalf("state after the rejection = %s, want completed", got.State)
	}

	if _, _, err := f.st.RecordEvent(t.Context(), "cli", "edit-1", "doc.updated", nil,
		func(tx *sql.Tx, eventID int64) error {
			_, err := store.UpdateDocBody(tx, f.st.Now(), f.doc.ID, string(f.doc.Body)+"\nRevised.\n", 0, eventID)
			return err
		}); err != nil {
		t.Fatal(err)
	}
	f.handle(t, f.submitted(t, 2))
	if tasks := f.tasksAbout(t); len(tasks) != 2 {
		t.Errorf("review tasks after resubmitting = %d, want 2", len(tasks))
	}
	if open, err := f.st.OpenApprovalBound(t.Context(), "doc", store.DocEntityID(f.doc.ID), "2"); err != nil || !open {
		t.Errorf("open approval on version 2 = %v, %v, want true", open, err)
	}
}

// closeInvestigation makes a project one that ran through its stages and is
// closed.
func closeInvestigation(t *testing.T, st *store.Store, project string) {
	t.Helper()
	if err := st.CreateActor(t.Context(), "closer", "human", "Closer", false); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DBForTests().Exec(`UPDATE projects SET closed_at = now(), closed_by = 'closer',
		approval_flow = '{"flow": {"name": "story", "milestones": [{"title": "Report", "deliverables": [{"name": "Report", "stage": "report"}]}]}}'
		WHERE id = $1`, project); err != nil {
		t.Fatalf("close %s: %v", project, err)
	}
}

// TestDocWatchPassesOverAClosedProject: an event from just before the close
// asks for nothing any more, and does not hold up the queue behind it.
func TestDocWatchPassesOverAClosedProject(t *testing.T) {
	t.Parallel()
	f := newDocWatchFixture(t)
	submitted, accepted := f.submitted(t, 1), f.accepted(t, 1)
	closeInvestigation(t, f.st, "proj")
	for _, ev := range []store.Event{submitted, accepted} {
		if got := f.handle(t, ev); got != eventbus.OutcomeSuppressed {
			t.Errorf("%s = %v, want suppressed", ev.Type, got)
		}
	}
	if tasks := f.tasksAbout(t); len(tasks) != 0 {
		t.Errorf("tasks minted in a closed project: %+v", tasks)
	}
}

// TestDocWatchMintsNothingOnSync: specs moved to rule texts that were accepted
// already ask nobody for a review and for no plan (WL-REQ-1298).
func TestDocWatchMintsNothingOnSync(t *testing.T) {
	t.Parallel()
	f := newDocWatchFixture(t)
	act := func(typ string, apply func(tx *sql.Tx, eventID int64) error) {
		t.Helper()
		if _, _, err := f.st.RecordEvent(t.Context(), "cli", typ, typ, nil, apply); err != nil {
			t.Fatalf("%s: %v", typ, err)
		}
	}
	act("seed.accepted", func(tx *sql.Tx, eventID int64) error {
		if err := store.SetDocReviewers(tx, f.st.Now(), f.doc.ID, "alice", model.SetDocReviewersInput{Reviewers: []string{watcherActorID}}, eventID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE docs SET status = 'accepted' WHERE id = $1`, f.doc.ID)
		return err
	})
	act("seed.behind", func(tx *sql.Tx, _ int64) error {
		_, err := tx.Exec(`WITH v AS (INSERT INTO rule_versions (rule_id, version, heading, body, accepted)
		                     SELECT rule_id, 2, heading, 'Newer.', true FROM rule_versions RETURNING rule_id)
		                   UPDATE rules SET version = 2, status = 'accepted' WHERE id IN (SELECT rule_id FROM v)`)
		return err
	})
	moved, err := f.st.SyncDocs(t.Context(), "proj", "alice", true)
	if err != nil || len(moved.Specs) != 1 {
		t.Fatalf("sync = %+v, %v", moved, err)
	}
	var id int64
	if err := f.st.DBForTests().QueryRow(`SELECT id FROM events WHERE type = 'doc.synced'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	ev, err := f.st.GetEvent(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if got := f.handle(t, ev); got != eventbus.OutcomeApplied {
		t.Errorf("outcome = %q, want %q", got, eventbus.OutcomeApplied)
	}
	var asked int
	if err := f.st.DBForTests().QueryRow(`SELECT (SELECT count(*) FROM tasks) + (SELECT count(*) FROM approvals)`).Scan(&asked); err != nil || asked != 0 {
		t.Errorf("tasks and approvals = %d, %v, want none", asked, err)
	}
}
