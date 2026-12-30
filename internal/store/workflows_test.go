package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/workflow"
)

func coreAnd(extra ...string) []string { return append(slices.Clone(workflow.CoreStates), extra...) }

func setWorkflows(t *testing.T, s *Store, project string, pw model.ProjectWorkflows) {
	t.Helper()
	if _, err := s.SetProjectWorkflows(t.Context(), project, pw, "stig"); err != nil {
		t.Fatalf("SetProjectWorkflows: %v", err)
	}
}

// chose is an object whose default is the first workflow.
func chose(def string, workflows map[string]model.Workflow) model.ProjectWorkflows {
	return model.ProjectWorkflows{Default: def, Workflows: workflows}
}

func setTaskWorkflow(t *testing.T, s *Store, taskID, name string) error {
	t.Helper()
	return s.Tx(t.Context(), func(tx *sql.Tx) error {
		return SetTaskWorkflow(tx, taskTestNow, taskID, name)
	})
}

// TestGuardOverEveryEdge drives Transition through every pair of states under
// three workflows, against edge lists written out here rather than read from
// internal/workflow.
func TestGuardOverEveryEdge(t *testing.T) {
	t.Parallel()
	core := `draft>ready ready>in_progress in_progress>ready in_review>in_progress
		ready>merged in_progress>merged in_review>merged
		ready>completed in_progress>completed in_review>completed
		draft>abandoned ready>abandoned in_progress>abandoned in_review>abandoned
		merged>ready completed>ready deployed_dev>ready deployed_prod>ready released>ready abandoned>ready `
	for name, tc := range map[string]struct {
		pw    *model.ProjectWorkflows
		edges string
	}{
		"nothing chosen": {nil, core + `ready>in_review in_progress>in_review merged>deployed_dev
			merged>deployed_prod merged>released deployed_dev>deployed_prod deployed_dev>released`},
		"core only": {&model.ProjectWorkflows{Default: "w", Workflows: map[string]model.Workflow{
			"w": {States: coreAnd()}}}, core},
		"listed entries": {&model.ProjectWorkflows{Default: "w", Workflows: map[string]model.Workflow{
			"w": {States: coreAnd("in_review", "deployed_dev", "deployed_prod"), Transitions: []model.WorkflowTransition{
				{"in_progress", "in_review"}, {"merged", "deployed_dev"}, {"deployed_dev", "deployed_prod"}}}}},
			core + `in_progress>in_review merged>deployed_dev deployed_dev>deployed_prod`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := openTaskStore(t)
			if tc.pw != nil {
				setWorkflows(t, s, "horndb", *tc.pw)
			}
			legal := map[string]bool{}
			for _, e := range strings.Fields(tc.edges) {
				legal[e] = true
			}
			task := createTask(t, s, taskTestNow, defaultTaskInput())
			for _, from := range model.TaskStates {
				for _, to := range model.TaskStates {
					if _, err := s.db.Exec(`UPDATE tasks SET state = $1 WHERE id = $2`, from, task.ID); err != nil {
						t.Fatal(err)
					}
					err := transition(t, s, taskTestNow, task.ID, from, to)
					want := from
					if legal[from+">"+to] {
						want = to
						if err != nil {
							t.Errorf("%s -> %s refused: %v", from, to, err)
						}
					} else if !errors.Is(err, ErrBadTransition) {
						t.Errorf("%s -> %s: %v, want ErrBadTransition", from, to, err)
					}
					if got := stateOf(t, s, task.ID); got != want {
						t.Errorf("after %s -> %s the task is %s, want %s", from, to, got, want)
					}
				}
			}
		})
	}
}

