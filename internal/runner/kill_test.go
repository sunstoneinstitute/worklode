package runner_test

import (
	"fmt"
	"math/rand/v2"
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

// stories are whole nights in which something goes wrong. Each has one right
// outcome, whatever happens to the runner on the way.
var stories = map[string]func(testing.TB) *night{
	// One task, from ready to deployed. Its first agent crashes, and the
	// second one's change fails a check and is repaired.
	"crash and repair": func(t testing.TB) *night {
		n := newNight(t, runnertest.Limits(), func(spec runner.Spec) runnertest.Script {
			s := runnertest.Script{Takes: 7 * time.Minute, Spends: 1_500_000}
			switch spec.Agent.Purpose {
			case model.AgentBuild:
				s.First = func(dir string) {
					runnertest.Write(dir, "a.txt", "one")
					runnertest.CommitAll(dir, "Start")
				}
				s.Last = func(dir string) { runnertest.Write(dir, "b.txt", "not committed") }
			case model.AgentResume:
				s.Last = func(dir string) { runnertest.CommitAll(dir, "Finish") }
				s.Result = done("Fix the thing")
			default:
				s.Last = func(dir string) {
					runnertest.Write(dir, "a.txt", "two")
					runnertest.CommitAll(dir, "Repair")
				}
				s.Result = done("Fix the thing")
			}
			return s
		}, "WL-1")
		n.hub.Checks = func(h runnertest.Head) run.Check {
			if h.Nth == 1 {
				return run.Check{Conclusion: "failure", Log: "a.txt is wrong"}
			}
			return run.Check{}
		}
		n.hub.CheckTime, n.hub.DeployTime = 3*time.Minute, 3*time.Minute
		return n
	},
	// Two tasks beside each other through a merge queue. One check has to be
	// repeated, one agent leaves files behind, and the third task is blocked.
	"queue": func(t testing.TB) *night {
		n := newNight(t, runnertest.Limits(), func(spec runner.Spec) runnertest.Script {
			s := good(spec)
			s.Takes = 6 * time.Minute
			switch spec.Task {
			case "WL-2":
				last := s.Last
				s.Last = func(dir string) { last(dir); runnertest.Write(dir, "scratch.txt", "left behind") }
			case "WL-3":
				s.Result = &runner.Result{Outcome: model.AgentBlocked, Note: "The task contradicts itself."}
			}
			return s
		}, "WL-1", "WL-2", "WL-3")
		n.hub.Queue = true
		n.hub.CheckTime, n.hub.QueueTime, n.hub.DeployTime = 3*time.Minute, 4*time.Minute, 2*time.Minute
		n.hub.Checks = func(h runnertest.Head) run.Check {
			if h.Branch == runnertest.Branch("WL-1") && h.Attempt == 1 {
				return run.Check{Conclusion: "failure", Log: "flaky"}
			}
			return run.Check{}
		}
		return n
	},
	// The deploy fails once. A second repeat waits ten minutes, and a runner that
	// dies every few minutes never gets there.
	"failed deploy": func(t testing.TB) *night {
		n := newNight(t, runnertest.Limits(), good, "WL-1")
		n.hub.CheckTime, n.hub.DeployTime = 3*time.Minute, 3*time.Minute
		n.hub.Deploys = func(_ string, try int) run.DeployState {
			if try == 1 {
				return run.DeployFailed
			}
			return run.DeployConfirmed
		}
		return n
	},
}

func TestStoriesEndWell(t *testing.T) {
	n := stories["crash and repair"](t)
	n.play()
	if err := n.clean(); err != nil {
		t.Errorf("%v\n%s", err, n.story())
	}
	a := n.attempt("WL-1")
	if a.State != model.AttemptLanded || a.Restarts != 1 || a.Repairs != 1 || n.server.Record().EndReason != model.RunEndIdle {
		t.Errorf("it came to\n%s", n.story())
	}
	if got := n.remote.Files(a.Branch); got["a.txt"] != "two" || got["b.txt"] != "not committed" {
		t.Errorf("the crashed agent's work did not reach the change: %v", got)
	}
	if got := n.boxes.Specs()[2].Prompt; strings.TrimSpace(got) != "repair: a.txt is wrong" {
		t.Errorf("the repair was told %q", got)
	}

	n = stories["failed deploy"](t)
	n.play()
	if err := n.clean(); err != nil {
		t.Errorf("%v\n%s", err, n.story())
	}
	if a := n.attempt("WL-1"); a.State != model.AttemptLanded || n.hub.Redeploys() != 1 {
		t.Errorf("after %d repeats it came to\n%s", n.hub.Redeploys(), n.story())
	}

	n = stories["queue"](t)
	n.play()
	if err := n.clean(); err != nil {
		t.Errorf("%v\n%s", err, n.story())
	}
	if a, b, c := n.attempt("WL-1"), n.attempt("WL-2"), n.attempt("WL-3"); a.State != model.AttemptLanded || a.Reruns != 1 ||
		b.State != model.AttemptLanded || !strings.Contains(b.SavedAt, "worklode/saved/") ||
		c.ParkReason != model.ParkBlocked || c.Note != "The task contradicts itself." || c.SavedAt == "" {
		t.Errorf("it came to\n%s", n.story())
	}
}

// TestOneFaultAnywhere plays every story again for every single call the
// runner makes and every write of its state. Right after it, the runner is
// killed and a new one started, or the answer is lost, or the call never
// arrives. The night must come to the same end, with nothing done twice.
func TestOneFaultAnywhere(t *testing.T) {
	for name, story := range stories {
		plain := story(t)
		plain.play()
		want, total := plain.outcome(), len(plain.calls.Names())
		for fault, what := range map[runnertest.Fault]string{
			runnertest.Kill: "killed", runnertest.LoseReply: "answer lost", runnertest.Fail: "call failed",
		} {
			t.Run(name+"/"+what, func(t *testing.T) {
				t.Logf("%d calls", total)
				each(t, total, func(k int) error {
					n := story(t)
					n.calls.Fault = func(i int, name string) runnertest.Fault {
						if i != k || (name == "state" && fault != runnertest.Kill) {
							return runnertest.None
						}
						return fault
					}
					n.play()
					return n.compare(want, n.outcome(), fmt.Sprintf("%s at call %d, %s", what, k, plain.calls.Names()[k-1]))
				})
			})
		}
	}
}

// TestManyFaults has the runner die, and calls fail, again and again in one
// night, at places a seed picks. So much trouble changes the way there: an
// agent is counted as lost to an outage, or a check is repeated once more.
// Where the night ends must not change.
func TestManyFaults(t *testing.T) {
	seeds := 300
	if testing.Short() {
		seeds = 30
	}
	for name, story := range stories {
		plain := story(t)
		plain.play()
		want := plain.ending()
		t.Run(name, func(t *testing.T) {
			each(t, seeds, func(seed int) error {
				n := story(t)
				rnd := rand.New(rand.NewPCG(uint64(seed), 1))
				n.calls.Fault = func(_ int, name string) runnertest.Fault {
					switch x := rnd.IntN(100); {
					case x < 4:
						return runnertest.Kill
					case name == "state":
					case x < 7:
						return runnertest.LoseReply
					case x < 10:
						return runnertest.Fail
					}
					return runnertest.None
				}
				n.play()
				return n.compare(want, n.ending(), fmt.Sprintf("seed %d", seed))
			})
		})
	}
}

// compare says how a disturbed night differs from the undisturbed one.
func (n *night) compare(want, got []string, what string) error {
	if err := n.clean(); err != nil {
		return fmt.Errorf("%s: %w\n%s", what, err, n.story())
	}
	if !slices.Equal(got, want) {
		only := func(a, b []string) string {
			return strings.Join(slices.DeleteFunc(slices.Clone(a), func(l string) bool { return slices.Contains(b, l) }), "\n")
		}
		return fmt.Errorf("%s: it came to\n%s\nnot to\n%s\n%s", what, only(got, want), only(want, got), n.story())
	}
	return nil
}

// each runs fn for 1 to total, a few at a time, and stops at the third failure.
func each(t *testing.T, total int, fn func(int) error) {
	t.Helper()
	var wg sync.WaitGroup
	var mu sync.Mutex
	failed := 0
	todo := make(chan int)
	for range 3 {
		wg.Go(func() {
			for i := range todo {
				err := fn(i)
				mu.Lock()
				if err != nil {
					failed++
					t.Error(err)
				}
				mu.Unlock()
			}
		})
	}
	for i := 1; i <= total; i++ {
		mu.Lock()
		enough := failed >= 3
		mu.Unlock()
		if enough {
			break
		}
		todo <- i
	}
	close(todo)
	wg.Wait()
}
