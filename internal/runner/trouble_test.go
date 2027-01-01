package runner_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/runnertest"
)

var errAway = errors.New("connection refused")

// oddRepo is a repository in which some calls go wrong.
type oddRepo struct {
	*runnertest.Repo
	save    func(ctx context.Context, bundle string) error
	prepare func(ctx context.Context) error
	copy    func(ctx context.Context) error
	push    func(ctx context.Context) error
}

func (r *oddRepo) Push(ctx context.Context, branch string) (string, error) {
	if r.push != nil {
		if err := r.push(ctx); err != nil {
			return "", err
		}
	}
	return r.Repo.Push(ctx, branch)
}

func (r *oddRepo) PushSaved(ctx context.Context, branch string) (string, error) {
	if r.copy != nil {
		if err := r.copy(ctx); err != nil {
			return "", err
		}
	}
	return r.Repo.PushSaved(ctx, branch)
}

func (r *oddRepo) Save(ctx context.Context, branch, bundle string) (runner.Saved, error) {
	if r.save != nil {
		if err := r.save(ctx, bundle); err != nil {
			return runner.Saved{}, err
		}
	}
	return r.Repo.Save(ctx, branch, bundle)
}

func (r *oddRepo) Prepare(ctx context.Context, dir, branch string) error {
	if r.prepare != nil {
		if err := r.prepare(ctx); err != nil {
			return err
		}
	}
	return r.Repo.Prepare(ctx, dir, branch)
}

// oddHub is a GitHub in which some calls go wrong.
type oddHub struct {
	*runnertest.Hub
	pull  func(branch string, pr *run.PullRequest) error
	rerun func() error
	main  func() error
}

func (h *oddHub) PullRequest(ctx context.Context, branch string, number int64) (*run.PullRequest, error) {
	pr, err := h.Hub.PullRequest(ctx, branch, number)
	if h.pull != nil && err == nil {
		err = h.pull(branch, pr)
	}
	return pr, err
}

func (h *oddHub) RerunFailed(ctx context.Context, id int64) error {
	if h.rerun != nil {
		if err := h.rerun(); err != nil {
			return err
		}
	}
	return h.Hub.RerunFailed(ctx, id)
}

func (h *oddHub) DefaultBranchHead(ctx context.Context) (string, error) {
	if h.main != nil {
		if err := h.main(); err != nil {
			return "", err
		}
	}
	return h.Hub.DefaultBranchHead(ctx)
}

// halves is an agent whose first half is saved while it works, and whose
// second half is what the test makes trouble with.
func halves(runner.Spec) runnertest.Script {
	return runnertest.Script{
		Takes: 40 * time.Minute, Spends: 1_000_000, Result: done("Do both halves"),
		First: func(dir string) {
			runnertest.Write(dir, "first.txt", "half")
			runnertest.CommitAll(dir, "First half")
		},
		Last: func(dir string) {
			runnertest.Write(dir, "second.txt", "half")
			runnertest.CommitAll(dir, "Second half")
		},
	}
}

// TestRefusedBundlesHaveAnEnd has so many refused bundles on the runner's disk
// already that another one stays in its sandbox.
func TestRefusedBundlesHaveAnEnd(t *testing.T) {
	n := one(t, nil, halves)
	kept := filepath.Join(n.dir, "runs", "99", "bundles", "1.refused.bundle")
	if err := errors.Join(os.MkdirAll(filepath.Dir(kept), 0o700), os.WriteFile(kept, nil, 0o600), os.Truncate(kept, 8*runner.MaxBundle)); err != nil {
		t.Fatal(err)
	}
	n.cfg.Repo = &oddRepo{Repo: n.repo, save: func(context.Context, string) error {
		return &runner.RefusedError{What: "take the work over", Err: errors.New("second.txt has 60 MiB")}
	}}
	n.play()
	a := n.attempt("WL-1")
	if a.State != model.AttemptParked || !strings.Contains(a.SavedAt, "the workspace of agent") || strings.Contains(a.SavedAt, ".refused.bundle") {
		t.Errorf("the attempt is %s, and its work at %q", a.State, a.SavedAt)
	}
	if left, _ := filepath.Glob(filepath.Join(n.dir, "runs", "*", "bundles", "*")); len(left) != 1 {
		t.Errorf("the runner's disk has %q", left)
	}
	if boxes, err := n.boxes.List(t.Context(), 1); err != nil || len(boxes) != 1 {
		t.Errorf("the sandbox did not stay: %v, %v", boxes, err)
	}
}

// TestHalfTheWorkIsNoChange has the last work of an agent refused. What was
// saved while it worked is half of the task, whatever the agent said.
func TestHalfTheWorkIsNoChange(t *testing.T) {
	n := one(t, nil, halves)
	n.cfg.Repo = &oddRepo{Repo: n.repo, save: func(_ context.Context, bundle string) error {
		if b, _ := os.ReadFile(bundle); strings.Contains(string(b), "second.txt") {
			return &runner.RefusedError{What: "take the work over", Err: errors.New("second.txt has 60 MiB")}
		}
		return nil
	}}
	n.play()
	a := n.attempt("WL-1")
	if a.State != model.AttemptParked || len(n.hub.Merges()) != 0 || n.hub.PRs() != 0 {
		t.Errorf("half of the work was published:\n%s", n.story())
	}
	for _, want := range []string{"second.txt has 60 MiB", ".refused.bundle"} {
		if !strings.Contains(a.Note, want) {
			t.Errorf("the note does not say %q: %q", want, a.Note)
		}
	}
	if !strings.Contains(a.SavedAt, "worklode/saved/") || !strings.Contains(a.SavedAt, ".refused.bundle") {
		t.Errorf("the places are %q", a.SavedAt)
	}
}