// TestUndeclaredTransitionNamesTheWorkflow: the refusal says which workflow has
// no such step only where some workflow has it, and a wrong from-state or an
// edge no workflow has reads as it always did (WL-REQ-146).
func TestUndeclaredTransitionNamesTheWorkflow(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	setWorkflows(t, s, "horndb", chose("bare", map[string]model.Workflow{"bare": {States: coreAnd()}}))
	task := createTask(t, s, taskTestNow, defaultTaskInput())
	walkTo(t, s, task.ID, "in_progress")

	err := transition(t, s, taskTestNow, task.ID, "in_progress", "in_review")
	want := "task " + task.ID + `: workflow "bare" has no step in_progress -> in_review: invalid state transition. ` +
		"Open the task's pull request, whose merge moves it on, or close work that is not code with `lode task complete " + task.ID + "`. " +
		"Otherwise, `lode project workflow horndb` lists the steps it has, and `lode task edit " + task.ID + " --workflow <name>` puts the task under another"
	var undeclared *UndeclaredTransitionError
	if err == nil || err.Error() != want || !errors.As(err, &undeclared) || !errors.Is(err, ErrBadTransition) {
		t.Errorf("undeclared entry: %v, want %q", err, want)
	}
	for _, e := range [][3]string{
		{"draft", "in_review", "task " + task.ID + ": draft -> in_review: invalid state transition"},
		{"merged", "released", "task " + task.ID + " is in state in_progress, not merged: invalid state transition"},
	} {
		err := transition(t, s, taskTestNow, task.ID, e[0], e[1])
		if err == nil || err.Error() != e[2] || errors.As(err, &undeclared) {
			t.Errorf("%s -> %s: %v, want %q", e[0], e[1], err, e[2])
		}
	}
}

// TestTaskWorkflowOverride: tasks.workflow governs its task alone, "default" is
// the built-in one, and clearing it goes back to the project's default.
func TestTaskWorkflowOverride(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	setWorkflows(t, s, "horndb", chose("bare", map[string]model.Workflow{
		"bare": {States: coreAnd()}, "reviewed": {States: coreAnd("in_review")}}))

	in := defaultTaskInput()
	in.Workflow = "reviewed"
	task := createTask(t, s, taskTestNow, in)
	if task.Workflow != "reviewed" {
		t.Errorf("created task answers workflow %q", task.Workflow)
	}
	for _, step := range []struct {
		workflow string
		declared bool
	}{{"reviewed", true}, {"default", true}, {"", false}, {"bare", false}} {
		if err := setTaskWorkflow(t, s, task.ID, step.workflow); err != nil {
			t.Fatalf("set workflow %q: %v", step.workflow, err)
		}
		if got, err := s.GetTask(t.Context(), task.ID); err != nil || got.Workflow != step.workflow {
			t.Fatalf("task workflow = %+v, %v, want %q", got, err, step.workflow)
		}
		if _, err := s.db.Exec(`UPDATE tasks SET state = 'in_progress' WHERE id = $1`, task.ID); err != nil {
			t.Fatal(err)
		}
		if err := transition(t, s, taskTestNow, task.ID, "in_progress", "in_review"); (err == nil) != step.declared {
			t.Errorf("under %q in_review is declared = %v, got %v", step.workflow, step.declared, err)
		}
	}

	if err := setTaskWorkflow(t, s, task.ID, "gone"); !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), `"gone"`) {
		t.Errorf("unknown workflow: %v, want ErrInvalidInput naming it", err)
	}
	if err := setTaskWorkflow(t, s, "HDB-999", "bare"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown task: %v, want ErrNotFound", err)
	}
	in.Workflow = "gone"
	_, _, err := s.RecordEvent(t.Context(), "cli", nextExt(t), "task.create", nil, func(tx *sql.Tx, ev int64) error {
		_, err := CreateTask(tx, taskTestNow, in, ev)
		return err
	})
	if !errors.Is(err, ErrInvalidInput) {
		t.Errorf("create under an unknown workflow: %v, want ErrInvalidInput", err)
	}
}

