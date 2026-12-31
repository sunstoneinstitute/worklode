package runner_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/runnertest"
)

// one is a night with one task and an agent that takes long.
func one(t *testing.T, change func(*model.RunLimits), script func(runner.Spec) runnertest.Script) *night {
	t.Helper()
	limits := runnertest.Limits()
	limits.MaxAgents = 1
	if change != nil {
		change(&limits)
	}
	if script == nil {
		script = func(spec runner.Spec) runnertest.Script {
			s := good(spec)
			s.Takes = 90 * time.Minute
			s.First = func(dir string) { runnertest.Write(dir, "early.txt", "early") }
			return s
		}
	}
	return newNight(t, limits, script, "WL-1")
}

func (n *night) minutes(m int) {
	n.t.Helper()
	end := n.clock.Now().Add(time.Duration(m) * time.Minute)
	n.until(func() bool { return !n.clock.Now().Before(end) })
}

func (n *night) alive() bool {
	boxes, err := n.boxes.List(n.t.Context(), 1)
	if err != nil {
		n.t.Fatal(err)
	}
	return slices.ContainsFunc(boxes, func(s runner.Status) bool { return s.Alive })
}

// away makes every call to the server fail until it is called with false.
func (n *night) away(service string, down bool) {
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		if down && strings.HasPrefix(name, service+".") {
			return runnertest.Fail
		}
		return runnertest.None
	}
}

func (n *night) files(sub string) (out []string) {
	all, err := os.ReadDir(filepath.Join(n.dir, "runs", "1", sub))
	if err != nil {
		n.t.Fatal(err)
	}
	for _, f := range all {
		out = append(out, f.Name())
	}
	return out
}

func TestSecondRunnerOnTheSameDirectoryIsRefused(t *testing.T) {
	n := one(t, nil, nil)
	n.start()
	if _, err := runner.New(n.cfg); err == nil || !strings.Contains(err.Error(), "another runner on this machine") {
		t.Errorf("a second runner: %v", err)
	}
	n.r.Close()
	r, err := runner.New(n.cfg)
	if err != nil {
		t.Fatalf("after the first one is gone: %v", err)
	}
	r.Close()
}

func TestBrokenStateIsPutAside(t *testing.T) {
	n := one(t, nil, nil)
	n.minutes(2)
	n.r.Close()
	n.r = nil
	path := filepath.Join(n.dir, "runs", "1", "state.json")
	if err := os.WriteFile(path, []byte(`{"next": `), 0o600); err != nil {
		t.Fatal(err)
	}
	n.play()
	if _, err := os.Stat(path + ".broken"); err != nil {
		t.Errorf("the broken state is gone: %v", err)
	}
	// Its agent is found by its sandbox, and its work goes on GitHub.
	if a := n.attempt("WL-1"); a.State != model.AttemptLanded && a.State != model.AttemptParked {
		t.Errorf("it came to\n%s", n.story())
	}
	if p := n.calls.Problems(); len(p) > 0 {
		t.Errorf("%q\n%s", p, n.story())
	}
}

// TestAnotherRunnerTookOver is the fence: this runner must stop its agents at
// once, keep their work and change nothing on the server.
func TestAnotherRunnerTookOver(t *testing.T) {
	n := one(t, nil, nil)
	n.minutes(3)
	n.server.Change(func(r *model.Run) { r.Runner, r.Epoch = "elsewhere", r.Epoch+1 })
	before := n.server.Record()
	err := n.goOn(5, func() bool { return false })
	if !errors.Is(err, runner.ErrFenced) || !strings.Contains(err.Error(), "elsewhere") {
		t.Fatalf("the runner left with %v", err)
	}
	if n.alive() {
		t.Error("its agent still runs")
	}
	if !n.meter.Paused() {
		t.Error("its agents could still spend")
	}
	if got := n.remote.Files("worklode/saved/" + runnertest.Branch("WL-1")); got["early.txt"] != "early" {
		t.Errorf("the work is not on GitHub: %v\n%s", got, n.story())
	}
	if summary(n.server.Record()) != summary(before) {
		t.Errorf("it changed the record of a run it had lost:\n%s", n.story())
	}
}

