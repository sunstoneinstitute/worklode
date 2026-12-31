package store

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// waits renders what holds a merge.
func waits(holds []model.MergeWait) string {
	var out []string
	for _, h := range holds {
		out = append(out, h.Task+" "+string(h.Needs))
	}
	return strings.Join(out, ", ")
}

// waiting returns what holds the merge of attempt id, read with its run.
func (f *runFixture) waiting(r *model.Run, id int64) string {
	f.Helper()
	for _, a := range f.run(r.ID).Attempts {
		if a.ID == id && a.MergeOrder != nil {
			return waits(a.MergeOrder.WaitsFor)
		}
	}
	f.Fatalf("run %d does not say what attempt %d waits for", r.ID, id)
	return ""
}

// done has the attempt's agent finish with a pull request.
func (f *runFixture) done(r *model.Run, n *model.NextAttemptResponse, pr int64) {
	f.Helper()
	f.settle(r, n.Agent.ID, usd, model.AgentDone)
	f.update(r, n.Attempt.ID, model.UpdateAttemptInput{State: new(model.AttemptWaiting),
		HeadSHA: new(fmt.Sprintf("head-%d", pr)), PRNumber: &pr})
}

func (f *runFixture) edge(from, to *model.Task, typ string) {
	f.Helper()
	if err := addEdge(f.T, f.s, from.ID, to.ID, typ); err != nil {
		f.Fatal(err)
	}
}

// only narrows a run to tasks.
func only(tasks ...*model.Task) func(*model.RunLimits) {
	return func(l *model.RunLimits) {
		for _, t := range tasks {
			l.Tasks = append(l.Tasks, t.ID)
		}
	}
}

func merging() model.UpdateAttemptInput {
	return model.UpdateAttemptInput{Epoch: 1, State: new(model.AttemptMerging)}
}

// TestRunMergesInDeployOrder: a deployDependsOn edge holds the merge and never
// the work, and what the run itself merges releases it, also on a server that
// GitHub tells nothing.
func TestRunMergesInDeployOrder(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	dep, pre, other := f.task(), f.task(), f.task()
	f.edge(dep, pre, "deployDependsOn")
	p, err := f.s.PreviewRun(t.Context(), "stig", f.limits())
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, e := range p.Eligible {
		order = append(order, e.ID)
	}
	if !slices.Equal(order, []string{pre.ID, dep.ID, other.ID}) {
		t.Errorf("order = %v, want the prerequisite %s before %s, then %s", order, pre.ID, dep.ID, other.ID)
	}
	if len(p.WaitsFor) != 1 || waits(p.WaitsFor[dep.ID]) != pre.ID+" merged" {
		t.Errorf("the preview says %v, want only %s waiting for %s", p.WaitsFor, dep.ID, pre.ID)
	}

	r := f.start(only(dep, pre))
	first := f.mustNext(r)
	if o := first.Attempt.MergeOrder; o == nil || o.WaitsFor == nil || o.After == nil || len(o.WaitsFor)+len(o.After) > 0 {
		t.Errorf("a task without edges has the order %+v, want two empty lists", o)
	}
	n := f.mustNext(r)
	if o := n.Attempt.MergeOrder; o == nil || waits(o.WaitsFor) != pre.ID+" merged" || !slices.Equal(o.After, []string{pre.ID}) {
		t.Errorf("handed out with %+v, want it after %s", o, pre.ID)
	}
	f.done(r, n, 7)
	_, err = f.s.UpdateAttempt(t.Context(), r.ID, n.Attempt.ID, merging())
	if !errors.Is(err, ErrRunConflict) || !strings.Contains(err.Error(), "waits for "+pre.ID+" to be merged") {
		t.Fatalf("merging before the prerequisite: %v, want a refusal that names %s", err, pre.ID)
	}
	if got := f.waiting(r, n.Attempt.ID); got != pre.ID+" merged" {
		t.Errorf("after the refusal the run says %q, want %s", got, pre.ID)
	}

	f.done(r, first, 8)
	f.update(r, first.Attempt.ID, merging())
	f.update(r, first.Attempt.ID, model.UpdateAttemptInput{State: new(model.AttemptMerged), MergeSHA: new("main-8")})
	if got := f.waiting(r, n.Attempt.ID); got != "" {
		t.Fatalf("the prerequisite has merged, and the run says %q", got)
	}
	a := f.update(r, n.Attempt.ID, merging())
	if !slices.Equal(a.MergeOrder.After, []string{pre.ID}) {
		t.Errorf("a satisfied prerequisite left the order: %+v", a.MergeOrder)
	}

	f.edge(pre, other, "deployDependsOn")
	if got := f.waiting(r, first.Attempt.ID); got != "" {
		t.Errorf("a merged attempt waits for %q", got)
	}
}

