package store

import (
	"database/sql"
	"errors"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func TestBlockingFanOutChainAndBranch(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)

	a := createTask(t, s, taskTestNow, defaultTaskInput())
	b := createTask(t, s, taskTestNow, defaultTaskInput())
	c := createTask(t, s, taskTestNow, defaultTaskInput())
	d := createTask(t, s, taskTestNow, defaultTaskInput())

	if err := addEdge(t, s, b.ID, a.ID, "buildDependsOn"); err != nil {
		t.Fatalf("AddEdge a blocks b: %v", err)
	}
	if err := addEdge(t, s, c.ID, b.ID, "buildDependsOn"); err != nil {
		t.Fatalf("AddEdge b blocks c: %v", err)
	}
	if err := addEdge(t, s, d.ID, a.ID, "buildDependsOn"); err != nil {
		t.Fatalf("AddEdge a blocks d: %v", err)
	}

	got, err := s.BlockingFanOut(t.Context())
	if err != nil {
		t.Fatalf("BlockingFanOut: %v", err)
	}
	want := map[string]int{a.ID: 3, b.ID: 1}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("BlockingFanOut: got %v, want %v", got, want)
	}
	if _, ok := got[c.ID]; ok {
		t.Fatalf("BlockingFanOut: %s should be absent (fan-out 0), got %v", c.ID, got)
	}
	if _, ok := got[d.ID]; ok {
		t.Fatalf("BlockingFanOut: %s should be absent (fan-out 0), got %v", d.ID, got)
	}
}

// TestBlockingFanOutCycleTerminates pins the query's one real failure mode:
// the schema does not prevent blocks-cycles — AddEdge refuses the write that
// closes one, but rows predating that guard can still hold one — and only the
// CTE's UNION dedup keeps the recursion finite. A UNION ALL regression would
// hang here instead of returning.
func TestBlockingFanOutCycleTerminates(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)

	a := createTask(t, s, taskTestNow, defaultTaskInput())
	b := createTask(t, s, taskTestNow, defaultTaskInput())

	if err := addEdge(t, s, b.ID, a.ID, "buildDependsOn"); err != nil {
		t.Fatalf("AddEdge a blocks b: %v", err)
	}
	insertEdgeRaw(t, s, a.ID, b.ID, "buildDependsOn")

	got, err := s.BlockingFanOut(t.Context())
	if err != nil {
		t.Fatalf("BlockingFanOut: %v", err)
	}
	// In a cycle each root reaches every member including itself.
	want := map[string]int{a.ID: 2, b.ID: 2}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("BlockingFanOut cycle: got %v, want %v", got, want)
	}
}

func TestBlockingFanOutDiamond(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)

	a := createTask(t, s, taskTestNow, defaultTaskInput())
	b := createTask(t, s, taskTestNow, defaultTaskInput())
	c := createTask(t, s, taskTestNow, defaultTaskInput())
	d := createTask(t, s, taskTestNow, defaultTaskInput())

	if err := addEdge(t, s, b.ID, a.ID, "buildDependsOn"); err != nil {
		t.Fatalf("AddEdge a blocks b: %v", err)
	}
	if err := addEdge(t, s, c.ID, a.ID, "buildDependsOn"); err != nil {
		t.Fatalf("AddEdge a blocks c: %v", err)
	}
	if err := addEdge(t, s, d.ID, b.ID, "buildDependsOn"); err != nil {
		t.Fatalf("AddEdge b blocks d: %v", err)
	}
	if err := addEdge(t, s, d.ID, c.ID, "buildDependsOn"); err != nil {
		t.Fatalf("AddEdge c blocks d: %v", err)
	}

	got, err := s.BlockingFanOut(t.Context())
	if err != nil {
		t.Fatalf("BlockingFanOut: %v", err)
	}
	// d is reachable from a via both b and c, but must be counted once.
	want := map[string]int{a.ID: 3, b.ID: 1, c.ID: 1}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("BlockingFanOut diamond: got %v, want %v", got, want)
	}
	if _, ok := got[d.ID]; ok {
		t.Fatalf("BlockingFanOut diamond: %s should be absent (fan-out 0), got %v", d.ID, got)
	}
}

// rankTestNow is a shared timestamp for rankTasks fixtures that don't care
// about created_at ordering.
var rankTestNow = time.Date(2026, 7, 20, 9, 0, 0, 0, time.UTC)

func rankTask(id, priority, concern string, createdAt time.Time) model.Task {
	return model.Task{ID: id, Priority: priority, Concern: concern, CreatedAt: createdAt}
}

func rankIDs(tasks []model.Task) []string {
	ids := make([]string, len(tasks))
	for i, t := range tasks {
		ids[i] = t.ID
	}
	return ids
}