// beside plays passes for a runner that works beside them, until ok.
func (n *night) beside(ok func() bool) {
	n.t.Helper()
	for range 2000 {
		if ok() {
			return
		}
		if _, _, err := n.pass(); err != nil {
			n.t.Fatal(err)
		}
		_ = n.clock.Sleep(n.t.Context(), n.cfg.Interval)
		time.Sleep(time.Millisecond) // the jobs run beside the pass
	}
	n.t.Fatalf("it never came to that:\n%s", n.story())
}

// TestStopLetsTheSavingFinish stops a run while an export takes much longer
// than the pause between two passes.
func TestStopLetsTheSavingFinish(t *testing.T) {
	n := one(t, nil, nil)
	n.cfg.Parallel, n.cfg.Interval = 4, 15*time.Second
	var began atomic.Int32
	finish := make(chan struct{})
	n.cfg.Launcher = &slowLauncher{Launcher: n.boxes, export: func(ctx context.Context) error {
		began.Add(1)
		select {
		case <-finish:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	n.start()
	n.beside(n.alive)
	n.server.Stop()
	n.beside(func() bool { return began.Load() > 0 })
	end := n.clock.Now().Add(40 * time.Second)
	n.beside(func() bool { return !n.clock.Now().Before(end) })
	close(finish)
	n.beside(func() bool { return n.attempt("WL-1").State == model.AttemptParked })
	if got := began.Load(); got != 1 {
		t.Errorf("%d exports began, want 1", got)
	}
	if got := n.remote.Files("worklode/saved/" + runnertest.Branch("WL-1")); got["early.txt"] != "early" {
		t.Errorf("the work is not on GitHub: %v\n%s", got, n.story())
	}
	n.r.Close()
}

// TestStopInterruptsAStart is the other side: what would start an agent does
// not hold a stop up.
func TestStopInterruptsAStart(t *testing.T) {
	n := one(t, nil, nil)
	n.cfg.Parallel = 4
	var waits, gone atomic.Bool
	n.cfg.Repo = &oddRepo{Repo: n.repo, prepare: func(ctx context.Context) error {
		waits.Store(true)
		<-ctx.Done()
		gone.Store(true)
		return ctx.Err()
	}}
	n.start()
	n.beside(waits.Load)
	n.server.Stop()
	n.beside(gone.Load)
	n.beside(func() bool { return n.attempt("WL-1").State == model.AttemptParked })
	if len(n.boxes.Specs()) != 0 {
		t.Error("an agent started after the stop")
	}
	n.r.Close()
}

// TestPanicStaysWithItsTask breaks the runner's own code on one task's change.
func TestPanicStaysWithItsTask(t *testing.T) {
	n := newNight(t, runnertest.Limits(), good, "WL-1", "WL-2")
	n.cfg.Panicked = nil
	n.cfg.Review = func(d run.Diff) string {
		if d.Files[0].Path == "WL-1.txt" {
			return d.Files[7].Path
		}
		return ""
	}
	n.play()
	if a, b := n.attempt("WL-1"), n.attempt("WL-2"); a.ParkReason != model.ParkBlocked || !strings.Contains(a.Note, "out of range") || b.State != model.AttemptLanded {
		t.Errorf("it came to\n%s", n.story())
	}
	if got := n.remote.Files("worklode/saved/" + runnertest.Branch("WL-1")); got["WL-1.txt"] == "" {
		t.Errorf("the work is not on GitHub: %v", got)
	}

	// The same while something is carried out.
	n = newNight(t, runnertest.Limits(), good, "WL-1", "WL-2")
	n.cfg.Panicked = nil
	n.cfg.PRText = func(a model.RunAttempt, r runner.Result) (string, string) {
		if a.Task == "WL-1" {
			panic("no text for this one")
		}
		return r.Title, r.Body
	}
	n.play()
	if a, b := n.attempt("WL-1"), n.attempt("WL-2"); a.ParkReason != model.ParkBlocked || !strings.Contains(a.Note, "no text for this one") || b.State != model.AttemptLanded {
		t.Errorf("it came to\n%s", n.story())
	}
}

// TestUnreadablePullRequest has GitHub fail for one pull request only. The
// others go on, and at the end of the run that one is left to a person.
func TestUnreadablePullRequest(t *testing.T) {
	limits := runnertest.Limits()
	limits.MaxAgents = 4
	n := newNight(t, limits, good, "WL-1", "WL-2", "WL-3")
	n.server.Change(func(r *model.Run) { r.Limits.ExpiresAt = n.clock.Now().Add(3 * time.Hour) })
	n.cfg.GitHub = &oddHub{Hub: n.hub, pull: func(branch string, _ *run.PullRequest) error {
		if branch == runnertest.Branch("WL-1") {
			return errors.New("status 500")
		}
		return nil
	}}
	n.play()
	if n.attempt("WL-2").State != model.AttemptLanded || n.attempt("WL-3").State != model.AttemptLanded {
		t.Errorf("one bad pull request held the others up:\n%s", n.story())
	}
	if a := n.attempt("WL-1"); a.State != model.AttemptParked || a.EndedAt == nil {
		t.Errorf("it was not left to a person:\n%s", n.story())
	}
	if end := n.clock.Now().Sub(n.server.Record().CreatedAt); end > 5*time.Hour {
		t.Errorf("the run of 3 hours was over after %s", end)
	}
}

// TestWorkspaceThatCannotBePrepared gives up on a launch when GitHub is well
// and its workspace still does not come about.
func TestWorkspaceThatCannotBePrepared(t *testing.T) {
	n := one(t, nil, good)
	n.cfg.Repo = &oddRepo{Repo: n.repo, prepare: func(context.Context) error { return errAway }}
	n.play()
	if a := n.attempt("WL-1"); a.State != model.AttemptParked || n.clock.Now().Sub(n.server.Record().CreatedAt) > 3*time.Hour {
		t.Errorf("after %s it came to\n%s", n.clock.Now().Sub(n.server.Record().CreatedAt), n.story())
	}
}

// TestNoRepeatWhileTheWorkflowRuns has another job of the workflow go on for a
// long time after the check failed. GitHub repeats nothing before it is done.
func TestNoRepeatWhileTheWorkflowRuns(t *testing.T) {
	n := one(t, nil, good)
	n.hub.Checks = func(h runnertest.Head) run.Check {
		if h.Attempt == 1 {
			return run.Check{Conclusion: "failure", Log: "flaky"}
		}
		return run.Check{}
	}
	var failedAt time.Time
	busy := func() bool { return failedAt.IsZero() || n.clock.Now().Sub(failedAt) < 45*time.Minute }
	n.cfg.GitHub = &oddHub{Hub: n.hub,
		pull: func(_ string, pr *run.PullRequest) error {
			if pr == nil || len(pr.Checks) == 0 || pr.Checks[0].Conclusion != "failure" {
				return nil
			}
			if failedAt.IsZero() {
				failedAt = n.clock.Now()
			}
			pr.Checks[0].RunBusy = busy()
			if busy() {
				pr.Checks = append(pr.Checks, run.Check{Name: "slow", RunID: pr.Checks[0].RunID, Attempt: 1})
				pr.ChecksDone = false
			}
			return nil
		},
		rerun: func() error {
			if busy() {
				return runner.ErrRunBusy
			}
			return nil
		},
	}
	n.play()
	said := 0
	for _, l := range n.lines() {
		if strings.Contains(l, "repeating the check") {
			said++
		}
	}
	if a := n.attempt("WL-1"); a.State != model.AttemptLanded || a.Reruns != 1 || said != 1 {
		t.Errorf("it said %d times that it repeats the check, and it came to\n%s", said, n.story())
	}
}

// TestHaltNamesWhatItCouldNotDo must not call everything safe when it is not.
func TestHaltNamesWhatItCouldNotDo(t *testing.T) {
	n := one(t, nil, nil)
	n.minutes(3)
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		if name == "launcher.Kill" {
			return runnertest.Fail
		}
		return runnertest.None
	}
	n.r.Halt()
	if done, _, err := n.pass(); !done || err != nil {
		t.Fatalf("halt: %t, %v", done, err)
	}
	if n.said("Every agent is dead") || !n.said("could not be killed: agent 102 of WL-1") {
		t.Errorf("it said\n%s", n.story())
	}
}

// TestTaskTakenAtTheLastMoment has a person take the task after the runner's
// look at everything, and before what it decided to do.
func TestTaskTakenAtTheLastMoment(t *testing.T) {
	for kind, script := range map[run.ActionKind]func(runner.Spec) runnertest.Script{
		run.ActMerge: good, run.ActPublish: good,
		run.ActLaunch: func(spec runner.Spec) runnertest.Script {
			s := good(spec)
			if spec.Agent.Purpose == model.AgentBuild {
				s.Result = nil // it dies, and another one is wanted
			}
			return s
		},
	} {
		t.Run(string(kind), func(t *testing.T) {
			n := one(t, nil, script)
			var starts, pushes int
			n.cfg.Decide = func(f run.Facts) []run.Action {
				acts := run.Decide(f)
				if slices.ContainsFunc(acts, func(a run.Action) bool { return a.Kind == kind }) && !f.Attempts[0].Taken {
					n.server.Change(func(r *model.Run) { r.Attempts[0].LeaseLost = true })
					starts, pushes = len(n.boxes.Specs()), len(n.remote.Pushes())
				}
				return acts
			}
			n.play()
			a := n.attempt("WL-1")
			if a.ParkReason != model.ParkTaken || len(n.hub.Merges()) != 0 || len(n.boxes.Specs()) != starts {
				t.Errorf("a task somebody took was gone on with:\n%s", n.story())
			}
			for _, p := range n.remote.Pushes()[pushes:] {
				if !strings.HasPrefix(p, "worklode/saved/") {
					t.Errorf("it pushed %s after the task was taken", p)
				}
			}
			if n.said("refused again and again") {
				t.Errorf("it took the server's no for trouble:\n%s", n.story())
			}
		})
	}
}

// TestFailedSavesAreCountedAcrossRestarts lets a bundle kill the runner each
// time it is read, as one that needs too much memory does.
func TestFailedSavesAreCountedAcrossRestarts(t *testing.T) {
	n := one(t, nil, good)
	n.cfg.Repo = &oddRepo{Repo: n.repo, save: func(context.Context, string) error {
		panic(runnertest.Killed{Call: "repo.Save"})
	}}
	n.start()
	deaths := 0
	for range 200 {
		done, killed, err := n.pass()
		if err != nil {
			t.Fatal(err)
		}
		if done {
			break
		}
		if killed {
			deaths++
			n.start()
		}
		_ = n.clock.Sleep(t.Context(), n.cfg.Interval)
	}
	if a := n.attempt("WL-1"); a.State != model.AttemptParked || a.SavedAt == "" || deaths == 0 || deaths > 25 {
		t.Errorf("after %d deaths it came to\n%s", deaths, n.story())
	}
}

type slowLauncher struct {
	*runnertest.Launcher
	export func(context.Context) error
}

func (l *slowLauncher) Export(ctx context.Context, agent int64, w io.Writer) error {
	if err := l.export(ctx); err != nil {
		return err
	}
	return l.Launcher.Export(ctx, agent, w)
}

// gone replaces the runner's machine: its sandboxes, its meter and its disk are
// lost, and another machine drives the run once the server lets it.
func (n *night) gone() {
	n.t.Helper()
	n.r.Close()
	n.r = nil
	n.boxes.Vanish()
	n.meter = runnertest.NewMeter(n.calls, n.clock)
	n.boxes.Meter = n.meter
	n.repo = runnertest.NewRepo(n.calls, n.remote)
	n.dir = n.t.TempDir()
	n.cfg.StateDir, n.cfg.Repo, n.cfg.Meter = n.dir, n.repo, n.meter
	_ = n.clock.Sleep(n.t.Context(), 31*time.Minute)
}

// TestPlaceIsNamedBeforeTheStart: when the runner never comes back after a start, the
// server is the only one who can say where to look for what that agent did.
func TestPlaceIsNamedBeforeTheStart(t *testing.T) {
	n := repaired(t, "more.txt", false, nil)
	named := map[int]string{}
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		if a := n.server.Record().Attempts; name == "launcher.Start" {
			named[len(a[0].Agents)] = a[0].SavedAt
		}
		return runnertest.None
	}
	n.untilReady(1)
	a := n.attempt("WL-1")
	if len(a.Agents) != 2 || a.SavedAt != "" {
		t.Errorf("all of it is on the pull request, and the server names %q\n%s", a.SavedAt, n.story())
	}
	for i, g := range a.Agents {
		if want := fmt.Sprintf("the workspace of agent %d (", g.ID); !strings.HasPrefix(named[i+1], want) || strings.Count(named[i+1], "agent") != 1 {
			t.Errorf("as agent %d starts, the server names %q", g.ID, named[i+1])
		}
	}
}

// TestPlaceOnceTheWorkspaceIsGone: between the end of an agent and the push its work is
// in the runner's repository only, and the server says so. An agent that added nothing
// leaves nothing to look for.
func TestPlaceOnceTheWorkspaceIsGone(t *testing.T) {
	n := one(t, nil, good)
	n.until(func() bool { return n.said("its agent is over (done)") })
	if a := n.attempt("WL-1"); a.HeadSHA != "" || !strings.HasPrefix(a.SavedAt, "the runner's repository (") {
		t.Errorf("the workspace is gone, and the server names %q\n%s", a.SavedAt, n.story())
	}
	n.untilReady(1)
	if a := n.attempt("WL-1"); a.SavedAt != "" {
		t.Errorf("all of it is on the pull request, and the server names %q", a.SavedAt)
	}
}

// TestPlaceIsNamedAgain: a start is given up because its pull request seems closed, the
// server takes its workspace back, and that answer is lost. Then the pull request is
// open after all, and the agent starts in the same pass.
func TestPlaceIsNamedAgain(t *testing.T) {
	n := repaired(t, "more.txt", false, nil)
	open := func(yes bool) { n.hub.Edit(1, func(p *run.PullRequest) { p.Open = yes }) }
	step, named, failed := 0, "", time.Time{}
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		a := n.server.Record().Attempts
		switch {
		case step == 0 && name == "meter.Open" && len(a[0].Agents) == 2:
			step, failed = 1, n.clock.Now()
			return runnertest.LoseReply
		case step == 1 && name == "server.RunnerBeat" && n.clock.Now().Before(failed.Add(6*time.Minute)):
			return runnertest.Fail // no second try before the next look at GitHub
		case step == 1 && name == "github.PullRequest":
			step++
			open(false)
		case step == 2 && name == "server.UpdateAttempt":
			step++
			open(true)
			return runnertest.LoseReply
		case step == 3 && name == "launcher.Start":
			step++
			named = a[0].SavedAt
		}
		return runnertest.None
	}
	n.until(func() bool { return step == 4 })
	if !strings.HasPrefix(named, "the workspace of agent ") {
		t.Errorf("as the agent starts, the server names %q\n%s", named, n.story())
	}
}