// TestServerAway checks the times: 20 minutes until the money stops, 25 until
// the agents die, both before another runner may take the run at 30.
func TestServerAway(t *testing.T) {
	n := one(t, nil, nil)
	n.minutes(3)
	n.away("server", true)
	n.minutes(18)
	if n.meter.Paused() || !n.alive() {
		t.Fatalf("after 18 minutes: paused %t, alive %t", n.meter.Paused(), n.alive())
	}
	n.minutes(4)
	if !n.meter.Paused() || !n.alive() {
		t.Fatalf("after 22 minutes: paused %t, alive %t", n.meter.Paused(), n.alive())
	}
	n.minutes(5)
	if n.alive() {
		t.Fatalf("after 27 minutes its agent still runs\n%s", n.story())
	}
	starts := len(n.boxes.Specs())
	n.minutes(10)
	if len(n.boxes.Specs()) != starts {
		t.Error("it started an agent without the server")
	}
	n.away("server", false)
	n.play2()
	if a := n.attempt("WL-1"); a.State != model.AttemptLanded || a.Restarts != 1 {
		t.Errorf("it came to\n%s", n.story())
	}
	if n.meter.Paused() {
		t.Error("the meter is still paused")
	}
	if err := n.clean(); err != nil {
		t.Error(err)
	}
}

// play2 goes on with the runner there is until the night is over.
func (n *night) play2() {
	n.t.Helper()
	if err := n.goOn(1000, func() bool { return false }); err != nil {
		n.t.Fatal(err)
	}
}

// TestRunnerBackAfterALongTime starts one whose last contact is long ago: its
// agents may not spend before the server has said that the run is still its.
func TestRunnerBackAfterALongTime(t *testing.T) {
	n := one(t, nil, nil)
	n.minutes(3)
	n.r.Close()
	n.r = nil
	_ = n.clock.Sleep(t.Context(), 40*time.Minute)
	n.start()
	if !n.meter.Paused() {
		t.Error("the agents may spend before the runner knows whether the run is its own")
	}
	n.play2()
	if a := n.attempt("WL-1"); a.State != model.AttemptLanded || a.Restarts != 0 {
		t.Errorf("it came to\n%s", n.story())
	}
}

func TestStopMeansStop(t *testing.T) {
	n := one(t, nil, nil)
	n.minutes(7)
	n.server.Stop()
	if err := n.goOn(3, func() bool { return false }); err != nil {
		t.Fatal(err)
	}
	a := n.attempt("WL-1")
	if a.ParkReason != model.ParkStopped || !strings.Contains(a.SavedAt, "worklode/saved/") {
		t.Errorf("it came to\n%s", n.story())
	}
	if err := n.clean(); err != nil {
		t.Error(err)
	}
	if n.server.Record().ReservedMicros != 0 {
		t.Error("money is still held")
	}
}

// TestStopWhileInTheQueue stops the run when its change is about to merge.
func TestStopWhileInTheQueue(t *testing.T) {
	n := one(t, nil, good)
	n.hub.Queue, n.hub.QueueTime = true, 30*time.Minute
	n.until(func() bool { return n.said("asked GitHub to merge") })
	n.server.Stop()
	if err := n.goOn(5, func() bool { return false }); err != nil {
		t.Fatal(err)
	}
	if n.attempt("WL-1").State != model.AttemptParked {
		t.Errorf("it came to\n%s", n.story())
	}
	_ = n.clock.Sleep(t.Context(), time.Hour)
	if m := n.hub.Merges(); len(m) != 0 {
		t.Errorf("a stopped run merged %v", m)
	}
}

