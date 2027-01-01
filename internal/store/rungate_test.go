package store

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

const runRepo = "sunstone/horndb"

// newRunGateFixture is a runFixture whose project has the review gate in mode,
// with the reviewer agent bot and the people a and b.
func newRunGateFixture(t *testing.T, mode string) *runFixture {
	t.Helper()
	f := newRunFixture(t)
	for id, kind := range map[string]string{"bot": "agent", "a": "human", "b": "human"} {
		if err := f.s.CreateActor(t.Context(), id, kind, id, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.s.EnsureServiceActor(t.Context(), GateActorID, "Worklode"); err != nil {
		t.Fatal(err)
	}
	setGate(t, f.s, mode)
	return f
}

// built has the run take a task and finish its change: pull request 7 at headA,
// which GitHub has told Worklode of. says is what the runner sends as
// needs_person, nil for nothing.
func (f *runFixture) built(r *model.Run, says *[]string) *model.RunAttempt {
	f.Helper()
	n := f.mustNext(r)
	f.settle(r, n.Agent.ID, usd, model.AgentDone)
	putPR(f.T, f.s, n.Attempt.Task, prHead(runRepo, 7, headA))
	a := f.update(r, n.Attempt.ID, model.UpdateAttemptInput{State: new(model.AttemptWaiting), HeadSHA: new(headA),
		PRNumber: new(int64(7)), NeedsPerson: says})
	gateReviews(f.T, f.s)
	return a
}

// round casts a verdict on pull request 7 at sha, at the time it is now.
func (f *runFixture) round(v, sha string, by Reviewer, change ...func(*model.ReviewRoundInput)) *model.Review {
	f.Helper()
	list := openReviews(f.T, f.s)
	if len(list) != 1 {
		f.Fatalf("%d reviews are open, want 1", len(list))
	}
	in := verdict(v, prHead(runRepo, 7, sha))
	for _, c := range change {
		c(&in)
	}
	var out *model.Review
	if err := gateTx(f.T, f.s, func(tx *sql.Tx, eventID int64) (err error) {
		out, err = SubmitReviewerRound(tx, *f.now, list[0].ID, in, by, eventID)
		return err
	}); err != nil {
		f.Fatalf("%s by %s: %v", v, by.Actor, err)
	}
	return out
}

// gate is what the run reads of its last attempt.
func (f *runFixture) gate(r *model.Run) *model.RunGate {
	f.Helper()
	got := f.run(r.ID)
	return got.Attempts[len(got.Attempts)-1].Gate
}

// posted records that every status is out on GitHub, and that no deploy order
// holds sha.
func (f *runFixture) posted(sha string) {
	f.Helper()
	dueStatuses(f.T, f.s)
	if err := f.s.RecordMergeStatus(f.Context(), MergeStatus{Repo: runRepo, SHA: sha}); err != nil {
		f.Fatal(err)
	}
}

func (f *runFixture) landings() (land, undo []GateLanding) {
	f.Helper()
	land, undo, err := f.s.DueGateLandings(f.Context())
	if err != nil {
		f.Fatal(err)
	}
	return land, undo
}

func (f *runFixture) requestLanding(l GateLanding, op string) error {
	return f.s.Tx(f.Context(), func(tx *sql.Tx) error { return RequestLanding(tx, *f.now, l, op) })
}

// TestRunReadsTheGate: a run reads the gate of its pull request with the run
// itself, from before there is one until it is decided, with who asks for changes
// and where the words are.
func TestRunReadsTheGate(t *testing.T) {
	t.Parallel()
	f := newRunGateFixture(t, "off")
	f.task()
	r := f.start(nil)
	n := f.mustNext(r)
	if n.Attempt.Gate != nil || f.gate(r) != nil {
		t.Fatalf("gate = %+v with review_gate off, want none", n.Attempt.Gate)
	}
	setGate(t, f.s, "advisory")
	want := func(when, state, summary, head string) *model.RunGate {
		t.Helper()
		g := f.gate(r)
		if g == nil {
			t.Fatalf("%s: no gate", when)
		}
		if g.State != state || g.Summary != summary || g.HeadSHA != head {
			t.Errorf("%s: gate = %+v, want %s (%s) at %q", when, g, state, summary, head)
		}
		return g
	}
	g := want("no pull request", "missing", "No pull request yet", "")
	if g.Mode != "advisory" || g.AnsweredAt == nil || !g.AnsweredAt.Equal(n.Agent.StartedAt) {
		t.Errorf("gate = %+v, want advisory, and answered up to %s", g, n.Agent.StartedAt)
	}
	f.settle(r, n.Agent.ID, usd, model.AgentDone)
	a := f.update(r, n.Attempt.ID, model.UpdateAttemptInput{State: new(model.AttemptWaiting), HeadSHA: new(headA),
		PRNumber: new(int64(7)), NeedsPerson: new([]string{})})
	if a.Gate == nil || a.Gate.State != "missing" {
		t.Errorf("the answer to a change has the gate %+v, want missing", a.Gate)
	}
	want("GitHub has not told Worklode", "missing", "Worklode knows of no open pull request #7", "")
	putPR(t, f.s, a.Task, prHead(runRepo, 7, headA))
	if g := want("no review yet", "missing", "Waits for a review by bot", headA); g.Review != 0 {
		t.Errorf("review = %d before one is open", g.Review)
	}
	gateReviews(t, f.s)
	id := want("open", "missing", "Waits for a review by bot", headA).Review
	if id == 0 {
		t.Error("the open review is not named")
	}

	// The reviewer agent asks for changes in a thread, a person in a verdict.
	asks := f.now.Add(time.Minute)
	*f.now = asks
	rev := f.round("changes_requested", headA, theBot(), func(in *model.ReviewRoundInput) {
		in.Threads = []model.OpenThreadInput{changeRequest(runRepo)}
	})
	g = want("the bot rejects", "rejected", "1 change request is open", headA)
	if want := []model.GateRequest{{By: "bot", At: asks, Review: id}}; !slices.Equal(g.Asked, want) {
		t.Errorf("asked = %+v, want %+v", g.Asked, want)
	}
	*f.now = f.now.Add(time.Minute)
	f.round("changes_requested", headA, person("a"))
	g = want("a person rejects too", "rejected", "a asks for changes", headA)
	if want := []model.GateRequest{{By: "bot", At: asks, Review: id}, {By: "a", Person: true, At: *f.now, Review: id}}; !slices.Equal(g.Asked, want) {
		t.Errorf("asked = %+v, want %+v", g.Asked, want)
	}

	// A push of a rebase that began before answers neither, though the verdict no
	// longer counts. The next agent answers both.
	putPR(t, f.s, a.Task, prHead(runRepo, 7, headB))
	f.update(r, a.ID, model.UpdateAttemptInput{HeadSHA: new(headB), NeedsPerson: new([]string{})})
	gateReviews(t, f.s)
	g = want("a push", "rejected", "1 change request is open", headB)
	if want := []model.GateRequest{{By: "bot", At: asks, Review: id}}; !slices.Equal(g.Asked, want) {
		t.Errorf("asked = %+v, want %+v", g.Asked, want)
	}
	if !g.AnsweredAt.Equal(n.Agent.StartedAt) {
		t.Errorf("answered_at = %s after a push, want the agent's start %s", g.AnsweredAt, n.Agent.StartedAt)
	}
	*f.now = f.now.Add(time.Minute)
	repair, err := f.s.StartAgent(t.Context(), r.ID, a.ID, model.StartAgentInput{Epoch: 1, RequestID: f.req(), Purpose: model.AgentRepair})
	if err != nil {
		t.Fatal(err)
	}
	if g = f.gate(r); !g.AnsweredAt.Equal(repair.Agent.StartedAt) || g.Asked[0].At.After(*g.AnsweredAt) {
		t.Errorf("gate = %+v, want nothing asked since the repair of %s", g, repair.Agent.StartedAt)
	}
	f.settle(r, repair.Agent.ID, usd, model.AgentDone)
	f.update(r, a.ID, model.UpdateAttemptInput{State: new(model.AttemptWaiting)})

	f.round("approved", headB, theBot(), func(in *model.ReviewRoundInput) { in.Resolve = []int64{rev.Threads[0].ID} })
	g = want("the bot approves", "needs_person", "Approved by bot. A person must approve too: a asked for changes earlier", headB)
	if len(g.Asked) != 0 || !slices.Equal(g.NeedsPerson, []string{"a asked for changes earlier"}) {
		t.Errorf("gate = %+v, want nobody asking and one reason for a person", g)
	}
	f.round("approved", headB, person("a"))
	want("the person approves", "approved", "Approved by a", headB)

	// The next runner reads the same of what a run left, and so does the report.
	f.park(r, a.ID, model.ParkReview)
	f.end(r)
	rep, err := f.s.RunReport(t.Context(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.NeedsYou) != 1 || rep.NeedsYou[0].Gate == nil || rep.NeedsYou[0].Gate.State != "approved" {
		t.Errorf("the report has %+v, want its gate", rep.NeedsYou)
	}
	f.task()
	if next := f.start(nil); len(next.PullRequests) != 1 || next.PullRequests[0].Gate == nil || next.PullRequests[0].Gate.Summary != "Approved by a" {
		t.Errorf("the next runner is told %+v, want the gate of #7", next.PullRequests)
	}
}

// TestEnforcedGateHoldsARunsMerge: under enforce a run gets leave to merge only
// for the commit the gate has approved. Under the other modes nothing changes
// (WL-REQ-1777).
func TestEnforcedGateHoldsARunsMerge(t *testing.T) {
	t.Parallel()
	nothing := new([]string{})
	for name, tc := range map[string]struct {
		says  *[]string // needs_person
		do    func(f *runFixture, a *model.RunAttempt)
		state string // the one that refuses, "" for none
		why   string
	}{
		"missing":  {says: nothing, state: "missing", why: "Waits for a review by bot"},
		"approved": {says: nothing, do: func(f *runFixture, _ *model.RunAttempt) { f.round("approved", headA, theBot()) }},
		"rejected": {says: nothing, do: func(f *runFixture, _ *model.RunAttempt) { f.round("changes_requested", headA, theBot()) },
			state: "rejected", why: "bot asks for changes"},
		"needs a person": {says: new([]string{"It changes the CI settings"}), do: func(f *runFixture, _ *model.RunAttempt) { f.round("approved", headA, theBot()) },
			state: "needs_person", why: "says: It changes the CI settings"},
		"needs a person, and one approved": {says: new([]string{"It changes the CI settings"}),
			do: func(f *runFixture, _ *model.RunAttempt) { f.round("approved", headA, person("b")) }},
		"the run has not said": {do: func(f *runFixture, _ *model.RunAttempt) { f.round("approved", headA, theBot()) },
			state: "needs_person", why: "has not said"},
		"outdated": {says: nothing, do: func(f *runFixture, a *model.RunAttempt) {
			f.round("approved", headA, theBot())
			putPR(f.T, f.s, a.Task, prHead(runRepo, 7, headB))
			f.exec(`UPDATE run_attempts SET head_sha = $1`, headB)
		}, state: "outdated", why: "Changed since its last review"},
		"Worklode has not heard of the push": {says: nothing, do: func(f *runFixture, _ *model.RunAttempt) {
			f.round("approved", headA, theBot())
			f.exec(`UPDATE run_attempts SET head_sha = $1`, headB)
		}, state: "unknown", why: "Worklode knows it at " + headA},
		"Worklode does not know it": {says: nothing, do: func(f *runFixture, _ *model.RunAttempt) {
			f.exec(`UPDATE run_attempts SET pr_number = 8`)
		}, state: "unknown", why: "knows of no open pull request"},
		"it has merged": {says: nothing, do: func(f *runFixture, _ *model.RunAttempt) {
			f.exec(`UPDATE github_pull_requests SET state = 'merged'`)
		}},
	} {
		for _, mode := range []string{"enforce", "advisory", "off"} {
			t.Run(name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				f := newRunGateFixture(t, "enforce")
				f.s.metrics = newStoreMetrics(prometheus.NewRegistry())
				f.task()
				r := f.start(nil)
				a := f.built(r, tc.says)
				if tc.do != nil {
					tc.do(f, a)
				}
				setGate(t, f.s, mode)
				got, err := f.s.UpdateAttempt(t.Context(), r.ID, a.ID, model.UpdateAttemptInput{Epoch: 1, State: new(model.AttemptMerging)})
				if tc.state == "" || mode != "enforce" {
					if err != nil || got.State != model.AttemptMerging {
						t.Errorf("merging: %+v, %v, want leave to merge", got, err)
					}
					return
				}
				wantErr(t, "merging", err, ErrRunConflict)
				if err != nil && !strings.Contains(err.Error(), tc.why) {
					t.Errorf("err = %q, want it to say %q", err, tc.why)
				}
				if s := f.run(r.ID).Attempts[0].State; s != model.AttemptWaiting {
					t.Errorf("the refused attempt is %s, want it as it was", s)
				}
				if n := testutil.ToFloat64(f.s.metrics.runs.gateRefusals.WithLabelValues(tc.state)); n != 1 {
					t.Errorf("worklode_run_gate_refusals_total{state=%q} = %v, want 1", tc.state, n)
				}
			})
		}
	}
}

// TestGateIsAskedEachTime: an approval that goes while the change is in the queue
// takes the leave to merge with it.
func TestGateIsAskedEachTime(t *testing.T) {
	t.Parallel()
	f := newRunGateFixture(t, "enforce")
	f.task()
	r := f.start(nil)
	a := f.built(r, new([]string{}))
	f.round("approved", headA, theBot())
	merging := model.UpdateAttemptInput{State: new(model.AttemptMerging)}
	f.update(r, a.ID, merging)
	f.update(r, a.ID, merging)
	f.round("changes_requested", headA, person("a"))
	merging.Epoch = 1
	_, err := f.s.UpdateAttempt(t.Context(), r.ID, a.ID, merging)
	wantErr(t, "merging after a person's no", err, ErrRunConflict)
	// The run may still take it out of the queue and put it away.
	f.update(r, a.ID, model.UpdateAttemptInput{State: new(model.AttemptWaiting)})
	f.park(r, a.ID, model.ParkReview)
}

// TestRunReasonsNeedAPerson: what a run's rules leave to a person needs one at
// the gate too, for the commit the run said it of, whatever it was parked for
// (WL-REQ-1325).
func TestRunReasonsNeedAPerson(t *testing.T) {
	t.Parallel()
	f := newRunGateFixture(t, "enforce")
	f.task()
	r := f.start(nil)
	a := f.built(r, nil)
	if a.NeedsPerson != nil {
		t.Errorf("needs_person = %v before the runner said anything", *a.NeedsPerson)
	}
	needs := func(when string, want ...string) {
		t.Helper()
		if got := f.gate(r).NeedsPerson; !slices.Equal(got, want) {
			t.Errorf("%s: a person is needed for %q, want %q", when, got, want)
		}
	}
	needs("not said", "unattended run 1 has not said whether its rules leave it to a person")
	long := strings.Repeat("ø", 200)
	a = f.update(r, a.ID, model.UpdateAttemptInput{NeedsPerson: new([]string{" It changes\n the CI settings ", "", long, long})})
	if a.NeedsPerson == nil || len(*a.NeedsPerson) != 2 || (*a.NeedsPerson)[0] != "It changes the CI settings" ||
		len((*a.NeedsPerson)[1]) > 300 || !strings.HasSuffix((*a.NeedsPerson)[1], "ø…") {
		t.Errorf("needs_person = %v, want two lines, the long one cut", a.NeedsPerson)
	}
	a = f.update(r, a.ID, model.UpdateAttemptInput{NeedsPerson: new([]string{"It changes the CI settings"})})
	needs("said", "unattended run 1 says: It changes the CI settings")
	if n := f.count(`SELECT count(*) FROM events WHERE payload->'needs_person' = '["It changes the CI settings"]' AND payload->>'head_sha' = $1`, headA); n != 1 {
		t.Errorf("%d events have the reason, want 1", n)
	}
	f.update(r, a.ID, model.UpdateAttemptInput{HeadSHA: new(headA)})
	needs("the same commit again", "unattended run 1 says: It changes the CI settings")

	// The agent alone does not land it, and what it was parked for does not matter.
	f.round("approved", headA, theBot())
	f.posted(headA)
	f.park(r, a.ID, model.ParkChecks)
	if land, _ := f.landings(); len(land) != 0 {
		t.Errorf("an agent's approval lands %+v", land)
	}
	_, err := f.s.UpdateAttempt(t.Context(), r.ID, a.ID, model.UpdateAttemptInput{Epoch: 1, NeedsPerson: new([]string{})})
	wantErr(t, "taking the reason back after the end", err, ErrRunConflict)

	// The next run goes on with the commit. Its silence takes nothing back, and
	// its word does.
	f.end(r)
	*f.now = f.now.Add(time.Hour)
	r2 := f.start(only(&model.Task{ID: a.Task}))
	n := f.mustNext(r2)
	r = r2
	needs("a later run", "unattended run 1 says: It changes the CI settings")
	f.update(r2, n.Attempt.ID, model.UpdateAttemptInput{NeedsPerson: new([]string{})})
	needs("a later run lets it merge")
	f.update(r2, n.Attempt.ID, model.UpdateAttemptInput{NeedsPerson: new([]string{"It changes the CI settings"})})
	needs("a later run says the same", "unattended run 2 says: It changes the CI settings")

	// Another commit is another question.
	f.settle(r2, n.Agent.ID, usd, model.AgentDone)
	putPR(t, f.s, a.Task, prHead(runRepo, 7, headB))
	if got := f.update(r2, n.Attempt.ID, model.UpdateAttemptInput{HeadSHA: new(headB)}); got.NeedsPerson != nil {
		t.Errorf("needs_person = %v after a push, want nothing said", *got.NeedsPerson)
	}
	f.update(r2, n.Attempt.ID, model.UpdateAttemptInput{NeedsPerson: new([]string{})})
	needs("a commit the rules let merge")
	f.park(r2, n.Attempt.ID, model.ParkStopped)

	// When somebody else pushes, the last word of the runs stands.
	putPR(t, f.s, a.Task, prHead(runRepo, 7, headC))
	needs("somebody pushed")
	if g := f.gate(r2); g.HeadSHA != headC {
		t.Errorf("gate = %+v, want it at the new commit", g)
	}
	// Back at the first commit, what was said of that counts.
	putPR(t, f.s, a.Task, prHead(runRepo, 7, headA))
	needs("back at the first commit", "unattended run 1 says: It changes the CI settings")
}

// TestReasonsOutliveAPush: a push that no run has judged takes back nothing that
// the last run left to a person, whoever pushed: the reviewer agent alone does not
// land it, and a person does (WL-REQ-1325).
func TestReasonsOutliveAPush(t *testing.T) {
	t.Parallel()
	dies := func(f *runFixture, _ *model.Run) {
		*f.now = f.now.Add(26 * time.Hour)
		if n, err := f.s.SweepRuns(f.Context(), *f.now); err != nil || n != 1 {
			f.Fatalf("swept %d, %v, want the attempt whose runner is gone", n, err)
		}
	}
	for name, do := range map[string]func(f *runFixture){
		"somebody else pushes": func(f *runFixture) {
			r := f.start(nil)
			a := f.built(r, new([]string{"It adds a migration"}))
			f.park(r, a.ID, model.ParkReview)
			f.end(r)
			putPR(f.T, f.s, a.Task, prHead(runRepo, 7, headB))
		},
		"the runner dies before it can say that it pushed": func(f *runFixture) {
			r := f.start(nil)
			a := f.built(r, new([]string{}))
			putPR(f.T, f.s, a.Task, prHead(runRepo, 7, headB))
			dies(f, r)
		},
		"so does that of the second run": func(f *runFixture) {
			r := f.start(nil)
			a := f.built(r, new([]string{}))
			f.park(r, a.ID, model.ParkStopped)
			f.end(r)
			r = f.start(only(&model.Task{ID: a.Task}))
			n := f.mustNext(r)
			f.settle(r, n.Agent.ID, usd, model.AgentDone)
			putPR(f.T, f.s, a.Task, prHead(runRepo, 7, headB))
			dies(f, r)
		},
		"or before it can say that it opened one": func(f *runFixture) {
			r := f.start(nil)
			n := f.mustNext(r)
			f.settle(r, n.Agent.ID, usd, model.AgentDone)
			on := func(p *PullRequest) { p.HeadRef, p.Draft = n.Attempt.Branch, true }
			putPR(f.T, f.s, n.Attempt.Task, prHead(runRepo, 7, headB), on)
			dies(f, r)
			putPR(f.T, f.s, n.Attempt.Task, prHead(runRepo, 7, headB), on, func(p *PullRequest) {
				p.Draft, p.UpdatedAt = false, p.UpdatedAt.Add(time.Hour)
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRunGateFixture(t, "enforce")
			f.task()
			do(f)
			gateReviews(t, f.s)
			f.round("approved", headB, theBot())
			f.posted(headB)
			if g := openReviews(t, f.s)[0].Gate; g.State != "needs_person" || len(g.NeedsPerson) != 1 {
				t.Errorf("gate = %+v, want it to need a person, and to say why", g)
			}
			if land, _ := f.landings(); len(land) != 0 {
				t.Errorf("an agent's approval lands %+v", land)
			}
			f.round("approved", headB, person("a"))
			f.posted(headB)
			if land, _ := f.landings(); len(land) != 1 {
				t.Errorf("land = %+v once a person approved, want it", land)
			}
		})
	}
}

// onGitHub is a review on pull request 7 there, a minute later. writer is whether by
// may write to the repository, nil while nobody knows.
func (f *runFixture) onGitHub(by, state string, writer *bool) {
	f.Helper()
	*f.now = f.now.Add(time.Minute)
	f.stored(Review{Reviewer: by, State: state, SubmittedAt: *f.now, Writer: writer})
}

func (f *runFixture) stored(r Review) {
	f.Helper()
	r.Repo, r.PRNumber = runRepo, 7
	if err := f.s.Tx(f.Context(), func(tx *sql.Tx) error { return UpsertReview(tx, r) }); err != nil {
		f.Fatal(err)
	}
}

// TestRequestOnGitHubNeedsAPerson: who asks for changes to a run's pull request on
// GitHub holds it, when that is a person who may write to the repository, as long as
// the review stands there (WL-REQ-1777).
func TestRequestOnGitHubNeedsAPerson(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		do  func(f *runFixture)
		who []string
	}{
		"somebody asks":         {func(f *runFixture) { f.onGitHub("ann", "changes_requested", new(true)) }, []string{"ann"}},
		"nobody knows who":      {func(f *runFixture) { f.onGitHub("ann", "changes_requested", nil) }, []string{"ann"}},
		"who may not write":     {func(f *runFixture) { f.onGitHub("guest", "changes_requested", new(false)) }, nil},
		"an agent":              {func(f *runFixture) { f.onGitHub("Agent-Login", "changes_requested", new(true)) }, nil},
		"a person Worklode has": {func(f *runFixture) { f.onGitHub("Kim-Login", "changes_requested", new(true)) }, []string{"Kim-Login"}},
		"and then a push": {func(f *runFixture) {
			f.onGitHub("ann", "changes_requested", new(true))
			putPR(f.T, f.s, openReviews(f.T, f.s)[0].Task, prHead(runRepo, 7, headB))
			f.round("approved", headB, theBot())
		}, []string{"ann"}},
		"a comment after it": {func(f *runFixture) {
			f.onGitHub("ann", "changes_requested", new(true))
			f.onGitHub("ann", "commented", nil)
		}, []string{"ann"}},
		"somebody else approves there": {func(f *runFixture) {
			f.onGitHub("ann", "changes_requested", new(true))
			f.onGitHub("ben", "changes_requested", new(true))
			f.onGitHub("ben", "approved", nil)
		}, []string{"ann"}},
		"dismissed, and told late of the request": {func(f *runFixture) {
			f.onGitHub("ann", "dismissed", nil)
			f.stored(Review{Reviewer: "ann", State: "changes_requested", SubmittedAt: *f.now})
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRunGateFixture(t, "enforce")
			for id, login := range map[string]string{"bot": "agent-login", "a": "kim-login"} {
				if _, err := f.s.db.Exec(`UPDATE actors SET github_username = $2 WHERE id = $1`, id, login); err != nil {
					t.Fatal(err)
				}
			}
			f.task()
			r := f.start(nil)
			a := f.built(r, new([]string{}))
			f.round("approved", headA, theBot())
			f.park(r, a.ID, model.ParkWaits)
			f.end(r)
			tc.do(f)
			want, state := []string{}, "approved"
			for _, by := range tc.who {
				want, state = append(want, by+" asked for changes on GitHub"), "needs_person"
			}
			g := openReviews(t, f.s)[0].Gate
			if g.State != state || !slices.Equal(g.NeedsPerson, want) && len(want)+len(g.NeedsPerson) > 0 {
				t.Errorf("gate = %+v, want %s for %q", g, state, want)
			}
		})
	}
	t.Run("no run's pull request", func(t *testing.T) {
		t.Parallel()
		f := newRunGateFixture(t, "enforce")
		putPR(t, f.s, f.task().ID, prHead(runRepo, 7, headA))
		gateReviews(t, f.s)
		f.round("approved", headA, theBot())
		f.onGitHub("ann", "changes_requested", new(true))
		if g := openReviews(t, f.s)[0].Gate; g.State != "approved" {
			t.Errorf("gate = %+v, want it as it is for everybody's", g)
		}
	})
}

// TestOrderOfADeadRunner: the merge that a run ordered before its runner died is
// taken back once the change is not approved any more, and not before.
func TestOrderOfADeadRunner(t *testing.T) {
	t.Parallel()
	f := newRunGateFixture(t, "enforce")
	f.task()
	r := f.start(nil)
	a := f.built(r, new([]string{}))
	f.round("approved", headA, person("a"))
	f.posted(headA)
	f.update(r, a.ID, model.UpdateAttemptInput{State: new(model.AttemptMerging)})
	*f.now = f.now.Add(26 * time.Hour)
	if n, err := f.s.SweepRuns(t.Context(), *f.now); err != nil || n != 1 {
		t.Fatalf("swept %d, %v, want one", n, err)
	}
	land, undo := f.landings()
	if len(land) != 1 || !land[0].Unsure || len(undo) != 0 {
		t.Errorf("approved: land %+v, undo %+v, want it looked up on GitHub", land, undo)
	}
	f.round("changes_requested", headA, person("a"))
	if land, undo = f.landings(); len(land) != 0 || len(undo) != 1 || undo[0].HeadSHA != headA || undo[0].BaseRef != "main" {
		t.Errorf("rejected: land %+v, undo %+v, want the order taken back", land, undo)
	}
}

// TestAPersonsOwnPullIsNoRuns: what a run said of its own work says nothing about
// the pull request of somebody who does the task after it.
func TestAPersonsOwnPullIsNoRuns(t *testing.T) {
	t.Parallel()
	f := newRunGateFixture(t, "enforce")
	f.task()
	r := f.start(nil)
	n := f.mustNext(r)
	f.settle(r, n.Agent.ID, usd, model.AgentBlocked)
	f.park(r, n.Attempt.ID, model.ParkBlocked)
	f.end(r)
	putPR(t, f.s, n.Attempt.Task, prHead(runRepo, 7, headA), func(p *PullRequest) { p.HeadRef = n.Attempt.Branch })
	gateReviews(t, f.s)
	f.round("approved", headA, theBot())
	if g := openReviews(t, f.s)[0].Gate; g.State != "approved" {
		t.Errorf("gate = %+v, want it approved", g)
	}
}

// TestLoopLeavesARunsPullAlone: while a run holds a task, Worklode lands nothing
// of it, and says so. Once the run has handed it over, it does.
func TestLoopLeavesARunsPullAlone(t *testing.T) {
	t.Parallel()
	f := newRunGateFixture(t, "enforce")
	f.task()
	r := f.start(nil)
	a := f.built(r, new([]string{}))
	f.round("approved", headA, theBot())
	f.posted(headA)
	it := GateLanding{Repo: runRepo, Number: 7, HeadSHA: headA, BaseRef: "main", Task: a.Task}
	held := func(when string) {
		t.Helper()
		if land, undo := f.landings(); len(land)+len(undo) != 0 {
			t.Errorf("%s: land %+v, undo %+v, want neither", when, land, undo)
		}
		if err := f.requestLanding(it, "merge"); !errors.Is(err, ErrRunHolds) {
			t.Errorf("%s: landing: err = %v, want ErrRunHolds", when, err)
		}
		got := openReviews(t, f.s)[0].Pulls[0].Landing
		if want := "Unattended run 1 holds its task, and merges it or hands it over"; got != want {
			t.Errorf("%s: the review says %q, want %q", when, got, want)
		}
	}
	held("waiting for checks")
	f.update(r, a.ID, model.UpdateAttemptInput{State: new(model.AttemptMerging)})
	held("merging")
	// The attempt holds it, and not the lease.
	f.exec(`UPDATE leases SET released_at = now()`)
	held("somebody ended the lease")
	f.end(r)
	held("the run is over, and its runner has not put it away")

	f.park(r, a.ID, model.ParkStopped)
	land, undo := f.landings()
	if len(land) != 1 || land[0].HeadSHA != headA || len(undo) != 0 {
		t.Fatalf("handed over: land %+v, undo %+v, want one to land", land, undo)
	}
	if got := openReviews(t, f.s)[0].Pulls[0].Landing; got != "" {
		t.Errorf("handed over: the review says %q", got)
	}

	// What is being landed is not handed out, and only while it is.
	if err := f.requestLanding(land[0], "auto_merge"); err != nil {
		t.Fatal(err)
	}
	r2 := f.start(only(&model.Task{ID: a.Task}))
	if n := f.next(r2); n.Reason != model.NoAttemptNoneReady {
		t.Errorf("a run took up what Worklode is landing: %+v", n)
	}
	if err := f.s.SettleLanding(t.Context(), land[0], "auto_merge", "ok", "", nil); err != nil {
		t.Fatal(err)
	}
	n := f.mustNext(r2)

	// An agent works on it: the old order is taken back, and nothing new is given.
	land, undo = f.landings()
	if len(land) != 0 || len(undo) != 1 || undo[0].Op != "auto_merge" {
		t.Errorf("an agent is at work: land %+v, undo %+v, want the auto-merge taken back", land, undo)
	}
	// Later, the run may have put it in the queue itself.
	f.settle(r2, n.Agent.ID, usd, model.AgentDone)
	f.update(r2, n.Attempt.ID, model.UpdateAttemptInput{State: new(model.AttemptWaiting)})
	if land, undo = f.landings(); len(land)+len(undo) != 0 {
		t.Errorf("no agent is at work: land %+v, undo %+v, want neither", land, undo)
	}
}

// TestLostLandingFreesTheTask: a landing whose answer never came holds its task
// for a few minutes and no longer.
func TestLostLandingFreesTheTask(t *testing.T) {
	t.Parallel()
	f := newRunGateFixture(t, "enforce")
	f.task()
	r := f.start(nil)
	a := f.built(r, new([]string{}))
	f.round("approved", headA, theBot())
	f.posted(headA)
	f.park(r, a.ID, model.ParkStopped)
	f.end(r)
	land, _ := f.landings()
	if err := f.requestLanding(land[0], "merge"); err != nil {
		t.Fatal(err)
	}
	r = f.start(only(&model.Task{ID: a.Task}))
	if n := f.next(r); n.Attempt != nil {
		t.Fatalf("handed out while it lands: %+v", n)
	}
	*f.now = f.now.Add(landingUnknownFor + time.Second)
	f.mustNext(r)
}

// TestLandingHoldsTheRunsTask: also when the pull request belongs to another task by
// now, the one that a run opened it for is not handed out while it lands.
func TestLandingHoldsTheRunsTask(t *testing.T) {
	t.Parallel()
	f := newRunGateFixture(t, "enforce")
	f.task()
	r := f.start(nil)
	a := f.built(r, new([]string{}))
	f.park(r, a.ID, model.ParkWaits)
	f.end(r)
	other := createTask(t, f.s, leaseTestNow, defaultTaskInput())
	f.exec(`UPDATE github_pull_requests SET task_id = $1`, other.ID)
	gateReviews(t, f.s)
	for _, rev := range openReviews(t, f.s) {
		if rev.Task != other.ID {
			continue
		}
		if err := gateTx(t, f.s, func(tx *sql.Tx, eventID int64) error {
			_, err := SubmitReviewerRound(tx, *f.now, rev.ID, verdict("approved", prHead(runRepo, 7, headA)), theBot(), eventID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	f.posted(headA)
	land, _ := f.landings()
	if len(land) != 1 {
		t.Fatalf("land = %+v, want #7", land)
	}
	if err := f.requestLanding(land[0], "merge"); err != nil {
		t.Fatal(err)
	}
	r = f.start(only(&model.Task{ID: a.Task}))
	if n := f.next(r); n.Attempt != nil {
		t.Errorf("handed out while its pull request lands: %+v", n.Attempt)
	}
	if err := f.s.SettleLanding(t.Context(), land[0], "merge", "refused", "", nil); err != nil {
		t.Fatal(err)
	}
	f.mustNext(r)
}

// TestLandingRacesClaim: when a run takes a task up at the moment Worklode wants
// to land its pull request, exactly one of them does.
func TestLandingRacesClaim(t *testing.T) {
	t.Parallel()
	f := newRunGateFixture(t, "enforce")
	task := f.task()
	r := f.start(nil)
	a := f.built(r, new([]string{}))
	f.round("approved", headA, theBot())
	f.posted(headA)
	f.park(r, a.ID, model.ParkStopped)
	f.end(r)
	claims, landings := 0, 0
	for i := range 40 {
		*f.now = f.now.Add(time.Hour)
		r := f.start(only(task))
		land, _ := f.landings()
		if len(land) != 1 {
			t.Fatalf("land = %+v, want one", land)
		}
		var wg sync.WaitGroup
		var n *model.NextAttemptResponse
		var claimErr, landErr error
		req := f.req()
		wg.Go(func() {
			n, claimErr = f.s.NextAttempt(t.Context(), r.ID, model.NextAttemptInput{Epoch: 1, RequestID: req})
		})
		wg.Go(func() {
			time.Sleep(time.Duration(i) * 2 * time.Millisecond) // a claim has more to read first
			landErr = f.requestLanding(land[0], "merge")
		})
		wg.Wait()
		if claimErr != nil || landErr != nil && !errors.Is(landErr, ErrRunHolds) {
			t.Fatalf("claim: %v, landing: %v", claimErr, landErr)
		}
		if claimed := n.Attempt != nil; claimed == (landErr == nil) {
			t.Fatalf("claimed: %v, landed: %v, want exactly one", claimed, landErr == nil)
		}
		if n.Attempt != nil {
			claims++
			f.settle(r, n.Agent.ID, usd, model.AgentDone)
			f.update(r, n.Attempt.ID, model.UpdateAttemptInput{NeedsPerson: new([]string{})})
			f.park(r, n.Attempt.ID, model.ParkStopped)
		} else {
			landings++
			if err := f.s.SettleLanding(t.Context(), land[0], "merge", "cancelled", "", nil); err != nil {
				t.Fatal(err)
			}
		}
		f.end(r)
	}
	t.Logf("%d claims, %d landings", claims, landings)
}

// TestGateAndRunsWaitForNobody: verdicts, leave to merge, landings and heartbeats at
// the same time never lock each other out.
func TestGateAndRunsWaitForNobody(t *testing.T) {
	t.Parallel()
	f := newRunGateFixture(t, "enforce")
	f.task()
	r := f.start(nil)
	a := f.built(r, new([]string{}))
	f.round("approved", headA, theBot())
	f.posted(headA)
	rev := openReviews(t, f.s)[0].ID
	it := GateLanding{Repo: runRepo, Number: 7, HeadSHA: headA, BaseRef: "main", Task: a.Task}
	ctx := t.Context()
	do := []func(i, k int) error{
		func(_, k int) error {
			state := []model.AttemptState{model.AttemptMerging, model.AttemptWaiting}[k%2]
			_, err := f.s.UpdateAttempt(ctx, r.ID, a.ID, model.UpdateAttemptInput{Epoch: 1, State: &state})
			return err
		},
		func(i, k int) error {
			_, _, err := f.s.RecordEvent(ctx, "system", fmt.Sprintf("verdict-%d-%d", i, k), "review.test", nil, func(tx *sql.Tx, id int64) error {
				in := verdict([]string{"approved", "changes_requested"}[k%2], prHead(runRepo, 7, headA))
				_, err := SubmitReviewerRound(tx, f.s.Now(), rev, in, theBot(), id)
				return err
			})
			return err
		},
		func(int, int) error { return f.requestLanding(it, "merge") },
		func(int, int) error {
			_, _, err := f.s.DueGateLandings(ctx)
			return err
		},
		func(int, int) error {
			_, err := f.s.RunnerBeat(ctx, r.ID, "stig", model.RunnerInput{Runner: "r1", Epoch: 1})
			return err
		},
	}
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			for k := range 25 {
				err := do[(i+k)%len(do)](i, k)
				if err != nil && !errors.Is(err, ErrRunConflict) && !errors.Is(err, ErrRunHolds) && !errors.Is(err, ErrNotApproved) {
					t.Errorf("step %d: %v", (i+k)%len(do), err)
				}
			}
		})
	}
	wg.Wait()
}

// TestVerdictMeetsAPush: a verdict arrives while the loop moves the review to a new
// commit. Each of them locks the task before the review.
func TestVerdictMeetsAPush(t *testing.T) {
	t.Parallel()
	f := newRunGateFixture(t, "enforce")
	f.task()
	a := f.built(f.start(nil), new([]string{}))
	f.round("approved", headA, theBot())
	rev := openReviews(t, f.s)[0].ID
	putPR(t, f.s, a.Task, prHead(runRepo, 7, headB))
	verdict, err := f.s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = verdict.Rollback() }()
	if _, err := lockReviewTask(verdict, rev); err != nil {
		t.Fatal(err)
	}
	refreshed := make(chan error, 1)
	go func() { refreshed <- f.s.Tx(t.Context(), func(tx *sql.Tx) error { return RefreshGateReview(tx, rev) }) }()
	waitForBlockedBackend(t, f.s)
	if _, err := lockReview(verdict, rev); err != nil {
		t.Errorf("the verdict: %v", err)
	}
	_ = verdict.Rollback()
	if err := <-refreshed; err != nil {
		t.Errorf("the loop: %v", err)
	}
}

// TestRunTakesUpWhatWasSentBackInWorklode: a request for changes in Worklode
// moves the task back to in progress, where nobody holds it. The next run takes it
// up like one that was sent back on GitHub, and unasked it leaves it alone.
func TestRunTakesUpWhatWasSentBackInWorklode(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"enforce", "advisory", "off"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f := newRunGateFixture(t, "enforce")
			f.task()
			r := f.start(nil)
			// It waits for its review alone, so the next run would take it unasked.
			a := f.built(r, new([]string{}))
			f.park(r, a.ID, model.ParkWaits)
			f.end(r)
			setGate(t, f.s, mode)
			*f.now = f.now.Add(time.Hour)
			if mode == "off" {
				f.exec(`UPDATE tasks SET state = 'in_progress' WHERE id = $1`, a.Task)
			} else {
				f.round("changes_requested", headA, person("a"))
			}
			state := map[string]string{"enforce": "in_progress", "advisory": "in_review", "off": "in_progress"}[mode]
			mustState(t, f.s, a.Task, state)
			*f.now = f.now.Add(time.Hour)
			r = f.start(nil)
			if len(r.PullRequests) != 1 {
				t.Fatalf("the runner is told of %+v, want #7", r.PullRequests)
			}
			p := r.PullRequests[0]
			if mode == "off" {
				if p.GoOn || p.Gate != nil {
					t.Errorf("without a gate the runner is told %+v, want it left alone", p)
				}
				return
			}
			if !p.GoOn || p.Gate == nil || len(p.Gate.Asked) != 1 || !p.Gate.Asked[0].At.After(*p.Gate.AnsweredAt) {
				t.Fatalf("the runner is told %+v, gate %+v, want who asked since", p, p.Gate)
			}
			if mode == "enforce" {
				if n := f.next(r); n.Reason != model.NoAttemptNoneReady {
					t.Fatalf("a rejected change was taken up as a finished one: %+v", n)
				}
			}
			// A person can also name it, and need not wait for the runner to look.
			l := f.limits()
			l.Tasks = []string{a.Task}
			if pre, err := f.s.PreviewRun(t.Context(), "stig", l); err != nil || len(pre.Eligible) != 1 {
				t.Errorf("named: preview = %+v, %v, want it eligible", pre, err)
			}
			ask := p.Gate.Asked[0]
			n := f.sentBack(r, model.SentBack{Repo: p.Repo, Number: p.Number, HeadSHA: p.Gate.HeadSHA, By: ask.By, At: ask.At})
			if n.Attempt == nil || n.Agent == nil || n.Attempt.PRNumber != 7 || n.Attempt.HeadSHA != headA {
				t.Fatalf("the run took %+v, want #7 with an agent", n)
			}
			mustState(t, f.s, a.Task, "in_review")
			f.settle(r, n.Agent.ID, usd, model.AgentDone)
			f.park(r, n.Attempt.ID, model.ParkStopped)
			mustState(t, f.s, a.Task, "in_review")
		})
	}
}

