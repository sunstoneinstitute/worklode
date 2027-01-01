//go:build e2e

package e2e

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// gateNight is a night in one project as its runner lives it: worker drives the run
// over the API, and pushes and merges at the GitHub of gateEnv.
type gateNight struct {
	*gateEnv
	repo, project string
	enforced      bool
	run           model.Run
	requests      int
}

// change is a task of the night and its pull request.
type change struct {
	attempt model.RunAttempt
	pr      *hubPR
}

func (n *gateNight) must(err error) {
	n.t.Helper()
	if err != nil {
		n.t.Fatal(err)
	}
}

func (n *gateNight) start() {
	n.t.Helper()
	r, _, err := n.as["kim"].StartRun(n.ctx, model.StartRunInput{PolicyVersion: "1", Limits: model.RunLimits{Projects: []string{n.project},
		MaxAgents: 9, BudgetMicros: 200_000_000, TaskMicros: 10_000_000, ExpiresAt: time.Now().Add(8 * time.Hour), MaxRestarts: 1, MaxRepairs: 2, MayMerge: true}})
	n.must(err)
	n.run, err = n.as["worker"].RunnerBeat(n.ctx, r.ID, model.RunnerInput{Runner: "r1"})
	n.must(err)
}

func (n *gateNight) stop() {
	n.t.Helper()
	_, _, err := n.as["kim"].StopRun(n.ctx, n.run.ID, model.EndRunInput{})
	n.must(err)
}

func (n *gateNight) next(back ...model.SentBack) model.NextAttemptResponse {
	n.t.Helper()
	n.requests++
	out, err := n.as["worker"].NextAttempt(n.ctx, n.run.ID, model.NextAttemptInput{Epoch: n.run.Epoch, RequestID: fmt.Sprint("n", n.requests), SentBack: back})
	n.must(err)
	return out
}

func (n *gateNight) done(agent int64) {
	n.t.Helper()
	_, err := n.as["worker"].ReportAgent(n.ctx, n.run.ID, agent, model.ReportAgentInput{Epoch: n.run.Epoch, SpentMicros: 1_000_000, Outcome: model.AgentDone})
	n.must(err)
}

func (n *gateNight) update(c *change, in model.UpdateAttemptInput) {
	n.t.Helper()
	in.Epoch = n.run.Epoch
	a, err := n.as["worker"].UpdateAttempt(n.ctx, n.run.ID, c.attempt.ID, in)
	n.must(err)
	c.attempt = a
}

func (n *gateNight) park(c *change, why model.ParkReason) {
	n.t.Helper()
	n.update(c, model.UpdateAttemptInput{State: new(model.AttemptParked), ParkReason: &why})
}

// build takes a new task and finishes its change, whose checks pass. says are the
// reasons for which the run's rules leave it to a person.
func (n *gateNight) build(says ...string) *change {
	n.t.Helper()
	_, _, err := n.as["kim"].CreateTask(n.ctx, model.CreateTaskInput{Project: n.project, Title: "Change it", Priority: "medium", Kind: "feature"})
	n.must(err)
	next := n.next()
	if next.Attempt == nil {
		n.t.Fatalf("the run takes nothing: %+v", next)
	}
	c := &change{attempt: *next.Attempt}
	n.done(next.Agent.ID)
	c.pr = n.pr(n.repo, c.attempt.Task, func(p *hubPR) { p.ci = true })
	n.pushed(c, says...)
	n.review(c.pr)
	return c
}

func (n *gateNight) pushed(c *change, says ...string) {
	n.t.Helper()
	n.update(c, model.UpdateAttemptInput{State: new(model.AttemptWaiting), HeadSHA: &c.pr.sha, PRNumber: new(int64(c.pr.number)),
		NeedsPerson: new(append([]string{}, says...))})
}

// gate reads the gate of a change the way the runner does.
func (n *gateNight) gate(c *change, state, summary string) *model.RunGate {
	n.t.Helper()
	r, err := n.as["worker"].Run(n.ctx, n.run.ID)
	n.must(err)
	i := slices.IndexFunc(r.Attempts, func(a model.RunAttempt) bool { return a.ID == c.attempt.ID })
	g := r.Attempts[i].Gate
	if g == nil || g.State != state || !strings.Contains(g.Summary, summary) || g.HeadSHA != c.pr.sha {
		n.t.Fatalf("the gate of %s says %+v, want %s: %s", c.pr.name(), g, state, summary)
	}
	return g
}