// TestRankTasksWorkedExample pins the spec-02 worked example exactly: focus
// [security, completeness], five candidates with the given priority/concern/
// fan-out. Default order is critical-first; --strict-focus drops that and
// sorts T3 (critical but off-focus) by its own concern rank instead.
func TestRankTasksWorkedExample(t *testing.T) {
	t.Parallel()
	focus := []string{"security", "completeness"}
	t1 := rankTask("HDB-1", "high", "completeness", rankTestNow)
	t2 := rankTask("HDB-2", "high", "security", rankTestNow)
	t3 := rankTask("HDB-3", "critical", "usability", rankTestNow)
	t4 := rankTask("HDB-4", "medium", "security", rankTestNow)
	t5 := rankTask("HDB-5", "high", "performance", rankTestNow)

	in := []rankInput{
		{Task: t1, Focus: focus, FanOut: 5},
		{Task: t2, Focus: focus, FanOut: 1},
		{Task: t3, Focus: focus, FanOut: 0},
		{Task: t4, Focus: focus, FanOut: 8},
		{Task: t5, Focus: focus, FanOut: 12},
	}

	gotDefault := rankIDs(rankTasks(in, false))
	wantDefault := []string{"HDB-3", "HDB-2", "HDB-4", "HDB-1", "HDB-5"}
	if !reflect.DeepEqual(gotDefault, wantDefault) {
		t.Fatalf("rankTasks default: got %v, want %v", gotDefault, wantDefault)
	}

	gotStrict := rankIDs(rankTasks(in, true))
	wantStrict := []string{"HDB-2", "HDB-4", "HDB-1", "HDB-3", "HDB-5"}
	if !reflect.DeepEqual(gotStrict, wantStrict) {
		t.Fatalf("rankTasks strict-focus: got %v, want %v", gotStrict, wantStrict)
	}
}

// TestRankTasksDeterministic pins spec acceptance 7: identical input always
// yields identical output, run repeatedly.
func TestRankTasksDeterministic(t *testing.T) {
	t.Parallel()
	focus := []string{"security", "completeness"}
	in := []rankInput{
		{Task: rankTask("HDB-1", "high", "completeness", rankTestNow), Focus: focus, FanOut: 5},
		{Task: rankTask("HDB-2", "high", "security", rankTestNow), Focus: focus, FanOut: 1},
		{Task: rankTask("HDB-3", "critical", "usability", rankTestNow), Focus: focus, FanOut: 0},
		{Task: rankTask("HDB-4", "medium", "security", rankTestNow), Focus: focus, FanOut: 8},
		{Task: rankTask("HDB-5", "high", "performance", rankTestNow), Focus: focus, FanOut: 12},
	}

	first := rankIDs(rankTasks(in, false))
	for i := 0; i < 10; i++ {
		got := rankIDs(rankTasks(in, false))
		if !reflect.DeepEqual(got, first) {
			t.Fatalf("rankTasks run %d: got %v, want %v (same as first run)", i, got, first)
		}
	}
}

// TestRankTasksTiebreakCreatedAt pins the created_at asc tiebreak: two
// otherwise-identical candidates sort by which was created first.
func TestRankTasksTiebreakCreatedAt(t *testing.T) {
	t.Parallel()
	older := rankTestNow
	newer := rankTestNow.Add(time.Hour)
	in := []rankInput{
		{Task: rankTask("HDB-2", "high", "", newer), FanOut: 0},
		{Task: rankTask("HDB-1", "high", "", older), FanOut: 0},
	}
	got := rankIDs(rankTasks(in, false))
	want := []string{"HDB-1", "HDB-2"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rankTasks tiebreak created_at: got %v, want %v", got, want)
	}
}

// TestRankTasksTiebreakNumericID pins the numeric-id tiebreak: HDB-9 must
// sort before HDB-10 (a plain string compare would get this backwards).
func TestRankTasksTiebreakNumericID(t *testing.T) {
	t.Parallel()
	in := []rankInput{
		{Task: rankTask("HDB-10", "high", "", rankTestNow), FanOut: 0},
		{Task: rankTask("HDB-9", "high", "", rankTestNow), FanOut: 0},
	}
	got := rankIDs(rankTasks(in, false))
	want := []string{"HDB-9", "HDB-10"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rankTasks tiebreak numeric id: got %v, want %v", got, want)
	}
}

// TestRankTasksFanOutDirection pins the fan_out desc key: two candidates
// equal on every earlier key must sort higher fan-out first. (The worked
// example never isolates this key, so a direction flip would otherwise
// survive the suite.)
func TestRankTasksFanOutDirection(t *testing.T) {
	t.Parallel()
	in := []rankInput{
		{Task: rankTask("HDB-1", "high", "", rankTestNow), FanOut: 2},
		{Task: rankTask("HDB-2", "high", "", rankTestNow), FanOut: 7},
	}
	got := rankIDs(rankTasks(in, false))
	want := []string{"HDB-2", "HDB-1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rankTasks fan-out direction: got %v, want %v", got, want)
	}
}

