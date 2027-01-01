package store

import (
	"database/sql"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/progress"
)

// progressSpecBody is a spec with three anchored sections, the ones
// progressPlanBody covers.
const progressSpecBody = `---
status: draft
---

# Progress

## 1. Why {#sec-1}

Why body.

## 2. Scope {#sec-2}

Scope body.

## 3. Model {#sec-3}

Model body.
`

// progressPlanBody covers the three sections and mints two tasks.
const progressPlanBody = `---
status: draft
covers:
  - 066-progress.md#sec-1
  - 066-progress.md#sec-2
  - 066-progress.md#sec-3
---

# Progress plan

## Tasks

### Task 1 — First task

` + "```yaml" + `
kind: feature
priority: high
blockedBy: []
` + "```" + `

Do the first thing.

### Task 2 — Second task

` + "```yaml" + `
kind: feature
priority: medium
blockedBy: []
` + "```" + `

Do the second thing.
`

// seedProgressCorpus creates the spec and the plan, accepts the plan so it
// mints its two tasks, and returns both documents plus the minted task ids in
// definition order.
func seedProgressCorpus(t *testing.T, s *Store) (specID, planID int64, taskIDs []string) {
	t.Helper()
	spec := mustCreateDoc(t, s, DocInput{
		Project: "p1", Kind: "spec", Number: 66, Slug: "066-progress",
		Body: progressSpecBody, CreatedBy: "stig",
	})
	plan := mustCreateDoc(t, s, DocInput{
		Project: "p1", Kind: "plan", Slug: "066-progress-plan",
		Body: progressPlanBody, CreatedBy: "stig",
	})
	_, minted, err := acceptDoc(t, s, plan.ID, "stig")
	if err != nil {
		t.Fatalf("AcceptDoc(plan): %v", err)
	}
	if len(minted) != 2 {
		t.Fatalf("minted %d tasks, want 2", len(minted))
	}
	for _, m := range minted {
		taskIDs = append(taskIDs, m.ID)
	}
	return spec.ID, plan.ID, taskIDs
}

// TestProjectProgress: one read returns the project's specs with their
// sections in document order, its plans with their covers, and the
// tasks each plan minted with the position each one sits at.
func TestProjectProgress(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	specID, planID, taskIDs := seedProgressCorpus(t, s)
	walkTo(t, s, taskIDs[0], "merged")

	in, err := s.ProjectProgress(t.Context(), "p1", "", nil)
	if err != nil {
		t.Fatalf("ProjectProgress: %v", err)
	}

	if in.Project != "p1" {
		t.Errorf("Project = %q, want p1", in.Project)
	}
	if len(in.Specs) != 1 {
		t.Fatalf("got %d specs, want 1", len(in.Specs))
	}
	spec := in.Specs[0]
	if spec.Doc != specID {
		t.Errorf("spec Doc = %d, want %d", spec.Doc, specID)
	}
	if spec.Ref != "P1-SPEC-66" {
		t.Errorf("spec Ref = %q, want P1-SPEC-66", spec.Ref)
	}
	// Status and owner ride along for WL-REQ-1337's Accept button, which is
	// offered on a draft document and enabled only for its owner.
	if spec.Status != "draft" || spec.Owner != "stig" {
		t.Errorf("spec Status/Owner = %q/%q, want draft/stig", spec.Status, spec.Owner)
	}
	wantAnchors := []string{"sec-1", "sec-2", "sec-3"}
	if len(spec.Sections) != len(wantAnchors) {
		t.Fatalf("got %d sections, want %d", len(spec.Sections), len(wantAnchors))
	}
	for i, want := range wantAnchors {
		if spec.Sections[i].Anchor != want {
			t.Errorf("section %d anchor = %q, want %q", i, spec.Sections[i].Anchor, want)
		}
		// WL-REQ-1963: each section names the rule arranged at it.
		if !strings.HasPrefix(spec.Sections[i].Rule, "P1-REQ-") {
			t.Errorf("section %d rule = %q, want a P1-REQ ref", i, spec.Sections[i].Rule)
		}
	}

	if len(in.Plans) != 1 {
		t.Fatalf("got %d plans, want 1", len(in.Plans))
	}
	plan := in.Plans[0]
	if plan.Doc != planID {
		t.Errorf("plan Doc = %d, want %d", plan.Doc, planID)
	}
	if plan.Status != "accepted" {
		t.Errorf("plan Status = %q, want accepted", plan.Status)
	}
	if plan.Owner != "stig" {
		t.Errorf("plan Owner = %q, want stig", plan.Owner)
	}
	var gotAnchors []string
	for _, c := range plan.Covers {
		if c.Spec != specID {
			t.Errorf("cover %s Spec = %d, want %d", c.Anchor, c.Spec, specID)
		}
		gotAnchors = append(gotAnchors, c.Anchor)
	}
	if !slices.Equal(gotAnchors, wantAnchors) {
		t.Errorf("covers = %v, want %v", gotAnchors, wantAnchors)
	}

	if len(plan.Tasks) != 2 {
		t.Fatalf("got %d tasks, want 2", len(plan.Tasks))
	}
	byID := map[string]progress.Task{}
	for _, task := range plan.Tasks {
		byID[task.ID] = task
	}
	if got := byID[taskIDs[0]]; got.State != "merged" || got.Position != "merged" {
		t.Errorf("task %s = state %q position %q, want merged/merged",
			taskIDs[0], got.State, got.Position)
	}
	if got := byID[taskIDs[1]]; got.State != "ready" || got.Position != "ready" {
		t.Errorf("task %s = state %q position %q, want ready/ready",
			taskIDs[1], got.State, got.Position)
	}

	if in.Rally != nil {
		t.Errorf("Rally = %+v, want nil", in.Rally)
	}
}

