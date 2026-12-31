package runner_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/runnertest"
)

// night is a run in a pretend world. The world goes on when a runner does not.
type night struct {
	t      testing.TB
	dir    string
	calls  *runnertest.Calls
	clock  *runnertest.Clock
	server *runnertest.Server
	remote *runnertest.Remote
	hub    *runnertest.Hub
	meter  *runnertest.Meter
	boxes  *runnertest.Launcher
	repo   *runnertest.Repo
	cfg    runner.Config
	r      *runner.Runner

	mu  sync.Mutex // the jobs of a runner write at the same time
	log []string
}

func (n *night) lines() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.log)
}

func newNight(t testing.TB, limits model.RunLimits, script func(runner.Spec) runnertest.Script, tasks ...string) *night {
	t.Helper()
	calls, clock, remote := &runnertest.Calls{}, runnertest.NewClock(), runnertest.NewRemote()
	remote.Now = clock.Now
	n := &night{t: t, dir: t.TempDir(), calls: calls, clock: clock, remote: remote}
	var ready []runnertest.Task
	for _, ref := range tasks {
		ready = append(ready, runnertest.Task{Ref: ref, Title: "Title of " + ref, Repo: "o/r"})
	}
	n.server = runnertest.NewServer(calls, clock, limits, ready...)
	n.hub = runnertest.NewHub(calls, clock, remote)
	n.meter = runnertest.NewMeter(calls, clock)
	n.boxes = runnertest.NewLauncher(calls, clock, n.meter, script)
	n.repo = runnertest.NewRepo(calls, remote)
	n.cfg = runner.Config{
		RunID: 1, StateDir: n.dir, Repository: "o/r",
		Server: n.server, GitHub: n.hub, Repo: n.repo, Launcher: n.boxes, Meter: n.meter,
		Now: clock.Now, Sleep: clock.Sleep,
		Decide: run.Decide, Remember: run.Remember,
		Review: func(d run.Diff) string {
			for _, f := range d.Files {
				if strings.HasPrefix(f.Path, "secret/") {
					return "it changes " + f.Path
				}
			}
			return ""
		},
		PRText: func(a model.RunAttempt, r runner.Result) (string, string) {
			return r.Title + " (" + a.Task + ")", r.Body
		},
		Prompt: func(p model.AgentPurpose, _ model.RunAttempt, c *run.Check, want *run.Requests) (string, error) {
			if c != nil {
				return string(p) + ": " + c.Log, nil
			}
			if want != nil {
				for _, w := range want.Comments {
					p += model.AgentPurpose("; " + w.By + ": " + w.Text)
				}
			}
			return string(p), nil
		},
		Env: func(token, key string) map[string]string {
			return map[string]string{"LODE_TOKEN": token, "ANTHROPIC_AUTH_TOKEN": key}
		},
		Panicked: func(v any) { panic(v) },
		Log: func(line string) {
			n.mu.Lock()
			defer n.mu.Unlock()
			n.log = append(n.log, clock.Now().Format("15:04 ")+line)
		},
		Interval: time.Minute,
	}
	return n
}

// start brings up a runner on the night's directory.
func (n *night) start() *runner.Runner {
	n.t.Helper()
	if n.r != nil {
		n.r.Close()
	}
	n.meter.Restart()
	r, err := runner.New(n.cfg)
	if err != nil {
		n.t.Fatal(err)
	}
	r.OnWrite(func() { _ = n.calls.Do("state", func() error { return nil }) })
	n.r = r
	return r
}

// pass runs one pass and the pause after it. killed is whether the runner died.
func (n *night) pass() (done, killed bool, err error) {
	defer func() {
		if p := recover(); p != nil {
			if _, ok := p.(runnertest.Killed); !ok {
				panic(p)
			}
			killed = true
		}
	}()
	done, err = n.r.Pass(n.t.Context())
	return done, false, err
}

// play runs until the runner says it is done, bringing up a new one each time
// it is killed.
func (n *night) play() {
	n.t.Helper()
	n.start()
	if err := n.goOn(1000, func() bool { return false }); err != nil {
		n.t.Fatal(err)
	}
}

// goOn runs until stop says so, the runner is done or an error ends it.
func (n *night) goOn(passes int, stop func() bool) error {
	n.t.Helper()
	for range passes {
		done, killed, err := n.pass()
		if err != nil {
			return err
		}
		if killed {
			n.start()
			continue // a service manager brings it back at once
		}
		if done || stop() {
			return nil
		}
		_ = n.clock.Sleep(n.t.Context(), n.cfg.Interval)
	}
	n.t.Fatalf("not over after %d passes:\n%s", passes, n.story())
	return nil
}

// until runs passes until ok holds.
func (n *night) until(ok func() bool) {
	n.t.Helper()
	if n.r == nil {
		n.start()
	}
	if err := n.goOn(300, ok); err != nil {
		n.t.Fatal(err)
	}
	if !ok() {
		n.t.Fatalf("the runner left first:\n%s", n.story())
	}
}

