package store

import (
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func TestNextAttemptOpensEverything(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	task := f.task()
	r := f.start(nil)
	n := f.mustNext(r)

	a := n.Attempt
	if a.Task != task.ID || a.State != model.AttemptWorking || a.Repo != "sunstone/horndb" ||
		a.Branch != task.Branch || a.Worktree != fmt.Sprintf("run-%d/%s", r.ID, task.ID) || a.TaskTitle != task.Title || a.LeaseLost {
		t.Errorf("attempt = %+v", a)
	}
	if n.Agent.Purpose != model.AgentBuild || n.Agent.ReservedMicros != 10*usd || n.Agent.EndedAt != nil {
		t.Errorf("agent = %+v", n.Agent)
	}
	mustState(t, f.s, task.ID, "in_progress")
	lease, err := f.s.ActiveLease(t.Context(), task.ID)
	if err != nil || lease.ActorID != SandboxActor || !lease.ExpiresAt.Equal(f.now.Add(2*time.Hour)) {
		t.Errorf("lease = %+v, %v", lease, err)
	}
	actor, bound, err := f.s.Authenticate(t.Context(), n.TaskToken)
	if err != nil || actor.ID != SandboxActor || actor.Admin || actor.Kind != "agent" || bound != task.ID {
		t.Errorf("token authenticates as %+v bound to %q, %v", actor, bound, err)
	}
	var about string
	if err := f.s.db.QueryRow(`SELECT description FROM tokens WHERE task_id = $1`, task.ID).Scan(&about); err != nil ||
		about != fmt.Sprintf("run %d, attempt %d, started by stig", r.ID, a.ID) {
		t.Errorf("the token is described as %q, %v", about, err)
	}
	got := f.run(r.ID)
	if got.ReservedMicros != 10*usd || got.SpentMicros != 0 || len(got.Attempts) != 1 || len(got.Attempts[0].Agents) != 1 {
		t.Errorf("run = %+v", got)
	}
}

func TestNextAttemptRanksLikeWorkNext(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	for _, p := range []string{"low", "critical", "medium", "high"} {
		in := defaultTaskInput()
		in.Priority = p
		createTask(t, f.s, leaseTestNow, in)
	}
	frontier, _, err := f.s.Frontier(t.Context(), "horndb")
	if err != nil {
		t.Fatal(err)
	}
	r := f.start(nil)
	for _, want := range frontier {
		if n := f.mustNext(r); n.Attempt.Task != want.ID {
			t.Errorf("next = %s, want %s (%s)", n.Attempt.Task, want.ID, want.Priority)
		}
	}
}

func TestNextAttemptRepeats(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.task()
	f.task()
	r := f.start(nil)
	in := model.NextAttemptInput{Epoch: 1, RequestID: "same"}
	ask := func() *model.NextAttemptResponse {
		t.Helper()
		out, err := f.s.NextAttempt(t.Context(), r.ID, in)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	first, second := ask(), ask()
	if second.Attempt.ID != first.Attempt.ID || second.Agent.ID != first.Agent.ID {
		t.Fatalf("a repeat returned attempt %d agent %d, want %d and %d",
			second.Attempt.ID, second.Agent.ID, first.Attempt.ID, first.Agent.ID)
	}
	if _, _, err := f.s.Authenticate(t.Context(), first.TaskToken); !errors.Is(err, ErrNotFound) {
		t.Errorf("the first token still works: %v", err)
	}
	if _, _, err := f.s.Authenticate(t.Context(), second.TaskToken); err != nil {
		t.Errorf("the second token: %v", err)
	}
	if got := f.run(r.ID); got.ReservedMicros != 10*usd || len(got.Attempts) != 1 {
		t.Errorf("a repeat reserved money twice: %+v", got)
	}

	// An agent that has ended is returned as it ended, without a token.
	f.settle(r, first.Agent.ID, usd, model.AgentDone)
	if out := ask(); out.TaskToken != "" || out.Agent.Outcome != model.AgentDone {
		t.Errorf("repeat after the agent ended = %+v", out)
	}

	// After a stop, a repeat must not start anything.
	in.RequestID = "other"
	ask()
	if _, err := f.s.EndRun(t.Context(), r.ID, "stig", model.EndRunInput{}); err != nil {
		t.Fatal(err)
	}
	if out := ask(); out.TaskToken != "" || out.Reason != model.NoAttemptNotActive {
		t.Errorf("repeat after a stop = %+v, want not-active and no token", out)
	}
}

func TestNextAttemptRace(t *testing.T) {
	t.Parallel()
	for name, same := range map[string]bool{"own request ids": false, "one request id": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRunFixture(t)
			task := f.task()
			r := f.start(func(l *model.RunLimits) { l.MaxAgents = 20 })
			const n = 20
			out := make([]*model.NextAttemptResponse, n)
			errs := make([]error, n)
			var wg sync.WaitGroup
			for i := range n {
				id := "one"
				if !same {
					id = fmt.Sprint(i)
				}
				wg.Go(func() {
					out[i], errs[i] = f.s.NextAttempt(t.Context(), r.ID, model.NextAttemptInput{Epoch: 1, RequestID: id})
				})
			}
			wg.Wait()
			got := 0
			for i := range n {
				switch {
				case errs[i] != nil:
					t.Errorf("caller %d: %v", i, errs[i])
				case out[i].Attempt != nil:
					got++
				case out[i].Reason != model.NoAttemptNoneReady:
					t.Errorf("caller %d: reason %q", i, out[i].Reason)
				}
			}
			want := 1
			if same {
				want = n
			}
			if got != want {
				t.Errorf("%d callers got the task, want %d", got, want)
			}
			if active, total := countLeases(t, f.s, task.ID); active != 1 || total != 1 {
				t.Errorf("leases: %d active of %d, want 1 of 1", active, total)
			}
			if a := f.count(`SELECT count(*) FROM run_agents`); a != 1 {
				t.Errorf("%d agents, want 1", a)
			}
			if live := f.count(`SELECT count(*) FROM tokens WHERE revoked_at IS NULL`); live != 1 {
				t.Errorf("%d live tokens, want 1", live)
			}
		})
	}
}

// TestNextAttemptAgainstPeople lets people claim the same tasks at the same
// moment. Whoever wins, a task has one holder.
func TestNextAttemptAgainstPeople(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	var ids []string
	for range 8 {
		ids = append(ids, f.task().ID)
	}
	r := f.start(func(l *model.RunLimits) { l.MaxAgents = 20; l.BudgetMicros = 1000 * usd })
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Go(func() {
			if _, err := f.s.Claim(t.Context(), id, "stig", "w-"+id, 0); err != nil &&
				!errors.Is(err, ErrLeased) && !errors.Is(err, ErrBadTransition) {
				t.Errorf("claim %s: %v", id, err)
			}
		})
		wg.Go(func() {
			if _, err := f.s.NextAttempt(t.Context(), r.ID,
				model.NextAttemptInput{Epoch: 1, RequestID: fmt.Sprint(i)}); err != nil {
				t.Errorf("next: %v", err)
			}
		})
	}
	wg.Wait()
	for _, id := range ids {
		if active, total := countLeases(t, f.s, id); active != 1 || total != 1 {
			t.Errorf("%s has %d active leases of %d, want 1 of 1", id, active, total)
		}
	}
}