// TestProjectProgressFollowsRepoDoneState: a merged task is landed only once
// it reaches its repo's done_state (WL-REQ-1335). In a deployed_prod repo
// the plan stays in_progress; once the repo gates on merged it is built.
func TestProjectProgressFollowsRepoDoneState(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	ctx := t.Context()
	if err := s.AddRepo(ctx, "p1", "acme/app"); err != nil {
		t.Fatalf("AddRepo: %v", err)
	}
	if err := s.SetRepoDoneState(ctx, "acme/app", "deployed_prod"); err != nil {
		t.Fatalf("SetRepoDoneState: %v", err)
	}
	_, _, taskIDs := seedProgressCorpus(t, s)
	for i, id := range taskIDs {
		walkTo(t, s, id, "merged")
		landCommit(t, s, id, "acme/app", fmt.Sprintf("sha%04d", i))
	}

	planState := func() string {
		t.Helper()
		in, err := s.ProjectProgress(ctx, "p1", "", nil)
		if err != nil {
			t.Fatalf("ProjectProgress: %v", err)
		}
		if len(in.Plans) != 1 {
			t.Fatalf("got %d plans, want 1", len(in.Plans))
		}
		return progress.PlanState(in.Plans[0].Status, in.Plans[0].Tasks)
	}

	if got := planState(); got != "in_progress" {
		t.Errorf("deployed_prod repo: plan state = %q, want in_progress", got)
	}
	if err := s.SetRepoDoneState(ctx, "acme/app", "merged"); err != nil {
		t.Fatalf("SetRepoDoneState: %v", err)
	}
	if got := planState(); got != "built" {
		t.Errorf("merged repo: plan state = %q, want built", got)
	}
}

// TestProjectProgressPositionFromPRAndCI: an open task carrying a PR whose
// head SHA has a running CI run reports the checks rung of WL-REQ-1336's ladder.
func TestProjectProgressPositionFromPRAndCI(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	_, _, taskIDs := seedProgressCorpus(t, s)

	// UpsertPR ignores the TaskID field and correlates on the head ref, so
	// the branch is what binds this PR to the task.
	taskID := taskIDs[1]
	if _, err := upsertPR(t, s, PullRequest{
		Repo: "org/repo", Number: 7, Title: "Second task", State: "open",
		HeadRef: taskID + "-second-task", HeadSHA: "deadbeef",
		URL: "https://example.test/pr/7", OpenedAt: s.Now(), UpdatedAt: s.Now(),
	}, "body"); err != nil {
		t.Fatalf("UpsertPR: %v", err)
	}
	if err := upsertCIRun(t, s, CIRun{
		Repo: "org/repo", HeadSHA: "deadbeef", Workflow: "ci",
		Status: "in_progress", StartedAt: s.Now(), UpdatedAt: s.Now(),
	}); err != nil {
		t.Fatalf("UpsertCIRun: %v", err)
	}

	in, err := s.ProjectProgress(t.Context(), "p1", "", nil)
	if err != nil {
		t.Fatalf("ProjectProgress: %v", err)
	}
	if len(in.Plans) != 1 {
		t.Fatalf("got %d plans, want 1", len(in.Plans))
	}
	var got string
	for _, task := range in.Plans[0].Tasks {
		if task.ID == taskID {
			got = task.Position
		}
	}
	if want := "checks running on PR #7"; got != want {
		t.Errorf("position = %q, want %q", got, want)
	}
}

// TestProjectProgressPositionQueued covers WL-REQ-1336:
// a task whose PR has entered the merge queue reads as "queued for merge"
// ahead of any PR/CI rung, and a task whose PR has not is unaffected.
func TestProjectProgressPositionQueued(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	_, _, taskIDs := seedProgressCorpus(t, s)

	queuedTask, openTask := taskIDs[0], taskIDs[1]
	if _, err := upsertPR(t, s, PullRequest{
		Repo: "org/repo", Number: 7, Title: "First task", State: "open",
		HeadRef: queuedTask + "-first-task", HeadSHA: "aaaaaaa",
		URL: "https://example.test/pr/7", OpenedAt: s.Now(), UpdatedAt: s.Now(),
	}, "body"); err != nil {
		t.Fatalf("UpsertPR(queued): %v", err)
	}
	if _, err := upsertPR(t, s, PullRequest{
		Repo: "org/repo", Number: 8, Title: "Second task", State: "open",
		HeadRef: openTask + "-second-task", HeadSHA: "bbbbbbb",
		URL: "https://example.test/pr/8", OpenedAt: s.Now(), UpdatedAt: s.Now(),
	}, "body"); err != nil {
		t.Fatalf("UpsertPR(open): %v", err)
	}

	queuedAt := s.Now()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := SetPRQueued(tx, "org/repo", 7, &queuedAt); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	in, err := s.ProjectProgress(t.Context(), "p1", "", nil)
	if err != nil {
		t.Fatalf("ProjectProgress: %v", err)
	}
	if len(in.Plans) != 1 {
		t.Fatalf("got %d plans, want 1", len(in.Plans))
	}
	positions := map[string]string{}
	for _, task := range in.Plans[0].Tasks {
		positions[task.ID] = task.Position
	}
	if got, want := positions[queuedTask], "queued for merge"; got != want {
		t.Errorf("queued task position = %q, want %q", got, want)
	}
	if got, want := positions[openTask], "PR #8 open"; got != want {
		t.Errorf("open task position = %q, want %q", got, want)
	}
}

