package run

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// gated puts a change before a review gate that says state of its newest commit.
// The run has said that its own rules let the change merge.
func gated(mode, state string, more ...func(g *model.RunGate)) func(a *Attempt) {
	return func(a *Attempt) {
		a.NeedsPerson = &[]string{}
		a.Gate = &model.RunGate{HeadSHA: a.HeadSHA, ReviewGate: model.ReviewGate{Mode: mode, State: state, Summary: "Waits for a review by checker"}}
		for _, e := range more {
			e(a.Gate)
		}
	}
}

// wants is somebody asking for changes the given minutes ago. The only agent of a
// green change began 199 minutes ago.
func wants(by string, minutes float64) func(g *model.RunGate) {
	return func(g *model.RunGate) {
		g.Asked = append(g.Asked, model.GateRequest{By: by, At: ago(minutes), Review: 4})
	}
}

func ofHead(sha string) func(g *model.RunGate) { return func(g *model.RunGate) { g.HeadSHA = sha } }

// told is an agent of any run that began the given minutes ago.
func told(minutes float64) func(g *model.RunGate) {
	return func(g *model.RunGate) { g.AnsweredAt = ptr(ago(minutes)) }
}

func reviewStatus(s string) func(a *Attempt) { return func(a *Attempt) { a.PR.ReviewStatus = s } }

