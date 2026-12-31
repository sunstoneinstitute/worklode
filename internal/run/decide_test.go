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
		Now: night, RunAt: night,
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
		State: model.AttemptWorking, SpentMicros: usd, StartedAt: ago(200), UpdatedAt: ago(5), MergeOrder: &model.MergeOrder{}}}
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

// draft is one that GitHub does not merge yet.
var draft = set(func(a *Attempt) { a.PR.Draft = true })

// skipped are the checks that did not run on it.
func skipped(which ...int) edit {
	return set(func(a *Attempt) {
		for _, i := range which {
			a.PR.Checks[i].Conclusion = "skipped"
		}
	})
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

// broke is a launch that ended for lack of money, with what it had and spent.
func broke(reserved, spent int64) edit {
	return func(f *Facts, a *Attempt) {
		ran(model.AgentBuild, model.AgentBroke, 1)(f, a)
		g := &a.Agents[len(a.Agents)-1]
		g.ReservedMicros, g.SpentMicros = reserved, spent
	}
}

// preparing is a launch whose workspace is not ready yet.
func preparing(minutes float64) edit {
	return func(f *Facts, a *Attempt) {
		running(model.AgentBuild, minutes)(f, a)
		a.Sandbox.Agent.StartedAt = ago(minutes)
		a.Agents[len(a.Agents)-1].StartedAt = ago(minutes)
		a.Sandbox.Alive, a.Sandbox.ProgressAt, a.Sandbox.Preparing = false, time.Time{}, true
	}
}

// other is another attempt beside WL-1.
func other(id int64, edits ...edit) edit {
	return func(f *Facts, _ *Attempt) {
		b := attempt(id)
		for _, e := range edits {
			e(f, &b)
		}
		f.Attempts = append(f.Attempts, b)
	}
}

// asked remembers that WL-1's test check was repeated for a failure.
func asked(log string, since, last float64, tasks ...string) edit {
	return forRun(func(f *Facts) {
		f.Outages[Signature(Check{Name: "test", Conclusion: "failure", Log: log})] =
			Outage{Since: ago(since), LastRetry: ago(last), Tasks: append([]string{"WL-1"}, tasks...)}
	})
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
func queued(_ *Facts, a *Attempt) { a.State, a.PR.Queued = model.AttemptMerging, true }
func behind(_ *Facts, a *Attempt) { a.PR.Behind = true }

func reviewed(_ *Facts, a *Attempt)  { a.PR.ReviewOpen = true }
func elsewhere(_ *Facts, a *Attempt) { a.PR.OtherBase = "release/2" }

func kept(_ *Facts, a *Attempt) { a.Change.Kept = "branch worklode/saved/WL-1-x" }

// away is work on another machine, of which this one has no record.
func away(_ *Facts, a *Attempt) {
	a.Change.Kept = "the machine that ran it: this one has no record of its work"
}
func copied(_ *Facts, a *Attempt)   { a.SavedAt = "branch worklode/saved/WL-1-y" }
func onGitHub(_ *Facts, a *Attempt) { a.PRNumber, a.HeadSHA = 7, "aaa" }

func conflicting(_ *Facts, a *Attempt) { a.PR.Conflicting = true }

// rebased remembers that rebases of WL-1 were asked for, from the first to the
// last.
func rebased(since, last float64) edit {
	return forRun(func(f *Facts) {
		f.Outages["rebase of WL-1"] = Outage{Since: ago(since), LastRetry: ago(last), Tasks: []string{"WL-1"}}
	})
}

// unpushed is a change that has waited for hours and was moved since, and
// GitHub does not have it.
func unpushed(_ *Facts, a *Attempt) {
	a.Change.SHA, a.Change.Pushed, a.UpdatedAt = "bbb", false, ago(200)
	a.Agents[len(a.Agents)-1].EndedAt = ptr(ago(210))
}

// greenAt sets when the two checks of a pushed change passed, minutes ago.
func greenAt(lint, test float64) edit {
	return func(_ *Facts, a *Attempt) {
		a.PR.Checks[0].FinishedAt, a.PR.Checks[1].FinishedAt = ago(lint), ago(test)
	}
}
func busyRun(_ *Facts, a *Attempt) { a.PR.Checks[1].RunBusy = true }
func takenOut(_ *Facts, a *Attempt) {
	a.State, a.PR.Dequeued, a.PR.TakenOut = model.AttemptMerging, true, true
}
func notYet(_ *Facts, a *Attempt) {
	a.PR.Draft, a.PR.NotYet = true, "a person (ann) made #7 a draft"
}
func lost(_ *Facts, a *Attempt) {
	a.Change.Lost = "a file of 80 MiB; the rest is in /srv/runs/1.bundle"
}
func merged(_ *Facts, a *Attempt) {
	a.State, a.PR.Merged, a.PR.Open, a.Deploy = model.AttemptMerged, true, false, DeployPending
}

// begins is whether an action starts something, which no run may do after its
// end.
func begins(a Action) bool {
	return slices.Contains([]ActionKind{ActNext, ActLaunch, ActMerge, ActRebase, ActRerun, ActRedeploy}, a.Kind) || a.State == model.AttemptMerging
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
		{"the time is up", []edit{running("build", 1), expired(29)}, ""},
		{"the time is up and the server closed the run", []edit{running("build", 1), expired(29), forRun(func(f *Facts) { f.Run.State, f.Run.EndReason = model.RunEnded, model.RunEndExpired })}, ""},
		{"the time is up for 30 minutes", []edit{running("build", 1), expired(30)}, "kill killed"},
		{"a person took the task", []edit{running("build", 1), set(func(a *Attempt) { a.Taken = true })}, "kill killed"},
		{"a person merged it while an agent repaired it", []edit{pushed, running("repair", 1), merged}, "kill killed"},
		{"a person closed it while an agent repaired it", []edit{pushed, running("repair", 1), set(func(a *Attempt) { a.State, a.PR.Open = "working", false })}, "kill killed"},
		{"a person made it a draft again while an agent repaired it", []edit{pushed, running("repair", 1), notYet, set(func(a *Attempt) { a.State = "working" })}, "kill killed"},
		{"a person pushed while an agent repaired it", []edit{pushed, running("repair", 1), set(func(a *Attempt) { a.State, a.PR.HeadSHA = "working", "fff" })}, "kill killed"},
		{"the same, and GitHub is down", []edit{pushed, running("repair", 1), down(ServiceGitHub), set(func(a *Attempt) { a.State, a.PR.HeadSHA = "working", "fff" })}, ""},
		{"Worklode is down", []edit{running("build", 40), down(ServiceWorklode)}, ""},
		{"Worklode is down after a stop", []edit{running("build", 1), down(ServiceWorklode), stopped}, "kill killed"},
		{"no model before the end", []edit{running("build", 1), down(ServiceModel), modelGone}, "kill killed"},
		{"no model before the end, and its workspace is being made ready", []edit{preparing(70), down(ServiceModel), modelGone}, "settle killed"},
		{"no model before the end, and it has finished", []edit{running("build", 1), dead, says("done", ""), down(ServiceModel), modelGone}, "settle done"},
		{"its workspace is being made ready", []edit{preparing(70)}, ""},
		{"its workspace is being made ready, and GitHub is down", []edit{preparing(70), down(ServiceGitHub)}, ""},
		{"its workspace is being made ready, seen as alive", []edit{preparing(70), set(func(a *Attempt) { a.Sandbox.Alive = true })}, ""},
		{"its workspace is being made ready, and the run was stopped", []edit{preparing(70), stopped}, "settle killed"},
		{"its workspace is being made ready, and a person took the task", []edit{preparing(70), set(func(a *Attempt) { a.Taken = true })}, "settle killed"},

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
		{"GitHub came back after a crash and no restart is left", []edit{ran("build", "killed", 60), ran("resume", "crashed", 11), back(ServiceGitHub, 1), set(func(a *Attempt) { a.Restarts = 2 })}, "launch resume"},
		{"the server may refuse another launch after a crash", []edit{ran("build", "killed", 60), ran("resume", "killed", 40), ran("resume", "crashed", 1), set(func(a *Attempt) { a.Restarts = 2 })}, "launch resume"},
		{"its reservation ran out, and the task has money", []edit{ran("build", "budget", 1)}, "launch resume"},
		{"the task has no money", []edit{ran("build", "budget", 1), set(func(a *Attempt) { a.SpentMicros = 3_800_000 })}, "park task-budget"},
		{"the run paid all of a lost agent, and the task what it can have spent", []edit{ran("build", "crashed", 1), set(func(a *Attempt) { a.SpentMicros, a.UnspentMicros = 4*usd, 2*usd })}, "launch resume"},
		{"a lost agent can have spent all the task has", []edit{ran("build", "crashed", 1), set(func(a *Attempt) { a.SpentMicros, a.UnspentMicros = 4*usd, 900_000 })}, "park task-budget"},
		{"the task has just enough money", []edit{ran("build", "budget", 1), set(func(a *Attempt) { a.SpentMicros = 3 * usd })}, "launch resume"},
		{"its first call did not fit into what the task has left", []edit{broke(1_200_000, 0), set(func(a *Attempt) { a.SpentMicros = 2_800_000 })}, "park task-budget"},
		{"its second call did not fit either", []edit{broke(1_400_000, 150_000), set(func(a *Attempt) { a.SpentMicros = 2_750_000 })}, "park task-budget"},
		{"it worked, and then a call did not fit", []edit{broke(3*usd, 1_500_000), set(func(a *Attempt) { a.SpentMicros = 2_500_000 })}, "launch resume"},
		{"its first call did not fit into what the run had left", []edit{broke(1_200_000, 0), forRun(func(f *Facts) { f.Run.SpentMicros = 48_800_000 })}, "park budget"},
		{"the same, and other agents may leave money over", []edit{broke(1_200_000, 0), forRun(func(f *Facts) { f.Run.SpentMicros, f.Run.ReservedMicros = 44_800_000, 4*usd })}, ""},
		{"the same, and the run has more money now", []edit{broke(1_200_000, 0), forRun(func(f *Facts) { f.Run.SpentMicros = 45 * usd })}, "launch resume"},
		{"it ran out of money for the fourth time", []edit{broke(1_200_000, 1_100_000), broke(1_200_000, 1_100_000), broke(1_200_000, 1_100_000), broke(1_200_000, 1_100_000), forRun(func(f *Facts) { f.Run.Limits.TaskMicros = 20 * usd })}, "park budget"},
		{"the run has no money left after a meter failed", []edit{ran("build", "crashed", 1), forRun(func(f *Facts) { f.Run.SpentMicros, f.Run.OverspentMicros = 48*usd, 1*usd+1 })}, "park budget"},
		{"the run has no money", []edit{ran("build", "crashed", 1), forRun(func(f *Facts) { f.Run.SpentMicros = 49_800_000 })}, "park budget"},
		{"the run has no money until another agent ends", []edit{ran("build", "crashed", 1), forRun(func(f *Facts) { f.Run.SpentMicros, f.Run.ReservedMicros = 46*usd, 4*usd })}, ""},
		{"it is blocked, and the runner restarted", []edit{ran("build", "blocked", 1)}, "park blocked"},
		{"no model after a crash", []edit{ran("build", "crashed", 1), down(ServiceModel)}, ""},
		{"no model before the end, and it needs an agent", []edit{ran("build", "killed", 0.1), down(ServiceModel), modelGone}, "park stopped"},
		{"no model before the end, and it needs a repair", []edit{red(ownLog, 1, 1), down(ServiceModel), modelGone}, "park stopped"},
		{"no model before the end, and it needs none", []edit{pushed, down(ServiceModel), modelGone}, "state merging, merge"},
		{"no GitHub after a crash", []edit{ran("build", "crashed", 1), down(ServiceGitHub)}, ""},
		{"no GitHub and no agent yet", []edit{down(ServiceGitHub)}, ""},
		{"no GitHub after a crash with a pull request", []edit{pushed, ran("repair", "crashed", 1), down(ServiceGitHub)}, ""},
		{"no Worklode after a crash", []edit{ran("build", "crashed", 1), down(ServiceWorklode)}, ""},
		{"stopped after a crash", []edit{ran("build", "crashed", 1), stopped}, "park stopped"},
		{"stopped after a crash, and GitHub is down", []edit{ran("build", "crashed", 1), stopped, down(ServiceGitHub)}, "park stopped"},
		{"no time left after a crash", []edit{ran("build", "crashed", 1), expired(1)}, "park stopped"},
		{"a person took it after a crash", []edit{ran("build", "crashed", 1), set(func(a *Attempt) { a.Taken = true })}, "park taken"},
		{resumeCheck, []edit{red(ownLog, 1, 30), ran("repair", "crashed", 1), set(func(a *Attempt) { a.State = "working" })}, "launch resume"},
		{"it changed nothing", []edit{ran("build", "done", 1)}, "park no-change"},
		{"it finished, and its work is kept elsewhere", []edit{ran("build", "done", 1), kept}, "park unsaved"},
		{"the server knows of saved work", []edit{ran("build", "done", 1), set(func(a *Attempt) { a.SavedAt = "branch worklode/saved/WL-1-x" })}, "park unsaved"},
		{"the server knows of a commit", []edit{ran("build", "done", 1), set(func(a *Attempt) { a.HeadSHA = "aaa" })}, "park unsaved"},
		{"it has a pull request, and nothing is known here", []edit{ran("build", "done", 1), set(func(a *Attempt) { a.PRNumber = 7 })}, "park unsaved"},
		{"some is kept elsewhere, and there is a change", []edit{pushed, kept}, "state merging, merge"},
		{"some is kept elsewhere, and some is lost", []edit{pushed, kept, lost}, "park unsaved"},
		{"it crashed, and its work is kept elsewhere", []edit{ran("build", "crashed", 1), kept}, "launch resume"},
		{"it finished", []edit{ran("build", "done", 1), set(func(a *Attempt) { a.Change.SHA = "aaa" })}, "publish"},
		{"it finished, and the run was stopped", []edit{ran("build", "done", 1), set(func(a *Attempt) { a.Change.SHA = "aaa" }), stopped}, "park stopped"},
		{"it finished and needs a review, and the run was stopped", []edit{ran("build", "done", 1), review, set(func(a *Attempt) { a.Change.SHA = "aaa" }), stopped}, "park review"},
		{"the same, an hour after the time was up", []edit{ran("build", "done", 1), review, set(func(a *Attempt) { a.Change.SHA = "aaa" }), expired(60)}, "park review"},
		{"the same, and GitHub is down", []edit{ran("build", "done", 1), review, set(func(a *Attempt) { a.Change.SHA = "aaa" }), stopped, down(ServiceGitHub)}, "park review"},
		{"the same, and not all of its work is there", []edit{ran("build", "done", 1), review, lost, set(func(a *Attempt) { a.Change.SHA = "aaa" }), stopped}, "park unsaved"},
		{"its agent died over a change that needs a review, and the run was stopped", []edit{ran("build", "crashed", 1), review, set(func(a *Attempt) { a.Change.SHA = "aaa" }), stopped}, "park stopped"},
		{"it finished a repair", []edit{pushed, set(func(a *Attempt) { a.Change.SHA, a.Change.Pushed = "bbb", false })}, "publish"},
		{"it cannot be published", []edit{ran("build", "done", 91), set(func(a *Attempt) { a.Change.SHA, a.UpdatedAt = "aaa", ago(91) })}, "park outage"},
		{"it finished, and part of its work is lost", []edit{ran("build", "done", 1), lost, set(func(a *Attempt) { a.Change.SHA = "aaa" })}, "park unsaved"},
		{"it finished, and all of its work is lost", []edit{ran("build", "done", 1), lost}, "park unsaved"},
		{"its agent died, and part of its work is lost", []edit{ran("build", "crashed", 1), lost, set(func(a *Attempt) { a.Change.SHA = "aaa" })}, "park unsaved"},
		{"it is green, and part of the repair is lost", []edit{pushed, lost}, "park unsaved"},
		{"it is queued, and part of its work is lost", []edit{pushed, queued, lost}, "unqueue"},
		{"a person merged it, and part of its work is lost", []edit{pushed, lost, merged, set(func(a *Attempt) { a.State = "waiting" })}, "state merged"},
		{"an old closed pull request on the branch is not its own", []edit{ran("build", "done", 1), set(func(a *Attempt) {
			a.Change.SHA = "aaa"
			a.PR = &PullRequest{Number: 3, HeadSHA: "old", UpdatedAt: ago(9999)}
		})}, "publish"},

		// The pull request, before its checks.
		{"a person merged it", []edit{pushed, set(func(a *Attempt) { a.PR.Merged, a.PR.Open = true, false })}, "state merged"},
		{"it merged after a stop", []edit{pushed, stopped, set(func(a *Attempt) { a.PR.Merged, a.PR.Open = true, false })}, "state merged"},
		{"a person closed it", []edit{pushed, set(func(a *Attempt) { a.PR.Open = false })}, "park closed"},
		{"a person pushed to it", []edit{pushed, set(func(a *Attempt) { a.PR.HeadSHA = "fff" })}, "park taken"},
		{"a person sent it to another branch", []edit{pushed, elsewhere}, "park taken"},
		{"the same, before its checks are done", []edit{pushed, elsewhere, set(func(a *Attempt) { a.PR.ChecksDone = false })}, "park taken"},
		{"the same, and it is queued", []edit{pushed, queued, elsewhere}, "unqueue"},
		{"the same, and an agent repairs it", []edit{pushed, running("repair", 1), elsewhere, set(func(a *Attempt) { a.State = "working" })}, "kill killed"},
		{"it merged into another branch", []edit{pushed, elsewhere, set(func(a *Attempt) { a.PR.Merged, a.PR.Open = true, false })}, "park taken"},
		{"GitHub shows the old head after a push", []edit{pushed, set(func(a *Attempt) { a.HeadSHA, a.Change.SHA, a.UpdatedAt = "bbb", "bbb", ago(1) })}, ""},
		{"the runner died between a push and its record", []edit{pushed, set(func(a *Attempt) { a.HeadSHA = "old" })}, "state merging, merge"},
		{"the lease is gone and it is queued", []edit{pushed, queued, set(func(a *Attempt) { a.Taken = true })}, "unqueue"},
		{"GitHub cannot find it", []edit{pushed, set(func(a *Attempt) { a.PR = nil })}, ""},
		{"GitHub is down", []edit{pushed, down(ServiceGitHub)}, ""},
		{"GitHub is down and it looks closed", []edit{pushed, down(ServiceGitHub), set(func(a *Attempt) { a.PR.Open = false })}, ""},
		{"GitHub is down when the run stops", []edit{pushed, down(ServiceGitHub), stopped}, "park stopped"},
		{"GitHub is down when the time is up", []edit{pushed, down(ServiceGitHub), expired(59)}, ""},
		{"GitHub is down an hour after the time was up", []edit{pushed, down(ServiceGitHub), expired(60)}, "park stopped"},
		{"it is queued and GitHub is down an hour after the time was up", []edit{pushed, queued, down(ServiceGitHub), expired(60)}, "park stopped"},
		{"it is not published and GitHub is down an hour after the time was up", []edit{ran("build", "done", 5), set(func(a *Attempt) { a.Change.SHA = "aaa" }), down(ServiceGitHub), expired(60)}, "park stopped"},
		{"it merged and GitHub is down an hour after the time was up", []edit{pushed, merged, down(ServiceGitHub), expired(60)}, ""},
		{"a person took it, and GitHub is down after a stop", []edit{pushed, down(ServiceGitHub), stopped, set(func(a *Attempt) { a.Taken = true })}, "park taken"},
		{"a person took it out of the queue", []edit{pushed, takenOut}, "park taken"},
		{"a person made it a draft again", []edit{pushed, notYet}, "park taken"},
		{"a person made it a draft again and it conflicts", []edit{pushed, notYet, set(func(a *Attempt) { a.PR.Conflicting = true })}, "park taken"},
		{"a person made it a draft again in the queue", []edit{pushed, queued, notYet}, "unqueue"},
		{"a person took it out of the queue before the time was up", []edit{pushed, takenOut, expired(5)}, "park taken"},
		{"a person took it out of the queue and put it back", []edit{pushed, takenOut, queued}, ""},
		{"it is queued", []edit{pushed, queued}, ""},
		{"it is queued, and a review is open", []edit{pushed, queued, reviewed}, "unqueue, state waiting"},
		{"it is out of the queue, and a review is open", []edit{pushed, reviewed}, "park review"},
		{"it was asked to merge a moment ago, and a review is open", []edit{pushed, reviewed, set(func(a *Attempt) { a.State, a.UpdatedAt = "merging", ago(0.5) })}, "unqueue, state waiting"},
		{"it was thrown out of the queue, and a review is open", []edit{thrownOut(0.5, queueCheck(oddLog, 5)), reviewed}, "park review"},
		{"it is queued by somebody, and a review is open", []edit{pushed, queued, reviewed, set(func(a *Attempt) { a.State = "waiting" })}, "unqueue"},
		{"it is queued by somebody while an agent repairs it, and a review is open", []edit{pushed, running("repair", 1), queued, reviewed, set(func(a *Attempt) { a.State = "working" })}, "unqueue"},
		{"it is queued by somebody", []edit{pushed, queued, set(func(a *Attempt) { a.State = "waiting" })}, "state merging"},
		{"it is queued for 90 minutes", []edit{pushed, queued, set(func(a *Attempt) { a.UpdatedAt = ago(90) })}, "unqueue, park outage"},
		{"it is queued when the run stops", []edit{pushed, queued, stopped}, "unqueue, state waiting"},
		{"it left the queue when the run stopped", []edit{pushed, stopped}, "park stopped"},
		{"it may still get into the queue when the run stops", []edit{pushed, stopped, set(func(a *Attempt) { a.State = "merging" })}, "unqueue, state waiting"},
		{"it is queued when the run stops and Worklode is down", []edit{pushed, queued, stopped, down(ServiceWorklode)}, "unqueue"},
		{"it is queued when the time is up", []edit{pushed, queued, expired(59)}, ""},
		{"it is queued an hour after the time was up", []edit{pushed, queued, expired(60)}, "unqueue, state waiting"},
		{"the queue does not let it go for ten minutes", []edit{pushed, queued, expired(70)}, "park stopped"},
		{"a person took it, and the queue does not let it go for ten minutes", []edit{pushed, queued, expired(70), set(func(a *Attempt) { a.Taken = true })}, "park taken"},
		{"it is queued by somebody when the time is up", []edit{pushed, queued, expired(1), set(func(a *Attempt) { a.State = "waiting" })}, ""},
		{"it is queued, the time is up, and a person stops the run", []edit{pushed, queued, expired(20), stopped}, "unqueue, state waiting"},
		{"it is queued, the time is up, and the server closed the run", []edit{pushed, queued, expired(20), closed}, ""},
		{"it landed after the time was up", []edit{pushed, queued, expired(20), merged, set(func(a *Attempt) { a.State = "merging" })}, "state merged"},
		{"it is queued when a deploy fails", []edit{pushed, queued, failedDeploy}, "unqueue, state waiting"},
		{"GitHub sees a conflict", []edit{pushed, set(func(a *Attempt) { a.PR.Conflicting = true })}, "rebase"},
		{"a conflict in the queue's state", []edit{pushed, set(func(a *Attempt) { a.PR.Conflicting, a.State = true, "merging" })}, "rebase, state waiting"},
		{"a conflict a rebase cannot solve", []edit{pushed, set(func(a *Attempt) { a.Change.Conflict = true })}, "state working, launch rebase"},
		{"a conflict an agent could not solve", []edit{pushed, ran("rebase", "done", 1), set(func(a *Attempt) { a.Change.Conflict = true })}, "park conflict"},
		{"a new conflict after an agent solved one", []edit{pushed, ran("rebase", "done", 20), set(func(a *Attempt) { a.Change.Conflict = true })}, "state working, launch rebase"},
		{"a third conflict", []edit{pushed, ran("rebase", "done", 90), ran("rebase", "done", 60), ran("rebase", "done", 20), set(func(a *Attempt) { a.Change.Conflict = true })}, "park conflict"},
		{"GitHub sees a conflict after hours of waiting", []edit{pushed, conflicting, set(func(a *Attempt) { a.UpdatedAt = ago(200) })}, "rebase"},
		{"GitHub sees a conflict, and a rebase was just asked for", []edit{pushed, conflicting, rebased(1, 1)}, ""},
		{"GitHub still sees it after a rebase", []edit{pushed, conflicting, rebased(3, 3)}, "rebase"},
		{"90 minutes of rebases do not help", []edit{pushed, conflicting, rebased(90, 3), set(func(a *Attempt) { a.UpdatedAt, a.Agents[0].EndedAt = ago(3), ptr(ago(100)) })}, "park conflict"},
		{"the same, 10 of them without GitHub", []edit{pushed, conflicting, rebased(90, 3), back(ServiceGitHub, 80), set(func(a *Attempt) { a.Agents[0].EndedAt = ptr(ago(100)) })}, "rebase"},
		{"rebases helped, and much later there is another conflict", []edit{pushed, conflicting, rebased(95, 50)}, "rebase"},
		{"an agent resolved one since", []edit{pushed, ran("rebase", "done", 20), conflicting, rebased(95, 3)}, "rebase"},
		{"a rebase after hours of waiting is not pushed yet", []edit{pushed, unpushed, rebased(2, 2)}, "publish"},
		{"a rebase for a failure after hours of waiting is not pushed yet", []edit{pushed, unpushed, asked(oddLog, 2, 2)}, "publish"},
		{"nothing can be pushed for 90 minutes", []edit{pushed, unpushed}, "park outage"},
		{"a person queues it after hours of waiting", []edit{pushed, queued, set(func(a *Attempt) { a.State, a.UpdatedAt = "waiting", ago(200) })}, "state merging"},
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
		{"a required one never begins on the draft", []edit{pushed, draft, set(func(a *Attempt) {
			a.PR.ChecksDone, a.PR.Checks, a.UpdatedAt = false, []Check{{Name: "test"}}, ago(29)
		})}, ""},
		{"the same, for 30 minutes", []edit{pushed, draft, set(func(a *Attempt) {
			a.PR.ChecksDone, a.PR.Checks, a.UpdatedAt = false, []Check{{Name: "test"}}, ago(30)
		})}, "park review"},
		{"a required one waits for a machine", []edit{pushed, draft, set(func(a *Attempt) {
			a.PR.ChecksDone, a.PR.Checks, a.UpdatedAt = false, []Check{{Name: "test", RunID: 70, Attempt: 1}}, ago(30)
		})}, ""},
		{"the draft skips them all", []edit{pushed, draft, skipped(0, 1), set(func(a *Attempt) { a.UpdatedAt = ago(9) })}, ""},
		{"the draft has skipped them all for 10 minutes", []edit{pushed, draft, skipped(0, 1), set(func(a *Attempt) { a.UpdatedAt = ago(10) })}, "park review"},
		{"a draft skips one", []edit{pushed, draft, skipped(1)}, "ready"},
		{"it was made ready just now, and had skipped one", []edit{pushed, skipped(1), set(func(a *Attempt) { a.PR.UpdatedAt = ago(0.5) })}, ""},
		{"it was made ready a minute ago, and had skipped one", []edit{pushed, skipped(1), set(func(a *Attempt) { a.PR.UpdatedAt = ago(1) })}, "state merging, merge"},
		{"a green draft", []edit{pushed, draft}, "ready"},
		{"a green draft that needs a review", []edit{pushed, draft, review}, "park review"},
		{"a green draft, and the run may not merge", []edit{pushed, draft, forRun(func(f *Facts) { f.Run.Limits.MayMerge = false })}, "park merge-off"},
		{"a green draft, and a deploy failed", []edit{pushed, draft, failedDeploy}, ""},
		{"a green draft that is behind", []edit{pushed, draft, behind}, "rebase"},
		{"a green draft, the time is up", []edit{pushed, draft, expired(0)}, "park stopped"},
		{"somebody made it a draft when it was about to merge", []edit{pushed, draft, set(func(a *Attempt) { a.State, a.UpdatedAt = "merging", ago(0.5) })}, "ready"},
		{"a draft in the queue", []edit{pushed, draft, queued, set(func(a *Attempt) { a.State, a.UpdatedAt = "merging", ago(1) })}, ""},
		{"green", []edit{pushed}, "state merging, merge"},
		{"green, a second before the time is up", []edit{pushed, expired(-1.0 / 60)}, "state merging, merge"},
		{"green, the time is up", []edit{pushed, expired(0)}, "park stopped"},
		{"green, the server closed the run", []edit{pushed, expired(1), closed}, "park stopped"},
		{"green, the time is up, a deploy failed", []edit{pushed, expired(0), failedDeploy}, "park stopped"},
		{"green, the time is up, needs a review", []edit{pushed, expired(0), set(func(a *Attempt) { a.Change.Review = "x" })}, "park review"},
		{"green, the time is up, the run may not merge", []edit{pushed, expired(0), forRun(func(f *Facts) { f.Run.Limits.MayMerge = false })}, "park merge-off"},
		{"its checks run when the time is up", []edit{pushed, expired(59), set(func(a *Attempt) { a.PR.ChecksDone = false })}, ""},
		{"its checks run an hour after the time was up", []edit{pushed, expired(60), set(func(a *Attempt) { a.PR.ChecksDone = false })}, "park stopped"},
		{"its checks run, it needs a review, and the run was stopped", []edit{pushed, review, stopped, set(func(a *Attempt) { a.PR.ChecksDone = false })}, "park review"},
		{"a check failed and others run, it needs a review, and the run was stopped", []edit{pushed, review, red(oddLog, 1, 1), stopped, set(func(a *Attempt) { a.PR.ChecksDone = false })}, "park stopped"},
		{"it conflicts with main and needs a review, and the run was stopped", []edit{pushed, review, stopped, set(func(a *Attempt) { a.PR.Conflicting = true })}, "park stopped"},
		{"finished after the time was up", []edit{ran("build", "done", 1), expired(20), set(func(a *Attempt) { a.Change.SHA = "aaa" })}, "publish"},
		{"asked to merge just before the time was up", []edit{pushed, expired(0.3), set(func(a *Attempt) { a.State, a.UpdatedAt = "merging", ago(0.5) })}, ""},
		{"the same, and it did not get into the queue", []edit{pushed, expired(0.8), set(func(a *Attempt) { a.State, a.UpdatedAt = "merging", ago(1) })}, "unqueue, state waiting"},
		{"green, needs a review", []edit{pushed, set(func(a *Attempt) { a.Change.Review = "It changes a database migration." })}, "park review"},
		{"green, needs a review, and the run may not merge", []edit{pushed, set(func(a *Attempt) { a.Change.Review = "x" }), forRun(func(f *Facts) { f.Run.Limits.MayMerge = false })}, "park review"},
		{"green, needs a review, and the run was stopped", []edit{pushed, stopped, set(func(a *Attempt) { a.Change.Review = "x" })}, "park review"},
		{"not green yet, needs a review", []edit{pushed, set(func(a *Attempt) { a.Change.Review, a.PR.ChecksDone = "x", false })}, ""},
		{"green, a review is open", []edit{pushed, set(func(a *Attempt) { a.PR.ReviewOpen = true })}, "park review"},
		{"green, the run may not merge", []edit{pushed, forRun(func(f *Facts) { f.Run.Limits.MayMerge = false })}, "park merge-off"},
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
		{"red elsewhere", []edit{red(oddLog, 1, 1)}, "rerun"},
		{"red elsewhere, and its run goes on", []edit{red(oddLog, 1, 45), busyRun}, ""},
		{"red elsewhere, and its run has gone on for hours", []edit{red(oddLog, 1, 200), busyRun, set(func(a *Attempt) { a.UpdatedAt = ago(210) })}, ""},
		{"red elsewhere, and its run went on for hours", []edit{red(oddLog, 1, 200), set(func(a *Attempt) { a.UpdatedAt = ago(210) })}, "rerun"},
		{"red elsewhere, asked for after its run went on for hours", []edit{red(oddLog, 1, 200), asked(oddLog, 3, 3)}, "rerun"},
		{"red there, and its run goes on", []edit{red(ownLog, 1, 1), busyRun}, "state working, launch repair"},
		{"red there, the agent changed nothing for it, and its run goes on", []edit{red(ownLog, 1, 30), ran("repair", "done", 10), busyRun}, ""},
		{"no network, and its run goes on", []edit{red(netLog, 1, 100), busyRun}, ""},
		{"no network, and its run went on for hours", []edit{red(netLog, 1, 100)}, "rerun"},
		{"no network again after its run went on for hours", []edit{red(netLog, 2, 5), asked(netLog, 10, 10)}, "rerun"},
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
		{"thrown out five times", []edit{thrownOut(2, queueCheck(oddLog, 1.5)), set(func(a *Attempt) { a.PR.Dequeues = 5 })}, "park checks"},
		{"thrown out five times for the network", []edit{thrownOut(2, queueCheck(netLog, 1.5)), set(func(a *Attempt) { a.PR.Dequeues = 5 })}, ""},
		{"thrown out five times for the network, 15 minutes ago", []edit{thrownOut(16, queueCheck(netLog, 15)), greenAt(30, 30), set(func(a *Attempt) { a.PR.Dequeues = 5 })}, "state waiting, state merging, merge"},
		{"thrown out for the network for 90 minutes", []edit{thrownOut(16, queueCheck(netLog, 15)), greenAt(30, 30), asked(netLog, 90, 30), set(func(a *Attempt) { a.PR.Dequeues = 5 })}, "park outage"},

		// On main.
		{"the deploy runs", []edit{pushed, merged}, ""},
		{"the deploy is confirmed", []edit{pushed, merged, set(func(a *Attempt) { a.Deploy = DeployConfirmed })}, "state landed"},
		{"the deploy is confirmed after a stop", []edit{pushed, merged, stopped, set(func(a *Attempt) { a.Deploy = DeployConfirmed })}, "state landed"},
		{"the deploy failed", []edit{pushed, merged, set(func(a *Attempt) { a.Deploy = DeployFailed })}, "park deploy"},
		{"the deploy takes 30 minutes", []edit{pushed, merged, set(func(a *Attempt) { a.UpdatedAt = ago(30) })}, "park deploy"},
		{"the deploy takes 30 minutes, 10 of them without GitHub", []edit{pushed, merged, back(ServiceGitHub, 20), set(func(a *Attempt) { a.UpdatedAt = ago(30) })}, ""},
		{"the deploy takes 30 minutes and GitHub is down", []edit{pushed, merged, down(ServiceGitHub), set(func(a *Attempt) { a.UpdatedAt = ago(30) })}, ""},

		{"the deploy takes 30 minutes, GitHub is down and the run was stopped", []edit{pushed, merged, stopped, down(ServiceGitHub), set(func(a *Attempt) { a.UpdatedAt = ago(30) })}, "park deploy"},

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
				if act.Kind == ActPark && (act.Note == "" || len(lead(act.Note)) >= noteLead) {
					t.Errorf("a person is not told in short why it was parked: %q", act.Note)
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
// TestDecideObjections puts everything that speaks against a merge beside
// every state of an attempt. Nothing may go on to a merge, and what is in the
// merge queue has to leave it at once, whatever else goes on: the queue does
// not wait for the runner.
func TestDecideObjections(t *testing.T) {
	working := func(edits ...edit) []edit {
		return append(append([]edit{pushed, running("repair", 1)}, edits...), set(func(a *Attempt) { a.State = model.AttemptWorking }))
	}
	state := func(s model.AttemptState, minutes float64) edit {
		return set(func(a *Attempt) { a.State, a.UpdatedAt = s, ago(minutes) })
	}
	noChecks := set(func(a *Attempt) { a.PR.Checks, a.PR.ChecksDone = nil, false })
	states := []struct {
		name  string
		facts []edit
	}{
		{"an agent works", working()},
		{"an agent works, and the model is down", working(down(ServiceModel))},
		{"an agent works, and the time is up", working(expired(5))},
		{"its workspace is being made ready", working(set(func(a *Attempt) { a.Sandbox.Preparing, a.Sandbox.Alive = true, false }))},
		{"its agent is starting", working(dead, set(func(a *Attempt) { a.Sandbox.ProgressAt, a.Sandbox.Agent.StartedAt = time.Time{}, ago(1) }))},
		{"its agent hangs", working(set(func(a *Attempt) { a.Sandbox.ProgressAt = ago(30) }))},
		{"its agent died", working(dead)},
		{"its agent is done", working(says("done", ""))},
		{"its agent is blocked", working(says("blocked", "no access"))},
		{"a sandbox nobody pays for", []edit{pushed, set(func(a *Attempt) { a.Sandbox.Alive = true })}},
		{"its work is not saved", []edit{pushed, set(func(a *Attempt) { a.Change.Unsaved = true })}},
		{"its repair crashed", []edit{pushed, ran("repair", "crashed", 1)}},
		{"its repair was lost a moment ago", []edit{pushed, ran("repair", "killed", 0.5)}},
		{"its repair is not pushed", []edit{pushed, unpushed}},
		{"GitHub shows the old head", []edit{pushed, set(func(a *Attempt) { a.HeadSHA, a.Change.SHA, a.UpdatedAt = "bbb", "bbb", ago(1) })}},
		{"no check began", []edit{pushed, noChecks}},
		{"its checks run", []edit{pushed, set(func(a *Attempt) { a.PR.Checks[1].Conclusion, a.PR.ChecksDone = "", false })}},
		{"a check failed", []edit{pushed, red(ownLog, 1, 5)}},
		{"a check failed for the network", []edit{pushed, red(netLog, 1, 5)}},
		{"it conflicts with main", []edit{pushed, conflicting}},
		{"a rebase was asked for", []edit{pushed, conflicting, rebased(1, 1)}},
		{"it is green", []edit{pushed}},
		{"it is green and behind", []edit{pushed, behind}},
		{"it is green, and a deploy failed", []edit{pushed, failedDeploy}},
		{"it is green, and the time is up", []edit{pushed, expired(5)}},
		{"it is green, and the run was stopped", []edit{pushed, stopped}},
		{"it was asked to merge a moment ago", []edit{pushed, state("merging", 0.5)}},
		{"it was asked to merge, and nothing happened", []edit{pushed, state("merging", 5)}},
		{"the queue threw it out", []edit{thrownOut(5, queueCheck(oddLog, 5))}},
		{"Worklode is down", []edit{pushed, down(ServiceWorklode)}},
		{"Worklode is down for an hour", []edit{pushed, down(ServiceWorklode), forRun(func(f *Facts) { f.RunAt = ago(60) })}},
		{"Worklode is down while an agent works", working(down(ServiceWorklode))},
	}
	pr := func(fn func(pr *PullRequest)) edit { return set(func(a *Attempt) { fn(a.PR) }) }
	objections := []struct {
		name string
		edit edit
	}{
		{"somebody asks for changes", pr(func(pr *PullRequest) { pr.ReviewOpen = true })},
		{"somebody took the task", set(func(a *Attempt) { a.Taken = true })},
		{"somebody pushed", pr(func(pr *PullRequest) { pr.HeadSHA, pr.UpdatedAt = "fff", ago(0) })},
		{"another task is deployed first", set(waits("WL-9"))},
		{"the status says so", set(status("pending"))},
		{"it goes to another branch", pr(func(pr *PullRequest) { pr.OtherBase = "release" })},
		{"part of its work is lost", lost},
	}
	for _, s := range states {
		for _, o := range objections {
			for _, inQueue := range []bool{false, true} {
				edits := append(slices.Clone(s.facts), o.edit)
				if inQueue {
					edits = append(edits, pr(func(pr *PullRequest) { pr.Queued, pr.Dequeued = true, false }))
				}
				t.Run(fmt.Sprintf("%s, %s, queued %v", s.name, o.name, inQueue), func(t *testing.T) {
					acts := Decide(facts(edits...))
					if slices.ContainsFunc(acts, func(a Action) bool { return a.Kind == ActMerge || a.State == model.AttemptMerging }) {
						t.Errorf("it goes on to the merge: %s", shorts(acts))
					}
					// The runner takes what it parks out of the queue first.
					if inQueue && !slices.ContainsFunc(acts, func(a Action) bool { return a.Kind == ActPark }) &&
						(len(acts) == 0 || acts[0].Kind != ActUnqueue) {
						t.Errorf("it stays in the merge queue: %q", shorts(acts))
					}
				})
			}
		}
		// A person closes it, and GitHub takes it out of the queue by itself.
		if acts := Decide(facts(append(slices.Clone(s.facts), pr(func(pr *PullRequest) { pr.Open = false }))...)); slices.ContainsFunc(acts, func(a Action) bool {
			return a.Kind == ActMerge || a.Kind == ActLaunch || a.Kind == ActPublish || a.Kind == ActRebase
		}) {
			t.Errorf("%s, and somebody closed it: it goes on with %s", s.name, shorts(acts))
		}
	}
}

func TestDecideTogether(t *testing.T) {
	agents := func(n int) edit { return forRun(func(f *Facts) { f.Run.Limits.MaxAgents = n }) }
	ask := forRun(func(f *Facts) { f.LastNext = "" })
	shared := func(o Outage) edit {
		return forRun(func(f *Facts) { f.Outages[Signature(Check{Name: "test", Conclusion: "failure", Log: oddLog})] = o })
	}
	const hubLog = "Error: request to https://api.github.com/x failed: connect ETIMEDOUT 140.82.112.5:443\n"
	lostNet := func(since, last float64) edit { return asked(netLog, since, last) }
	// waits is a change whose checks have not started for some minutes.
	waits := func(minutes float64) edit {
		return func(f *Facts, a *Attempt) {
			pushed(f, a)
			a.PR.Checks, a.PR.ChecksDone, a.UpdatedAt = nil, false, ago(minutes)
		}
	}
	landed := func(minutes float64) edit {
		return forRun(func(f *Facts) {
			f.Run.Attempts = []model.RunAttempt{{ID: 9, State: model.AttemptLanded, MergeSHA: "m", EndedAt: ptr(ago(minutes)), UpdatedAt: ago(minutes)}}
		})
	}
	refusedMerge := func(minutes float64) edit {
		return func(f *Facts, a *Attempt) {
			pushed(f, a)
			a.State, a.UpdatedAt = model.AttemptMerging, ago(1)
			f.Outages["merge of "+a.Task] = Outage{Since: ago(minutes), LastRetry: ago(1), Tasks: []string{a.Task}}
		}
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
		{"a failed deploy holds the repository's merges", []edit{pushed, other(2, pushed, merged, set(func(a *Attempt) { a.Deploy = DeployFailed }))}, ""},
		{"another repository merges", []edit{pushed, other(2, pushed, merged, set(func(a *Attempt) { a.Deploy, a.Repo = DeployFailed, "acme/site" }))}, "1 state merging, 1 merge"},
		{"agents go on building", []edit{ran("build", "crashed", 1), other(2, pushed, merged, set(func(a *Attempt) { a.Deploy = DeployFailed }))}, "1 launch resume"},
		{"one of two retries a shared failure", []edit{red(oddLog, 1, 12), other(2, red(oddLog, 1, 11))}, "1 rerun"},
		{"not before ten minutes", []edit{red(oddLog, 1, 9), other(2, red(oddLog, 1, 11))}, ""},
		{"the other waits for the first", []edit{pushed, set(func(a *Attempt) { a.PR.ChecksDone, a.PR.Checks[1].Conclusion = false, "" }), other(2, red(oddLog, 1, 20)),
			shared(Outage{Since: ago(20), LastRetry: ago(12), Tasks: []string{"WL-1"}})}, ""},
		{"the check passes again for the first", []edit{pushed, other(2, red(oddLog, 1, 20)), shared(Outage{Since: ago(20), LastRetry: ago(12), Tasks: []string{"WL-1"}})},
			"1 state merging, 1 merge, 2 rerun"},
		{"both wait for as long as it takes", []edit{red(oddLog, 3, 1), other(2, red(oddLog, 1, 30)), shared(Outage{Since: ago(200), LastRetry: ago(9), Tasks: []string{"WL-1"}})}, ""},
		{"and one of them tries again", []edit{red(oddLog, 9, 10), other(2, red(oddLog, 1, 30)), shared(Outage{Since: ago(200), LastRetry: ago(15), Tasks: []string{"WL-1"}})}, "1 rerun"},
		{"both are parked when the time is up", []edit{expired(1), red(oddLog, 9, 10), other(2, red(oddLog, 1, 30)), shared(Outage{Since: ago(200), LastRetry: ago(15), Tasks: []string{"WL-1"}})},
			"1 park stopped, 2 park stopped"},
		{"it failed again before the other passed", []edit{red(oddLog, 9, 5), other(2, pushed), shared(Outage{Since: ago(200), LastRetry: ago(12), Tasks: []string{"WL-1", "WL-2"}})},
			"2 state merging, 2 merge, 1 rerun"},
		{"it failed again after the other passed", []edit{red(oddLog, 9, 1), other(2, pushed), shared(Outage{Since: ago(200), LastRetry: ago(12), Tasks: []string{"WL-1", "WL-2"}})},
			"2 state merging, 2 merge, 1 state working, 1 launch repair"},
		{"no network for one of two", []edit{red(netLog, 5, 1), other(2, pushed), lostNet(90, 15)}, "2 state merging, 2 merge, 1 state working, 1 launch repair"},
		{"no network for 200 minutes, and another cannot reach something else", []edit{red(netLog, 9, 1), other(2, red(hubLog, 1, 0.5)), lostNet(200, 15)}, ""},
		{"no network until the other passed", []edit{red(netLog, 9, 5), other(2, pushed), lostNet(200, 15)}, "2 state merging, 2 merge, 1 rerun"},
		{"the first that may be repeated tries for all", []edit{red(oddLog, 1, 40), busyRun, other(2, red(oddLog, 1, 11))}, "2 rerun"},
		{"checks do not start for anybody", []edit{waits(200), other(2, waits(100)), other(3, waits(5))}, ""},
		{"checks do not start for anybody, and the time is up", []edit{waits(200), expired(61), other(2, waits(100))}, "1 park stopped, 2 park stopped"},
		{"checks do not start for one of them", []edit{waits(90), other(2, waits(5)), other(3, pushed, greenAt(75, 50)), other(4, pushed, greenAt(25, 3))},
			"1 park outage, 3 state merging, 3 merge, 4 state merging, 4 merge"},
		{"checks do not start for one of them just after an outage", []edit{waits(200), other(2, waits(190)), other(3, pushed)}, "3 state merging, 3 merge"},
		{"checks do not start for one of them, and another landed 50 minutes ago", []edit{waits(200), landed(50)}, ""},
		{"checks do not start for one of them, and another landed an hour ago", []edit{waits(200), landed(60)}, "1 park outage"},
		{"nobody gets out of the queue", []edit{pushed, queued, set(func(a *Attempt) { a.UpdatedAt = ago(100); a.PR.Checks = nil }), other(2, pushed, queued, set(func(a *Attempt) { a.UpdatedAt = ago(95); a.PR.Checks = nil }))}, ""},
		{"GitHub takes nobody's merge", []edit{refusedMerge(100), other(2, refusedMerge(95))},
			"1 state waiting, 1 state merging, 1 merge, 2 state waiting, 2 state merging, 2 merge"},
		{"GitHub takes one's merge and not the other's for 30 minutes", []edit{refusedMerge(100), other(2, pushed), forRun(func(f *Facts) {
			f.Outages["merge of WL-3"] = Outage{Since: ago(90), LastRetry: ago(30), Tasks: []string{"WL-3"}}
		})}, "1 park review, 2 state merging, 2 merge"},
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
		{"the server says the time is up", []edit{last("expired", 0)}, "end expired"},
		{"stopped", []edit{stopped}, ""},
		{"closed by the server", []edit{expired(0), forRun(func(f *Facts) { f.Run.State, f.Run.EndReason = "ended", "expired" })}, ""},
		{"no model", []edit{last("", 0), down(ServiceModel)}, ""},
		{"no model before the end", []edit{last("", 0), down(ServiceModel), modelGone}, "end budget"},
		{"no model before the end, while a change is under way", []edit{busy, last("", 0), down(ServiceModel), modelGone}, "kill killed"},
		{"no Worklode", []edit{last("", 0), down(ServiceWorklode)}, ""},
		{"no Worklode at the end", []edit{expired(0), down(ServiceWorklode)}, ""},
		{"no GitHub", []edit{last("", 0), down(ServiceGitHub)}, ""},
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

// modelGone is a limit of a plan that resets after the run.
func modelGone(f *Facts, _ *Attempt) { f.ModelGone = "the plan's weekly limit is reached" }

func review(_ *Facts, a *Attempt) {
	a.Change.Review = "It changes the CI settings: .github/workflows/ci.yml. The agent says: is the timeout right?"
}

// lead is the part of a note that the report prints first.
func lead(note string) string {
	first, _, _ := strings.Cut(note, ". ")
	return strings.TrimSuffix(first, ".")
}

// What a person cannot find out from the reason is in the note.
func TestParkNotes(t *testing.T) {
	noisy := strings.Replace(ownLog, "want 4", "want "+strings.Repeat("a long word ", 30), 1)
	checks := func(cs ...Check) edit {
		return set(func(a *Attempt) { a.PR.Checks, a.PR.ChecksDone = cs, false })
	}
	good, runs, bad := Check{Name: "lint", Conclusion: "success"}, Check{Name: "test"}, Check{Name: "test", Attempt: 1, Conclusion: "failure", Log: ownLog}
	saved := []edit{ran("build", "done", 1), set(func(a *Attempt) { a.Change.SHA = "aaa" }), stopped}
	repaired := []edit{pushed, ran("repair", "done", 50), ran("repair", "done", 40)}
	for _, tt := range []struct {
		facts []edit
		want  string
	}{
		// A run that ended.
		{[]edit{pushed, stopped}, "its checks pass, and it only needs merging: the run ended before that"},
		{[]edit{pushed, expired(1), failedDeploy}, "it only needs merging: the run ended before that. The deploy to dev of WL-"},
		{[]edit{red(ownLog, 1, 1), stopped}, "its check test fails: TestTotals: orders_test.go:40: total = 3, want 4. The run ended before it was repaired."},
		{[]edit{red(oddLog, 1, 1), stopped}, "its check test fails: TestOdd: odd_test.go:4: odd. The run ended before it was repeated."},
		{[]edit{red(netLog, 1, 1), stopped}, "its check test fails: the network failed (proxy.golang.org). The run ended before it was repeated."},
		{[]edit{red(noisy, 1, 1), stopped}, "a long word a lo... The run ended before it was repaired."},
		{[]edit{thrownOut(2, queueCheck(ownLog, 1.5)), stopped, set(func(a *Attempt) { a.Change.Diff = diffOf("internal/orders/orders_test.go") })}, "its check test fails in the merge queue: TestTotals: "},
		{[]edit{pushed, stopped, checks(good, bad, runs)}, "its check test fails: TestTotals: orders_test.go:40: total = 3, want 4. The run ended before all its checks were done."},
		{[]edit{pushed, stopped, checks(good, runs)}, "the run ended before its checks were done: 1 passed so far, and none failed"},
		{[]edit{pushed, stopped, checks(good)}, "the run ended before its checks were done: 1 passed so far, and none failed"},
		{[]edit{pushed, stopped, checks(runs)}, "the run ended while its checks ran"},
		{[]edit{pushed, stopped, checks()}, "the run ended before its checks began"},
		{[]edit{pushed, stopped, set(func(a *Attempt) { a.PR.HeadSHA, a.HeadSHA, a.Change.SHA = "aab", "aab", "aaa" })}, "the run ended before its pull request showed its newest commit"},
		{[]edit{pushed, stopped, set(func(a *Attempt) { a.Change.SHA, a.Change.Pushed = "bbb", false })}, "the run ended before its newest work was pushed to its pull request"},
		{[]edit{pushed, stopped, set(func(a *Attempt) { a.PR = nil })}, "the run ended, and its pull request cannot be found on GitHub"},
		{saved, "the run ended before its pull request was opened"},
		{append(saved, down(ServiceGitHub)), "because GitHub could not be reached"},
		{append(saved, review), "It changes the CI settings: .github/workflows/ci.yml. The run ended before its pull request was opened. The agent says: is the timeout right?"},
		{[]edit{pushed, review, stopped, checks(good, runs)}, "It changes the CI settings: .github/workflows/ci.yml. The run ended before its checks were done: 1 passed so far, and none failed. The agent says: "},
		{[]edit{stopped}, "the run ended before an agent began on it"},
		{[]edit{ran("build", "crashed", 1), stopped}, "the run ended, and it still needs an agent: its agent died"},

		// A run that goes on.
		{append(slices.Clone(repaired), red(ownLog, 1, 1)), "its check test still fails after 2 repairs: TestTotals: orders_test.go:40: total = 3, want 4"},
		{[]edit{ran("build", "budget", 1), set(func(a *Attempt) { a.SpentMicros = 3_800_000 })}, "do not pay for another agent. It still needs one: its agent ran out of money"},
		{[]edit{ran("build", "budget", 1), forRun(func(f *Facts) { f.Run.SpentMicros = 50 * usd })}, "what the run has left does not pay for another agent. It still needs one: its agent ran out of money"},
		{[]edit{pushed, lost}, "so do not merge it as it is. "},
		{[]edit{pushed, lost}, "the rest is in /srv/runs/1.bundle"},
		{[]edit{pushed, queued, expired(70)}, "it may still merge"},
		{[]edit{pushed, down(ServiceGitHub), stopped}, "what became of its pull request is not known"},
		{[]edit{ran("build", "done", 1), kept}, "its work is not published. Look at branch worklode/saved/WL-1-x"},
		{[]edit{ran("repair", "done", 1), away, onGitHub}, "its work is not published. Look at the machine that ran it: this one has no record of its work. Pull request #7 may have only the work from before that agent"},
		{[]edit{ran("repair", "done", 1), away, copied, onGitHub}, "no record of its work. Pull request #7 and branch worklode/saved/WL-1-y may have only the work from before that agent"},
		{[]edit{ran("repair", "done", 1), kept, onGitHub}, "Look at branch worklode/saved/WL-1-x. Pull request #7 may have only the work from before that agent"},
		{[]edit{ran("repair", "done", 1), copied}, "it is not known where its work is. Branch worklode/saved/WL-1-y may have only the work from before that agent"},
		{[]edit{ran("repair", "done", 1), set(func(a *Attempt) { a.HeadSHA = "aaa" })}, "it is not known where its work is. Branch WL-1-x may have only the work from before that agent"},
		{[]edit{pushed, takenOut}, "somebody took pull request #7 out of the merge queue"},
		{[]edit{pushed, notYet}, "a person (ann) made #7 a draft"},
		{[]edit{pushed, set(func(a *Attempt) { a.PR.HeadSHA = "fff" })}, "somebody else pushed to WL-1-x"},
		{[]edit{pushed, set(func(a *Attempt) { a.PR.HeadSHA, a.Moved = "fff", true })}, "somebody else, or the machine that had it before this one, pushed to WL-1-x"},
		{[]edit{broke(1_200_000, 0), set(func(a *Attempt) { a.SpentMicros = 2_800_000 })}, "the $1.20 left"},
	} {
		got := Decide(facts(tt.facts...))
		if len(got) != 1 || got[0].Kind != ActPark || !strings.Contains(got[0].Note, tt.want) {
			t.Errorf("%+v, want a note with %q", got, tt.want)
		} else if first := lead(got[0].Note); len(first) >= noteLead {
			t.Errorf("the report cuts off %q", first)
		}
	}
}

// A mistake in the rules stays with the attempt it happens on.
func TestDecideKeepsAPanicToItsAttempt(t *testing.T) {
	broken := func(Attempt) []Action { panic("no such thing") }
	for _, tt := range []struct {
		name  string
		facts []edit
		want  string
	}{
		{"no agent", []edit{pushed}, "park outage"},
		{"an agent works", []edit{running("build", 1)}, ""},
		{"an agent works, and the run was stopped", []edit{running("build", 1), stopped}, "kill killed"},
	} {
		p := newPass(facts(tt.facts...))
		if got := shorts(p.guarded(p.open[0], broken)); got != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}

// A runner that is restarted every few minutes still gets to every repeat.
func TestRestartsPutNoRepeatOff(t *testing.T) {
	for name, tt := range map[string]struct {
		facts []edit
		want  string
	}{
		"no network a third time for 15 minutes": {[]edit{red(netLog, 3, 15)}, "rerun"},
		"others fail like it for 10 minutes":     {[]edit{red(oddLog, 9, 10), other(2, red(oddLog, 1, 30)), asked(oddLog, 200, 15)}, "rerun"},
		"thrown out for the network 15 minutes ago": {[]edit{thrownOut(16, queueCheck(netLog, 15)), greenAt(30, 30), set(func(a *Attempt) { a.PR.Dequeues = 5 })},
			"state waiting, state merging, merge"},
		"thrown out without a word 5 minutes ago": {[]edit{thrownOut(5)}, "state waiting, state merging, merge"},
	} {
		if got := shorts(Decide(facts(append(tt.facts, back(ServiceGitHub, 1), back(ServiceWorklode, 1))...))); got != tt.want {
			t.Errorf("%s: %q, want %q", name, got, tt.want)
		}
	}
}

// A repeat that never runs is given up 30 minutes after it was first asked
// for, however often it was asked for and however old the failure is.
func TestRepeatThatNeverRuns(t *testing.T) {
	f := facts(red(oddLog, 1, 200), busyRun)
	f.LastNextAt = night.Add(24 * time.Hour)
	at := func(minutes int) string {
		f.Now = night.Add(time.Duration(minutes) * time.Minute)
		acts := Decide(f)
		f.Outages = Remember(f, acts)
		return shorts(acts)
	}
	for m := range 100 {
		if got := at(m); got != "" {
			t.Fatalf("minute %d, and its run goes on: %s", m, got)
		}
	}
	f.Attempts[0].PR.Checks[1].RunBusy = false
	for m := 100; m < 130; m++ {
		if got, want := at(m), map[bool]string{true: "rerun"}[m%2 == 0]; got != want {
			t.Fatalf("minute %d: %q, want %q", m, got, want)
		}
	}
	if got := at(130); got != "park outage" {
		t.Errorf("after 30 minutes: %q", got)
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
	if o := mem[sig]; !o.Since.Equal(night) || !o.Asked.Equal(night) || !o.LastRetry.Equal(night) || !slices.Equal(o.Tasks, []string{"WL-1"}) {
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
	// A rebase says nothing about a failure that comes after it.
	if got, want := shorts(Decide(facts(red(oddLog, 2, 5), rebased(30, 30)))), shorts(Decide(facts(red(oddLog, 2, 5)))); got != want {
		t.Errorf("a failure after a rebase: %s, want %s", got, want)
	}
	// Nobody has seen it for an hour.
	f = facts(running("build", 1))
	f.Outages = map[string]Outage{sig: {Since: ago(100), LastRetry: ago(60)}}
	if got := Remember(f, nil); len(got) != 0 {
		t.Errorf("still remembers %+v", got)
	}
}

// Rebases asked for in a row count from the first, and one after a pause is the
// first of another row.
func TestRememberRebases(t *testing.T) {
	f := facts(pushed, conflicting)
	for i, tt := range []struct{ pause, since time.Duration }{{0, 0}, {5 * time.Minute, 5 * time.Minute}, {3 * time.Minute, 8 * time.Minute}, {40 * time.Minute, 0}} {
		f.Now = f.Now.Add(tt.pause)
		f.LastNextAt = f.Now
		acts := Decide(f)
		if got := shorts(acts); got != "rebase" {
			t.Fatalf("%d: Decide = %s", i, got)
		}
		f.Outages = Remember(f, acts)
		o := f.Outages["rebase of WL-1"]
		if got := f.Now.Sub(o.Since); got != tt.since || !o.LastRetry.Equal(f.Now) {
			t.Errorf("%d: the row began %v ago, want %v: %+v", i, got, tt.since, o)
		}
	}
}
