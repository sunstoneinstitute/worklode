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

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/ns"
)

// derivedFixture is a store holding rule A (P1 rule 1) and rule B (P1 rule 3).
// typ is the edge type link, unlink and wantEdges work on.
type derivedFixture struct {
	t    *testing.T
	s    *Store
	a, b int64
	typ  string
}

// eachDerivedType runs fn once per edge type that derives task edges.
func eachDerivedType(t *testing.T, fn func(t *testing.T, f derivedFixture)) {
	t.Helper()
	for _, typ := range []string{"buildDependsOn", "deployDependsOn"} {
		t.Run(typ, func(t *testing.T) {
			f := newDerivedFixture(t)
			f.typ = typ
			fn(t, f)
		})
	}
}

func newDerivedFixture(t *testing.T) derivedFixture {
	t.Helper()
	s := openDocStore(t)
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	return derivedFixture{t, s, ruleID(t, s, "P1", 1), ruleID(t, s, "P1", 3), "buildDependsOn"}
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
	f.tx(func(tx *sql.Tx) error { return LinkRules(tx, f.a, f.b, f.typ, txEventID(f.t, tx)) })
}

func (f derivedFixture) unlink() {
	f.t.Helper()
	f.tx(func(tx *sql.Tx) error { return UnlinkRules(tx, f.a, f.b, f.typ, txEventID(f.t, tx)) })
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

// wantEdges asserts the stored rows of f.typ, as "from>to source".
func (f derivedFixture) wantEdges(want ...string) {
	f.t.Helper()
	rows, err := f.s.db.QueryContext(context.Background(),
		`SELECT from_task || '>' || to_task || ' ' || source FROM task_edges
		  WHERE type = $1 ORDER BY from_task, to_task`, f.typ)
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

// TestDerivedDependencies walks derivation 1 of WL-REQ-1901: rule A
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

// TestDerivedDependenciesKeepStated: a manual or plan edge holds the pair's one
// row, and no recompute touches it.
func TestDerivedDependenciesKeepStated(t *testing.T) {
	eachDerivedType(t, func(t *testing.T, f derivedFixture) {
		T, u1, u2, u3 := f.task("t", 1), f.task("u1", 3), f.task("u2", 3), f.task("u3", 3)
		manual, plan := T+">"+u1+" manual", T+">"+u2+" plan"
		f.edge(T, u1, f.typ)
		f.tx(func(tx *sql.Tx) error { return AddEdge(tx, taskTestNow, T, u2, f.typ, "plan", txEventID(t, tx)) })
		f.link()
		f.wantEdges(manual, plan, T+">"+u3+" derived")
		f.unlink()
		f.wantEdges(manual, plan)
	})
}

// TestDerivedDependenciesMutual: two tasks governed by both rules would wait
// for each other, so neither edge is written (WL-REQ-1901).
func TestDerivedDependenciesMutual(t *testing.T) {
	eachDerivedType(t, func(t *testing.T, f derivedFixture) {
		f.task("t", 1, 3)
		f.task("u", 1, 3)
		f.link()
		f.wantEdges()
	})
}

// edge writes a manual edge from one task to another.
func (f derivedFixture) edge(from, to, typ string) {
	f.t.Helper()
	f.tx(func(tx *sql.Tx) error {
		return AddEdge(tx, taskTestNow, from, to, typ, "manual", txEventID(f.t, tx))
	})
}

// TestDerivedDependenciesManualLoop: a manual edge the other way suppresses
// the derived one and is kept, whichever dependency kind it has (WL-REQ-1901).
func TestDerivedDependenciesManualLoop(t *testing.T) {
	for _, typ := range ns.DependencyEdges {
		t.Run(typ, func(t *testing.T) {
			f := newDerivedFixture(t)
			T, u, free := f.task("t", 1), f.task("u", 3), f.task("free", 3)
			// Written directly: AddEdge refuses the family type, but rows of
			// it are still stored.
			if _, err := f.s.db.ExecContext(context.Background(),
				`INSERT INTO task_edges (from_task, to_task, type, source, created_at)
				 VALUES ($1, $2, $3, 'manual', now())`, u, T, typ); err != nil {
				t.Fatal(err)
			}
			f.link()
			want := []string{T + ">" + free + " derived"}
			if typ == "buildDependsOn" {
				want = append(want, u+">"+T+" manual")
			}
			f.wantEdges(want...)
			var kept int
			if err := f.s.db.QueryRowContext(context.Background(),
				`SELECT count(*) FROM task_edges WHERE from_task = $1 AND to_task = $2 AND type = $3 AND source = 'manual'`,
				u, T, typ).Scan(&kept); err != nil {
				t.Fatal(err)
			}
			if kept != 1 {
				t.Errorf("manual %s edge was removed", typ)
			}
		})
	}
}

// TestDerivedDependenciesDerivedLoop: three tasks that would wait for each
// other in a ring get no edge, and a derived edge off the ring is still
// written (WL-REQ-1901).
func TestDerivedDependenciesDerivedLoop(t *testing.T) {
	f := newDerivedFixture(t)
	for n := 4; n <= 8; n++ {
		if _, err := f.s.AddRule(context.Background(), model.AddRuleInput{Project: "p1", Heading: model.Markdown(fmt.Sprint("Rule ", n)), Body: "B."}, "stig"); err != nil {
			t.Fatal(err)
		}
	}
	// x waits for y by 1 -> 3, y for z by 2 -> 4, z for x by 5 -> 6. The rule
	// edges themselves have no loop.
	f.task("x", 1, 6)
	f.task("y", 3, 2)
	f.task("z", 4, 5)
	off, end := f.task("off", 7), f.task("end", 8)
	for _, r := range [][2]int64{{1, 3}, {2, 4}, {7, 8}, {5, 6}} {
		from, to := ruleID(t, f.s, "P1", r[0]), ruleID(t, f.s, "P1", r[1])
		f.tx(func(tx *sql.Tx) error { return LinkRules(tx, from, to, "buildDependsOn", txEventID(t, tx)) })
	}
	f.wantEdges(off + ">" + end + " derived")
}

// TestDerivedDependenciesMixedLoop: the loop check covers both types together.
// One derived build edge and one derived deploy edge that wait for each other
// are both left out, though the rule edges close no loop (WL-REQ-1901).
func TestDerivedDependenciesMixedLoop(t *testing.T) {
	f := newDerivedFixture(t)
	for n := 4; n <= 5; n++ {
		if _, err := f.s.AddRule(t.Context(), model.AddRuleInput{Project: "p1", Heading: model.Markdown(fmt.Sprint("Rule ", n)), Body: "B."}, "stig"); err != nil {
			t.Fatal(err)
		}
	}
	deploy := f
	deploy.typ, deploy.a, deploy.b = "deployDependsOn", ruleID(t, f.s, "P1", 4), ruleID(t, f.s, "P1", 5)
	x, y := f.task("x", 1, 5), f.task("y", 3, 4)

	f.link()
	f.wantEdges(x + ">" + y + " derived")
	deploy.link()
	f.wantEdges()
	deploy.wantEdges()

	deploy.unlink()
	f.wantEdges(x + ">" + y + " derived")
	f.unlink()
	deploy.link()
	deploy.wantEdges(y + ">" + x + " derived")
}

// TestDerivedDependenciesBothTypes: rules joined by both types give a pair of
// tasks one edge of each, and unlinking one type leaves the other's edge.
func TestDerivedDependenciesBothTypes(t *testing.T) {
	f := newDerivedFixture(t)
	deploy := f
	deploy.typ = "deployDependsOn"
	want := f.task("t", 1) + ">" + f.task("u", 3) + " derived"
	f.link()
	deploy.link()
	f.wantEdges(want)
	deploy.wantEdges(want)
	f.unlink()
	f.wantEdges()
	deploy.wantEdges(want)
}

// TestDerivedDeployDependencies: a merged prerequisite, closed because its
// repo's done_state is merged, still gets the edge until it is deployed where
// the dependent merges to (WL-REQ-1901).
func TestDerivedDeployDependencies(t *testing.T) {
	const app, infra = "acme/app", "acme/infra"
	for _, tc := range []struct {
		name  string
		repos []string // the project's
		pr    string   // the repo of the dependent's open pull request
		want  bool
	}{
		{name: "another repo", repos: []string{app}, want: true},
		{name: "the same repo", repos: []string{infra}, want: false},
		{name: "repo unknown", repos: []string{app, infra}, want: true},
		{name: "open pull request in the same repo", repos: []string{app, infra}, pr: infra, want: false},
		{name: "open pull request in another repo", repos: []string{infra}, pr: app, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDerivedFixture(t)
			for _, repo := range tc.repos {
				if err := f.s.AddRepo(t.Context(), "p1", repo); err != nil {
					t.Fatal(err)
				}
			}
			T, u := f.task("t", 1), f.task("u", 3)
			var landed int64
			f.tx(func(tx *sql.Tx) error {
				old, err := AppendMainCommit(tx, infra, "sha-old", taskTestNow)
				if err != nil {
					return err
				}
				if landed, err = AppendMainCommit(tx, infra, "sha-u", taskTestNow); err != nil {
					return err
				}
				if err := InsertTaskCommit(tx, TaskCommit{TaskID: u, Repo: infra, SHA: "sha-u", Source: "marker", SeenAt: taskTestNow}); err != nil {
					return err
				}
				if tc.pr != "" {
					if _, _, err := UpsertPR(tx, PullRequest{Repo: tc.pr, Number: 1, State: "open", HeadRef: T + "-x", HeadSHA: "sha-t"}, ""); err != nil {
						return err
					}
				}
				return BumpEnvDeployGH(tx, taskTestNow, infra, "dev", old)
			})
			walkTo(t, f.s, u, "merged")
			if closed, err := f.s.ClosedTaskIDs(t.Context(), []string{u}); err != nil || !closed[u] {
				t.Fatalf("ClosedTaskIDs = %v, %v, want %s closed", closed, err, u)
			}

			f.link()
			f.wantEdges() // a closed task satisfies the build edge
			f.typ = "deployDependsOn"
			f.link()
			if !tc.want {
				f.wantEdges()
				return
			}
			f.wantEdges(T + ">" + u + " derived")

			// Deploying does not recompute; the next recompute drops the edge.
			f.tx(func(tx *sql.Tx) error { return BumpEnvDeployGH(tx, taskTestNow, infra, "dev", landed) })
			f.wantEdges(T + ">" + u + " derived")
			if added, removed := f.recompute(); added != 0 || removed != 1 {
				t.Errorf("recompute after the deploy = +%d -%d, want +0 -1", added, removed)
			}
			f.wantEdges()
		})
	}
}

// TestDerivedDependenciesParentChild: neither a parent nor its direct child
// gets a derived edge to the other (WL-REQ-1901).
func TestDerivedDependenciesParentChild(t *testing.T) {
	for _, tc := range []struct {
		name          string
		parent, child int64
	}{{"child to parent", 3, 1}, {"parent to child", 1, 3}} {
		t.Run(tc.name, func(t *testing.T) {
			eachDerivedType(t, func(t *testing.T, f derivedFixture) {
				parent, child := f.task("parent", tc.parent), f.task("child", tc.child)
				f.edge(child, parent, "childOf")
				f.link()
				f.wantEdges()
			})
		})
	}
}

// TestDerivedDependenciesParentLoop: a parent waits for its children, so a
// child cannot wait for a task that waits for the parent. Setting the parent
// afterwards removes the derived edge that was fine until then (WL-REQ-1901).
func TestDerivedDependenciesParentLoop(t *testing.T) {
	for _, parentFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("parentFirst=%v", parentFirst), func(t *testing.T) {
			f := newDerivedFixture(t)
			parent, child, mid := f.task("parent"), f.task("child", 1), f.task("mid", 3)
			f.edge(mid, parent, "buildDependsOn")
			if parentFirst {
				f.edge(child, parent, "childOf")
				f.link()
			} else {
				f.link()
				f.wantEdges(child+">"+mid+" derived", mid+">"+parent+" manual")
				f.edge(child, parent, "childOf")
			}
			f.wantEdges(mid + ">" + parent + " manual")
		})
	}
}