// TestNextAttemptSkipsWhatItCannotClaim: one task that cannot be claimed
// does not stop the run. It leaves no trace of the try.
func TestNextAttemptSkipsWhatItCannotClaim(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	first, second, third := f.task(), f.task(), f.task()
	r := f.start(nil)
	if n := f.mustNext(r); n.Attempt.Task != first.ID {
		t.Fatalf("the first task is %s", n.Attempt.Task)
	}
	// Every run claims as one actor, which can hold a worktree name once.
	f.exec(`UPDATE leases SET worktree = $1 WHERE task_id = $2`, fmt.Sprintf("run-%d/%s", r.ID, second.ID), first.ID)
	if n := f.mustNext(r); n.Attempt.Task != third.ID {
		t.Errorf("the next task is %s, want %s", n.Attempt.Task, third.ID)
	}
	mustState(t, f.s, second.ID, "ready")
	if n := f.count(`SELECT count(*) FROM state_log WHERE entity_id = $1 AND change->>'new' = 'in_progress'`, second.ID); n != 0 {
		t.Errorf("%d state changes of %s are left", n, second.ID)
	}
	if n := f.next(r); n.Reason != model.NoAttemptNoneReady {
		t.Errorf("next = %+v, want %s", n, model.NoAttemptNoneReady)
	}
	if got := f.run(r.ID); got.ReservedMicros != 2*r.Limits.TaskMicros {
		t.Errorf("%d reserved, want two tasks' worth", got.ReservedMicros)
	}
}

// TestStopRacesNext is contract point 5: once the stop has returned, nothing
// new exists, however many starts were on their way.
func TestStopRacesNext(t *testing.T) {
	t.Parallel()
	for range 5 {
		f := newRunFixture(t)
		for range 12 {
			f.task()
		}
		r := f.start(func(l *model.RunLimits) { l.MaxAgents = 20; l.BudgetMicros = 1000 * usd })
		var wg sync.WaitGroup
		for i := range 12 {
			wg.Go(func() {
				if _, err := f.s.NextAttempt(t.Context(), r.ID,
					model.NextAttemptInput{Epoch: 1, RequestID: fmt.Sprint(i)}); err != nil {
					t.Errorf("next: %v", err)
				}
			})
		}
		atStop := -1
		wg.Go(func() {
			time.Sleep(time.Duration(rand.IntN(20)) * time.Millisecond)
			if _, err := f.s.EndRun(t.Context(), r.ID, "stig", model.EndRunInput{}); err != nil {
				t.Errorf("stop: %v", err)
			}
			atStop = f.count(`SELECT count(*) FROM run_agents`)
		})
		wg.Wait()
		if n := f.count(`SELECT count(*) FROM run_agents`); n != atStop {
			t.Fatalf("%d agents exist, %d when the stop returned", n, atStop)
		}
		if out := f.next(r); out.Reason != model.NoAttemptNotActive {
			t.Fatalf("next after stop = %+v", out)
		}
	}
}

func TestRunMoneyShortByOne(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.task()
	f.task()
	r := f.start(func(l *model.RunLimits) { l.BudgetMicros = 15 * usd; l.TaskMicros = 10 * usd })
	first := f.mustNext(r)

	// 5 USD are left, exactly half of what one task may cost.
	f.exec(`UPDATE runs SET overspent_micros = 1 WHERE id = $1`, r.ID)
	if n := f.next(r); n.Reason != model.NoAttemptBudget {
		t.Fatalf("one micro short: %+v, want budget", n)
	}
	f.exec(`UPDATE runs SET overspent_micros = 0 WHERE id = $1`, r.ID)
	second := f.mustNext(r)
	if second.Agent.ReservedMicros != 5*usd {
		t.Errorf("reserved %d, want what the run has left, %d", second.Agent.ReservedMicros, 5*usd)
	}
	if n := f.next(r); n.Reason != model.NoAttemptBudget {
		t.Errorf("nothing left: %+v, want budget", n)
	}

	// The first agent leaves its task one micro short of a repair, which needs
	// 1 USD.
	f.settle(r, first.Agent.ID, 9*usd+1, model.AgentDone)
	in := model.StartAgentInput{Epoch: 1, RequestID: "repair", Purpose: model.AgentRepair}
	out, err := f.s.StartAgent(t.Context(), r.ID, first.Attempt.ID, in)
	if err != nil || out.Reason != model.NoAttemptBudget {
		t.Errorf("repair one micro short = %+v, %v, want budget", out, err)
	}
	f.exec(`UPDATE run_attempts SET spent_micros = spent_micros - 1 WHERE id = $1`, first.Attempt.ID)
	f.exec(`UPDATE runs SET spent_micros = spent_micros - 1 WHERE id = $1`, r.ID)
	if out, err = f.s.StartAgent(t.Context(), r.ID, first.Attempt.ID, in); err != nil ||
		out.Agent == nil || out.Agent.ReservedMicros != 1*usd {
		t.Errorf("repair with just enough = %+v, %v", out, err)
	}

	// The same floor holds for what the run has left: the task has 5 USD, the
	// run 1 USD less one micro.
	f.settle(r, out.Agent.ID, 0, model.AgentDone)
	f.settle(r, second.Agent.ID, 0, model.AgentCrashed)
	f.exec(`UPDATE runs SET overspent_micros = 5000001 WHERE id = $1`, r.ID)
	resume := model.StartAgentInput{Epoch: 1, RequestID: "resume", Purpose: model.AgentResume}
	if out, err := f.s.StartAgent(t.Context(), r.ID, second.Attempt.ID, resume); err != nil || out.Reason != model.NoAttemptBudget {
		t.Errorf("resume with the run one micro short = %+v, %v, want budget", out, err)
	}
	f.exec(`UPDATE runs SET overspent_micros = 5000000 WHERE id = $1`, r.ID)
	if out, err := f.s.StartAgent(t.Context(), r.ID, second.Attempt.ID, resume); err != nil ||
		out.Agent == nil || out.Agent.ReservedMicros != 1*usd {
		t.Errorf("resume with the run's last USD = %+v, %v", out, err)
	}
}

// TestRunBudgetConstraint proves the schema refuses what the code should
// never try.
func TestRunBudgetConstraint(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.task()
	r := f.start(nil)
	n := f.mustNext(r)
	for constraint, q := range map[string]string{
		"runs_within_budget":            `UPDATE runs SET spent_micros = budget_micros - reserved_micros + 1`,
		"run_attempts_within_budget":    `UPDATE run_attempts SET spent_micros = budget_micros - reserved_micros + 1`,
		"run_agents_within_reservation": `UPDATE run_agents SET spent_micros = reserved_micros + 1`,
		"runs_time_check":               `UPDATE runs SET expires_at = created_at + interval '24 hours 1 second'`,
		"run_attempts_settled_check":    `UPDATE run_attempts SET state = 'landed', ended_at = now()`,
	} {
		if _, err := f.s.db.ExecContext(t.Context(), q); !isCheckViolationOn(err, constraint) {
			t.Errorf("%s: %v, want a violation of %s", q, err, constraint)
		}
	}
	for constraint, q := range map[string]string{
		"run_agents_one_open": `INSERT INTO run_agents (attempt_id, request_id, purpose, reserved_micros, token_hash, started_at)
		                        SELECT attempt_id, 'x', purpose, 1, '', now() FROM run_agents`,
		"run_attempts_one_open": `WITH r AS (INSERT INTO runs (kinds, max_agents, budget_micros, task_micros, expires_at, max_restarts,
		                             max_repairs, may_merge, authorized_by, policy_version, created_at)
		                             SELECT kinds, 1, 1, 1, expires_at, 0, 0, false, authorized_by, '1', created_at FROM runs RETURNING id)
		                          INSERT INTO run_attempts (run_id, task_id, request_id, lease_id, repo, branch, worktree, budget_micros, started_at, updated_at)
		                          SELECT r.id, task_id, 'x', lease_id, '', '', '', 1, now(), now() FROM run_attempts, r`,
	} {
		if _, err := f.s.db.ExecContext(t.Context(), q); !isUniqueViolationOn(err, constraint) {
			t.Errorf("%s: %v, want a violation of %s", constraint, err, constraint)
		}
	}
	if got := f.run(r.ID); got.ReservedMicros != n.Agent.ReservedMicros {
		t.Errorf("run changed: %+v", got)
	}
}

