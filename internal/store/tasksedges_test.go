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
	for _, typ := range []string{"childOf", "specDependsOn", "buildDependsOn", "deployDependsOn"} {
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
		for _, typ := range []string{"specDependsOn", "buildDependsOn", "deployDependsOn"} {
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

// TestAddEdgeKindsAndSources: every dependency kind stores its type and
// source, ListEdges and ListEdgesForTasks read them back, and the logged
// change names the source on add and on remove (WL-REQ-1901).
func TestAddEdgeKindsAndSources(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	for _, typ := range []string{"specDependsOn", "buildDependsOn", "deployDependsOn"} {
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

// TestReadersMatchEveryBlockingType: every reader of the dependency relation
// treats the two blocking kinds and a legacy dependsOn row alike.
func TestReadersMatchEveryBlockingType(t *testing.T) {
	t.Parallel()
	for _, typ := range ns.BlockingEdges {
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

// TestAddEdgeCycleAcrossThreeKinds: deployDependsOn closes a loop with one
// other kind and with both (WL-REQ-1901).
func TestAddEdgeCycleAcrossThreeKinds(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	a := createTask(t, s, taskTestNow, defaultTaskInput())
	b := createTask(t, s, taskTestNow, defaultTaskInput())
	c := createTask(t, s, taskTestNow, defaultTaskInput())

	if err := addEdge(t, s, a.ID, b.ID, "deployDependsOn"); err != nil {
		t.Fatal(err)
	}
	for _, typ := range []string{"specDependsOn", "buildDependsOn", "deployDependsOn"} {
		if err := addEdge(t, s, b.ID, a.ID, typ); !errors.Is(err, ErrCycle) {
			t.Errorf("deploy then %s: want ErrCycle, got %v", typ, err)
		}
	}
	if err := addEdge(t, s, b.ID, c.ID, "specDependsOn"); err != nil {
		t.Fatal(err)
	}
	if err := addEdge(t, s, c.ID, a.ID, "buildDependsOn"); !errors.Is(err, ErrCycle) {
		t.Errorf("three-kind cycle: want ErrCycle, got %v", err)
	}
}

// TestDeployEdgeNeverBlocks: an unsatisfied deployDependsOn edge leaves the
// dependent in the ready set and claimable. The brief names it apart from the
// blockers, and the blocker tree with its kind. It still counts towards blocking_fan_out and the critical path (WL-REQ-1901).
func TestDeployEdgeNeverBlocks(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	ctx := t.Context()
	dep := createTask(t, s, taskTestNow, defaultTaskInput())
	pre := createTask(t, s, taskTestNow, defaultTaskInput())
	if err := addEdge(t, s, dep.ID, pre.ID, "deployDependsOn"); err != nil {
		t.Fatal(err)
	}

	if ok, err := s.IsTaskBlocked(ctx, dep.ID); err != nil || ok {
		t.Errorf("IsTaskBlocked = %v, %v", ok, err)
	}
	if ids, err := s.BlockedTaskIDs(ctx); err != nil || len(ids) != 0 {
		t.Errorf("BlockedTaskIDs = %v, %v", ids, err)
	}
	brief, err := s.Brief(ctx, dep.ID, BriefOptions{})
	if err != nil || len(brief.OpenBlockers) != 0 || len(brief.MergeHeldBy) != 1 ||
		brief.MergeHeldBy[0].ID != pre.ID || brief.MergeHeldBy[0].Kind != "deployDependsOn" {
		t.Errorf("Brief = %+v, %v, want only MergeHeldBy to name %s", brief, err, pre.ID)
	}
	if tree, err := s.BlockerTree(ctx, dep.ID); err != nil || len(tree.Blockers) != 1 || tree.Blockers[0].Kind != "deployDependsOn" {
		t.Errorf("BlockerTree = %+v, %v", tree, err)
	}
	if forest, err := s.BlockerForest(ctx, "horndb"); err != nil || len(forest) != 1 || forest[0].Root != dep.ID {
		t.Errorf("BlockerForest = %+v, %v", forest, err)
	}
	if err := s.eachOpenBlocker(ctx, "", nil, false, func(id string, _ TaskRef) { t.Errorf("eachOpenBlocker names %s", id) }); err != nil {
		t.Error(err)
	}
	ready, err := s.readyCandidates(ctx, "horndb", "")
	if err != nil || len(ready) != 2 {
		t.Errorf("readyCandidates = %v, %v, want both tasks", ready, err)
	}
	if fan, err := s.BlockingFanOut(ctx); err != nil || fan[pre.ID] != 1 {
		t.Errorf("BlockingFanOut = %v, %v", fan, err)
	}
	if edges, err := s.AllDependsOnEdges(ctx); err != nil || len(edges) != 1 {
		t.Errorf("AllDependsOnEdges = %v, %v", edges, err)
	}
	if _, err := s.Claim(ctx, dep.ID, "stig", "host:/wt-a", DefaultLeaseTTL); err != nil {
		t.Errorf("Claim: %v, want the task claimable", err)
	}
}

// TestMergeHeldBy: which repo the dependent merges into decides whether a merged
// but undeployed prerequisite still holds it (WL-REQ-1901).
func TestMergeHeldBy(t *testing.T) {
	t.Parallel()
	const app, infra = "acme/app", "acme/infra"
	for _, tc := range []struct {
		name  string
		repos []string // the project's
		state string   // the dependent's, default ready
		prs   []string // the dependent's, "repo state"
		want  bool
	}{
		{name: "sole repo is the prerequisite's", repos: []string{app}, want: false},
		{name: "sole repo is another", repos: []string{infra}, want: true},
		{name: "no repo", want: true},
		{name: "two repos, none chosen", repos: []string{app, infra}, want: true},
		{name: "open pull request in the same repo", repos: []string{app, infra}, state: "in_review", prs: []string{app + " open"}, want: false},
		{name: "open pull request in the other repo", repos: []string{app, infra}, state: "in_review", prs: []string{infra + " open"}, want: true},
		{name: "open pull requests in both", repos: []string{app, infra}, state: "in_review", prs: []string{app + " open", infra + " open"}, want: true},
		{name: "merged in the other repo", repos: []string{infra}, state: "merged", prs: []string{infra + " merged"}, want: false},
		{name: "abandoned", repos: []string{infra}, state: "abandoned", want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := openTaskStore(t)
			for _, r := range tc.repos {
				mapRepo(t, s, "horndb", r, "merged")
			}
			dep := createTask(t, s, taskTestNow, defaultTaskInput())
			pre := createTask(t, s, taskTestNow, defaultTaskInput())
			if err := addEdge(t, s, dep.ID, pre.ID, "deployDependsOn"); err != nil {
				t.Fatal(err)
			}
			// pre is merged in app, whose dev environment is one commit behind.
			if err := s.Tx(t.Context(), func(tx *sql.Tx) error {
				old, err := AppendMainCommit(tx, app, "sha-old", taskTestNow)
				if err != nil {
					return err
				}
				if _, err := AppendMainCommit(tx, app, "sha-b", taskTestNow); err != nil {
					return err
				}
				if err := InsertTaskCommit(tx, TaskCommit{TaskID: pre.ID, Repo: app, SHA: "sha-b", Source: "marker", SeenAt: taskTestNow}); err != nil {
					return err
				}
				for i, p := range tc.prs {
					f := strings.Fields(p)
					if _, _, err := UpsertPR(tx, PullRequest{Repo: f[0], Number: int64(i + 1), State: f[1], HeadRef: dep.ID + "-x", HeadSHA: "sha-head"}, ""); err != nil {
						return err
					}
				}
				return BumpEnvDeployGH(tx, taskTestNow, app, "dev", old)
			}); err != nil {
				t.Fatal(err)
			}
			walkTo(t, s, pre.ID, "merged")
			if tc.state != "" {
				walkTo(t, s, dep.ID, tc.state)
			}
			if held, err := s.mergeHeldBy(t.Context(), dep.ID); err != nil || (len(held) == 1) != tc.want {
				t.Errorf("mergeHeldBy = %+v, %v, want held %v", held, err, tc.want)
			}
		})
	}
}

// TestRallyFollowsDeployEdges: a rally waits for the task holding the merge of
// one of its members, and for what blocks that task (WL-REQ-1901).
func TestRallyFollowsDeployEdges(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	rally := createTask(t, s, taskTestNow, rallyInput())
	member := createTask(t, s, taskTestNow, defaultTaskInput())
	holder := createTask(t, s, taskTestNow, defaultTaskInput())
	blocker := createTask(t, s, taskTestNow, defaultTaskInput())
	for _, e := range [][3]string{
		{rally.ID, member.ID, "buildDependsOn"},
		{member.ID, holder.ID, "deployDependsOn"},
		{holder.ID, blocker.ID, "buildDependsOn"},
	} {
		if err := addEdge(t, s, e[0], e[1], e[2]); err != nil {
			t.Fatal(err)
		}
	}
	check := func(when string, want map[string]bool) {
		t.Helper()
		if got, err := rallyMembers(t.Context(), s.db); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: rallyMembers = %v, %v, want %v", when, got, err, want)
		}
	}
	check("open", map[string]bool{member.ID: true, holder.ID: true, blocker.ID: true})
	walkTo(t, s, holder.ID, "abandoned")
	check("holder abandoned", map[string]bool{member.ID: true})
}

// TestRallyDeployEdgeIsNotMembership: a rally has nothing to merge, so a
// deployDependsOn edge from the rally itself adds no member and does not stop
// the task from being added.
func TestRallyDeployEdgeIsNotMembership(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	in := defaultTaskInput()
	in.Kind = "rally"
	rally := createTask(t, s, taskTestNow, in)
	task := createTask(t, s, taskTestNow, defaultTaskInput())
	if err := addEdge(t, s, rally.ID, task.ID, "deployDependsOn"); err != nil {
		t.Fatal(err)
	}
	if n, err := s.RallyMemberCount(t.Context(), rally.ID); err != nil || n != 0 {
		t.Errorf("RallyMemberCount = %d, %v, want 0", n, err)
	}
	if tree, err := s.BlockerTree(t.Context(), rally.ID); err != nil || len(tree.Blockers) != 0 {
		t.Errorf("BlockerTree = %+v, %v, want no member", tree, err)
	}
	err := s.Tx(t.Context(), func(tx *sql.Tx) error {
		added, err := AddRallyMembers(tx, taskTestNow, rally.ID, []string{task.ID}, txEventID(t, tx))
		if added != 1 {
			t.Errorf("added = %d, want 1", added)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
