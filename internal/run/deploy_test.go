package run

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// deployLog is a deploy job's log.
const deployLog = "2026-07-01T01:00:00.0000000Z error: deployment \"shop\" exceeded its progress deadline\n2026-07-01T01:00:01.0000000Z ##[error]Process completed with exit code 1.\n"

// green is WL-id with passed checks, begun 200 minutes ago, that changes files.
func green(id int64, files ...string) Attempt {
	a := attempt(id)
	pushed(nil, &a)
	a.Agents[0].StartedAt = ago(199)
	a.Change.Diff = diffOf(files...)
	return a
}

// onMain is WL-id merged two hours ago, with its deploy on its way.
func onMain(id int64, files ...string) Attempt {
	a := green(id, files...)
	merged(nil, &a)
	a.UpdatedAt, a.PR.MergedAt = ago(120), ago(120)
	return a
}

// undeployed is onMain after its deploy failed the n-th time, the given
// minutes ago.
func undeployed(id int64, n int, minutes float64, files ...string) Attempt {
	a := onMain(id, files...)
	a.Deploy = DeployFailed
	a.DeployRun = &Check{Name: "deploy", RunID: 500 + id, Attempt: n, Conclusion: "failure", Log: deployLog, FinishedAt: ago(minutes)}
	return a
}

func but(a Attempt, edits ...func(a *Attempt)) Attempt {
	for _, e := range edits {
		e(&a)
	}
	return a
}

func inQueue(a *Attempt)    { queued(nil, a) }
func overtaken(a *Attempt)  { a.DeployNewer = true }
func justMerged(a *Attempt) { a.UpdatedAt, a.PR.MergedAt = ago(4), ago(4) }

func redeployed(id int64, since, last float64) func(f *Facts) {
	return func(f *Facts) {
		task := fmt.Sprintf("WL-%d", id)
		f.Outages["deploy of "+task] = Outage{Since: ago(since), Asked: ago(last), LastRetry: ago(last), Tasks: []string{task}}
	}
}

func scene(edits []func(f *Facts), attempts ...Attempt) Facts {
	f := facts()
	f.Attempts = attempts
	for _, e := range edits {
		e(&f)
	}
	return f
}

func said(acts []Action) string {
	var out []string
	for _, act := range acts {
		out = append(out, fmt.Sprintf("%d %s", act.AttemptID, short(act)))
	}
	return strings.Join(out, ", ")
}