func TestReportAgent(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.task()
	r := f.start(nil)
	n := f.mustNext(r)
	report := func(spent int64, o model.AgentOutcome) (*model.RunAgent, error) {
		return f.s.ReportAgent(t.Context(), r.ID, n.Agent.ID, model.ReportAgentInput{Epoch: 1, SpentMicros: spent, Outcome: o})
	}
	for _, step := range []struct{ say, want int64 }{{3, 3}, {2, 3}, {3, 3}, {5, 5}} {
		if g, err := report(step.say*usd, ""); err != nil || g.SpentMicros != step.want*usd {
			t.Errorf("report %d: %+v, %v, want %d", step.say, g, err, step.want)
		}
	}
	if got := f.run(r.ID); got.ReservedMicros != 10*usd || got.SpentMicros != 0 {
		t.Errorf("a running agent must hold its whole reservation: %+v", got)
	}
	if _, err := report(-1, ""); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("negative spend: %v", err)
	}
	if _, err := report(1, "nope"); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("unknown outcome: %v", err)
	}

	// Settling with an old number keeps the higher one, and a repeat of the
	// settlement changes nothing.
	for range 2 {
		if g, err := report(4*usd, model.AgentDone); err != nil || g.SpentMicros != 5*usd || g.Outcome != model.AgentDone {
			t.Errorf("settle: %+v, %v", g, err)
		}
	}
	got := f.run(r.ID)
	if got.ReservedMicros != 0 || got.SpentMicros != 5*usd || got.Attempts[0].SpentMicros != 5*usd {
		t.Errorf("after settling: %+v", got)
	}
	if _, _, err := f.s.Authenticate(t.Context(), n.TaskToken); !errors.Is(err, ErrNotFound) {
		t.Errorf("the ended agent's token still works: %v", err)
	}
	if n := f.count(`SELECT count(*) FROM events WHERE type = 'run.agent_ended'`); n != 1 {
		t.Errorf("%d run.agent_ended events, want 1", n)
	}
}

// TestOverspendIsRecorded covers a meter that failed. The books stay inside
// the budget, the excess is kept once, and it is not handed out again.
func TestOverspendIsRecorded(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.task()
	f.task()
	r := f.start(func(l *model.RunLimits) { l.BudgetMicros = 15 * usd })
	n := f.mustNext(r)
	for range 2 {
		_, err := f.s.ReportAgent(t.Context(), r.ID, n.Agent.ID, model.ReportAgentInput{Epoch: 1, SpentMicros: 12 * usd})
		wantErr(t, "report above the reservation", err, ErrOverReservation)
	}
	if got := f.run(r.ID); got.OverspentMicros != 2*usd || got.ReservedMicros != 10*usd {
		t.Errorf("run = %+v, want 2 USD overspent, counted once", got)
	}
	if got := f.next(r); got.Reason != model.NoAttemptBudget {
		t.Errorf("next = %+v: 3 USD are really left, less than half a task", got)
	}
	g := f.settle(r, n.Agent.ID, 13*usd, model.AgentBroke)
	if g.SpentMicros != 10*usd {
		t.Errorf("settled at %d, want the reservation", g.SpentMicros)
	}
	if got := f.run(r.ID); got.OverspentMicros != 3*usd || got.SpentMicros != 10*usd || got.ReservedMicros != 0 {
		t.Errorf("run = %+v", got)
	}
	if n := f.count(`SELECT count(*) FROM events WHERE type = 'run.overspent'`); n != 1 {
		t.Errorf("%d run.overspent events, want 1", n)
	}
}

func TestRunCapacity(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	for range 3 {
		f.task()
	}
	r := f.start(func(l *model.RunLimits) { l.MaxAgents = 2 })
	a, _ := f.mustNext(r), f.mustNext(r)
	if n := f.next(r); n.Reason != model.NoAttemptCapacity {
		t.Errorf("third = %+v, want capacity", n)
	}
	// A crashed agent's attempt is about to need another one.
	f.settle(r, a.Agent.ID, usd, model.AgentCrashed)
	if n := f.next(r); n.Reason != model.NoAttemptCapacity {
		t.Errorf("while a task waits for its next agent = %+v, want capacity", n)
	}
	f.update(r, a.Attempt.ID, model.UpdateAttemptInput{State: new(model.AttemptWaiting), PRNumber: new(int64(4))})
	c := f.mustNext(r)
	out, err := f.s.StartAgent(t.Context(), r.ID, a.Attempt.ID,
		model.StartAgentInput{Epoch: 1, RequestID: "x", Purpose: model.AgentRepair})
	if err != nil || out.Reason != model.NoAttemptCapacity {
		t.Errorf("repair with both places taken = %+v, %v", out, err)
	}
	f.settle(r, c.Agent.ID, usd, model.AgentDone)
	if out, err = f.s.StartAgent(t.Context(), r.ID, a.Attempt.ID,
		model.StartAgentInput{Epoch: 1, RequestID: "x", Purpose: model.AgentRepair}); err != nil || out.Agent == nil {
		t.Errorf("repair with a free place = %+v, %v", out, err)
	}
}

func TestStartAgent(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.task()
	r := f.start(func(l *model.RunLimits) { l.MaxRestarts = 1; l.MaxRepairs = 1 })
	n := f.mustNext(r)
	start := func(id string, p model.AgentPurpose) (*model.StartAgentResponse, error) {
		return f.s.StartAgent(t.Context(), r.ID, n.Attempt.ID, model.StartAgentInput{Epoch: 1, RequestID: id, Purpose: p})
	}
	_, err := start("a", model.AgentResume)
	wantErr(t, "while the first agent is open", err, ErrRunConflict)
	_, err = start("a", model.AgentBuild)
	wantErr(t, "a second build", err, ErrInvalidInput)

	f.settle(r, n.Agent.ID, 2*usd, model.AgentCrashed)
	first, err := start("a", model.AgentResume)
	if err != nil || first.Agent == nil || first.Agent.ReservedMicros != 8*usd {
		t.Fatalf("resume = %+v, %v, want 8 USD reserved", first, err)
	}
	repeat, err := start("a", model.AgentResume)
	if err != nil || repeat.Agent.ID != first.Agent.ID || repeat.TaskToken == first.TaskToken {
		t.Errorf("repeat = %+v, %v", repeat, err)
	}
	f.settle(r, first.Agent.ID, usd, model.AgentHung)
	_, err = start("b", model.AgentResume)
	wantErr(t, "a restart above the limit", err, ErrRunConflict)
	rep, err := start("c", model.AgentRepair)
	if err != nil || rep.Agent == nil {
		t.Fatalf("repair = %+v, %v", rep, err)
	}
	f.settle(r, rep.Agent.ID, usd, model.AgentDone)
	_, err = start("d", model.AgentRepair)
	wantErr(t, "a repair above the limit", err, ErrRunConflict)
	if reb, err := start("e", model.AgentRebase); err != nil || reb.Agent == nil {
		t.Errorf("rebase = %+v, %v", reb, err)
	}
	a := f.run(r.ID).Attempts[0]
	if a.Restarts != 1 || a.Repairs != 1 || len(a.Agents) != 4 || a.SpentMicros != 4*usd {
		t.Errorf("attempt = %+v", a)
	}
}