// TestNoMergeBeginsWhenTheTimeIsUp has a change become ready at the wrong
// moment. It is left to a person, with its pull request open.
func TestNoMergeBeginsWhenTheTimeIsUp(t *testing.T) {
	for name, set := range map[string]func(*night){
		"its checks end too late": func(n *night) {
			n.until(func() bool { return n.attempt("WL-1").State == model.AttemptWaiting })
			n.ends(5 * time.Minute)
		},
		"the last request got lost": func(n *night) {
			n.calls.Fault = func(_ int, name string) runnertest.Fault {
				if name != "github.Merge" {
					return runnertest.None
				}
				n.ends(30 * time.Second)
				return runnertest.Fail
			}
			n.until(func() bool { return n.said("merge pull request #1: github.Merge") })
			n.calls.Fault = nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			n := one(t, nil, good)
			n.start()
			set(n)
			if err := n.goOn(200, func() bool { return false }); err != nil {
				t.Fatal(err)
			}
			if a := n.attempt("WL-1"); a.ParkReason != model.ParkStopped || a.PRNumber == 0 || len(n.hub.Merges()) != 0 {
				t.Errorf("it came to\n%s", n.story())
			}
			if err := n.clean(); err != nil {
				t.Error(err)
			}
		})
	}
}

// ends has the run's time be up after d.
func (n *night) ends(d time.Duration) {
	n.server.Change(func(r *model.Run) { r.Limits.ExpiresAt = n.clock.Now().Add(d) })
}

// TestInTheQueueWhenTheTimeIsUp has the run's time end behind a merge that was
// asked for. It may land, unless a person stops the run after all.
func TestInTheQueueWhenTheTimeIsUp(t *testing.T) {
	for _, stop := range []bool{false, true} {
		t.Run(fmt.Sprintf("stopped %t", stop), func(t *testing.T) {
			n := one(t, nil, good)
			n.hub.Queue, n.hub.QueueTime = true, 30*time.Minute
			n.until(func() bool { return n.said("asked GitHub to merge") })
			n.ends(time.Minute)
			n.minutes(5)
			if stop {
				n.server.Stop()
			}
			if err := n.goOn(100, func() bool { return false }); err != nil {
				t.Fatal(err)
			}
			_ = n.clock.Sleep(t.Context(), time.Hour)
			a, merges := n.attempt("WL-1"), len(n.hub.Merges())
			if stop && (a.ParkReason != model.ParkStopped || merges != 0) || !stop && (a.State != model.AttemptLanded || merges != 1) {
				t.Errorf("it came to\n%s", n.story())
			}
		})
	}
}

// TestStopAfterTheTimeIsUp kills an agent that was allowed to finish.
func TestStopAfterTheTimeIsUp(t *testing.T) {
	n := one(t, nil, nil)
	n.minutes(7)
	n.ends(0)
	n.minutes(5)
	if !n.alive() {
		t.Fatalf("the agent may finish:\n%s", n.story())
	}
	n.server.Stop()
	n.minutes(2)
	if a := n.attempt("WL-1"); n.alive() || a.ParkReason != model.ParkStopped || !strings.Contains(a.SavedAt, "worklode/saved/") {
		t.Errorf("it came to\n%s", n.story())
	}
}

// TestClosedWhileAnAgentWorks has a person close the pull request that an
// agent is repairing.
func TestClosedWhileAnAgentWorks(t *testing.T) {
	n := one(t, nil, func(spec runner.Spec) runnertest.Script {
		s := good(spec)
		if spec.Agent.Purpose == model.AgentRepair {
			s.Takes = 3 * time.Hour
		}
		return s
	})
	n.hub.Checks = func(runnertest.Head) run.Check {
		return run.Check{Conclusion: "failure", Log: "WL-1.txt is wrong"}
	}
	n.until(func() bool { return n.said("started an agent (repair)") })
	n.hub.Edit(1, func(p *run.PullRequest) { p.Open = false })
	n.minutes(8)
	if a := n.attempt("WL-1"); n.alive() || a.ParkReason != model.ParkClosed {
		t.Errorf("it came to\n%s", n.story())
	}
}

