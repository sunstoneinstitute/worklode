package store

import (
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
	p, err := f.s.PreviewRun(t.Context(), f.limits())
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
		p, err := f.s.PreviewRun(t.Context(), f.limits())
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
