package run

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

const usd = 1_000_000

var night = time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)

func ago(minutes float64) time.Time {
	return night.Add(-time.Duration(minutes * float64(time.Minute)))
}

func ptr[T any](v T) *T { return &v }

// facts is a run in the middle of the night with one attempt on WL-1, which
// asked for more work half a minute ago.
func facts(edit ...func(f *Facts, a *Attempt)) Facts {
	f := Facts{
		Now: night,
		Run: model.Run{State: model.RunActive, SpentMicros: 5 * usd, Limits: model.RunLimits{
			MaxAgents: 3, BudgetMicros: 50 * usd, TaskMicros: 4 * usd, ExpiresAt: night.Add(5 * time.Hour),
			MaxRestarts: 2, MaxRepairs: 2, MayMerge: true}},
		Down: map[Service]bool{}, BackAt: map[Service]time.Time{}, Outages: map[string]Outage{},
		MainChecks: map[string][]Check{}, DeployFixed: map[string]bool{},
		LastNext: model.NoAttemptNoneReady, LastNextAt: ago(0.5),
	}
	a := attempt(1)
	for _, e := range edit {
		e(&f, &a)
	}
	f.Attempts = append(f.Attempts, a)
	return f
}

func attempt(id int64) Attempt {
	return Attempt{RunAttempt: model.RunAttempt{
		ID: id, Task: fmt.Sprintf("WL-%d", id), Repo: "acme/shop", Branch: fmt.Sprintf("WL-%d-x", id),
		State: model.AttemptWorking, SpentMicros: usd, StartedAt: ago(200), UpdatedAt: ago(5)}}
}

type edit = func(f *Facts, a *Attempt)

// ran appends a launch that ended the given minutes ago.
func ran(why model.AgentPurpose, how model.AgentOutcome, minutes float64) edit {
	return func(_ *Facts, a *Attempt) {
		a.Agents = append(a.Agents, model.RunAgent{ID: int64(len(a.Agents) + 1), Purpose: why, Outcome: how,
			StartedAt: ago(minutes + 20), EndedAt: ptr(ago(minutes))})
	}
}

// running opens a launch whose sandbox is alive and showed progress the given
// minutes ago.
func running(why model.AgentPurpose, minutes float64) edit {
	return func(f *Facts, a *Attempt) {
		g := model.RunAgent{ID: int64(len(a.Agents) + 1), Purpose: why, ReservedMicros: 3 * usd, StartedAt: ago(100)}
		a.Agents = append(a.Agents, g)
		a.Sandbox = Sandbox{Agent: &g, Alive: true, ProgressAt: ago(minutes)}
		f.Run.ReservedMicros += g.ReservedMicros
	}
}

func dead(_ *Facts, a *Attempt) { a.Sandbox.Alive = false }

func says(o model.AgentOutcome, note string) edit {
	return func(_ *Facts, a *Attempt) { a.Sandbox.Result, a.Sandbox.Note = o, note }
}

// pushed is a finished change with an open pull request whose checks passed.
func pushed(f *Facts, a *Attempt) {
	ran(model.AgentBuild, model.AgentDone, 60)(f, a)
	a.State, a.HeadSHA, a.PRNumber = model.AttemptWaiting, "aaa", 7
	a.Change = Change{SHA: "aaa", Pushed: true, Diff: diffOf("internal/orders/orders.go")}
	a.PR = &PullRequest{Number: 7, HeadSHA: "aaa", Open: true, ChecksDone: true, UpdatedAt: ago(50), Checks: []Check{
		{Name: "lint", RunID: 70, Attempt: 1, Conclusion: "success", FinishedAt: ago(4)},
		{Name: "test", RunID: 70, Attempt: 1, Conclusion: "success", FinishedAt: ago(3)}}}
}

const (
	ownLog = "--- FAIL: TestTotals (0.01s)\n    orders_test.go:40: total = 3, want 4\nFAIL\tgithub.com/acme/shop/internal/orders\t2.0s\n"
	oddLog = "--- FAIL: TestOdd (0.01s)\n    odd_test.go:4: odd\nFAIL\tgithub.com/acme/shop/internal/odd\t2.0s\n"
	netLog = "go: x@v1: Get \"https://proxy.golang.org/x\": dial tcp: lookup proxy.golang.org: i/o timeout\n"
)

// red makes the test check fail with a log, its attempt-th run, the given
// minutes ago.
func red(log string, n int, minutes float64) edit {
	return func(f *Facts, a *Attempt) {
		if a.PR == nil {
			pushed(f, a)
		}
		a.Change.Diff = diffOf("internal/orders/orders.go", "internal/orders/orders_test.go")
		a.PR.Checks[1] = Check{Name: "test", JobID: 9, RunID: 70, Attempt: n, Conclusion: "failure", Log: log, FinishedAt: ago(minutes)}
	}
}

// thrownOut is a change the merge queue sent back the given minutes ago.
func thrownOut(minutes float64, checks ...Check) edit {
	return func(f *Facts, a *Attempt) {
		pushed(f, a)
		a.State, a.UpdatedAt = model.AttemptMerging, ago(minutes)
		a.PR.Dequeued, a.PR.Dequeues = true, 1
		a.PR.Checks = append(a.PR.Checks, checks...)
	}
}

func queueCheck(log string, minutes float64) Check {
	return Check{Name: "test", RunID: 71, Attempt: 1, Conclusion: "failure", FromQueue: true, Log: log, FinishedAt: ago(minutes)}
}

func set(fn func(a *Attempt)) edit     { return func(_ *Facts, a *Attempt) { fn(a) } }
func forRun(fn func(f *Facts)) edit    { return func(f *Facts, _ *Attempt) { fn(f) } }
func down(s Service) edit              { return forRun(func(f *Facts) { f.Down[s] = true }) }
func back(s Service, min float64) edit { return forRun(func(f *Facts) { f.BackAt[s] = ago(min) }) }
func expired(minutes float64) edit {
	return forRun(func(f *Facts) { f.Run.Limits.ExpiresAt = ago(minutes) })
}