// TestProjectProgressPlanningTask: the open design task about a spec rides
// along on the read, so the page can draw it as a link instead of WL-REQ-1337's
// Plan button. A closed one is not carried — that spec owes planning again.
func TestProjectProgressPlanningTask(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	specID, _, _ := seedProgressCorpus(t, s)

	if in, err := s.ProjectProgress(t.Context(), "p1", "", nil); err != nil {
		t.Fatalf("ProjectProgress: %v", err)
	} else if in.Specs[0].PlanningTask != "" {
		t.Fatalf("PlanningTask = %q before any mint, want empty", in.Specs[0].PlanningTask)
	}

	planning := createTask(t, s, s.Now(), TaskInput{
		ProjectID: "p1", Title: "Plan it", Body: "body", Priority: "medium",
		Kind: "design", AboutDoc: specID, CreatedBy: "stig",
	})
	in, err := s.ProjectProgress(t.Context(), "p1", "", nil)
	if err != nil {
		t.Fatalf("ProjectProgress: %v", err)
	}
	if got := in.Specs[0].PlanningTask; got != planning.ID {
		t.Fatalf("PlanningTask = %q, want %s", got, planning.ID)
	}

	// The same rule OpenTaskForDoc holds: an abandoned task is not open.
	walkTo(t, s, planning.ID, "abandoned")
	if in, err := s.ProjectProgress(t.Context(), "p1", "", nil); err != nil {
		t.Fatalf("ProjectProgress: %v", err)
	} else if in.Specs[0].PlanningTask != "" {
		t.Errorf("PlanningTask = %q after abandoning it, want empty", in.Specs[0].PlanningTask)
	}
}

// TestProjectProgressSpecsFilter: a non-empty specs filter narrows the read
// to those spec ids and the plans that cover at least one of them (WL-SPEC-85
// §5.2) — a second, unrelated spec and its own plan are absent from the
// result entirely, while the requested spec's own sections, covering plan
// and derived group/next act come back exactly as an unfiltered read
// produces them.
func TestProjectProgressSpecsFilter(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	specID, planID, _ := seedProgressCorpus(t, s)

	otherSpec := mustCreateDoc(t, s, DocInput{
		Project: "p1", Kind: "spec", Number: 67, Slug: "067-other",
		Body: progressSpecBody, CreatedBy: "stig",
	})
	otherPlan := mustCreateDoc(t, s, DocInput{
		Project: "p1", Kind: "plan", Slug: "067-other-plan",
		Body:      strings.ReplaceAll(progressPlanBody, "066-progress.md", "067-other.md"),
		CreatedBy: "stig",
	})
	if _, _, err := acceptDoc(t, s, otherPlan.ID, "stig"); err != nil {
		t.Fatalf("AcceptDoc(otherPlan): %v", err)
	}

	full, err := s.ProjectProgress(t.Context(), "p1", "", nil)
	if err != nil {
		t.Fatalf("ProjectProgress (unfiltered): %v", err)
	}
	if len(full.Specs) != 2 || len(full.Plans) != 2 {
		t.Fatalf("unfiltered read: got %d specs, %d plans, want 2, 2", len(full.Specs), len(full.Plans))
	}

	filtered, err := s.ProjectProgress(t.Context(), "p1", "", []int64{specID})
	if err != nil {
		t.Fatalf("ProjectProgress (filtered): %v", err)
	}
	if len(filtered.Specs) != 1 || filtered.Specs[0].Doc != specID {
		t.Fatalf("filtered specs = %+v, want just spec %d", filtered.Specs, specID)
	}
	if len(filtered.Plans) != 1 || filtered.Plans[0].Doc != planID {
		t.Fatalf("filtered plans = %+v, want just plan %d (not otherSpec's %d)",
			filtered.Plans, planID, otherSpec.ID)
	}
	if len(filtered.Plans[0].Tasks) != 2 {
		t.Fatalf("filtered plan carries %d tasks, want 2", len(filtered.Plans[0].Tasks))
	}

	fullSpec, ok := findProgressSpec(progress.Derive(full), specID)
	if !ok {
		t.Fatalf("unfiltered derivation has no spec %d", specID)
	}
	filteredSpec, ok := findProgressSpec(progress.Derive(filtered), specID)
	if !ok {
		t.Fatalf("filtered derivation has no spec %d", specID)
	}
	if filteredSpec.Group != fullSpec.Group {
		t.Errorf("filtered Group = %q, want %q (same as unfiltered)", filteredSpec.Group, fullSpec.Group)
	}
	if !reflect.DeepEqual(filteredSpec.Next, fullSpec.Next) {
		t.Errorf("filtered Next = %+v, want %+v (same as unfiltered)", filteredSpec.Next, fullSpec.Next)
	}
}