func TestProjectWorkflowsRoundTrip(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	ctx := t.Context()
	implied := chose("default", map[string]model.Workflow{"default": {States: model.TaskStates}})

	read := func() model.ProjectWorkflows {
		t.Helper()
		pw, err := s.GetProjectWorkflows(ctx, "horndb")
		if err != nil {
			t.Fatalf("GetProjectWorkflows: %v", err)
		}
		return pw
	}
	isNull := func() (null bool) {
		t.Helper()
		if err := s.db.QueryRow(`SELECT workflows IS NULL FROM projects WHERE id = 'horndb'`).Scan(&null); err != nil {
			t.Fatal(err)
		}
		return null
	}
	if got := read(); !reflect.DeepEqual(got, implied) {
		t.Errorf("a project that chose nothing reads %+v, want the built-in workflow", got)
	}
	setWorkflows(t, s, "horndb", read())
	if !isNull() || !reflect.DeepEqual(read(), implied) {
		t.Errorf("writing that read back left NULL = %v and %+v", isNull(), read())
	}

	pw := chose("service", map[string]model.Workflow{
		"service": {Description: "prod from main", States: coreAnd("in_review", "deployed_prod")},
		"dataset": {States: coreAnd("released"), Transitions: []model.WorkflowTransition{{"merged", "released"}}},
	})
	pw.Automations = []model.Automation{{Name: "release", On: model.AutomationTrigger{To: "merged"},
		When: &model.AutomationWhen{Workflow: []string{"dataset"}}, Then: model.AutomationThen{To: "released"}}}
	for range 2 {
		setWorkflows(t, s, "horndb", pw)
		if got := read(); !reflect.DeepEqual(got, pw) {
			t.Fatalf("read back %+v, want %+v", got, pw)
		}
		pw = read()
	}

	setWorkflows(t, s, "horndb", implied)
	if !isNull() {
		t.Error("going back to the built-in workflow did not clear the column")
	}
	onlyAutomations := model.ProjectWorkflows{Default: "default", Automations: []model.Automation{{Name: "again",
		On: model.AutomationTrigger{To: "merged"}, Then: model.AutomationThen{To: "released"}}}}
	setWorkflows(t, s, "horndb", onlyAutomations)
	if got := read(); isNull() || len(got.Automations) != 1 || got.Workflows == nil {
		t.Errorf("automations over the built-in workflow read %+v", got)
	}

	if _, err := s.SetProjectWorkflows(ctx, "horndb", chose("gone", nil), "stig"); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("invalid object: %v, want ErrInvalidInput", err)
	}
	if _, err := s.SetProjectWorkflows(ctx, "nope", implied, "stig"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown project: %v, want ErrNotFound", err)
	}
	if _, err := s.GetProjectWorkflows(ctx, "nope"); !errors.Is(err, ErrNotFound) {
		t.Errorf("read of an unknown project: %v, want ErrNotFound", err)
	}
}

func TestProjectWorkflowsSetEvent(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	first := chose("a", map[string]model.Workflow{"a": {States: coreAnd()}, "b": {States: coreAnd()}})
	second := chose("a", map[string]model.Workflow{"a": {States: coreAnd()}, "b": {States: coreAnd("released")}, "c": {States: coreAnd()}})
	setWorkflows(t, s, "horndb", first)
	setWorkflows(t, s, "horndb", second)
	setWorkflows(t, s, "horndb", second)

	rows, err := s.db.Query(`SELECT payload FROM events WHERE type = $1 ORDER BY id`, TypeProjectWorkflowsSet)
	if err != nil {
		t.Fatal(err)
	}
	payloads, err := collectRows(rows, "payloads", func(r rowScanner) ([]byte, error) {
		var b []byte
		return b, r.Scan(&b)
	})
	if err != nil {
		t.Fatal(err)
	}
	builtin := chose("default", map[string]model.Workflow{})
	want := []struct {
		previous, now model.ProjectWorkflows
		changed       []string
	}{{builtin, first, []string{"a", "b"}}, {first, second, []string{"b", "c"}}, {second, second, []string{}}}
	if len(payloads) != len(want) {
		t.Fatalf("%d events, want one per accepted write", len(payloads))
	}
	for i, raw := range payloads {
		var got model.ProjectWorkflowsSet
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.Project != "horndb" || got.Actor != "stig" ||
			!reflect.DeepEqual(got.Workflows, want[i].now) || !reflect.DeepEqual(got.Previous, want[i].previous) ||
			!reflect.DeepEqual(got.Changed, want[i].changed) {
			t.Errorf("event %d = %s, want %+v", i, raw, want[i])
		}
	}
}