// TestPlaceOfAnEarlierRun stays named while the first agent has saved nothing.
func TestPlaceOfAnEarlierRun(t *testing.T) {
	n := one(t, nil, good)
	n.server.Earlier = &model.EarlierWork{SavedAt: "branch worklode/saved/WL-1-the-task-3"}
	n.until(func() bool { return len(n.boxes.Specs()) == 1 })
	a := n.attempt("WL-1")
	if want := "branch worklode/saved/WL-1-the-task-3, and what its agent did after that in the workspace of agent "; !strings.HasPrefix(a.SavedAt, want) {
		t.Errorf("the server names %q", a.SavedAt)
	}
	n.play2()
	if a := n.attempt("WL-1"); a.State != model.AttemptLanded || a.SavedAt != "" {
		t.Errorf("the server names %q\n%s", a.SavedAt, n.story())
	}
}

// TestMergedBeforeItsNumberIsKnown: somebody else opens the pull request, pushes to it
// and merges it while the run cannot read it.
func TestMergedBeforeItsNumberIsKnown(t *testing.T) {
	n := one(t, nil, good)
	branch := runnertest.Branch("WL-1")
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		if name != "github.OpenPullRequest" {
			return runnertest.None
		}
		n.calls.Fault = nil
		n.hub.OpenAs(branch, "Theirs", false)
		n.remote.PushAs(branch, runnertest.Commit{Msg: "More", Files: map[string]string{"more.txt": "more"}})
		return runnertest.LoseReply
	}
	n.until(func() bool { return n.calls.Fault == nil })
	n.hub.MergeAs(1)
	n.play2()
	if a := n.attempt("WL-1"); a.State != model.AttemptLanded || a.PRNumber != 1 {
		t.Errorf("the server names #%d\n%s", a.PRNumber, n.story())
	}
}