// refusedMerge asks for leave to merge what is not approved: under enforce there is
// none, and under advisory the run's own rules decide.
func (n *gateNight) refusedMerge(c *change, why string) {
	n.t.Helper()
	a, err := n.as["worker"].UpdateAttempt(n.ctx, n.run.ID, c.attempt.ID, model.UpdateAttemptInput{Epoch: n.run.Epoch, State: new(model.AttemptMerging)})
	if !n.enforced {
		if err != nil || a.State != model.AttemptMerging {
			n.t.Errorf("merging %s = %+v, %v, want leave", c.pr.name(), a, err)
		}
		return
	}
	refused(n.t, "merging "+c.pr.name(), err, http.StatusConflict)
	if err != nil && !strings.Contains(err.Error(), why) {
		n.t.Errorf("merging %s = %v, want it to say %q", c.pr.name(), err, why)
	}
}

// merge has the run merge its change.
func (n *gateNight) merge(c *change) {
	n.t.Helper()
	n.update(c, model.UpdateAttemptInput{State: new(model.AttemptMerging)})
	if got := n.hub.landings(c.pr); len(got) != 0 {
		n.t.Errorf("Worklode landed %s under the run: %v", c.pr.name(), got)
	}
	tip := sha40("night " + c.pr.sha[:16])
	n.hub.mu.Lock()
	n.hub.merge(c.pr, tip)
	n.hub.mu.Unlock()
	n.update(c, model.UpdateAttemptInput{State: new(model.AttemptMerged), MergeSHA: &tip})
	n.update(c, model.UpdateAttemptInput{State: new(model.AttemptLanded)})
}

// deployed has GitHub say how the deployment of a merged change to dev went.
func (n *gateNight) deployed(c *change, state string) {
	n.hub.mu.Lock()
	defer n.hub.mu.Unlock()
	n.hub.touch(c.pr)
	n.hub.send("deployment_status", c.pr.repo, map[string]any{"action": "created",
		"deployment":        map[string]any{"environment": "dev", "sha": n.hub.object(c.pr)["merge_commit_sha"]},
		"deployment_status": map[string]any{"state": state, "created_at": c.pr.updated}})
}

// reported is what the report of the run says became of a change.
func (n *gateNight) reported(c *change) string {
	n.t.Helper()
	rep, _, err := n.as["kim"].RunReport(n.ctx, n.run.ID)
	n.must(err)
	is := func(i model.RunReportItem) bool { return i.Task == c.attempt.Task }
	if i := slices.IndexFunc(rep.NeedsYou, is); i >= 0 {
		return fmt.Sprintf("needs you: %s %v", rep.NeedsYou[i].Reason, rep.NeedsYou[i].DeployFailed)
	}
	if slices.ContainsFunc(rep.Landed, is) {
		return "landed"
	}
	return "not there"
}

// TestNightWithTheReviewGate plays a night against every state of the gate, under
// each mode, in repositories that require the review status and one that does not
// (WL-REQ-1777). Nothing merges without its approval under enforce, Worklode keeps
// its hands off what the run holds, and it lands what was handed over.
func TestNightWithTheReviewGate(t *testing.T) {
	e := newGateEnv(t)
	admin := e.as["admin"]
	for id, repo := range map[string]string{"night": repoNight, "loose": repoLoose} {
		_, _, err := admin.CreateProject(e.ctx, model.CreateProjectInput{ID: id, Name: id, Key: strings.ToUpper(id[:2])})
		if err == nil {
			_, _, err = admin.AddRepo(e.ctx, id, repo, "")
		}
		if err == nil {
			_, _, err = admin.AddCrewMember(e.ctx, id, "kim", "member", false, false)
		}
		if err != nil {
			t.Fatal(err)
		}
		e.setGate(id, "enforce")
	}
	for _, tc := range []struct {
		name string
		gateNight
	}{
		{"enforce, the status required", gateNight{repo: repoNight, project: "night", enforced: true}},
		{"enforce, the status not required", gateNight{repo: repoLoose, project: "loose", enforced: true}},
		{"advisory", gateNight{repo: repoAdv, project: "advisory"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := *e
			env.t = t
			n := tc.gateNight
			n.gateEnv = &env
			n.play()
		})
	}

	t.Run("off", func(t *testing.T) {
		env := *e
		env.t = t
		n := &gateNight{gateEnv: &env, repo: repoOff, project: "off"}
		n.start()
		_, _, err := n.as["kim"].CreateTask(n.ctx, model.CreateTaskInput{Project: n.project, Title: "Change it", Priority: "medium", Kind: "feature"})
		n.must(err)
		next := n.next()
		if next.Attempt.Gate != nil {
			t.Errorf("gate = %+v, want none", next.Attempt.Gate)
		}
		n.done(next.Agent.ID)
		c := &change{attempt: *next.Attempt}
		c.pr = n.pr(n.repo, c.attempt.Task, func(p *hubPR) { p.ci = true })
		n.update(c, model.UpdateAttemptInput{State: new(model.AttemptWaiting), HeadSHA: &c.pr.sha, PRNumber: new(int64(c.pr.number))})
		n.merge(c)
		n.stop()
	})
}