func TestNumericTaskIDGeneralPrefix(t *testing.T) {
	t.Parallel()
	if numericTaskID("SW-9") != 9 {
		t.Errorf("numericTaskID(SW-9) = %d, want 9", numericTaskID("SW-9"))
	}
	if numericTaskID("AB12-10") != 10 {
		t.Errorf("numericTaskID(AB12-10) = %d, want 10", numericTaskID("AB12-10"))
	}
	if numericTaskID("bad") != math.MaxInt {
		t.Errorf("numericTaskID(bad) should be MaxInt")
	}
}

// claimNextTestNow is the shared clock for ClaimNext DB fixtures.
var claimNextTestNow = time.Date(2026, 7, 20, 12, 0, 0, 0, time.UTC)

// openClaimNextStore opens a task store with a controllable clock, the way
// openLeaseStore does for lease tests (ClaimNext calls through to Claim).
func openClaimNextStore(t *testing.T) *Store {
	t.Helper()
	s := openTaskStore(t)
	now := claimNextTestNow
	s.SetNowFunc(func() time.Time { return now })
	return s
}

// workedExampleFiller creates n draft filler tasks and adds a "buildDependsOn" edge
// from each to task, giving task the desired blocking fan-out without
// affecting task's own ready-set membership (a draft filler is never a
// candidate, and blocking a filler does not block the blocker).
func workedExampleFiller(t *testing.T, s *Store, task *model.Task, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		in := defaultTaskInput()
		in.Draft = true
		filler := createTask(t, s, claimNextTestNow, in)
		if err := addEdge(t, s, filler.ID, task.ID, "buildDependsOn"); err != nil {
			t.Fatalf("addEdge filler for %s: %v", task.ID, err)
		}
	}
}

// workedExampleFixture creates the five spec-02 worked-example tasks (in id
// order, so the shared created_at tiebreaks by numeric id exactly as the
// worked example expects) with fan-out wired via real blocks edges to draft
// filler tasks, and sets the project focus to [security, completeness]. It
// returns the tasks in T1..T5 order.
func workedExampleFixture(t *testing.T, s *Store) (t1, t2, t3, t4, t5 *model.Task) {
	t.Helper()
	ctx := t.Context()
	if err := s.SetProjectFocus(ctx, "horndb", []string{"security", "completeness"}); err != nil {
		t.Fatalf("SetProjectFocus: %v", err)
	}

	mk := func(priority, concern string) *model.Task {
		in := defaultTaskInput()
		in.Priority = priority
		in.Concern = concern
		return createTask(t, s, claimNextTestNow, in)
	}
	t1 = mk("high", "completeness")
	t2 = mk("high", "security")
	t3 = mk("critical", "usability")
	t4 = mk("medium", "security")
	t5 = mk("high", "performance")

	workedExampleFiller(t, s, t1, 5)
	workedExampleFiller(t, s, t2, 1)
	workedExampleFiller(t, s, t4, 8)
	workedExampleFiller(t, s, t5, 12)
	return t1, t2, t3, t4, t5
}

// TestClaimNextWorkedExampleDefault pins spec acceptance 2: the default
// (critical-first) key over the worked-example fixture claims T3.
func TestClaimNextWorkedExampleDefault(t *testing.T) {
	t.Parallel()
	s := openClaimNextStore(t)
	ctx := t.Context()
	t1, t2, t3, t4, t5 := workedExampleFixture(t, s)
	_, _, _, _ = t1, t2, t4, t5

	res, err := s.ClaimNext(ctx, ClaimNextOpts{ActorID: "stig", Worktree: "h:/.worktrees/1"})
	if err != nil {
		t.Fatalf("ClaimNext: %v", err)
	}
	if !res.Claimed || res.Task == nil || res.Task.ID != t3.ID {
		t.Fatalf("ClaimNext default: got %+v, want claim of %s", res, t3.ID)
	}
	if res.Lease == nil || res.Lease.Worktree != "h:/.worktrees/1" {
		t.Fatalf("ClaimNext default lease: got %+v, want worktree h:/.worktrees/1", res.Lease)
	}
	mustState(t, s, t3.ID, "in_progress")
}

// TestClaimNextWorkedExampleStrictFocus pins spec acceptance 2 and 4: under
// --strict-focus (a fresh fixture, since the default test above already
// claimed T3), the top-ranked task is T2.
func TestClaimNextWorkedExampleStrictFocus(t *testing.T) {
	t.Parallel()
	s := openClaimNextStore(t)
	ctx := t.Context()
	_, t2, _, _, _ := workedExampleFixture(t, s)

	res, err := s.ClaimNext(ctx, ClaimNextOpts{StrictFocus: true, ActorID: "stig", Worktree: "h:/.worktrees/1"})
	if err != nil {
		t.Fatalf("ClaimNext strict-focus: %v", err)
	}
	if !res.Claimed || res.Task == nil || res.Task.ID != t2.ID {
		t.Fatalf("ClaimNext strict-focus: got %+v, want claim of %s", res, t2.ID)
	}
	mustState(t, s, t2.ID, "in_progress")
}