// TestMachineGoneForGood must not cost the work, nor the truth about the money.
// Nor may the way to the workspace get lost, wherever that is.
func TestMachineGoneForGood(t *testing.T) {
	t.Run("in a folder", func(t *testing.T) { machineGoneForGood(t, nil) })
	t.Run("in a container", func(t *testing.T) {
		machineGoneForGood(t, func(id int64) string { return fmt.Sprintf("/workspace in the container box-%d", id) })
	})
}

func machineGoneForGood(t *testing.T, at func(int64) string) {
	n := one(t, nil, nil)
	n.cfg.WorkspaceAt = at
	n.minutes(12)
	branch := "worklode/saved/" + runnertest.Branch("WL-1")
	a := n.attempt("WL-1")
	if got := n.remote.Files(branch); got["early.txt"] != "early" || !strings.HasPrefix(a.SavedAt, "branch "+branch+", and what its agent did after that in the workspace of agent ") {
		t.Fatalf("%s holds %v, and the server names %q\n%s", branch, got, a.SavedAt, n.story())
	}
	if a.HeadSHA != "" || n.remote.Head(a.Branch) != "" {
		t.Error("unfinished work is on the task's own branch")
	}
	if g := a.Agents[0]; g.ConfirmedMicros == 0 || g.ConfirmedMicros >= g.ReservedMicros {
		t.Errorf("the server knows of %d micros, %d are reserved", g.ConfirmedMicros, g.ReservedMicros)
	}
	n.gone()
	n.boxes.Script = func(spec runner.Spec) runnertest.Script {
		s := good(spec)
		s.Last = func(dir string) { runnertest.CommitAll(dir, "What was there") }
		return s
	}
	n.play()
	a = n.attempt("WL-1")
	if a.State != model.AttemptLanded || len(a.Agents) != 2 || n.remote.Files(a.Branch)["early.txt"] != "early" {
		t.Errorf("it came to\n%s", n.story())
	}
	if g := a.Agents[0]; g.SpentMicros != g.ReservedMicros || a.UnconfirmedMicros != g.ReservedMicros-g.ConfirmedMicros || g.ConfirmedMicros == 0 {
		t.Errorf("nobody knows what the first agent cost, and the record says %+v", g)
	}
	// Its last minutes are in no copy, so the place where they may still be is
	// not forgotten.
	place := fmt.Sprintf("the workspace of agent %d (", a.Agents[0].ID)
	if at != nil {
		place += at(a.Agents[0].ID) + ")"
	}
	if !strings.HasPrefix(a.SavedAt, place) {
		t.Errorf("the server names %q, want %s", a.SavedAt, place)
	}
	// The run paid all of it, and the task what the lost meter let through.
	if g := a.Agents[0]; a.UnspentMicros == 0 || g.SpentMicros-a.UnspentMicros < g.ConfirmedMicros || a.Agents[1].ReservedMicros != a.UnspentMicros {
		t.Errorf("the task has %d of %+v left, and its next agent got %d", a.UnspentMicros, g, a.Agents[1].ReservedMicros)
	}
	if err := n.clean(); err != nil {
		t.Error(err)
	}
}