func TestDecideDeploys(t *testing.T) {
	const orders, stock, web = "internal/orders/orders.go", "internal/stock/stock.go", "web/app/src/pages/home.tsx"
	late := func(minutes float64) func(f *Facts) {
		return func(f *Facts) { f.Run.Limits.ExpiresAt = ago(minutes) }
	}
	stop := func(f *Facts) { stopped(f, nil) }
	pause := func(f *Facts) { paused(f, nil) }
	mayNot := func(f *Facts) { f.Run.Limits.MayMerge = false }
	gone := func(s Service) func(f *Facts) { return func(f *Facts) { f.Down[s] = true } }
	came := func(s Service, min float64) func(f *Facts) { return func(f *Facts) { f.BackAt[s] = ago(min) } }
	const merges2 = "2 state merging, 2 merge"
	for _, tt := range []struct {
		name     string
		facts    []func(f *Facts)
		attempts []Attempt
		want     string
	}{
		// The repeats.
		{"it failed a moment ago", nil, []Attempt{undeployed(1, 1, 0.1, orders), green(2, stock)}, "1 redeploy"},
		{"it failed again", nil, []Attempt{undeployed(1, 2, 9, orders), green(2, stock)}, ""},
		{"it failed again 10 minutes ago", nil, []Attempt{undeployed(1, 2, 10, orders), green(2, stock)}, "1 redeploy"},
		{"it failed a third time", nil, []Attempt{undeployed(1, 3, 29, orders), green(2, stock)}, ""},
		{"it failed a third time 30 minutes ago", nil, []Attempt{undeployed(1, 3, 30, orders), green(2, stock)}, "1 redeploy"},
		{"the rest of its run goes on", nil, []Attempt{but(undeployed(1, 1, 1, orders), func(a *Attempt) { a.DeployRun.RunBusy = true }), green(2, stock)}, ""},
		{"the repeat does not show yet", []func(f *Facts){redeployed(1, 1, 1)}, []Attempt{undeployed(1, 1, 2, orders), green(2, stock)}, ""},
		{"the repeat does not show after two minutes", []func(f *Facts){redeployed(1, 2, 2)}, []Attempt{undeployed(1, 1, 3, orders), green(2, stock)}, "1 redeploy"},
		{"the repeat never shows", []func(f *Facts){redeployed(1, 30, 30)}, []Attempt{undeployed(1, 1, 31, orders), green(2, stock)}, merges2},
		{"the repeat runs", []func(f *Facts){redeployed(1, 3, 3)}, []Attempt{onMain(1, orders), green(2, stock)}, ""},
		{"the repeat runs for 30 minutes", []func(f *Facts){redeployed(1, 30, 30)}, []Attempt{onMain(1, orders), green(2, stock)}, merges2},
		{"a queued change waits meanwhile", nil, []Attempt{undeployed(1, 2, 1, orders), but(green(2, stock), inQueue)}, "2 unqueue, 2 state waiting"},
		{"paused", []func(f *Facts){pause}, []Attempt{undeployed(1, 1, 1, orders)}, ""},
		{"GitHub is down", []func(f *Facts){gone(ServiceGitHub)}, []Attempt{undeployed(1, 1, 1, orders)}, ""},
		{"Worklode is down", []func(f *Facts){gone(ServiceWorklode)}, []Attempt{undeployed(1, 1, 1, orders)}, ""},
		{"the cluster is down", []func(f *Facts){gone(ServiceDev)}, []Attempt{undeployed(1, 1, 1, orders), green(2, stock)}, ""},
		{"the runner was restarted within the ten minutes", []func(f *Facts){came(ServiceGitHub, 3), came(ServiceWorklode, 3), came(ServiceDev, 3)}, []Attempt{undeployed(1, 2, 10, orders), green(2, stock)}, "1 redeploy"},
		{"nobody knows when it failed", nil, []Attempt{but(undeployed(1, 2, 10, orders), func(a *Attempt) { a.DeployRun.FinishedAt = time.Time{} }), green(2, stock)}, "1 redeploy"},
		{"a person merged it, and the run may not", []func(f *Facts){mayNot}, []Attempt{undeployed(1, 1, 1, orders)}, "1 park deploy"},
		{"after a stop", []func(f *Facts){stop}, []Attempt{undeployed(1, 1, 1, orders)}, "1 park deploy"},
		{"the time is up", []func(f *Facts){late(1)}, []Attempt{undeployed(1, 1, 1, orders)}, "1 park deploy"},

		// A later deploy has begun: a repeat would put the older commit back.
		{"a later deploy runs", nil, []Attempt{but(undeployed(1, 1, 1, orders), overtaken), but(onMain(2, stock), justMerged), green(3, web)}, ""},
		{"a later deploy failed", nil, []Attempt{but(undeployed(1, 1, 10, orders), overtaken), undeployed(2, 1, 1, stock), green(3, web)}, "2 redeploy"},
		{"a later deploy by somebody else", nil, []Attempt{but(undeployed(1, 1, 500, orders), overtaken), green(3, web)}, ""},
		{"a later deploy carried it", nil, []Attempt{but(undeployed(1, 4, 10, orders), overtaken, func(a *Attempt) { a.Deploy = DeployConfirmed }), but(onMain(2, stock), justMerged, func(a *Attempt) { a.Deploy = DeployConfirmed }), green(3, web)},
			"3 state merging, 3 merge, 1 state landed, 2 state landed"},

		// It is broken.
		{"an independent change goes on", nil, []Attempt{undeployed(1, 4, 1, orders), green(2, stock)}, merges2},
		{"one at a time", nil, []Attempt{undeployed(1, 4, 1, orders), green(2, stock), green(3, web)}, merges2},
		{"while one is asked to merge", nil, []Attempt{undeployed(1, 4, 1, orders), green(2, stock), but(green(3, web), func(a *Attempt) { a.State, a.UpdatedAt = model.AttemptMerging, ago(0.2) })}, ""},
		{"while one is in the queue", nil, []Attempt{undeployed(1, 4, 1, orders), green(2, stock), but(green(3, web), inQueue)}, ""},
		{"of two in the queue one stays", nil, []Attempt{undeployed(1, 4, 1, orders), but(green(2, stock), inQueue), but(green(3, web), inQueue)}, "3 unqueue, 3 state waiting"},
		{"the first that merged is on its way to dev", nil, []Attempt{undeployed(1, 4, 9, orders), but(onMain(2, stock), justMerged), green(3, web)}, ""},
		{"one was thrown out of the queue", nil, []Attempt{undeployed(1, 4, 1, orders), but(green(2, stock), inQueue, func(a *Attempt) { a.PR.Queued, a.PR.Dequeued, a.UpdatedAt = false, true, ago(0.2) }), green(3, web)}, "3 state merging, 3 merge"},
		{"a dependent change waits", nil, []Attempt{undeployed(1, 4, 1, orders), green(2, "internal/orders/list.go")}, ""},
		{"a dependent change leaves the queue", nil, []Attempt{undeployed(1, 4, 1, orders), but(green(2, "internal/orders/list.go"), inQueue)}, "2 unqueue, 2 state waiting"},
		{"the independent one passes it", nil, []Attempt{undeployed(1, 4, 1, orders), green(2, "internal/orders/list.go"), green(3, web)}, "3 state merging, 3 merge"},
		{"another repository", nil, []Attempt{but(undeployed(1, 1, 1, orders), func(a *Attempt) { a.Repo = "acme/site" }), green(2, "internal/orders/list.go")}, merges2 + ", 1 redeploy"},
		{"every hour once more", nil, []Attempt{undeployed(1, 4, 60, orders), green(2, "internal/orders/list.go")}, "1 redeploy"},
		{"not while another one is on its way", nil, []Attempt{undeployed(1, 4, 60, orders), but(green(2, stock), inQueue)}, ""},
		{"not after 59 minutes", nil, []Attempt{undeployed(1, 9, 59, orders), green(2, "internal/orders/list.go")}, ""},

		// A second one failed.
		{"a second one failed too", nil, []Attempt{but(undeployed(1, 4, 90, orders), overtaken), undeployed(2, 4, 1, stock), green(3, web)}, ""},
		{"a second one failed, and the first is overtaken", nil, []Attempt{but(undeployed(1, 4, 90, orders), overtaken), undeployed(2, 4, 60, stock), green(3, web)}, "2 redeploy"},
		{"one deploy carried both", nil, []Attempt{undeployed(1, 4, 1, orders), but(undeployed(2, 4, 1, stock), func(a *Attempt) { a.DeployRun.RunID = 501 }), green(3, web)}, "3 state merging, 3 merge"},
		{"one deploy carried both, and its repeat does not show yet", []func(f *Facts){redeployed(1, 1, 1)}, []Attempt{undeployed(1, 1, 2, orders), but(undeployed(2, 1, 2, stock), func(a *Attempt) { a.DeployRun.RunID = 501 })}, ""},
		{"one deploy carries both again, and the time is up", []func(f *Facts){redeployed(1, 6, 6), late(5)}, []Attempt{onMain(1, orders), onMain(2, stock)}, ""},
		{"no run of either is known", nil, []Attempt{but(undeployed(1, 4, 1, orders), func(a *Attempt) { a.DeployRun = nil }), but(undeployed(2, 4, 1, stock), func(a *Attempt) { a.DeployRun = nil }), green(3, web)}, ""},

		// The end.
		{"nothing else is left to do", nil, []Attempt{undeployed(1, 4, 1, orders)}, "1 park deploy"},
		{"what is left is tried again first", nil, []Attempt{undeployed(1, 3, 1, orders)}, ""},
		{"an agent still works", nil, []Attempt{undeployed(1, 4, 1, orders), but(attempt(2), func(a *Attempt) { running(model.AgentBuild, 1)(&Facts{}, a) })}, ""},
		{"the time is up, and one in the queue may carry it", []func(f *Facts){late(5)}, []Attempt{undeployed(1, 4, 1, orders), but(green(2, stock), inQueue)}, ""},
		{"the run was stopped, and one on its way may carry it", []func(f *Facts){stop}, []Attempt{undeployed(1, 4, 1, orders), but(onMain(2, stock), justMerged)}, ""},
		{"the time is up", []func(f *Facts){late(5)}, []Attempt{undeployed(1, 4, 1, orders), green(2, stock)}, "1 park deploy, 2 park stopped"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := scene(tt.facts, tt.attempts...)
			acts := Decide(f)
			if got := said(acts); got != tt.want {
				t.Errorf("Decide = %q, want %q", got, tt.want)
			}
			for _, act := range acts {
				if act.Kind == ActRedeploy && (act.Check == nil || act.Check.RunID != 500+act.AttemptID || act.Outage == "" || !strings.Contains(act.Note, "progress deadline")) {
					t.Errorf("the runner cannot repeat it, or nobody is told why: %+v", act)
				}
			}
			// Whatever the scene is, the older commit is never put back.
			for i := range f.Attempts {
				f.Attempts[i].DeployNewer = true
			}
			if got := said(Decide(f)); strings.Contains(got, "redeploy") {
				t.Errorf("a later deploy has begun, and Decide = %q", got)
			}
		})
	}
}