// findProgressSpec finds one spec in a derived model.ProjectProgress by its
// document id.
func findProgressSpec(p model.ProjectProgress, doc int64) (model.ProgressSpec, bool) {
	for _, g := range p.Groups {
		for _, sp := range g.Specs {
			if sp.Doc == doc {
				return sp, true
			}
		}
	}
	return model.ProgressSpec{}, false
}

// TestProgressPlacements: a minted task resolves through plan_doc to the specs its
// plan covers, a planning task resolves through about_doc straight to the
// spec it is about, and a task in the project's draft rally carries that
// rally's band while a sibling task does not.
func TestProgressPlacements(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	specID, planID, taskIDs := seedProgressCorpus(t, s)

	planning := createTask(t, s, s.Now(), TaskInput{
		ProjectID: "p1", Title: "Plan it", Body: "body", Priority: "medium",
		Kind: "design", AboutDoc: specID, CreatedBy: "stig",
	})

	var rally *model.Task
	if err := rallyTx(t, s, func(tx *sql.Tx, eventID int64) error {
		var err error
		rally, err = EnsureDraftRally(tx, s.Now(), "p1", "stig", eventID)
		return err
	}); err != nil {
		t.Fatalf("EnsureDraftRally: %v", err)
	}
	if err := rallyTx(t, s, func(tx *sql.Tx, eventID int64) error {
		_, err := AddRallyMembers(tx, s.Now(), rally.ID, []string{taskIDs[0]}, eventID)
		return err
	}); err != nil {
		t.Fatalf("AddRallyMembers: %v", err)
	}

	refs, err := s.ProgressPlacements(t.Context(), "p1",
		[]string{taskIDs[0], taskIDs[1], planning.ID}, nil, nil)
	if err != nil {
		t.Fatalf("ProgressPlacements: %v", err)
	}
	byTask := map[string]ProgressPlacement{}
	for _, r := range refs {
		byTask[r.Task] = r
	}

	for _, id := range taskIDs {
		ref, ok := byTask[id]
		if !ok {
			t.Fatalf("no ref for minted task %s", id)
		}
		if ref.Plan != planID {
			t.Errorf("task %s Plan = %d, want %d", id, ref.Plan, planID)
		}
		if len(ref.Specs) != 1 || ref.Specs[0] != specID {
			t.Errorf("task %s Specs = %v, want [%d]", id, ref.Specs, specID)
		}
	}

	planningRef, ok := byTask[planning.ID]
	if !ok {
		t.Fatalf("no ref for planning task %s", planning.ID)
	}
	if planningRef.Plan != 0 {
		t.Errorf("planning task Plan = %d, want 0 (about_doc names the spec directly)", planningRef.Plan)
	}
	if len(planningRef.Specs) != 1 || planningRef.Specs[0] != specID {
		t.Errorf("planning task Specs = %v, want [%d]", planningRef.Specs, specID)
	}

	member := byTask[taskIDs[0]]
	if member.Rally == nil {
		t.Fatalf("rally member %s: Rally = nil, want set", taskIDs[0])
	}
	if member.Rally.ID != rally.ID {
		t.Errorf("rally member %s: Rally.ID = %s, want %s", taskIDs[0], member.Rally.ID, rally.ID)
	}
	if other := byTask[taskIDs[1]]; other.Rally != nil {
		t.Errorf("non-member %s: Rally = %+v, want nil", taskIDs[1], other.Rally)
	}

	in, err := s.ProjectProgress(t.Context(), "p1", "", nil)
	if err != nil {
		t.Fatalf("ProjectProgress: %v", err)
	}
	rule := in.Specs[0].Sections[0].Rule

	// A deleted row keeps its place, so an open page hears that it is gone.
	if err := deleteTask(t, s, taskIDs[0], "stig", "filed twice"); err != nil {
		t.Fatalf("delete task: %v", err)
	}
	for _, id := range []int64{planID, specID} {
		if err := deleteDoc(t, s, id, "stig", "filed twice"); err != nil {
			t.Fatalf("delete doc %d: %v", id, err)
		}
	}
	refs, err = s.ProgressPlacements(t.Context(), "p1", taskIDs[:1], []int64{planID, specID}, []string{rule, "P1-REQ-999", "no ref"})
	if err != nil {
		t.Fatalf("ProgressPlacements of deleted rows: %v", err)
	}
	want := []ProgressPlacement{
		{Plan: planID, Specs: []int64{specID}},
		{Specs: []int64{specID}},
		{Task: taskIDs[0], Plan: planID, Specs: []int64{specID}, Rally: member.Rally},
		{Rule: rule, Specs: []int64{specID}},
	}
	for i := range refs {
		// The band is the rally's as it is now: this member no longer counts
		if refs[i].Rally != nil && refs[i].Rally.ID == rally.ID {
			refs[i].Rally = member.Rally
		}
	}
	if !reflect.DeepEqual(refs, want) {
		t.Errorf("placements of deleted rows = %+v, want %+v", refs, want)
	}
}

