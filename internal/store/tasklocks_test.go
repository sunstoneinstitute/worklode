package store

import (
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// childOfTree creates a task with two containers of four leaves each and
// returns the containers, the root first, and the leaves.
func childOfTree(t *testing.T, s *Store) (containers, leaves []string) {
	t.Helper()
	root := createTask(t, s, taskTestNow, defaultTaskInput()).ID
	containers = []string{root}
	for range 2 {
		mid := createTask(t, s, taskTestNow, defaultTaskInput()).ID
		if err := addEdge(t, s, mid, root, "childOf"); err != nil {
			t.Fatal(err)
		}
		containers = append(containers, mid)
		for range 4 {
			leaf := createTask(t, s, taskTestNow, defaultTaskInput()).ID
			if err := addEdge(t, s, leaf, mid, "childOf"); err != nil {
				t.Fatal(err)
			}
			leaves = append(leaves, leaf)
		}
	}
	return containers, leaves
}

// wantRolledUp fails when a container is not in the state its children imply
// (WL-REQ-90).
func wantRolledUp(t *testing.T, s *Store, containers []string) {
	t.Helper()
	for _, id := range containers {
		var children []childState
		if err := s.Tx(t.Context(), func(tx *sql.Tx) (err error) {
			children, err = childStates(tx, id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if got, want := stateOf(t, s, id), containerTarget(children); want != "" && got != want {
			t.Errorf("container %s is %s, but its children %v imply %s", id, got, children, want)
		}
	}
}

// siblings creates a parent and one child per state.
func siblings(t *testing.T, s *Store, states ...string) (parent string, children []string) {
	t.Helper()
	parent = createTask(t, s, taskTestNow, defaultTaskInput()).ID
	for _, state := range states {
		id := createTask(t, s, taskTestNow, defaultTaskInput()).ID
		if err := addEdge(t, s, id, parent, "childOf"); err != nil {
			t.Fatal(err)
		}
		walkTo(t, s, id, state)
		children = append(children, id)
	}
	return parent, children
}

// TestParentAgreesAfterConcurrentSiblings: two children change at once, each
// before the other's change is visible to it. Whichever commits second has to
// count both (WL-REQ-90).
func TestParentAgreesAfterConcurrentSiblings(t *testing.T) {
	move := func(from, to string) func(tx *sql.Tx, id string, ev int64) error {
		return func(tx *sql.Tx, id string, ev int64) error { return Transition(tx, taskTestNow, id, from, to, ev) }
	}
	del := func(tx *sql.Tx, id string, ev int64) error { return DeleteTask(tx, taskTestNow, id, "stig", "", ev) }
	for _, tc := range []struct {
		name          string
		a, b          string // where the children start
		first, second func(tx *sql.Tx, id string, ev int64) error
		before, want  string
	}{
		{"both close", "in_progress", "in_progress", move("in_progress", "completed"), move("in_progress", "completed"), "in_progress", "completed"},
		{"one merges, one is abandoned", "in_progress", "in_progress", move("in_progress", "merged"), move("in_progress", "abandoned"), "in_progress", "merged"},
		{"both go back to ready", "in_progress", "in_progress", move("in_progress", "ready"), move("in_progress", "ready"), "in_progress", "ready"},
		{"one closes, one reopens", "in_progress", "completed", move("in_progress", "completed"), move("completed", "ready"), "in_progress", "in_progress"},
		{"one reopens, one closes", "completed", "in_progress", move("completed", "ready"), move("in_progress", "completed"), "in_progress", "in_progress"},
		{"one stops, one starts", "in_progress", "ready", move("in_progress", "ready"), move("ready", "in_progress"), "in_progress", "in_progress"},
		{"one starts, one stops", "ready", "in_progress", move("ready", "in_progress"), move("in_progress", "ready"), "in_progress", "in_progress"},
		{"one is deleted, one closes", "ready", "in_progress", del, move("in_progress", "completed"), "in_progress", "completed"},
		{"one closes, one is deleted", "in_progress", "ready", move("in_progress", "completed"), del, "in_progress", "completed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openTaskStore(t)
			parent, c := siblings(t, s, tc.a, tc.b)
			if got := stateOf(t, s, parent); got != tc.before {
				t.Fatalf("parent starts %s, want %s", got, tc.before)
			}
			ev := eventFor(t, s)
			if err := raceSecond(t, s,
				func(tx *sql.Tx) error { return tc.first(tx, c[0], ev) },
				func() error {
					_, _, err := s.RecordEvent(t.Context(), "cli", nextExt(t), "race", nil,
						func(tx *sql.Tx, ev int64) error { return tc.second(tx, c[1], ev) })
					return err
				}); err != nil {
				t.Errorf("second: %v", err)
			}
			if got := stateOf(t, s, parent); got != tc.want {
				t.Errorf("parent ended %s, want %s", got, tc.want)
			}
		})
	}

	t.Run("up to the grandparent", func(t *testing.T) {
		s := openTaskStore(t)
		root := createTask(t, s, taskTestNow, defaultTaskInput()).ID
		var leaves []string
		for range 2 {
			mid, c := siblings(t, s, "in_progress")
			if err := addEdge(t, s, mid, root, "childOf"); err != nil {
				t.Fatal(err)
			}
			leaves = append(leaves, c...)
		}
		ev := eventFor(t, s)
		if err := raceSecond(t, s,
			func(tx *sql.Tx) error {
				return Transition(tx, taskTestNow, leaves[0], "in_progress", "completed", ev)
			},
			func() error { return transition(t, s, taskTestNow, leaves[1], "in_progress", "completed") }); err != nil {
			t.Error(err)
		}
		if got := stateOf(t, s, root); got != "completed" {
			t.Errorf("root ended %s, want completed", got)
		}
	})
}

// TestNewParentCannotSlipIntoReview: a task getting its first child while it
// moves to a state no parent may be in. Either order refuses the second, or the
// parent would stay there for good (WL-REQ-90).
func TestNewParentCannotSlipIntoReview(t *testing.T) {
	for _, edgeFirst := range []bool{true, false} {
		s := openTaskStore(t)
		task, child := createTask(t, s, taskTestNow, defaultTaskInput()).ID, createTask(t, s, taskTestNow, defaultTaskInput()).ID
		walkTo(t, s, task, "in_progress")
		ev := eventFor(t, s)
		edge := func(tx *sql.Tx) error {
			return AddEdge(tx, taskTestNow, child, task, "childOf", "manual", ev)
		}
		review := func(tx *sql.Tx) error {
			return Transition(tx, taskTestNow, task, "in_progress", "in_review", ev)
		}
		first, second := review, edge
		if edgeFirst {
			first, second = edge, review
		}
		if err := raceSecond(t, s, first, func() error { return s.Tx(t.Context(), second) }); !errors.Is(err, ErrBadTransition) {
			t.Errorf("edge first %v: second = %v, want ErrBadTransition", edgeFirst, err)
		}
	}
}

// TestLockOrder interleaves pairs of transactions that once took the same rows
// in opposite orders. rest runs while other is already waiting on hold's rows.
func TestLockOrder(t *testing.T) {
	type tx3 struct {
		hold, rest func(tx *sql.Tx, ev int64) error
		other      func() error
	}
	do := func(t *testing.T, s *Store, apply func(tx *sql.Tx, ev int64) error) error {
		_, _, err := s.RecordEvent(t.Context(), "cli", nextExt(t), "race", []byte(`{}`), apply)
		return err
	}
	for name, setup := range map[string]func(t *testing.T, s *Store) tx3{
		"decompose and workflow edit": func(t *testing.T, s *Store) tx3 {
			setWorkflows(t, s, "horndb", chose("a", map[string]model.Workflow{"a": {States: coreAnd()}}))
			id := createTask(t, s, taskTestNow, defaultTaskInput()).ID
			return tx3{
				hold:  func(tx *sql.Tx, _ int64) error { _, err := LockTaskState(tx, id); return err },
				other: func() error { return setTaskWorkflow(t, s, id, "a") },
				rest: func(tx *sql.Tx, ev int64) error {
					_, err := CreateTask(tx, taskTestNow, defaultTaskInput(), ev)
					return err
				},
			}
		},
		"abandon and release": func(t *testing.T, s *Store) tx3 {
			id := createTask(t, s, taskTestNow, defaultTaskInput()).ID
			if _, err := s.Claim(t.Context(), id, "stig", "host:/wt", 0); err != nil {
				t.Fatal(err)
			}
			return tx3{
				hold: func(tx *sql.Tx, ev int64) error { return ManualTransition(tx, taskTestNow, id, "abandoned", ev) },
				other: func() error {
					if err := s.Release(t.Context(), id, "stig"); !errors.Is(err, ErrNotFound) {
						return fmt.Errorf("release of a lease the abandon closed = %v, want ErrNotFound", err)
					}
					return nil
				},
				rest: func(tx *sql.Tx, _ int64) error { return CloseActiveLease(tx, taskTestNow, id) },
			}
		},
		"two deliveries under one parent": func(t *testing.T, s *Store) tx3 {
			_, c := siblings(t, s, "ready", "ready", "ready")
			return tx3{
				hold: func(tx *sql.Tx, _ int64) error { _, err := LockTaskState(tx, c[1]); return err },
				other: func() error {
					return do(t, s, func(tx *sql.Tx, ev int64) error {
						_, err := RecordLocalMerge(tx, taskTestNow, "acme/x", fmt.Sprintf("%040x", 1), c[:2], ev)
						return err
					})
				},
				rest: func(tx *sql.Tx, ev int64) error {
					return Transition(tx, taskTestNow, c[1], "ready", "in_progress", ev)
				},
			}
		},
		"plan and claim": func(t *testing.T, s *Store) tx3 {
			plan, id := planTask(t, s)
			return tx3{
				hold: func(tx *sql.Tx, _ int64) error { _, err := lockDoc(tx, plan); return err },
				other: func() error {
					_, err := s.Claim(t.Context(), id, "stig", "host:/wt", 0)
					return err
				},
				// What an insert naming the task takes.
				rest: func(tx *sql.Tx, _ int64) error {
					_, err := tx.Exec(`SELECT 1 FROM tasks WHERE id = $1 FOR KEY SHARE`, id)
					return err
				},
			}
		},
		"delete and a sibling's plan": func(t *testing.T, s *Store) tx3 {
			plan, id := planTask(t, s)
			parent, _ := siblings(t, s, "completed")
			if err := addEdge(t, s, id, parent, "childOf"); err != nil {
				t.Fatal(err)
			}
			if err := transition(t, s, taskTestNow, parent, "completed", "ready"); err != nil {
				t.Fatal(err)
			}
			return tx3{
				hold: func(tx *sql.Tx, _ int64) error { _, err := LockTaskState(tx, parent); return err },
				other: func() error {
					return do(t, s, func(tx *sql.Tx, ev int64) error { return DeleteTask(tx, taskTestNow, id, "stig", "", ev) })
				},
				rest: func(tx *sql.Tx, _ int64) error { _, _, err := planFinished(tx, plan); return err },
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := openTaskStore(t)
			c := setup(t, s)
			aborts, ev := countAborts(s), eventFor(t, s)
			tx, err := s.db.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if err := c.hold(tx, ev); err != nil {
				t.Fatalf("hold: %v", err)
			}
			done := make(chan error, 1)
			go func() { done <- c.other() }()
			waitForBlockedBackend(t, s)
			if err := c.rest(tx, ev); err != nil {
				t.Errorf("rest: %v", err)
			} else if err := tx.Commit(); err != nil {
				t.Error(err)
			}
			_ = tx.Rollback()
			if err := <-done; err != nil {
				t.Errorf("other: %v", err)
			}
			if n := aborts(); n != 0 {
				t.Errorf("Postgres broke %v deadlocks, want none", n)
			}
		})
	}
}

// planTask creates an accepted plan with one ready task.
func planTask(t *testing.T, s *Store) (plan int64, task string) {
	t.Helper()
	plan = mustCreateDoc(t, s, DocInput{Project: "horndb", Kind: "plan", Slug: nextExt(t), Body: "# Plan\n", CreatedBy: "stig"}).ID
	if _, err := s.db.Exec(`UPDATE docs SET status = 'accepted' WHERE id = $1`, plan); err != nil {
		t.Fatal(err)
	}
	in := defaultTaskInput()
	in.PlanDoc, in.PlanTaskKey = plan, "t1"
	return plan, createTask(t, s, taskTestNow, in).ID
}

// TestTasksUnderLoad runs every kind of task change against two small trees
// from many connections at once. Nothing may fail for a reason other than the
// rules, nothing may deadlock, and every parent ends where its children put it.
func TestTasksUnderLoad(t *testing.T) {
	s := openTaskStore(t)
	aborts := countAborts(s)
	containers, leaves := childOfTree(t, s)
	setWorkflows(t, s, "horndb", chose("a", map[string]model.Workflow{
		"a": {States: coreAnd("in_review", "released")}, "b": {States: coreAnd("in_review")}}))
	if err := s.CreateProject(t.Context(), "other", "Other", "OTH"); err != nil {
		t.Fatal(err)
	}
	refusals := []error{ErrBadTransition, ErrLeased, ErrBlocked, ErrNotFound, ErrInvalidInput, ErrEdgeExists, ErrCycle}

	ctx := t.Context()
	record := func(apply func(tx *sql.Tx, ev int64) error) error {
		_, _, err := s.RecordEvent(ctx, "cli", nextExt(t), "load", []byte(`{}`), apply)
		return err
	}
	pick := func(r *rand.Rand) string { return leaves[r.IntN(len(leaves))] }
	undelete := func(id string) error {
		return record(func(tx *sql.Tx, ev int64) error { return UndeleteTask(tx, taskTestNow, id, ev) })
	}
	ops := []struct {
		name string
		run  func(id string, r *rand.Rand) error
	}{
		{"move", func(id string, r *rand.Rand) error {
			to := []string{"ready", "in_progress", "in_review", "merged", "completed", "abandoned"}[r.IntN(6)]
			return record(func(tx *sql.Tx, ev int64) error { return ManualTransition(tx, taskTestNow, id, to, ev) })
		}},
		{"abandon", func(id string, _ *rand.Rand) error {
			return record(func(tx *sql.Tx, ev int64) error {
				if err := ManualTransition(tx, taskTestNow, id, "abandoned", ev); err != nil {
					return err
				}
				return CloseActiveLease(tx, taskTestNow, id)
			})
		}},
		{"claim", func(id string, _ *rand.Rand) error {
			_, err := s.Claim(ctx, id, "stig", "host:/"+id, 0)
			return err
		}},
		{"claim and release", func(id string, _ *rand.Rand) error {
			if _, err := s.Claim(ctx, id, "stig", "host:/"+id, 0); err != nil {
				return err
			}
			if _, err := s.Renew(ctx, id, "stig", 0); err != nil {
				return err
			}
			return s.Release(ctx, id, "stig")
		}},
		{"expire", func(string, *rand.Rand) error {
			_, err := s.ExpireLeases(ctx, s.Now().Add(2*DefaultLeaseTTL))
			return err
		}},
		{"start and stop", func(id string, _ *rand.Rand) error {
			if err := record(func(tx *sql.Tx, ev int64) error {
				_, err := StartTask(tx, taskTestNow, id, "stig", ev)
				return err
			}); err != nil {
				return err
			}
			return record(func(tx *sql.Tx, ev int64) error { return StopTask(tx, taskTestNow, id, "stig", ev) })
		}},
		{"delete", func(id string, _ *rand.Rand) error {
			return record(func(tx *sql.Tx, ev int64) error { return DeleteTask(tx, taskTestNow, id, "stig", "", ev) })
		}},
		{"deliver", func(id string, r *rand.Rand) error {
			sha, ids := fmt.Sprintf("%040x", r.Uint64()), []string{id, pick(r), pick(r)}
			return record(func(tx *sql.Tx, ev int64) error {
				_, err := RecordLocalMerge(tx, taskTestNow, "acme/x", sha, ids, ev)
				return err
			})
		}},
		{"workflow", func(id string, r *rand.Rand) error {
			name := []string{"", "a", "b"}[r.IntN(3)]
			return record(func(tx *sql.Tx, _ int64) error { return SetTaskWorkflow(tx, taskTestNow, id, name) })
		}},
		{"depend", func(id string, r *rand.Rand) error {
			to := pick(r)
			if err := record(func(tx *sql.Tx, ev int64) error {
				return AddEdge(tx, taskTestNow, id, to, "buildDependsOn", "manual", ev)
			}); err != nil {
				return err
			}
			return record(func(tx *sql.Tx, ev int64) error { return RemoveEdge(tx, id, to, "buildDependsOn", ev) })
		}},
		{"rename", func(id string, _ *rand.Rand) error {
			var fresh string
			if err := record(func(tx *sql.Tx, ev int64) error {
				n, err := CreateTask(tx, taskTestNow, defaultTaskInput(), ev)
				if err != nil {
					return err
				}
				fresh = n.ID
				return AddEdge(tx, taskTestNow, n.ID, id, "buildDependsOn", "manual", ev)
			}); err != nil {
				return err
			}
			return record(func(tx *sql.Tx, ev int64) error {
				_, err := RenameRef(tx, taskTestNow, model.RefRenameInput{From: fresh, Project: "OTH"}, ev)
				return err
			})
		}},
		{"split", func(id string, _ *rand.Rand) error {
			return record(func(tx *sql.Tx, ev int64) error {
				n, err := CreateTask(tx, taskTestNow, defaultTaskInput(), ev)
				if err != nil {
					return err
				}
				if err := AddEdge(tx, taskTestNow, n.ID, id, "buildDependsOn", "manual", ev); err != nil {
					return err
				}
				_, err = Decompose(tx, taskTestNow, n.ID, []string{"x", "y"}, "stig", ev)
				return err
			})
		}},
	}
	check := func(op string, err error) bool {
		if err != nil && !slices.ContainsFunc(refusals, func(e error) bool { return errors.Is(err, e) }) {
			t.Errorf("%s: %v", op, err)
		}
		return err == nil
	}
	worked := make([]atomic.Int32, len(ops))
	var wg sync.WaitGroup
	for w := range 12 {
		wg.Go(func() {
			r := rand.New(rand.NewPCG(uint64(w), 7))
			for range 30 {
				// Mostly from ready, or every task soon ends closed and refuses.
				id, i := pick(r), r.IntN(len(ops))
				if r.IntN(4) > 0 {
					check("undelete", undelete(id))
					check("reopen", record(func(tx *sql.Tx, ev int64) error {
						return ManualTransition(tx, taskTestNow, id, "ready", ev)
					}))
				}
				if check(ops[i].name, ops[i].run(id, r)) {
					worked[i].Add(1)
				}
			}
		})
	}
	wg.Wait()
	for i, op := range ops {
		if worked[i].Load() == 0 {
			t.Errorf("%s never went through, so it raced nothing", op.name)
		}
	}
	wantRolledUp(t, s, containers)
	if n := aborts(); n != 0 {
		t.Errorf("Postgres broke %v deadlocks, want none", n)
	}
}
