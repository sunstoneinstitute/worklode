package run

import (
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// after gives an attempt edges to tasks that no longer hold it, and waits to
// some that do.
func after(tasks ...string) func(a *Attempt) {
	return func(a *Attempt) { a.MergeOrder.After = append(a.MergeOrder.After, tasks...) }
}

func waits(tasks ...string) func(a *Attempt) {
	return func(a *Attempt) {
		after(tasks...)(a)
		for _, t := range tasks {
			a.MergeOrder.WaitsFor = append(a.MergeOrder.WaitsFor, model.MergeWait{Task: t, Needs: model.NeedsDeploy})
		}
	}
}

func unanswered(a *Attempt) { a.MergeOrder = nil }

func status(s string) func(a *Attempt) { return func(a *Attempt) { a.PR.DeployOrder = s } }

func since(minutes float64) func(a *Attempt) {
	return func(a *Attempt) { a.UpdatedAt = ago(minutes) }
}

// tookUp is a change the run before finished, with no agent of this one.
func tookUp(a *Attempt) {
	a.Agents, a.Earlier, a.PR.Asked = nil, &model.EarlierWork{Finished: true}, ptr("")
}

func asks(what *string) func(a *Attempt) { return func(a *Attempt) { a.PR.Asked = what } }

func TestDecideDeployOrder(t *testing.T) {
	const orders, stock = "internal/orders/orders.go", "internal/stock/stock.go"
	late := func(f *Facts) { f.Run.Limits.ExpiresAt = ago(1) }
	stop := func(f *Facts) { stopped(f, nil) }
	mayNot := func(f *Facts) { f.Run.Limits.MayMerge = false }
	read := func(minutes float64) func(f *Facts) { return func(f *Facts) { f.RunAt = ago(minutes) } }
	oneAgent := func(f *Facts) { f.Run.Limits.MaxAgents, f.LastNextAt = 1, ago(2) }
	landed := func(f *Facts) {
		b := attempt(9).RunAttempt
		b.State, b.EndedAt = model.AttemptLanded, ptr(ago(5))
		f.Run.Attempts = append(f.Run.Attempts, b)
	}
	busy := but(attempt(3), func(a *Attempt) { running(model.AgentBuild, 1)(new(Facts), a) })
	elsewhere := func(a *Attempt) { a.Repo = "acme/api" }
	// WL-20 is a parent, and WL-2 one of its children.
	parentWaits := func(a *Attempt) { waits("WL-20")(a); after("WL-2")(a) }
	edited := func(e edit) func(a *Attempt) { return func(a *Attempt) { e(new(Facts), a) } }
	const merges = "1 state merging, 1 merge"
	for _, tt := range []struct {
		name     string
		facts    []func(f *Facts)
		attempts []Attempt
		want     string
	}{
		{"nothing holds it any more", nil, []Attempt{but(green(1, orders), after("WL-9"), status("success"))}, merges},
		{"it waits", nil, []Attempt{but(green(1, orders), waits("WL-9"))}, ""},
		{"it waits, and the status is late", nil, []Attempt{but(green(1, orders), waits("WL-9"), status("success"))}, ""},
		{"the status is late the other way", nil, []Attempt{but(green(1, orders), after("WL-9"), status("pending"))}, ""},
		{"the status is an error", nil, []Attempt{but(green(1, orders), status("error"))}, ""},
		{"no answer", nil, []Attempt{but(green(1, orders), unanswered, status("success"))}, ""},
		{"an answer from nobody knows when", []func(f *Facts){func(f *Facts) { f.RunAt = time.Time{} }}, []Attempt{green(1, orders)}, ""},
		{"an old answer", []func(f *Facts){read(11)}, []Attempt{green(1, orders)}, ""},
		{"an answer from before a long pass", []func(f *Facts){read(9)}, []Attempt{green(1, orders)}, merges},

		{"an edge came while it was queued", nil, []Attempt{but(green(1, orders), inQueue, waits("WL-9"))}, "1 unqueue, 1 state waiting"},
		{"no answer while it is queued", nil, []Attempt{but(green(1, orders), inQueue, unanswered)}, "1 unqueue, 1 state waiting"},
		{"the queue threw it out for it", nil, []Attempt{but(green(1, orders), edited(thrownOut(3)), waits("WL-9"))}, ""},

		// It is worked on like any other, and costs nothing while it waits.
		{"its check fails", nil, []Attempt{but(green(1, orders), edited(red(ownLog, 1, 2)), waits("WL-9"))}, "1 state working, 1 launch repair"},
		{"it conflicts", nil, []Attempt{but(green(1, orders), edited(conflicting), waits("WL-9"))}, "1 rebase"},
		{"it holds no agent slot", []func(f *Facts){oneAgent}, []Attempt{but(green(1, orders), waits("WL-9"))}, "0 next"},
		{"it waits for hours beside others", nil, []Attempt{but(green(1, orders), waits("WL-9"), status("pending"), since(300)), busy}, ""},

		// Nothing is left that could free it.
		{"nothing happened for a while", nil, []Attempt{but(green(1, orders), waits("WL-9"), since(16))}, "1 park waits"},
		{"something happened a moment ago", nil, []Attempt{but(green(1, orders), waits("WL-9"), since(14))}, ""},
		{"another task reached dev a moment ago", []func(f *Facts){landed}, []Attempt{but(green(1, orders), waits("WL-9"), since(200))}, ""},
		{"no answer for a while", nil, []Attempt{but(green(1, orders), unanswered, since(16))}, "1 park waits"},
		{"two wait for each other", nil, []Attempt{but(green(1, orders), waits("WL-2"), since(16)), but(green(2, stock), waits("WL-1"), since(16))},
			"1 park waits, 2 park waits"},
		{"the deploy it waits for is repeated", nil, []Attempt{but(green(1, orders), waits("WL-2"), since(200)), but(undeployed(2, 4, 20, stock), elsewhere)}, ""},
		{"the deploy of a child of what it waits for is repeated", nil, []Attempt{but(green(1, orders), parentWaits, since(200)), but(undeployed(2, 4, 20, stock), elsewhere)}, ""},
		{"the broken deploy is another one", nil, []Attempt{but(green(1, orders), waits("WL-9"), since(200)), but(undeployed(2, 4, 20, stock), elsewhere)},
			"1 park waits, 2 park deploy"},
		{"a broken deploy holds it too, and is repeated", nil, []Attempt{but(green(1, orders), waits("WL-9"), since(200)), undeployed(2, 4, 20, orders)}, ""},

		// The end of the run.
		{"time is up", []func(f *Facts){late}, []Attempt{but(green(1, orders), waits("WL-9"))}, "1 park waits"},
		{"time is up, and no answer", []func(f *Facts){late}, []Attempt{but(green(1, orders), unanswered)}, "1 park waits"},
		{"stopped", []func(f *Facts){stop}, []Attempt{but(green(1, orders), waits("WL-9"))}, "1 park waits"},
		{"time is up, and nothing holds it", []func(f *Facts){late}, []Attempt{but(green(1, orders), after("WL-9"))}, "1 park stopped"},
		{"time is up, and a deploy failed too", []func(f *Facts){late}, []Attempt{but(green(1, orders), waits("WL-9")), but(undeployed(2, 4, 20, orders), overtaken)},
			"1 park stopped, 2 park deploy"},
		{"it needs a person", nil, []Attempt{but(green(1, orders), waits("WL-9"), edited(review))}, "1 park review"},
		{"time is up, and it needs a person", []func(f *Facts){late}, []Attempt{but(green(1, orders), waits("WL-9"), edited(review))}, "1 park review"},
		{"the run may not merge", []func(f *Facts){mayNot}, []Attempt{but(green(1, orders), waits("WL-9"))}, "1 park merge-off"},

		// In one repository the merge frees it, and not the deploy.
		{"the one before it is in the queue", nil, []Attempt{but(green(1, orders), waits("WL-2")), but(green(2, stock), inQueue)}, ""},
		{"the one before it merged, and its deploy is on its way", nil, []Attempt{but(green(1, orders), after("WL-2")), but(onMain(2, orders), justMerged)}, merges},
		{"the one before it is in another repository, and its deploy is on its way", nil,
			[]Attempt{but(green(1, orders), waits("WL-2")), but(onMain(2, stock), elsewhere, justMerged)}, ""},

		// An edge to a change whose deploy failed.
		{"no edge to the broken deploy", nil, []Attempt{green(1, orders), undeployed(2, 4, 20, stock)}, merges},
		{"an edge to the broken deploy", nil, []Attempt{but(green(1, orders), after("WL-2")), undeployed(2, 4, 20, stock)}, ""},
		{"an edge to the parent of the broken deploy", nil, []Attempt{but(green(1, orders), after("WL-2", "WL-20")), undeployed(2, 4, 20, stock)}, ""},
		{"no edge, and the same folder", nil, []Attempt{green(1, orders), undeployed(2, 4, 20, orders)}, ""},

		// The next run.
		{"brought back, and free", nil, []Attempt{but(green(1, orders), after("WL-9"), tookUp)}, merges},
		{"brought back, and it still waits", nil, []Attempt{but(green(1, orders), waits("WL-9"), tookUp)}, ""},
		{"brought back, and it needs a person now", nil, []Attempt{but(green(1, orders), tookUp, edited(review))}, "1 park review"},
		{"brought back, and somebody asked for a change", nil, []Attempt{but(green(1, orders), tookUp, asks(ptr("rename it")))}, "1 park review"},
		{"brought back and repaired, and somebody asked for a change", nil, []Attempt{but(green(1, orders), tookUp, asks(ptr("rename it")), edited(ran(model.AgentRepair, model.AgentDone, 30)))}, "1 park review"},
		{"brought back, and somebody asked for a change while it was queued", nil, []Attempt{but(green(1, orders), tookUp, inQueue, asks(ptr("rename it")))}, "1 unqueue"},
		{"brought back, and nobody looked for comments", nil, []Attempt{but(green(1, orders), tookUp, asks(nil))}, "1 park review"},
		{"brought back, and its check fails", nil, []Attempt{but(green(1, orders), edited(red(ownLog, 1, 2)), tookUp)}, "1 state working, 1 launch repair"},
		{"brought back, and it conflicts", nil, []Attempt{but(green(1, orders), tookUp, func(a *Attempt) { a.Change.Conflict = true })}, "1 state working, 1 launch rebase"},
		{"brought back, and the agent that repaired it died", nil, []Attempt{but(green(1, orders), tookUp, edited(ran(model.AgentRepair, model.AgentCrashed, 3)))}, "1 state working, 1 launch resume"},
		{"earlier work that was not finished", nil, []Attempt{but(green(1, orders), tookUp, func(a *Attempt) { a.Earlier.Finished = false })}, "1 state working, 1 launch build"},
		{"an earlier run left it for a review", nil, []Attempt{but(green(1, orders), func(a *Attempt) { a.Earlier = &model.EarlierWork{Review: "it changes a table"} })}, "1 park review"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := said(Decide(scene(tt.facts, tt.attempts...))); got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

func TestDeployOrderNotes(t *testing.T) {
	const orders, stock = "internal/orders/orders.go", "internal/stock/stock.go"
	const next = " Once nothing holds it, the next run merges it."
	needs := func(what model.MergeNeed) func(a *Attempt) {
		return func(a *Attempt) { a.MergeOrder.WaitsFor[0].Needs = what }
	}
	hidden := func(a *Attempt) {
		a.Deploy, a.DeployRun, a.DeployHiddenWhy = DeployHidden, nil, "Resource not accessible by integration"
	}
	left := func(why model.ParkReason) func(f *Facts) {
		return func(f *Facts) {
			b := attempt(9).RunAttempt
			b.State, b.ParkReason, b.EndedAt = model.AttemptParked, why, ptr(ago(60))
			f.Run.Attempts = append(f.Run.Attempts, b)
		}
	}
	late := func(f *Facts) { f.Run.Limits.ExpiresAt = ago(1) }
	for _, tt := range []struct {
		name     string
		facts    []func(f *Facts)
		attempts []Attempt
		want     string
	}{
		{"a deploy", nil, []Attempt{but(green(1, orders), waits("WL-8", "WL-9"))},
			"its checks pass, and only the merge is left: it waits for the deploy of WL-8, and for the deploy of WL-9." + next},
		{"a merge", nil, []Attempt{but(green(1, orders), waits("WL-9"), needs(model.NeedsMerge))},
			"its checks pass, and only the merge is left: it waits for WL-9 to merge." + next},
		{"a look", nil, []Attempt{but(green(1, orders), waits("WL-9"), needs(model.NeedsLook))},
			"its checks pass, and only the merge is left: it waits for somebody to look whether WL-9 is deployed." + next},
		{"behind another one that waits", []func(f *Facts){left(model.ParkWaits)}, []Attempt{but(green(1, orders), waits("WL-9"))},
			"its checks pass, and only the merge is left: it waits for the deploy of WL-9." + next},
		{"what a person has to do first", []func(f *Facts){left(model.ParkChecks)}, []Attempt{but(green(1, orders), waits("WL-9"))},
			"its checks pass, and only the merge is left: it waits for the deploy of WL-9. This run left WL-9 to a person." + next},
		{"a loop", nil, []Attempt{but(green(1, orders), waits("WL-2")), but(attempt(2), waits("WL-3")), but(attempt(3), waits("WL-1"))},
			"its checks pass, and only the merge is left: it waits for the deploy of WL-2. WL-2 waits for it in turn, so a person has to take one of the edges away." + next},
		{"no answer", nil, []Attempt{but(green(1, orders), unanswered)},
			"its checks pass, and only the merge is left: Worklode did not say whether another task has to be deployed first." + next},
		{"the status", nil, []Attempt{but(green(1, orders), status("pending"))},
			"its checks pass, and only the merge is left: the status worklode/deploy-order is pending on GitHub." + next},
		{"a hidden deploy", nil, []Attempt{but(onMain(1, orders), hidden)},
			"it merged, and GitHub does not show whether it reached dev: Resource not accessible by integration. A person has to repair the deploy or take the change back."},
		{"held by a hidden deploy", nil, []Attempt{green(1, orders), but(onMain(2, stock), hidden, overtaken)},
			onlyMerge + ". The deploy to dev of WL-2 is not confirmed, and nothing merges until a deploy is confirmed."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := Decide(scene(append(tt.facts, late), tt.attempts...))[0]
			if got.Kind != ActPark || got.Note != tt.want {
				t.Errorf("%s:\ngot  %s\nwant %s", short(got), got.Note, tt.want)
			}
			if len(lead(got.Note)) >= noteLead {
				t.Errorf("its first sentence is too long: %s", lead(got.Note))
			}
		})
	}

	acts := Decide(scene([]func(f *Facts){late}, green(1, orders), but(onMain(2, stock), hidden, overtaken)))
	if last := acts[len(acts)-1]; !strings.Contains(last.Note, "It holds WL-1.") {
		t.Errorf("the hidden deploy does not say what it holds: %s", last.Note)
	}
	if !waitsFor("The deploy to dev of WL-2 and of WL-3 is not confirmed, and nothing merges", "WL-3") {
		t.Error("the names in a note about a deploy that is not confirmed are not read")
	}
}
