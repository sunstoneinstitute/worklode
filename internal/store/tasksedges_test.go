package store

import (
	"database/sql"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/ns"
)

func TestChildOfCycleRejected(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)

	// t1, t2, and t3 each stand in as a childOf parent below; since WL-REQ-120
	// any ordinary task may be one.
	t1 := createTask(t, s, taskTestNow, containerInput())
	t2 := createTask(t, s, taskTestNow, containerInput())
	t3 := createTask(t, s, taskTestNow, containerInput())

	if err := addEdge(t, s, t1.ID, t2.ID, "childOf"); err != nil {
		t.Fatalf("AddEdge %s childOf %s: %v", t1.ID, t2.ID, err)
	}
	err := addEdge(t, s, t2.ID, t1.ID, "childOf")
	if !errors.Is(err, ErrCycle) {
		t.Fatalf("direct cycle: want ErrCycle, got %v", err)
	}

	// Transitive cycle: t2 childOf t3 makes the chain t1 -> t2 -> t3;
	// t3 childOf t1 would close the loop.
	if err := addEdge(t, s, t2.ID, t3.ID, "childOf"); err != nil {
		t.Fatalf("AddEdge %s childOf %s: %v", t2.ID, t3.ID, err)
	}
	err = addEdge(t, s, t3.ID, t1.ID, "childOf")
	if !errors.Is(err, ErrCycle) {
		t.Fatalf("transitive cycle: want ErrCycle, got %v", err)
	}
}

func TestAddEdgeDuplicateRejected(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)

	t1 := createTask(t, s, taskTestNow, defaultTaskInput())
	t2 := createTask(t, s, taskTestNow, defaultTaskInput())

	if err := addEdge(t, s, t2.ID, t1.ID, "buildDependsOn"); err != nil {
		t.Fatalf("AddEdge: %v", err)
	}
	if err := addEdge(t, s, t2.ID, t1.ID, "buildDependsOn"); !errors.Is(err, ErrEdgeExists) {
		t.Fatalf("duplicate edge: want ErrEdgeExists, got %v", err)
	}
}

func TestAddEdgeSelfRejected(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)

	task := createTask(t, s, taskTestNow, defaultTaskInput())
	for _, typ := range []string{"childOf", "specDependsOn", "buildDependsOn"} {
		if err := addEdge(t, s, task.ID, task.ID, typ); !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("self-edge %s: want ErrInvalidInput, got %v", typ, err)
		}
	}
}

func TestAddEdgeUnknownTask(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)

	task := createTask(t, s, taskTestNow, defaultTaskInput())
	if err := addEdge(t, s, "HDB-999", task.ID, "buildDependsOn"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("AddEdge to unknown task: want ErrNotFound, got %v", err)
	}
	if err := addEdge(t, s, task.ID, "HDB-999", "buildDependsOn"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("AddEdge from unknown task: want ErrNotFound, got %v", err)
	}
}

func TestRemoveEdgeAndListEdges(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	ctx := t.Context()

	t1 := createTask(t, s, taskTestNow, defaultTaskInput())
	t2 := createTask(t, s, taskTestNow, defaultTaskInput())

	if err := addEdge(t, s, t1.ID, t2.ID, "buildDependsOn"); err != nil {
		t.Fatalf("AddEdge: %v", err)
	}

	out, in, err := s.ListEdges(ctx, t1.ID)
	if err != nil {
		t.Fatalf("ListEdges %s: %v", t1.ID, err)
	}
	wantOut := []Edge{{FromTask: t1.ID, ToTask: t2.ID, Type: "buildDependsOn", Source: "manual"}}
	if !reflect.DeepEqual(out, wantOut) || len(in) != 0 {
		t.Fatalf("ListEdges %s: out=%v in=%v, want out=%v in=[]", t1.ID, out, in, wantOut)
	}
	out, in, err = s.ListEdges(ctx, t2.ID)
	if err != nil {
		t.Fatalf("ListEdges %s: %v", t2.ID, err)
	}
	if len(out) != 0 || !reflect.DeepEqual(in, wantOut) {
		t.Fatalf("ListEdges %s: out=%v in=%v, want out=[] in=%v", t2.ID, out, in, wantOut)
	}

	if err := removeEdge(t, s, t1.ID, t2.ID, "buildDependsOn"); err != nil {
		t.Fatalf("RemoveEdge: %v", err)
	}
	out, in, err = s.ListEdges(ctx, t1.ID)
	if err != nil {
		t.Fatalf("ListEdges after remove: %v", err)
	}
	if len(out) != 0 || len(in) != 0 {
		t.Fatalf("ListEdges after remove: out=%v in=%v, want both empty", out, in)
	}

	if err := removeEdge(t, s, t1.ID, t2.ID, "buildDependsOn"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("RemoveEdge absent: want ErrNotFound, got %v", err)
	}
}