func (n *night) story() string {
	return strings.Join(n.lines(), "\n") + "\n" + summary(n.server.Record())
}

func (n *night) attempt(task string) model.RunAttempt {
	n.t.Helper()
	for _, a := range n.server.Record().Attempts {
		if a.Task == task {
			return a
		}
	}
	return model.RunAttempt{}
}

// summary is what a run came to, without what may differ after a kill.
func summary(r model.Run) string {
	var b strings.Builder
	fmt.Fprintf(&b, "run %s %s, spent %d, held %d\n", r.State, r.EndReason, r.SpentMicros, r.ReservedMicros)
	for _, a := range r.Attempts {
		fmt.Fprintf(&b, "%s: %s %s, pull request %t head %t merge %t saved %t, %d restarts, %d repairs, %d reruns, %d:",
			a.Task, a.State, a.ParkReason, a.PRNumber != 0, a.HeadSHA != "", a.MergeSHA != "", a.SavedAt != "", a.Restarts, a.Repairs, a.Reruns, a.SpentMicros)
		for _, g := range a.Agents {
			fmt.Fprintf(&b, " %s %s %d", g.Purpose, g.Outcome, g.SpentMicros)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// outcome is everything outside the runner that must come out the same however
// often the runner died, one thing a line. When two tasks run beside each
// other, which one is first may differ.
func (n *night) outcome() []string {
	out := strings.Split(strings.TrimSpace(summary(n.server.Record())), "\n")
	add := func(what string, all []string) {
		for _, s := range all {
			_, s, _ = strings.Cut(s, " ") // a number, which depends on the order
			out = append(out, what+" "+s)
		}
	}
	add("merged", n.hub.Merges())
	for _, s := range n.remote.Titles() {
		out = append(out, "on main: "+s)
	}
	for _, s := range n.remote.Pushes() {
		// How often the work of a running agent was copied may differ. What is
		// left of the copies may not.
		if branch, _, _ := strings.Cut(s, " "); !strings.HasPrefix(branch, runner.SavedPrefix) {
			out = append(out, "pushed "+branch)
		}
	}
	for _, a := range n.server.Record().Attempts {
		out = append(out, fmt.Sprintf("kept of %s: %v", a.Task, n.remote.Files(runner.SavedPrefix+a.Branch)))
	}
	for _, s := range n.boxes.Specs() {
		out = append(out, fmt.Sprintf("started %s for %s: %q %v", s.Agent.Purpose, s.Task, s.Prompt, n.remote.Files(s.Branch)))
	}
	out = append(out, fmt.Sprintf("%d pull requests, %d repeats, %d of a deploy", n.hub.PRs(), len(n.hub.Reruns()), n.hub.Redeploys()))
	slices.Sort(out)
	return out
}

// ending is the part of the outcome that no amount of trouble may change: how
// every task ended, and what reached the default branch.
func (n *night) ending() []string {
	out := []string{fmt.Sprintf("%d pull requests", n.hub.PRs())}
	for _, a := range n.server.Record().Attempts {
		out = append(out, fmt.Sprintf("%s: %s %s", a.Task, a.State, a.ParkReason))
	}
	for _, s := range n.remote.Titles() {
		out = append(out, "on main: "+s)
	}
	slices.Sort(out)
	return out
}

// clean fails the test for anything a runner must never do or leave.
func (n *night) clean() error {
	var errs []error
	for _, p := range n.calls.Problems() {
		errs = append(errs, errors.New(p))
	}
	if left := n.boxes.Left(); len(left) > 0 {
		errs = append(errs, fmt.Errorf("sandboxes left: %v", left))
	}
	for _, dir := range []string{"work", "bundles"} {
		if files, _ := os.ReadDir(filepath.Join(n.dir, "runs", "1", dir)); len(files) > 0 {
			errs = append(errs, fmt.Errorf("%s still holds %v", dir, files))
		}
	}
	raw, _ := os.ReadFile(filepath.Join(n.dir, "runs", "1", "state.json"))
	for _, word := range []string{`"launches"`, `"next"`, `"request"`, "task-token", "meter-key"} {
		if strings.Contains(string(raw), word) {
			errs = append(errs, fmt.Errorf("the state still holds %s", word))
		}
	}
	return errors.Join(errs...)
}

func (n *night) said(words string) bool {
	return slices.ContainsFunc(n.lines(), func(l string) bool { return strings.Contains(l, words) })
}

func done(title string) *runner.Result {
	return &runner.Result{Outcome: model.AgentDone, Title: title, Body: "What and why."}
}

// good is an agent that does its task at the first try.
func good(spec runner.Spec) runnertest.Script {
	return runnertest.Script{
		Takes: 10 * time.Minute, Spends: 2_000_000, Result: done("Do it"),
		Last: func(dir string) {
			runnertest.Write(dir, spec.Task+".txt", string(spec.Agent.Purpose))
			runnertest.CommitAll(dir, "Do "+spec.Task)
		},
	}
}

// TestRunnerKeepsToItsOwnLimits drives no run that this machine is not for, and
// still winds one down that has ended.
func TestRunnerKeepsToItsOwnLimits(t *testing.T) {
	n := newNight(t, runnertest.Limits(), nil, "WL-1")
	n.cfg.Admit = func(model.Run) error { return errors.New("too dear") }
	n.start()
	if _, _, err := n.pass(); err == nil || !strings.Contains(err.Error(), "too dear") || len(n.server.Record().Attempts) != 0 {
		t.Fatalf("%v\n%s", err, n.story())
	}
	n.server.Stop()
	if done, _, err := n.pass(); err != nil || !done {
		t.Errorf("winding down: %t, %v", done, err)
	}
	n.r.Close()
}

// TestRunnerAsksBeforeEveryTask takes none while Admit cannot say yes, and
// sends no request for one again that the server never got.
func TestRunnerAsksBeforeEveryTask(t *testing.T) {
	n := newNight(t, runnertest.Limits(), good, "WL-1")
	no := error(nil)
	n.cfg.Admit = func(r model.Run) error {
		if len(r.Attempts) > 0 {
			return nil
		}
		return no
	}
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		if name == "server.NextAttempt" {
			return runnertest.Fail
		}
		return runnertest.None
	}
	n.minutes(3)
	n.calls.Fault, no = nil, fmt.Errorf("%w: who knows", runner.ErrNotYet)
	n.minutes(3)
	if len(n.server.Record().Attempts) != 0 || n.server.Record().State != model.RunActive || !n.said("Trouble: no task is taken yet: who knows") {
		t.Errorf("it did not wait:\n%s", n.story())
	}
	no = nil
	n.play2()
	if n.attempt("WL-1").State != model.AttemptLanded {
		t.Errorf("it did not go on:\n%s", n.story())
	}
}

// TestRunnerLeavesWhileItWaits does not wait for Admit when it is told to go.
func TestRunnerLeavesWhileItWaits(t *testing.T) {
	n := newNight(t, runnertest.Limits(), good, "WL-1")
	n.cfg.Admit = func(model.Run) error { return runner.ErrNotYet }
	n.minutes(2)
	n.r.WindDown()
	if done, _, err := n.pass(); err != nil || !done {
		t.Errorf("winding down: %t, %v", done, err)
	}
}

// TestRunnerKeepsToTheAuthorizedRules drives no run that a person authorized
// under other rules, and still winds one down that has ended.
func TestRunnerKeepsToTheAuthorizedRules(t *testing.T) {
	n := newNight(t, runnertest.Limits(), nil, "WL-1")
	n.cfg.PolicyVersion = "2"
	n.server.Change(func(r *model.Run) { r.PolicyVersion = "1" })
	n.start()
	if _, _, err := n.pass(); err == nil || !strings.Contains(err.Error(), `authorized under version "1"`) {
		t.Fatalf("pass under other rules: %v", err)
	}
	if got := n.server.Record(); len(got.Attempts) != 0 {
		t.Errorf("it took %+v", got.Attempts)
	}
	n.server.Stop()
	if done, _, err := n.pass(); err != nil || !done {
		t.Errorf("winding down: %t, %v", done, err)
	}
	n.r.Close()
}

// TestTextsGoOnceTheChangeIsJudged keeps no whole files between two passes.
func TestTextsGoOnceTheChangeIsJudged(t *testing.T) {
	n := one(t, nil, good)
	var judged, seen int
	n.cfg.Review = func(d run.Diff) string {
		for _, f := range d.Files {
			if f.Whole && f.New != "" {
				judged++
			}
		}
		return ""
	}
	decide := n.cfg.Decide
	n.cfg.Decide = func(f run.Facts) []run.Action {
		for _, a := range f.Attempts {
			for _, file := range a.Change.Diff.Files {
				if seen++; file.Whole || file.Old+file.New != "" {
					t.Errorf("%s still has its text", file.Path)
				}
			}
		}
		return decide(f)
	}
	n.play()
	if judged != 1 || seen == 0 {
		t.Errorf("judged %d files, and saw %d", judged, seen)
	}
}

// TestRebasedChangeIsJudgedAgain asks the rules about every commit that may
// merge: they read whole files, and a rebase brings in what others wrote.
func TestRebasedChangeIsJudgedAgain(t *testing.T) {
	n := one(t, nil, good)
	judged := 0
	n.cfg.Review = func(run.Diff) string { judged++; return "" }
	decide, rebased := n.cfg.Decide, false
	n.cfg.Decide = func(f run.Facts) []run.Action {
		if len(f.Attempts) == 1 && f.Attempts[0].PRNumber != 0 && !rebased {
			rebased = true
			n.remote.Land(runnertest.Commit{Msg: "Theirs", Files: map[string]string{"theirs.txt": "x"}})
			return []run.Action{{Kind: run.ActRebase, AttemptID: f.Attempts[0].ID}}
		}
		return decide(f)
	}
	n.play()
	if a := n.attempt("WL-1"); a.State != model.AttemptLanded || judged != 2 {
		t.Errorf("judged %d times, and it came to\n%s", judged, n.story())
	}
}