func TestDependsOn(t *testing.T) {
	failed := func(files ...string) Attempt { return undeployed(1, 4, 1, files...) }
	many := make([]string, 301)
	for i := range many {
		many[i] = fmt.Sprintf("internal/many%d/a.go", i)
	}
	for _, tt := range []struct {
		name string
		a, b Attempt // b merged
		want string  // in the reason; empty when it does not depend
	}{
		{"other folders", green(2, "internal/stock/stock.go"), failed("internal/orders/orders.go"), ""},
		{"folders that begin alike", green(2, "internal/order/a.go"), failed("internal/orders/a.go"), ""},
		{"documents", green(2, "README.md", "docs/orders.md", "internal/orders/README.md"), failed("internal/orders/orders.go"), ""},
		{"the same file", green(2, "internal/orders/orders.go"), failed("internal/orders/orders.go"), "both change internal/orders"},
		{"the same folder", green(2, "internal/orders/list.go"), failed("internal/stock/a.go", "internal/orders/orders.go"), "both change internal/orders"},
		{"a folder inside", green(2, "internal/orders/pdf/a.go"), failed("internal/orders/orders.go"), "both change internal/orders"},
		{"a folder around", green(2, "internal/orders/a.go"), failed("internal/orders/pdf/orders.go"), "both change internal/orders"},
		{"a file moved out of the folder", but(green(2, "internal/stock/a.go"), func(a *Attempt) { a.Change.Diff.Files[0].OldPath = "internal/orders/a.go" }), failed("internal/orders/orders.go"), "both change internal/orders"},
		{"the top folder", green(2, "main.go"), failed("internal/orders/orders.go"), "top folder"},
		{"it stores data", green(2, "internal/store/tasks.go"), failed("internal/orders/orders.go"), "internal/store/tasks.go belongs to the stored data"},
		{"the failed one stores data", green(2, "internal/stock/a.go"), failed("internal/store/tasks.go"), "stored data"},
		{"a migration", green(2, "internal/stock/a.go"), failed("deploy/base/migrations/9.up.sql"), "stored data"},
		{"the deploy settings", green(2, "internal/stock/a.go"), failed("deploy/base/server.yaml"), "deploy settings"},
		{"the CI settings", green(2, ".github/workflows/ci.yml"), failed("internal/orders/orders.go"), "CI settings"},
		{"the dependencies", green(2, "web/app/package.json"), failed("internal/orders/orders.go"), "dependencies"},
		{"it began after the merge", but(green(2, "internal/stock/a.go"), func(a *Attempt) { a.StartedAt = ago(100) }), failed("internal/orders/orders.go"), "after that one merged"},
		{"it was repaired after the merge", but(green(2, "internal/stock/a.go"), func(a *Attempt) { ran(model.AgentRepair, model.AgentDone, 10)(nil, a) }), failed("internal/orders/orders.go"), "after that one merged"},
		{"nobody knows when it merged", green(2, "internal/stock/a.go"), but(failed("internal/orders/orders.go"), func(a *Attempt) { a.PR.MergedAt = time.Time{} }), "after that one merged"},
		{"its files are not known", green(2), failed("internal/orders/orders.go"), "the files of WL-2 are not known"},
		{"the failed one's files are not known", green(2, "internal/stock/a.go"), failed(), "the files of WL-1 are not known"},
		{"a very big change", green(2, "internal/stock/a.go"), failed(many...), "WL-1 changes 301 files"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := dependsOn(tt.a, tt.b)
			if (got == "") != (tt.want == "") || !strings.Contains(got, tt.want) {
				t.Errorf("dependsOn = %q, want %q", got, tt.want)
			}
			f := scene(nil, tt.b, tt.a)
			if merges := slices.ContainsFunc(Decide(f), func(a Action) bool { return a.Kind == ActMerge }); merges != (tt.want == "") {
				t.Errorf("it merges: %v", merges)
			}
		})
	}
}