// progressLoadPlanBody renders a plan covering the seeded spec's sec-1 with
// n tasks in it, so a footprint test can seed tens of tasks without writing
// tens of fixtures.
func progressLoadPlanBody(name string, n int) string {
	var b strings.Builder
	b.WriteString("---\nstatus: draft\ncovers:\n  - 066-progress.md#sec-1\n---\n\n# " +
		name + "\n\n## Tasks\n\n")
	for i := 1; i <= n; i++ {
		fmt.Fprintf(&b, "### Task %d — %s task %d\n\n```yaml\nkind: feature\npriority: medium\nblockedBy: []\n```\n\nBody.\n\n",
			i, name, i)
	}
	return b.String()
}

// tableScans is seq_scan + idx_scan for one table in the test's own
// database, taken after pg_stat_force_next_flush has pushed this backend's
// pending counters out. The pool is pinned to one connection for the
// measurement, so the backend that ran the read is the backend that flushes.
func tableScans(t *testing.T, s *Store, table string) int64 {
	t.Helper()
	var n int64
	if err := s.db.QueryRowContext(t.Context(), `
SELECT coalesce(seq_scan, 0) + coalesce(idx_scan, 0)
  FROM pg_stat_user_tables WHERE relname = $1`, table).Scan(&n); err != nil {
		t.Fatalf("read scan count for %s: %v", table, err)
	}
	return n
}