// TestMachineGoneAndNoMoneyLeft: the next agent's work has a copy too, and the
// server names that and the place on the lost machine.
func TestMachineGoneAndNoMoneyLeft(t *testing.T) {
	n := one(t, nil, nil)
	n.minutes(12)
	first := n.attempt("WL-1").Agents[0].ID
	n.gone()
	n.boxes.Script = func(spec runner.Spec) runnertest.Script {
		s := good(spec)
		s.Spends = 30_000_000
		s.First = func(dir string) { runnertest.Write(dir, "second.txt", "second") }
		return s
	}
	n.play()
	a := n.attempt("WL-1")
	want := fmt.Sprintf(" and the workspace of agent %d ", first)
	if a.ParkReason != model.ParkTaskBudget || !strings.HasPrefix(a.SavedAt, "branch worklode/saved/") || strings.Count(a.SavedAt, want) != 1 {
		t.Errorf("the server names %q, want a branch%s\n%s", a.SavedAt, want, n.story())
	}
}

// TestCopyGoesOnceTheWorkIsPublished has an agent work for long, and finish.
func TestCopyGoesOnceTheWorkIsPublished(t *testing.T) {
	for _, merge := range []bool{true, false} {
		n := one(t, func(l *model.RunLimits) { l.MayMerge = merge }, nil)
		n.minutes(12)
		branch := "worklode/saved/" + runnertest.Branch("WL-1")
		if n.remote.Head(branch) == "" {
			t.Fatalf("no copy after 12 minutes\n%s", n.story())
		}
		n.play2()
		if a := n.attempt("WL-1"); a.EndedAt == nil || a.PRNumber == 0 || a.SavedAt != "" || n.remote.Head(branch) != "" {
			t.Errorf("merges %t: the server names %q, and the copy is at %q\n%s", merge, a.SavedAt, n.remote.Head(branch), n.story())
		}
	}
}

