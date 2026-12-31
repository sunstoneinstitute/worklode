package store

import (
	"slices"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// leftPR has a run open pull request 7 for a new task and leave it to a person.
func (f *runFixture) leftPR(reason model.ParkReason) (*model.Run, *model.RunAttempt) {
	f.Helper()
	f.task()
	r := f.start(nil)
	n := f.mustNext(r)
	f.settle(r, n.Agent.ID, usd, model.AgentDone)
	a := f.update(r, n.Attempt.ID, model.UpdateAttemptInput{State: new(model.AttemptParked), ParkReason: &reason,
		Note: new("it adds a migration"), HeadSHA: new("abc"), PRNumber: new(int64(7))})
	f.end(r)
	mustState(f.T, f.s, a.Task, "in_review")
	return r, a
}

func (f *runFixture) sentBack(r *model.Run, sent ...model.SentBack) *model.NextAttemptResponse {
	f.Helper()
	out, err := f.s.NextAttempt(f.Context(), r.ID, model.NextAttemptInput{Epoch: 1, RequestID: f.req(), SentBack: sent})
	if err != nil {
		f.Fatalf("NextAttempt: %v", err)
	}
	return out
}

// TestRunGoesOnWithWhatAPersonSentBack: requested changes make the next run
// take the task up again, on the same branch and pull request, once.
func TestRunGoesOnWithWhatAPersonSentBack(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	_, first := f.leftPR(model.ParkReview)
	asked := f.now.Add(time.Hour)
	*f.now = f.now.Add(8 * time.Hour)
	r := f.start(nil)
	want := model.RunPullRequest{Task: first.Task, Repo: "sunstone/horndb", Number: 7, Branch: first.Branch, HeadSHA: "abc", Since: first.StartedAt, GoOn: true}
	if len(r.PullRequests) != 1 || r.PullRequests[0] != want {
		t.Fatalf("the runner is told to look at %+v, want %+v", r.PullRequests, want)
	}

	if n := f.next(r); n.Reason != model.NoAttemptNoneReady {
		t.Fatalf("nobody sent it back, and the run took %+v", n)
	}
	ok := model.SentBack{Repo: want.Repo, Number: 7, HeadSHA: "abc", By: "ada", At: asked}
	for name, change := range map[string]func(*model.SentBack){
		"another repository":      func(b *model.SentBack) { b.Repo = "sunstone/other" },
		"another pull request":    func(b *model.SentBack) { b.Number = 8 },
		"somebody pushed":         func(b *model.SentBack) { b.HeadSHA = "def" },
		"asked before the run":    func(b *model.SentBack) { b.At = first.StartedAt },
		"nobody known asked":      func(b *model.SentBack) { b.By = "" },
		"nobody knows since when": func(b *model.SentBack) { b.At = time.Time{} },
	} {
		b := ok
		change(&b)
		if n := f.sentBack(r, b); n.Reason != model.NoAttemptNoneReady {
			t.Fatalf("%s: the run took %+v", name, n)
		}
	}

	// What a person waits for comes before new work, however urgent.
	urgent := f.task()
	f.exec(`UPDATE tasks SET priority = 'critical' WHERE id = $1`, urgent.ID)
	n := f.sentBack(r, ok)
	a := n.Attempt
	if a == nil || a.Task != first.Task {
		t.Fatalf("took %+v, want %s", n, first.Task)
	}
	if a.Branch != first.Branch || a.HeadSHA != "abc" || a.PRNumber != 7 || a.State != model.AttemptWorking || n.Agent.Purpose != model.AgentBuild {
		t.Errorf("attempt = %+v, want it on %s with #7 at abc", a, first.Branch)
	}
	if e := a.Earlier; e == nil || e.Review != "it adds a migration" || e.AnsweredAt == nil || !e.AnsweredAt.Equal(first.StartedAt) {
		t.Errorf("earlier = %+v, want what the review was for and since when nothing is answered", a.Earlier)
	}
	mustState(t, f.s, a.Task, "in_review")
	if by := f.count(`SELECT count(*) FROM events WHERE type = 'run.attempt_started' AND payload->>'sent_back_by' = 'ada'
	                     AND payload->>'pr_number' = '7'`); by != 1 {
		t.Errorf("%d events say who sent it back, want 1", by)
	}

	// A person was asked to look at it, so a person merges it.
	f.settle(r, n.Agent.ID, usd, model.AgentDone)
	f.update(r, a.ID, model.UpdateAttemptInput{HeadSHA: new("abd"), State: new(model.AttemptWaiting)})
	_, err := f.s.UpdateAttempt(t.Context(), r.ID, a.ID, model.UpdateAttemptInput{Epoch: 1, State: new(model.AttemptMerging)})
	wantErr(t, "merge what waits for a review", err, ErrRunConflict)

	f.park(r, a.ID, model.ParkReview)
	mustState(t, f.s, a.Task, "in_review")
	f.end(r)
	*f.now = f.now.Add(16 * time.Hour)
	r = f.start(func(l *model.RunLimits) { l.Kinds = []string{"bug", "chore", "feature"} })
	ok.HeadSHA = "abd"
	if n := f.sentBack(r, ok); n.Attempt != nil && n.Attempt.Task == first.Task {
		t.Error("the same request made a third run take it up")
	}
}

// TestRequestOutlivesARunThatDidNotAnswerIt: what a person asked for is not
// lost with a run that pushed nothing. One that failed at it does not try again
// unasked, or it would fail every night.
func TestRequestOutlivesARunThatDidNotAnswerIt(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		reason        model.ParkReason
		pushes        bool
		again, unread bool // taken up again unasked; the agent still gets the request
	}{
		"no money":            {model.ParkBudget, false, true, true},
		"stopped":             {model.ParkStopped, false, true, true},
		"an outage":           {model.ParkOutage, false, true, true},
		"crashed":             {model.ParkCrashed, false, false, true},
		"answered":            {model.ParkReview, true, false, false},
		"answered, then stop": {model.ParkStopped, true, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRunFixture(t)
			_, first := f.leftPR(model.ParkReview)
			back := model.SentBack{Repo: first.Repo, Number: 7, HeadSHA: "abc", By: "ada", At: f.now.Add(time.Hour)}
			*f.now = f.now.Add(8 * time.Hour)
			r := f.start(nil)
			n := f.sentBack(r, back)
			f.settle(r, n.Agent.ID, usd, model.AgentKilled)
			if tc.pushes {
				back.HeadSHA = "abd"
				f.update(r, n.Attempt.ID, model.UpdateAttemptInput{HeadSHA: &back.HeadSHA, SavedAt: new("")})
			} else {
				f.update(r, n.Attempt.ID, model.UpdateAttemptInput{SavedAt: new("a copy")})
			}
			second := f.park(r, n.Attempt.ID, tc.reason)
			f.end(r)

			*f.now = f.now.Add(16 * time.Hour)
			r = f.start(nil)
			if len(r.PullRequests) != 1 {
				t.Fatalf("the third runner is told to look at %+v", r.PullRequests)
			}
			if since := r.PullRequests[0].Since; since.Before(back.At) != tc.again {
				t.Errorf("a request must be newer than %s; the person's is of %s", since, back.At)
			}
			n = f.sentBack(r, back)
			if (n.Attempt != nil) != tc.again {
				t.Fatalf("sent back: attempt = %+v, want one: %t", n.Attempt, tc.again)
			}
			if n.Attempt == nil {
				f.end(r)
				n = f.mustNext(f.start(func(l *model.RunLimits) { l.Tasks = []string{first.Task} }))
			}
			want := first.StartedAt
			if !tc.unread {
				want = second.StartedAt
			}
			if got := n.Attempt.Earlier.AnsweredAt; got == nil || !got.Equal(want) {
				t.Errorf("answered up to %v, want %s", got, want)
			}
		})
	}
}

