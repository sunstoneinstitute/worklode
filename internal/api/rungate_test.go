package api

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// gateNight is a review gate loop next to an unattended run that has left pull
// request 1 for its task, approved, and may take that task up again.
type gateNight struct {
	*gateLoopEnv
	run      *model.Run
	task     string
	requests int
}

func newGateNight(t *testing.T) *gateNight {
	t.Helper()
	n := &gateNight{gateLoopEnv: newGateLoopEnv(t)}
	// A run takes only the tasks of a project with one repository.
	n.must(n.s.st.RemoveRepo(t.Context(), gateLoopRepo2))
	n.task = n.newTask()
	n.start(n.task)
	next := n.next()
	if next.Attempt == nil {
		t.Fatalf("the run takes nothing: %+v", next)
	}
	n.settle(next)
	n.open(1, gateSHA("a"))
	n.must(n.s.st.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE github_pull_requests SET task_id = $1`, n.task)
		return err
	}))
	n.update(next, model.UpdateAttemptInput{State: new(model.AttemptWaiting), HeadSHA: new(gateSHA("a")),
		PRNumber: new(int64(1)), NeedsPerson: new([]string{})})
	n.pass("before a verdict", "a pending")
	n.decide(1, "approved")
	n.pass("approved while the run holds it", "a success")
	n.update(next, model.UpdateAttemptInput{State: new(model.AttemptParked), ParkReason: new(model.ParkStopped)})
	n.stop()
	n.start(n.task)
	return n
}

func (n *gateNight) must(err error) {
	n.t.Helper()
	if err != nil {
		n.t.Fatal(err)
	}
}

func (n *gateNight) newTask() string {
	n.t.Helper()
	var task *model.Task
	n.must(n.s.recordEvent(n.t.Context(), "cli", "task.create", map[string]any{}, func(tx *sql.Tx, eventID int64) (err error) {
		task, err = store.CreateTask(tx, n.now, store.TaskInput{ProjectID: "proj", Title: "t", Kind: "feature", Priority: "medium", CreatedBy: "kim"}, eventID)
		return err
	}))
	return task.ID
}

// start begins a run for tasks, any when there are none, with a runner.
func (n *gateNight) start(tasks ...string) {
	n.t.Helper()
	r, err := n.s.st.StartRun(n.t.Context(), "kim", model.StartRunInput{PolicyVersion: "1", Limits: model.RunLimits{
		Projects: []string{"proj"}, Tasks: tasks, MaxAgents: 5, BudgetMicros: 100_000_000, TaskMicros: 10_000_000,
		ExpiresAt: n.now.Add(10 * time.Hour), MaxRestarts: 2, MaxRepairs: 2, MayMerge: true}})
	n.must(err)
	n.run, err = n.s.st.RunnerBeat(n.t.Context(), r.ID, "kim", model.RunnerInput{Runner: "r1"})
	n.must(err)
}

func (n *gateNight) stop() {
	n.t.Helper()
	_, err := n.s.st.EndRun(n.t.Context(), n.run.ID, "kim", model.EndRunInput{})
	n.must(err)
}

func (n *gateNight) next() *model.NextAttemptResponse {
	n.t.Helper()
	n.requests++
	out, err := n.s.st.NextAttempt(n.t.Context(), n.run.ID, model.NextAttemptInput{Epoch: 1, RequestID: fmt.Sprint(n.requests)})
	n.must(err)
	return out
}

func (n *gateNight) settle(a *model.NextAttemptResponse) {
	n.t.Helper()
	_, err := n.s.st.ReportAgent(n.t.Context(), n.run.ID, a.Agent.ID, model.ReportAgentInput{Epoch: 1, Outcome: model.AgentDone})
	n.must(err)
}

func (n *gateNight) update(a *model.NextAttemptResponse, in model.UpdateAttemptInput) *model.RunAttempt {
	n.t.Helper()
	in.Epoch = 1
	out, err := n.s.st.UpdateAttempt(n.t.Context(), n.run.ID, a.Attempt.ID, in)
	n.must(err)
	return out
}

// passSilently runs a pass in which GitHub does not answer what, does during in
// the meantime, and lets GitHub answer.
func (n *gateNight) passSilently(what string, during func()) {
	n.t.Helper()
	n.mu.Lock()
	n.silent, n.asked, n.answer, n.calls = what, make(chan struct{}), make(chan struct{}), nil
	n.mu.Unlock()
	done := make(chan struct{})
	go func() {
		defer close(done)
		n.l.pass(n.t.Context())
	}()
	defer func() {
		close(n.answer)
		<-done
	}()
	select {
	case <-n.asked:
		during()
	case <-done:
		n.t.Errorf("the pass never asked GitHub to %s", what)
	}
}

// TestSilentGitHubHoldsUpNobody: Worklode waits for GitHub without a lock. While
// GitHub does not answer the look at a pull request or the order to merge it,
// runs beat and take up other tasks, and a person writes to that very task.
func TestSilentGitHubHoldsUpNobody(t *testing.T) {
	for _, what := range []string{"GET 1", "PUT merge"} {
		t.Run(what, func(t *testing.T) {
			n := newGateNight(t)
			n.stop()
			other := n.newTask()
			n.start(n.task, other)
			n.passSilently(what, func() {
				// None of these has a time limit of its own, and GitHub answers only
				// after them.
				ended := make(chan struct{})
				go func() {
					defer close(ended)
					for name, do := range map[string]func() error{
						"a beat": func() error {
							_, err := n.s.st.RunnerBeat(t.Context(), n.run.ID, "kim", model.RunnerInput{Runner: "r1", Epoch: 1})
							return err
						},
						"a verdict on the task's change": func() error {
							r := n.review(1)
							return n.s.recordEvent(t.Context(), "cli", "review.round", map[string]any{}, func(tx *sql.Tx, eventID int64) error {
								_, err := store.SubmitReviewerRound(tx, n.now, r.ID, model.ReviewRoundInput{Verdict: "approved", Client: "cli",
									Heads: []model.ReviewHead{r.Pulls[0].ReviewHead}}, store.Reviewer{Actor: "kim", Person: true}, eventID)
								return err
							})
						},
						"a write to the task": func() error {
							return n.s.recordTaskEvent(t.Context(), "cli", "task.update", n.task, map[string]any{}, func(tx *sql.Tx, _ int64) error {
								return store.UpdateTaskFields(tx, n.now, n.task, new(model.Markdown("new")), nil, nil, nil, nil, nil, nil, nil, nil, nil)
							})
						},
					} {
						if err := do(); err != nil {
							t.Errorf("%s: %v", name, err)
						}
					}
					// The order holds its task back from the run, and no other.
					if what == "PUT merge" {
						if a := n.next().Attempt; a == nil || a.Task != other {
							t.Errorf("the run takes %+v, want %s", a, other)
						}
					}
				}()
				select {
				case <-ended:
				case <-time.After(20 * time.Second):
					t.Error("somebody waits for GitHub too")
				}
			})
			if !n.prs[1].closed {
				t.Error("GitHub answered, and #1 is not merged")
			}
		})
	}
}

// TestRunTakesUpWhatIsAboutToLand: a run that takes the task up while Worklode
// still looks at the pull request keeps it. No order goes out.
func TestRunTakesUpWhatIsAboutToLand(t *testing.T) {
	n := newGateNight(t)
	var a *model.NextAttemptResponse
	n.passSilently("GET 1", func() { a = n.next() })
	if a.Attempt == nil || a.Attempt.Task != n.task {
		t.Fatalf("the run took %+v, want %s", a, n.task)
	}
	if len(n.calls) != 0 || n.prs[1].closed {
		t.Errorf("wrote %q to GitHub, want nothing", n.calls)
	}
	if got := n.counted("worklode_review_landings_total", "merge", "held"); got != 1 {
		t.Errorf("counted %v landings that were held, want 1", got)
	}

	// Once the run has let go of it, Worklode lands it.
	n.pass("the run works on it")
	n.settle(a)
	n.update(a, model.UpdateAttemptInput{State: new(model.AttemptParked), ParkReason: new(model.ParkStopped)})
	n.pass("the run is done with it", "PUT merge")
}
