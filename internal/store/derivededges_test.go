package store

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

// derivedFixture is a store holding rule A (P1 rule 1) and rule B (P1 rule 3).
type derivedFixture struct {
	t    *testing.T
	s    *Store
	a, b int64
}

func newDerivedFixture(t *testing.T) derivedFixture {
	t.Helper()
	s := openDocStore(t)
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	return derivedFixture{t, s, ruleID(t, s, "P1", 1), ruleID(t, s, "P1", 3)}
}

// task creates a ready task governed by the numbered rules.
func (f derivedFixture) task(title string, rules ...int64) string {
	f.t.Helper()
	task := createTask(f.t, f.s, taskTestNow, TaskInput{ProjectID: "p1", Title: title, Body: "b", Priority: "medium", Kind: "chore", CreatedBy: "stig"})
	for _, r := range rules {
		govern(f.t, f.s, task.ID, r)
	}
	return task.ID
}

func (f derivedFixture) tx(fn func(tx *sql.Tx) error) {
	f.t.Helper()
	if err := f.s.Tx(context.Background(), fn); err != nil {
		f.t.Fatal(err)
	}
}

func (f derivedFixture) link() {
	f.t.Helper()
	f.tx(func(tx *sql.Tx) error { return LinkRules(tx, f.a, f.b, "buildDependsOn", txEventID(f.t, tx)) })
}

func (f derivedFixture) unlink() {
	f.t.Helper()
	f.tx(func(tx *sql.Tx) error { return UnlinkRules(tx, f.a, f.b, "buildDependsOn", txEventID(f.t, tx)) })
}

func (f derivedFixture) recompute() (added, removed int) {
	f.t.Helper()
	f.tx(func(tx *sql.Tx) (err error) {
		added, removed, err = RecomputeDerivedDependencies(tx, taskTestNow, txEventID(f.t, tx))
		return err
	})
	return added, removed
}

// move transitions a task, failing the test when it is refused.
func (f derivedFixture) move(id, from, to string) {
	f.t.Helper()
	if err := transition(f.t, f.s, taskTestNow, id, from, to); err != nil {
		f.t.Fatal(err)
	}
}

// wantEdges asserts the stored buildDependsOn rows, as "from>to source".
func (f derivedFixture) wantEdges(want ...string) {
	f.t.Helper()
	rows, err := f.s.db.QueryContext(context.Background(),
		`SELECT from_task || '>' || to_task || ' ' || source FROM task_edges
		  WHERE type = 'buildDependsOn' ORDER BY from_task, to_task`)
	if err != nil {
		f.t.Fatal(err)
	}
	got, err := collectRows(rows, "edges", func(r rowScanner) (string, error) {
		var e string
		return e, r.Scan(&e)
	})
	if err != nil {
		f.t.Fatal(err)
	}
	if len(got)+len(want) > 0 && !reflect.DeepEqual(got, want) {
		f.t.Fatalf("edges = %q, want %q", got, want)
	}
}

// TestDerivedDependencies walks rule 1 of WL-REQ-1901's derivation: rule A
// buildDependsOn rule B gives a task under A an edge to every open task
// under B, and each write that changes the inputs recomputes.
func TestDerivedDependencies(t *testing.T) {
	f := newDerivedFixture(t)
	T, u1, u2 := f.task("t", 1), f.task("u1", 3), f.task("u2", 3)
	e1, e2 := T+">"+u1+" derived", T+">"+u2+" derived"
	f.wantEdges()

	f.link()
	f.wantEdges(e1, e2)
	f.tx(func(tx *sql.Tx) error {
		blocked, err := IsBlocked(tx, T)
		if err == nil && !blocked {
			t.Error("IsBlocked(T) = false while U1 is open")
		}
		return err
	})
	if added, removed := f.recompute(); added != 0 || removed != 0 {
		t.Errorf("repeat recompute = +%d -%d, want no change", added, removed)
	}

	// Closing does not recompute; the next recompute drops the edge.
	f.move(u1, "ready", "abandoned")
	f.wantEdges(e1, e2)
	if added, removed := f.recompute(); added != 0 || removed != 1 {
		t.Errorf("recompute after closing U1 = +%d -%d, want +0 -1", added, removed)
	}
	f.wantEdges(e2)

	f.move(u1, "abandoned", "ready")
	f.wantEdges(e1, e2)

	f.tx(func(tx *sql.Tx) error { return Ungovern(tx, u2, f.b, txEventID(t, tx)) })
	f.wantEdges(e1)
	govern(t, f.s, u2, 3)
	f.wantEdges(e1, e2)

	f.unlink()
	f.wantEdges()
}

// TestDerivedDependenciesLogged: each derived add and remove logs the change
// AddEdge logs, on both tasks, under the event that caused it.
func TestDerivedDependenciesLogged(t *testing.T) {
	f := newDerivedFixture(t)
	T, u := f.task("t", 1), f.task("u", 3)
	var linked, unlinked int64
	f.tx(func(tx *sql.Tx) error {
		linked = txEventID(t, tx)
		return LinkRules(tx, f.a, f.b, "buildDependsOn", linked)
	})
	f.tx(func(tx *sql.Tx) error {
		unlinked = txEventID(t, tx)
		return UnlinkRules(tx, f.a, f.b, "buildDependsOn", unlinked)
	})
	for _, id := range []string{T, u} {
		for op, event := range map[string]int64{"add": linked, "remove": unlinked} {
			var n int
			if err := f.s.db.QueryRowContext(context.Background(),
				`SELECT count(*) FROM state_log WHERE entity_kind = 'task' AND entity_id = $1 AND event_id = $2
				    AND change = jsonb_build_object('field', 'edge', 'op', $3::text, 'type', 'buildDependsOn',
				                                    'from', $4::text, 'to', $5::text, 'source', 'derived')`,
				id, event, op, T, u).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != 1 {
				t.Errorf("%s: %d %s rows, want 1", id, n, op)
			}
		}
	}
}