// TestRunGoesOnWithANamedPullRequest: naming the task is enough, and leaves the
// task to a person again when the run is gone.
func TestRunGoesOnWithANamedPullRequest(t *testing.T) {
	t.Parallel()
	for _, reason := range parkReasons {
		if reason == model.ParkDeploy {
			continue // it has merged
		}
		t.Run(string(reason), func(t *testing.T) {
			t.Parallel()
			f := newRunFixture(t)
			_, first := f.leftPR(reason)
			named := func(l *model.RunLimits) { l.Tasks = []string{first.Task} }
			l := f.limits()
			named(&l)
			p, err := f.s.PreviewRun(t.Context(), "stig", l)
			if err != nil {
				t.Fatal(err)
			}
			r := f.start(named)
			if len(r.PullRequests) != 1 || r.PullRequests[0].GoOn {
				t.Errorf("a run of named tasks looks at %+v, want #7 only to see whether it has merged", r.PullRequests)
			}
			n := f.next(r)
			if reason == model.ParkClosed {
				if len(p.Eligible) != 0 || len(p.Left) != 1 || p.Left[0].Reason != runRefusals["closed"] || n.Attempt != nil {
					t.Errorf("a pull request a person closed: preview %+v, attempt %+v", p, n.Attempt)
				}
				return
			}
			if len(p.Eligible) != 1 || n.Attempt == nil || n.Attempt.PRNumber != 7 || n.Attempt.HeadSHA != "abc" {
				t.Fatalf("preview %+v, attempt %+v, want #7 at abc", p, n)
			}
			// Its runner dies: the pull request still waits for a person.
			f.end(r)
			if _, err := f.s.SweepRuns(t.Context(), f.now.Add(24*time.Hour)); err != nil {
				t.Fatal(err)
			}
			mustState(t, f.s, first.Task, "in_review")
			if a := f.run(r.ID).Attempts[0]; a.State != model.AttemptParked || a.PRNumber != 7 || a.HeadSHA != "abc" {
				t.Errorf("after its runner died: %+v", a)
			}
		})
	}
}

