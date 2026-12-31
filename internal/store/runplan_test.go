package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func onPlan(l *model.RunLimits) { l.OnPlan = true }

// TestRunIsPaidAsItsStarterSaid: who starts a run says whether it draws on their
// subscription. A runner that pays another way neither takes it nor beats on
// it, whoever comes first, and leaves no trace.
func TestRunIsPaidAsItsStarterSaid(t *testing.T) {
	t.Parallel()
	for name, plan := range map[string]bool{"on a plan": true, "per token": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRunFixture(t)
			l := f.limits()
			l.OnPlan = plan
			r, err := f.s.StartRun(t.Context(), "stig", model.StartRunInput{Limits: l, PolicyVersion: "1"})
			if err != nil || r.Limits.OnPlan != plan {
				t.Fatalf("StartRun = %+v, %v", r, err)
			}
			beat := func(epoch int64, onPlan bool) (*model.Run, error) {
				return f.s.RunnerBeat(t.Context(), r.ID, "stig", model.RunnerInput{Runner: "r1", Epoch: epoch, OnPlan: onPlan})
			}
			_, err = beat(0, !plan)
			wantErr(t, "the first runner pays another way", err, ErrRunConflict)
			want := map[bool]string{true: "to be paid on the Claude plan of stig, and runner r1 would pay per token",
				false: "to be paid per token, and runner r1 would pay on the Claude plan of stig"}[plan]
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the refusal says %v", err)
			}
			if r = f.run(r.ID); r.Epoch != 0 || r.Runner != "" || r.RunnerSeenAt != nil || r.Limits.OnPlan != plan {
				t.Errorf("the refused runner left %+v", r)
			}
			if _, err = beat(0, plan); err != nil {
				t.Fatal(err)
			}
			seen := f.run(r.ID).RunnerSeenAt
			*f.now = f.now.Add(time.Minute)
			_, err = beat(1, !plan)
			wantErr(t, "a beat that pays another way", err, ErrRunConflict)
			_, err = beat(0, !plan)
			wantErr(t, "the same runner, now paying another way", err, ErrRunConflict)
			if r = f.run(r.ID); r.Epoch != 1 || !r.RunnerSeenAt.Equal(*seen) || r.Limits.OnPlan != plan {
				t.Errorf("the refused beats left %+v", r)
			}
			if _, err = beat(1, plan); err != nil {
				t.Error(err)
			}
		})
	}
}

// TestPlanRunTakesOnlyItsStartersTasks: a subscription is one person's. What
// that person did not file, is not assigned to and did not name stays where it
// is, and the preview counts it.
func TestPlanRunTakesOnlyItsStartersTasks(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	if err := f.s.CreateActor(t.Context(), "ann", "human", "Ann", false); err != nil {
		t.Fatal(err)
	}
	by := func(filed, assigned string) string {
		id := f.task().ID
		f.exec(`UPDATE tasks SET created_by = $2, assignee = nullif($3, '') WHERE id = $1`, id, filed, assigned)
		return id
	}
	filed, given, both := by("stig", ""), by("ann", "stig"), by("stig", "stig")
	others, others2, passedOn, anns := by("ann", ""), by("ann", ""), by("stig", "ann"), by("ann", "ann")

	preview := func(l model.RunLimits) (eligible []string, left map[string]string) {
		t.Helper()
		p, err := f.s.PreviewRun(t.Context(), "stig", l)
		if err != nil {
			t.Fatal(err)
		}
		left = map[string]string{}
		for _, e := range p.Eligible {
			eligible = append(eligible, e.ID)
		}
		for _, o := range p.Left {
			left[o.Task] = o.Reason
		}
		slices.Sort(eligible)
		return eligible, left
	}
	sorted := func(ids ...string) []string { slices.Sort(ids); return ids }

	// Paid per token, a run leaves what is assigned, and asks for nothing else.
	eligible, left := preview(f.limits())
	if want := sorted(filed, others, others2); !slices.Equal(eligible, want) || left[given] != runRefusals["assigned"] {
		t.Errorf("per token it takes %v and leaves %v, want it to take %v", eligible, left, want)
	}
	l := f.limits()
	l.OnPlan = true
	mine := sorted(filed, given, both)
	if eligible, left = preview(l); !slices.Equal(eligible, mine) {
		t.Errorf("on a plan it takes %v, want %v", eligible, mine)
	}
	for id, why := range map[string]string{others: "not-yours", others2: "not-yours", passedOn: "assigned", anns: "assigned"} {
		if left[id] != runRefusals[why] {
			t.Errorf("%s is left out because %q, want %q", id, left[id], runRefusals[why])
		}
	}
	if _, err := f.s.PreviewRun(t.Context(), "", l); err == nil {
		t.Error("a preview for nobody shows what nobody could start")
	}

	// The night agrees with the preview.
	r := f.start(onPlan)
	var took []string
	var held *model.NextAttemptResponse
	for range mine {
		held = f.mustNext(r)
		took = append(took, held.Attempt.Task)
	}
	if n := f.next(r); n.Reason != model.NoAttemptNoneReady || !slices.Equal(sorted(took...), mine) {
		t.Errorf("the run took %v and then %+v, want %v and no more", took, n, mine)
	}
	if rep, err := f.s.RunReport(t.Context(), r.ID); err != nil || rep.LeftOver != 0 {
		t.Errorf("the report counts %+v, %v, want nothing left over", rep, err)
	}

	// What the run holds, it goes on with, whoever has the task by now.
	f.exec(`UPDATE tasks SET created_by = 'ann', assignee = NULL WHERE id = $1`, held.Attempt.Task)
	f.settle(r, held.Agent.ID, usd, model.AgentCrashed)
	if g, err := f.s.StartAgent(t.Context(), r.ID, held.Attempt.ID, model.StartAgentInput{Epoch: 1, RequestID: f.req(), Purpose: model.AgentResume}); err != nil || g.Agent == nil {
		t.Errorf("another launch on a task that the run holds = %+v, %v", g, err)
	}
	f.end(r)

	// Naming a task is the starter's word for it.
	l.Tasks = []string{others}
	if eligible, _ = preview(l); !slices.Equal(eligible, l.Tasks) {
		t.Errorf("named, it takes %v, want %s", eligible, others)
	}
}