// failedDeploy parks another task's merge in the same repository.
func failedDeploy(f *Facts, _ *Attempt) {
	f.Run.Attempts = []model.RunAttempt{{ID: 99, Repo: "acme/shop", Task: "WL-99", State: model.AttemptParked, ParkReason: model.ParkDeploy}}
}
func stopped(f *Facts, _ *Attempt) {
	f.Run.State, f.Run.EndReason = model.RunEnded, model.RunEndStopped
}

// closed is a run the server ended because its time was up.
func closed(f *Facts, _ *Attempt) {
	f.Run.State, f.Run.EndReason = model.RunEnded, model.RunEndExpired
}
func paused(f *Facts, _ *Attempt) { f.Run.State = model.RunPaused }
func queued(_ *Facts, a *Attempt) { a.State, a.PR.Queued = model.AttemptMerging, true }
func behind(_ *Facts, a *Attempt) { a.PR.Behind = true }
func merged(_ *Facts, a *Attempt) {
	a.State, a.PR.Merged, a.PR.Open, a.Deploy = model.AttemptMerged, true, false, DeployPending
}

// begins is whether an action starts something, which no run may do after its
// end.
func begins(a Action) bool {
	return slices.Contains([]ActionKind{ActNext, ActLaunch, ActMerge, ActRebase, ActRerun}, a.Kind) || a.State == model.AttemptMerging
}

// short writes an action as a word or two, for tables.
func short(a Action) string {
	s := string(a.Kind)
	for _, v := range []string{string(a.Purpose), string(a.Outcome), string(a.State), string(a.Park), string(a.End)} {
		if v != "" {
			s += " " + v
		}
	}
	return s
}

func shorts(acts []Action) string {
	var s []string
	for _, a := range acts {
		s = append(s, short(a))
	}
	return strings.Join(s, ", ")
}