// TestRestartsCountCrashesAndHangs: only a launch after a crash or a hang uses
// up a restart. An outage, a stop or empty money says nothing about the task.
func TestRestartsCountCrashesAndHangs(t *testing.T) {
	t.Parallel()
	for outcome, counts := range map[model.AgentOutcome]bool{
		model.AgentCrashed: true,
		model.AgentHung:    true,
		model.AgentKilled:  false,
		model.AgentBroke:   false,
		model.AgentBlocked: false,
		model.AgentDone:    false,
	} {
		t.Run(string(outcome), func(t *testing.T) {
			t.Parallel()
			f := newRunFixture(t)
			f.task()
			r := f.start(func(l *model.RunLimits) { l.MaxRestarts = 1 })
			n := f.mustNext(r)
			open := n.Agent.ID
			for i := range 3 {
				f.settle(r, open, usd, outcome)
				in := model.StartAgentInput{Epoch: 1, RequestID: fmt.Sprint(i), Purpose: model.AgentResume}
				out, err := f.s.StartAgent(t.Context(), r.ID, n.Attempt.ID, in)
				if counts && i == 1 {
					wantErr(t, "a second restart", err, ErrRunConflict)
					break
				}
				if err != nil || out.Agent == nil {
					t.Fatalf("resume %d = %+v, %v", i, out, err)
				}
				if again, err := f.s.StartAgent(t.Context(), r.ID, n.Attempt.ID, in); err != nil || again.Agent.ID != out.Agent.ID {
					t.Fatalf("resume %d repeated = %+v, %v", i, again, err)
				}
				open = out.Agent.ID
			}
			want := 0
			if counts {
				want = 1
			}
			if got := f.run(r.ID).Attempts[0].Restarts; got != want {
				t.Errorf("%d restarts counted, want %d", got, want)
			}
		})
	}
}

// TestRestartLooksAtTheLastLaunch: an old crash does not make a later resume
// after a stop a restart.
func TestRestartLooksAtTheLastLaunch(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.task()
	r := f.start(func(l *model.RunLimits) { l.MaxRestarts = 1 })
	n := f.mustNext(r)
	open := n.Agent.ID
	for i, outcome := range []model.AgentOutcome{model.AgentCrashed, model.AgentKilled, model.AgentKilled} {
		f.settle(r, open, usd, outcome)
		out, err := f.s.StartAgent(t.Context(), r.ID, n.Attempt.ID,
			model.StartAgentInput{Epoch: 1, RequestID: fmt.Sprint(i), Purpose: model.AgentResume})
		if err != nil || out.Agent == nil {
			t.Fatalf("resume %d = %+v, %v", i, out, err)
		}
		open = out.Agent.ID
	}
	if got := f.run(r.ID).Attempts[0].Restarts; got != 1 {
		t.Errorf("%d restarts counted, want 1", got)
	}
}

// TestSettleRacesStart asks for the next agent while the last one is being
// settled. At no moment may two be open, or the money be counted wrong.
func TestSettleRacesStart(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.task()
	r := f.start(func(l *model.RunLimits) { l.MaxRestarts = 50 })
	n := f.mustNext(r)
	open := n.Agent.ID
	for i := range 10 {
		var wg sync.WaitGroup
		started := make([]*model.StartAgentResponse, 4)
		for j := range started {
			wg.Go(func() {
				out, err := f.s.StartAgent(t.Context(), r.ID, n.Attempt.ID,
					model.StartAgentInput{Epoch: 1, RequestID: fmt.Sprintf("%d-%d", i, j), Purpose: model.AgentResume})
				if err != nil && !errors.Is(err, ErrRunConflict) {
					t.Errorf("start: %v", err)
				}
				started[j] = out
			})
		}
		wg.Go(func() { f.settle(r, open, usd/10, model.AgentCrashed) })
		wg.Wait()
		var won []int64
		for _, s := range started {
			if s != nil && s.Agent != nil {
				won = append(won, s.Agent.ID)
			}
		}
		if len(won) > 1 {
			t.Fatalf("round %d: %d agents started, want at most 1", i, len(won))
		}
		if len(won) == 0 {
			out, err := f.s.StartAgent(t.Context(), r.ID, n.Attempt.ID,
				model.StartAgentInput{Epoch: 1, RequestID: fmt.Sprintf("%d-last", i), Purpose: model.AgentResume})
			if err != nil {
				t.Fatal(err)
			}
			won = []int64{out.Agent.ID}
		}
		open = won[0]
		got := f.run(r.ID)
		if want := int64(i+1) * usd / 10; got.SpentMicros != want || got.ReservedMicros != 10*usd-want {
			t.Fatalf("round %d: spent %d reserved %d, want %d and %d", i, got.SpentMicros, got.ReservedMicros, want, 10*usd-want)
		}
	}
}