// TestClaimNextSoftFocusNeverIdles pins spec acceptance 3: with only
// off-focus ready tasks available, ClaimNext still claims one rather than
// reporting none-ready.
func TestClaimNextSoftFocusNeverIdles(t *testing.T) {
	t.Parallel()
	s := openClaimNextStore(t)
	ctx := t.Context()
	if err := s.SetProjectFocus(ctx, "horndb", []string{"security"}); err != nil {
		t.Fatalf("SetProjectFocus: %v", err)
	}

	in := defaultTaskInput()
	in.Priority = "medium"
	in.Concern = "completeness"
	off := createTask(t, s, claimNextTestNow, in)

	res, err := s.ClaimNext(ctx, ClaimNextOpts{ActorID: "stig", Worktree: "h:/.worktrees/1"})
	if err != nil {
		t.Fatalf("ClaimNext: %v", err)
	}
	if !res.Claimed || res.Task == nil || res.Task.ID != off.ID {
		t.Fatalf("ClaimNext soft focus: got %+v, want claim of off-focus task %s", res, off.ID)
	}
}

// TestClaimNextSkipsNeedsDecomposition pins spec acceptance 5: a task
// labelled needs_decomposition is excluded from the ready set even when it
// is the only ready task, so ClaimNext reports no claim rather than an
// error.
// TestClaimNextKindFilter pins WL-95: Kind narrows the candidate set before
// ranking runs, the same way ProjectID does — a higher-ranked task of a
// different kind must not shadow the top-ranked candidate of the requested
// kind.
func TestClaimNextKindFilter(t *testing.T) {
	t.Parallel()
	s := openClaimNextStore(t)
	ctx := t.Context()

	feature := defaultTaskInput()
	feature.Priority = "critical"
	feature.Kind = "feature"
	critFeature := createTask(t, s, claimNextTestNow, feature)

	chore := defaultTaskInput()
	chore.Priority = "low"
	chore.Kind = "chore"
	lowChore := createTask(t, s, claimNextTestNow, chore)

	res, err := s.ClaimNext(ctx, ClaimNextOpts{Kind: "chore", ActorID: "stig", Worktree: "h:/.worktrees/1"})
	if err != nil {
		t.Fatalf("ClaimNext: %v", err)
	}
	if !res.Claimed || res.Task == nil || res.Task.ID != lowChore.ID {
		t.Fatalf("ClaimNext kind=chore: got %+v, want claim of %s (not the higher-ranked %s feature)", res, lowChore.ID, critFeature.ID)
	}
	mustState(t, s, lowChore.ID, "in_progress")
	mustState(t, s, critFeature.ID, "ready")
}

// TestClaimNextKindFilterNoMatch pins the empty-result shape: a kind filter
// that matches nothing behaves like an empty ready set, not an error.
func TestClaimNextKindFilterNoMatch(t *testing.T) {
	t.Parallel()
	s := openClaimNextStore(t)
	ctx := t.Context()
	createTask(t, s, claimNextTestNow, defaultTaskInput()) // kind "feature"

	res, err := s.ClaimNext(ctx, ClaimNextOpts{Kind: "chore", ActorID: "stig", Worktree: "h:/.worktrees/1"})
	if err != nil {
		t.Fatalf("ClaimNext: %v", err)
	}
	if res.Claimed || res.Task != nil {
		t.Fatalf("ClaimNext kind=chore with only a feature ready: got %+v, want Claimed:false Task:nil", res)
	}
}

// TestClaimNextKindFilterList pins WL-REQ-171: Kind takes a comma-separated
// list, so a high-tier loop asking for design,review claims the design task
// and leaves the higher-ranked feature for the mechanical loop.
func TestClaimNextKindFilterList(t *testing.T) {
	t.Parallel()
	s := openClaimNextStore(t)
	ctx := t.Context()

	feature := defaultTaskInput()
	feature.Priority = "critical"
	feature.Kind = "feature"
	critFeature := createTask(t, s, claimNextTestNow, feature)

	design := defaultTaskInput()
	design.Priority = "low"
	design.Kind = "design"
	lowDesign := createTask(t, s, claimNextTestNow, design)

	res, err := s.ClaimNext(ctx, ClaimNextOpts{Kind: "design,review", ActorID: "stig", Worktree: "h:/.worktrees/1"})
	if err != nil {
		t.Fatalf("ClaimNext: %v", err)
	}
	if !res.Claimed || res.Task == nil || res.Task.ID != lowDesign.ID {
		t.Fatalf("ClaimNext kind=design,review: got %+v, want claim of %s (not the higher-ranked %s feature)", res, lowDesign.ID, critFeature.ID)
	}
	mustState(t, s, lowDesign.ID, "in_progress")
	mustState(t, s, critFeature.ID, "ready")

	// The complementary list picks the feature the first claim skipped, so
	// the two loops between them drain the ready set.
	res, err = s.ClaimNext(ctx, ClaimNextOpts{Kind: "feature,bug,chore", ActorID: "stig", Worktree: "h:/.worktrees/2"})
	if err != nil {
		t.Fatalf("ClaimNext: %v", err)
	}
	if !res.Claimed || res.Task == nil || res.Task.ID != critFeature.ID {
		t.Fatalf("ClaimNext kind=feature,bug,chore: got %+v, want claim of %s", res, critFeature.ID)
	}
}