func TestListEdgesForTasks(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	ctx := t.Context()

	t1 := createTask(t, s, taskTestNow, defaultTaskInput())
	t2 := createTask(t, s, taskTestNow, defaultTaskInput())
	t3 := createTask(t, s, taskTestNow, defaultTaskInput())
	t4 := createTask(t, s, taskTestNow, defaultTaskInput())
	t5 := createTask(t, s, taskTestNow, defaultTaskInput())
	tNoEdges := createTask(t, s, taskTestNow, defaultTaskInput())

	if err := addEdge(t, s, t1.ID, t2.ID, "buildDependsOn"); err != nil {
		t.Fatalf("AddEdge t1->t2 dependsOn: %v", err)
	}
	if err := addEdge(t, s, t3.ID, t1.ID, "childOf"); err != nil {
		t.Fatalf("AddEdge t3->t1 childOf: %v", err)
	}
	if err := addEdge(t, s, t4.ID, t5.ID, "buildDependsOn"); err != nil {
		t.Fatalf("AddEdge t4->t5 dependsOn: %v", err)
	}

	// t5 is deliberately left out of the requested set.
	m, err := s.ListEdgesForTasks(ctx, []string{t1.ID, t2.ID, t3.ID, t4.ID})
	if err != nil {
		t.Fatalf("ListEdgesForTasks: %v", err)
	}

	want1 := TaskEdges{
		Out: []Edge{{FromTask: t1.ID, ToTask: t2.ID, Type: "buildDependsOn", Source: "manual"}},
		In:  []Edge{{FromTask: t3.ID, ToTask: t1.ID, Type: "childOf", Source: "manual"}},
	}
	if got := m[t1.ID]; !reflect.DeepEqual(got, want1) {
		t.Fatalf("m[t1] = %+v, want %+v", got, want1)
	}

	want2 := TaskEdges{
		In: []Edge{{FromTask: t1.ID, ToTask: t2.ID, Type: "buildDependsOn", Source: "manual"}},
	}
	if got := m[t2.ID]; !reflect.DeepEqual(got, want2) {
		t.Fatalf("m[t2] = %+v, want %+v", got, want2)
	}

	want4 := TaskEdges{
		Out: []Edge{{FromTask: t4.ID, ToTask: t5.ID, Type: "buildDependsOn", Source: "manual"}},
	}
	if got := m[t4.ID]; !reflect.DeepEqual(got, want4) {
		t.Fatalf("m[t4] = %+v, want %+v", got, want4)
	}

	if _, ok := m[t5.ID]; ok {
		t.Fatalf("m[t5] present, want absent (t5 outside requested set)")
	}
	if _, ok := m[tNoEdges.ID]; ok {
		t.Fatalf("m[tNoEdges] present, want absent (no edges at all)")
	}

	wantOut, wantIn, err := s.ListEdges(ctx, t1.ID)
	if err != nil {
		t.Fatalf("ListEdges %s: %v", t1.ID, err)
	}
	single, err := s.ListEdgesForTasks(ctx, []string{t1.ID})
	if err != nil {
		t.Fatalf("ListEdgesForTasks single: %v", err)
	}
	got := single[t1.ID]
	if !reflect.DeepEqual(got.Out, wantOut) || !reflect.DeepEqual(got.In, wantIn) {
		t.Fatalf("ListEdgesForTasks disagrees with ListEdges for %s: got out=%v in=%v, want out=%v in=%v",
			t1.ID, got.Out, got.In, wantOut, wantIn)
	}
}

func TestListEdgesForTasksEmpty(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	ctx := t.Context()

	m, err := s.ListEdgesForTasks(ctx, nil)
	if err != nil {
		t.Fatalf("ListEdgesForTasks(nil): %v", err)
	}
	if m == nil {
		t.Fatalf("ListEdgesForTasks(nil): got nil map, want empty non-nil map")
	}
	if len(m) != 0 {
		t.Fatalf("ListEdgesForTasks(nil): len(m) = %d, want 0", len(m))
	}
}