// lateLauncher starts a sandbox while the runner lists them, so that the list
// does not have it.
type lateLauncher struct {
	runner.Launcher
	waits chan struct{} // closed when a start waits for the list
	went  chan struct{} // closed when it may go on
	over  func() bool   // whether the start is over and written down
	once  sync.Once
}

func (l *lateLauncher) Start(ctx context.Context, spec runner.Spec) error {
	l.once.Do(func() { close(l.waits); <-l.went })
	return l.Launcher.Start(ctx, spec)
}

func (l *lateLauncher) List(ctx context.Context, runID int64) ([]runner.Status, error) {
	out, err := l.Launcher.List(ctx, runID)
	select {
	case <-l.waits:
		select {
		case <-l.went:
		default:
			close(l.went)
			for !l.over() {
				time.Sleep(time.Millisecond)
			}
		}
	default:
	}
	return out, err
}

// wrote reports whether the runner's state holds this field.
func (n *night) wrote(field string) bool {
	raw, _ := os.ReadFile(filepath.Join(n.dir, "runs", "1", "state.json"))
	return strings.Contains(string(raw), `"`+field+`"`)
}

// TestStartDuringTheList has a sandbox come up after the runner listed them and
// before it looks at what it wrote down. It must not count as gone.
func TestStartDuringTheList(t *testing.T) {
	n := one(t, nil, good)
	n.cfg.Parallel = 3
	n.cfg.Launcher = &lateLauncher{Launcher: n.boxes, waits: make(chan struct{}), went: make(chan struct{}), over: func() bool {
		if !n.wrote("started") {
			return false
		}
		time.Sleep(20 * time.Millisecond) // the job ends right after that
		return true
	}}
	n.start()
	n.beside(func() bool { return n.attempt("WL-1").EndedAt != nil })
	if a := n.attempt("WL-1"); a.State != model.AttemptLanded || len(a.Agents) != 1 {
		t.Errorf("it came to\n%s", n.story())
	}
	n.r.Close()
	n.r = nil
}

// TestCopiesThatFail are a pity, and no more.
func TestCopiesThatFail(t *testing.T) {
	n := one(t, nil, nil)
	n.cfg.Repo = &oddRepo{Repo: n.repo, copy: func(context.Context) error { return errAway }}
	n.play()
	if a := n.attempt("WL-1"); a.State != model.AttemptLanded || a.Restarts != 0 || !n.said("copy its unfinished work to GitHub") {
		t.Errorf("it came to\n%s", n.story())
	}
}

// TestStopDoesNotWaitForACopy has GitHub take for ever.
func TestStopDoesNotWaitForACopy(t *testing.T) {
	n := one(t, nil, nil)
	n.cfg.Parallel = 4
	var stuck, stopped atomic.Bool
	n.cfg.Repo = &oddRepo{Repo: n.repo, copy: func(ctx context.Context) error {
		if stopped.Load() {
			return nil
		}
		stuck.Store(true)
		<-ctx.Done()
		return ctx.Err()
	}}
	n.start()
	n.beside(stuck.Load)
	stopped.Store(true)
	n.server.Stop()
	from := time.Now()
	n.beside(func() bool { return n.attempt("WL-1").State == model.AttemptParked })
	if took := time.Since(from); took > 30*time.Second {
		t.Errorf("the stop took %s", took)
	}
	if got := n.remote.Files("worklode/saved/" + runnertest.Branch("WL-1")); got["early.txt"] != "early" {
		t.Errorf("the work is not on GitHub: %v\n%s", got, n.story())
	}
	n.r.Close()
}