// TestPlanRunLeavesOthersPullRequests: that somebody sent a pull request back
// does not make its task the starter's.
func TestPlanRunLeavesOthersPullRequests(t *testing.T) {
	t.Parallel()
	for filed, goOn := range map[string]bool{"stig": true, "ann": false} {
		f := newRunFixture(t)
		if err := f.s.CreateActor(t.Context(), "ann", "human", "Ann", false); err != nil {
			t.Fatal(err)
		}
		_, first := f.leftPR(model.ParkReview)
		f.exec(`UPDATE tasks SET created_by = $2 WHERE id = $1`, first.Task, filed)
		*f.now = f.now.Add(8 * time.Hour)
		r := f.start(onPlan)
		if len(r.PullRequests) != 1 || r.PullRequests[0].GoOn != goOn {
			t.Errorf("filed by %s: the runner is asked to look at %+v, want GoOn %t", filed, r.PullRequests, goOn)
		}
		n := f.sentBack(r, model.SentBack{Repo: first.Repo, Number: 7, HeadSHA: "abc", By: "ada", At: f.now.Add(time.Hour)})
		if got := n.Attempt != nil; got != goOn {
			t.Errorf("filed by %s: the run took %+v, want %t", filed, n, goOn)
		}
	}
}

// TestNewRunReplacesOneNobodyTookUp: a run that no machine takes must not hold
// up the next start. One that a runner has taken up does.
func TestNewRunReplacesOneNobodyTookUp(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	if err := f.s.CreateActor(t.Context(), "ann", "human", "Ann", false); err != nil {
		t.Fatal(err)
	}
	f.task()
	start := func(who string) (*model.Run, error) {
		return f.s.StartRun(t.Context(), who, model.StartRunInput{Limits: f.limits(), PolicyVersion: "1"})
	}
	old, err := start("ann")
	if err != nil {
		t.Fatal(err)
	}
	// A machine may be about to take it. Until that is unlikely, only the person
	// who started it may start another in its place.
	r, err := start("ann")
	if err != nil {
		t.Fatalf("ann's run is in her own way: %v", err)
	}
	if old = f.run(old.ID); old.EndReason != model.RunEndReplaced || old.EndNote != "No night machine had taken it up when ann started the next one." {
		t.Errorf("the run it replaces = %+v", old)
	}
	old = r
	*f.now = f.now.Add(model.RunReplaceWait - time.Second)
	_, err = start("stig")
	wantErr(t, "a start in the place of somebody else's new run", err, ErrRunExists)
	if err != nil && !strings.Contains(err.Error(), fmt.Sprintf("run %d waits for a night machine, and ann started it only 4m59s ago; in 1s another person can", old.ID)) {
		t.Errorf("it says %q", err)
	}
	if old = f.run(old.ID); old.State != model.RunActive {
		t.Errorf("the refused start left %+v", old)
	}
	*f.now = f.now.Add(time.Second)
	if r, err = start("stig"); err != nil {
		t.Fatalf("a run that nobody took up is in the way: %v", err)
	}
	old = f.run(old.ID)
	if old.State != model.RunEnded || old.EndReason != model.RunEndReplaced || old.EndedAt == nil ||
		old.EndNote != "No night machine had taken it up when stig started the next one." {
		t.Errorf("the run it replaces = %+v", old)
	}
	if n := f.count(`SELECT count(*) FROM events WHERE type = 'run.ended' AND (payload->>'run')::bigint = $1
	                    AND payload->>'reason' = 'replaced' AND payload->>'by' = 'stig' AND payload->>'project' = 'horndb'`, old.ID); n != 1 {
		t.Errorf("%d events say so, want 1", n)
	}
	// A runner that comes for the old one finds it over, and gets no work.
	got, err := f.s.RunnerBeat(t.Context(), old.ID, "ann", model.RunnerInput{Runner: "late"})
	if err != nil || got.State != model.RunEnded {
		t.Fatalf("a runner that comes too late gets %+v, %v", got, err)
	}
	if n, err := f.s.NextAttempt(t.Context(), old.ID, model.NextAttemptInput{Epoch: 1, RequestID: f.req()}); err != nil || n.Reason != model.NoAttemptNotActive {
		t.Errorf("and gets %+v, %v", n, err)
	}

	if _, err := f.s.RunnerBeat(t.Context(), r.ID, "stig", model.RunnerInput{Runner: "r1"}); err != nil {
		t.Fatal(err)
	}
	*f.now = f.now.Add(2 * time.Hour) // a silent runner may come back
	_, err = start("ann")
	wantErr(t, "a start while a runner has the last one", err, ErrRunExists)
	if r = f.run(r.ID); r.State != model.RunActive {
		t.Errorf("the refused start left %+v", r)
	}
}