// TestDerivedDependenciesNewDependencyLoop: a dependency added after the
// derived edge can close a loop through a parent, which AddEdge does not
// refuse. The derived edge gives way, also when a rally's members close the
// loop (WL-REQ-1901).
func TestDerivedDependenciesNewDependencyLoop(t *testing.T) {
	for _, tc := range []struct{ typ, source string }{
		{"buildDependsOn", "manual"}, {"specDependsOn", "manual"}, {"deployDependsOn", "manual"},
		{"buildDependsOn", "plan"}, {"deployDependsOn", "plan"},
	} {
		t.Run(tc.typ+" "+tc.source, func(t *testing.T) {
			f := newDerivedFixture(t)
			parent, T, u := f.task("parent"), f.task("t", 1), f.task("u", 3)
			f.edge(T, parent, "childOf")
			f.link()
			f.wantEdges(T + ">" + u + " derived")
			f.tx(func(tx *sql.Tx) error {
				return AddEdge(tx, taskTestNow, u, parent, tc.typ, tc.source, txEventID(t, tx))
			})
			if tc.typ == "buildDependsOn" {
				f.wantEdges(u + ">" + parent + " " + tc.source)
			} else {
				f.wantEdges()
			}
		})
	}
	t.Run("rally members", func(t *testing.T) {
		f := newDerivedFixture(t)
		parent, T, u := f.task("parent"), f.task("t", 1), f.task("u", 3)
		rally := createTask(t, f.s, taskTestNow, TaskInput{ProjectID: "p1", Title: "r", Body: "b", Priority: "medium", Kind: ns.TaskKindRally, CreatedBy: "stig"}).ID
		f.edge(rally, parent, "childOf")
		f.edge(u, parent, "buildDependsOn")
		f.link()
		f.wantEdges(T+">"+u+" derived", u+">"+parent+" manual")
		f.tx(func(tx *sql.Tx) error {
			_, err := AddRallyMembers(tx, taskTestNow, rally, []string{T}, txEventID(t, tx))
			return err
		})
		f.wantEdges(u+">"+parent+" manual", rally+">"+T+" manual")
	})
}