// TestLongCopyPutsNothingOff has the server gone and GitHub hang. The agents must
// be dead before another runner may start new ones.
func TestLongCopyPutsNothingOff(t *testing.T) {
	n := one(t, nil, func(spec runner.Spec) runnertest.Script {
		s := good(spec)
		s.Takes = 5 * time.Hour
		return s
	})
	n.cfg.Parallel = 3
	n.cfg.Repo = &oddRepo{Repo: n.repo, copy: func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}}
	var down atomic.Bool
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		if down.Load() && strings.HasPrefix(name, "server.") {
			return runnertest.Fail
		}
		return runnertest.None
	}
	n.start()
	n.beside(func() bool { return len(n.boxes.Specs()) == 1 })
	down.Store(true)
	from, clock := time.Now(), n.clock.Now()
	n.beside(func() bool { return !n.alive() })
	if took := n.clock.Now().Sub(clock); took > 28*time.Minute || time.Since(from) > 30*time.Second {
		t.Errorf("it took %s, and %s here", took, time.Since(from))
	}
	n.beside(func() bool { return n.wrote("saved_dead") })
	n.r.Halt()
	n.r.Close()
	n.r = nil
}

// TestLaterWordOnTheSameCommit kills an agent right after its commit. The next
// one finds nothing to do, and what it says decides about the change.
func TestLaterWordOnTheSameCommit(t *testing.T) {
	for note, want := range map[string]model.AttemptState{"": model.AttemptLanded, "I am not sure.": model.AttemptParked} {
		n := one(t, nil, func(spec runner.Spec) runnertest.Script {
			s := good(spec)
			if spec.Agent.Purpose == model.AgentBuild {
				s.Result = nil
				return s
			}
			s.Last, s.Result = nil, &runner.Result{Outcome: model.AgentDone, Title: "Do it", Note: note}
			return s
		})
		n.play()
		if a := n.attempt("WL-1"); a.State != want || strings.Contains(a.Note, "No record") || !strings.Contains(a.Note, note) {
			t.Errorf("after the note %q it came to\n%s\n%s", note, n.story(), a.Note)
		}
	}
}

// slowQueue is a GitHub that goes on showing how a pull request left the merge
// queue for a while after it was queued again.
type slowQueue struct {
	runner.GitHub
	left   time.Time
	behind func() bool
}

func (q slowQueue) PullRequest(ctx context.Context, branch string, number int64) (*run.PullRequest, error) {
	pr, err := q.GitHub.PullRequest(ctx, branch, number)
	if pr != nil && pr.Open && q.behind() {
		pr.Queued, pr.Dequeued, pr.TakenOut, pr.LeftQueueAt = false, true, true, q.left
	}
	return pr, err
}

// TestTakenOutOfTheQueueBefore leaves a task to a person only when somebody took
// its pull request out after the runner had put it in.
func TestTakenOutOfTheQueueBefore(t *testing.T) {
	for name, tc := range map[string]struct {
		left time.Duration // since the run began
		want model.ParkReason
	}{
		"in an earlier night": {-time.Hour, ""},
		"after we queued it":  {3 * time.Hour, model.ParkTaken},
	} {
		n := one(t, nil, good)
		n.hub.Queue = true
		from := n.clock.Now()
		merging := func() bool { return n.attempt("WL-1").State == model.AttemptMerging }
		n.cfg.GitHub = slowQueue{n.hub, from.Add(tc.left), func() bool { return tc.left < 0 || merging() }}
		var asked bool
		n.calls.Fault = func(_ int, name string) runnertest.Fault {
			asked = asked || name == "github.Merge"
			return runnertest.None
		}
		n.play()
		if a := n.attempt("WL-1"); !asked || a.ParkReason != tc.want {
			t.Errorf("%s: it came to\n%s", name, n.story())
		}
	}
}

// TestForgottenOutages says that a failure is over when several changes had it,
// and nothing when a merge or a rebase of one is forgotten.
func TestForgottenOutages(t *testing.T) {
	for name, tasks := range map[string][]string{"rebase of WL-1": {"WL-1"}, "lint: no space left": {"WL-1", "WL-2"}} {
		t.Run(name, func(t *testing.T) {
			n := one(t, nil, nil)
			long := n.clock.Now().Add(-5 * time.Hour)
			raw, err := json.Marshal(map[string]any{"outages": map[string]run.Outage{name: {Since: long, LastRetry: long, Tasks: tasks}}})
			if err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(n.dir, "runs", "1", "state.json")
			if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(file, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			n.minutes(70) // the rules forget after an hour in which GitHub was there
			if got, want := strings.Contains(n.story(), "were repeated for is over"), len(tasks) > 1; got != want {
				t.Errorf("it says so: %t, want %t\n%s", got, want, n.story())
			}
			if raw, err = os.ReadFile(file); err != nil || strings.Contains(string(raw), name) {
				t.Errorf("it is still remembered: %v\n%s", err, raw)
			}
		})
	}
}

// TestUnfinishedRuns tells a runner that starts again whether agents of a run
// may still be there, without the server.
func TestUnfinishedRuns(t *testing.T) {
	n := one(t, nil, good)
	unfinished := func(repo string, want ...int64) {
		t.Helper()
		if got, err := runner.Unfinished(n.dir, repo); err != nil || !slices.Equal(got, want) {
			t.Errorf("in %s: %v, %v, want %v\n%s", repo, got, err, want, n.story())
		}
	}
	unfinished("o/r")
	n.minutes(5)
	unfinished("O/r", 1)
	unfinished("o/other")
	n.play2()
	unfinished("o/r")
	if name := runner.Name(n.dir); name == "" || name != n.server.Record().Runner {
		t.Errorf("its name is %q", name)
	}
}

// TestMeterThatCannotBeClosed leaves the last word on the cost open.
func TestMeterThatCannotBeClosed(t *testing.T) {
	n := one(t, nil, good)
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		if name == "meter.Close" {
			return runnertest.Fail
		}
		return runnertest.None
	}
	n.play()
	a := n.attempt("WL-1")
	g := a.Agents[0]
	if g.ConfirmedMicros != 2_000_000 || g.SpentMicros != g.ReservedMicros || a.UnconfirmedMicros != g.ReservedMicros-2_000_000 || !n.said("nobody knows how much") {
		t.Errorf("the record says %+v\n%s", g, n.story())
	}
}