// TestAddEdgeBlocksCycleRejected: a dependency loop deadlocks every task on it,
// so the write that closes one is refused, direct or transitive.
func TestAddEdgeBlocksCycleRejected(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)

	t1 := createTask(t, s, taskTestNow, defaultTaskInput())
	t2 := createTask(t, s, taskTestNow, defaultTaskInput())
	t3 := createTask(t, s, taskTestNow, defaultTaskInput())

	if err := addEdge(t, s, t2.ID, t1.ID, "buildDependsOn"); err != nil {
		t.Fatalf("AddEdge %s dependsOn %s: %v", t2.ID, t1.ID, err)
	}
	if err := addEdge(t, s, t1.ID, t2.ID, "buildDependsOn"); !errors.Is(err, ErrCycle) {
		t.Fatalf("direct cycle: want ErrCycle, got %v", err)
	}
	if err := addEdge(t, s, t3.ID, t2.ID, "buildDependsOn"); err != nil {
		t.Fatalf("AddEdge %s dependsOn %s: %v", t3.ID, t2.ID, err)
	}
	if err := addEdge(t, s, t1.ID, t3.ID, "buildDependsOn"); !errors.Is(err, ErrCycle) {
		t.Fatalf("transitive cycle: want ErrCycle, got %v", err)
	}
}

// TestAddEdgeRefusesBlocks: blocks is the inverse of dependsOn and is never
// stored (WL-REQ-1655).
func TestAddEdgeRefusesBlocks(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)

	t1 := createTask(t, s, taskTestNow, defaultTaskInput())
	t2 := createTask(t, s, taskTestNow, defaultTaskInput())
	if err := addEdge(t, s, t1.ID, t2.ID, "blocks"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("AddEdge blocks: want ErrInvalidInput, got %v", err)
	}
}

// TestTaskEdgesCheckRefusesBlocks: the CHECK constraint refuses a blocks row
// written past AddEdge.
func TestTaskEdgesCheckRefusesBlocks(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)

	t1 := createTask(t, s, taskTestNow, defaultTaskInput())
	t2 := createTask(t, s, taskTestNow, defaultTaskInput())
	_, err := s.db.Exec(
		`INSERT INTO task_edges (from_task, to_task, type, created_at) VALUES ($1, $2, 'blocks', now())`,
		t1.ID, t2.ID)
	if !isCheckViolationOn(err, "task_edges_type_check") {
		t.Fatalf("raw blocks insert: want task_edges_type_check violation, got %v", err)
	}
}

// TestTaskEdgesDependencyKindsAndSource: the CHECK constraints admit both
// dependency kinds (WL-REQ-1901) with every source, and no other source.
func TestTaskEdgesDependencyKindsAndSource(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	from := createTask(t, s, taskTestNow, defaultTaskInput())

	const insert = `INSERT INTO task_edges (from_task, to_task, type, source, created_at)
		VALUES ($1, $2, $3, $4, now())`
	for _, source := range []string{"manual", "plan", "derived"} {
		to := createTask(t, s, taskTestNow, defaultTaskInput())
		for _, typ := range []string{"specDependsOn", "buildDependsOn"} {
			if _, err := s.db.Exec(insert, from.ID, to.ID, typ, source); err != nil {
				t.Fatalf("insert %s source %s: %v", typ, source, err)
			}
		}
	}

	to := createTask(t, s, taskTestNow, defaultTaskInput())
	_, err := s.db.Exec(insert, from.ID, to.ID, "buildDependsOn", "bogus")
	if !isCheckViolationOn(err, "task_edges_source_check") {
		t.Fatalf("bogus source: want task_edges_source_check violation, got %v", err)
	}
}