// TestRemovingAReferencedWorkflow: WL-REQ-149 keeps a workflow an open task
// names; a closed or deleted task may dangle, and then the project's default
// governs it if it is reopened.
func TestRemovingAReferencedWorkflow(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	both := chose("bare", map[string]model.Workflow{"bare": {States: coreAnd()}, "reviewed": {States: coreAnd("in_review")}})
	one := chose("bare", map[string]model.Workflow{"bare": {States: coreAnd()}})
	setWorkflows(t, s, "horndb", both)
	in := defaultTaskInput()
	in.Workflow = "reviewed"
	first, second, closed := createTask(t, s, taskTestNow, in), createTask(t, s, taskTestNow, in), createTask(t, s, taskTestNow, in)
	walkTo(t, s, closed.ID, "completed")

	_, err := s.SetProjectWorkflows(t.Context(), "horndb", one, "stig")
	if !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), first.ID+" (reviewed), "+second.ID+" (reviewed)") ||
		strings.Contains(err.Error(), closed.ID) {
		t.Fatalf("removal = %v, want ErrInvalidInput naming %s and %s only", err, first.ID, second.ID)
	}
	if pw, err := s.ProjectWorkflows(t.Context(), "horndb"); err != nil || !reflect.DeepEqual(*pw, both) {
		t.Fatalf("a refused write changed the object: %+v, %v", pw, err)
	}

	if err := setTaskWorkflow(t, s, first.ID, ""); err != nil {
		t.Fatal(err)
	}
	walkTo(t, s, second.ID, "merged")
	setWorkflows(t, s, "horndb", one)

	// The dangling task reopens under the default and holds up no later write.
	if err := transition(t, s, taskTestNow, closed.ID, "completed", "ready"); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(t.Context(), func(tx *sql.Tx) error {
		g, err := GoverningWorkflow(tx, closed.ID)
		if err == nil && g.Name != "bare" {
			t.Errorf("dangling task is governed by %q, want bare", g.Name)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	setWorkflows(t, s, "horndb", one)
}

// TestWorkflowChangeNeverMovesATask is the stranding rule: a task left in a
// state its workflow dropped keeps it and still has its core exits.
func TestWorkflowChangeNeverMovesATask(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	for _, tc := range [][2]string{{"in_review", "in_progress"}, {"in_review", "merged"}, {"deployed_dev", "ready"}, {"released", "ready"}} {
		task := createTask(t, s, taskTestNow, defaultTaskInput())
		walkTo(t, s, task.ID, tc[0])
		setWorkflows(t, s, "horndb", chose("bare", map[string]model.Workflow{"bare": {States: coreAnd()}}))
		if got := stateOf(t, s, task.ID); got != tc[0] {
			t.Errorf("the workflow change moved the task %s -> %s", tc[0], got)
		}
		if err := transition(t, s, taskTestNow, task.ID, tc[0], tc[1]); err != nil {
			t.Errorf("%s -> %s after the state was dropped: %v", tc[0], tc[1], err)
		}
		setWorkflows(t, s, "horndb", chose("default", nil))
	}
}

// TestHierarchyIgnoresWorkflows: a parent rolls up the same under a workflow
// with no optional state, and never enters one its workflow declares.
func TestHierarchyIgnoresWorkflows(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	setWorkflows(t, s, "horndb", chose("bare", map[string]model.Workflow{"bare": {States: coreAnd()}}))
	parent, a, b := createTask(t, s, taskTestNow, defaultTaskInput()), createTask(t, s, taskTestNow, defaultTaskInput()), createTask(t, s, taskTestNow, defaultTaskInput())
	for _, child := range []string{a.ID, b.ID} {
		if err := addEdge(t, s, child, parent.ID, "childOf"); err != nil {
			t.Fatal(err)
		}
	}
	for _, step := range [][4]string{
		{a.ID, "ready", "in_progress", "in_progress"}, {a.ID, "in_progress", "merged", "in_progress"},
		{b.ID, "ready", "completed", "merged"}, {b.ID, "completed", "ready", "in_progress"},
		{b.ID, "ready", "abandoned", "merged"},
	} {
		if err := transition(t, s, taskTestNow, step[0], step[1], step[2]); err != nil {
			t.Fatal(err)
		}
		if got := stateOf(t, s, parent.ID); got != step[3] {
			t.Errorf("after %s %s -> %s the parent is %s, want %s", step[0], step[1], step[2], got, step[3])
		}
	}
	if err := transition(t, s, taskTestNow, parent.ID, "merged", "released"); err == nil || !strings.Contains(err.Error(), "has children") {
		t.Errorf("parent merged -> released: %v, want the roll-up refusal", err)
	}
}

// TestMovingATaskDropsItsWorkflow: the name means nothing in another project,
// or something else there, so a move clears it and a renumbering keeps it.
func TestMovingATaskDropsItsWorkflow(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	if err := s.CreateProject(t.Context(), "other", "Other", "OTH"); err != nil {
		t.Fatal(err)
	}
	setWorkflows(t, s, "horndb", chose("default", map[string]model.Workflow{"bare": {States: coreAnd()}}))
	in := defaultTaskInput()
	in.Workflow = "bare"
	task := createTask(t, s, taskTestNow, in)
	from := task.ID
	for _, step := range [][2]string{{"HDB-50", "bare"}, {"OTH-1", ""}} {
		if _, err := renameRef(t, s, model.RefRenameInput{From: from, To: step[0], Kind: "task"}); err != nil {
			t.Fatal(err)
		}
		from = step[0]
		if got, err := s.GetTask(t.Context(), from); err != nil || got.Workflow != step[1] {
			t.Errorf("as %s the task names workflow %+v, %v, want %q", from, got, err, step[1])
		}
	}
}

// raceSecond holds first's transaction open until second is waiting on its
// locks, commits it, and returns what second then did.
func raceSecond(t *testing.T, s *Store, first func(*sql.Tx) error, second func() error) error {
	t.Helper()
	tx, err := s.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := first(tx); err != nil {
		t.Fatalf("first: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- second() }()
	waitForBlockedBackend(t, s)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		return err
	case <-time.After(20 * time.Second):
		t.Fatal("second never finished")
		return nil
	}
}

// eventFor reserves an event for a transition run on a raw transaction.
func eventFor(t *testing.T, s *Store) int64 {
	t.Helper()
	id, _, err := s.RecordEvent(t.Context(), "cli", nextExt(t), "race", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// TestTransitionRace: two movers that both read the task as merged. The one
// that loses must not write released over the reopen it never saw, which would
// be a ready -> released jump no workflow has (WL-REQ-146).
func TestTransitionRace(t *testing.T) {
	s := openTaskStore(t)
	task := createTask(t, s, taskTestNow, defaultTaskInput())
	walkTo(t, s, task.ID, "merged")
	ev := eventFor(t, s)
	err := raceSecond(t, s,
		func(tx *sql.Tx) error { return Transition(tx, taskTestNow, task.ID, "merged", "ready", ev) },
		func() error { return transition(t, s, taskTestNow, task.ID, "merged", "released") })
	if !errors.Is(err, ErrBadTransition) || !strings.Contains(err.Error(), "is in state ready, not merged") {
		t.Errorf("the late mover got %v, want ErrBadTransition naming the new state", err)
	}
	if got := stateOf(t, s, task.ID); got != "ready" {
		t.Errorf("task ended %s, want ready", got)
	}
}

// TestRollUpRace: two children that start at once both move the parent. The
// second finds it moved already and still completes its own transition.
func TestRollUpRace(t *testing.T) {
	s := openTaskStore(t)
	parent, a, b := createTask(t, s, taskTestNow, defaultTaskInput()), createTask(t, s, taskTestNow, defaultTaskInput()), createTask(t, s, taskTestNow, defaultTaskInput())
	for _, child := range []string{a.ID, b.ID} {
		if err := addEdge(t, s, child, parent.ID, "childOf"); err != nil {
			t.Fatal(err)
		}
	}
	ev := eventFor(t, s)
	if err := raceSecond(t, s,
		func(tx *sql.Tx) error { return Transition(tx, taskTestNow, a.ID, "ready", "in_progress", ev) },
		func() error { return transition(t, s, taskTestNow, b.ID, "ready", "in_progress") }); err != nil {
		t.Errorf("the second child: %v", err)
	}
	if p, c := stateOf(t, s, parent.ID), stateOf(t, s, b.ID); p != "in_progress" || c != "in_progress" {
		t.Errorf("parent %s and second child %s, want both in_progress", p, c)
	}
}

// TestReleaseRace: a lease released while its task merges closes, and leaves
// the merge alone.
func TestReleaseRace(t *testing.T) {
	s := openTaskStore(t)
	task := createTask(t, s, taskTestNow, defaultTaskInput())
	if _, err := s.Claim(t.Context(), task.ID, "stig", "host:/wt", 0); err != nil {
		t.Fatal(err)
	}
	ev := eventFor(t, s)
	if err := raceSecond(t, s,
		func(tx *sql.Tx) error { return Transition(tx, taskTestNow, task.ID, "in_progress", "merged", ev) },
		func() error { return s.Release(t.Context(), task.ID, "stig") }); err != nil {
		t.Errorf("release: %v", err)
	}
	if got := stateOf(t, s, task.ID); got != "merged" {
		t.Errorf("task ended %s, want merged", got)
	}
}

// TestWorkflowRemovalVersusTaskEdit: whichever of the two commits second sees
// the other, so no open task ends up naming a removed workflow (WL-REQ-149).
func TestWorkflowRemovalVersusTaskEdit(t *testing.T) {
	both := chose("bare", map[string]model.Workflow{"bare": {States: coreAnd()}, "reviewed": {States: coreAnd("in_review")}})
	one := chose("bare", map[string]model.Workflow{"bare": {States: coreAnd()}})

	t.Run("edit first", func(t *testing.T) {
		s := openTaskStore(t)
		setWorkflows(t, s, "horndb", both)
		task := createTask(t, s, taskTestNow, defaultTaskInput())
		err := raceSecond(t, s,
			func(tx *sql.Tx) error { return SetTaskWorkflow(tx, taskTestNow, task.ID, "reviewed") },
			func() error {
				_, err := s.SetProjectWorkflows(t.Context(), "horndb", one, "stig")
				return err
			})
		if !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), task.ID) {
			t.Errorf("removal = %v, want a refusal naming %s", err, task.ID)
		}
	})
	t.Run("removal first", func(t *testing.T) {
		s := openTaskStore(t)
		setWorkflows(t, s, "horndb", both)
		task := createTask(t, s, taskTestNow, defaultTaskInput())
		raw, err := json.Marshal(one)
		if err != nil {
			t.Fatal(err)
		}
		err = raceSecond(t, s,
			func(tx *sql.Tx) error {
				if _, err := lockProjectWorkflows(tx, "horndb", "FOR NO KEY UPDATE"); err != nil {
					return err
				}
				_, err := tx.Exec(`UPDATE projects SET workflows = $1::jsonb WHERE id = 'horndb'`, string(raw))
				return err
			},
			func() error { return setTaskWorkflow(t, s, task.ID, "reviewed") })
		if !errors.Is(err, ErrInvalidInput) {
			t.Errorf("edit = %v, want ErrInvalidInput", err)
		}
	})
}

// TestResolveDeliveryTailFollowsTheWorkflow drives one landed commit through
// the frontiers in done_state's order under each workflow (WL-REQ-150).
func TestResolveDeliveryTailFollowsTheWorkflow(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		w         *model.Workflow
		doneState string
		frontiers string // dev, prod and rel, in arrival order; + joins two
		want      string // the state after landing and after each arrival
	}{
		"nothing chosen":           {nil, "deployed_prod", "dev prod", "merged deployed_dev deployed_prod"},
		"nothing chosen, release":  {nil, "released", "dev prod rel", "merged deployed_dev deployed_dev released"},
		"no deployed_dev":          {&model.Workflow{States: coreAnd("deployed_prod")}, "deployed_prod", "dev prod", "merged merged deployed_prod"},
		"no deployed_prod":         {&model.Workflow{States: coreAnd("deployed_dev")}, "merged", "dev prod", "merged deployed_dev deployed_dev"},
		"core only":                {&model.Workflow{States: coreAnd()}, "deployed_prod", "dev prod", "merged merged merged"},
		"released only":            {&model.Workflow{States: coreAnd("released")}, "released", "dev prod rel", "merged merged merged released"},
		"released not declared":    {&model.Workflow{States: coreAnd("deployed_dev", "deployed_prod")}, "released", "dev prod rel", "merged deployed_dev deployed_dev deployed_dev"},
		"dev leads nowhere":        {&model.Workflow{States: coreAnd("deployed_dev", "deployed_prod"), Transitions: []model.WorkflowTransition{{"merged", "deployed_dev"}, {"merged", "deployed_prod"}}}, "deployed_prod", "dev+prod", "merged deployed_prod"},
		"through dev alone":        {&model.Workflow{States: coreAnd("deployed_dev", "deployed_prod"), Transitions: []model.WorkflowTransition{{"merged", "deployed_dev"}, {"deployed_dev", "deployed_prod"}}}, "deployed_prod", "prod dev", "merged merged deployed_prod"},
		"both at once, all chosen": {&model.Workflow{States: coreAnd("deployed_dev", "deployed_prod")}, "deployed_prod", "dev+prod", "merged deployed_prod"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := OpenTestStore(t)
			taskID := seedDeliveryTask(t, s)
			if _, err := s.db.Exec(`UPDATE project_repos SET done_state = $1 WHERE repo = 'acme/app'`, tc.doneState); err != nil {
				t.Fatal(err)
			}
			if tc.w != nil {
				setWorkflows(t, s, "p1", chose("w", map[string]model.Workflow{"w": *tc.w}))
			}
			now := time.Now()
			tx, err := s.db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			ev := txEventID(t, tx)
			if err := InsertTaskCommit(tx, TaskCommit{TaskID: taskID, Repo: "acme/app", SHA: "c1", Source: "branch_push", SeenAt: now}); err != nil {
				t.Fatal(err)
			}
			mid, err := AppendMainCommit(tx, "acme/app", "c1", now)
			if err != nil {
				t.Fatal(err)
			}
			var states []string
			resolve := func() {
				t.Helper()
				if _, err := ResolveDelivery(tx, now, taskID, "acme/app", ev); err != nil {
					t.Fatal(err)
				}
				states = append(states, taskStateForTest(t, tx, taskID))
			}
			resolve()
			for _, arrival := range strings.Fields(tc.frontiers) {
				for _, f := range strings.Split(arrival, "+") {
					var err error
					if f == "rel" {
						err = SetReleaseFrontier(tx, "acme/app", "v1", mid, now)
					} else {
						err = BumpEnvDeployGH(tx, now, "acme/app", f, mid)
					}
					if err != nil {
						t.Fatal(err)
					}
				}
				resolve()
			}
			if got := strings.Join(states, " "); got != tc.want {
				t.Errorf("states = %s, want %s", got, tc.want)
			}
		})
	}
}

// TestWorkflowTasks: the open tasks a warning can be about.
func TestWorkflowTasks(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	if _, err := s.db.Exec(`INSERT INTO project_repos (project_id, repo, done_state) VALUES ('horndb', 'o/r', 'deployed_prod')`); err != nil {
		t.Fatal(err)
	}
	add := func(state string) string {
		id := createTask(t, s, taskTestNow, defaultTaskInput()).ID
		walkTo(t, s, id, state)
		return id
	}
	add("ready")
	own := add("ready")
	setWorkflows(t, s, "horndb", chose("default", map[string]model.Workflow{"w": {States: coreAnd()}}))
	if err := setTaskWorkflow(t, s, own, "w"); err != nil {
		t.Fatal(err)
	}
	add("merged") // by hand, which closes it
	landed, gone := add("merged"), add("merged")
	for i, id := range []string{landed, gone} {
		if err := s.Tx(t.Context(), func(tx *sql.Tx) error {
			sha := fmt.Sprintf("sha%d", i)
			if err := InsertTaskCommit(tx, TaskCommit{TaskID: id, Repo: "o/r", SHA: sha, Source: "local_merge", SeenAt: taskTestNow}); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT INTO main_commits (repo, sha, pushed_at) VALUES ('o/r', $1, now())`, sha)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`UPDATE tasks SET deleted_at = now() WHERE id = $1`, gone); err != nil {
		t.Fatal(err)
	}
	tasks, err := s.WorkflowTasks(t.Context(), "horndb")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, task := range tasks {
		got = append(got, task.ID+" "+task.State+" "+task.Workflow)
	}
	if want := []string{own + " ready w", landed + " merged "}; !slices.Equal(got, want) {
		t.Errorf("tasks = %q, want %q", got, want)
	}
}