// TestReviewerAgentIsNeverSatisfied: runs repair a change for a reviewer agent night
// after night, as often as one run may repair it. Then it is a person's: the gate says
// so, no request of the agent counts any more, and later reports name the task.
func TestReviewerAgentIsNeverSatisfied(t *testing.T) {
	t.Parallel()
	f := newRunGateFixture(t, "enforce")
	f.task()
	r := f.start(nil)
	a := f.built(r, new([]string{}))
	f.park(r, a.ID, model.ParkWaits)
	f.end(r)
	head, first, repaired := headA, a, 0
	var p model.RunPullRequest
	for {
		*f.now = f.now.Add(time.Hour)
		f.round("changes_requested", head, theBot())
		*f.now = f.now.Add(23 * time.Hour)
		r = f.start(nil)
		if p = r.PullRequests[0]; len(p.Gate.NeedsPerson) > 0 || repaired > 5 {
			break
		}
		n := f.sentBack(r, model.SentBack{Repo: p.Repo, Number: p.Number, HeadSHA: p.HeadSHA, By: "bot", At: p.Gate.Asked[0].At})
		if n.Attempt == nil {
			t.Fatalf("after %d repairs the run took %+v", repaired, n)
		}
		repaired++
		f.settle(r, n.Agent.ID, usd, model.AgentDone)
		head = fmt.Sprintf("%040d", repaired)
		putPR(t, f.s, a.Task, prHead(runRepo, 7, head))
		a = f.update(r, n.Attempt.ID, model.UpdateAttemptInput{State: new(model.AttemptWaiting), HeadSHA: &head, NeedsPerson: new([]string{})})
		gateReviews(t, f.s)
		f.park(r, a.ID, model.ParkWaits)
		f.end(r)
	}
	if want := f.limits().MaxRepairs; repaired != want {
		t.Errorf("runs repaired it %d times, want %d", repaired, want)
	}
	if want := []string{"bot asked for changes 3 times in a row"}; p.Gate.State != "rejected" || !slices.Equal(p.Gate.NeedsPerson, want) {
		t.Errorf("gate = %+v, want it to need a person for %q", p.Gate, want)
	}
	rep, err := f.s.RunReport(t.Context(), r.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := []model.RunLeftBefore{{Run: a.RunID, Task: first.Task}}; !slices.Equal(rep.StillOpen, want) {
		t.Errorf("left before this run = %+v, want %+v", rep.StillOpen, want)
	}

	// Whatever a person decides begins it anew.
	f.end(r)
	f.round("changes_requested", head, person("a"))
	if p = f.start(nil).PullRequests[0]; len(p.Gate.NeedsPerson) != 0 || len(p.Gate.Asked) != 2 {
		t.Errorf("gate = %+v once a person has asked, want both to ask, and nothing else to need one", p.Gate)
	}
}

// TestAnsweredAt: a request counts as answered from the newest agent on. An
// attempt without an agent answers none, and neither does one that was cut short.
func TestAnsweredAt(t *testing.T) {
	t.Parallel()
	f := newRunGateFixture(t, "advisory")
	f.task()
	r := f.start(nil)
	a := f.built(r, new([]string{}))
	first := f.run(r.ID).Attempts[0].Agents[0].StartedAt
	f.park(r, a.ID, model.ParkWaits)
	f.end(r)

	// Asked for, and then an attempt without an agent begins, and its runner dies.
	*f.now = f.now.Add(time.Hour)
	asked := *f.now
	f.round("changes_requested", headA, person("a"))
	*f.now = f.now.Add(time.Hour)
	r = f.start(nil)
	n := f.next(r)
	if n.Attempt == nil || n.Agent != nil || !n.Attempt.Gate.AnsweredAt.Equal(first) {
		t.Fatalf("got %+v, want the finished change without an agent, and answered up to %s", n, first)
	}
	f.park(r, n.Attempt.ID, model.ParkWaits)
	f.end(r)

	back := func(when string) *model.NextAttemptResponse {
		t.Helper()
		*f.now = f.now.Add(time.Hour)
		r = f.start(nil)
		if g := r.PullRequests[0].Gate; !g.AnsweredAt.Equal(first) || !g.Asked[0].At.Equal(asked) {
			t.Errorf("%s: gate = %+v, want it asked for at %s and answered up to %s", when, g, asked, first)
		}
		n := f.sentBack(r, model.SentBack{Repo: runRepo, Number: 7, HeadSHA: headA, By: "a", At: asked})
		if n.Attempt == nil || n.Agent == nil {
			t.Fatalf("%s: the run took %+v, want an agent for the request", when, n)
		}
		if g := n.Attempt.Gate; !g.AnsweredAt.Equal(n.Agent.StartedAt) {
			t.Errorf("%s: answered_at = %s while the agent works, want its start %s", when, g.AnsweredAt, n.Agent.StartedAt)
		}
		return n
	}
	n = back("after an attempt without an agent")
	f.settle(r, n.Agent.ID, usd, model.AgentKilled)
	f.park(r, n.Attempt.ID, model.ParkStopped)
	f.end(r)

	n = back("after an agent that was stopped")
	f.settle(r, n.Agent.ID, usd, model.AgentDone)
	f.park(r, n.Attempt.ID, model.ParkOutage)
	f.end(r)
	if g := f.gate(r); !g.AnsweredAt.Equal(n.Agent.StartedAt) {
		t.Errorf("answered_at = %s, want the start of the agent that was done, %s", g.AnsweredAt, n.Agent.StartedAt)
	}
}

// TestWaitsForItsReview: a finished change that nothing but its review holds is
// taken up by a later run without an agent, and merged once it is approved.
func TestWaitsForItsReview(t *testing.T) {
	t.Parallel()
	f := newRunGateFixture(t, "enforce")
	f.task()
	r := f.start(nil)
	a := f.built(r, new([]string{}))
	f.park(r, a.ID, model.ParkWaits)
	f.end(r)
	*f.now = f.now.Add(time.Hour)
	r = f.start(nil)
	n := f.next(r)
	if n.Attempt == nil || n.Agent != nil || !n.Attempt.Earlier.Finished || n.Attempt.Gate.State != "missing" || len(n.Attempt.MergeOrder.WaitsFor) != 0 {
		t.Fatalf("got %+v, want the finished change without an agent", n)
	}
	merging := model.UpdateAttemptInput{Epoch: 1, State: new(model.AttemptMerging)}
	_, err := f.s.UpdateAttempt(t.Context(), r.ID, n.Attempt.ID, merging)
	wantErr(t, "merging before the review", err, ErrRunConflict)
	// What the first run said of the commit still holds.
	f.round("approved", headA, theBot())
	f.update(r, n.Attempt.ID, merging)
}

// TestReportOfWhatMergedSince: what a run wrote as it left a change is about one that
// has not merged. And the server knows who had asked for changes to it, whether the
// runner was there to see that or not.
func TestReportOfWhatMergedSince(t *testing.T) {
	t.Parallel()
	report := func(f *runFixture, r *model.Run, a *model.RunAttempt) model.RunReportItem {
		f.Helper()
		putPR(f.T, f.s, a.Task, prHead(runRepo, 7, headA), func(p *PullRequest) { p.State, p.MergeSHA = "merged", new(headB) })
		gateReviews(f.T, f.s)
		f.finish(a.Task, "in_review", "merged")
		rep, err := f.s.RunReport(f.Context(), r.ID)
		if err != nil {
			f.Fatal(err)
		}
		if len(rep.Landed) != 1 {
			f.Fatalf("report = %+v, want it landed", rep)
		}
		return rep.Landed[0]
	}
	for name, tc := range map[string]struct {
		mode string
		do   func(f *runFixture)
		by   string // who asked for changes
	}{
		"a verdict": {mode: "advisory", by: "bot", do: func(f *runFixture) { f.round("changes_requested", headA, theBot()) }},
		"a thread": {mode: "advisory", by: "bot", do: func(f *runFixture) {
			rev := openReviews(f.T, f.s)[0].ID
			if err := gateTx(f.T, f.s, func(tx *sql.Tx, eventID int64) error {
				_, err := OpenThread(tx, *f.now, rev, changeRequest(runRepo), "bot", "", "", eventID)
				return err
			}); err != nil {
				f.Fatal(err)
			}
		}},
		"approved since": {mode: "advisory", do: func(f *runFixture) {
			f.round("changes_requested", headA, theBot())
			*f.now = f.now.Add(time.Minute)
			f.round("approved", headA, theBot())
		}},
		"on GitHub":    {mode: "advisory", by: "ann", do: func(f *runFixture) { f.onGitHub("ann", "changes_requested", nil) }},
		"nobody asked": {mode: "advisory", do: func(*runFixture) {}},
		"no gate":      {mode: "off", do: func(*runFixture) {}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRunGateFixture(t, tc.mode)
			f.task()
			r := f.start(nil)
			a := f.built(r, new([]string{}))
			f.update(r, a.ID, model.UpdateAttemptInput{State: new(model.AttemptMerging)})
			tc.do(f)
			*f.now = f.now.Add(26 * time.Hour)
			if n, err := f.s.SweepRuns(t.Context(), *f.now); err != nil || n != 1 {
				t.Fatalf("swept %d, %v, want the attempt whose runner is gone", n, err)
			}
			got, by := report(f, r, a), ""
			if g := got.Gate; g != nil && g.State == "rejected" && g.Mode == "advisory" {
				if g.Review != 0 {
					by = g.Asked[0].By
				} else {
					by, _, _ = strings.Cut(g.Summary, " asked for changes on GitHub")
				}
			}
			if by != tc.by {
				t.Errorf("gate = %+v, want %q to have asked for changes", got.Gate, tc.by)
			}
			if got.Note != "" {
				t.Errorf("it has merged, and the note is %q", got.Note)
			}
		})
	}
	t.Run("the gate landed it", func(t *testing.T) {
		t.Parallel()
		for saved, want := range map[string]string{"": "", "branch saved/x": "Work that may not have landed is in branch saved/x."} {
			f := newRunGateFixture(t, "enforce")
			f.task()
			r := f.start(nil)
			a := f.built(r, new([]string{}))
			f.update(r, a.ID, model.UpdateAttemptInput{SavedAt: &saved, Note: new("it waits for its review. Once it is approved, Worklode merges it")})
			f.park(r, a.ID, model.ParkWaits)
			f.round("approved", headA, theBot())
			if got := report(f, r, a); got.Note != want || got.Gate != nil && got.Gate.State == "rejected" {
				t.Errorf("saved at %q: note = %q, gate = %+v", saved, got.Note, got.Gate)
			}
		}
	})
}