func TestWindDownStartsNothingNew(t *testing.T) {
	n := newNight(t, func() model.RunLimits { l := runnertest.Limits(); l.MaxAgents = 1; return l }(), good, "WL-1", "WL-2")
	n.minutes(2)
	n.r.WindDown()
	n.play2()
	if len(n.boxes.Specs()) != 1 || n.server.Record().State != model.RunActive {
		t.Errorf("it came to\n%s", n.story())
	}
	if a := n.attempt("WL-1"); len(a.Agents) != 1 || a.Agents[0].Outcome != model.AgentDone {
		t.Errorf("the running agent was not left to finish:\n%s", n.story())
	}
	n.play() // the next runner goes on with both
	if a, b := n.attempt("WL-1"), n.attempt("WL-2"); a.State != model.AttemptLanded || b.State != model.AttemptLanded {
		t.Errorf("it came to\n%s", n.story())
	}
}

func TestHaltSavesAndKills(t *testing.T) {
	for _, away := range []bool{false, true} {
		n := one(t, nil, nil)
		n.minutes(3)
		n.away("server", away)
		n.r.Halt()
		n.play2()
		if n.alive() {
			t.Errorf("server away %t: its agent still runs", away)
		}
		if !away && n.server.Record().ReservedMicros != 0 {
			t.Error("money is still held")
		}
		n.away("server", false)
		n.play()
		if a := n.attempt("WL-1"); a.State != model.AttemptLanded || n.remote.Files(a.Branch)["early.txt"] != "" && len(n.boxes.Specs()) != 2 {
			t.Errorf("server away %t: the next runner came to\n%s", away, n.story())
		}
	}
}

// TestKillIsRepeatedWithoutTheServer has the first kill go wrong while the
// server is away for so long that another runner may take over.
func TestKillIsRepeatedWithoutTheServer(t *testing.T) {
	n := one(t, nil, nil)
	n.minutes(3)
	kills := 0
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		switch {
		case name == "launcher.Kill":
			if kills++; kills <= 2 {
				return runnertest.Fail
			}
		case strings.HasPrefix(name, "server."):
			return runnertest.Fail
		}
		return runnertest.None
	}
	n.minutes(29)
	if n.alive() || kills != 3 {
		t.Errorf("after %d kills an agent runs: %t\n%s", kills, n.alive(), n.story())
	}
	if got := strings.Count(n.story(), "Killing the agents"); got != 1 {
		t.Errorf("it said so %d times", got)
	}
	n.away("server", false)
	n.r.Close()
}

// TestStopSaysHowItStands stops a run whose pull request has just become green.
// The note must not repeat what GitHub said before that.
func TestStopSaysHowItStands(t *testing.T) {
	n := one(t, nil, good)
	n.cfg.PollEvery = time.Hour
	n.until(func() bool { return n.attempt("WL-1").PRNumber != 0 })
	n.minutes(10)
	n.server.Stop()
	n.play2()
	if a := n.attempt("WL-1"); a.ParkReason != model.ParkStopped || !strings.Contains(a.Note, "only needs merging") {
		t.Errorf("parked %s: %q\n%s", a.ParkReason, a.Note, n.story())
	}
}

// TestLeaveAgents is a restart of the runner's service: the agents go on, and
// the next runner picks them up as if nothing had happened.
func TestLeaveAgents(t *testing.T) {
	n := one(t, nil, nil)
	n.minutes(12)
	n.r.Leave()
	n.play2()
	if !n.alive() || n.server.Record().ReservedMicros == 0 {
		t.Fatalf("the agent did not survive\n%s", n.story())
	}
	calls := len(n.calls.Names())
	n.play()
	if got := n.calls.Names()[calls+1]; got != "meter.Open" && n.calls.Names()[calls] != "meter.Open" {
		t.Errorf("the next runner began with %v, and its agent waited for the meter", n.calls.Names()[calls:calls+4])
	}
	if a := n.attempt("WL-1"); a.State != model.AttemptLanded || a.Restarts != 0 || len(a.Agents) != 1 {
		t.Errorf("it came to\n%s", n.story())
	}
	if err := n.clean(); err != nil {
		t.Error(err)
	}
}