// TestRunLeavesOtherPullRequests: only a pull request that a run opened, and
// that nobody closed, is a run's to go on with.
func TestRunLeavesOtherPullRequests(t *testing.T) {
	t.Parallel()
	pr := func(f *runFixture, task string, number int, state string) {
		f.exec(`INSERT INTO github_pull_requests (repo, number, title, state, task_id, head_ref, head_sha, url, opened_at)
		        VALUES ('sunstone/horndb', $2, 'x', $3, $1, 'b', 'abc', 'u', now())`, task, number, state)
	}
	for name, tc := range map[string]struct {
		spoil func(*runFixture, string)
		why   string
	}{
		"closed as GitHub said":  {func(f *runFixture, id string) { pr(f, id, 7, "closed") }, "closed"},
		"merged as GitHub said":  {func(f *runFixture, id string) { pr(f, id, 7, "merged") }, "closed"},
		"a second pull request":  {func(f *runFixture, id string) { pr(f, id, 7, "open"); pr(f, id, 8, "open") }, "pull-request"},
		"a person has the task":  {func(f *runFixture, id string) { f.exec(`UPDATE tasks SET assignee = 'stig' WHERE id = $1`, id) }, "assigned"},
		"the repository changed": {func(f *runFixture, id string) { f.exec(`UPDATE project_repos SET repo = 'sunstone/new'`) }, "not-a-runs"},
		"a person's pull request": {func(f *runFixture, id string) {
			f.exec(`UPDATE run_attempts SET pr_number = 0`)
		}, "not-a-runs"},
		"still as the run left it": {func(f *runFixture, id string) { pr(f, id, 7, "open") }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRunFixture(t)
			_, first := f.leftPR(model.ParkReview)
			tc.spoil(f, first.Task)
			l := f.limits()
			l.Tasks = []string{first.Task}
			p, err := f.s.PreviewRun(t.Context(), "stig", l)
			if err != nil {
				t.Fatal(err)
			}
			if tc.why == "" {
				if len(p.Eligible) != 1 {
					t.Errorf("preview = %+v, want it taken", p)
				}
			} else if len(p.Left) != 1 || p.Left[0].Reason != runRefusals[tc.why] {
				t.Errorf("left out = %+v, want %q", p.Left, runRefusals[tc.why])
			}

			r := f.start(nil)
			if slices.ContainsFunc(r.PullRequests, func(p model.RunPullRequest) bool { return p.GoOn }) != (tc.why == "") {
				t.Errorf("the runner is told to look at %+v", r.PullRequests)
			}
			n := f.sentBack(r, model.SentBack{Repo: first.Repo, Number: 7, HeadSHA: "abc", By: "ada", At: f.now.Add(time.Hour)})
			if (n.Attempt != nil) != (tc.why == "") {
				t.Errorf("sent back: attempt = %+v", n.Attempt)
			}
		})
	}
}