// TestNextRunMergesWhatWaited: a finished change that only waited for another
// task goes on unasked and without an agent, once nothing holds it.
func TestNextRunMergesWhatWaited(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	pre := f.task()
	f.s.metrics = newStoreMetrics(prometheus.NewRegistry())
	f.exec(`UPDATE tasks SET human_only = true WHERE id = $1`, pre.ID)
	_, left := f.leftPR(model.ParkWaits)
	dep := &model.Task{ID: left.Task}
	f.edge(dep, pre, "deployDependsOn")

	r := f.start(nil)
	if n := f.next(r); n.Reason != model.NoAttemptNoneReady {
		t.Fatalf("the prerequisite is not merged, and the run took %+v", n)
	}
	why := func(task string) string {
		t.Helper()
		p, err := f.s.PreviewRun(t.Context(), "stig", f.limits())
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range p.Left {
			if l.Task == task {
				return l.Reason
			}
		}
		return ""
	}
	if got := why(dep.ID); got != runRefusals["waits"] {
		t.Errorf("the preview says %q, want %q", got, runRefusals["waits"])
	}
	f.exec(`UPDATE tasks SET human_only = false WHERE id = $1`, pre.ID)
	walkTo(t, f.s, pre.ID, "completed")
	if got := why(dep.ID); got != "" {
		t.Errorf("nothing holds it, and the preview says %q", got)
	}

	f.end(r)
	never := f.start(func(l *model.RunLimits) { l.MayMerge = false })
	if n := f.next(never); n.Reason != model.NoAttemptNoneReady {
		t.Fatalf("a run that may not merge took %+v", n)
	}
	f.end(never)
	r = f.start(nil)

	fresh := f.task()
	in := model.NextAttemptInput{Epoch: 1, RequestID: f.req()}
	n, err := f.s.NextAttempt(t.Context(), r.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	a := n.Attempt
	if a == nil || a.Task != dep.ID || a.State != model.AttemptWaiting || a.PRNumber != 7 || a.HeadSHA != "abc" ||
		a.Earlier == nil || !a.Earlier.Finished || n.Agent != nil || n.TaskToken != "" {
		t.Fatalf("got %+v, want %s waiting on #7 before %s, without an agent", n, dep.ID, fresh.ID)
	}
	again, err := f.s.NextAttempt(t.Context(), r.ID, in)
	if err != nil || again.Attempt == nil || again.Attempt.ID != a.ID || again.Agent != nil {
		t.Errorf("the same request again = %+v, %v; want attempt %d", again, err, a.ID)
	}
	if got := testutil.ToFloat64(f.s.metrics.runs.ops.WithLabelValues("next", "finished")); got != 2 {
		t.Errorf("counted %v answers with a finished change, want 2", got)
	}
	if got := f.run(r.ID); got.ReservedMicros != 0 {
		t.Errorf("%d reserved for a change that is finished", got.ReservedMicros)
	}

	// A check that fails now is repaired like any other.
	g, err := f.s.StartAgent(t.Context(), r.ID, a.ID, model.StartAgentInput{Epoch: 1, RequestID: f.req(), Purpose: model.AgentRepair})
	if err != nil || g.Agent == nil || g.TaskToken == "" {
		t.Fatalf("StartAgent = %+v, %v; want a repair", g, err)
	}
	f.settle(r, g.Agent.ID, usd, model.AgentDone)
	if got := f.update(r, a.ID, merging()); !got.Earlier.Finished {
		t.Error("the attempt forgot that the change was finished")
	}
}

// TestPersonsAnswerBeatsWaiting: a person who names a finished task, or sends
// it back, wants more than its merge.
func TestPersonsAnswerBeatsWaiting(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	_, left := f.leftPR(model.ParkWaits)
	r := f.start(nil)
	if len(r.PullRequests) != 1 {
		t.Fatalf("the runner looks at %+v, want #7", r.PullRequests)
	}
	n := f.sentBack(r, model.SentBack{Repo: left.Repo, Number: 7, HeadSHA: "abc", By: "ada", At: left.StartedAt.Add(1)})
	if n.Attempt == nil || n.Agent == nil || n.Attempt.Earlier.Finished || n.Attempt.State != model.AttemptWorking {
		t.Errorf("sent back: %+v, want an agent at work", n)
	}

	f = newRunFixture(t)
	_, left = f.leftPR(model.ParkWaits)
	if n := f.next(f.start(only(&model.Task{ID: left.Task}))); n.Attempt == nil || n.Agent == nil || n.Attempt.Earlier.Finished {
		t.Errorf("named: %+v, want an agent at work", n)
	}
}

// TestRunLeavesTheLandingToGitHub: where GitHub tells the server of the pull
// request, its push says what is on the default branch, and in which order.
func TestRunLeavesTheLandingToGitHub(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	pre := f.task()
	r := f.start(nil)
	n := f.mustNext(r)
	f.done(r, n, 8)
	m := &mergeStatusFixture{t: t, s: f.s}
	m.pr(pre, "sunstone/horndb", 8, "merged", "head-8")
	f.update(r, n.Attempt.ID, model.UpdateAttemptInput{State: new(model.AttemptMerged), MergeSHA: new("main-8")})
	mustState(t, f.s, pre.ID, "merged")
	if got := f.count(`SELECT count(*) FROM main_commits`); got != 0 {
		t.Errorf("the run recorded %d commits, want 0", got)
	}
}

// TestRunWaitsAsTheMergeStatusDoes puts the prerequisite in each of the places
// WL-REQ-1901 names, and wants the run and the commit status to agree.
func TestRunWaitsAsTheMergeStatusDoes(t *testing.T) {
	t.Parallel()
	const here, there = "sunstone/horndb", "acme/infra"
	type world struct {
		*mergeStatusFixture
		child func() *model.Task
		// landed merges a task into a repository.
		landed  func(*model.Task, string)
		deploys func() // there is a repository that says it deploys
	}
	for name, c := range map[string]struct {
		far    bool // the prerequisite is of another project and repository
		happen func(w world)
		needs  model.MergeNeed // "" is nothing
		// unlike is set where the run is more careful than the status.
		unlike bool
	}{
		"not begun":             {false, func(w world) {}, model.NeedsMerge, false},
		"merged":                {false, func(w world) { w.landed(w.pre, here) }, "", false},
		"merged, and no commit": {false, func(w world) { walkTo(t, w.s, w.pre.ID, "merged") }, model.NeedsMerge, false},
		"completed":             {false, func(w world) { walkTo(t, w.s, w.pre.ID, "completed") }, "", false},
		"abandoned":             {false, func(w world) { walkTo(t, w.s, w.pre.ID, "abandoned") }, "", false},
		"deleted":               {false, func(w world) { w.delete(w.pre.ID) }, "", false},
		"merged, and more of it is open": {false, func(w world) {
			w.landed(w.pre, here)
			w.pr(w.pre, here, 9, "open", "more")
		}, model.NeedsMerge, false},
		"a parent with an open child":       {false, func(w world) { w.landed(w.child(), here); w.child() }, model.NeedsMerge, false},
		"a parent whose children merged":    {false, func(w world) { w.landed(w.child(), here) }, "", false},
		"elsewhere, not begun":              {true, func(w world) {}, model.NeedsMerge, false},
		"elsewhere, which deploys nowhere":  {true, func(w world) { w.landed(w.pre, there) }, "", false},
		"elsewhere, not begun, and deploys": {true, func(w world) { w.deploys() }, model.NeedsDeploy, false},
		"elsewhere, not deployed": {true, func(w world) {
			w.land("", there, "old")
			w.deploy(there, "dev", "old")
			w.landed(w.pre, there)
		}, model.NeedsDeploy, false},
		"in two repositories, and one is not deployed": {false, func(w world) {
			w.land("", there, "old")
			w.deploy(there, "dev", "old")
			w.landed(w.pre, here)
			w.land(w.pre.ID, there, "there")
		}, model.NeedsDeploy, false},
		"in two repositories, and both are fine": {false, func(w world) {
			w.landed(w.pre, here)
			w.land(w.pre.ID, there, "there")
			w.deploy(there, "dev", "there")
		}, "", false},
		"a parent with a child elsewhere that is not deployed": {false, func(w world) {
			w.land("", there, "old")
			w.deploy(there, "dev", "old")
			w.landed(w.child(), here)
			w.landed(w.child(), there)
		}, model.NeedsDeploy, false},
		"a parent with a child elsewhere, deploy unheard of": {false, func(w world) {
			w.deploys()
			w.landed(w.child(), there)
		}, model.NeedsLook, true},
		"a parent elsewhere, its child completed by hand":   {true, func(w world) { w.deploys(); walkTo(t, w.s, w.child().ID, "completed") }, "", false},
		"a parent that is abandoned with its children open": {false, func(w world) { w.child(); walkTo(t, w.s, w.pre.ID, "abandoned") }, "", false},
		"elsewhere, deployed":                               {true, func(w world) { w.landed(w.pre, there); w.deploy(there, "dev", w.pre.ID) }, "", false},
		"elsewhere, deploy unheard of":                      {true, func(w world) { w.deploys(); w.landed(w.pre, there) }, model.NeedsLook, true},
		"elsewhere, closed by hand":                         {true, func(w world) { w.deploys(); walkTo(t, w.s, w.pre.ID, "completed") }, "", false},
		"elsewhere, but merged here":                        {true, func(w world) { w.deploys(); w.landed(w.pre, here) }, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newRunFixture(t)
			w := world{mergeStatusFixture: &mergeStatusFixture{t: t, s: f.s, dep: f.task()}}
			mapRepo(t, f.s, "infra", there, "merged")
			in := defaultTaskInput()
			if c.far {
				in.ProjectID = "infra"
			}
			w.pre = createTask(t, f.s, taskTestNow, in)
			w.child = func() *model.Task {
				k := createTask(t, f.s, taskTestNow, in)
				f.edge(k, w.pre, "childOf")
				return k
			}
			w.landed = func(k *model.Task, repo string) {
				walkTo(t, f.s, k.ID, "merged")
				w.land(k.ID, repo, k.ID)
			}
			w.deploys = func() {
				if err := f.s.SetRepoDoneState(t.Context(), there, "deployed_prod"); err != nil {
					t.Fatal(err)
				}
			}
			f.edge(w.dep, w.pre, "deployDependsOn")
			r := f.start(only(w.dep))
			n := f.mustNext(r)
			f.done(r, n, 7)
			w.pr(w.dep, here, 7, "open", "dep-head")
			c.happen(w)

			want := ""
			if c.needs != "" {
				want = w.pre.ID + " " + string(c.needs)
			}
			if got := f.waiting(r, n.Attempt.ID); got != want {
				t.Errorf("waits for %q, want %q", got, want)
			}
			if _, err := f.s.UpdateAttempt(t.Context(), r.ID, n.Attempt.ID, merging()); errors.Is(err, ErrRunConflict) != (want != "") {
				t.Errorf("asked to merge: %v", err)
			}
			due, err := f.s.DueMergeStatuses(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(due, func(m MergeStatus) bool { return m.SHA == "dep-head" })
			if i < 0 || (due[i].WaitsFor != "") != (want != "" && !c.unlike) {
				t.Errorf("the merge statuses due are %+v", due)
			}
		})
	}
}

// TestMergeOrderNamesAllWork: all work below a prerequisite goes before the
// change, except what a completed or abandoned task satisfies.
func TestMergeOrderNamesAllWork(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	dep, parent, child, grandchild, gone, below, single := f.task(), f.task(), f.task(), f.task(), f.task(), f.task(), f.task()
	f.edge(dep, parent, "deployDependsOn")
	f.edge(dep, single, "deployDependsOn")
	f.edge(child, parent, "childOf")
	f.edge(grandchild, child, "childOf")
	f.edge(gone, parent, "childOf")
	f.edge(below, gone, "childOf")
	r := f.start(only(dep))
	id := f.mustNext(r).Attempt.ID
	names := func() string {
		t.Helper()
		for _, a := range f.run(r.ID).Attempts {
			if a.ID == id {
				return strings.Join(a.MergeOrder.After, " ")
			}
		}
		return "no attempt"
	}
	want := func(when string, tasks ...*model.Task) {
		t.Helper()
		var ids []string
		for _, k := range tasks {
			ids = append(ids, k.ID)
		}
		if got := names(); got != strings.Join(ids, " ") {
			t.Errorf("%s: after %q, want %q", when, got, strings.Join(ids, " "))
		}
	}
	want("at first", parent, child, grandchild, gone, below, single)
	walkTo(t, f.s, gone.ID, "abandoned")
	want("one child is abandoned", parent, child, grandchild, single)
	walkTo(t, f.s, single.ID, "completed")
	want("a prerequisite is completed", parent, child, grandchild)
}

// TestRunHearsOfAMergeByHand: a person merges what a run left to them, on a
// server that GitHub tells nothing. The runner has seen it, and what waited for
// it is free.
func TestRunHearsOfAMergeByHand(t *testing.T) {
	t.Parallel()
	t.Run("GitHub tells the server nothing", func(t *testing.T) { t.Parallel(); hearOfAMergeByHand(t, false) })
	t.Run("GitHub tells it too", func(t *testing.T) { t.Parallel(); hearOfAMergeByHand(t, true) })
}

func hearOfAMergeByHand(t *testing.T, merged bool) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	f := newRunFixture(t)
	f.s.metrics = newStoreMetrics(prometheus.NewRegistry())
	before, left := f.leftPR(model.ParkReview)
	pre, dep := &model.Task{ID: left.Task}, f.task()
	f.edge(dep, pre, "deployDependsOn")
	r := f.start(only(dep))
	n := f.mustNext(r)
	f.done(r, n, 9)
	beat := func(epoch int64, m model.MergedPullRequest) *model.Run {
		t.Helper()
		out, err := f.s.RunnerBeat(t.Context(), r.ID, "stig", model.RunnerInput{Runner: "r1", Epoch: epoch, Merged: []model.MergedPullRequest{m}})
		if err != nil {
			t.Fatalf("beat with %+v: %v", m, err)
		}
		return out
	}

	ok := model.MergedPullRequest{Repo: left.Repo, Number: 7, MergeSHA: sha}
	for name, change := range map[string]func(*model.MergedPullRequest){
		"another repository":    func(m *model.MergedPullRequest) { m.Repo = "sunstone/other" },
		"nobody's pull request": func(m *model.MergedPullRequest) { m.Number = 8 },
		"one under way":         func(m *model.MergedPullRequest) { m.Number = 9 },
		"no commit":             func(m *model.MergedPullRequest) { m.MergeSHA = "" },
		"half a commit":         func(m *model.MergedPullRequest) { m.MergeSHA = sha[:7] },
	} {
		m := ok
		change(&m)
		if got := beat(1, m); len(got.PullRequests) != 1 || f.waiting(r, n.Attempt.ID) != pre.ID+" merged" {
			t.Fatalf("%s: the runner looks at %+v, and %s waits for %q", name, got.PullRequests, dep.ID, f.waiting(r, n.Attempt.ID))
		}
	}
	// What GitHub has told the server itself counts for more than the runner.
	f.exec(`INSERT INTO github_pull_requests (repo, number, title, state, head_ref, head_sha, url)
	        VALUES ($1, 7, 'Fix it', 'open', $2, 'abc', '')`, left.Repo, left.Branch)
	for _, state := range []string{"open", "closed"} {
		f.exec(`UPDATE github_pull_requests SET state = $1`, state)
		if beat(1, ok); f.waiting(r, n.Attempt.ID) != pre.ID+" merged" {
			t.Fatalf("GitHub said %s, and %s waits for %q", state, dep.ID, f.waiting(r, n.Attempt.ID))
		}
	}
	mustState(t, f.s, pre.ID, "in_review")
	if merged {
		f.exec(`UPDATE github_pull_requests SET state = 'merged', merge_sha = $1`, sha)
		if err := f.s.Tx(t.Context(), func(tx *sql.Tx) error { // as its push does
			if _, err := AppendMainCommit(tx, left.Repo, sha, *f.now); err != nil {
				return err
			}
			return InsertTaskCommit(tx, TaskCommit{TaskID: pre.ID, Repo: left.Repo, SHA: sha, Source: "local_merge", SeenAt: *f.now})
		}); err != nil {
			t.Fatal(err)
		}
	} else {
		f.exec(`DELETE FROM github_pull_requests`)
	}

	got := beat(1, ok)
	if len(got.PullRequests) != 0 {
		t.Errorf("the runner still looks at %+v", got.PullRequests)
	}
	if w := f.waiting(got, n.Attempt.ID); w != "" {
		t.Errorf("it has merged, and %s waits for %q", dep.ID, w)
	}
	mustState(t, f.s, pre.ID, "merged")
	f.update(r, n.Attempt.ID, merging())
	beat(1, ok)
	if c := f.count(`SELECT count(*) FROM events WHERE type = 'run.merged_by_hand' AND payload->>'task' = $1
	                    AND payload->>'merge_sha' = $2`, pre.ID, sha); c != 1 {
		t.Errorf("%d events for one merge", c)
	}
	for outcome, want := range map[string]float64{"ok": 1, "refused": 8} {
		if c := testutil.ToFloat64(f.s.metrics.runs.ops.WithLabelValues("merged_by_hand", outcome)); c != want {
			t.Errorf("counted %v as %s, want %v", c, outcome, want)
		}
	}
	rep, err := f.s.RunReport(t.Context(), before.ID)
	if err != nil || len(rep.NeedsYou) != 0 || len(rep.Landed) != 1 {
		t.Errorf("the run that left it reports %+v, %v; want it landed", rep, err)
	}
}

