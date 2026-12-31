package store

import (
	"database/sql"
	"fmt"
	"slices"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// draftTasks is a plan with two draft tasks, "One" and "Two".
func draftTasks(t *testing.T, s *Store) (plan int64, one, two string) {
	t.Helper()
	plan = mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "plan", Slug: "plan", Body: "# Plan\n", CreatedBy: "stig"}).ID
	draft := func(title string) string {
		return createTask(t, s, s.Now(), TaskInput{
			ProjectID: "p1", Title: title, Body: "Do it.", Kind: "chore", Priority: "medium", CreatedBy: "stig", Draft: true, PlanDoc: plan, PlanTaskKey: title,
		}).ID
	}
	return plan, draft("One"), draft("Two")
}

func setTask(t *testing.T, tx *sql.Tx, s *Store, id string, title, body *model.Markdown) {
	t.Helper()
	if err := UpdateTaskFields(tx, s.Now(), id, title, body, nil, nil, nil, nil, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
}

// publishState is each task's state, and how many events the publishes wrote.
func publishState(t *testing.T, s *Store, ids ...string) string {
	t.Helper()
	var events int
	if err := s.db.QueryRow(`SELECT count(*) FROM events WHERE type = 'task.transition'`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	var states []string
	for _, id := range ids {
		task, err := s.GetTask(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		states = append(states, task.State)
	}
	return fmt.Sprint(states, " ", events)
}

// TestPublishTaskAsRead: a task is published with the title and the body its
// page showed, or not at all.
func TestPublishTaskAsRead(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	_, one, two := draftTasks(t, s)
	read := func(id string) model.TaskPublishInput {
		task, err := s.GetTask(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return model.TaskPublishInput{Task: id, SHA256: TaskTextSHA256(*task)}
	}
	edit := func(title, body *model.Markdown) {
		if err := s.Tx(t.Context(), func(tx *sql.Tx) error { setTask(t, tx, s, one, title, body); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	title, body := model.Markdown("One more"), model.Markdown("Do something else.")
	for name, change := range map[string]func(){
		"another title": func() { edit(&title, nil) },
		"another body":  func() { edit(nil, &body) },
	} {
		old := read(one)
		change()
		_, err := s.PublishTasks(t.Context(), "p1", old)
		wantChanged(t, name, err, one)
		if err != nil && err.Error() != "nothing was published, because someone changed "+one+" after you read it" {
			t.Errorf("%s: the refusal reads %q", name, err)
		}
	}
	if got := publishState(t, s, one, two); got != "[draft draft] 0" {
		t.Errorf("after the refusals the tasks and their events are %s", got)
	}
	if got, err := s.PublishTasks(t.Context(), "p1", read(one)); err != nil || !slices.Equal(got, []string{one}) {
		t.Errorf("publish as read = %v, %v", got, err)
	}
	if _, err := s.PublishTasks(t.Context(), "p1", model.TaskPublishInput{Task: two}); err != nil {
		t.Errorf("publish without a hash: %v", err)
	}
	if got := publishState(t, s, one, two); got != "[ready ready] 2" {
		t.Errorf("after both publishes the tasks and their events are %s", got)
	}
	_, err := s.PublishTasks(t.Context(), "p1", read(one))
	wantChanged(t, "a published task", err, one)
}

// TestPublishPlanTasksAsListed: the draft tasks of a plan are published as the
// plan's page listed them, by id and title, all or none.
func TestPublishPlanTasksAsListed(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	plan, one, two := draftTasks(t, s)
	read := func() model.TaskPublishInput {
		drafts, err := s.ListTasks(t.Context(), TaskFilter{PlanDoc: plan, States: []string{"draft"}})
		if err != nil {
			t.Fatal(err)
		}
		return model.TaskPublishInput{Plan: plan, SHA256: DraftTasksSHA256(drafts)}
	}
	old := read()
	title, body := model.Markdown("Two more"), model.Markdown("Do something else.")
	if err := s.Tx(t.Context(), func(tx *sql.Tx) error { setTask(t, tx, s, two, &title, nil); return nil }); err != nil {
		t.Fatal(err)
	}
	_, err := s.PublishTasks(t.Context(), "p1", old)
	wantChanged(t, "one of two retitled", err, "P1-PLAN-1")
	if got := publishState(t, s, one, two); got != "[draft draft] 0" {
		t.Errorf("after the refusal the tasks and their events are %s", got)
	}

	// The list does not show a body, so another one is no reason to refuse.
	listed := read()
	if err := s.Tx(t.Context(), func(tx *sql.Tx) error { setTask(t, tx, s, one, nil, &body); return nil }); err != nil {
		t.Fatal(err)
	}
	if got, err := s.PublishTasks(t.Context(), "p1", listed); err != nil || !slices.Equal(got, []string{one, two}) {
		t.Errorf("publish as listed = %v, %v", got, err)
	}
	if got := publishState(t, s, one, two); got != "[ready ready] 2" {
		t.Errorf("after the publish the tasks and their events are %s", got)
	}
	_, err = s.PublishTasks(t.Context(), "p1", model.TaskPublishInput{Plan: plan})
	wantChanged(t, "a plan without draft tasks", err, "P1-PLAN-1")
}

// TestPublishWaitsForAnEdit: a publish that starts while an edit is under way
// compares with what the edit leaves.
func TestPublishWaitsForAnEdit(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	_, one, _ := draftTasks(t, s)
	task, err := s.GetTask(t.Context(), one)
	if err != nil {
		t.Fatal(err)
	}
	edit, err := s.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer edit.Rollback()
	body := model.Markdown("Do something else.")
	setTask(t, edit, s, one, nil, &body)
	done := make(chan error, 1)
	go func() {
		_, err := s.PublishTasks(t.Context(), "p1", model.TaskPublishInput{Task: one, SHA256: TaskTextSHA256(*task)})
		done <- err
	}()
	waitForBlockedBackend(t, s)
	if err := edit.Commit(); err != nil {
		t.Fatal(err)
	}
	wantChanged(t, "an edit that lands first", <-done, one)
	if got := publishState(t, s, one); got != "[draft] 0" {
		t.Errorf("after the refusal the task and its events are %s", got)
	}
}
