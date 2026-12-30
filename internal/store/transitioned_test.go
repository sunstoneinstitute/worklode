package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/kg/iri"
)

// transitionRow is one state change as either log records it.
type transitionRow struct {
	Task, From, To string
	Cause          int64
	StateLogID     string
}

// transitionedEvents reads every wl:TaskTransitioned event in id order, past
// the commit horizon, with its decoded payload.
func transitionedEvents(t *testing.T, s *Store) (rows []transitionRow, payloads []map[string]any) {
	t.Helper()
	res, err := s.db.Query(`SELECT id, source, external_id, payload FROM events WHERE type = 'wl:TaskTransitioned' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	for res.Next() {
		var id int64
		var source, ext string
		var raw []byte
		if err := res.Scan(&id, &source, &ext, &raw); err != nil {
			t.Fatal(err)
		}
		var p map[string]any
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		task := p["task"].(string)
		if source != "system" || p["@type"] != "wl:TaskTransitioned" || p["@id"] != iri.CURIE(iri.Event(id)) || p["wl:subject"] != iri.CURIE(iri.Task(task)) {
			t.Errorf("event %d (%s) payload = %v", id, source, p)
		}
		var cause int64
		if _, err := fmt.Sscanf(p["prov:wasInformedBy"].(string), "wlid:event/%d", &cause); err != nil || cause >= id {
			t.Errorf("event %d informed by %v (%v), want an earlier event", id, p["prov:wasInformedBy"], err)
		}
		prefix := "wl:TaskTransitioned:" + task + ":"
		rows = append(rows, transitionRow{task, p["wl:fromState"].(string), p["wl:toState"].(string), cause, ext[len(prefix):]})
		payloads = append(payloads, p)
	}
	if err := res.Err(); err != nil {
		t.Fatal(err)
	}
	return rows, payloads
}

// checkTransitionsLogged compares the two logs: one event per state change in
// state_log, in the same order, naming the same move and cause.
func checkTransitionsLogged(t *testing.T, s *Store, atLeast int) []map[string]any {
	t.Helper()
	got, payloads := transitionedEvents(t, s)
	res, err := s.db.Query(`SELECT entity_id, change->>'old', change->>'new', event_id, id::text FROM state_log
	  WHERE entity_kind = 'task' AND change->>'field' = 'state' AND change ? 'old' ORDER BY state_log.id`)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	var want []transitionRow
	for res.Next() {
		var r transitionRow
		if err := res.Scan(&r.Task, &r.From, &r.To, &r.Cause, &r.StateLogID); err != nil {
			t.Fatal(err)
		}
		want = append(want, r)
	}
	if err := res.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) || len(want) < atLeast {
		t.Fatalf("wl:TaskTransitioned events = %v\nstate_log changes = %v\n(want at least %d)", got, want, atLeast)
	}
	return payloads
}

// TestTaskTransitionedOnEveryPath drives each family of writer that moves a
// task (WL-REQ-154).
func TestTaskTransitionedOnEveryPath(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	ctx := t.Context()
	record := func(apply func(tx *sql.Tx, eventID int64) error) {
		t.Helper()
		if _, _, err := s.RecordEvent(ctx, "cli", nextExt(t), "test.cause", nil, apply); err != nil {
			t.Fatal(err)
		}
	}

	// Creating a task is not a transition.
	task := createTask(t, s, taskTestNow, defaultTaskInput())
	checkTransitionsLogged(t, s, 0)
	if rows, _ := transitionedEvents(t, s); len(rows) != 0 {
		t.Fatalf("creating a task recorded %v", rows)
	}

	// Claim, release, claim again, expiry.
	for range 2 {
		if _, err := s.Claim(ctx, task.ID, "stig", "host:/wt", time.Minute); err != nil {
			t.Fatal(err)
		}
		if err := s.Release(ctx, task.ID, "stig"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Claim(ctx, task.ID, "stig", "host:/wt", time.Minute); err != nil {
		t.Fatal(err)
	}
	if n, err := s.ExpireLeases(ctx, time.Now().Add(time.Hour)); err != nil || n != 1 {
		t.Fatalf("ExpireLeases = %d, %v", n, err)
	}
	checkTransitionsLogged(t, s, 6)

	// Start and stop, by assignment.
	record(func(tx *sql.Tx, id int64) error {
		_, err := StartTask(tx, taskTestNow, task.ID, "stig", id)
		return err
	})
	record(func(tx *sql.Tx, id int64) error { return StopTask(tx, taskTestNow, task.ID, "stig", id) })
	// A manual move, then a delete that parks an in-progress task.
	record(func(tx *sql.Tx, id int64) error { return ManualTransition(tx, taskTestNow, task.ID, "merged", id) })
	doomed := createTask(t, s, taskTestNow, defaultTaskInput())
	walkTo(t, s, doomed.ID, "in_progress")
	record(func(tx *sql.Tx, id int64) error { return DeleteTask(tx, taskTestNow, doomed.ID, "stig", "", id) })
	checkTransitionsLogged(t, s, 11)

	// Delivery facts move the task.
	mapRepo(t, s, "horndb", "acme/app", "merged")
	landed := createTask(t, s, taskTestNow, defaultTaskInput())
	walkTo(t, s, landed.ID, "in_review")
	landCommit(t, s, landed.ID, "acme/app", "abc123")
	record(func(tx *sql.Tx, id int64) error {
		moved, err := ResolveDelivery(tx, taskTestNow, landed.ID, "acme/app", id)
		if err == nil && !moved {
			err = errors.New("delivery did not move the task")
		}
		return err
	})

	// A parent follows its children, on the child's cause.
	parent := createTask(t, s, taskTestNow, defaultTaskInput())
	a, b := createTask(t, s, taskTestNow, defaultTaskInput()), createTask(t, s, taskTestNow, defaultTaskInput())
	for _, c := range []string{a.ID, b.ID} {
		if err := addEdge(t, s, c, parent.ID, "childOf"); err != nil {
			t.Fatal(err)
		}
	}
	walkTo(t, s, a.ID, "completed")
	walkTo(t, s, b.ID, "completed")
	payloads := checkTransitionsLogged(t, s, 18)
	last := payloads[len(payloads)-1]
	if last["task"] != parent.ID || last["wl:toState"] != "completed" {
		t.Fatalf("last transition = %v, want %s completed", last, parent.ID)
	}
}

// TestTaskTransitionedSameEdgeTwice: one causing event may take a task to the
// same state twice, so the external id cannot be (task, cause, to).
func TestTaskTransitionedSameEdgeTwice(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	task := createTask(t, s, taskTestNow, defaultTaskInput())
	apply := func(tx *sql.Tx, id int64) error {
		for range 2 {
			if err := Transition(tx, taskTestNow, task.ID, "ready", "in_progress", id); err != nil {
				return err
			}
			if err := Transition(tx, taskTestNow, task.ID, "in_progress", "ready", id); err != nil {
				return err
			}
		}
		return nil
	}
	// The second delivery of the cause is a duplicate and adds nothing.
	for range 2 {
		if _, _, err := s.RecordEvent(t.Context(), "cli", "twice", "test.cause", nil, apply); err != nil {
			t.Fatal(err)
		}
	}
	if got := checkTransitionsLogged(t, s, 4); len(got) != 4 {
		t.Fatalf("got %d events, want 4", len(got))
	}
}

// TestTaskTransitionedRefused: a refused move, and a move whose transaction
// fails afterwards, leave no event.
func TestTaskTransitionedRefused(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	task := createTask(t, s, taskTestNow, defaultTaskInput())
	if err := transition(t, s, taskTestNow, task.ID, "ready", "deployed_prod"); !errors.Is(err, ErrBadTransition) {
		t.Fatalf("ready -> deployed_prod: %v", err)
	}
	boom := errors.New("boom")
	if _, _, err := s.RecordEvent(t.Context(), "cli", nextExt(t), "test.cause", nil, func(tx *sql.Tx, id int64) error {
		if err := Transition(tx, taskTestNow, task.ID, "ready", "in_progress", id); err != nil {
			return err
		}
		return boom
	}); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if rows, _ := transitionedEvents(t, s); len(rows) != 0 {
		t.Fatalf("recorded %v, want nothing", rows)
	}
}

// TestTaskTransitionedActor: who a transition is attributed to, for each way a
// cause can say it. The parent's roll-up carries the same actor as the child's
// move, which is what stops the automation engine answering itself
// (WL-REQ-1619).
func TestTaskTransitionedActor(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	if err := s.UpsertHumanActor(t.Context(), "stig", "Stig", false, "StigHub", "", nil); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name, ctxActor, source, payload, want string
	}{
		{"the request's actor", "alice", "cli", `{"task": "x"}`, "alice"},
		{"the request's actor over the payload's", "alice", "cli", `{"actor": "mallory"}`, "alice"},
		{"a service actor in the payload", "", "watcher", `{"actor": "automations"}`, "automations"},
		{"a service actor in the context", "automations", "watcher", `{}`, "automations"},
		{"a domain event's agent", "", "watcher", `{"prov:wasAssociatedWith": "wlid:agent/automations"}`, "automations"},
		{"the lease sweeper", "", "system", `{"lease": 1}`, "system"},
		{"a GitHub sender we know", "", "github", `{"sender": {"login": "stighub"}}`, "stig"},
		{"a GitHub sender we do not", "", "github", `{"sender": {"login": "some-bot"}}`, "github"},
		{"a webhook claiming an actor", "", "flux", `{"actor": "automations"}`, "flux"},
		{"an anonymous web write", "", "web", `null`, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			parent := createTask(t, s, taskTestNow, defaultTaskInput())
			child := createTask(t, s, taskTestNow, defaultTaskInput())
			if err := addEdge(t, s, child.ID, parent.ID, "childOf"); err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			if c.ctxActor != "" {
				ctx = WithActor(ctx, c.ctxActor)
			}
			move := func(tx *sql.Tx, id int64) error {
				return Transition(tx, taskTestNow, child.ID, "ready", "completed", id)
			}
			if _, _, err := s.RecordEvent(ctx, c.source, nextExt(t), "test.cause", []byte(c.payload), move); err != nil {
				t.Fatal(err)
			}
			_, payloads := transitionedEvents(t, s)
			for i, task := range []string{child.ID, parent.ID} {
				p := payloads[len(payloads)-2+i]
				var want any
				if c.want != "" {
					want = "wlid:agent/" + c.want
				}
				if p["task"] != task || p["prov:wasAssociatedWith"] != want {
					t.Errorf("%s: %v moved by %v, want %s by %v", c.name, p["task"], p["prov:wasAssociatedWith"], task, want)
				}
			}
		})
	}
}

// TestTransactionActorDoesNotLeak: the actor is dropped with its transaction,
// though the pooled connection lives on.
func TestTransactionActorDoesNotLeak(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	s.db.SetMaxOpenConns(1)
	task := createTask(t, s, taskTestNow, defaultTaskInput())
	move := func(ctx context.Context, from, to string) {
		t.Helper()
		if _, _, err := s.RecordEventWithID(ctx, "web", nextExt(t), "test.cause",
			func(int64) ([]byte, error) { return []byte(`{}`), nil },
			func(tx *sql.Tx, id int64) error { return Transition(tx, taskTestNow, task.ID, from, to, id) }); err != nil {
			t.Fatal(err)
		}
	}
	move(WithActor(t.Context(), "alice"), "ready", "in_progress")
	move(t.Context(), "in_progress", "ready")
	_, payloads := transitionedEvents(t, s)
	if a, b := payloads[0]["prov:wasAssociatedWith"], payloads[1]["prov:wasAssociatedWith"]; a != "wlid:agent/alice" || b != nil {
		t.Fatalf("actors = %v, %v; want alice then nobody", a, b)
	}
}