// TestClaimNextKindFilterListNoMatch pins the empty-result shape for a list
// that matches nothing: no claim, no error.
func TestClaimNextKindFilterListNoMatch(t *testing.T) {
	t.Parallel()
	s := openClaimNextStore(t)
	createTask(t, s, claimNextTestNow, defaultTaskInput()) // kind "feature"

	res, err := s.ClaimNext(t.Context(), ClaimNextOpts{Kind: "design,review", ActorID: "stig", Worktree: "h:/.worktrees/1"})
	if err != nil {
		t.Fatalf("ClaimNext: %v", err)
	}
	if res.Claimed || res.Task != nil {
		t.Fatalf("ClaimNext kind=design,review with only a feature ready: got %+v, want Claimed:false Task:nil", res)
	}
}

func TestClaimNextSkipsNeedsDecomposition(t *testing.T) {
	t.Parallel()
	s := openClaimNextStore(t)
	ctx := t.Context()
	task := createTask(t, s, claimNextTestNow, defaultTaskInput())

	if err := s.Tx(ctx, func(tx *sql.Tx) error {
		return UpdateTaskFields(tx, claimNextTestNow, task.ID, nil, nil, nil, nil, nil, boolPtr(true), nil, nil, nil, nil)
	}); err != nil {
		t.Fatalf("set needs_decomposition: %v", err)
	}

	res, err := s.ClaimNext(ctx, ClaimNextOpts{ActorID: "stig", Worktree: "h:/.worktrees/1"})
	if err != nil {
		t.Fatalf("ClaimNext: %v", err)
	}
	if res.Claimed || res.Task != nil {
		t.Fatalf("ClaimNext with only a needs_decomposition task: got %+v, want Claimed:false Task:nil", res)
	}
}