// A person reads in the morning which deploy failed, what it holds and what
// there is to do.
func TestDeployNotes(t *testing.T) {
	a := undeployed(1, 4, 1, "internal/orders/orders.go")
	over := func(f *Facts) { f.Run.Limits.ExpiresAt = ago(5) }
	stoppedBefore := func(f *Facts) {
		f.Run.Attempts = []model.RunAttempt{
			{ID: 7, Task: "WL-7", Repo: "acme/shop", State: model.AttemptParked, ParkReason: model.ParkStopped, Note: "its checks pass, and it only needs merging: the run ended before that. The deploy to dev of WL-1 failed, and nothing merges until a deploy is confirmed"},
			{ID: 8, Task: "WL-8", Repo: "acme/shop", State: model.AttemptParked, ParkReason: model.ParkStopped, Note: "its checks pass, and it only needs merging: the run ended before that. The deploy to dev of WL-11 failed, and nothing merges until a deploy is confirmed"}}
	}
	for _, tt := range []struct {
		name  string
		facts Facts
		id    int64
		want  []string
	}{
		{"given up", scene([]func(f *Facts){over, stoppedBefore}, a, green(2, "internal/orders/list.go")), 1,
			[]string{"failed 4 times: ", "progress deadline", "A person has to repair the deploy or take the change back. It holds WL-2, WL-7."}},
		{"ready to merge", scene([]func(f *Facts){over}, a, green(2, "internal/orders/list.go")), 2,
			[]string{"only needs merging", "The deploy to dev of WL-1 failed", "both change internal/orders"}},
		{"out of the queue", scene(nil, a, but(green(2, "internal/orders/list.go"), inQueue)), 2,
			[]string{"the deploy to dev of WL-1 failed", "both change internal/orders"}},
		{"not its turn", scene(nil, a, but(green(2, "internal/stock/a.go"), inQueue), but(green(3, "internal/users/a.go"), inQueue)), 3,
			[]string{"the deploy to dev of WL-1 failed", "one at a time", "the turn of WL-2"}},
		{"two failed", scene(nil, a, undeployed(2, 4, 2, "internal/stock/a.go"), but(green(3, "internal/users/a.go"), inQueue)), 3,
			[]string{"the deploy to dev of WL-1 and of WL-2 failed", "nothing merges until a deploy is confirmed"}},
		{"a later one carried it", scene(nil, but(a, overtaken, func(a *Attempt) { a.Deploy = DeployConfirmed })), 1, []string{"a later one carried it"}},
		{"the repeat passed", scene([]func(f *Facts){redeployed(1, 5, 5)}, but(onMain(1, "a/a.go"), func(a *Attempt) { a.Deploy = DeployConfirmed })), 1, []string{"passed when it was repeated"}},
		{"never confirmed", scene(nil, onMain(1, "a/a.go")), 1, []string{"not confirmed after 30 minutes", "A person has to"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			acts := Decide(tt.facts)
			i := slices.IndexFunc(acts, func(act Action) bool { return act.AttemptID == tt.id && act.Note != "" })
			if i < 0 {
				t.Fatalf("no note for it: %q", said(acts))
			}
			for _, w := range tt.want {
				if !strings.Contains(acts[i].Note, w) {
					t.Errorf("the note %q does not say %q", acts[i].Note, w)
				}
			}
			if strings.Contains(acts[i].Note, "WL-8") {
				t.Errorf("the note %q names a task that waits for another deploy", acts[i].Note)
			}
		})
	}
}