// TestDerivedDependenciesSkipRally: a rally's edges are its members, so none
// is derived at either end (WL-REQ-1901).
func TestDerivedDependenciesSkipRally(t *testing.T) {
	for _, tc := range []struct {
		name        string
		rally, task int64
	}{{"dependent", 1, 3}, {"prerequisite", 3, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			eachDerivedType(t, func(t *testing.T, f derivedFixture) {
				rally := createTask(t, f.s, taskTestNow, TaskInput{ProjectID: "p1", Title: "r", Body: "b", Priority: "medium", Kind: ns.TaskKindRally, CreatedBy: "stig"})
				govern(t, f.s, rally.ID, tc.rally)
				f.task("t", tc.task)
				f.link()
				f.wantEdges()
			})
		})
	}
}

// TestDerivedDependenciesSkipClosedDependent: a closed task has nothing left
// to wait for, and reopening it brings the edge back (WL-REQ-1901).
func TestDerivedDependenciesSkipClosedDependent(t *testing.T) {
	eachDerivedType(t, func(t *testing.T, f derivedFixture) {
		T, u := f.task("t", 1), f.task("u", 3)
		f.move(T, "ready", "abandoned")
		f.link()
		f.wantEdges()
		f.move(T, "abandoned", "ready")
		f.wantEdges(T + ">" + u + " derived")
		f.move(T, "ready", "abandoned")
		f.recompute()
		f.wantEdges()
	})
}