// TestHumanOnlySkippedByRankButClaimableByID pins both halves of WL-466 in one
// place, because either alone is the wrong feature: a human_only task must
// never be handed out by the ranked path (ClaimNext, and Frontier which shares
// readyCandidates with it), and must still be claimable by id, which is the
// escape hatch for the person it is waiting on.
func TestHumanOnlySkippedByRankButClaimableByID(t *testing.T) {
	t.Parallel()
	s := openClaimNextStore(t)
	ctx := t.Context()

	top := defaultTaskInput()
	top.Priority = "critical"
	human := createTask(t, s, claimNextTestNow, top)

	next := defaultTaskInput()
	next.Priority = "low"
	runnerUp := createTask(t, s, claimNextTestNow, next)

	if err := s.Tx(ctx, func(tx *sql.Tx) error {
		return UpdateTaskFields(tx, claimNextTestNow, human.ID, nil, nil, nil, nil, nil, nil, boolPtr(true), nil, nil, nil)
	}); err != nil {
		t.Fatalf("set human_only: %v", err)
	}

	frontier, _, err := s.Frontier(ctx, "")
	if err != nil {
		t.Fatalf("Frontier: %v", err)
	}
	for _, tk := range frontier {
		if tk.ID == human.ID {
			t.Fatalf("Frontier offered human_only task %s", human.ID)
		}
	}

	res, err := s.ClaimNext(ctx, ClaimNextOpts{ActorID: "stig", Worktree: "h:/.worktrees/1"})
	if err != nil {
		t.Fatalf("ClaimNext: %v", err)
	}
	if !res.Claimed || res.Task == nil || res.Task.ID != runnerUp.ID {
		t.Fatalf("ClaimNext: got %+v, want claim of %s (the human_only %s must be skipped despite ranking first)",
			res, runnerUp.ID, human.ID)
	}

	if _, err := s.Claim(ctx, human.ID, "stig", "h:/.worktrees/2", 0); err != nil {
		t.Fatalf("Claim by id of a human_only task: %v, want success", err)
	}
	mustState(t, s, human.ID, "in_progress")

	got, err := s.GetTask(ctx, human.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if !got.HumanOnly {
		t.Fatal("human_only did not round-trip through the task columns")
	}
}

// TestDecisionNeverInReadySet pins WL-REQ-97 as amended (WL-638): a decision
// task has nothing to check out, so it never appears in the ready set even
// when ready, unblocked and unleased. Unlike human_only, this is not an
// escape hatch a direct claim can get past (see TestClaimRejectsDecision) —
// a decision is simply never claimable.
func TestDecisionNeverInReadySet(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	decisionIn := defaultTaskInput()
	decisionIn.Kind = "decision"
	decision := createTask(t, s, taskTestNow, decisionIn)
	sibling := createTask(t, s, taskTestNow, defaultTaskInput())

	got, err := s.readyCandidates(t.Context(), "", "")
	if err != nil {
		t.Fatalf("readyCandidates: %v", err)
	}
	if len(got) != 1 || got[0].ID != sibling.ID {
		t.Fatalf("candidates = %v, want [%s] (decision %s excluded)", taskIDs(got), sibling.ID, decision.ID)
	}
}

// TestClaimNextIgnoresFollowUpTo pins WL-REQ-87: follow_up_to is provenance, not
// scheduling. A follow-up is claimable while its origin is wide open, which is
// exactly what separates it from blocks.
func TestClaimNextIgnoresFollowUpTo(t *testing.T) {
	t.Parallel()
	s := openClaimNextStore(t)
	ctx := t.Context()
	origin := createTask(t, s, claimNextTestNow, defaultTaskInput())
	followUp := createTask(t, s, claimNextTestNow, defaultTaskInput())

	if _, _, err := s.RecordEvent(ctx, "cli", nextExt(t), "task.edge_added", nil,
		func(tx *sql.Tx, eventID int64) error {
			return AddEdge(tx, claimNextTestNow, followUp.ID, origin.ID, "followUpTo", "manual", eventID)
		}); err != nil {
		t.Fatalf("AddEdge followUpTo: %v", err)
	}

	blocked, err := s.BlockedTaskIDs(ctx)
	if err != nil {
		t.Fatalf("BlockedTaskIDs: %v", err)
	}
	if blocked[followUp.ID] {
		t.Fatal("follow-up reports blocked, want claimable: followUpTo gates nothing")
	}

	res, err := s.ClaimNext(ctx, ClaimNextOpts{ActorID: "stig", Worktree: "h:/.worktrees/1"})
	if err != nil {
		t.Fatalf("ClaimNext: %v", err)
	}
	if !res.Claimed {
		t.Fatalf("ClaimNext claimed nothing, want one of %s/%s", origin.ID, followUp.ID)
	}
}

// TestClaimNextIgnoresDuplicateOf pins WL-REQ-87: duplicateOf is provenance,
// not scheduling. Marking a task a duplicate neither blocks nor closes it —
// closing it is a separate, deliberate act.
func TestClaimNextIgnoresDuplicateOf(t *testing.T) {
	t.Parallel()
	s := openClaimNextStore(t)
	ctx := t.Context()
	canonical := createTask(t, s, claimNextTestNow, defaultTaskInput())
	dupe := createTask(t, s, claimNextTestNow, defaultTaskInput())

	if _, _, err := s.RecordEvent(ctx, "cli", nextExt(t), "task.edge_added", nil,
		func(tx *sql.Tx, eventID int64) error {
			return AddEdge(tx, claimNextTestNow, dupe.ID, canonical.ID, "duplicateOf", "manual", eventID)
		}); err != nil {
		t.Fatalf("AddEdge duplicateOf: %v", err)
	}

	blocked, err := s.BlockedTaskIDs(ctx)
	if err != nil {
		t.Fatalf("BlockedTaskIDs: %v", err)
	}
	if blocked[dupe.ID] {
		t.Fatal("duplicate reports blocked, want claimable: duplicateOf gates nothing")
	}

	got, err := s.GetTask(ctx, dupe.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if got.State != dupe.State {
		t.Fatalf("duplicate state = %q, want %q unchanged: marking absorbs nothing",
			got.State, dupe.State)
	}
}

// TestClaimNextDryRun pins spec acceptance: --dry-run returns the top
// candidate without leasing it or touching task state.
func TestClaimNextDryRun(t *testing.T) {
	t.Parallel()
	s := openClaimNextStore(t)
	ctx := t.Context()
	_, _, t3, _, _ := workedExampleFixture(t, s)

	res, err := s.ClaimNext(ctx, ClaimNextOpts{DryRun: true})
	if err != nil {
		t.Fatalf("ClaimNext dry-run: %v", err)
	}
	if res.Claimed || res.Task == nil || res.Task.ID != t3.ID || res.Lease != nil {
		t.Fatalf("ClaimNext dry-run: got %+v, want Claimed:false Task:%s Lease:nil", res, t3.ID)
	}
	mustState(t, s, t3.ID, "ready")
	if _, err := s.ActiveLease(ctx, t3.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ActiveLease after dry-run: want ErrNotFound, got %v", err)
	}
	var total int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM leases`).Scan(&total); err != nil {
		t.Fatalf("count leases: %v", err)
	}
	if total != 0 {
		t.Fatalf("leases table after dry-run: got %d rows, want 0", total)
	}
}

// --- plan-to-plan ordering (WL-REQ-172) ---------------------------------------

// planTaskBody renders a mintable one-task plan body carrying extra
// frontmatter lines, so a test can state the ordering edge and nothing else.
func planTaskBody(frontmatter, title string) string {
	return "---\nstatus: draft\n" + frontmatter + "---\n\n# " + title + `

## Tasks

### Task 1 — Only task

` + "```yaml" + `
kind: chore
` + "```" + `

Do it.
`
}

// mintReadyPlan creates a plan from body, accepts it, and returns the minted
// ids in definition order. Minted tasks start ready (WL-REQ-172), so there is
// no promotion step.
func mintReadyPlan(t *testing.T, s *Store, slug, body string) []string {
	t.Helper()
	doc := mustCreateDoc(t, s, DocInput{
		Project: "p1", Kind: "plan", Slug: slug, Body: body, CreatedBy: "stig",
	})
	_, minted, err := acceptDoc(t, s, doc.ID, "stig")
	if err != nil {
		t.Fatalf("AcceptDoc %s: %v", slug, err)
	}
	ids := make([]string, 0, len(minted))
	for _, task := range minted {
		ids = append(ids, task.ID)
	}
	return ids
}

// inReadySet reports whether the project's ready set offers taskID.
func inReadySet(t *testing.T, s *Store, taskID string) bool {
	t.Helper()
	ready, err := s.readyCandidates(t.Context(), "p1", "")
	if err != nil {
		t.Fatalf("readyCandidates: %v", err)
	}
	for _, r := range ready {
		if r.ID == taskID {
			return true
		}
	}
	return false
}

// TestPlanBlockedReadySetReleasesWhenBlockerCloses: a plan-to-plan blocks edge
// holds the blocked plan's whole task set out of the ready set and out of
// Claim while any task of the blocking plan is open, and releases it when they
// all close — no edge removal and no event, because the predicate is live
// (WL-REQ-172).
func TestPlanBlockedReadySetReleasesWhenBlockerCloses(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)

	blockers := mintReadyPlan(t, s, "plan-a", planTaskBody("", "Plan A"))
	blocked := mintReadyPlan(t, s, "plan-b", planTaskBody("blockedBy: plan-a\n", "Plan B"))

	if !isBlocked(t, s, blocked[0]) {
		t.Fatalf("IsBlocked(%s): want true while plan A's set is open", blocked[0])
	}
	if inReadySet(t, s, blocked[0]) {
		t.Fatalf("readyCandidates offered %s, which plan A still blocks", blocked[0])
	}
	if _, err := s.Claim(t.Context(), blocked[0], "stig", "host:/wt", 0); !errors.Is(err, ErrBlocked) {
		t.Fatalf("Claim(%s) = %v, want ErrBlocked", blocked[0], err)
	}
	if ids, err := s.BlockedTaskIDs(t.Context()); err != nil {
		t.Fatalf("BlockedTaskIDs: %v", err)
	} else if !ids[blocked[0]] {
		t.Fatalf("BlockedTaskIDs omitted %s, which the claim path refuses", blocked[0])
	}

	// The blocking plan's own set is unaffected: nothing blocks plan A.
	if !inReadySet(t, s, blockers[0]) {
		t.Fatalf("readyCandidates omitted %s, the blocking plan's own task", blockers[0])
	}

	walkTo(t, s, blockers[0], "merged")

	if isBlocked(t, s, blocked[0]) {
		t.Fatalf("IsBlocked(%s): want false once plan A's set closed", blocked[0])
	}
	if !inReadySet(t, s, blocked[0]) {
		t.Fatalf("readyCandidates omitted %s after plan A's set closed", blocked[0])
	}
	if _, err := s.Claim(t.Context(), blocked[0], "stig", "host:/wt", 0); err != nil {
		t.Fatalf("Claim(%s) after release: %v", blocked[0], err)
	}
}

// TestPlanBlockedByDraftPlan: an unminted blocking set blocks. Read literally,
// the empty set would be unblocked, but --needs-execution
// calls an unminted set unfinished, so the edge holds until the blocking plan
// is accepted and its tasks close.
func TestPlanBlockedByDraftPlan(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)

	// Plan C is created and left draft, so it has an edge and no tasks.
	blocker := mustCreateDoc(t, s, DocInput{
		Project: "p1", Kind: "plan", Slug: "plan-c",
		Body: planTaskBody("", "Plan C"), CreatedBy: "stig",
	})
	blocked := mintReadyPlan(t, s, "plan-d", planTaskBody("blockedBy: plan-c\n", "Plan D"))

	if !isBlocked(t, s, blocked[0]) {
		t.Fatalf("IsBlocked(%s): want true while the blocking plan is draft", blocked[0])
	}
	if inReadySet(t, s, blocked[0]) {
		t.Fatalf("readyCandidates offered %s, which a draft plan blocks", blocked[0])
	}

	if _, _, err := acceptDoc(t, s, blocker.ID, "stig"); err != nil {
		t.Fatalf("AcceptDoc plan C: %v", err)
	}
	// Accepted now, but its minted task is open, so the edge still blocks.
	if !isBlocked(t, s, blocked[0]) {
		t.Fatalf("IsBlocked(%s): want true while plan C's minted set is open", blocked[0])
	}
}

// TestPlanBlockedIgnoresTasksWithoutPlan: the gate reads a task's plan_doc, so
// a task no plan authored is never plan-blocked.
func TestPlanBlockedIgnoresTasksWithoutPlan(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)

	mintReadyPlan(t, s, "plan-e", planTaskBody("", "Plan E"))
	blocked := mintReadyPlan(t, s, "plan-f", planTaskBody("blockedBy: plan-e\n", "Plan F"))

	in := defaultTaskInput()
	in.ProjectID = "p1"
	loose := createTask(t, s, taskTestNow, in)

	if isBlocked(t, s, loose.ID) {
		t.Fatalf("IsBlocked(%s): a task with no plan_doc must never be plan-blocked", loose.ID)
	}
	if !inReadySet(t, s, loose.ID) {
		t.Fatalf("readyCandidates omitted %s, a task with no plan_doc", loose.ID)
	}
	if !isBlocked(t, s, blocked[0]) {
		t.Fatalf("IsBlocked(%s): want true, the fixture's plan-blocked task", blocked[0])
	}
}

// WL-354: fan-out counts only open dependents (WL-SPEC-82's closed-task
// rule). A closed intermediate still connects its open dependents to the
// root, but finished work lends no weight.
func TestBlockingFanOutCountsOnlyOpenTasks(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	ctx := t.Context()

	a := createTask(t, s, taskTestNow, defaultTaskInput())
	b := createTask(t, s, taskTestNow, defaultTaskInput())
	c := createTask(t, s, taskTestNow, defaultTaskInput())
	for _, e := range [][2]string{{a.ID, b.ID}, {b.ID, c.ID}} {
		if err := addEdge(t, s, e[1], e[0], "buildDependsOn"); err != nil {
			t.Fatalf("AddEdge: %v", err)
		}
	}

	fan, err := s.BlockingFanOut(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if fan[a.ID] != 2 || fan[b.ID] != 1 {
		t.Fatalf("open chain: fan = a:%d b:%d, want 2/1", fan[a.ID], fan[b.ID])
	}

	// Close the middle task: a's count drops to the one open dependent it
	// still transitively unblocks, reached through the closed intermediate.
	walkTo(t, s, b.ID, "merged")
	fan, err = s.BlockingFanOut(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if fan[a.ID] != 1 || fan[b.ID] != 1 {
		t.Fatalf("b closed: fan = a:%d b:%d, want 1/1", fan[a.ID], fan[b.ID])
	}

	// Close the tail too: the whole downstream is finished work, so both
	// roots vanish from the map — the exact live case WL-354 reports.
	walkTo(t, s, c.ID, "merged")
	fan, err = s.BlockingFanOut(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := fan[a.ID]; ok {
		t.Fatalf("fully closed downstream: a still has fan-out %d", fan[a.ID])
	}
	if _, ok := fan[b.ID]; ok {
		t.Fatalf("fully closed downstream: b still has fan-out %d", fan[b.ID])
	}
}

// TestRankTasksRallyArm pins the rally arm's position in the sort key: it
// comes first, ahead of criticalRank, and unlike criticalRank it survives
// --strict-focus. Below it the rest of the key is unchanged, which the two
// non-members' relative order shows.
func TestRankTasksRallyArm(t *testing.T) {
	t.Parallel()
	focus := []string{"security"}
	in := []rankInput{
		{Task: rankTask("HDB-1", "critical", "security", rankTestNow), Focus: focus},
		{Task: rankTask("HDB-2", "low", "", rankTestNow), Focus: focus, InRally: true},
		{Task: rankTask("HDB-3", "high", "security", rankTestNow), Focus: focus},
	}
	for _, strict := range []bool{false, true} {
		got := rankIDs(rankTasks(in, strict))
		want := []string{"HDB-2", "HDB-1", "HDB-3"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("rankTasks(strict=%v) = %v, want %v", strict, got, want)
		}
	}
}