// TestWorkflowChangeGoesToAPerson covers a finished change and an unfinished
// one that touch a workflow.
func TestWorkflowChangeGoesToAPerson(t *testing.T) {
	for name, tc := range map[string]struct {
		script func(runner.Spec) runnertest.Script
		reason model.ParkReason
		pushed []string
	}{
		"finished": {func(spec runner.Spec) runnertest.Script {
			s := good(spec)
			s.Last = func(dir string) {
				runnertest.Write(dir, ".github/workflows/ci.yml", "on: push")
				runnertest.Write(dir, "other.txt", "fine")
				runnertest.CommitAll(dir, "Change CI")
			}
			return s
		}, model.ParkReview, nil},
		"blocked half way": {func(spec runner.Spec) runnertest.Script {
			s := good(spec)
			s.Last = func(dir string) { runnertest.Write(dir, ".github/workflows/ci.yml", "on: push") }
			s.Result = &runner.Result{Outcome: model.AgentBlocked, Note: "No."}
			return s
		}, model.ParkBlocked, nil},
		"left lying about": {func(spec runner.Spec) runnertest.Script {
			s := good(spec)
			last := s.Last
			s.Last = func(dir string) { last(dir); runnertest.Write(dir, ".github/workflows/ci.yml", "on: push") }
			return s
		}, "", []string{runnertest.Branch("WL-1")}},
	} {
		t.Run(name, func(t *testing.T) {
			n := one(t, nil, tc.script)
			n.play()
			a := n.attempt("WL-1")
			if a.ParkReason != tc.reason {
				t.Errorf("it came to\n%s", n.story())
			}
			var got []string
			for _, p := range n.remote.Pushes() {
				got = append(got, strings.Fields(p)[0])
			}
			if !slices.Equal(got, tc.pushed) {
				t.Errorf("pushed %v, not %v", got, tc.pushed)
			}
			kept := n.files("kept")
			if len(kept) != 2 || !strings.Contains(a.SavedAt, filepath.Join("kept", strings.TrimSuffix(kept[0], ".bundle"))) {
				t.Errorf("kept %v, and the report says %q", kept, a.SavedAt)
			}
			if tc.reason == model.ParkReview && !strings.Contains(a.Note, "git fetch") {
				t.Errorf("the note does not say what to do: %q", a.Note)
			}
			if strings.Count(a.Note+" ", ". ") > 3 || len(a.Note) > 300 {
				t.Errorf("a person reads this note in the morning, and it is long: %q", a.Note)
			}
			if err := n.clean(); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestTaskFromAnotherRepositoryIsLeftAlone(t *testing.T) {
	n := one(t, nil, good)
	n.cfg.Repository = "o/other"
	n.play()
	a := n.attempt("WL-1")
	if a.ParkReason != model.ParkBlocked || !strings.Contains(a.Note, "o/r") || len(n.boxes.Specs()) != 0 || a.SpentMicros != 0 {
		t.Errorf("it came to\n%s", n.story())
	}
	if err := n.clean(); err != nil {
		t.Error(err)
	}
}

func TestMeterStopsAnAgent(t *testing.T) {
	// What is left after it does not pay for another agent.
	n := one(t, func(l *model.RunLimits) { l.TaskMicros = 1_050_000 }, nil)
	n.minutes(3)
	id := n.attempt("WL-1").Agents[0].ID
	n.meter.Stop(id, "it saw a cost it cannot count")
	n.play2()
	a := n.attempt("WL-1")
	if a.Agents[0].Outcome != model.AgentBroke || !strings.Contains(a.Note, "it saw a cost it cannot count") || !strings.Contains(a.SavedAt, "worklode/saved/") {
		t.Errorf("it came to\n%s\nnote: %s", n.story(), a.Note)
	}
	if err := n.clean(); err != nil {
		t.Error(err)
	}
}

func TestOutOfMoney(t *testing.T) {
	n := one(t, nil, func(spec runner.Spec) runnertest.Script {
		s := good(spec)
		s.Spends = 30_000_000
		s.First = func(dir string) { runnertest.Write(dir, "early.txt", "early") }
		return s
	})
	n.play()
	a := n.attempt("WL-1")
	if a.Agents[0].Outcome != model.AgentBroke || a.SpentMicros > 10_000_000 || a.SavedAt == "" {
		t.Errorf("it came to\n%s", n.story())
	}
	if err := n.clean(); err != nil {
		t.Error(err)
	}
}

// TestLiveWorkIsSaved loses the machine's sandboxes and workspaces, all at
// once, while an agent works.
func TestLiveWorkIsSaved(t *testing.T) {
	n := one(t, nil, nil)
	n.minutes(9)
	if got := n.calls.Count("launcher.Export"); got != 1 {
		t.Errorf("%d copies after 9 minutes, not one every 5", got)
	}
	n.boxes.Vanish()
	if err := os.RemoveAll(filepath.Join(n.dir, "runs", "1", "work")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(n.dir, "runs", "1", "work"), 0o700); err != nil {
		t.Fatal(err)
	}
	n.boxes.Script = func(spec runner.Spec) runnertest.Script {
		s := good(spec)
		s.Last = func(dir string) { runnertest.CommitAll(dir, "What was there") }
		return s
	}
	n.play2()
	a := n.attempt("WL-1")
	if a.State != model.AttemptLanded || a.Agents[0].Outcome != model.AgentCrashed || n.remote.Files(a.Branch)["early.txt"] != "early" {
		t.Errorf("it came to\n%s", n.story())
	}
}

// TestWorkThatCannotBeTakenOut keeps the sandbox for a person when its export
// fails for good, and goes on with the run.
func TestWorkThatCannotBeTakenOut(t *testing.T) {
	n := one(t, nil, good)
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		if name == "launcher.Export" {
			return runnertest.Fail
		}
		return runnertest.None
	}
	n.play()
	a := n.attempt("WL-1")
	if a.State != model.AttemptParked || !strings.Contains(a.SavedAt, "work/") || len(n.boxes.Left()) != 1 || len(n.files("work")) != 1 {
		t.Errorf("it came to\n%s\nsaved at %q", n.story(), a.SavedAt)
	}
}

// fullHost is a launcher whose host has no disk left for a while.
type fullHost struct {
	runner.Launcher
	room func() bool
}

func (l fullHost) Start(ctx context.Context, spec runner.Spec) error {
	if !l.room() {
		return fmt.Errorf("%w: 3 GiB are", runner.ErrNoRoom)
	}
	return l.Launcher.Start(ctx, spec)
}

// TestFullHostHoldsUpAStart waits for longer than an agent may be silent, blames
// nobody, and takes no other task meanwhile.
func TestFullHostHoldsUpAStart(t *testing.T) {
	n := newNight(t, runnertest.Limits(), good, "WL-1", "WL-2")
	until := n.clock.Now().Add(70 * time.Minute)
	n.cfg.Launcher = fullHost{n.boxes, func() bool { return n.clock.Now().After(until) }}
	n.minutes(60)
	if got := n.server.Record().Attempts; n.alive() || len(got) != 1 || len(got[0].Agents) != 1 || got[0].Agents[0].Outcome != "" {
		t.Errorf("it came to\n%s", n.story())
	}
	if said := strings.Count(n.story(), "too full to start an agent"); said != 1 {
		t.Errorf("the log speaks of the disk %d times\n%s", said, n.story())
	}
	n.play2()
	for _, task := range []string{"WL-1", "WL-2"} {
		if a := n.attempt(task); a.State != model.AttemptLanded || a.Restarts != 0 || len(a.Agents) != 1 || strings.Contains(a.Note, "disk") {
			t.Errorf("%s: %s, %q", task, a.State, a.Note)
		}
	}
	if note := n.server.Record().EndNote; !strings.HasPrefix(note, "No task is ready and nothing is under way. ") || !strings.Contains(note, "too full to start an agent, first at 22:00 and last at 23:") {
		t.Errorf("the run's note is %q\n%s", note, n.story())
	}
}

// TestFullHostTillTheEnd stops a run whose agent never found room.
func TestFullHostTillTheEnd(t *testing.T) {
	n := one(t, nil, good)
	n.cfg.Launcher = fullHost{n.boxes, func() bool { return false }}
	n.minutes(30)
	n.server.Stop()
	n.play2()
	if a := n.attempt("WL-1"); a.ParkReason != model.ParkStopped || !strings.Contains(a.Note, "too full to start its agent") || a.Agents[0].SpentMicros != 0 {
		t.Errorf("it came to\n%s\n%q", n.story(), a.Note)
	}
}

// TestGitHubAwayAtTheEnd stops a run while GitHub cannot take its work.
func TestGitHubAwayAtTheEnd(t *testing.T) {
	n := one(t, nil, nil)
	n.calls.Fault = func(_ int, name string) runnertest.Fault {
		if strings.HasPrefix(name, "github.") || name == "repo.PushSaved" {
			return runnertest.Fail
		}
		return runnertest.None
	}
	n.minutes(7)
	n.server.Stop()
	n.play2()
	a := n.attempt("WL-1")
	if a.ParkReason != model.ParkStopped || !strings.Contains(a.SavedAt, "kept") || len(n.files("kept")) != 2 {
		t.Errorf("it came to\n%s\nsaved at %q", n.story(), a.SavedAt)
	}
}

func TestSomebodyElsePushes(t *testing.T) {
	n := one(t, nil, good)
	n.until(func() bool { return n.hub.PRs() == 1 })
	n.remote.PushAs(runnertest.Branch("WL-1"), runnertest.Commit{Msg: "A person's", Files: map[string]string{"p.txt": "p"}})
	n.play2()
	a := n.attempt("WL-1")
	if a.ParkReason != model.ParkTaken || len(n.hub.Merges()) != 0 || n.remote.Files(a.Branch)["p.txt"] != "p" {
		t.Errorf("it came to\n%s", n.story())
	}
}

// TestConflict lands somebody else's change of the same file, so that a
// machine cannot rebase the task's.
func TestConflict(t *testing.T) {
	n := one(t, nil, nil)
	n.boxes.Script = func(spec runner.Spec) runnertest.Script {
		s := good(spec)
		if spec.Agent.Purpose == model.AgentRebase {
			s.Last = func(dir string) {
				runnertest.Move(dir, n.remote)
				runnertest.Write(dir, "same.txt", "both")
				runnertest.CommitAll(dir, "Resolve")
			}
			return s
		}
		s.Last = func(dir string) {
			runnertest.Write(dir, "same.txt", "mine")
			runnertest.CommitAll(dir, "Mine")
		}
		return s
	}
	n.until(func() bool { return n.hub.PRs() == 1 })
	n.remote.Land(runnertest.Commit{Msg: "Theirs", Files: map[string]string{"same.txt": "theirs"}})
	n.play2()
	a := n.attempt("WL-1")
	if a.State != model.AttemptLanded || len(a.Agents) != 2 || a.Agents[1].Purpose != model.AgentRebase || n.remote.Files(a.Branch)["same.txt"] != "both" {
		t.Errorf("it came to\n%s", n.story())
	}
	if err := n.clean(); err != nil {
		t.Error(err)
	}
}

// TestDoubtsNeedAPerson parks a change its agent is not sure about, with the
// agent's words, though a later agent had none.
func TestDoubtsNeedAPerson(t *testing.T) {
	n := one(t, nil, func(spec runner.Spec) runnertest.Script {
		s := good(spec)
		if spec.Agent.Purpose == model.AgentBuild {
			s.Result = &runner.Result{Outcome: model.AgentDone, Title: "Do it", Note: "I guessed the unit."}
		} else {
			s.Last = func(dir string) {
				runnertest.Write(dir, "r.txt", "r")
				runnertest.CommitAll(dir, "Repair")
			}
		}
		return s
	})
	n.hub.Checks = func(h runnertest.Head) run.Check {
		if h.Nth == 1 {
			return run.Check{Conclusion: "failure", Log: "no"}
		}
		return run.Check{}
	}
	n.play()
	a := n.attempt("WL-1")
	if a.ParkReason != model.ParkReview || !strings.Contains(a.Note, "I guessed the unit.") || len(n.hub.Merges()) != 0 {
		t.Errorf("it came to\n%s\nnote: %s", n.story(), a.Note)
	}
}

// TestSlowExportHoldsNobodyUp lets the last export of one task hang while a
// second task has to go on and the server has to hear from the runner.
func TestSlowExportHoldsNobodyUp(t *testing.T) {
	n := newNight(t, runnertest.Limits(), good, "WL-1", "WL-2")
	hang := make(chan struct{})
	var hung atomic.Bool
	n.cfg.Launcher = &slowLauncher{Launcher: n.boxes, export: func(ctx context.Context) error {
		if hung.Swap(true) {
			return nil
		}
		select {
		case <-hang:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	n.cfg.Parallel, n.cfg.SaveEvery = 3, time.Hour // no copy of a living agent is cut off instead
	n.start()
	for range 400 {
		if _, _, err := n.pass(); err != nil {
			t.Fatal(err)
		}
		_ = n.clock.Sleep(t.Context(), n.cfg.Interval)
		time.Sleep(time.Millisecond) // the jobs run beside the pass
		if n.attempt("WL-2").State == model.AttemptLanded || n.attempt("WL-1").State == model.AttemptLanded {
			break
		}
	}
	seen := *n.server.Record().RunnerSeenAt
	if a, b := n.attempt("WL-1").State, n.attempt("WL-2").State; (a == model.AttemptLanded) == (b == model.AttemptLanded) || n.clock.Now().Sub(seen) > 2*time.Minute {
		t.Errorf("one export hangs, and it came to\n%s", n.story())
	}
	close(hang)
	n.r.Halt()
	if _, _, err := n.pass(); err != nil {
		t.Fatal(err)
	}
	n.r.Close()
	n.r = nil
	if p := n.calls.Problems(); len(p) > 0 {
		t.Error(p)
	}
}

// TestFirstWordsOfARunThatEnded are not lost when the time or a person has
// ended the run before the runner could say them.
func TestFirstWordsOfARunThatEnded(t *testing.T) {
	for what, end := range map[string]func(*night){
		"its time is up":    func(n *night) { n.server.Change(func(r *model.Run) { r.Limits.ExpiresAt = n.clock.Now() }) },
		"a person stops it": func(n *night) { n.server.Stop() },
	} {
		for _, fault := range []runnertest.Fault{runnertest.None, runnertest.Kill, runnertest.LoseReply, runnertest.Fail} {
			ended, broke := false, false
			var n *night
			n = orderedInPush(t, false, func(_ int, name string) runnertest.Fault {
				if name == "github.Yes" && !ended {
					if len(n.hub.Merges()) == 0 {
						return runnertest.Fail // until it has merged
					}
					ended = true
					end(n)
				}
				if name == "server.EndRun" && !broke {
					broke = true
					return fault
				}
				return runnertest.None
			})
			n.play()
			if note := n.server.Record().EndNote; !n.told() || strings.Count(note, "may not have seen that push") != 1 {
				t.Errorf("%s, fault %d: the run's note is %q\n%s", what, fault, note, n.story())
			}
		}
	}
}