// TestDerivedDependenciesSkipDeleted: a deleted task neither waits nor blocks.
func TestDerivedDependenciesSkipDeleted(t *testing.T) {
	eachDerivedType(t, func(t *testing.T, f derivedFixture) {
		T, u1, u2 := f.task("t", 1), f.task("u1", 3), f.task("u2", 3)
		gone := f.task("gone", 1)
		if _, err := f.s.db.ExecContext(context.Background(),
			`UPDATE tasks SET deleted_at = now() WHERE id IN ($1, $2)`, u1, gone); err != nil {
			t.Fatal(err)
		}
		f.link()
		f.wantEdges(T + ">" + u2 + " derived")
	})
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
	f.typ = "deployDependsOn"
	f.link()
	for _, tc := range []struct {
		typ, op string
		want    float64
	}{{"buildDependsOn", "add", 2}, {"buildDependsOn", "remove", 2}, {"deployDependsOn", "add", 2}, {"deployDependsOn", "remove", 0}} {
		if got := testutil.ToFloat64(m.derivedDependencyEdges.WithLabelValues(tc.typ, tc.op)); got != tc.want {
			t.Errorf("worklode_derived_dependency_edges_total{type=%q,op=%q} = %v, want %v", tc.typ, tc.op, got, tc.want)
		}
	}
	var none *storeMetrics
	none.derivedDependency("buildDependsOn", "add")
}