// TestProjectProgressQueryFootprint pins the read's query footprint: one
// progress read of a project with tens of tasks must not scan project_repos,
// task_edges or docs per task. It reads WL-843's regression directly — the
// old path called ListProjectWorkFacts, whose taskClosed/planUnfinished
// subqueries run once per task in the project, and drove these three tables
// into the hundreds of scans on a real corpus.
func TestProjectProgressQueryFootprint(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	ctx := t.Context()
	if err := s.AddRepo(ctx, "p1", "acme/app"); err != nil {
		t.Fatalf("AddRepo: %v", err)
	}
	seedProgressCorpus(t, s)

	// Four more plans of eight tasks each, chained by plan-level 'blocks'
	// edges so planUnfinished has something to evaluate per task.
	const plans, perPlan = 4, 8
	var planIDs []int64
	var taskIDs []string
	for i := range plans {
		name := fmt.Sprintf("load-%d", i)
		plan := mustCreateDoc(t, s, DocInput{
			Project: "p1", Kind: "plan", Slug: name,
			Body: progressLoadPlanBody(name, perPlan), CreatedBy: "stig",
		})
		_, minted, err := acceptDoc(t, s, plan.ID, "stig")
		if err != nil {
			t.Fatalf("AcceptDoc(%s): %v", name, err)
		}
		planIDs = append(planIDs, plan.ID)
		for _, m := range minted {
			taskIDs = append(taskIDs, m.ID)
		}
	}
	for i := 1; i < len(planIDs); i++ {
		if _, err := s.db.ExecContext(ctx,
			`INSERT INTO doc_edges (from_doc, type, to_doc)
			 VALUES ($1, 'blockedBy', $2)`, planIDs[i], planIDs[i-1]); err != nil {
			t.Fatalf("insert plan blocks edge: %v", err)
		}
	}

	// Most tasks land with a commit on the repo's default branch, so
	// taskClosed's task_commits ⋈ main_commits ⋈ project_repos subquery
	// actually fires for them; the rest stay open, one of them leased and
	// one of them blocked by a task edge.
	for i, id := range taskIDs {
		if i%4 == 0 {
			continue
		}
		walkTo(t, s, id, "merged")
		landCommit(t, s, id, "acme/app", fmt.Sprintf("sha%04d", i))
	}
	if err := addEdge(t, s, taskIDs[0], taskIDs[4], "buildDependsOn"); err != nil {
		t.Fatalf("addEdge: %v", err)
	}
	// taskIDs[4] is open and sits in the first plan, so nothing blocks it.
	if _, err := s.Claim(ctx, taskIDs[4], "stig", "host:/tmp/wt", 0); err != nil {
		t.Fatalf("Claim: %v", err)
	}

	// Pin the pool so reset, read and flush all land on one backend.
	s.db.SetMaxOpenConns(1)
	if _, err := s.db.ExecContext(ctx, `SELECT pg_stat_force_next_flush()`); err != nil {
		t.Fatalf("pre-flush: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `SELECT pg_stat_reset()`); err != nil {
		t.Fatalf("pg_stat_reset: %v", err)
	}

	in, err := s.ProjectProgress(ctx, "p1", "", nil)
	if err != nil {
		t.Fatalf("ProjectProgress: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `SELECT pg_stat_force_next_flush()`); err != nil {
		t.Fatalf("post-flush: %v", err)
	}

	// The read still has to answer for every task, or the ceiling below
	// would pass on an empty result.
	var tasks int
	for _, p := range in.Plans {
		tasks += len(p.Tasks)
	}
	if want := plans*perPlan + 2; tasks != want {
		t.Fatalf("read returned %d tasks, want %d", tasks, want)
	}

	// A per-task subquery on a 34-task project puts each of these in the
	// dozens; the ceiling is comfortably under that and comfortably over
	// what the bulk reads need.
	const ceiling = 20
	for _, table := range []string{"project_repos", "task_edges", "docs"} {
		if got := tableScans(t, s, table); got > ceiling {
			t.Errorf("%s scans = %d, want <= %d", table, got, ceiling)
		} else {
			t.Logf("%s scans = %d", table, got)
		}
	}
}

// TestProjectProgressSkipsWithdrawnPlans: a withdrawn plan is not read.
func TestProjectProgressSkipsWithdrawnPlans(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	_, planID, _ := seedProgressCorpus(t, s)
	if _, err := s.db.ExecContext(t.Context(), `UPDATE docs SET status = 'withdrawn' WHERE id = $1`, planID); err != nil {
		t.Fatalf("withdraw plan: %v", err)
	}
	in, err := s.ProjectProgress(t.Context(), "p1", "", nil)
	if err != nil {
		t.Fatalf("ProjectProgress: %v", err)
	}
	if len(in.Plans) != 0 {
		t.Errorf("got %d plans, want 0", len(in.Plans))
	}
}

// TestProjectProgressCountsRequirementsOnly: a spec's sections are the ones
// that arrange a live requirement. A rule of any other kind, a withdrawn
// requirement, a heading and text with no rule at all are left out.
func TestProjectProgressCountsRequirementsOnly(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	// No plan: an accepted plan's cover keeps a rule a requirement (WL-REQ-165).
	specID := mustCreateDoc(t, s, DocInput{
		Project: "p1", Kind: "spec", Number: 66, Slug: "066-progress",
		Body: progressSpecBody, CreatedBy: "stig",
	}).ID
	anchors := func() []string {
		t.Helper()
		in, err := s.ProjectProgress(t.Context(), "p1", "", nil)
		if err != nil {
			t.Fatalf("ProjectProgress: %v", err)
		}
		var got []string
		for _, sec := range in.Specs[0].Sections {
			got = append(got, sec.Anchor+" "+sec.Rule)
		}
		return got
	}
	// progressSpecBody arranges sec-1, sec-2, sec-3 as rules 1, 2, 3.
	if got, want := anchors(), []string{"sec-1 P1-REQ-1", "sec-2 P1-REQ-2", "sec-3 P1-REQ-3"}; !slices.Equal(got, want) {
		t.Fatalf("sections = %v, want %v", got, want)
	}
	for _, kind := range designdoc.RuleKinds {
		if kind == designdoc.RuleKindRequirement {
			continue
		}
		setRuleKind(t, s, 2, kind)
		if got, want := anchors(), []string{"sec-1 P1-REQ-1", "sec-3 P1-REQ-3"}; !slices.Equal(got, want) {
			t.Errorf("sections with rule 2 a %s = %v, want %v", kind, got, want)
		}
	}
	if _, err := s.db.ExecContext(t.Context(), `UPDATE rules SET status = 'withdrawn' WHERE number = 3`); err != nil {
		t.Fatalf("withdraw rule 3: %v", err)
	}
	if got, want := anchors(), []string{"sec-1 P1-REQ-1"}; !slices.Equal(got, want) {
		t.Errorf("sections with rule 3 withdrawn = %v, want %v", got, want)
	}
	// The section stays when its rule is no longer arranged at it, the way
	// template text such as "Non-goals" is stored.
	if _, err := s.db.ExecContext(t.Context(), `DELETE FROM doc_rules WHERE doc_id = $1`, specID); err != nil {
		t.Fatalf("take the rules out: %v", err)
	}
	if got := anchors(); got != nil {
		t.Errorf("sections without a rule = %v, want none", got)
	}
}

// TestProjectProgressSpecWithoutRules: a spec that arranges no rule yet still
// says how many sections it has, so that it can be planned. One with a rule of
// any kind, or with no section, has none to say.
func TestProjectProgressSpecWithoutRules(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	specID := mustCreateDoc(t, s, DocInput{
		Project: "p1", Kind: "spec", Number: 66, Slug: "066-progress",
		Body: progressSpecBody, CreatedBy: "stig",
	}).ID
	want := func(what string, n int) {
		t.Helper()
		in, err := s.ProjectProgress(t.Context(), "p1", "", []int64{specID})
		if err != nil {
			t.Fatalf("ProjectProgress: %v", err)
		}
		if got := in.Specs[0].NoRuleSections; got != n {
			t.Errorf("%s: NoRuleSections = %d, want %d", what, got, n)
		}
	}
	exec := func(query string) {
		t.Helper()
		if _, err := s.db.ExecContext(t.Context(), query, specID); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	want("three requirements", 0)
	for n := int64(1); n <= 3; n++ {
		setRuleKind(t, s, n, designdoc.RuleKindDefinition)
	}
	want("three definitions", 0)
	exec(`UPDATE doc_rules SET rule_id = NULL, rule_version = NULL, heading = 'Scope' WHERE doc_id = $1 AND position = 0`)
	exec(`DELETE FROM doc_rules WHERE doc_id = $1 AND position > 0`)
	want("one heading, and text with no rule", 3)
	exec(`DELETE FROM doc_sections WHERE doc_id = $1`)
	want("no section", 0)
}

// TestProjectProgressSkipsRetiredSpecs: a withdrawn or superseded spec is not read.
func TestProjectProgressSkipsRetiredSpecs(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"withdrawn", "superseded"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			s := openDocStore(t)
			specID, _, _ := seedProgressCorpus(t, s)
			if _, err := s.db.ExecContext(t.Context(), `UPDATE docs SET status = $2 WHERE id = $1`, specID, status); err != nil {
				t.Fatalf("set spec status: %v", err)
			}
			in, err := s.ProjectProgress(t.Context(), "p1", "", nil)
			if err != nil {
				t.Fatalf("ProjectProgress: %v", err)
			}
			if len(in.Specs) != 0 {
				t.Errorf("got %d specs, want 0", len(in.Specs))
			}
		})
	}
}

