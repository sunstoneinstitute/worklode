package store

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"
)

// TestTaskSessionWindows: a session's time is cut between the tasks whose
// leases it is registered on, with no overlap (WL-REQ-1730).
func TestTaskSessionWindows(t *testing.T) {
	t.Parallel()
	s, _ := openLeaseStore(t)
	at := func(m int) time.Time { return leaseTestNow.Add(time.Duration(m) * time.Minute) }
	task := func() string { return createTask(t, s, leaseTestNow, defaultTaskInput()).ID }
	a, b := task(), task()

	// lease inserts a lease held over [from, to) minutes (to < 0: still held)
	// and registers session on it at minute started.
	lease := func(taskID, session string, from, started, to int) {
		t.Helper()
		var released *time.Time
		if to >= 0 {
			r := at(to)
			released = &r
		}
		var id int64
		if err := s.db.QueryRow(
			`INSERT INTO leases (task_id, actor_id, worktree, acquired_at, expires_at, released_at)
			 VALUES ($1, 'stig', $2, $3, $3, $4) RETURNING id`,
			taskID, fmt.Sprintf("host:/%s-%d", taskID, from), at(from), released).Scan(&id); err != nil {
			t.Fatalf("insert lease: %v", err)
		}
		if _, err := s.db.Exec(
			`INSERT INTO agent_sessions (lease_id, agent, external_session_id, started_at, last_seen_at)
			 VALUES ($1, 'claude-code', $2, $3, $3)`, id, session, at(started)); err != nil {
			t.Fatalf("insert session: %v", err)
		}
	}
	// A holds s1 from 0 to 60. B claims at 10 and registers s1 at 20.
	lease(a, "s1", 0, 1, 60)
	lease(b, "s1", 10, 20, 30)
	// A second, held lease of A with another session.
	lease(a, "s2", 70, 72, -1)

	spans := func(taskID string) []string {
		t.Helper()
		ws, err := s.TaskSessionWindows(t.Context(), taskID)
		if err != nil {
			t.Fatalf("TaskSessionWindows: %v", err)
		}
		var out []string
		for _, w := range ws {
			to := "open"
			if !w.To.IsZero() {
				to = fmt.Sprint(int(w.To.Sub(leaseTestNow).Minutes()))
			}
			if w.Actor != "stig" || w.Agent != "claude-code" {
				t.Errorf("window %+v: wrong actor or agent", w)
			}
			out = append(out, fmt.Sprintf("%s %d-%s", w.Session, int(w.From.Sub(leaseTestNow).Minutes()), to))
		}
		return out
	}
	// B's session started at 20, so until then A's, which started at 1, wins.
	wantA := []string{"s1 0-1", "s1 1-10", "s1 10-20", "s1 30-60", "s2 70-72", "s2 72-open"}
	if got := spans(a); !slices.Equal(got, wantA) {
		t.Errorf("A = %q, want %q", got, wantA)
	}
	if got, want := spans(b), []string{"s1 20-30"}; !slices.Equal(got, want) {
		t.Errorf("B = %q, want %q", got, want)
	}
	if got := spans(task()); got != nil {
		t.Errorf("a task with no lease = %q", got)
	}

	// By session, the same spans with no task named, in order and each with
	// the registration that owns it.
	byTask := map[string][]SessionWindow{}
	for _, taskID := range []string{a, b} {
		ws, err := s.TaskSessionWindows(t.Context(), taskID)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range ws {
			byTask[w.Session] = append(byTask[w.Session], w)
		}
	}
	for _, ws := range byTask {
		slices.SortFunc(ws, func(a, b SessionWindow) int { return a.From.Compare(b.From) })
	}
	bySession, err := s.SessionWindows(t.Context(), []string{"s1", "s2", "unknown"})
	if err != nil {
		t.Fatal(err)
	}
	if !maps.EqualFunc(bySession, byTask, slices.Equal) || len(bySession["s1"]) != 5 {
		t.Errorf("SessionWindows = %+v, want what the tasks have: %+v", bySession, byTask)
	}
}