// TestDerivedDependenciesKeepManual: a hand-written edge holds the pair's one
// row, and no recompute touches it.
func TestDerivedDependenciesKeepManual(t *testing.T) {
	f := newDerivedFixture(t)
	T, u1, u2 := f.task("t", 1), f.task("u1", 3), f.task("u2", 3)
	f.tx(func(tx *sql.Tx) error {
		return AddEdge(tx, taskTestNow, T, u1, "buildDependsOn", "manual", txEventID(t, tx))
	})
	f.link()
	f.wantEdges(T+">"+u1+" manual", T+">"+u2+" derived")
	f.unlink()
	f.wantEdges(T + ">" + u1 + " manual")
}

// TestDerivedDependenciesMutual: two tasks governed by both rules would wait
// for each other, so neither edge is written (WL-REQ-1901).
func TestDerivedDependenciesMutual(t *testing.T) {
	f := newDerivedFixture(t)
	f.task("t", 1, 3)
	f.task("u", 1, 3)
	f.link()
	f.wantEdges()
}

// TestDerivedDependenciesSkipDeleted: a deleted task neither waits nor blocks.
func TestDerivedDependenciesSkipDeleted(t *testing.T) {
	f := newDerivedFixture(t)
	T, u1, u2 := f.task("t", 1), f.task("u1", 3), f.task("u2", 3)
	gone := f.task("gone", 1)
	if _, err := f.s.db.ExecContext(context.Background(),
		`UPDATE tasks SET deleted_at = now() WHERE id IN ($1, $2)`, u1, gone); err != nil {
		t.Fatal(err)
	}
	f.link()
	f.wantEdges(T + ">" + u2 + " derived")
}

// TestAcceptPlanDerivesDependencies: accepting a plan recomputes once, after
// every minted task has all its governing links and declared edges.
func TestAcceptPlanDerivesDependencies(t *testing.T) {
	f := newDerivedFixture(t)
	u := f.task("u", 3)
	f.link()
	body := "---\nstatus: draft\ncovers: [P1-SPEC-1#sec-1, P1-SPEC-1#sec-2]\n---\n# Plan\n\n## Tasks\n\n" +
		"### Task 1 — First\n\n```yaml\nkind: feature\n```\n\nDo it.\n\n" +
		"### Task 2 — Second\n\n```yaml\nkind: chore\nblockedBy: [1]\n```\n\nDo more.\n"
	plan := mustCreateDoc(t, f.s, DocInput{Project: "p1", Kind: "plan", Slug: "plan", Body: body, CreatedBy: "stig"})
	_, minted, err := acceptDoc(t, f.s, plan.ID, "stig")
	if err != nil {
		t.Fatal(err)
	}
	first, second := minted[0].ID, minted[1].ID
	f.wantEdges(first+">"+u+" derived", second+">"+u+" derived", second+">"+first+" plan")

	var logged int
	if err := f.s.db.QueryRowContext(context.Background(),
		`SELECT count(*) FROM state_log WHERE change->>'source' = 'derived' AND change->>'op' = 'remove'`).Scan(&logged); err != nil {
		t.Fatal(err)
	}
	if logged != 0 {
		t.Errorf("%d derived edges were written and removed again during the accept", logged)
	}
}

// TestDerivedDependenciesConcurrent: two transactions that each write one half
// of a derivation leave the edge behind, because the second recompute waits
// for the first to commit.
func TestDerivedDependenciesConcurrent(t *testing.T) {
	f := newDerivedFixture(t)
	f.link()
	T, u := f.task("t"), f.task("u")
	ctx := context.Background()

	first, err := f.s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback()
	if err := Govern(first, T, f.a, "manual", false, txEventID(t, first)); err != nil {
		t.Fatal(err)
	}
	second, err := f.s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Rollback()
	event := txEventID(t, second)
	done := make(chan error, 1)
	go func() { done <- Govern(second, u, f.b, "manual", false, event) }()
	select {
	case err := <-done:
		t.Fatalf("second recompute did not wait for the first transaction (err = %v)", err)
	case <-time.After(200 * time.Millisecond):
	}
	if err := first.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := second.Commit(); err != nil {
		t.Fatal(err)
	}
	f.wantEdges(fmt.Sprintf("%s>%s derived", T, u))
}

// TestDerivedDependencyMetrics is not parallel: the recompute counts through a
// process-wide pointer.
func TestDerivedDependencyMetrics(t *testing.T) {
	f := newDerivedFixture(t)
	m := newStoreMetrics(prometheus.NewRegistry())
	defer derivedEdgeMetrics.Store(derivedEdgeMetrics.Swap(m))
	f.task("t", 1)
	f.task("u1", 3)
	f.task("u2", 3)
	f.link()
	f.unlink()
	for _, op := range []string{"add", "remove"} {
		if got := testutil.ToFloat64(m.derivedDependencyEdges.WithLabelValues(op)); got != 2 {
			t.Errorf("worklode_derived_dependency_edges_total{op=%q} = %v, want 2", op, got)
		}
	}
	var none *storeMetrics
	none.derivedDependencies(1, 1)
}