// TestGitHubAwayWhileWorkspacesArePrepared costs time and no restart.
func TestGitHubAwayWhileWorkspacesArePrepared(t *testing.T) {
	n := newNight(t, runnertest.Limits(), good, "WL-1", "WL-2")
	back := n.clock.Now().Add(70 * time.Minute)
	away := func() error {
		if n.clock.Now().Before(back) {
			return errAway
		}
		return nil
	}
	n.cfg.Repo = &oddRepo{Repo: n.repo, prepare: func(context.Context) error { return away() }}
	n.cfg.GitHub = &oddHub{Hub: n.hub, pull: func(string, *run.PullRequest) error { return away() }, main: away}
	n.play()
	for _, ref := range []string{"WL-1", "WL-2"} {
		if a := n.attempt(ref); a.State != model.AttemptLanded || a.Restarts != 0 || len(a.Agents) != 1 {
			t.Errorf("%s came to\n%s", ref, n.story())
		}
	}
}

// TestCrashedNamesTheLog: a person who reads that an agent died three times
// has to be able to find out why.
func TestCrashedNamesTheLog(t *testing.T) {
	n := one(t, nil, func(runner.Spec) runnertest.Script {
		return runnertest.Script{Takes: 5 * time.Minute, Spends: 100_000}
	})
	logs := filepath.Join(n.dir, "runs", "1", "logs")
	if err := os.MkdirAll(logs, 0o700); err != nil {
		t.Fatal(err)
	}
	for id := range 200 {
		if err := os.WriteFile(filepath.Join(logs, strconv.Itoa(id)+".log"), []byte("why"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	n.play()
	a := n.attempt("WL-1")
	want := filepath.Join(logs, strconv.FormatInt(a.Agents[len(a.Agents)-1].ID, 10)+".log")
	if a.ParkReason != model.ParkCrashed || !strings.Contains(a.Note, want) {
		t.Errorf("parked %s: %q, want %s", a.ParkReason, a.Note, want)
	}
}

// TestFinishedWorkOnALostMachine loses the machine between the end of an agent
// that finished and the push of its work, or after that. The note must not send
// a person to a place that has only older work, nor away from the right one.
func TestFinishedWorkOnALostMachine(t *testing.T) {
	const lost = "the machine that ran it"
	for _, tc := range []struct {
		what     string
		pushes   int // how many of the task's are over when the machine goes
		says     string
		saysNot  string
		isOnHere bool // more.txt, the repair, is on GitHub
	}{
		{"before the repair is pushed", 1, "Look at " + lost, "Look at pull request", false},
		{"after it", 2, "Look at pull request #1", lost, true},
	} {
		n := repaired(t, "more.txt", false, nil)
		pushes, agents, over := 0, 0, false
		n.calls.Fault = func(_ int, name string) runnertest.Fault {
			agents = 0
			for _, a := range n.server.Record().Attempts {
				for _, g := range a.Agents {
					if g.Outcome == model.AgentDone {
						agents++
					}
				}
			}
			if name == "repo.Push" && pushes < tc.pushes {
				pushes++
				return runnertest.None
			}
			settled := agents == 2 && pushes == tc.pushes && n.server.Record().Attempts[0].State == map[int]model.AttemptState{1: model.AttemptWorking, 2: model.AttemptWaiting}[tc.pushes]
			if settled && !over {
				over = true
				return runnertest.Kill
			}
			return runnertest.None
		}
		n.start()
		for killed := false; !killed; {
			var done bool
			if done, killed, _ = n.pass(); done {
				t.Fatalf("%s: the machine was never lost\n%s", tc.what, n.story())
			}
			_ = n.clock.Sleep(t.Context(), n.cfg.Interval)
		}
		n.gone()
		n.play()
		a := n.attempt("WL-1")
		if here := n.remote.Files(runnertest.Branch("WL-1"))["more.txt"] != ""; here != tc.isOnHere {
			t.Fatalf("%s: the repair is on GitHub: %t, and nothing is tested\n%s", tc.what, here, n.story())
		}
		if a.ParkReason != model.ParkUnsaved || !strings.Contains(a.Note, tc.says) || strings.Contains(a.Note, tc.saysNot) {
			t.Errorf("%s: %s (%s), %q\n%s", tc.what, a.State, a.ParkReason, a.Note, n.story())
		}
	}
}