// progressTaskByID finds one task in a read, failing the test when it is absent.
func progressTaskByID(t *testing.T, in progress.Input, id string) progress.Task {
	t.Helper()
	for _, p := range in.Plans {
		for _, task := range p.Tasks {
			if task.ID == id {
				return task
			}
		}
	}
	t.Fatalf("task %s not in the read", id)
	return progress.Task{}
}

// seedPRApproval gives a task an open PR numbered n, with a passing CI run,
// whose approval awaits actor.
func seedPRApproval(t *testing.T, s *Store, taskID string, n int64, actor string) {
	t.Helper()
	if _, err := upsertPR(t, s, PullRequest{
		Repo: "org/repo", Number: n, Title: taskID, State: "open",
		HeadRef: taskID + "-work", HeadSHA: fmt.Sprintf("sha-%d", n),
		URL: fmt.Sprintf("https://example.test/pr/%d", n), OpenedAt: s.Now(), UpdatedAt: s.Now(),
	}, "body"); err != nil {
		t.Fatalf("UpsertPR: %v", err)
	}
	success := "success"
	if err := upsertCIRun(t, s, CIRun{
		Repo: "org/repo", HeadSHA: fmt.Sprintf("sha-%d", n), Workflow: "ci",
		Status: "completed", Conclusion: &success, StartedAt: s.Now(), UpdatedAt: s.Now(),
	}); err != nil {
		t.Fatalf("UpsertCIRun: %v", err)
	}
	seedApproval(t, s, "pr", PREntityID("org/repo", n), actor, "")
}

// seedApproval inserts one awaiting approval on an entity for an actor or a role.
func seedApproval(t *testing.T, s *Store, kind, entityID, actor, role string) {
	t.Helper()
	if _, err := s.db.ExecContext(t.Context(), `
INSERT INTO approvals (entity_kind, entity_id, subject_revision, required_actor, required_role,
                       state, created_at)
VALUES ($1, $2, 'r1', nullif($3, ''), nullif($4, ''), 'awaiting', now())`,
		kind, entityID, actor, role); err != nil {
		t.Fatalf("insert approval: %v", err)
	}
}

// seedDecision poses one open decision on a task.
func seedDecision(t *testing.T, s *Store, taskID, key string) {
	t.Helper()
	if _, err := s.db.ExecContext(t.Context(), `
INSERT INTO decisions (task_id, key, position, question, response_type)
VALUES ($1, $2, 1, 'Which?', 'freetext')`, taskID, key); err != nil {
		t.Fatalf("insert decision: %v", err)
	}
}