func TestDecide(t *testing.T) {
	resumeCheck := "resume keeps the check"
	tests := []struct {
		name  string
		facts []edit
		want  string // the actions, in order
	}{
		// An open launch or a live sandbox.
		{"it works", []edit{running("build", 1)}, ""},
		{"it works, and the state says otherwise", []edit{running("repair", 1), set(func(a *Attempt) { a.State = model.AttemptWaiting })}, "state working"},
		{"it finished and its sandbox is gone", []edit{running("build", 1), dead, says("done", "")}, "settle done"},
		{"it finished and its sandbox still runs", []edit{running("build", 1), says("done", "")}, "kill done"},
		{"it finished after the run was stopped", []edit{running("build", 1), dead, says("done", ""), stopped}, "settle done"},
		{"it says it is blocked", []edit{running("build", 1), dead, says("blocked", "no access")}, "settle blocked, park blocked"},
		{"it says it is blocked and still runs", []edit{running("build", 1), says("blocked", "no access")}, "kill blocked, park blocked"},
		{"it is blocked on a task a person took", []edit{running("build", 1), dead, says("blocked", ""), set(func(a *Attempt) { a.Taken = true })}, "settle blocked"},
		{"it died", []edit{running("build", 3), dead}, "settle crashed"},
		{"it died while the model was down", []edit{running("build", 3), dead, down(ServiceModel)}, "settle killed"},
		{"it died before the model came back", []edit{running("build", 9), dead, back(ServiceModel, 4)}, "settle killed"},
		{"it died after the model came back", []edit{running("build", 3), dead, back(ServiceModel, 4)}, "settle crashed"},
		{"it died without money", []edit{running("build", 3), dead, set(func(a *Attempt) { a.Sandbox.OutOfMoney = true })}, "settle budget"},
		{"it runs without money", []edit{running("build", 3), set(func(a *Attempt) { a.Sandbox.OutOfMoney = true })}, "kill budget"},
		{"it never started", []edit{running("build", 3), dead, set(func(a *Attempt) { a.Sandbox.ProgressAt = time.Time{} })}, "settle killed"},
		{"it is just starting", []edit{running("build", 3), dead, set(func(a *Attempt) { a.Sandbox.ProgressAt, a.Sandbox.Agent.StartedAt = time.Time{}, ago(1) })}, ""},
		{"it may start late after the server came back", []edit{running("build", 3), dead, back(ServiceWorklode, 1), set(func(a *Attempt) { a.Sandbox.ProgressAt = time.Time{} })}, ""},
		{"it is quiet for 19 minutes", []edit{running("build", 19)}, ""},
		{"it is quiet for 20 minutes", []edit{running("build", 20)}, "kill hung"},
		{"it is quiet while the model is down", []edit{running("build", 40), down(ServiceModel)}, ""},
		{"it is quiet since the model came back", []edit{running("build", 40), back(ServiceModel, 5)}, ""},
		{"it is quiet long after the model came back", []edit{running("build", 40), back(ServiceModel, 21)}, "kill hung"},
		{"it is quiet since the server came back", []edit{running("build", 40), back(ServiceWorklode, 5)}, ""},
		{"a sandbox nobody pays for", []edit{ran("build", "crashed", 1), set(func(a *Attempt) { a.Sandbox.Alive = true })}, "kill killed"},
		{"a launch the runner does not know", []edit{running("build", 1), set(func(a *Attempt) { a.Sandbox = Sandbox{} })}, "settle killed"},
		{"the run was stopped", []edit{running("build", 1), stopped}, "kill killed"},
		{"the run is paused", []edit{running("build", 1), paused}, ""},
		{"the time is up", []edit{running("build", 1), expired(29)}, ""},
		{"the time is up and the server closed the run", []edit{running("build", 1), expired(29), forRun(func(f *Facts) { f.Run.State, f.Run.EndReason = model.RunEnded, model.RunEndExpired })}, ""},
		{"the time is up for 30 minutes", []edit{running("build", 1), expired(30)}, "kill killed"},
		{"a person took the task", []edit{running("build", 1), set(func(a *Attempt) { a.Taken = true })}, "kill killed"},
		{"a person merged it while an agent repaired it", []edit{pushed, running("repair", 1), merged}, "kill killed"},
		{"a person closed it while an agent repaired it", []edit{pushed, running("repair", 1), set(func(a *Attempt) { a.State, a.PR.Open = "working", false })}, "kill killed"},
		{"a person pushed while an agent repaired it", []edit{pushed, running("repair", 1), set(func(a *Attempt) { a.State, a.PR.HeadSHA = "working", "fff" })}, "kill killed"},
		{"the same, and GitHub is down", []edit{pushed, running("repair", 1), down(ServiceGitHub), set(func(a *Attempt) { a.State, a.PR.HeadSHA = "working", "fff" })}, ""},
		{"Worklode is down", []edit{running("build", 40), down(ServiceWorklode)}, ""},
		{"Worklode is down after a stop", []edit{running("build", 1), down(ServiceWorklode), stopped}, "kill killed"},

		// After a launch.
		{"its work is not saved", []edit{ran("build", "crashed", 1), set(func(a *Attempt) { a.Change.Unsaved = true })}, "settle crashed"},
		{"it has no agent", nil, "launch build"},
		{"its agent died", []edit{ran("build", "crashed", 1)}, "launch resume"},
		{"its agent hung twice", []edit{ran("build", "hung", 30), ran("resume", "hung", 1)}, "launch resume"},
		{"its agent died three times", []edit{ran("build", "crashed", 60), ran("resume", "hung", 30), ran("resume", "crashed", 1)}, "park crashed"},
		{"its agent died once and was lost four times", []edit{ran("build", "crashed", 60), ran("resume", "killed", 50), ran("resume", "killed", 40), ran("resume", "killed", 30), ran("resume", "killed", 9)}, "launch resume"},
		{"its agent was lost a moment ago", []edit{ran("build", "killed", 0.5)}, ""},
		{"its agent was lost six times", []edit{ran("build", "killed", 60), ran("resume", "killed", 50), ran("resume", "killed", 40), ran("resume", "killed", 30), ran("resume", "killed", 20), ran("resume", "killed", 9)}, "park outage"},
		{"the server refuses another launch", []edit{ran("build", "killed", 11), set(func(a *Attempt) { a.Restarts = 2 })}, "park outage"},
		{"the server refuses another launch after a crash", []edit{ran("build", "killed", 60), ran("resume", "killed", 40), ran("resume", "crashed", 11), set(func(a *Attempt) { a.Restarts = 2 })}, "park outage"},
		{"the server may refuse another launch after a crash", []edit{ran("build", "killed", 60), ran("resume", "killed", 40), ran("resume", "crashed", 1), set(func(a *Attempt) { a.Restarts = 2 })}, "launch resume"},
		{"its reservation ran out, and the task has money", []edit{ran("build", "budget", 1)}, "launch resume"},
		{"the task has no money", []edit{ran("build", "budget", 1), set(func(a *Attempt) { a.SpentMicros = 3_800_000 })}, "park task-budget"},
		{"the task has just enough money", []edit{ran("build", "budget", 1), set(func(a *Attempt) { a.SpentMicros = 3 * usd })}, "launch resume"},
		{"the run has no money left after a meter failed", []edit{ran("build", "crashed", 1), forRun(func(f *Facts) { f.Run.SpentMicros, f.Run.OverspentMicros = 48*usd, 1*usd+1 })}, "park budget"},
		{"the run has no money", []edit{ran("build", "crashed", 1), forRun(func(f *Facts) { f.Run.SpentMicros = 49_800_000 })}, "park budget"},
		{"the run has no money until another agent ends", []edit{ran("build", "crashed", 1), forRun(func(f *Facts) { f.Run.SpentMicros, f.Run.ReservedMicros = 46*usd, 4*usd })}, ""},
		{"it is blocked, and the runner restarted", []edit{ran("build", "blocked", 1)}, "park blocked"},
		{"paused after a crash", []edit{ran("build", "crashed", 1), paused}, ""},
		{"no model after a crash", []edit{ran("build", "crashed", 1), down(ServiceModel)}, ""},
		{"no GitHub after a crash", []edit{ran("build", "crashed", 1), down(ServiceGitHub)}, "launch resume"},
		{"no GitHub after a crash with a pull request", []edit{pushed, ran("repair", "crashed", 1), down(ServiceGitHub)}, ""},
		{"no Worklode after a crash", []edit{ran("build", "crashed", 1), down(ServiceWorklode)}, ""},
		{"stopped after a crash", []edit{ran("build", "crashed", 1), stopped}, "park stopped"},
		{"stopped after a crash, and GitHub is down", []edit{ran("build", "crashed", 1), stopped, down(ServiceGitHub)}, "park stopped"},
		{"no time left after a crash", []edit{ran("build", "crashed", 1), expired(1)}, "park stopped"},
		{"a person took it after a crash", []edit{ran("build", "crashed", 1), set(func(a *Attempt) { a.Taken = true })}, "park taken"},
		{resumeCheck, []edit{red(ownLog, 1, 30), ran("repair", "crashed", 1), set(func(a *Attempt) { a.State = "working" })}, "launch resume"},
		{"it changed nothing", []edit{ran("build", "done", 1)}, "park no-change"},
		{"it finished", []edit{ran("build", "done", 1), set(func(a *Attempt) { a.Change.SHA = "aaa" })}, "publish"},
		{"it finished, and the run was stopped", []edit{ran("build", "done", 1), set(func(a *Attempt) { a.Change.SHA = "aaa" }), stopped}, "park stopped"},
		{"it finished a repair", []edit{pushed, set(func(a *Attempt) { a.Change.SHA, a.Change.Pushed = "bbb", false })}, "publish"},
		{"it cannot be published", []edit{ran("build", "done", 91), set(func(a *Attempt) { a.Change.SHA, a.UpdatedAt = "aaa", ago(91) })}, "park outage"},
		{"an old closed pull request on the branch is not its own", []edit{ran("build", "done", 1), set(func(a *Attempt) {
			a.Change.SHA = "aaa"
			a.PR = &PullRequest{Number: 3, HeadSHA: "old", UpdatedAt: ago(9999)}
		})}, "publish"},

		// The pull request, before its checks.
		{"a person merged it", []edit{pushed, set(func(a *Attempt) { a.PR.Merged, a.PR.Open = true, false })}, "state merged"},
		{"it merged after a stop", []edit{pushed, stopped, set(func(a *Attempt) { a.PR.Merged, a.PR.Open = true, false })}, "state merged"},
		{"a person closed it", []edit{pushed, set(func(a *Attempt) { a.PR.Open = false })}, "park closed"},
		{"a person pushed to it", []edit{pushed, set(func(a *Attempt) { a.PR.HeadSHA = "fff" })}, "park taken"},
		{"GitHub shows the old head after a push", []edit{pushed, set(func(a *Attempt) { a.HeadSHA, a.Change.SHA, a.UpdatedAt = "bbb", "bbb", ago(1) })}, ""},
		{"the runner died between a push and its record", []edit{pushed, set(func(a *Attempt) { a.HeadSHA = "old" })}, "state merging, merge"},
		{"the lease is gone and it is queued", []edit{pushed, queued, set(func(a *Attempt) { a.Taken = true })}, "unqueue"},
		{"GitHub cannot find it", []edit{pushed, set(func(a *Attempt) { a.PR = nil })}, ""},
		{"GitHub is down", []edit{pushed, down(ServiceGitHub)}, ""},
		{"GitHub is down and it looks closed", []edit{pushed, down(ServiceGitHub), set(func(a *Attempt) { a.PR.Open = false })}, ""},
		{"it is queued", []edit{pushed, queued}, ""},
		{"it is queued by somebody", []edit{pushed, queued, set(func(a *Attempt) { a.State = "waiting" })}, "state merging"},
		{"it is queued for 90 minutes", []edit{pushed, queued, set(func(a *Attempt) { a.UpdatedAt = ago(90) })}, "unqueue, park outage"},
		{"it is queued when the run stops", []edit{pushed, queued, stopped}, "unqueue, state waiting"},
		{"it left the queue when the run stopped", []edit{pushed, stopped}, "park stopped"},
		{"it may still get into the queue when the run stops", []edit{pushed, stopped, set(func(a *Attempt) { a.State = "merging" })}, "unqueue, state waiting"},
		{"it is queued when the run stops and Worklode is down", []edit{pushed, queued, stopped, down(ServiceWorklode)}, "unqueue"},
		{"it is queued when the run is paused", []edit{pushed, queued, paused}, "unqueue, state waiting"},
		{"it is queued when the time is up", []edit{pushed, queued, expired(59)}, ""},
		{"it is queued an hour after the time was up", []edit{pushed, queued, expired(60)}, "unqueue, state waiting"},
		{"it is queued by somebody when the time is up", []edit{pushed, queued, expired(1), set(func(a *Attempt) { a.State = "waiting" })}, ""},
		{"it is queued, the time is up, and a person stops the run", []edit{pushed, queued, expired(20), stopped}, "unqueue, state waiting"},
		{"it is queued, the time is up, and the server closed the run", []edit{pushed, queued, expired(20), closed}, ""},
		{"it is queued, the time is up, and the run is paused", []edit{pushed, queued, expired(20), paused}, "unqueue, state waiting"},
		{"it landed after the time was up", []edit{pushed, queued, expired(20), merged, set(func(a *Attempt) { a.State = "merging" })}, "state merged"},
		{"it is queued when a deploy fails", []edit{pushed, queued, failedDeploy}, "unqueue, state waiting"},
		{"GitHub sees a conflict", []edit{pushed, set(func(a *Attempt) { a.PR.Conflicting = true })}, "rebase"},
		{"a conflict in the queue's state", []edit{pushed, set(func(a *Attempt) { a.PR.Conflicting, a.State = true, "merging" })}, "rebase, state waiting"},
		{"a conflict a rebase cannot solve", []edit{pushed, set(func(a *Attempt) { a.Change.Conflict = true })}, "state working, launch rebase"},
		{"a conflict an agent could not solve", []edit{pushed, ran("rebase", "done", 1), set(func(a *Attempt) { a.Change.Conflict = true })}, "park conflict"},
		{"a new conflict after an agent solved one", []edit{pushed, ran("rebase", "done", 20), set(func(a *Attempt) { a.Change.Conflict = true })}, "state working, launch rebase"},
		{"a third conflict", []edit{pushed, ran("rebase", "done", 90), ran("rebase", "done", 60), ran("rebase", "done", 20), set(func(a *Attempt) { a.Change.Conflict = true })}, "park conflict"},
		{"GitHub sees a conflict for 90 minutes", []edit{pushed, set(func(a *Attempt) { a.PR.Conflicting, a.UpdatedAt = true, ago(90) })}, "park conflict"},
		{"GitHub sees a conflict and no time is left", []edit{pushed, expired(1), set(func(a *Attempt) { a.PR.Conflicting = true })}, "park stopped"},
		{"a conflict and no time left", []edit{pushed, expired(1), set(func(a *Attempt) { a.Change.Conflict = true })}, "park stopped"},

		// Its checks.
		{"they run", []edit{pushed, set(func(a *Attempt) { a.PR.ChecksDone, a.State = false, "working" })}, "state waiting"},
		{"one runs, whatever the sum says", []edit{pushed, set(func(a *Attempt) { a.PR.Checks[1].Conclusion = "" })}, ""},
		{"they run for 90 minutes", []edit{pushed, set(func(a *Attempt) {
			a.PR.ChecksDone, a.PR.Checks, a.UpdatedAt = false, nil, ago(90)
		})}, "park outage"},
		{"the same, and GitHub came back", []edit{pushed, back(ServiceGitHub, 30), set(func(a *Attempt) {
			a.PR.ChecksDone, a.PR.Checks, a.UpdatedAt = false, nil, ago(90)
		})}, ""},
		{"there are none", []edit{pushed, set(func(a *Attempt) { a.PR.Checks = nil })}, ""},
		{"there are none for 10 minutes", []edit{pushed, set(func(a *Attempt) { a.PR.Checks, a.UpdatedAt = nil, ago(10) })}, "park review"},
		{"green", []edit{pushed}, "state merging, merge"},
		{"green, a second before the time is up", []edit{pushed, expired(-1.0 / 60)}, "state merging, merge"},
		{"green, the time is up", []edit{pushed, expired(0)}, "park stopped"},
		{"green, the server closed the run", []edit{pushed, expired(1), closed}, "park stopped"},
		{"green, the time is up, paused", []edit{pushed, expired(0), paused}, "park stopped"},
		{"green, the time is up, a deploy failed", []edit{pushed, expired(0), failedDeploy}, "park stopped"},
		{"green, the time is up, needs a review", []edit{pushed, expired(0), set(func(a *Attempt) { a.Change.Review = "x" })}, "park review"},
		{"green, the time is up, the run may not merge", []edit{pushed, expired(0), forRun(func(f *Facts) { f.Run.Limits.MayMerge = false })}, "park merge-off"},
		{"its checks run when the time is up", []edit{pushed, expired(59), set(func(a *Attempt) { a.PR.ChecksDone = false })}, ""},
		{"its checks run an hour after the time was up", []edit{pushed, expired(60), set(func(a *Attempt) { a.PR.ChecksDone = false })}, "park stopped"},
		{"finished after the time was up", []edit{ran("build", "done", 1), expired(20), set(func(a *Attempt) { a.Change.SHA = "aaa" })}, "publish"},
		{"asked to merge just before the time was up", []edit{pushed, expired(0.3), set(func(a *Attempt) { a.State, a.UpdatedAt = "merging", ago(0.5) })}, ""},
		{"the same, and it did not get into the queue", []edit{pushed, expired(0.8), set(func(a *Attempt) { a.State, a.UpdatedAt = "merging", ago(1) })}, "unqueue, state waiting"},
		{"green, needs a review", []edit{pushed, set(func(a *Attempt) { a.Change.Review = "It changes a database migration." })}, "park review"},
		{"green, needs a review, and the run may not merge", []edit{pushed, set(func(a *Attempt) { a.Change.Review = "x" }), forRun(func(f *Facts) { f.Run.Limits.MayMerge = false })}, "park review"},
		{"green, needs a review, and the run was stopped", []edit{pushed, stopped, set(func(a *Attempt) { a.Change.Review = "x" })}, "park review"},
		{"not green yet, needs a review", []edit{pushed, set(func(a *Attempt) { a.Change.Review, a.PR.ChecksDone = "x", false })}, ""},
		{"green, a review is open", []edit{pushed, set(func(a *Attempt) { a.PR.ReviewOpen = true })}, "park review"},
		{"green, the run may not merge", []edit{pushed, forRun(func(f *Facts) { f.Run.Limits.MayMerge = false })}, "park merge-off"},
		{"green, paused", []edit{pushed, paused}, ""},
		{"green, behind main", []edit{pushed, behind}, "state merging, merge"},
		{"asked to merge a moment ago", []edit{pushed, set(func(a *Attempt) { a.State, a.UpdatedAt = "merging", ago(0.5) })}, ""},
		{"asked to merge and nothing happened", []edit{pushed, set(func(a *Attempt) { a.State, a.UpdatedAt = "merging", ago(1) })}, "state waiting, state merging, merge"},
		{"the same, and it is behind", []edit{pushed, behind, set(func(a *Attempt) { a.State, a.UpdatedAt = "merging", ago(1) })}, "rebase, state waiting"},
		{"GitHub refuses the merge for 30 minutes", []edit{pushed, set(func(a *Attempt) { a.State, a.UpdatedAt = "merging", ago(1) }), forRun(func(f *Facts) {
			f.Outages["merge of WL-1"] = Outage{Since: ago(30), LastRetry: ago(1), Tasks: []string{"WL-1"}}
		})}, "park review"},

		// Red checks.
		{"red in a file it touches", []edit{red(ownLog, 1, 1)}, "state working, launch repair"},
		{"red there for the third time", []edit{pushed, ran("repair", "done", 50), ran("repair", "done", 40), red(ownLog, 1, 1)}, "park checks"},
		{"red there, and the agent changed nothing for it", []edit{red(ownLog, 1, 30), ran("repair", "done", 10)}, "rerun"},
		{"red there, no time left", []edit{red(ownLog, 1, 1), expired(1)}, "park stopped"},
		{"red there for the third time, no time left", []edit{pushed, ran("repair", "done", 50), ran("repair", "done", 40), red(ownLog, 1, 1), expired(1)}, "park checks"},
		{"red elsewhere, no time left", []edit{red(oddLog, 1, 1), expired(1)}, "park stopped"},
		{"red elsewhere again, behind main, no time left", []edit{red(oddLog, 2, 1), behind, expired(1)}, "park stopped"},
		{"no network, no time left", []edit{red(netLog, 1, 0.5), expired(1)}, "park stopped"},
		{"red there, paused", []edit{red(ownLog, 1, 1), paused}, ""},
		{"red elsewhere", []edit{red(oddLog, 1, 1)}, "rerun"},
		{"red elsewhere, paused", []edit{red(oddLog, 1, 1), paused}, "rerun"},
		{"red elsewhere again", []edit{red(oddLog, 2, 1)}, "state working, launch repair"},
		{"red elsewhere again, behind main", []edit{red(oddLog, 2, 1), behind}, "rebase"},
		{"red elsewhere again on the new base", []edit{red(oddLog, 1, 1), behind, forRun(func(f *Facts) {
			f.Outages[Signature(Check{Name: "test", Conclusion: "failure", Log: oddLog})] = Outage{Since: ago(30), LastRetry: ago(20), Tasks: []string{"WL-1"}}
		})}, "state working, launch repair"},
		{"red after it passed", []edit{red(ownLog, 2, 1), set(func(a *Attempt) { a.PR.Checks[1].PassedBefore = true })}, "rerun"},
		{"no network a moment ago", []edit{red(netLog, 1, 0.5)}, ""},
		{"no network for a minute", []edit{red(netLog, 1, 1)}, "rerun"},
		{"no network again", []edit{red(netLog, 2, 4)}, ""},
		{"no network again for 5 minutes", []edit{red(netLog, 2, 5)}, "rerun"},
		{"no network a third time", []edit{red(netLog, 3, 14)}, ""},
		{"no network a third time for 15 minutes", []edit{red(netLog, 3, 15)}, "rerun"},
		{"no network for 90 minutes", []edit{red(netLog, 5, 1), forRun(func(f *Facts) {
			f.Outages[Signature(Check{Name: "test", Conclusion: "failure", Log: netLog})] = Outage{Since: ago(90), LastRetry: ago(15), Tasks: []string{"WL-1"}}
		})}, "park outage"},
		{"main is red the same way", []edit{red(ownLog, 1, 9), forRun(func(f *Facts) {
			f.MainChecks["acme/shop"] = []Check{{Name: "test", Conclusion: "failure", Log: ownLog}}
		})}, ""},
		{"main is red the same way for 10 minutes", []edit{red(ownLog, 1, 10), forRun(func(f *Facts) {
			f.MainChecks["acme/shop"] = []Check{{Name: "test", Conclusion: "failure", Log: ownLog}}
		})}, "rerun"},
		{"main was red the same way and has moved", []edit{red(ownLog, 1, 10), behind, forRun(func(f *Facts) {
			f.MainChecks["acme/shop"] = []Check{{Name: "test", Conclusion: "failure", Log: ownLog}}
		})}, "rebase"},
		{"a check nobody can repeat", []edit{red(oddLog, 1, 20), forRun(func(f *Facts) {
			f.Outages[Signature(Check{Name: "test", Conclusion: "failure", Log: oddLog})] = Outage{Since: ago(20), LastRetry: ago(3), Tasks: []string{"WL-1"}}
		})}, "rerun"},
		{"a check nobody can repeat for 30 minutes", []edit{red(oddLog, 1, 30), forRun(func(f *Facts) {
			f.Outages[Signature(Check{Name: "test", Conclusion: "failure", Log: oddLog})] = Outage{Since: ago(30), LastRetry: ago(3), Tasks: []string{"WL-1"}}
		})}, "park outage"},
		{"only the summary job is known, again", []edit{red("triage: success\nlint: success\ntest: failure\n", 2, 1)}, "state working, launch repair"},
		{"only the summary job is known", []edit{red("triage: success\nlint: success\ntest: failure\n", 1, 1)}, "rerun"},

		// The merge queue.
		{"thrown out a moment ago", []edit{thrownOut(0.5, queueCheck(oddLog, 0.5))}, ""},
		{"thrown out for a check", []edit{thrownOut(2, queueCheck(oddLog, 1.5))}, "state waiting, state merging, merge"},
		{"thrown out for the network", []edit{thrownOut(2, queueCheck(netLog, 0.5))}, ""},
		{"thrown out for the network a minute ago", []edit{thrownOut(2, queueCheck(netLog, 1))}, "state waiting, state merging, merge"},
		{"thrown out for a file it touches, behind main", []edit{thrownOut(2, queueCheck(ownLog, 1.5)), behind, set(func(a *Attempt) { a.Change.Diff = diffOf("internal/orders/orders_test.go") })}, "rebase, state waiting"},
		{"thrown out for a file it touches", []edit{thrownOut(2, queueCheck(ownLog, 1.5)), set(func(a *Attempt) { a.Change.Diff = diffOf("internal/orders/orders_test.go") })}, "state working, launch repair"},
		{"thrown out without a word, behind main", []edit{thrownOut(2), behind}, "rebase, state waiting"},
		{"thrown out without a word", []edit{thrownOut(4)}, ""},
		{"thrown out without a word 5 minutes ago", []edit{thrownOut(5)}, "state waiting, state merging, merge"},
		{"thrown out over an old failure", []edit{thrownOut(2, queueCheck(ownLog, 30)), behind}, "rebase, state waiting"},
		{"thrown out for a check, the time is up", []edit{thrownOut(2, queueCheck(oddLog, 1.5)), expired(5)}, "park stopped"},
		{"thrown out for a file it touches, the time is up", []edit{thrownOut(2, queueCheck(ownLog, 1.5)), behind, expired(5), set(func(a *Attempt) { a.Change.Diff = diffOf("internal/orders/orders_test.go") })}, "park stopped"},
		{"thrown out without a word, the time is up", []edit{thrownOut(2), behind, expired(5)}, "park stopped"},
		{"thrown out when the run stops", []edit{thrownOut(2, queueCheck(oddLog, 1.5)), stopped}, "park stopped"},
		{"queued again a moment ago when the run stops", []edit{thrownOut(0.5, queueCheck(oddLog, 5)), stopped}, "unqueue, state waiting"},
		{"thrown out while the run is paused", []edit{thrownOut(2, queueCheck(oddLog, 1.5)), paused}, ""},
		{"thrown out, paused, and the time is up", []edit{thrownOut(2, queueCheck(oddLog, 1.5)), paused, expired(1)}, "park stopped"},
		{"asked to merge, paused, and the time is up", []edit{pushed, paused, expired(1), set(func(a *Attempt) { a.State, a.UpdatedAt = "merging", ago(2) })}, "unqueue, state waiting"},
		{"thrown out five times", []edit{thrownOut(2, queueCheck(oddLog, 1.5)), set(func(a *Attempt) { a.PR.Dequeues = 5 })}, "park checks"},
		{"thrown out five times for the network", []edit{thrownOut(2, queueCheck(netLog, 1.5)), set(func(a *Attempt) { a.PR.Dequeues = 5 })}, "park outage"},

		// On main.
		{"the deploy runs", []edit{pushed, merged}, ""},
		{"the deploy is confirmed", []edit{pushed, merged, set(func(a *Attempt) { a.Deploy = DeployConfirmed })}, "state landed"},
		{"the deploy is confirmed after a stop", []edit{pushed, merged, stopped, set(func(a *Attempt) { a.Deploy = DeployConfirmed })}, "state landed"},
		{"the deploy failed", []edit{pushed, merged, set(func(a *Attempt) { a.Deploy = DeployFailed })}, "park deploy"},
		{"the deploy takes 30 minutes", []edit{pushed, merged, set(func(a *Attempt) { a.UpdatedAt = ago(30) })}, "park deploy"},
		{"the deploy takes 30 minutes, 10 of them without GitHub", []edit{pushed, merged, back(ServiceGitHub, 20), set(func(a *Attempt) { a.UpdatedAt = ago(30) })}, ""},
		{"the deploy takes 30 minutes and GitHub is down", []edit{pushed, merged, down(ServiceGitHub), set(func(a *Attempt) { a.UpdatedAt = ago(30) })}, ""},

		// Final attempts.
		{"it landed", []edit{running("build", 99), set(func(a *Attempt) { a.State = model.AttemptLanded }), forRun(func(f *Facts) { f.LastNext = model.NoAttemptCapacity })}, ""},
		{"it is parked", []edit{pushed, set(func(a *Attempt) { a.State = model.AttemptParked }), forRun(func(f *Facts) { f.LastNext = model.NoAttemptCapacity })}, ""},
	}
	for _, tt := range tests {
		// Whatever the row is about, nothing begins once the time is up or a
		// person stopped the run.
		for name, end := range map[string]edit{"with its time up": expired(1), "closed": func(f *Facts, a *Attempt) { expired(1)(f, a); closed(f, a) }, "stopped": stopped} {
			for _, act := range Decide(facts(append(slices.Clone(tt.facts), end)...)) {
				if begins(act) {
					t.Errorf("%s, and the run is %s: Decide asks for %s", tt.name, name, short(act))
				}
			}
		}
		t.Run(tt.name, func(t *testing.T) {
			f := facts(tt.facts...)
			got := Decide(f)
			if shorts(got) != tt.want {
				t.Errorf("Decide = %q, want %q", shorts(got), tt.want)
			}
			for _, act := range got {
				if act.AttemptID != 1 {
					t.Errorf("%s is for attempt %d", short(act), act.AttemptID)
				}
				if act.Kind == ActPark && act.Note == "" {
					t.Error("a person is not told why it was parked")
				}
				if act.Kind == ActMerge && act.HeadSHA != "aaa" {
					t.Errorf("merges head %q", act.HeadSHA)
				}
				wantsCheck := act.Kind == ActRerun || act.Purpose == model.AgentRepair || tt.name == resumeCheck
				if wantsCheck != (act.Check != nil) {
					t.Errorf("%s has check %v", short(act), act.Check)
				}
			}
			if !reflect.DeepEqual(got, Decide(f)) {
				t.Error("the same facts give other actions")
			}
		})
	}
}