func (n *gateNight) play() {
	t, hub := n.t, n.hub
	n.start()

	// Nobody has reviewed it.
	unread := n.build()
	n.gate(unread, "missing", "Waits for a review by bot")
	n.refusedMerge(unread, "Waits for a review by bot")

	// The reviewer sends one back. The run reads the words, and its agent answers.
	back := n.build()
	r := n.review(back.pr)
	time.Sleep(1100 * time.Millisecond) // the times of the API are whole seconds
	n.must(n.round("bot", r, model.ReviewRoundInput{Verdict: "changes_requested", OverallNote: "Nearly.", Threads: []model.OpenThreadInput{{
		Anchor: model.ReviewAnchor{Repo: back.pr.repo, Path: "README.md", Side: "additions", Line: 1, AnchorText: "x", BlobSHA: back.pr.sha},
		Intent: "change_request", Body: "Say why."}}}))
	g := n.gate(back, "rejected", "1 change request is open")
	if len(g.Asked) != 1 || g.Asked[0].By != "bot" || g.Asked[0].Person || !g.Asked[0].At.After(*g.AnsweredAt) {
		t.Fatalf("asked = %+v, answered at %s, want something new from bot", g.Asked, g.AnsweredAt)
	}
	n.refusedMerge(back, "1 change request is open")
	repair, err := n.as["worker"].StartAgent(n.ctx, n.run.ID, back.attempt.ID, model.StartAgentInput{Epoch: n.run.Epoch, RequestID: "repair", Purpose: model.AgentRepair})
	n.must(err)
	words, _, err := n.as["worker"].GetReview(n.ctx, g.Asked[0].Review)
	n.must(err)
	if len(words.Threads) != 1 || words.Threads[0].Messages[0].Body != "Say why." || words.Threads[0].Status != "open" ||
		len(words.Rounds) != 1 || words.Rounds[0].OverallNote != "Nearly." || words.Rounds[0].Heads[0].HeadSHA != back.pr.sha {
		t.Fatalf("the runner reads %+v, want the words of bot", words)
	}
	n.done(repair.Agent.ID)
	hub.push(back.pr, n.sha())
	n.pushed(back)
	r = n.review(back.pr)
	if g = n.gate(back, "rejected", "1 change request is open"); g.Asked[0].At.After(*g.AnsweredAt) {
		t.Errorf("asked = %+v, answered at %s, want nothing new after the repair", g.Asked, g.AnsweredAt)
	}
	n.must(n.round("bot", r, model.ReviewRoundInput{Verdict: "approved", Resolve: []int64{words.Threads[0].ID}}))
	n.gate(back, "approved", "Approved by bot")

	// Two that the run's rules leave to a person, and one approved at once.
	const why = "It changes the CI settings"
	theirs, later, good := n.build(why), n.build(why), n.build()
	for _, c := range []*change{theirs, later, good} {
		n.decide("bot", n.review(c.pr), "approved")
	}
	if g = n.gate(theirs, "needs_person", why); len(g.NeedsPerson) != 1 {
		t.Errorf("a person is needed for %q, want the run's one reason", g.NeedsPerson)
	}
	n.refusedMerge(theirs, why)
	n.gate(good, "approved", "Approved by bot")

	// Worklode leaves alone what is approved while the run holds it, and says so.
	status := map[bool]string{true: "success: Approved by bot", false: "success: Advisory: Approved by bot"}[n.enforced]
	hub.want(t, good.pr.repo, good.pr.sha, status)
	n.passes()
	for _, c := range []*change{unread, back, theirs, later, good} {
		if got := hub.landings(c.pr); len(got) != 0 {
			t.Errorf("Worklode landed %s while the run held it: %v", c.pr.name(), got)
		}
	}
	if got, want := n.review(good.pr).Pulls[0].Landing, fmt.Sprintf("Unattended run %d holds its task", n.run.ID); n.enforced && !strings.HasPrefix(got, want) {
		t.Errorf("the review says %q, want %q", got, want)
	}
	n.merge(good)

	// An approval that a push made out of date is none.
	hub.push(back.pr, n.sha())
	n.pushed(back)
	n.review(back.pr)
	n.gate(back, "outdated", "Changed since its last review")
	n.refusedMerge(back, "Changed since its last review")
	n.decide("bot", n.review(back.pr), "approved")
	n.merge(back)

	// The run hands the rest over. The report says whose review each waits for.
	n.park(unread, model.ParkWaits)
	n.park(theirs, model.ParkReview)
	n.park(later, model.ParkReview)
	n.stop()
	report, _, err := n.as["kim"].RunReport(n.ctx, n.run.ID)
	n.must(err)
	states := map[string]string{}
	for _, i := range report.NeedsYou {
		states[i.Task] = i.Gate.State
	}
	if len(report.Landed) != 2 || len(states) != 3 || states[unread.attempt.Task] != "missing" || states[theirs.attempt.Task] != "needs_person" {
		t.Errorf("the report has %d landed and %v", len(report.Landed), states)
	}
	n.passes()
	if got := hub.landings(theirs.pr); len(got) != 0 {
		t.Errorf("Worklode landed what needs a person: %v", got)
	}

	// The person approves one in the morning, and asks for changes to another.
	n.decide("kim", n.review(theirs.pr), "approved")
	time.Sleep(1100 * time.Millisecond)
	n.decide("kim", n.review(unread.pr), "changes_requested")
	if n.enforced {
		hub.wantMerged(t, theirs.pr)
		n.deployed(theirs, "failure")
		waitFor(t, "a report of the failed deployment", func() bool { return n.reported(theirs) == "needs you: deploy [dev]" }, func() any { return n.reported(theirs) })
		n.deployed(theirs, "success")
		waitFor(t, "a report of the deployment", func() bool { return n.reported(theirs) == "landed" }, func() any { return n.reported(theirs) })
		waitFor(t, "the task sent back", func() bool { return n.taskState(unread.attempt.Task) == "in_progress" }, func() any { return n.taskState(unread.attempt.Task) })
	} else {
		n.passes()
		if got := hub.landings(theirs.pr); len(got) != 0 {
			t.Errorf("Worklode landed %v under advisory", got)
		}
	}

	// The next night goes on with what was sent back in Worklode.
	n.start()
	i := slices.IndexFunc(n.run.PullRequests, func(p model.RunPullRequest) bool { return p.Task == unread.attempt.Task })
	if i < 0 {
		t.Fatalf("the runner is told of %+v, want %s", n.run.PullRequests, unread.pr.name())
	}
	p := n.run.PullRequests[i]
	if !p.GoOn || p.Gate == nil || p.Gate.HeadSHA != p.HeadSHA || len(p.Gate.Asked) != 1 || !p.Gate.Asked[0].Person || !p.Gate.Asked[0].At.After(*p.Gate.AnsweredAt) {
		t.Fatalf("the runner is told %+v, gate %+v, want what kim asked for", p, p.Gate)
	}
	ask := p.Gate.Asked[0]
	next := n.next(model.SentBack{Repo: p.Repo, Number: p.Number, HeadSHA: p.HeadSHA, By: ask.By, At: ask.At})
	if next.Attempt == nil || next.Attempt.Task != unread.attempt.Task || next.Agent == nil {
		t.Fatalf("the run took %+v, want %s with an agent", next, unread.attempt.Task)
	}
	unread.attempt = *next.Attempt
	n.done(next.Agent.ID)
	hub.push(unread.pr, n.sha())
	n.pushed(unread)
	n.decide("bot", n.review(unread.pr), "approved")
	n.gate(unread, "needs_person", "kim asked for changes earlier")
	n.refusedMerge(unread, "kim asked for changes earlier")
	n.decide("kim", n.review(unread.pr), "approved")
	n.merge(unread)

	// Somebody asks for changes to another on GitHub, and no delivery says so. It needs
	// a person then, until they approve it there.
	there := n.build()
	n.decide("bot", n.review(there.pr), "approved")
	n.gate(there, "approved", "Approved by bot")
	says := func(state string) {
		t.Helper()
		waitFor(t, "the review on GitHub", func() bool { return n.review(there.pr).Gate.State == state }, func() any { return n.review(there.pr).Gate })
	}
	hub.reviewed(there.pr, "ann", "CHANGES_REQUESTED", false)
	says("needs_person")
	n.gate(there, "needs_person", "ann asked for changes on GitHub")
	n.refusedMerge(there, "ann asked for changes on GitHub")
	hub.reviewed(there.pr, "ann", "APPROVED", true)
	says("approved")
	n.merge(there)
	n.stop()

	if hub.is(func() bool { return later.pr.merged }) {
		t.Errorf("%s merged without a person", later.pr.name())
	}
}