func TestDecideReviewGate(t *testing.T) {
	const orders, stock = "internal/orders/orders.go", "internal/stock/stock.go"
	const merges, waiting, repairs, out = "1 state merging, 1 merge", "", "1 state working, 1 launch repair", "1 unqueue, 1 state waiting"
	late := func(f *Facts) { f.Run.Limits.ExpiresAt = ago(1) }
	stop := func(f *Facts) { stopped(f, nil) }
	mayNot := func(f *Facts) { f.Run.Limits.MayMerge = false }
	noRepairs := func(f *Facts) { f.Run.Limits.MaxRepairs = 0 }
	oneAgent := func(f *Facts) { f.Run.Limits.MaxAgents, f.LastNextAt = 1, ago(2) }
	broke := func(f *Facts) { f.Run.Limits.TaskMicros = usd }
	silent := func(f *Facts) { f.Down[ServiceWorklode] = true }
	edited := func(e edit) func(a *Attempt) { return func(a *Attempt) { e(new(Facts), a) } }
	unsaid := func(a *Attempt) { a.NeedsPerson = nil }
	busy := but(attempt(3), func(a *Attempt) { running(model.AgentBuild, 1)(new(Facts), a) })
	enforce := func(state string, more ...func(g *model.RunGate)) func(a *Attempt) {
		return gated("enforce", state, more...)
	}
	advisory := func(state string, more ...func(g *model.RunGate)) func(a *Attempt) {
		return gated("advisory", state, more...)
	}
	is := func(edits ...func(a *Attempt)) []Attempt { return []Attempt{but(green(1, orders), edits...)} }
	repaired := edited(ran(model.AgentRepair, model.AgentDone, 20)) // it began 40 minutes ago
	for _, tt := range []struct {
		name     string
		facts    []func(f *Facts)
		attempts []Attempt
		want     string
	}{
		// Under advisory the run merges as it does without a gate.
		{"advisory, nobody has looked", nil, is(advisory("missing")), merges},
		{"advisory, outdated", nil, is(advisory("outdated")), merges},
		{"advisory, somebody asks for changes", nil, is(advisory("rejected", wants("checker", 5))), merges},
		{"advisory, it needs a person", nil, is(advisory("needs_person")), merges},
		{"advisory, approved", nil, is(advisory("approved")), merges},
		{"advisory, asked for changes in the queue", nil, is(advisory("rejected", wants("checker", 5)), inQueue), waiting},
		{"advisory, and GitHub waits for the status", nil, is(advisory("missing"), reviewStatus("pending")), waiting},

		// Under enforce it waits for the approval of its own commit.
		{"approved", nil, is(enforce("approved")), merges},
		{"approved, and GitHub shows it", nil, is(enforce("approved"), reviewStatus("success")), merges},
		{"approved, and GitHub does not show it yet", nil, is(enforce("approved"), reviewStatus("pending")), waiting},
		{"approved, and GitHub shows the last answer", nil, is(enforce("approved"), reviewStatus("failure")), waiting},
		{"another commit is approved", nil, is(enforce("approved", ofHead("000"))), waiting},
		{"Worklode knows no commit of it", nil, is(enforce("missing", ofHead(""))), waiting},
		{"nobody has looked", nil, is(enforce("missing")), waiting},
		{"it has changed since", nil, is(enforce("outdated")), waiting},
		{"a word this runner does not know", nil, is(enforce("maybe")), waiting},
		{"it needs a person", nil, is(enforce("needs_person")), "1 park review"},
		{"it needs a person, as the run has not said yet that it does not", nil, is(enforce("needs_person"), unsaid), waiting},
		{"another commit needs a person", nil, is(enforce("needs_person", ofHead("000"))), waiting},

		// It becomes ready whatever the gate says, once its checks have passed.
		{"a draft that nobody has looked at", nil, is(enforce("missing"), edited(draft)), "1 ready"},
		{"a draft while another commit is approved", nil, is(enforce("approved", ofHead("000")), edited(draft)), "1 ready"},
		{"a draft that is behind", nil, is(enforce("missing"), edited(draft), edited(behind)), "1 rebase"},
		{"a draft whose checks run", nil, is(enforce("missing"), edited(draft), func(a *Attempt) { a.PR.Checks[1].Conclusion, a.PR.ChecksDone = "", false }), ""},
		{"behind while it waits", nil, is(enforce("missing"), edited(behind)), waiting},
		{"behind once it is approved", nil, is(enforce("approved"), edited(behind)), "1 rebase"},
		{"it conflicts while it waits", nil, is(enforce("missing"), edited(conflicting)), "1 rebase"},
		{"its check fails", nil, is(enforce("missing"), edited(red(ownLog, 1, 2))), repairs},

		// Waiting takes no agent and is no outage.
		{"it holds no agent slot", []func(f *Facts){oneAgent}, is(enforce("missing")), "0 next"},
		{"many wait for hours beside another task", nil, []Attempt{but(green(1, orders), enforce("missing"), since(300)), but(green(2, stock), enforce("outdated"), since(300)), busy}, ""},
		{"nothing else happened for a while", nil, is(enforce("missing"), since(16)), "1 park waits"},
		{"it became ready a moment ago", nil, is(enforce("missing"), since(200), func(a *Attempt) { a.PR.UpdatedAt = ago(5) }), ""},
		{"two wait, and nothing else", nil, []Attempt{but(green(1, orders), enforce("missing"), since(16)), but(green(2, stock), enforce("outdated"), since(16))}, "1 park waits, 2 park waits"},
		{"GitHub never shows the approval", nil, is(enforce("approved"), reviewStatus("pending"), since(16)), "1 park waits"},

		// Somebody asks for changes.
		{"asked after the last agent began", nil, is(enforce("rejected", wants("checker", 70))), repairs},
		{"asked before the last agent began", nil, is(enforce("rejected", wants("checker", 200))), waiting},
		{"asked before and after", nil, is(enforce("rejected", wants("checker", 200), wants("ann", 5))), repairs},
		{"asked again after a repair", nil, is(repaired, enforce("rejected", wants("checker", 10))), repairs},
		{"asked while the repair ran for something else", nil, is(repaired, enforce("rejected", wants("checker", 30))), repairs},
		{"answered by that repair", nil, is(repaired, enforce("rejected", wants("checker", 50))), waiting},
		{"answered by an agent of another machine", nil, is(enforce("rejected", wants("checker", 50), told(40))), waiting},
		{"answered by the agent of the run before", nil, is(tookUp, enforce("rejected", wants("checker", 500), told(400))), waiting},
		{"asked since that agent", nil, is(tookUp, enforce("rejected", wants("checker", 300), told(400))), repairs},
		{"asked about another commit", nil, is(enforce("rejected", wants("checker", 5), ofHead("000"))), waiting},
		{"asked, and it conflicts", nil, is(enforce("rejected", wants("checker", 5)), edited(conflicting)), repairs},
		{"asked, and its check fails", nil, is(enforce("rejected", wants("checker", 5)), edited(red(ownLog, 1, 2))), repairs},
		{"asked, and there is no repair left", []func(f *Facts){noRepairs}, is(enforce("rejected", wants("checker", 5))), "1 park review"},
		{"asked, and there is no money left", []func(f *Facts){broke}, is(enforce("rejected", wants("checker", 5))), "1 park task-budget"},
		{"asked, and the run's rules need a person", nil, is(enforce("rejected", wants("checker", 5)), edited(review)), "1 park review"},
		{"asked, and a review is open on GitHub", nil, is(enforce("rejected", wants("checker", 5)), edited(reviewed)), "1 park review"},
		{"asked, and a person made it a draft", nil, is(enforce("rejected", wants("checker", 5)), func(a *Attempt) { a.PR.Draft, a.PR.Theirs = true, "#7 is a draft that ann made" }), "1 park taken"},
		{"approved, and a person made it a draft", nil, is(enforce("approved"), func(a *Attempt) { a.PR.Draft, a.PR.Theirs = true, "#7 is a draft that ann made" }), "1 park taken"},

		// The merge queue.
		{"queued and approved", nil, is(enforce("approved"), inQueue), waiting},
		{"queued, and not approved any more", nil, is(enforce("missing"), inQueue), out},
		{"queued, and somebody asks for changes", nil, is(enforce("rejected", wants("checker", 5)), inQueue), out},
		{"queued, and it needs a person now", nil, is(enforce("needs_person"), inQueue), out},
		{"queued, and Worklode does not know whether it merged", nil, is(enforce("missing", ofHead("")), inQueue), waiting},
		{"queued, not approved, and Worklode is down", []func(f *Facts){silent}, is(enforce("rejected", wants("checker", 5)), inQueue), "1 unqueue"},
		{"asked to merge a moment ago, and not approved any more", nil, is(enforce("missing"), func(a *Attempt) { a.State = model.AttemptMerging }), out},
		{"thrown out, and not approved any more", nil, is(edited(thrownOut(3, queueCheck(ownLog, 3))), enforce("missing")), waiting},
		{"thrown out, and somebody asks for changes", nil, is(edited(thrownOut(3)), enforce("rejected", wants("checker", 5))), repairs},
		{"a person queued it, and nobody has looked", nil, is(enforce("missing"), inQueue, func(a *Attempt) { a.State = model.AttemptWaiting }), waiting},
		{"a person queued it, and somebody asks for changes", nil, is(enforce("rejected", wants("checker", 5)), inQueue, func(a *Attempt) { a.State = model.AttemptWaiting }), "1 unqueue"},
		{"a person queued it, and it is approved", nil, is(enforce("approved"), inQueue, func(a *Attempt) { a.State = model.AttemptWaiting }), "1 state merging"},

		// The other things that hold a merge.
		{"another task goes first", nil, is(enforce("approved"), waits("WL-9")), ""},
		{"another task goes first, and it is a draft", nil, is(enforce("missing"), waits("WL-9"), edited(draft)), ""},
		{"a broken deploy holds it", nil, []Attempt{but(green(1, orders), enforce("approved")), undeployed(2, 4, 20, orders)}, ""},

		// The end of the run.
		{"the run may not merge", []func(f *Facts){mayNot}, is(enforce("missing")), "1 park merge-off"},
		{"time is up", []func(f *Facts){late}, is(enforce("missing")), "1 park waits"},
		{"time is up, and it is approved", []func(f *Facts){late}, is(enforce("approved")), "1 park stopped"},
		{"time is up, and it is queued", []func(f *Facts){late}, is(enforce("missing"), inQueue), out},
		{"time is up, and somebody asks for changes", []func(f *Facts){late}, is(enforce("rejected", wants("checker", 5))), "1 park stopped"},
		{"time is up, and it was thrown out", []func(f *Facts){late}, is(edited(thrownOut(3)), enforce("missing")), "1 state waiting"},
		{"stopped", []func(f *Facts){stop}, is(enforce("missing")), "1 park waits"},
		{"stopped, and it needs a person", []func(f *Facts){stop}, is(enforce("needs_person")), "1 park review"},

		// The next run.
		{"brought back, and approved", nil, is(tookUp, enforce("approved", told(400))), merges},
		{"brought back, and it still waits", nil, is(tookUp, enforce("missing", told(400))), waiting},
		{"brought back, and somebody asks here and on GitHub", nil, is(tookUp, enforce("rejected", wants("checker", 300), told(400)), asks(ptr("rename it"))), "1 park review"},
		{"brought back, approved, and somebody asked on GitHub", nil, is(tookUp, enforce("approved", told(400)), asks(ptr("rename it"))), "1 park review"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := scene(tt.facts, tt.attempts...)
			if got := said(Decide(f)); got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

// TestWhatHoldsAChange: an agent's approval lands a change after the run, unless
// something held it that only the run looked at.
func TestWhatHoldsAChange(t *testing.T) {
	const orders, stock = "internal/orders/orders.go", "internal/stock/stock.go"
	late := func(f *Facts) { f.Run.Limits.ExpiresAt = ago(5) }
	stop := func(f *Facts) { stopped(f, nil) }
	apart := func(f *Facts) { stop(f); f.Down[ServiceGitHub], f.BackAt[ServiceGitHub] = true, ago(300) }
	parked := func(f *Facts) {
		late(f)
		f.Run.Attempts = []model.RunAttempt{{ID: 99, Repo: "acme/shop", Task: "WL-99", State: model.AttemptParked, ParkReason: model.ParkDeploy}}
	}
	approved := gated("enforce", "approved")
	unread := func(a *Attempt) { a.PR.Asked = nil }
	busy := func(a *Attempt) { a.PR.Checks[1].Conclusion, a.PR.ChecksDone = "", false }
	for _, tt := range []struct {
		name     string
		facts    func(f *Facts)
		attempts []Attempt
		want     string // of the last attempt: why it is parked, and what holds it
	}{
		{"nothing", late, []Attempt{but(green(2, stock), approved)}, "stopped"},
		{"its review", late, []Attempt{but(green(2, stock), gated("enforce", "missing"))}, "waits"},
		{"the order of deploys", late, []Attempt{but(green(2, stock), approved, waits("WL-9"))}, "waits"},
		{"its checks", stop, []Attempt{but(green(2, stock), approved, busy)}, "stopped"},
		{"a deploy that failed", late, []Attempt{undeployed(1, 4, 1, orders), but(green(2, "internal/orders/list.go"), approved)},
			"stopped: the deploy to dev of WL-1 failed, and this change may depend on it, since both change internal/orders"},
		{"a deploy that failed, and its checks run", stop, []Attempt{undeployed(1, 4, 1, orders), but(green(2, "internal/orders/list.go"), approved, busy)},
			"stopped: the deploy to dev of WL-1 failed, and this change may depend on it, since both change internal/orders"},
		{"a deploy that a person has by now", parked, []Attempt{but(green(2, stock), approved)},
			"stopped: the deploy to dev of WL-99 failed, and it is not known what depends on it"},
		{"the turns after a deploy that failed", late, []Attempt{undeployed(1, 4, 1, orders), but(green(2, stock), gated("enforce", "missing"))},
			"waits: the deploy to dev of WL-1 failed, so changes go one at a time, and the run does not see to that any more"},
		{"a review on GitHub", stop, []Attempt{but(green(2, stock), approved, busy, func(a *Attempt) { a.PR.ReviewOpen = true })}, "stopped: " + reviewOpen},
		{"nobody knows what was asked for on GitHub", stop, []Attempt{but(green(2, stock), tookUp, approved, busy, unread)},
			"stopped: it is not known whether somebody has asked for a change on GitHub since an earlier run finished it"},
		{"GitHub does not answer", apart, []Attempt{but(green(2, stock), approved)}, "stopped: GitHub could not be asked about it at the end"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			acts := Decide(scene([]func(f *Facts){tt.facts}, tt.attempts...))
			i := slices.IndexFunc(acts, func(a Action) bool { return a.Kind == ActPark && a.AttemptID == 2 })
			if i < 0 {
				t.Fatalf("Decide = %q", said(acts))
			}
			got := string(acts[i].Park)
			if acts[i].Hold != "" {
				got += ": " + acts[i].Hold
			}
			if got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

// TestReviewGateNotes says to whoever gets the change what it waits for.
func TestReviewGateNotes(t *testing.T) {
	for _, tt := range []struct {
		gate func(a *Attempt)
		want []string
	}{
		{gated("enforce", "missing"), []string{"its checks pass", "Waits for a review by checker", "nce it is approved"}},
		{gated("enforce", "approved", ofHead("000")), []string{"Worklode has not seen its newest commit"}},
		{gated("enforce", "needs_person", func(g *model.RunGate) { g.NeedsPerson = []string{"it changes who may sign in"} }), []string{"a person has to approve it: it changes who may sign in"}},
		{func(a *Attempt) { gated("enforce", "rejected", wants("ann", 5))(a); a.Repairs = 2 }, []string{"ann asks for changes in Worklode", "2 repairs"}},
	} {
		acts := Decide(scene(nil, but(green(1, "internal/orders/orders.go"), tt.gate, since(16), func(a *Attempt) {
			a.PR.UpdatedAt = ago(16)
		})))
		if len(acts) != 1 || acts[0].Kind != ActPark {
			t.Errorf("%v", acts)
			continue
		}
		for _, w := range tt.want {
			if !strings.Contains(acts[0].Note, w) {
				t.Errorf("%q is not in %q", w, acts[0].Note)
			}
		}
	}
}

// TestAnsweredAt takes the newest agent that anybody knows of.
func TestAnsweredAt(t *testing.T) {
	at := func(a model.RunAttempt) time.Time { return AnsweredAt(a) }
	a := model.RunAttempt{}
	if !at(a).IsZero() {
		t.Errorf("nobody has answered, and it says %v", at(a))
	}
	a.Earlier = &model.EarlierWork{AnsweredAt: ptr(ago(10))}
	if !at(a).IsZero() {
		t.Errorf("the agent of the run before was cut short, and it counts: %v", at(a))
	}
	a.Agents = []model.RunAgent{{StartedAt: ago(100)}, {StartedAt: ago(50)}}
	if got := at(a); !got.Equal(ago(50)) {
		t.Errorf("its own agents: %v", got)
	}
	a.Gate = &model.RunGate{AnsweredAt: ptr(ago(20))}
	if got := at(a); !got.Equal(ago(20)) {
		t.Errorf("the server: %v", got)
	}
}