// What several attempts do to each other.
func TestDecideTogether(t *testing.T) {
	other := func(id int64, edits ...edit) edit {
		return func(f *Facts, _ *Attempt) {
			b := attempt(id)
			for _, e := range edits {
				e(f, &b)
			}
			f.Attempts = append(f.Attempts, b)
		}
	}
	agents := func(n int) edit { return forRun(func(f *Facts) { f.Run.Limits.MaxAgents = n }) }
	ask := forRun(func(f *Facts) { f.LastNext = "" })
	shared := func(o Outage) edit {
		return forRun(func(f *Facts) { f.Outages[Signature(Check{Name: "test", Conclusion: "failure", Log: oddLog})] = o })
	}
	for _, tt := range []struct {
		name  string
		facts []edit
		want  string // "attempt: actions" for every action
	}{
		{"finish first when one agent may run", []edit{agents(1), ask, ran("build", "crashed", 1), other(2, red(ownLog, 1, 1)), other(3, pushed, set(func(a *Attempt) { a.Change.Conflict = true }))},
			"3 state working, 3 launch rebase"},
		{"all of them, and no new task", []edit{agents(3), ask, ran("build", "crashed", 1), other(2, red(ownLog, 1, 1)), other(3, pushed, set(func(a *Attempt) { a.Change.Conflict = true }))},
			"3 state working, 3 launch rebase, 2 state working, 2 launch repair, 1 launch resume"},
		{"a new task when there is room", []edit{agents(2), ask, ran("build", "crashed", 1)}, "1 launch resume, 0 next"},
		{"money for one launch", []edit{ran("build", "crashed", 1), other(2, ran("build", "crashed", 1)), forRun(func(f *Facts) { f.Run.SpentMicros = 47*usd + 100_000 })}, "1 launch resume"},
		{"a live sandbox takes a slot", []edit{agents(1), running("build", 1), other(2, ran("build", "crashed", 1))}, ""},
		{"stopping comes first", []edit{pushed, other(2, running("build", 30)), other(3, pushed, queued, set(func(a *Attempt) { a.Taken = true })), other(4, running("build", 1), dead, says("done", ""))},
			"3 unqueue, 2 kill hung, 4 settle done, 1 state merging, 1 merge"},
		{"a failed deploy holds the repository's merges", []edit{pushed, other(2, pushed, merged, set(func(a *Attempt) { a.Deploy = DeployFailed }))}, "2 park deploy"},
		{"another repository merges", []edit{pushed, other(2, pushed, merged, set(func(a *Attempt) { a.Deploy, a.Repo = DeployFailed, "acme/site" }))}, "2 park deploy, 1 state merging, 1 merge"},
		{"agents go on building", []edit{ran("build", "crashed", 1), other(2, pushed, merged, set(func(a *Attempt) { a.Deploy = DeployFailed }))}, "2 park deploy, 1 launch resume"},
		{"one of two retries a shared failure", []edit{red(oddLog, 1, 12), other(2, red(oddLog, 1, 11))}, "1 rerun"},
		{"not before ten minutes", []edit{red(oddLog, 1, 9), other(2, red(oddLog, 1, 11))}, ""},
		{"the other waits for the first", []edit{pushed, set(func(a *Attempt) { a.PR.ChecksDone, a.PR.Checks[1].Conclusion = false, "" }), other(2, red(oddLog, 1, 20)),
			shared(Outage{Since: ago(20), LastRetry: ago(12), Tasks: []string{"WL-1"}})}, ""},
		{"the check passes again for the first", []edit{pushed, other(2, red(oddLog, 1, 20)), shared(Outage{Since: ago(20), LastRetry: ago(12), Tasks: []string{"WL-1"}})},
			"1 state merging, 1 merge, 2 rerun"},
		{"both give up after 90 minutes", []edit{red(oddLog, 3, 1), other(2, red(oddLog, 1, 30)), shared(Outage{Since: ago(90), LastRetry: ago(2), Tasks: []string{"WL-1"}})},
			"1 park outage, 2 park outage"},
		{"the one that touches the file repairs it", []edit{red(oddLog, 1, 12), set(func(a *Attempt) { a.Change.Diff = diffOf("internal/odd/odd.go", "internal/odd/odd_test.go") }), other(2, red(oddLog, 1, 11))},
			"2 rerun, 1 state working, 1 launch repair"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			for _, act := range Decide(facts(tt.facts...)) {
				got = append(got, fmt.Sprintf("%d %s", act.AttemptID, short(act)))
			}
			if s := strings.Join(got, ", "); s != tt.want {
				t.Errorf("Decide = %q, want %q", s, tt.want)
			}
		})
	}
}