// TestProjectProgressStallReasons covers WL-REQ-1962's store facts: the same
// read differs by subject. An approval on a task's PR awaiting ada is ada's
// turn and nobody else's; an approval whose role stig's groups hold is stig's
// turn; a decision is its assignee's to answer; a blocked task names its
// blocker; a plan names the unfinished plan it is blockedBy.
func TestProjectProgressStallReasons(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	ctx := t.Context()
	_, planID, ids := seedProgressCorpus(t, s)
	t0, t1 := ids[0], ids[1]

	seedPRApproval(t, s, t0, 7, "ada")
	if err := addEdge(t, s, t1, t0, "buildDependsOn"); err != nil {
		t.Fatalf("addEdge: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE actors SET groups = '["leads"]' WHERE id = 'stig'`); err != nil {
		t.Fatalf("set groups: %v", err)
	}
	seedApproval(t, s, "task", t1, "", "leads")

	later := mustCreateDoc(t, s, DocInput{
		Project: "p1", Kind: "plan", Slug: "later",
		Body: progressLoadPlanBody("later", 1), CreatedBy: "stig",
	})
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO doc_edges (from_doc, type, to_doc) VALUES ($1, 'blockedBy', $2)`,
		later.ID, planID); err != nil {
		t.Fatalf("insert blockedBy: %v", err)
	}

	read := func(subject string) progress.Input {
		t.Helper()
		in, err := s.ProjectProgress(ctx, "p1", subject, nil)
		if err != nil {
			t.Fatalf("ProjectProgress(%s): %v", subject, err)
		}
		return in
	}
	for subject, want := range map[string][2]string{
		"ada":  {"your_turn", "blocked"},
		"stig": {"idle", "your_turn"},
		"":     {"idle", "blocked"},
	} {
		in := read(subject)
		if got := progressTaskByID(t, in, t0).Stall; got != want[0] {
			t.Errorf("%s: %s stall = %q, want %q", subject, t0, got, want[0])
		}
		blocked := progressTaskByID(t, in, t1)
		if blocked.Stall != want[1] {
			t.Errorf("%s: %s stall = %q, want %q", subject, t1, blocked.Stall, want[1])
		}
		if blocked.BlockedBy != t0 {
			t.Errorf("%s: %s blocked by %q, want %q", subject, t1, blocked.BlockedBy, t0)
		}
	}

	in := read("ada")
	for _, p := range in.Plans {
		var want []string
		if p.Doc == later.ID {
			want = []string{"P1-PLAN-1"}
		}
		if !slices.Equal(p.BlockedBy, want) {
			t.Errorf("plan %s blocked by %v, want %v", p.Ref, p.BlockedBy, want)
		}
	}

	// The PR approval decided, a decision on t0 assigned to ada is still her turn.
	if _, err := s.db.ExecContext(ctx, `UPDATE approvals SET state = 'approved' WHERE entity_kind = 'pr'`); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET assignee = 'ada' WHERE id = $1`, t0); err != nil {
		t.Fatalf("assign: %v", err)
	}
	seedDecision(t, s, t0, "which")
	if got := progressTaskByID(t, read("ada"), t0).Stall; got != "your_turn" {
		t.Errorf("ada after decision: %s stall = %q, want your_turn", t0, got)
	}
	if got := progressTaskByID(t, read("stig"), t0).Stall; got != "idle" {
		t.Errorf("stig after decision: %s stall = %q, want idle", t0, got)
	}

	// Unassigned, the decision is the crew's to answer: stig is on it, ada is not.
	if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET assignee = NULL WHERE id = $1`, t0); err != nil {
		t.Fatalf("unassign: %v", err)
	}
	if _, err := s.db.ExecContext(ctx,
		`INSERT INTO project_participants (project_id, actor_id, role, added_at) VALUES ('p1', 'stig', 'member', now())`); err != nil {
		t.Fatalf("add crew: %v", err)
	}
	if got := progressTaskByID(t, read("stig"), t0).Stall; got != "your_turn" {
		t.Errorf("stig on the crew: %s stall = %q, want your_turn", t0, got)
	}
	if got := progressTaskByID(t, read("ada"), t0).Stall; got != "idle" {
		t.Errorf("ada off the crew: %s stall = %q, want idle", t0, got)
	}
}

// storeQueries is the sum of worklode_store_queries_total across every
// store function: how many queries the store has issued so far.
func storeQueries(t *testing.T, reg *prometheus.Registry) float64 {
	t.Helper()
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	var n float64
	for _, mf := range mfs {
		if mf.GetName() == "worklode_store_queries_total" {
			for _, m := range mf.GetMetric() {
				n += m.GetCounter().GetValue()
			}
		}
	}
	return n
}

// TestProjectProgressQueryCount: the number of queries one read issues does
// not grow with the number of tasks, approvals, decisions or blockers. Every
// fact family is present before the first read, so the second read's count
// differs only if some read runs per row.
func TestProjectProgressQueryCount(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	s := OpenTestStore(t, WithMetrics(reg))
	seedDocsProject(t, s)
	seedDocsActor(t, s, "stig")
	seedDocsActor(t, s, "ada")
	ctx := t.Context()
	_, firstPlan, _ := seedProgressCorpus(t, s)

	var pr int64
	addLoad := func(name string, blockedBy int64) int64 {
		t.Helper()
		plan := mustCreateDoc(t, s, DocInput{
			Project: "p1", Kind: "plan", Slug: name,
			Body: progressLoadPlanBody(name, 6), CreatedBy: "stig",
		})
		_, minted, err := acceptDoc(t, s, plan.ID, "stig")
		if err != nil {
			t.Fatalf("AcceptDoc(%s): %v", name, err)
		}
		if _, err := s.db.ExecContext(ctx,
			`INSERT INTO doc_edges (from_doc, type, to_doc) VALUES ($1, 'blockedBy', $2)`,
			plan.ID, blockedBy); err != nil {
			t.Fatalf("insert blockedBy: %v", err)
		}
		for i := 0; i+1 < len(minted); i += 2 {
			pr++
			seedPRApproval(t, s, minted[i].ID, pr, "ada")
			seedApproval(t, s, "task", minted[i+1].ID, "stig", "")
			seedDecision(t, s, minted[i+1].ID, "q")
			if err := addEdge(t, s, minted[i+1].ID, minted[i].ID, "buildDependsOn"); err != nil {
				t.Fatalf("addEdge: %v", err)
			}
		}
		return plan.ID
	}
	count := func() float64 {
		t.Helper()
		before := storeQueries(t, reg)
		if _, err := s.ProjectProgress(ctx, "p1", "ada", nil); err != nil {
			t.Fatalf("ProjectProgress: %v", err)
		}
		return storeQueries(t, reg) - before
	}

	second := addLoad("load-a", firstPlan)
	small := count()
	addLoad("load-c", addLoad("load-b", second))
	if big := count(); big != small {
		t.Errorf("queries per read = %v with 8 tasks, %v with 20: the read runs a query per row", small, big)
	}
}