// TestDependsOnMigrationRoundTrip: the migration rewrites "A blocks B" as
// "B dependsOn A", and its down migration restores the blocks row.
func TestDependsOnMigrationRoundTrip(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	db := s.DBForTests()
	a := createTask(t, s, taskTestNow, defaultTaskInput())
	b := createTask(t, s, taskTestNow, defaultTaskInput())

	edge := func(from, to, typ string) bool {
		t.Helper()
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM task_edges WHERE from_task = $1 AND to_task = $2 AND type = $3`,
			from, to, typ).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}

	migrateTo(t, s, 119)
	insertEdgeRaw(t, s, a.ID, b.ID, "blocks")
	migrateTo(t, s, 120)
	if !edge(b.ID, a.ID, "dependsOn") || edge(a.ID, b.ID, "blocks") {
		t.Fatalf("after up: want only %s dependsOn %s", b.ID, a.ID)
	}
	migrateTo(t, s, 119)
	if !edge(a.ID, b.ID, "blocks") || edge(b.ID, a.ID, "dependsOn") {
		t.Fatalf("after down: want only %s blocks %s", a.ID, b.ID)
	}
	migrateTo(t, s, 0)
}

// TestAddEdgeKindsAndSources: both dependency kinds store their type and
// source, ListEdges and ListEdgesForTasks read them back, and the logged
// change names the source on add and on remove (WL-REQ-1901).
func TestAddEdgeKindsAndSources(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	for _, typ := range []string{"specDependsOn", "buildDependsOn"} {
		for _, source := range []string{"manual", "plan", "derived"} {
			from := createTask(t, s, taskTestNow, defaultTaskInput())
			to := createTask(t, s, taskTestNow, defaultTaskInput())
			if err := addEdgeFrom(t, s, from.ID, to.ID, typ, source); err != nil {
				t.Fatalf("AddEdge %s source %s: %v", typ, source, err)
			}
			want := []Edge{{FromTask: from.ID, ToTask: to.ID, Type: typ, Source: source}}
			out, _, err := s.ListEdges(t.Context(), from.ID)
			if err != nil || !slices.Equal(out, want) {
				t.Errorf("ListEdges = %+v, %v, want %+v", out, err, want)
			}
			bulk, err := s.ListEdgesForTasks(t.Context(), []string{to.ID})
			if err != nil || !slices.Equal(bulk[to.ID].In, want) {
				t.Errorf("ListEdgesForTasks in = %+v, %v, want %+v", bulk[to.ID].In, err, want)
			}
			if err := removeEdge(t, s, from.ID, to.ID, typ); err != nil {
				t.Fatalf("RemoveEdge %s: %v", typ, err)
			}
			for _, op := range []string{"add", "remove"} {
				var n int
				if err := s.db.QueryRow(`SELECT count(*) FROM state_log WHERE entity_kind = 'task' AND entity_id IN ($1, $2)
					 AND change->>'field' = 'edge' AND change->>'op' = $3 AND change->>'type' = $4 AND change->>'source' = $5`,
					from.ID, to.ID, op, typ, source).Scan(&n); err != nil {
					t.Fatal(err)
				}
				if n != 2 {
					t.Errorf("%s %s source %s: %d logged changes, want one per endpoint", op, typ, source, n)
				}
			}
		}
	}
}

// TestAddEdgeRefusesDependsOnAndUnknownSource: dependsOn is the family, never
// a stored edge, and the refusal names the two kinds (WL-REQ-1901).
func TestAddEdgeRefusesDependsOnAndUnknownSource(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	a := createTask(t, s, taskTestNow, defaultTaskInput())
	b := createTask(t, s, taskTestNow, defaultTaskInput())

	err := addEdge(t, s, a.ID, b.ID, "dependsOn")
	if !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), "specDependsOn") || !strings.Contains(err.Error(), "buildDependsOn") {
		t.Errorf("AddEdge dependsOn: want ErrInvalidInput naming both kinds, got %v", err)
	}
	for _, source := range []string{"", "bogus"} {
		if err := addEdgeFrom(t, s, a.ID, b.ID, "buildDependsOn", source); !errors.Is(err, ErrInvalidInput) {
			t.Errorf("AddEdge source %q: want ErrInvalidInput, got %v", source, err)
		}
	}
}

// TestAddEdgeCycleAcrossKinds: a loop of mixed kinds is still a deadlock, and
// a legacy dependsOn row counts towards it.
func TestAddEdgeCycleAcrossKinds(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	a := createTask(t, s, taskTestNow, defaultTaskInput())
	b := createTask(t, s, taskTestNow, defaultTaskInput())
	c := createTask(t, s, taskTestNow, defaultTaskInput())

	if err := addEdge(t, s, a.ID, b.ID, "specDependsOn"); err != nil {
		t.Fatal(err)
	}
	if err := addEdge(t, s, b.ID, a.ID, "buildDependsOn"); !errors.Is(err, ErrCycle) {
		t.Errorf("cross-kind cycle: want ErrCycle, got %v", err)
	}
	insertEdgeRaw(t, s, b.ID, c.ID, "dependsOn")
	if err := addEdge(t, s, c.ID, a.ID, "specDependsOn"); !errors.Is(err, ErrCycle) {
		t.Errorf("cycle through a dependsOn row: want ErrCycle, got %v", err)
	}
}

// TestRemoveEdgeIsExactType: removal takes the named row only, and a legacy
// dependsOn row can still be removed (WL-REQ-1907).
func TestRemoveEdgeIsExactType(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	a := createTask(t, s, taskTestNow, defaultTaskInput())
	b := createTask(t, s, taskTestNow, defaultTaskInput())
	insertEdgeRaw(t, s, a.ID, b.ID, "dependsOn")
	if err := addEdge(t, s, a.ID, b.ID, "buildDependsOn"); err != nil {
		t.Fatal(err)
	}
	if err := removeEdge(t, s, a.ID, b.ID, "dependsOn"); err != nil {
		t.Fatalf("RemoveEdge dependsOn: %v", err)
	}
	if err := removeEdge(t, s, a.ID, b.ID, "dependsOn"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second RemoveEdge dependsOn: want ErrNotFound, got %v", err)
	}
	out, _, err := s.ListEdges(t.Context(), a.ID)
	if err != nil || len(out) != 1 || out[0].Type != "buildDependsOn" {
		t.Errorf("edges left = %+v, %v, want the buildDependsOn row", out, err)
	}
}

// TestReadersMatchEveryDependencyType: every reader of the dependency
// relation treats the two kinds and a legacy dependsOn row alike.
func TestReadersMatchEveryDependencyType(t *testing.T) {
	t.Parallel()
	for _, typ := range ns.DependencyEdges {
		t.Run(typ, func(t *testing.T) {
			t.Parallel()
			s := openTaskStore(t)
			ctx := t.Context()
			blocked := createTask(t, s, taskTestNow, defaultTaskInput())
			blocker := createTask(t, s, taskTestNow, defaultTaskInput())
			insertEdgeRaw(t, s, blocked.ID, blocker.ID, typ)

			if ok, err := s.IsTaskBlocked(ctx, blocked.ID); err != nil || !ok {
				t.Errorf("IsTaskBlocked = %v, %v", ok, err)
			}
			if ids, err := s.BlockedTaskIDs(ctx); err != nil || !ids[blocked.ID] {
				t.Errorf("BlockedTaskIDs = %v, %v", ids, err)
			}
			if got, err := s.openBlockers(ctx, blocked.ID); err != nil || len(got) != 1 || got[0].ID != blocker.ID {
				t.Errorf("openBlockers = %v, %v", got, err)
			}
			if tree, err := s.BlockerTree(ctx, blocked.ID); err != nil || len(tree.Blockers) != 1 {
				t.Errorf("BlockerTree = %+v, %v", tree, err)
			}
			if forest, err := s.BlockerForest(ctx, "horndb"); err != nil || len(forest) != 1 {
				t.Errorf("BlockerForest = %+v, %v", forest, err)
			}
			if fan, err := s.BlockingFanOut(ctx); err != nil || fan[blocker.ID] != 1 {
				t.Errorf("BlockingFanOut = %v, %v", fan, err)
			}
			want := []Edge{{FromTask: blocked.ID, ToTask: blocker.ID, Type: typ, Source: "manual"}}
			if edges, err := s.AllDependsOnEdges(ctx); err != nil || !slices.Equal(edges, want) {
				t.Errorf("AllDependsOnEdges = %+v, %v, want %+v", edges, err, want)
			}
			n := 0
			if err := s.eachOpenBlocker(ctx, "", nil, false, func(string, TaskRef) { n++ }); err != nil || n != 1 {
				t.Errorf("eachOpenBlocker called %d times, %v", n, err)
			}
			ready, err := s.readyCandidates(ctx, "horndb", "")
			if err != nil || len(ready) != 1 || ready[0].ID != blocker.ID {
				t.Errorf("readyCandidates = %v, %v, want only %s", ready, err, blocker.ID)
			}
		})
	}
}

// TestRallyMembershipCountsAPairOnce: a member joined to the rally by two
// dependency rows is one member, and adding it again adds nothing.
func TestRallyMembershipCountsAPairOnce(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	ctx := t.Context()
	rally := createTask(t, s, taskTestNow, rallyInput())
	member := createTask(t, s, taskTestNow, defaultTaskInput())
	insertEdgeRaw(t, s, rally.ID, member.ID, "dependsOn")
	if err := rallyTx(t, s, func(tx *sql.Tx, eventID int64) error {
		added, err := AddRallyMembers(tx, taskTestNow, rally.ID, []string{member.ID}, eventID)
		if added != 0 {
			t.Errorf("AddRallyMembers added %d, want 0 for a legacy member", added)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := addEdge(t, s, rally.ID, member.ID, "buildDependsOn"); err != nil {
		t.Fatal(err)
	}
	if n, err := s.RallyMemberCount(ctx, rally.ID); err != nil || n != 1 {
		t.Errorf("RallyMemberCount = %d, %v, want 1", n, err)
	}
	walkTo(t, s, member.ID, "merged")
	if n, err := s.rallyLandedCount(ctx, rally.ID); err != nil || n != 1 {
		t.Errorf("rallyLandedCount = %d, %v, want 1", n, err)
	}
}