// TestReopenedTaskStartsAfresh: after an abandoned one, the pull request is
// not the new attempt's.
func TestReopenedTaskStartsAfresh(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	_, first := f.leftPR(model.ParkClosed)
	f.finish(first.Task, "in_review", "abandoned")
	if err := transition(t, f.s, *f.now, first.Task, "abandoned", "ready"); err != nil {
		t.Fatal(err)
	}
	n := f.mustNext(f.start(func(l *model.RunLimits) { l.Tasks = []string{first.Task} }))
	if a := n.Attempt; a.PRNumber != 0 || a.HeadSHA != "" || a.Earlier == nil || a.Earlier.PRNumber != 7 || a.Earlier.Review != "" {
		t.Errorf("attempt = %+v, earlier %+v, want one of its own", a, a.Earlier)
	}
	mustState(t, f.s, first.Task, "in_progress")
}

// TestBeatWithALongHistory: a runner's beat stays quick after many runs. Postgres
// would compile the read of what earlier runs left, which took 15 seconds here.
func TestBeatWithALongHistory(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	old, a := f.leftPR(model.ParkReview)
	const attempts, left = 6000, 60
	f.exec(`INSERT INTO tasks (id, project_id, title, body, priority, state, kind, concern, created_by, created_at, updated_at)
	  SELECT 'WL-' || (100000 + g), project_id, 't', '', priority, CASE WHEN g <= $2::int THEN 'in_review' ELSE 'merged' END,
	         kind, concern, created_by, created_at, updated_at FROM tasks, generate_series(1, $3::int) g WHERE id = $1`, a.Task, left, attempts)
	f.exec(`INSERT INTO run_attempts (run_id, task_id, request_id, lease_id, repo, branch, worktree, budget_micros, head_sha, pr_number,
	         started_at, updated_at, state, park_reason, ended_at)
	  SELECT run_id, 'WL-' || (100000 + g), 'x' || g, lease_id, repo, 'b' || g, worktree, 1, md5(g::text), 100000 + g,
	         started_at, updated_at, state, park_reason, ended_at FROM run_attempts, generate_series(1, $3::int) g WHERE id = $1 AND run_id = $2`,
		a.ID, old.ID, attempts)
	f.exec(`ANALYZE`)
	r := f.start(nil)
	at := time.Now()
	r, err := f.s.RunnerBeat(t.Context(), r.ID, "stig", model.RunnerInput{Runner: "r1", Epoch: 1})
	if err != nil || len(r.PullRequests) != maxPullRequests {
		t.Fatalf("the runner is told of %d pull requests, %v, want %d", len(r.PullRequests), err, maxPullRequests)
	}
	if took := time.Since(at); took > 5*time.Second {
		t.Errorf("a beat took %s", took)
	}
}