// TestMergeNeedsLeave covers the server's half of "no merge after a stop".
func TestMergeNeedsLeave(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		may bool
		do  func(*runFixture, *model.Run)
		ok  bool
	}{
		"allowed":    {may: true, do: func(*runFixture, *model.Run) {}, ok: true},
		"may not":    {may: false, do: func(*runFixture, *model.Run) {}},
		"time is up": {may: true, do: func(f *runFixture, r *model.Run) { *f.now = r.Limits.ExpiresAt }},
		"was stopped": {may: true, do: func(f *runFixture, r *model.Run) {
			if _, err := f.s.EndRun(f.Context(), r.ID, "stig", model.EndRunInput{}); err != nil {
				f.Error(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRunFixture(t)
			f.task()
			r := f.start(func(l *model.RunLimits) { l.MayMerge = tc.may })
			n := f.mustNext(r)
			f.settle(r, n.Agent.ID, usd, model.AgentDone)
			tc.do(f, r)
			_, err := f.s.UpdateAttempt(t.Context(), r.ID, n.Attempt.ID,
				model.UpdateAttemptInput{Epoch: 1, State: new(model.AttemptMerging)})
			if tc.ok && err != nil || !tc.ok && !errors.Is(err, ErrRunConflict) {
				t.Errorf("merging: %v", err)
			}
			// What has already happened is always recorded.
			f.update(r, n.Attempt.ID, model.UpdateAttemptInput{State: new(model.AttemptMerged), MergeSHA: new("abc")})
			mustState(t, f.s, n.Attempt.Task, "merged")
		})
	}
}

// TestMergeNeedsLeaveEachTime: a runner that asks again after a stop is
// refused, and one that repeats a lost request is not. What it finds out about
// the pull request is recorded either way.
func TestMergeNeedsLeaveEachTime(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.task()
	r := f.start(nil)
	n := f.mustNext(r)
	f.settle(r, n.Agent.ID, usd, model.AgentDone)
	merging := func() error {
		_, err := f.s.UpdateAttempt(t.Context(), r.ID, n.Attempt.ID,
			model.UpdateAttemptInput{Epoch: 1, State: new(model.AttemptMerging), PRNumber: new(int64(9))})
		return err
	}
	for range 2 {
		if err := merging(); err != nil {
			t.Fatalf("merging: %v", err)
		}
	}
	if _, err := f.s.EndRun(t.Context(), r.ID, "stig", model.EndRunInput{}); err != nil {
		t.Fatal(err)
	}
	wantErr(t, "merging after the stop", merging(), ErrRunConflict)
	if a := f.update(r, n.Attempt.ID, model.UpdateAttemptInput{HeadSHA: new("abc")}); a.HeadSHA != "abc" || a.State != model.AttemptMerging {
		t.Errorf("attempt = %+v, want the new head", a)
	}
}

// TestNoMergeOfATakenTask: once a person has ended the lease, the task is
// theirs, and the run may not merge it. A merge that has happened is recorded.
func TestNoMergeOfATakenTask(t *testing.T) {
	t.Parallel()
	for _, before := range []model.AttemptState{model.AttemptWaiting, model.AttemptMerging} {
		t.Run(string(before), func(t *testing.T) {
			t.Parallel()
			f := newRunFixture(t)
			task := f.task()
			r := f.start(nil)
			n := f.mustNext(r)
			f.settle(r, n.Agent.ID, usd, model.AgentDone)
			f.update(r, n.Attempt.ID, model.UpdateAttemptInput{State: &before, PRNumber: new(int64(9))})
			f.finish(task.ID, "in_review", "abandoned")
			_, err := f.s.UpdateAttempt(t.Context(), r.ID, n.Attempt.ID,
				model.UpdateAttemptInput{Epoch: 1, State: new(model.AttemptMerging)})
			wantErr(t, "merging", err, ErrLeased)
			f.update(r, n.Attempt.ID, model.UpdateAttemptInput{State: new(model.AttemptMerged), MergeSHA: new("abc")})
			mustState(t, f.s, task.ID, "abandoned")
		})
	}
}

// TestTaskFollowsAttempt walks attempts through their states, with GitHub's
// webhook coming first, last or not at all.
func TestTaskFollowsAttempt(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	r := f.start(func(l *model.RunLimits) { l.MaxAgents = 20; l.BudgetMicros = 1000 * usd })
	begin := func() *model.RunAttempt {
		f.task()
		n := f.mustNext(r)
		f.settle(r, n.Agent.ID, usd, model.AgentDone)
		return n.Attempt
	}
	holds := func(a *model.RunAttempt, state string, active int) {
		t.Helper()
		mustState(t, f.s, a.Task, state)
		if got, _ := countLeases(t, f.s, a.Task); got != active {
			t.Errorf("%s has %d active leases, want %d", a.Task, got, active)
		}
	}
	pr := model.UpdateAttemptInput{State: new(model.AttemptWaiting), PRNumber: new(int64(5)), HeadSHA: new("aaa")}
	merged := model.UpdateAttemptInput{State: new(model.AttemptMerged), MergeSHA: new("bbb")}
	landed := model.UpdateAttemptInput{State: new(model.AttemptLanded)}

	a := begin()
	f.update(r, a.ID, pr)
	holds(a, "in_review", 1)
	f.update(r, a.ID, pr) // a repeat
	f.update(r, a.ID, merged)
	holds(a, "merged", 1)
	got := f.update(r, a.ID, landed)
	holds(a, "merged", 0)
	if got.EndedAt == nil || got.State != model.AttemptLanded || got.LeaseLost || got.MergeSHA != "bbb" {
		t.Errorf("landed attempt = %+v", got)
	}
	f.update(r, a.ID, landed) // a repeat

	a = begin()
	if err := transition(t, f.s, *f.now, a.Task, "in_progress", "in_review"); err != nil {
		t.Fatal(err)
	}
	f.update(r, a.ID, pr)
	if err := transition(t, f.s, *f.now, a.Task, "in_review", "merged"); err != nil {
		t.Fatal(err)
	}
	if err := transition(t, f.s, *f.now, a.Task, "merged", "deployed_dev"); err != nil {
		t.Fatal(err)
	}
	f.update(r, a.ID, merged)
	f.update(r, a.ID, landed)
	holds(a, "deployed_dev", 0)

	a = begin()
	f.update(r, a.ID, pr)
	f.park(r, a.ID, model.ParkReview)
	holds(a, "in_review", 0)

	a = begin()
	f.park(r, a.ID, model.ParkBlocked)
	holds(a, "ready", 0)

	// The pull request and the end can come in one write.
	a = begin()
	f.update(r, a.ID, model.UpdateAttemptInput{State: new(model.AttemptParked), ParkReason: new(model.ParkMergeOff), PRNumber: new(int64(6))})
	holds(a, "in_review", 0)
}

func TestUpdateAttemptRefuses(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	f.task()
	r := f.start(nil)
	n := f.mustNext(r)
	try := func(in model.UpdateAttemptInput) error {
		in.Epoch = 1
		_, err := f.s.UpdateAttempt(t.Context(), r.ID, n.Attempt.ID, in)
		return err
	}
	parked, stopped := model.AttemptParked, model.ParkStopped
	wantErr(t, "park without a reason", try(model.UpdateAttemptInput{State: &parked}), ErrInvalidInput)
	wantErr(t, "a reason without parking", try(model.UpdateAttemptInput{ParkReason: &stopped}), ErrInvalidInput)
	wantErr(t, "unknown reason", try(model.UpdateAttemptInput{State: &parked, ParkReason: new(model.ParkReason("nope"))}), ErrInvalidInput)
	wantErr(t, "unknown state", try(model.UpdateAttemptInput{State: new(model.AttemptState("nope"))}), ErrInvalidInput)
	wantErr(t, "park with an open agent", try(model.UpdateAttemptInput{State: &parked, ParkReason: &stopped}), ErrRunConflict)
	_, err := f.s.UpdateAttempt(t.Context(), r.ID+1, n.Attempt.ID, model.UpdateAttemptInput{Epoch: 1})
	wantErr(t, "an attempt of another run", err, ErrNotFound)

	f.settle(r, n.Agent.ID, usd, model.AgentKilled)
	f.update(r, n.Attempt.ID, model.UpdateAttemptInput{State: new(model.AttemptMerged), MergeSHA: new("a")})
	wantErr(t, "back from merged", try(model.UpdateAttemptInput{State: new(model.AttemptWorking)}), ErrRunConflict)
	f.park(r, n.Attempt.ID, model.ParkDeploy)
	wantErr(t, "another reason after the end", try(model.UpdateAttemptInput{State: &parked, ParkReason: &stopped}), ErrRunConflict)
	wantErr(t, "a pull request after the end", try(model.UpdateAttemptInput{PRNumber: new(int64(3))}), ErrRunConflict)
	if a := f.update(r, n.Attempt.ID, model.UpdateAttemptInput{SavedAt: new("saved/x"), Note: new("late")}); a.SavedAt != "saved/x" {
		t.Errorf("work saved late is not recorded: %+v", a)
	}
}

// TestPersonTakesTheTask covers a lease a person ended by force. The run is
// told, cannot start another agent, and leaves the task as the person has it.
func TestPersonTakesTheTask(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	task := f.task()
	r := f.start(nil)
	n := f.mustNext(r)
	if err := f.s.Tx(t.Context(), func(tx *sql.Tx) error { return CloseActiveLease(tx, *f.now, task.ID) }); err != nil {
		t.Fatal(err)
	}
	if err := transition(t, f.s, *f.now, task.ID, "in_progress", "ready"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.Claim(t.Context(), task.ID, "stig", "home", 0); err != nil {
		t.Fatalf("the person claims it: %v", err)
	}
	got, err := f.s.RunnerBeat(t.Context(), r.ID, "stig", model.RunnerInput{Runner: "r1", Epoch: 1})
	if err != nil || !got.Attempts[0].LeaseLost {
		t.Fatalf("beat = %+v, %v, want the lost lease shown", got, err)
	}
	if _, _, err := f.s.Authenticate(t.Context(), n.TaskToken); !errors.Is(err, ErrNotFound) {
		t.Errorf("the agent's token still works: %v", err)
	}
	f.settle(r, n.Agent.ID, usd, model.AgentKilled)
	_, err = f.s.StartAgent(t.Context(), r.ID, n.Attempt.ID,
		model.StartAgentInput{Epoch: 1, RequestID: "x", Purpose: model.AgentResume})
	wantErr(t, "another agent", err, ErrLeased)
	f.update(r, n.Attempt.ID, model.UpdateAttemptInput{State: new(model.AttemptParked),
		ParkReason: new(model.ParkTaken), PRNumber: new(int64(9))})
	mustState(t, f.s, task.ID, "in_progress")
	if l, err := f.s.ActiveLease(t.Context(), task.ID); err != nil || l.ActorID != "stig" {
		t.Errorf("lease = %+v, %v, want the person's", l, err)
	}
}

// TestRunLeaseIsTheRuns: all runs claim as one actor, so the actor alone must
// not be enough to renew or release what a run holds.
func TestRunLeaseIsTheRuns(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	task, other := f.task(), f.task()
	r := f.start(nil)
	f.mustNext(r)
	before, err := f.s.ActiveLease(t.Context(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.s.Renew(t.Context(), task.ID, SandboxActor, 20*time.Hour)
	if err != nil || !got.ExpiresAt.Equal(before.ExpiresAt) {
		t.Errorf("renew = %+v, %v, want the lease unchanged", got, err)
	}
	wantErr(t, "release", f.s.Release(t.Context(), task.ID, SandboxActor), ErrForbidden)

	// The agent says where it works, as `lode work next` does. The lease stays
	// under the run's name, or an agent could take the name of another task.
	got, err = f.s.RebindLeaseWorktree(t.Context(), task.ID, SandboxActor, "run-1/"+other.ID)
	if err != nil || got.ID != before.ID || got.Worktree != before.Worktree {
		t.Fatalf("rebind = %+v, %v, want the lease unchanged", got, err)
	}
	if n := f.count(`SELECT count(*) FROM events WHERE type = 'lease.rebound'`); n != 0 {
		t.Errorf("%d events for a rebind that changed nothing", n)
	}
	if n := f.next(r); n.Attempt == nil || n.Attempt.Task != other.ID {
		t.Errorf("next = %+v, want %s", n, other.ID)
	}
	*f.now = f.now.Add(time.Hour)
	if _, err := f.s.RunnerBeat(t.Context(), r.ID, "stig", model.RunnerInput{Runner: "r1", Epoch: 1}); err != nil {
		t.Fatal(err)
	}
	hold, err := f.s.RunHoldOf(t.Context(), task.ID)
	if err != nil || hold.RunID != r.ID || hold.Lease.ID != before.ID || hold.Lease.Worktree != before.Worktree ||
		!hold.Lease.ExpiresAt.Equal(f.now.Add(2*time.Hour)) {
		t.Errorf("hold after a rebind and a heartbeat = %+v, %v", hold, err)
	}
}

// TestLeaseLockOrder: whatever changes a lease locks the task, then the lease,
// then its tokens. Two changes that take them in another order can each wait
// for the other, and Postgres then fails one of them. The test holds one of
// the rows until the operation waits for it, and looks at the rows after it.
func TestLeaseLockOrder(t *testing.T) {
	t.Parallel()
	const (
		task   = `SELECT 1 FROM tasks WHERE id = 'HDB-1' FOR UPDATE`
		lease  = `SELECT 1 FROM leases WHERE task_id = 'HDB-1' FOR UPDATE`
		tokens = `SELECT 1 FROM tokens WHERE task_id = 'HDB-1' FOR UPDATE`
	)
	person := func(f *runFixture) {
		if _, err := f.s.Claim(f.Context(), "HDB-1", "stig", "home", 0); err != nil {
			f.Fatal(err)
		}
		if _, err := f.s.CreateTaskToken(f.Context(), "stig", "HDB-1", "sandbox", f.now.Add(time.Hour)); err != nil {
			f.Fatal(err)
		}
	}
	run := func(f *runFixture) { f.mustNext(f.start(nil)) }
	for name, tc := range map[string]struct {
		prepare func(*runFixture)
		do      func(*runFixture) error
		locks   []string
	}{
		"a person's done or abandon": {prepare: run, locks: []string{task, lease, tokens}, do: func(f *runFixture) error {
			_, _, err := f.s.RecordEvent(f.Context(), "cli", "x", "task.abandoned", nil, func(tx *sql.Tx, eventID int64) error {
				if err := Transition(tx, *f.now, "HDB-1", "in_progress", "abandoned", eventID); err != nil {
					return err
				}
				return CloseActiveLease(tx, *f.now, "HDB-1")
			})
			return err
		}},
		"a person's release": {prepare: person, locks: []string{task, lease, tokens}, do: func(f *runFixture) error {
			return f.s.Release(f.Context(), "HDB-1", "stig")
		}},
		"the expiry of a person's lease": {prepare: person, locks: []string{task, lease, tokens}, do: func(f *runFixture) error {
			_, err := f.s.ExpireLeases(f.Context(), f.now.Add(24*time.Hour))
			return err
		}},
		"the heartbeat": {prepare: run, locks: []string{lease, tokens}, do: func(f *runFixture) error {
			*f.now = f.now.Add(time.Minute)
			_, err := f.s.RunnerBeat(f.Context(), 1, "stig", model.RunnerInput{Runner: "r1", Epoch: 1})
			return err
		}},
		"the sweep of an abandoned attempt": {prepare: run, locks: []string{task, lease, tokens}, do: func(f *runFixture) error {
			_, err := f.s.SweepRuns(f.Context(), f.now.Add(24*time.Hour))
			return err
		}},
		"the repeat of a lost reply": {prepare: run, locks: []string{task, tokens}, do: func(f *runFixture) error {
			_, err := f.s.NextAttempt(f.Context(), 1, model.NextAttemptInput{Epoch: 1, RequestID: "req-1"})
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for i := range len(tc.locks) - 1 {
				f := newRunFixture(t)
				f.task()
				tc.prepare(f)
				held, err := f.s.db.BeginTx(t.Context(), nil)
				if err != nil {
					t.Fatal(err)
				}
				defer held.Rollback()
				if _, err := held.Exec(tc.locks[i]); err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				go func() { done <- tc.do(f) }()
				waitForBlockedBackend(t, f.s)
				for _, later := range tc.locks[i+1:] {
					if _, err := held.Exec(later + ` NOWAIT`); err != nil {
						t.Fatalf("while it waits for %s, it holds %s: %v", tc.locks[i], later, err)
					}
				}
				if err := held.Rollback(); err != nil {
					t.Fatal(err)
				}
				if err := <-done; err != nil {
					t.Errorf("after the wait: %v", err)
				}
			}
		})
	}
}

// TestSpendWithoutTheRunner: when the runner is gone, or does not know what an
// agent cost, the budget pays the whole reservation, and the report still
// tells what is certain from what is not.
func TestSpendWithoutTheRunner(t *testing.T) {
	t.Parallel()
	beat := func(f *runFixture, r *model.Run, agent, confirmed int64) {
		f.Helper()
		if _, err := f.s.RunnerBeat(f.Context(), r.ID, "stig", model.RunnerInput{Runner: "r1", Epoch: 1, Agents: []model.AgentSpend{
			{Agent: agent, ConfirmedMicros: confirmed}, {Agent: agent + 1000, ConfirmedMicros: 1}}}); err != nil {
			f.Fatal(err)
		}
	}
	agentOf := func(f *runFixture, r *model.Run) model.RunAgent { return f.run(r.ID).Attempts[0].Agents[0] }
	for name, tc := range map[string]struct {
		end                    func(f *runFixture, r *model.Run, n *model.NextAttemptResponse)
		confirmed, unconfirmed int64
	}{
		"its runner is gone": {confirmed: 3 * usd, unconfirmed: 7 * usd, end: func(f *runFixture, r *model.Run, _ *model.NextAttemptResponse) {
			*f.now = f.now.Add(24 * time.Hour)
			if n, err := f.s.SweepRuns(f.Context(), *f.now); err != nil || n != 1 {
				f.Fatalf("sweep = %d, %v", n, err)
			}
		}},
		"its runner does not know": {confirmed: 4 * usd, unconfirmed: 6 * usd, end: func(f *runFixture, r *model.Run, n *model.NextAttemptResponse) {
			for range 2 { // a repeat changes nothing
				if _, err := f.s.ReportAgent(f.Context(), r.ID, n.Agent.ID, model.ReportAgentInput{Epoch: 1,
					SpentMicros: 4 * usd, SpentUnknown: true, Outcome: model.AgentCrashed}); err != nil {
					f.Fatal(err)
				}
			}
			f.park(r, n.Attempt.ID, model.ParkCrashed)
		}},
		"its runner knows": {confirmed: 6 * usd, end: func(f *runFixture, r *model.Run, n *model.NextAttemptResponse) {
			f.settle(r, n.Agent.ID, 6*usd, model.AgentCrashed)
			f.park(r, n.Attempt.ID, model.ParkCrashed)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRunFixture(t)
			f.task()
			r := f.start(nil)
			n := f.mustNext(r)
			beat(f, r, n.Agent.ID, 3*usd)
			beat(f, r, n.Agent.ID, usd)  // an old one
			beat(f, r, n.Agent.ID, -usd) // nonsense
			if g := agentOf(f, r); g.ConfirmedMicros != 3*usd || g.SpentMicros != 3*usd {
				t.Fatalf("after the beats: %+v", g)
			}
			// The running total may count an unfinished call at its worst.
			f.settle(r, n.Agent.ID, 5*usd, "")
			if g := agentOf(f, r); g.ConfirmedMicros != 3*usd || g.SpentMicros != 5*usd {
				t.Fatalf("after a running total: %+v", g)
			}
			tc.end(f, r, n)
			beat(f, r, n.Agent.ID, 9*usd) // too late
			spent := tc.confirmed + tc.unconfirmed
			got := f.run(r.ID)
			a := got.Attempts[0]
			if got.SpentMicros != spent || got.UnconfirmedMicros != tc.unconfirmed || got.ReservedMicros != 0 ||
				a.SpentMicros != spent || a.UnconfirmedMicros != tc.unconfirmed ||
				a.Agents[0].SpentMicros != spent || a.Agents[0].ConfirmedMicros != tc.confirmed {
				t.Errorf("run = %+v", got)
			}
			rep, err := f.s.RunReport(t.Context(), r.ID)
			if err != nil || rep.Run.UnconfirmedMicros != tc.unconfirmed || len(rep.NeedsYou) != 1 ||
				rep.NeedsYou[0].UnconfirmedMicros != tc.unconfirmed || rep.NeedsYou[0].SpentMicros != spent {
				t.Errorf("report = %+v, %v", rep, err)
			}
		})
	}
	t.Run("more than its reservation", func(t *testing.T) {
		t.Parallel()
		f := newRunFixture(t)
		f.task()
		r := f.start(nil)
		n := f.mustNext(r)
		beat(f, r, n.Agent.ID, 11*usd)
		if g := agentOf(f, r); g.ConfirmedMicros != 10*usd || g.SpentMicros != 10*usd {
			t.Errorf("agent = %+v, want the reservation at most", g)
		}
		_, err := f.s.ReportAgent(t.Context(), r.ID, n.Agent.ID, model.ReportAgentInput{Epoch: 1, SpentUnknown: true})
		wantErr(t, "an unknown cost without an end", err, ErrInvalidInput)
	})
}

// TestLostAgentLeavesTheTaskItsMoney: the run pays a lost agent's whole
// reservation. The task pays only what the agent can have spent: the ceiling
// that its runner's meter held it under when it last reported.
func TestLostAgentLeavesTheTaskItsMoney(t *testing.T) {
	t.Parallel()
	beat := func(f *runFixture, r *model.Run, agent, confirmed, ceiling int64) {
		f.Helper()
		if _, err := f.s.RunnerBeat(f.Context(), r.ID, "stig", model.RunnerInput{Runner: "r1", Epoch: 1, Agents: []model.AgentSpend{
			{Agent: agent, ConfirmedMicros: confirmed, CeilingMicros: ceiling}}}); err != nil {
			f.Fatal(err)
		}
	}
	lost := func(f *runFixture, r *model.Run, agent int64) {
		f.Helper()
		if _, err := f.s.ReportAgent(f.Context(), r.ID, agent, model.ReportAgentInput{Epoch: 1, SpentUnknown: true, Outcome: model.AgentCrashed}); err != nil {
			f.Fatal(err)
		}
	}
	resume := func(f *runFixture, r *model.Run, attempt int64) *model.StartAgentResponse {
		f.Helper()
		out, err := f.s.StartAgent(f.Context(), r.ID, attempt, model.StartAgentInput{Epoch: 1, RequestID: f.req(), Purpose: model.AgentResume})
		if err != nil {
			f.Fatal(err)
		}
		return out
	}
	const cent = usd / 100
	for name, tc := range map[string]struct {
		beats [][2]int64 // confirmed, ceiling
		total int64      // reported for the open agent after them
		held  int64      // what the task pays
	}{
		"soon after the start":     {beats: [][2]int64{{24 * cent, 224 * cent}}, held: 224 * cent},
		"the highest one counts":   {beats: [][2]int64{{usd, 5 * usd}, {2 * usd, 4 * usd}, {2 * usd, 0}}, held: 5 * usd},
		"never above the most":     {beats: [][2]int64{{usd, 12 * usd}}, held: 10 * usd},
		"no word of a ceiling":     {beats: [][2]int64{{24 * cent, 0}}, held: 10 * usd},
		"no word at all":           {held: 10 * usd},
		"more reported after them": {beats: [][2]int64{{usd, 3 * usd}}, total: 4 * usd, held: 4 * usd},
		"a ceiling below the cost": {beats: [][2]int64{{3 * usd, usd}}, held: 3 * usd},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRunFixture(t)
			f.task()
			r := f.start(func(l *model.RunLimits) { l.BudgetMicros = 19 * usd })
			n := f.mustNext(r)
			for _, b := range tc.beats {
				beat(f, r, n.Agent.ID, b[0], b[1])
			}
			if tc.total > 0 {
				f.settle(r, n.Agent.ID, tc.total, "")
			}
			lost(f, r, n.Agent.ID)
			got := f.run(r.ID)
			a := got.Attempts[0]
			if got.SpentMicros != 10*usd || a.SpentMicros != 10*usd || a.UnspentMicros != 10*usd-tc.held {
				t.Fatalf("run = %+v, want it to pay $10, and the task %d", got, tc.held)
			}
			out := resume(f, r, n.Attempt.ID)
			left := min(10*usd-tc.held, 9*usd)
			if left < usd {
				if out.Reason != model.NoAttemptBudget {
					t.Errorf("resume = %+v, want no money", out)
				}
				return
			}
			if out.Agent == nil || out.Agent.ReservedMicros != left {
				t.Fatalf("resume = %+v, want %d reserved", out, left)
			}
			// Lost again without a word: now the task has nothing left.
			lost(f, r, out.Agent.ID)
			if out := resume(f, r, n.Attempt.ID); out.Reason != model.NoAttemptBudget {
				t.Errorf("third launch = %+v, want no money", out)
			}
			if got := f.run(r.ID); got.SpentMicros != 10*usd+left || got.SpentMicros > got.Limits.BudgetMicros {
				t.Errorf("run = %+v", got)
			}
		})
	}
	t.Run("a known cost leaves nothing open", func(t *testing.T) {
		t.Parallel()
		f := newRunFixture(t)
		f.task()
		r := f.start(nil)
		n := f.mustNext(r)
		beat(f, r, n.Agent.ID, usd, 3*usd)
		f.settle(r, n.Agent.ID, 2*usd, model.AgentCrashed)
		if a := f.run(r.ID).Attempts[0]; a.SpentMicros != 2*usd || a.UnspentMicros != 0 {
			t.Errorf("attempt = %+v", a)
		}
	})
}

// TestNextRunGoesOnWithSavedWork: the branch of saved work outlives the
// title it was named after.
func TestNextRunGoesOnWithSavedWork(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		in   model.UpdateAttemptInput
		same bool
	}{
		"saved":   {in: model.UpdateAttemptInput{SavedAt: new("saved/a")}, same: true},
		"pushed":  {in: model.UpdateAttemptInput{HeadSHA: new("abc")}, same: true},
		"nothing": {in: model.UpdateAttemptInput{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRunFixture(t)
			task := f.task()
			r := f.start(nil)
			n := f.mustNext(r)
			f.settle(r, n.Agent.ID, usd, model.AgentKilled)
			tc.in.State, tc.in.ParkReason = new(model.AttemptParked), new(model.ParkStopped)
			f.update(r, n.Attempt.ID, tc.in)
			if _, err := f.s.EndRun(t.Context(), r.ID, "stig", model.EndRunInput{}); err != nil {
				t.Fatal(err)
			}
			f.exec(`UPDATE tasks SET title = 'another title' WHERE id = $1`, task.ID)
			again := f.mustNext(f.start(nil)).Attempt
			if (again.Branch == n.Attempt.Branch) != tc.same {
				t.Errorf("branch = %s, the first was %s", again.Branch, n.Attempt.Branch)
			}
		})
	}
}

// TestEarlierWork: an attempt says what the ones before it on its task left,
// so that a runner on a new machine can tell work that a person threw away.
func TestEarlierWork(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	task := f.task()
	var r *model.Run
	var a *model.RunAttempt
	next := func(want *model.EarlierWork) {
		t.Helper()
		if want != nil {
			want.AnsweredAt = new(f.now.UTC().Truncate(time.Second)) // the clock stands still
		}
		r = f.start(nil)
		req := f.req()
		for _, when := range []string{"first answer", "repeated request"} {
			n, err := f.s.NextAttempt(t.Context(), r.ID, model.NextAttemptInput{Epoch: 1, RequestID: req})
			if err != nil || n.Attempt == nil {
				t.Fatalf("NextAttempt = %+v, %v", n, err)
			}
			if !reflect.DeepEqual(n.Attempt.Earlier, want) {
				t.Errorf("%s: earlier = %+v, want %+v", when, n.Attempt.Earlier, want)
			}
			a = n.Attempt
		}
		if got := f.run(r.ID).Attempts[0]; !reflect.DeepEqual(got.Earlier, want) || got.HeadSHA != "" || got.PRNumber != 0 || got.SavedAt != "" {
			t.Errorf("the run's own list says %+v, want earlier %+v and nothing of its own", got, want)
		}
	}
	end := func(in model.UpdateAttemptInput) {
		t.Helper()
		f.settle(r, f.run(r.ID).Attempts[0].Agents[0].ID, usd, model.AgentKilled)
		if in.State == nil {
			in.State, in.ParkReason = new(model.AttemptParked), new(model.ParkStopped)
		}
		f.update(r, a.ID, in)
		if _, err := f.s.EndRun(t.Context(), r.ID, "stig", model.EndRunInput{}); err != nil {
			t.Fatal(err)
		}
		f.exec(`UPDATE tasks SET state = 'ready' WHERE id = $1`, task.ID)
	}

	next(nil)
	branch := a.Branch
	end(model.UpdateAttemptInput{HeadSHA: new("abc"), PRNumber: new(int64(5)), SavedAt: new("branch saved")})
	next(&model.EarlierWork{Branch: branch, HeadSHA: "abc", PRNumber: 5, SavedAt: "branch saved"})
	end(model.UpdateAttemptInput{}) // it left nothing
	next(&model.EarlierWork{Branch: branch, HeadSHA: "abc", PRNumber: 5, SavedAt: "branch saved"})
	end(model.UpdateAttemptInput{SavedAt: new("branch saved-2")}) // it pushed nothing
	next(&model.EarlierWork{Branch: branch, HeadSHA: "abc", PRNumber: 5, SavedAt: "branch saved-2"})
	end(model.UpdateAttemptInput{HeadSHA: new("def")}) // all of it is on the branch
	next(&model.EarlierWork{Branch: branch, HeadSHA: "def", PRNumber: 5})
	fifth := r.ID
	end(model.UpdateAttemptInput{State: new(model.AttemptLanded), HeadSHA: new("fed"), MergeSHA: new("main1")})
	if got := f.run(fifth).Attempts[0].Earlier; got == nil || got.HeadSHA != "def" {
		t.Errorf("after its own merge: earlier = %+v", got)
	}
	next(nil) // what merged waits for nobody
}

// TestSavedWorkOutlivesAnEmptyAttempt: a run that achieves nothing does not
// make the next one forget what an earlier one saved. Work that has landed is
// no longer waiting for anybody.
func TestSavedWorkOutlivesAnEmptyAttempt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		second model.UpdateAttemptInput
		same   bool
	}{
		"nothing saved": {second: model.UpdateAttemptInput{State: new(model.AttemptParked), ParkReason: new(model.ParkStopped)}, same: true},
		"landed":        {second: model.UpdateAttemptInput{State: new(model.AttemptLanded), MergeSHA: new("def")}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRunFixture(t)
			task := f.task()
			once := func(in model.UpdateAttemptInput) *model.RunAttempt {
				r := f.start(nil)
				n := f.mustNext(r)
				f.settle(r, n.Agent.ID, usd, model.AgentKilled)
				f.update(r, n.Attempt.ID, in)
				if _, err := f.s.EndRun(t.Context(), r.ID, "stig", model.EndRunInput{}); err != nil {
					t.Fatal(err)
				}
				return n.Attempt
			}
			first := once(model.UpdateAttemptInput{State: new(model.AttemptParked), ParkReason: new(model.ParkStopped),
				HeadSHA: new("abc"), SavedAt: new("saved/a")})
			f.exec(`UPDATE tasks SET title = 'another title' WHERE id = $1`, task.ID)
			if second := once(tc.second); second.Branch != first.Branch {
				t.Fatalf("the second run got %s, want %s", second.Branch, first.Branch)
			}
			f.exec(`UPDATE tasks SET state = 'ready' WHERE id = $1`, task.ID)
			if third := f.mustNext(f.start(nil)).Attempt; (third.Branch == first.Branch) != tc.same {
				t.Errorf("the third run got %s, the first had %s", third.Branch, first.Branch)
			}
		})
	}
}