// TestRunHearsOnlyOfItsProjects: a run says nothing about a pull request of
// another project, and a runner that lost its run says nothing at all.
func TestRunHearsOnlyOfItsProjects(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	_, left := f.leftPR(model.ParkReview)
	if err := f.s.CreateProject(t.Context(), "other", "Other", "OTH"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.AddRepo(t.Context(), "other", "sunstone/other"); err != nil {
		t.Fatal(err)
	}
	merged := []model.MergedPullRequest{{Repo: left.Repo, Number: 7, MergeSHA: strings.Repeat("a", 40)}}
	r := f.start(func(l *model.RunLimits) { l.Projects = []string{"other"} })
	if _, err := f.s.RunnerBeat(t.Context(), r.ID, "stig", model.RunnerInput{Runner: "r1", Epoch: 1, Merged: merged}); err != nil || len(r.PullRequests) != 0 {
		t.Errorf("the beat of another project's run: %v; it looks at %+v", err, r.PullRequests)
	}
	f.end(r)
	r = f.start(nil)
	_, err := f.s.RunnerBeat(t.Context(), r.ID, "stig", model.RunnerInput{Runner: "r1", Epoch: 7, Merged: merged})
	wantErr(t, "a beat with a wrong epoch", err, ErrNotRunner)
	mustState(t, f.s, left.Task, "in_review")
}

// TestRunLooksFirstAtWhatHoldsOthers: what the run may go on with comes first,
// then what a task waits for, also through its parent, then the newest.
func TestRunLooksFirstAtWhatHoldsOthers(t *testing.T) {
	t.Parallel()
	f := newRunFixture(t)
	tasks := []*model.Task{f.task(), f.task(), f.task(), f.task(), f.task()}
	r := f.start(only(tasks...))
	for i := range tasks {
		n := f.mustNext(r)
		f.done(r, n, int64(i+1))
		f.park(r, n.Attempt.ID, model.ParkReview)
	}
	f.end(r)
	parent, dep := f.task(), f.task()
	f.edge(tasks[1], parent, "childOf")
	f.edge(dep, parent, "deployDependsOn")
	f.exec(`UPDATE tasks SET assignee = 'stig' WHERE id <> $1`, tasks[2].ID) // the run may go on with this one alone
	var got []int64
	for _, p := range f.start(nil).PullRequests {
		got = append(got, p.Number)
	}
	if !slices.Equal(got, []int64{3, 2, 5, 4, 1}) {
		t.Errorf("the runner looks at %v, want 3, then 2, then the newest", got)
	}
}

// TestParentsEdgesHoldARun: until WL-1794 settles what an edge of a parent
// means for its children, a run takes it as theirs. The commit status does not.
func TestParentsEdgesHoldARun(t *testing.T) {
	t.Parallel()
	const edge = "deployDependsOn"
	type family struct {
		*runFixture
		dep, parent, grand, pre *model.Task
	}
	for name, tc := range map[string]struct {
		edges func(f family)
		want  func(f family) []model.MergeWait // Task and Parent
	}{
		"of the parent":      {func(f family) { f.edge(f.parent, f.pre, edge) }, func(f family) []model.MergeWait { return []model.MergeWait{{Task: f.pre.ID, Parent: f.parent.ID}} }},
		"of the grandparent": {func(f family) { f.edge(f.grand, f.pre, edge) }, func(f family) []model.MergeWait { return []model.MergeWait{{Task: f.pre.ID, Parent: f.grand.ID}} }},
		"its own goes first": {func(f family) { f.edge(f.grand, f.pre, edge); f.edge(f.dep, f.pre, edge) },
			func(f family) []model.MergeWait { return []model.MergeWait{{Task: f.pre.ID}} }},
		"of a deleted parent": {func(f family) {
			f.edge(f.parent, f.pre, edge)
			f.exec(`UPDATE tasks SET deleted_at = now() WHERE id = $1`, f.parent.ID)
		}, nil},
		"to a task it is": {func(f family) { f.edge(f.grand, f.dep, edge); f.edge(f.grand, f.parent, edge) }, nil},
		"to a task beside it": {func(f family) { f.edge(f.pre, f.parent, "childOf"); f.edge(f.parent, f.pre, edge) },
			func(f family) []model.MergeWait { return []model.MergeWait{{Task: f.pre.ID, Parent: f.parent.ID}} }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := family{runFixture: newRunFixture(t)}
			f.dep, f.parent, f.grand, f.pre = f.task(), f.task(), f.task(), f.task()
			f.edge(f.dep, f.parent, "childOf")
			f.edge(f.parent, f.grand, "childOf")
			tc.edges(f)
			var want []model.MergeWait
			if tc.want != nil {
				want = tc.want(f)
			}
			same := func(got []model.MergeWait) bool {
				return slices.EqualFunc(got, want, func(a, b model.MergeWait) bool { return a.Task == b.Task && a.Parent == b.Parent })
			}
			l := f.limits()
			only(f.dep)(&l)
			p, err := f.s.PreviewRun(t.Context(), "stig", l)
			if err != nil || !same(p.WaitsFor[f.dep.ID]) {
				t.Errorf("the preview says %+v, %v; want %+v", p, err, want)
			}
			r := f.start(only(f.dep))
			n := f.mustNext(r)
			if !same(n.Attempt.MergeOrder.WaitsFor) || len(n.Attempt.MergeOrder.After) != len(want) {
				t.Errorf("handed out with %+v, want it to wait for %+v", n.Attempt.MergeOrder, want)
			}
			f.done(r, n, 7)
			_, err = f.s.UpdateAttempt(t.Context(), r.ID, n.Attempt.ID, merging())
			if len(want) == 0 {
				if err != nil {
					t.Errorf("nothing holds it: %v", err)
				}
				return
			}
			says := "to be merged"
			if by := want[0].Parent; by != "" {
				says = "it is part of " + by + ", which has a deployDependsOn edge to " + f.pre.ID
			}
			if !errors.Is(err, ErrRunConflict) || !strings.Contains(err.Error(), says) {
				t.Errorf("merging = %v, want a refusal that says %q", err, says)
			}
			walkTo(t, f.s, f.pre.ID, "completed")
			f.update(r, n.Attempt.ID, merging())
		})
	}
}
