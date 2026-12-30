package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/workflow"
)

func latestTransitioned(t *testing.T, s *Store, taskID string) Event {
	t.Helper()
	ev, err := scanEvent(s.db.QueryRow(`SELECT `+eventColumns+` FROM events
		WHERE type = 'wl:TaskTransitioned' AND payload->>'task' = $1 ORDER BY id DESC LIMIT 1`, taskID))
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

// automate gives the project a single automation from one state to another, as
// if it had been there all along: no event says when it was written.
func automate(t *testing.T, s *Store, from, to string) model.Automation {
	t.Helper()
	a := model.Automation{Name: "a", On: model.AutomationTrigger{To: from}, Then: model.AutomationThen{To: to}}
	raw, err := json.Marshal(model.ProjectWorkflows{Default: workflow.DefaultName, Automations: []model.Automation{a}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE projects SET workflows = $1 WHERE id = 'horndb'`, raw); err != nil {
		t.Fatal(err)
	}
	return a
}

// moveByAutomation answers the event that last moved the task, for an
// automation that is in force.
func moveByAutomation(t *testing.T, s *Store, trigger Event, taskID, from, to string) error {
	t.Helper()
	return moveBy(t, s, trigger, automate(t, s, from, to), taskID)
}

func moveBy(t *testing.T, s *Store, trigger Event, a model.Automation, taskID string) error {
	t.Helper()
	_, _, err := s.RecordEvent(t.Context(), "watcher", nextExt(t), "wl:AutomationFired", nil,
		func(tx *sql.Tx, eventID int64) error {
			return MoveByAutomation(tx, taskTestNow, trigger, a, taskID, a.On.To, a.Then.To, eventID)
		})
	return err
}

// TestMoveByAutomationEndsTheLease: a move that takes the task out of work
// ends its lease in the same transaction (WL-REQ-136); one that does not keeps
// it.
func TestMoveByAutomationEndsTheLease(t *testing.T) {
	t.Parallel()
	for to, leased := range map[string]bool{
		"merged": false, "completed": false, "abandoned": false, "ready": false, "in_review": true,
	} {
		t.Run(to, func(t *testing.T) {
			t.Parallel()
			s := openTaskStore(t)
			task := createTask(t, s, taskTestNow, defaultTaskInput())
			if _, err := s.Claim(t.Context(), task.ID, "stig", "host:/wt", 0); err != nil {
				t.Fatal(err)
			}
			if err := moveByAutomation(t, s, latestTransitioned(t, s, task.ID), task.ID, "in_progress", to); err != nil {
				t.Fatal(err)
			}
			if got := stateOf(t, s, task.ID); got != to {
				t.Errorf("task is %s, want %s", got, to)
			}
			_, err := s.ActiveLease(t.Context(), task.ID)
			if leased && err != nil || !leased && !errors.Is(err, ErrNotFound) {
				t.Errorf("active lease: %v, want one: %v", err, leased)
			}
		})
	}
}

// TestMoveByAutomationReopen: a reopen voids the delivery, so the next push
// does not put the task straight back.
func TestMoveByAutomationReopen(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	task := createTask(t, s, taskTestNow, defaultTaskInput())
	walkTo(t, s, task.ID, "merged")
	if err := s.Tx(t.Context(), func(tx *sql.Tx) error {
		return InsertTaskCommit(tx, TaskCommit{TaskID: task.ID, Repo: "o/r", SHA: "abc", Source: "local_merge", SeenAt: taskTestNow})
	}); err != nil {
		t.Fatal(err)
	}
	if err := moveByAutomation(t, s, latestTransitioned(t, s, task.ID), task.ID, "merged", "ready"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM task_commits WHERE task_id = $1`, task.ID).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d commits still attributed (%v), want 0", n, err)
	}
}

// TestMoveByAutomationRefused: the moves the guard alone would let through.
// Nothing of a refused firing is kept.
func TestMoveByAutomationRefused(t *testing.T) {
	t.Parallel()
	parent := func(t *testing.T, s *Store, id string) {
		if err := addEdge(t, s, createTask(t, s, taskTestNow, defaultTaskInput()).ID, id, "childOf"); err != nil {
			t.Fatal(err)
		}
	}
	ofKind := func(kind string) func(*testing.T, *Store, string) {
		return func(t *testing.T, s *Store, id string) {
			setAssignee(t, s, id)
			if _, err := s.db.Exec(`UPDATE tasks SET kind = $2 WHERE id = $1`, id, kind); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, tc := range map[string]struct {
		at, to, want string
		setup        func(*testing.T, *Store, string)
	}{
		"parent completed":     {"in_progress", "completed", "has children", parent},
		"parent stopped":       {"in_progress", "ready", "has children", parent},
		"nobody to work on it": {"ready", "in_progress", "has no assignee", func(*testing.T, *Store, string) {}},
		"nobody left on it":    {"in_review", "in_progress", "nobody has claimed it", func(*testing.T, *Store, string) {}},
		"rework of a decision": {"in_review", "in_progress", "is a decision", ofKind("decision")},
		"rework of a blocked task": {"in_review", "in_progress", "is blocked", func(t *testing.T, s *Store, id string) {
			setAssignee(t, s, id)
			if err := addEdge(t, s, id, createTask(t, s, taskTestNow, defaultTaskInput()).ID, "buildDependsOn"); err != nil {
				t.Fatal(err)
			}
		}},
		"decision started": {"ready", "in_progress", "is a decision", ofKind("decision")},
		"rally started":    {"ready", "in_progress", "is a rally", ofKind("rally")},
		"blocked task started": {"ready", "in_progress", "is blocked", func(t *testing.T, s *Store, id string) {
			setAssignee(t, s, id)
			if err := addEdge(t, s, id, createTask(t, s, taskTestNow, defaultTaskInput()).ID, "buildDependsOn"); err != nil {
				t.Fatal(err)
			}
		}},
		"open change review completed": {"in_review", "completed", "open change review", func(t *testing.T, s *Store, id string) {
			_, _, err := s.RecordEvent(t.Context(), "cli", nextExt(t), "review.opened", nil, func(tx *sql.Tx, eventID int64) error {
				_, err := OpenReview(tx, taskTestNow, model.OpenReviewInput{Task: id, BaseRef: strings.Repeat("a", 40)}, "stig", eventID)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := openTaskStore(t)
			task := createTask(t, s, taskTestNow, defaultTaskInput())
			if tc.at == "ready" { // so that an event put it there
				walkTo(t, s, task.ID, "in_progress")
				if err := transition(t, s, taskTestNow, task.ID, "in_progress", "ready"); err != nil {
					t.Fatal(err)
				}
			}
			walkTo(t, s, task.ID, tc.at)
			trigger := latestTransitioned(t, s, task.ID)
			tc.setup(t, s, task.ID)
			err := moveByAutomation(t, s, trigger, task.ID, tc.at, tc.to)
			if !errors.Is(err, ErrBadTransition) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want ErrBadTransition saying %q", err, tc.want)
			}
			var fired int
			if err := s.db.QueryRow(`SELECT count(*) FROM events WHERE type = 'wl:AutomationFired'`).Scan(&fired); err != nil {
				t.Fatal(err)
			}
			if got := stateOf(t, s, task.ID); got != tc.at || fired != 0 {
				t.Errorf("task is %s with %d firings recorded, want %s and none", got, fired, tc.at)
			}
		})
	}
}

func setAssignee(t *testing.T, s *Store, id string) {
	t.Helper()
	if _, err := s.db.Exec(`UPDATE tasks SET assignee = 'stig' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
}

// TestMoveByAutomationStartsAnAssignedTask: the assignee can put back the task
// an automation started.
func TestMoveByAutomationStartsAnAssignedTask(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	task := createTask(t, s, taskTestNow, defaultTaskInput())
	setAssignee(t, s, task.ID)
	walkTo(t, s, task.ID, "in_progress")
	if err := transition(t, s, taskTestNow, task.ID, "in_progress", "ready"); err != nil {
		t.Fatal(err)
	}
	if err := moveByAutomation(t, s, latestTransitioned(t, s, task.ID), task.ID, "ready", "in_progress"); err != nil {
		t.Fatal(err)
	}
	_, _, err := s.RecordEvent(t.Context(), "cli", nextExt(t), "task.stopped", nil, func(tx *sql.Tx, eventID int64) error {
		return StopTask(tx, taskTestNow, task.ID, "stig", eventID)
	})
	if err != nil || stateOf(t, s, task.ID) != "ready" {
		t.Errorf("stop = %v, task is %s", err, stateOf(t, s, task.ID))
	}
}

// TestMoveByAutomationReturnsHeldWork: a task goes back from review to whoever
// has it, by claim or as its assignee, and the claim holds on.
func TestMoveByAutomationReturnsHeldWork(t *testing.T) {
	t.Parallel()
	for _, held := range []string{"claim", "assignee"} {
		t.Run(held, func(t *testing.T) {
			t.Parallel()
			s := openTaskStore(t)
			task := createTask(t, s, taskTestNow, defaultTaskInput())
			if held == "claim" {
				if _, err := s.Claim(t.Context(), task.ID, "stig", "host:/wt", 0); err != nil {
					t.Fatal(err)
				}
				if err := transition(t, s, taskTestNow, task.ID, "in_progress", "in_review"); err != nil {
					t.Fatal(err)
				}
			} else {
				walkTo(t, s, task.ID, "in_review")
				setAssignee(t, s, task.ID)
			}
			if err := moveByAutomation(t, s, latestTransitioned(t, s, task.ID), task.ID, "in_review", "in_progress"); err != nil {
				t.Fatal(err)
			}
			if _, err := s.ActiveLease(t.Context(), task.ID); (err == nil) != (held == "claim") {
				t.Errorf("active lease: %v", err)
			}
		})
	}
}

// TestMoveByAutomationLeaseAsByHand: a delivery state ends the lease a merge
// webhook left open, as `lode task set state` does.
func TestMoveByAutomationLeaseAsByHand(t *testing.T) {
	t.Parallel()
	for _, to := range model.SettableTaskStates[1:] {
		t.Run(to, func(t *testing.T) {
			t.Parallel()
			s := openTaskStore(t)
			task := createTask(t, s, taskTestNow, defaultTaskInput())
			if _, err := s.Claim(t.Context(), task.ID, "stig", "host:/wt", 0); err != nil {
				t.Fatal(err)
			}
			if err := transition(t, s, taskTestNow, task.ID, "in_progress", "merged"); err != nil {
				t.Fatal(err)
			}
			if err := moveByAutomation(t, s, latestTransitioned(t, s, task.ID), task.ID, "merged", to); err != nil {
				t.Fatal(err)
			}
			if _, err := s.ActiveLease(t.Context(), task.ID); !errors.Is(err, ErrNotFound) {
				t.Errorf("active lease: %v, want none", err)
			}
		})
	}
}

// TestMoveByAutomationNotInForce: an automation the pass read does not act once
// it, or one before it, has been removed or edited. One written since does not
// matter.
func TestMoveByAutomationNotInForce(t *testing.T) {
	t.Parallel()
	auto := func(name, prompt string) model.Automation {
		return model.Automation{Name: name, On: model.AutomationTrigger{To: "merged"}, Prompt: prompt, Then: model.AutomationThen{To: "released"}}
	}
	first, a, last := auto("first", "Is it Friday?"), auto("a", ""), auto("last", "")
	for name, tc := range map[string]struct {
		now  []model.Automation
		want error
	}{
		"removed":               {[]model.Automation{first, last}, ErrAutomationChanged},
		"edited":                {[]model.Automation{first, auto("a", "Is it done?"), last}, ErrAutomationChanged},
		"the one before edited": {[]model.Automation{auto("first", "Is it Monday?"), a, last}, ErrAutomationChanged},
		"nothing left":          {nil, ErrAutomationChanged},
		"the one after edited":  {[]model.Automation{first, a, auto("last", "Is it done?")}, nil},
		"another in front":      {[]model.Automation{auto("new", ""), first, a, last}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := openTaskStore(t)
			set := func(list []model.Automation) {
				setWorkflows(t, s, "horndb", model.ProjectWorkflows{Default: workflow.DefaultName, Automations: list})
			}
			set([]model.Automation{first, a, last})
			task := createTask(t, s, taskTestNow, defaultTaskInput())
			walkTo(t, s, task.ID, "merged")
			set(tc.now)
			if err := moveBy(t, s, latestTransitioned(t, s, task.ID), a, task.ID); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
			want := "released"
			if tc.want != nil {
				want = "merged"
			}
			if got := stateOf(t, s, task.ID); got != want {
				t.Errorf("task is %s, want %s", got, want)
			}
		})
	}
}

// TestUnchangedSince: the list ends where it stopped being what it was.
func TestUnchangedSince(t *testing.T) {
	t.Parallel()
	named := func(names string) (list []model.Automation) {
		for _, n := range strings.Fields(names) {
			name, prompt, _ := strings.Cut(n, "/")
			list = append(list, model.Automation{Name: name, Prompt: prompt})
		}
		return list
	}
	for _, tc := range []struct {
		then, now, want string
		changed         bool
	}{
		{"a b c", "a b c", "a b c", false},
		{"a b c", "x a y b c z", "a b c", false},
		{"a b c", "a/edited b c", "", true},
		{"a b c", "a b/edited c", "a", true},
		{"a b c", "a c", "a", true},
		{"a b c", "a b", "a b", true},
		{"a b c", "b a c", "", true},
		{"a b c", "a c b", "a", true},
		{"a b c", "", "", true},
		{"", "a", "", false},
	} {
		got, changed := unchangedSince(named(tc.then), named(tc.now))
		var names []string
		for _, a := range got {
			names = append(names, a.Name)
		}
		if strings.Join(names, " ") != tc.want || changed != tc.changed {
			t.Errorf("%q, now %q: %q %v, want %q %v", tc.then, tc.now, names, changed, tc.want, tc.changed)
		}
	}
}

// TestMoveByAutomationRace: a person reopens the task while the firing waits
// for its row. The firing sees the reopen and gives way.
func TestMoveByAutomationRace(t *testing.T) {
	s := openTaskStore(t)
	task := createTask(t, s, taskTestNow, defaultTaskInput())
	walkTo(t, s, task.ID, "merged")
	trigger, ev := latestTransitioned(t, s, task.ID), eventFor(t, s)
	a := automate(t, s, "merged", "released")
	err := raceSecond(t, s,
		func(tx *sql.Tx) error { return Transition(tx, taskTestNow, task.ID, "merged", "ready", ev) },
		func() error { return moveBy(t, s, trigger, a, task.ID) })
	if !errors.Is(err, ErrTaskMoved) {
		t.Errorf("err = %v, want ErrTaskMoved", err)
	}
	if got := stateOf(t, s, task.ID); got != "ready" {
		t.Errorf("task is %s, want ready", got)
	}
}

// TestAutomationFacts: what a pass sees, and which automations it sees for an
// event older than the project's last write of them.
func TestAutomationFacts(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	in := defaultTaskInput()
	in.Title, in.Body = "the title", "the body"
	task := createTask(t, s, taskTestNow, in)
	walkTo(t, s, task.ID, "merged")
	early := latestTransitioned(t, s, task.ID).ID

	list, _, _, err := s.AutomationFacts(t.Context(), task.ID, early)
	if err != nil || len(list) != 0 {
		t.Fatalf("no workflows chosen: %v, %v", list, err)
	}

	on := func(name, to string) model.Automation {
		return model.Automation{Name: name, On: model.AutomationTrigger{To: "merged"}, Then: model.AutomationThen{To: to}}
	}
	names := func(event int64) string {
		t.Helper()
		list, _, _, err := s.AutomationFacts(t.Context(), task.ID, event)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, a := range list {
			out = append(out, a.Name)
		}
		return strings.Join(out, " ")
	}
	pw := model.ProjectWorkflows{Default: "w", Workflows: map[string]model.Workflow{
		"w": {States: append(coreAnd(), "released")}}, Automations: []model.Automation{on("a", "released"), on("b", "ready")}}
	setWorkflows(t, s, "horndb", pw)
	if got := names(early); got != "" {
		t.Errorf("an event before the first write sees %q, want nothing", got)
	}
	middle := eventFor(t, s)
	if got := names(middle); got != "a b" {
		t.Errorf("an event after the write sees %q, want a b", got)
	}
	// b changes, c is new, a stays; a later write changes nothing about it.
	pw.Automations = []model.Automation{on("c", "ready"), on("b", "released"), on("a", "released")}
	setWorkflows(t, s, "horndb", pw)
	setWorkflows(t, s, "horndb", pw)
	if got := names(middle); got != "a" {
		t.Errorf("an event between the writes sees %q, want a", got)
	}
	if got := names(eventFor(t, s)); got != "c b a" {
		t.Errorf("an event after both sees %q, want c b a", got)
	}

	_, _, f, err := s.AutomationFacts(t.Context(), task.ID, middle)
	if err != nil {
		t.Fatal(err)
	}
	if f.ID != task.ID || f.Title != "the title" || strings.TrimSpace(f.Body) != "the body" || f.Kind != "feature" || f.State != "merged" || f.Workflow != "w" {
		t.Errorf("facts = %+v", f)
	}
	if len(f.StateLog) != 4 || f.StateLog[0].From != "in_review" || f.StateLog[0].To != "merged" || f.StateLog[3].To != "ready" || f.StateLog[3].From != "" {
		t.Errorf("state log = %+v, want newest first from creation", f.StateLog)
	}
	if err := setTaskWorkflow(t, s, task.ID, workflow.DefaultName); err != nil {
		t.Fatal(err)
	}
	if _, _, f, _ = s.AutomationFacts(t.Context(), task.ID, middle); f.Workflow != workflow.DefaultName {
		t.Errorf("workflow = %q, want the task's own", f.Workflow)
	}

	if _, err := s.db.Exec(`UPDATE tasks SET deleted_at = now() WHERE id = $1`, task.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{task.ID, "HDB-999"} {
		if list, _, _, err := s.AutomationFacts(t.Context(), id, middle); err != nil || len(list) != 0 {
			t.Errorf("task %s deleted or missing: %v, %v", id, list, err)
		}
	}
}