// Asking for work, and the end.
func TestDecideNext(t *testing.T) {
	ended := func(minutes float64) edit {
		return forRun(func(f *Facts) {
			f.Run.Attempts = []model.RunAttempt{{ID: 9, State: model.AttemptLanded, EndedAt: ptr(ago(minutes))}}
		})
	}
	last := func(r model.NoAttemptReason, minutes float64) edit {
		return forRun(func(f *Facts) { f.LastNext, f.LastNextAt = r, ago(minutes) })
	}
	spent := func(micros int64) edit { return forRun(func(f *Facts) { f.Run.SpentMicros = micros }) }
	busy := func(f *Facts, _ *Attempt) {
		b := attempt(2)
		running("build", 1)(f, &b)
		f.Attempts = append(f.Attempts, b)
	}
	for _, tt := range []struct {
		name  string
		facts []edit
		want  string
	}{
		{"the first task", []edit{last("", 0)}, "next"},
		{"nothing is ready", []edit{last("none-ready", 0.5)}, "end idle"},
		{"nothing was ready when something landed", []edit{last("none-ready", 0.5), ended(0.2)}, "next"},
		{"nothing was ready after it landed", []edit{last("none-ready", 0.5), ended(3)}, "end idle"},
		{"nothing is ready while an agent works", []edit{busy, last("none-ready", 0.9)}, ""},
		{"the same a minute later", []edit{busy, last("none-ready", 1)}, "next"},
		{"something merged since", []edit{busy, last("none-ready", 0.5), forRun(func(f *Facts) {
			f.Run.Attempts = []model.RunAttempt{{ID: 9, State: model.AttemptMerged, UpdatedAt: ago(0.1)}}
		})}, "next"},
		{"no agent is free", []edit{busy, last("", 0), forRun(func(f *Facts) { f.Run.Limits.MaxAgents = 1 })}, ""},
		{"the server says there is no room", []edit{last("capacity", 0.5)}, ""},
		{"not enough money", []edit{last("", 0), spent(48*usd + 1)}, "end budget"},
		{"just enough money", []edit{last("", 0), spent(48 * usd)}, "next"},
		{"not enough money while an agent works", []edit{busy, last("", 0), spent(46 * usd)}, ""},
		{"the server says there is no money", []edit{last("budget", 0.5)}, "end budget"},
		{"the time is up", []edit{last("", 0), expired(0)}, "end expired"},
		{"the time is up while an agent works", []edit{busy, last("", 0), expired(0)}, ""},
		{"the time is up and the run is paused", []edit{paused, expired(0)}, "end expired"},
		{"the server says the time is up", []edit{last("expired", 0)}, "end expired"},
		{"paused", []edit{paused, last("none-ready", 5)}, ""},
		{"stopped", []edit{stopped}, ""},
		{"closed by the server", []edit{expired(0), forRun(func(f *Facts) { f.Run.State, f.Run.EndReason = "ended", "expired" })}, ""},
		{"no model", []edit{last("", 0), down(ServiceModel)}, ""},
		{"no Worklode", []edit{last("", 0), down(ServiceWorklode)}, ""},
		{"no Worklode at the end", []edit{expired(0), down(ServiceWorklode)}, ""},
		{"no GitHub", []edit{last("", 0), down(ServiceGitHub)}, "next"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := facts(tt.facts...)
			f.Attempts = f.Attempts[:len(f.Attempts)-1] // without WL-1
			if got := shorts(Decide(f)); got != tt.want {
				t.Errorf("Decide = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRemember(t *testing.T) {
	f := facts(red(oddLog, 1, 5))
	sig := Signature(f.Attempts[0].PR.Checks[1])
	acts := Decide(f)
	if len(acts) != 1 || acts[0].Outage != sig {
		t.Fatalf("Decide = %+v", acts)
	}
	mem := Remember(f, acts)
	if o := mem[sig]; !o.Since.Equal(ago(5)) || !o.LastRetry.Equal(night) || !slices.Equal(o.Tasks, []string{"WL-1"}) {
		t.Fatalf("remembered %+v", mem)
	}

	// The next pass still sees the old run, and does not ask again.
	f.Outages, f.Now, f.LastNextAt = mem, night.Add(time.Minute), night.Add(10*time.Minute)
	if got := Decide(f); len(got) != 0 {
		t.Errorf("asked again: %s", shorts(got))
	}
	// The repeat fails. It is real now.
	f.Now = night.Add(10 * time.Minute)
	c := &f.Attempts[0].PR.Checks[1]
	c.Attempt, c.FinishedAt = 2, night.Add(9*time.Minute)
	if got := shorts(Decide(f)); got != "state working, launch repair" {
		t.Errorf("after the repeat: %s", got)
	}
	// Or it fails for another reason, which gets a repeat of its own.
	c.Log = netLog
	if got := shorts(Decide(f)); got != "" {
		t.Errorf("a new failure: %s", got)
	}
	// Or it passes, and the failure is forgotten.
	c.Conclusion, c.Log = "success", ""
	if got := Remember(f, nil); len(got) != 0 {
		t.Errorf("still remembers %+v", got)
	}
	// Nobody has seen it for an hour.
	f = facts(running("build", 1))
	f.Outages = map[string]Outage{sig: {Since: ago(100), LastRetry: ago(60)}}
	if got := Remember(f, nil); len(got) != 0 {
		t.Errorf("still remembers %+v", got)
	}
}
