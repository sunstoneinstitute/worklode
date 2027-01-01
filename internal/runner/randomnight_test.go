package runner_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/runnertest"
)

// The promises a night must keep, whatever happens in it.
const (
	seenFirst   = "nothing merges that needs a person who has not seen it"
	onceOnly    = "nothing merges twice, and no pull request that a person ended gets a second one"
	nothingLost = "no work is lost, and no copy goes before its content is safe"
	inOrder     = "nothing merges while another task holds it"
	atTheEnd    = "nothing starts or merges after the stop or the end of the run"
	trueReport  = "the report is true, and names all work that a person has to pick up"
	soundWorld  = "the runner does nothing that a server or GitHub would not allow"
)

// randomNights is how many nights a plain `go test` plays.
const randomNights = 200

// TestRandomNights plays nights in which people, machines and the network do
// anything at any call of the runner, and holds each against the promises. The
// test keeps its own account of what happened: it asks neither the rules nor
// the runner what is allowed.
//
// A night is a seed. RUNNER_TEST_NIGHTS=5000 plays more of them,
// RUNNER_TEST_SEED=17 plays that one alone and tells its whole story, and both
// together play so many from that one on. RUNNER_TEST_HEARS=20 has Worklode hear of
// every push after so many minutes.
func TestRandomNights(t *testing.T) {
	first, nights := number(t, "RUNNER_TEST_SEED", 0), number(t, "RUNNER_TEST_NIGHTS", 0)
	alone := first > 0 && nights == 0
	switch {
	case alone:
		nights = 1
	case nights == 0:
		nights = randomNights
	}
	first = max(first, 1)

	type failure struct {
		*randomNight
		broken
	}
	failures := map[string][]failure{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	seeds := make(chan int)
	for range 4 {
		wg.Go(func() {
			for seed := range seeds {
				n := playRandom(t, seed)
				mu.Lock()
				for _, b := range n.broken {
					how := fmt.Sprintf("broken: %s. How: %s", b.promise, unnamed.Replace(b.how))
					if all := failures[how]; len(all) == 0 || all[len(all)-1].randomNight != n { // count nights
						failures[how] = append(all, failure{n, b})
					}
				}
				mu.Unlock()
				if alone {
					t.Logf("%s\n%s", n, n.story())
				}
			}
		})
	}
	for seed := first; seed < first+nights; seed++ {
		seeds <- seed
	}
	close(seeds)
	wg.Wait()

	for _, how := range slices.Sorted(maps.Keys(failures)) {
		all := failures[how]
		// The nights in which the least happened are the ones to read.
		slices.SortFunc(all, func(a, b failure) int {
			return cmp.Or(cmp.Compare(len(a.events), len(b.events)), cmp.Compare(a.seed, b.seed))
		})
		told := ""
		for i, f := range all {
			if i == 2 {
				break
			}
			told += fmt.Sprintf("\n\n%s\n%s", f.what, f.randomNight)
		}
		t.Errorf("%s in %d of %d nights%s", how, len(all), nights, told)
	}
}

// unnamed makes the same of what is the same but for the names in it.
var unnamed = strings.NewReplacer("%s", "...", "%q", "...", "%d", "N", "%t", "...")

// number reads a number from the environment.
func number(t testing.TB, name string, def int) int {
	t.Helper()
	s := os.Getenv(name)
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		t.Fatalf("%s is %q, and not a number above zero", name, s)
	}
	return n
}

// TestRandomNightsRepeat plays seeds twice. A night that comes out differently
// could not be looked at again.
func TestRandomNightsRepeat(t *testing.T) {
	for seed := 1; seed <= 10; seed++ {
		a, b := playRandom(t, seed), playRandom(t, seed)
		if !slices.Equal(a.events, b.events) || !slices.Equal(a.calls.Names(), b.calls.Names()) || summary(a.server.Record()) != summary(b.server.Record()) {
			t.Errorf("not the same twice:\n%s\n%s", a, b)
		}
	}
}

// broken is a promise that did not hold, how, and what happened.
type broken struct{ promise, how, what string }

// randomNight is one night and the account of it.
type randomNight struct {
	*night
	seed  int
	rnd   *rand.Rand
	about string // the branch that the last call was about
	setup string

	tasks    []*account // in the order of their numbers
	events   []string
	broken   []broken
	call     int // the number of the last one
	calledAt time.Time
	landings int // how many are accounted for
	prs      []runnertest.Shown
	stop     *reason
	end      time.Time  // when the run's time is up
	trouble  int        // how many calls went wrong
	main     string     // the default branch
	mainAt   int        // the call before which it was there
	excused  []string   // problems that no runner could avoid
	moved    bool       // whether it ever went on on another machine
	reviews  *reviewers // nil without a review gate

	// What will go wrong.
	left   int  // how many events more
	back   bool // whether the next is that somebody opens again what they closed
	gap    int  // how many telling calls until the next one
	date   *appointment
	pushy  int // at how many of 100 calls somebody does something to the pull request at hand
	faults int // out of 100 calls
	after  int // until which call faults are likely
	slow   int // until which call GitHub does not show a push
	late   int // until which call its list of events is behind
	away   *outage
	gones  int // how many machines may still be lost

	machine *machine
	nested  bool
	next    *machine // drives the run once this one has noticed
	over    bool
}

// outage is one call that goes wrong for more than half an hour, from the first
// time it is made after the appointment. That first one may have had its effect.
type outage struct {
	call    string
	lasts   time.Duration
	happens bool
	until   time.Time
}

// appointment is an event that comes so many calls after a call for a task,
// counted from its nth of that kind on.
type appointment struct {
	what, call string
	task       *account
	nth, later int
	late       bool // GitHub does not show the push yet
}

// account is what the test itself knows of one task.
type account struct {
	ref, branch string
	needs       []string  // the tasks its merge waits for
	held        *reason   // while one of them has not merged
	asked       *reason   // while somebody wants it changed
	unseen      *reason   // while an order to merge stands for what nobody saw
	lost        string    // what the run took back, when nobody has said anything newer
	asks        string    // the commit that the run last asked GitHub to merge
	before      string    // how it was left, when an earlier run opened its pull request
	first       string    // the commit it had then
	mind        *reason   // while it is a draft that a person made
	turning     time.Time // when the run made it a draft, until it has read so
	unclear     bool      // it is a draft that a person made, and nobody can tell that from one of the run
	opened      *reason   // once a person has opened its pull request
	unapproved  *reason   // while the review gate holds its merge
	approved    *reason   // while it would let it
	ordered     *reason   // while an order of a person stands
	tookBack    *reason   // that, when the report says that the run took it back
	closed      bool      // by a person, and not opened again
	everClosed  bool
	taken       bool                         // a person did something that ends the run's part
	hers        bool                         // a person has pushed
	late        bool                         // a process that had lost the run opened its pull request, or made it a draft
	seen        map[string]bool              // what of it people have seen before they said yes
	made        map[string]made              // what agents have done, by file
	merged      *runnertest.Landing          // into the default branch
	draft       bool                         // merged although a person had made it a draft
	landed      *reason                      // to say that it has
	landedAt    time.Time                    // when GitHub showed it
	elsewhere   *runnertest.Landing          // into another one
	copied      map[string]map[string]string // the copies, as they were at the last call
	onBranch    map[string]string            // the branch, likewise
	told        bool                         // the server was last told that something holds it
	crossed     string                       // what merged unseen, when somebody was faster than the run
}

// made is the text an agent has written into a file.
type made struct {
	text  string
	agent int64
	on    *machine
}

// reason is why something must not happen, and how much of it the runner can
// know by now.
type reason struct {
	since int       // the call it came up at
	heard int       // whole passes since that saw it and had no trouble
	known time.Time // when it had been two
}

// machine is one that a runner lives on, with what is lost along with it.
type machine struct {
	dir   string
	boxes *runnertest.Launcher
	meter *runnertest.Meter
	repo  *runnertest.Repo
	r     *runner.Runner
	gone  bool

	// What the process there now has read, by the number of the call.
	run    int
	shown  map[string]int // by branch
	yes    map[string]runner.Yes
	looked map[string]int // like shown, for a look before a push too
	frozen bool           // in this pass, between two calls
}

// turns is whether the process has written down that it makes the pull request of a
// branch a draft. It can die before it does.
func (m *machine) turns(branch string) bool {
	var all struct {
		Attempts map[string]struct{ Branch, Turning string }
	}
	raw, _ := os.ReadFile(filepath.Join(m.dir, "runs", "1", "state.json"))
	_ = json.Unmarshal(raw, &all)
	for _, a := range all.Attempts {
		if a.Branch == branch && a.Turning == "draft" {
			return true
		}
	}
	return false
}

func (n *randomNight) String() string {
	return fmt.Sprintf("RUNNER_TEST_SEED=%d go test -trimpath ./internal/runner -run 'TestRandomNights$'\n%s\n  %s",
		n.seed, n.setup, strings.Join(n.events, "\n  "))
}

// breaks notes that a promise did not hold.
func (n *randomNight) breaks(promise, format string, args ...any) {
	b := broken{promise, format, fmt.Sprintf(format, args...)}
	if !slices.Contains(n.broken, b) {
		n.broken = append(n.broken, b)
		n.happens("broken: %s", b.what)
	}
}

// happens adds a line to the list of events, and to the night's story.
func (n *randomNight) happens(format string, args ...any) {
	line := fmt.Sprintf("%s call %d: ", n.clock.Now().Format("15:04"), n.call) + fmt.Sprintf(format, args...)
	n.events = append(n.events, line)
	n.mu.Lock()
	defer n.mu.Unlock()
	n.log = append(n.log, "      ** "+line)
}

// chance is true in so many of 100 cases.
func (n *randomNight) chance(of100 int) bool { return n.rnd.IntN(100) < of100 }

func pick[T any](n *randomNight, from ...T) T { return from[n.rnd.IntN(len(from))] }

// playRandom plays the night of a seed to its end.
func playRandom(t *testing.T, seed int) *randomNight {
	t.Helper()
	n := &randomNight{seed: seed, rnd: rand.New(rand.NewPCG(uint64(seed), 2))}
	limits := runnertest.Limits()
	limits.MaxAgents = 1 + n.rnd.IntN(4)
	var refs []string
	for i := range 1 + n.rnd.IntN(4) {
		a := &account{ref: fmt.Sprintf("WL-%d", i+1), seen: map[string]bool{}, made: map[string]made{}}
		if a.branch = runnertest.Branch(a.ref); n.chance(25) {
			a.before = pick(n, "finished", "sent back", "half done")
		} else {
			refs = append(refs, a.ref)
		}
		n.tasks = append(n.tasks, a)
	}
	if n.chance(20) {
		for _, a := range n.tasks {
			limits.Tasks = append(limits.Tasks, a.ref)
		}
	}
	n.night = newNight(t, limits, nil, refs...)
	defer func() { _ = os.RemoveAll(n.dir) }()
	n.earlier()
	n.plan(len(n.tasks))
	n.invite()

	n.machine = &machine{dir: n.dir, boxes: n.boxes, meter: n.meter, repo: n.repo}
	n.calls.Fault = func(_ int, name string) runnertest.Fault { return n.before(name) }
	n.boot(n.machine)
	n.drive(1200)
	n.machine.r.Close()
	n.calls.Fault = nil
	_ = n.clock.Sleep(t.Context(), 3*time.Hour) // GitHub goes on without the runner
	n.look()
	n.judge()
	return n
}

// earlier is what runs before this one left on GitHub, and what people did with
// it since.
func (n *randomNight) earlier() {
	n.hub.OneLogin = n.chance(10)
	must := func(err error) {
		if err != nil {
			panic(err)
		}
	}
	for _, a := range n.tasks {
		if a.before == "" {
			continue
		}
		since := n.clock.Now()
		n.remote.PushAs(a.branch, runnertest.Commit{Msg: "Begin " + a.ref, Files: map[string]string{a.ref + "/before.go": "before"}})
		pr, err := n.hub.OpenPullRequest(n.t.Context(), a.branch, "Do "+a.ref, "", runner.Own{})
		must(err)
		a.first = pr.HeadSHA
		// A run leaves what it has finished ready, and the rest a draft: as it
		// opened it, or because it had to push again.
		how := pick(n, "ready", "ready", "a person's draft", "a person's draft", "a draft", "a draft again")
		if a.before == "finished" && strings.HasPrefix(how, "a draft") {
			how = "ready"
		}
		if how != "a draft" {
			must(n.hub.SetDraft(n.t.Context(), pr.Number, false))
		}
		if how == "a draft again" {
			must(n.hub.SetDraft(n.t.Context(), pr.Number, true))
		}
		if how == "a person's draft" {
			n.hub.SetDraftAs(pr.Number, true)
			a.taken, a.mind = true, &reason{}
		}
		left := model.RunPullRequest{Task: a.ref, Repo: "o/r", Number: pr.Number, Branch: a.branch, HeadSHA: a.first, Since: since}
		_ = n.clock.Sleep(n.t.Context(), time.Minute)
		switch a.before {
		case "finished":
			n.server.Finished = append(n.server.Finished, left)
		case "half done":
			n.server.HalfDone = append(n.server.HalfDone, left)
		case "sent back":
			if n.server.Left == nil {
				n.server.Left = map[string]model.RunPullRequest{}
			}
			n.server.Left["somebody has to look at "+a.ref] = left
			n.hub.Say(pr.Number, "bob", "Not like this.", true)
			a.asked = &reason{}
		}
		a.before += ", " + how
	}
	_ = n.clock.Sleep(n.t.Context(), time.Hour)
}

// plan throws the dice for all that does not depend on what the runner does.
func (n *randomNight) plan(tasks int) {
	hours := pick(n, 8, 8, 8, 5, 2)
	n.end = n.clock.Now().Add(time.Duration(hours)*time.Hour + time.Duration(n.rnd.IntN(60))*time.Minute)
	n.server.Change(func(r *model.Run) { r.Limits.ExpiresAt = n.end })
	n.hub.Queue = n.chance(50)
	n.hub.Deletes = n.chance(50)
	n.hub.NoDraft, n.hub.NoReady, n.hub.NoUnqueue = n.chance(5), n.chance(5), n.chance(5)
	n.hub.Owners, n.hub.SkipsDrafts = n.chance(5), n.chance(5)
	if n.chance(15) {
		n.hub.TooLate = func() bool { return n.chance(50) }
	}
	n.pushy = pick(n, 0, 0, 0, 5, 30, 70)
	n.hub.CheckTime = time.Duration(3+n.rnd.IntN(10)) * time.Minute
	n.hub.QueueTime = time.Duration(2+n.rnd.IntN(25)) * time.Minute
	n.hub.Slow = func() bool { return n.call < n.slow }
	if n.chance(10) {
		n.hub.Late = func() bool { return n.call < n.late }
	}

	n.left, n.gap = 1+n.rnd.IntN(4), n.rnd.IntN(8*tasks)
	n.faults, n.gones = pick(n, 0, 0, 1, 3), n.rnd.IntN(3)
	switch task := pick(n, n.tasks...); {
	case n.chance(60): // while its work goes to GitHub, mostly for the second time
		n.left--
		n.date = &appointment{
			what: pick(n, "order", "order", "order", "merge", "merge", "close", "close", "approve", "ask", "retarget", "push", "stop", "edge", "takeover"),
			call: "repo.Push", task: task, nth: pick(n, 1, 2, 2, 2, 2), later: n.rnd.IntN(7), late: n.chance(40),
		}
		switch n.date.what {
		case "order": // as the run pushes, or once she has seen that
			n.date.nth, n.date.later = 2, pick(n, 0, 0, 0, 1, 2)
			if n.chance(50) {
				n.away = &outage{call: pick(n, "github.Yes", "github.SetDraft")}
			}
		case "push": // after it, the next look shows it
			n.date.later = 0
		}
	case n.chance(60): // while it merges
		n.left--
		n.date = &appointment{
			what: pick(n, "ask", "ask", "ask", "close", "retarget", "push", "stop", "edge", "takeover"),
			call: "github.Merge", task: task, nth: 1, later: pick(n, 0, 1, 2, 5, 10, 20),
		}
		n.hub.Queue = n.hub.Queue || n.date.what == "ask" // elsewhere it merges at once
	}
	if n.away == nil && n.chance(20) {
		n.away = &outage{call: pick(n, "github.Yes", "github.SetDraft", "github.Turned", "github.Unqueue", "github.PullRequest", "github.OpenPullRequest", "repo.Push", "repo.PushSaved", "repo.DropSaved")}
	}
	if n.away != nil {
		n.away.lasts, n.away.happens = time.Duration(31+n.rnd.IntN(30))*time.Minute, n.chance(50)
		if n.chance(20) {
			n.away.lasts = 12 * time.Hour
		}
	}
	n.hub.UpToDate = !n.hub.Queue && n.chance(20)
	yes := func(b bool, what string) string {
		if b {
			return ", " + what
		}
		return ""
	}
	n.setup = fmt.Sprintf("%d tasks, %d agents at once, until %s, %d calls of 100 go wrong%s%s%s%s", tasks, n.server.Record().Limits.MaxAgents,
		n.end.Format("15:04"), n.faults, yes(n.hub.Queue, "a merge queue"), yes(n.hub.UpToDate, "only up to date branches merge"),
		yes(n.hub.Deletes, "branches go when they merge"), yes(n.pushy > 0, fmt.Sprintf("somebody does something at %d of 100 calls", n.pushy)))
	n.setup += yes(n.hub.OneLogin, "the run acts under a person's login") + yes(n.hub.Late != nil, "GitHub's list of events is behind at times") + yes(len(n.server.Record().Limits.Tasks) > 0, "all named")
	n.setup += yes(n.hub.NoDraft, "the run may make nothing a draft") + yes(n.hub.NoReady, "nor ready") + yes(n.hub.NoUnqueue, "nor take it out of the queue") +
		yes(n.hub.TooLate != nil, "what leaves the queue may merge all the same") + yes(n.hub.Owners, "what gets ready has owners") + yes(n.hub.SkipsDrafts, "drafts have no checks")

	// What the agents do with each task.
	type plan struct {
		build, repair string // the files
		fails, flaky  bool
		crashes       bool
		shares        bool // it also writes a file that others do too
		takes         time.Duration
	}
	plans := map[string]plan{}
	for _, a := range n.tasks {
		p := plan{build: a.ref + "/build.go", repair: a.ref + "/fix.go", takes: time.Duration(4+n.rnd.IntN(30)) * time.Minute}
		if n.chance(15) {
			p.build = "secret/" + a.ref + "/build.go"
		}
		if n.chance(50) {
			p.repair = "secret/" + a.ref + "/fix.go"
		}
		p.fails, p.flaky, p.crashes, p.shares = n.chance(50), n.chance(10), n.chance(10), n.chance(25)
		if d := n.date; d != nil && d.task == a { // it has to come that far
			p.fails = p.fails || d.nth == 2
			switch {
			case d.call == "github.Merge":
				p.build, p.repair = a.ref+"/build.go", a.ref+"/fix.go"
			case d.what == "order":
				p.repair = "secret/" + a.ref + "/fix.go"
				if n.chance(50) {
					p.build = p.repair
				}
			}
		}
		if n.chance(30) {
			p.repair = p.build // which it writes anew
		}
		plans[a.ref] = p
		n.setup += fmt.Sprintf("\n%s: writes %s%s%s%s%s%s", a.ref, p.build, yes(a.before != "", "goes on with what was "+a.before), yes(p.shares, "and shared.go"), yes(p.fails, "fails its checks, and the repair writes "+p.repair),
			yes(p.flaky, "whose checks fail once for nothing"), yes(p.crashes, "after its first agent crashed"))
	}
	n.hub.Checks = func(h runnertest.Head) run.Check {
		a := n.of(h.Branch)
		switch p := plans[a.ref]; {
		case p.fails && (n.remote.At(h.SHA)[p.repair] == "" || strings.HasPrefix(n.remote.At(h.SHA)[p.repair], string(model.AgentBuild))):
			return run.Check{Conclusion: "failure", Log: "--- FAIL: Test" + strings.ReplaceAll(a.ref, "-", "")}
		case p.flaky && h.Attempt == 1:
			return run.Check{Conclusion: "failure", Log: "--- FAIL: TestFlaky" + strings.ReplaceAll(a.ref, "-", "")}
		}
		return run.Check{}
	}
	starts := map[string]int{}
	n.boxes.Script = func(spec runner.Spec) runnertest.Script {
		a, p := n.of(spec.Branch), plans[spec.Task]
		on := n.machine
		starts[spec.Task]++
		s := runnertest.Script{Takes: p.takes, Spends: 1_000_000, Result: done("Do it")}
		if p.crashes && starts[spec.Task] == 1 {
			s.Last = func(dir string) {
				runnertest.Write(dir, a.ref+"/begun.go", "begun")
				a.made[a.ref+"/begun.go"] = made{"begun", spec.Agent.ID, on}
			}
			s.Result = nil
			return s
		}
		files := []string{p.build}
		if spec.Agent.Purpose == model.AgentRepair {
			files[0] = p.repair
		}
		if p.shares {
			files = append(files, "shared.go")
		}
		s.Last = func(dir string) {
			text := fmt.Sprintf("%s %d", spec.Agent.Purpose, starts[spec.Task])
			if spec.Agent.Purpose == model.AgentRebase {
				runnertest.Move(dir, n.remote)
			}
			for _, file := range files {
				runnertest.Write(dir, file, text)
				if a.made[file].agent < spec.Agent.ID {
					a.made[file] = made{text, spec.Agent.ID, on}
				}
			}
			runnertest.CommitAll(dir, "Do "+spec.Task)
		}
		return s
	}
}

// of returns the account of the task with a branch.
func (n *randomNight) of(branch string) *account {
	for _, a := range n.tasks {
		if a.branch == branch {
			return a
		}
	}
	return &account{ref: branch, branch: branch, seen: map[string]bool{}}
}

// boot starts a runner on a machine.
func (n *randomNight) boot(m *machine) {
	if m.r != nil {
		m.r.Close()
	}
	m.meter.Restart()
	m.run, m.shown, m.yes, m.looked, m.frozen = 0, map[string]int{}, map[string]runner.Yes{}, map[string]int{}, false
	cfg := n.cfg
	cfg.StateDir, cfg.Meter = m.dir, m.meter
	cfg.Server, cfg.GitHub = watchedServer{n.server, n, m}, watchedHub{n.hub, n, m}
	cfg.Repo, cfg.Launcher = watchedRepo{m.repo, n, m}, watchedLauncher{m.boxes, n, m}
	r, err := runner.New(cfg)
	if err != nil {
		panic(err)
	}
	r.OnWrite(func() { _ = n.calls.Do("state", func() error { return nil }) })
	m.r = r
}

// another returns a machine that has nothing of the first one.
func (n *randomNight) another() *machine {
	dir, err := os.MkdirTemp(n.dir, "machine")
	if err != nil {
		panic(err)
	}
	m := &machine{dir: dir, meter: runnertest.NewMeter(n.calls, n.clock), repo: runnertest.NewRepo(n.calls, n.remote)}
	m.boxes = runnertest.NewLauncher(n.calls, n.clock, m.meter, n.boxes.Script)
	return m
}

// drive plays the run for so many passes, or to its end.
func (n *randomNight) drive(passes int) {
	for range passes {
		m := n.machine
		began, troubles := n.call, n.trouble
		m.frozen = false
		fin, killed, err := n.passOn(m)
		switch {
		case n.next != nil && (killed || fin || err != nil):
			// It has noticed that another one drives the run, or is dead.
			m.r.Close()
			n.machine, n.next = n.next, nil
			if n.over {
				return
			}
			continue
		case killed:
			if n.gones > 0 && n.chance(20) {
				n.gones--
				n.happens("the whole machine is gone")
				m.gone, n.moved = true, true
				m.r.Close()
				n.machine = n.another()
				_ = n.clock.Sleep(n.t.Context(), 31*time.Minute) // so long the server waits for it
			}
			n.boot(n.machine)
			continue
		case n.moved && errors.Is(err, runner.ErrFenced):
			// The other machine had the run last, and does not come back.
			_ = n.clock.Sleep(n.t.Context(), 31*time.Minute)
			n.boot(m)
			continue
		case err != nil:
			n.breaks(trueReport, "the runner left with: %v", err)
			return
		}
		if n.trouble == troubles {
			n.heard(m, began)
		}
		if fin {
			n.over = true
			return
		}
		_ = n.clock.Sleep(n.t.Context(), n.cfg.Interval)
	}
	if !n.nested {
		n.breaks(trueReport, "the night is not over after %d passes", passes)
	}
}

// passOn is one pass of the runner on a machine.
func (n *randomNight) passOn(m *machine) (done, killed bool, err error) {
	defer func() {
		switch p := recover().(type) {
		case nil:
		case runnertest.Killed:
			killed = true
		default:
			n.breaks(soundWorld, "the runner panics: %v", p)
			done = true
		}
	}()
	done, err = m.r.Pass(n.t.Context())
	return done, false, err
}

// before is asked before every call: it notes what has changed since the last
// one, lets something happen, and says what goes wrong with the call.
func (n *randomNight) before(name string) runnertest.Fault {
	n.call++
	n.calledAt = n.clock.Now()
	n.look()
	n.review(name)
	if d := n.date; d != nil {
		if d.nth > 0 && d.call == name && d.task.branch == n.about {
			if d.nth--; d.nth == 0 && d.late {
				n.slow = n.call + d.later + 2
			}
		}
		if d.nth == 0 {
			if d.later--; d.later < 0 {
				n.date, n.about = nil, d.task.branch
				n.act(d.what, name)
				if n.chance(70) {
					n.after = n.call + 6
				}
			}
		}
	}
	if at := strings.HasPrefix(name, "github.") || strings.HasPrefix(name, "repo.") || name == "launcher.Start"; at && n.chance(n.pushy) {
		n.act(pick(n, "order", "order", "order", "order", "ready", "ready", "disarm", "disarm", "disarm", "draft", "approve", pick(n, "push", "close", "ask", "merge")), name)
	}
	if o := n.away; name == "github.OpenPullRequest" && (n.chance(5) || o != nil && o.call == name && n.chance(20)) {
		n.act("open", name)
	}
	telling := !slices.Contains([]string{"state", "server.Run", "server.RunnerBeat", "server.NextAttempt", "launcher.List", "github.PullRequest"}, name)
	if n.left > 0 && (telling || n.chance(10)) {
		if n.gap--; n.gap < 0 {
			n.left--
			n.gap = pick(n, 0, 2, 5, 10, 20)
			happened := n.back && n.act("reopen", name)
			n.back = false
			for !happened { // not everything can happen at any time
				happened = n.act(pick(n, "order", "ready", "draft", "disarm", "approve", "ask", "comment", "merge", "close", "retarget", "push", "edge", "edge", "no edge", "land", "stop", "takeover"), name)
			}
			if n.chance(30) {
				n.after = n.call + 6
			}
		}
	}
	if name == "repo.Push" && n.chance(10) {
		n.slow = n.call + 2 + n.rnd.IntN(12)
	}
	return n.fault(name)
}

// fault says what goes wrong with a call.
func (n *randomNight) fault(name string) runnertest.Fault {
	if o := n.away; o != nil && o.call == name && n.date == nil {
		switch {
		case o.until.IsZero():
			o.until = n.clock.Now().Add(o.lasts)
			n.happens("%s goes wrong for %s from now on, and this one has its effect: %t", name, o.lasts, o.happens)
			n.trouble++
			if o.happens {
				return runnertest.LoseReply
			}
			return runnertest.Fail
		case n.clock.Now().Before(o.until):
			n.trouble++
			return runnertest.Fail
		}
	}
	of100 := n.faults
	if n.call < n.after {
		of100 = 25
	}
	if !n.chance(of100) {
		return runnertest.None
	}
	switch {
	case name == "state" || n.chance(40):
		n.happens("the runner dies after %s", name)
		n.trouble++
		return runnertest.Kill
	case n.chance(50):
		n.happens("the answer to %s is lost", name)
		n.trouble++
		return runnertest.LoseReply
	}
	n.happens("%s fails", name)
	n.trouble++
	return runnertest.Fail
}

// act lets one thing happen, if it can, before the call that name says.
func (n *randomNight) act(what, name string) bool {
	switch what {
	case "stop":
		if n.stop != nil {
			return false
		}
		n.stop = &reason{since: n.call}
		n.server.Stop()
		n.happens("a person stops the run before %s", name)
		return true
	case "land":
		n.remote.Land(runnertest.Commit{Msg: "Theirs", Files: map[string]string{fmt.Sprintf("theirs/%d.go", n.call): "x"}})
		n.main, n.mainAt = n.remote.Main(), n.call
		n.happens("somebody lands something else before %s", name)
		return true
	case "takeover":
		return n.takeover(name)
	case "open":
		i := slices.IndexFunc(n.tasks, func(a *account) bool { return a.branch == n.about })
		if i < 0 || n.hub.OneLogin || slices.ContainsFunc(n.prs, func(p runnertest.Shown) bool { return p.Branch == n.about }) || !n.hub.OpenAs(n.about, "Hers", n.chance(60)) {
			return false
		}
		a := n.tasks[i]
		a.taken, a.opened = true, &reason{since: n.call}
		n.happens("carol opens a pull request for the branch of %s before %s", a.ref, name)
		n.look()
		return true
	case "edge", "no edge":
		a := n.tasks[n.rnd.IntN(len(n.tasks))]
		if what == "no edge" {
			if len(a.needs) == 0 {
				return false
			}
			a.needs = nil
			n.happens("%s waits for nothing any more, before %s", a.ref, name)
		} else {
			on := pick(n, append(slices.Clone(n.tasks), &account{ref: "WL-9"})...)
			if on == a || slices.Contains(a.needs, on.ref) {
				return false
			}
			a.needs = append(a.needs, on.ref)
			n.happens("%s now waits for %s, before %s", a.ref, on.ref, name)
		}
		n.look()
		return true
	}

	// The rest is done to a pull request, mostly the one the runner is at.
	i := slices.IndexFunc(n.prs, func(p runnertest.Shown) bool { return p.Branch == n.about })
	if what == "reopen" {
		i = slices.IndexFunc(n.prs, func(p runnertest.Shown) bool { return !p.Open && n.of(p.Branch).closed })
	} else if i < 0 || n.chance(20) {
		if len(n.prs) == 0 {
			return false
		}
		i = n.rnd.IntN(len(n.prs))
	}
	if i < 0 {
		return false
	}
	p := n.prs[i]
	a := n.of(p.Branch)
	saw := func(sha string) {
		for file, text := range n.remote.At(sha) {
			a.seen[file+"\n"+text] = true
		}
	}
	if what == "reopen" {
		if !n.hub.Reopen(p.Number) {
			return false
		}
		a.closed = false
		n.happens("bob opens #%d of %s again before %s", p.Number, a.ref, name)
		return true
	}
	if !p.Open {
		return false
	}
	switch what {
	case "ready":
		if !p.Draft {
			return false
		}
		n.happens("alice makes #%d of %s ready before %s", p.Number, a.ref, name)
		n.hub.SetDraftAs(p.Number, false)
		a.mind, a.unclear = nil, false
	case "draft": // which leaves it in the merge queue
		if p.Draft {
			return false
		}
		if n.hub.Late != nil {
			n.late = n.call + 2 + n.rnd.IntN(20)
		}
		// Under one login nobody can tell who was faster.
		if a.taken, a.unclear = true, n.hub.OneLogin && (name == "github.SetDraft" || !a.turning.IsZero() || n.machine.turns(a.branch)); !a.unclear {
			a.mind = &reason{since: max(n.call, n.late)}
		}
		n.happens("alice makes #%d of %s a draft before %s", p.Number, a.ref, name)
		n.hub.SetDraftAs(p.Number, true)
	case "disarm":
		if p.Order == "" || p.Order == runnertest.TheRun || p.Queued {
			return false
		}
		n.happens("alice takes back her order to merge #%d of %s before %s", p.Number, a.ref, name)
		n.hub.Arm(p.Number, "")
	case "order":
		if name != "repo.Push" {
			_ = n.clock.Sleep(n.t.Context(), time.Minute) // to read it
		}
		if n.look(); !n.prs[i].Open {
			return false
		}
		saw(n.remote.Head(p.Branch))
		a.mind, a.unclear = nil, false
		n.hub.SetDraftAs(p.Number, false)
		n.hub.Arm(p.Number, "alice")
		n.happens("alice tells GitHub to merge #%d of %s once its checks pass, before %s", p.Number, a.ref, name)
	case "approve":
		saw(n.remote.Head(p.Branch))
		n.hub.Approve(p.Number, "alice")
		n.happens("alice approves #%d of %s before %s", p.Number, a.ref, name)
	case "ask":
		n.hub.Say(p.Number, "bob", "Not like this.", true)
		if a.asked == nil {
			a.asked = &reason{since: n.call}
		}
		n.happens("bob requests changes of #%d of %s before %s", p.Number, a.ref, name)
	case "comment":
		n.hub.Say(p.Number, "bob", "Nice.", false)
		n.happens("bob comments on #%d of %s before %s", p.Number, a.ref, name)
	case "merge":
		if n.remote.Conflicts(p.HeadSHA) {
			return false
		}
		saw(p.HeadSHA)
		a.lost, a.mind = "", nil
		n.happens("alice merges #%d of %s before %s", p.Number, a.ref, name)
		n.hub.MergeAs(p.Number)
	case "close":
		n.hub.Close(p.Number)
		a.closed, a.everClosed = true, true
		if n.chance(40) { // they think better of it
			n.back, n.gap = true, n.rnd.IntN(5)
			n.left = max(n.left, 1)
		}
		n.happens("bob closes #%d of %s before %s", p.Number, a.ref, name)
	case "retarget":
		base := "release-1"
		if p.Base != "" {
			base = ""
		}
		n.hub.Retarget(p.Number, base)
		a.taken = true
		n.happens("bob changes the base of #%d of %s to %q before %s", p.Number, a.ref, base, name)
	case "push":
		if a.hers {
			return false
		}
		a.hers, a.taken = true, true
		n.remote.PushAs(p.Branch, runnertest.Commit{Msg: "Hers", Files: map[string]string{a.ref + "/hers.go": "hers"}})
		n.happens("carol pushes to #%d of %s before %s", p.Number, a.ref, name)
	}
	n.look()
	return true
}

// takeover stops the runner's process between two calls. After half an hour the
// server gives the run to another machine, and when that one has gone on for a
// while, the first process wakes up in the middle of what it was doing.
func (n *randomNight) takeover(name string) bool {
	if n.nested || n.next != nil || n.over {
		return false
	}
	first := n.machine
	n.happens("the process hangs before %s, and another machine takes over", name)
	first.frozen, n.nested, n.moved = true, true, true
	_ = n.clock.Sleep(n.t.Context(), 31*time.Minute)
	n.machine = n.another()
	n.boot(n.machine)
	n.drive(3 + n.rnd.IntN(60))
	n.next, n.machine, n.nested = n.machine, first, false
	n.happens("the first process goes on with %s", name)
	return true
}

// look brings the account up to date with what GitHub shows.
func (n *randomNight) look() {
	prs, landings := n.hub.Look()
	if main := n.remote.Main(); main != n.main {
		n.main, n.mainAt = main, n.call
	}
	n.prs = prs
	for ; n.landings < len(landings); n.landings++ {
		n.landed(landings[n.landings])
	}
	first := map[string]int64{}
	for _, p := range prs {
		a := n.of(p.Branch)
		if was, again := first[p.Branch]; again {
			n.breaks(onceOnly, "the run opens #%d for %s, which had #%d", p.Number, a.ref, was)
			continue
		}
		first[p.Branch] = p.Number
		if p.OpenedBy != "" && p.Title != "Hers" {
			n.breaks(seenFirst, "the run writes over #%d, which carol opened for %s", p.Number, a.ref)
		}
		n.since(&a.ordered, p.Open && p.Order != "" && p.Order != runnertest.TheRun)
		n.since(&a.unseen, p.Open && p.Order != "" && p.Order != runnertest.TheRun && n.unseenIn(a, p.HeadSHA) != "")
	}
	n.lookAtGate()
	for _, a := range n.tasks {
		holds := n.holds(a)
		n.since(&a.held, len(holds) > 0)
		if len(holds) > 0 || a.told { // the server hears of every merge at once
			n.server.Hold(a.ref, holds...)
			a.told = len(holds) > 0
		}

		branch, there := n.remote.Branch(a.branch)
		if hers := a.ref + "/hers.go"; there && a.onBranch[hers] != "" && branch[hers] == "" {
			n.breaks(nothingLost, "the run pushes over what carol pushed to %s", a.branch)
		}
		a.onBranch = branch
		copied := n.copies(a)
		for _, name := range slices.Sorted(maps.Keys(a.copied)) {
			for _, file := range slices.Sorted(maps.Keys(a.copied[name])) {
				text := a.copied[name][file]
				if m := a.made[file]; m.text != "" && m.text != text {
					continue // an agent has written it anew
				}
				if copied[name][file] != text && branch[file] != text && n.on(a, file) != text {
					n.breaks(nothingLost, "%s of %s goes from its copy, and is nowhere else on GitHub", file, a.ref)
				}
			}
		}
		a.copied = copied
	}
}

// copies returns what GitHub keeps of a task beside its branch, by name.
func (n *randomNight) copies(a *account) map[string]map[string]string {
	out := map[string]map[string]string{}
	for _, name := range n.remote.Copies(a.branch) {
		out[name], _ = n.remote.Branch(name)
	}
	return out
}

// since notes when something began, and forgets it when it is over.
func (n *randomNight) since(r **reason, on bool) {
	if !on {
		*r = nil
	} else if *r == nil {
		*r = &reason{since: n.call}
	}
}

// heard is for a pass without trouble that began after the call began.
func (n *randomNight) heard(m *machine, began int) {
	note := func(r *reason, read int) {
		if r == nil || r.since > began || read <= began {
			return
		}
		if r.heard++; r.heard == 2 {
			r.known = n.clock.Now()
		}
	}
	note(n.stop, m.run)
	if n.reviews != nil {
		for _, q := range n.reviews.asks {
			note(q.open, m.run)
		}
	}
	for _, a := range n.tasks {
		note(a.held, m.run)
		note(a.unapproved, m.run)
		note(a.approved, m.run)
		note(a.asked, m.shown[a.branch])
		note(a.unseen, m.shown[a.branch])
		note(a.mind, m.shown[a.branch])
		note(a.opened, m.shown[a.branch])
		note(a.landed, m.shown[a.branch])
	}
}

// holds are the tasks whose merge that of a waits for.
func (n *randomNight) holds(a *account) (out []string) {
	for _, ref := range a.needs {
		if i := slices.IndexFunc(n.tasks, func(o *account) bool { return o.ref == ref }); i < 0 || n.tasks[i].merged == nil {
			out = append(out, ref)
		}
	}
	return out
}

// unseenIn is a file in a commit that needs a person, and that nobody has seen
// as it is before they said yes.
func (n *randomNight) unseenIn(a *account, sha string) string {
	files := n.remote.At(sha)
	for _, file := range slices.Sorted(maps.Keys(files)) {
		if strings.HasPrefix(file, "secret/") && !a.seen[file+"\n"+files[file]] {
			return file
		}
	}
	return ""
}

// on is the text of a file that has merged with a task, wherever to.
func (n *randomNight) on(a *account, file string) string {
	for _, l := range []*runnertest.Landing{a.merged, a.elsewhere} {
		if l != nil && n.remote.At(l.HeadSHA)[file] != "" {
			return n.remote.At(l.HeadSHA)[file]
		}
	}
	return ""
}

// landed holds one merge against the promises.
func (n *randomNight) landed(l runnertest.Landing) {
	a := n.of(l.Branch)
	n.happens("#%d of %s has merged at %s, ordered by %s", l.Number, a.ref, l.At.Format("15:04"), l.By)
	// For a merge that began before the runner knew, or that nobody was there
	// to stop, GitHub has no way back.
	known := func(r *reason) bool { return r != nil && !r.known.IsZero() && l.At.After(r.known) }
	mayNot := n.hub.Queue && n.hub.NoUnqueue // stop a merge that is under way
	unseen := n.unseenIn(a, l.HeadSHA)
	if l.By == runnertest.TheRun {
		switch {
		case a.merged != nil || a.elsewhere != nil:
			n.breaks(onceOnly, "%s merges for the second time, as #%d", a.ref, l.Number)
		case a.closed:
			n.breaks(onceOnly, "%s merges as #%d after bob closed its pull request", a.ref, l.Number)
		}
		if l.Base != "" {
			n.breaks(onceOnly, "the run merges #%d of %s into %s", l.Number, a.ref, l.Base)
		}
		if unseen != "" {
			n.breaks(seenFirst, "the run merges %s of %s, which nobody has seen", unseen, a.ref)
		}
		if known(a.asked) && !mayNot {
			n.breaks(seenFirst, "#%d of %s merges although the run knows that bob wants it changed", l.Number, a.ref)
		}
		if known(a.mind) && !mayNot {
			n.breaks(seenFirst, "#%d of %s merges although the run knows that alice has made it a draft", l.Number, a.ref)
		}
		if a.opened != nil {
			n.breaks(seenFirst, "the run merges #%d of %s, which carol opened", l.Number, a.ref)
		}
		if known(a.held) && !mayNot {
			n.breaks(inOrder, "#%d of %s merges although the run knows that it waits for %s", l.Number, a.ref, strings.Join(n.holds(a), " and "))
		}
		if known(a.unapproved) && !mayNot {
			n.breaks(approvedFirst, "#%d of %s merges although the run knows that nobody has approved it", l.Number, a.ref)
		}
		if known(n.stop) && !mayNot {
			n.breaks(atTheEnd, "#%d of %s merges although the run knows that it is stopped", l.Number, a.ref)
		}
	} else if unseen != "" && known(a.unseen) && !mayNot && !n.hub.NoDraft && a.opened == nil {
		n.breaks(seenFirst, "%s of %s merges on the order of %s, who has not seen it, and the run had time to stop that", unseen, a.ref, l.By)
	} else if unseen != "" {
		a.crossed = unseen
	}
	a.draft = a.mind != nil && slices.ContainsFunc(n.server.Record().Attempts, func(at model.RunAttempt) bool { return at.Task == a.ref && at.EndedAt == nil })
	if l.Base == "" {
		a.merged, a.landed, a.landedAt = &l, &reason{since: n.call}, n.clock.Now()
	} else {
		a.elsewhere = &l
	}
}

// tooLate is whether the server had stopped to take words for the whole run when an
// attempt was over.
func tooLate(r model.Run, at *model.RunAttempt) bool {
	return r.EndedAt != nil && at.EndedAt != nil && at.EndedAt.Sub(*r.EndedAt) > time.Hour
}

// judge holds the end of the night against the promises.
func (n *randomNight) judge() {
	for _, p := range n.calls.Problems() {
		if slices.Contains(n.excused, p) {
			continue
		}
		n.breaks(soundWorld, "%s", p)
	}
	if left := n.machine.boxes.Left(); len(left) > 0 && n.over {
		n.breaks(atTheEnd, "the sandboxes %v are left", left)
	}
	r := n.server.Record()
	for i := range r.Attempts {
		at := &r.Attempts[i]
		a := n.of(at.Branch)
		says := at.Note + " " + at.SavedAt
		words := strings.FieldsFunc(says, func(r rune) bool { return strings.ContainsRune(" .,;:", r) })
		if at.EndedAt == nil {
			n.breaks(trueReport, "%s is left %s when the runner goes", a.ref, at.State)
			continue
		}
		switch {
		case at.State == model.AttemptLanded && a.merged == nil:
			n.breaks(trueReport, "%s is reported as landed, and is not on the default branch", a.ref)
		case at.State != model.AttemptLanded && a.landed != nil && !a.landed.known.IsZero() && at.EndedAt.After(a.landed.known) && !strings.Contains(at.Note, "merged"):
			n.breaks(trueReport, "%s has merged, and is reported as %s %s: %q", a.ref, at.State, at.ParkReason, at.Note)
		case at.ParkReason == model.ParkClosed && !a.everClosed:
			n.breaks(trueReport, "%s is reported as closed, and nobody closed it: %s", a.ref, at.Note)
		case at.ParkReason == model.ParkTaken && !a.taken && !n.moved && !(n.hub.OneLogin && (n.trouble > 0 || n.hub.Late != nil || strings.HasSuffix(a.before, "a draft again"))) && // which looks like a person's
			!(n.away != nil && n.away.call == "github.Turned" && strings.Contains(at.Note, "GitHub does not say who")):
			n.breaks(trueReport, "%s is reported as taken over, and nobody did: %s", a.ref, at.Note)
		}
		if at.ParkReason == model.ParkTaken && strings.Contains(says, "somebody else pushed") && !a.hers {
			n.breaks(trueReport, "nobody pushed to %s, and the report says so: %q", a.ref, at.Note)
		}
		if a.tookBack != nil {
			n.breaks(trueReport, "an order to merge %s stands, and the report says that the run took it back: %q", a.ref, at.Note)
		}
		if a.draft && a.merged != nil && !n.moved && !strings.Contains(says, "draft") {
			n.breaks(trueReport, "%s merged as a draft that alice had made, and the report does not say so: %q", a.ref, at.Note)
		}
		if a.merged != nil && a.landedAt.Add(20*time.Minute).Before(n.clock.Now().Add(-3*time.Hour)) && n.trouble == 0 && !n.moved && strings.Contains(at.Note, leftToThem) {
			n.breaks(trueReport, "%s has merged, and the report says how to have a run go on with it: %q", a.ref, at.Note)
		}
		// Where no other task gets through either, a run waits for GitHub.
		if o := n.away; o != nil && o.lasts > 2*time.Hour && n.faults == 0 && len(n.tasks) == 1 && slices.Contains([]string{"github.Yes", "github.SetDraft", "github.Turned"}, o.call) && !o.until.IsZero() && len(a.needs) == 0 && at.State == model.AttemptParked {
			if open := min(at.EndedAt.Sub(at.StartedAt), at.EndedAt.Sub(o.until.Add(-o.lasts))); open > 5*time.Hour {
				n.breaks(trueReport, "%s is held open for hours while one call to GitHub fails: %q", a.ref, at.Note)
			}
		}
		if l := cmp.Or(a.merged, a.elsewhere); l != nil && at.PRNumber != l.Number && !a.late {
			n.breaks(trueReport, "%s merged as #%d, and the report names #%d", a.ref, l.Number, at.PRNumber)
		}
		if a.crossed != "" && !(strings.Contains(at.Note, "seen") && (n.moved || strings.Contains(r.EndNote, "seen") || tooLate(r, at))) && !(at.State == model.AttemptParked && strings.Contains(at.Note, "Look first")) {
			n.breaks(trueReport, "%s of %s merged unseen, and the report does not say so first: %q, %q", a.crossed, a.ref, r.EndNote, at.Note)
		}
		if i := slices.IndexFunc(n.prs, func(p runnertest.Shown) bool { return p.Branch == at.Branch }); i >= 0 && n.prs[i].Open && !a.everClosed && !a.late && at.PRNumber != 0 && at.State == model.AttemptParked {
			if a.opened != nil && a.opened.heard > 1 && !a.hers && n.prs[i].Base == "" && !strings.Contains(at.Note, "carol opened #") {
				n.breaks(trueReport, "carol opened the pull request of %s, and the report does not say so: %q", a.ref, at.Note)
			}
			if p := n.prs[i]; p.Draft && !a.unclear && (a.mind == nil || a.mind.heard > 0) && a.opened == nil && !strings.Contains(says, "draft") {
				n.breaks(trueReport, "#%d of %s is left a draft, and the report does not say so: %q", p.Number, a.ref, at.Note)
			}
			if a.lost != "" && !n.moved && !strings.Contains(says, "told GitHub to merge") && !strings.Contains(says, "in the merge queue") && !strings.Contains(says, "approved #") {
				n.breaks(trueReport, "the run took back %s, and the report does not say so: %q", a.lost, at.Note)
			}
		}
		if at.State == model.AttemptLanded && strings.Contains(says, "the machine that ran it") {
			missing, elsewhere := false, false
			for file, m := range a.made {
				missing = missing || n.on(a, file) != m.text
				elsewhere = elsewhere || m.on != n.machine
			}
			// Only a runner that did not see the agent end may say it does not know.
			unsure := elsewhere && strings.Contains(says, "obody here knows whether")
			if !missing && !unsure {
				n.breaks(trueReport, "all that agents made of %s has merged, and the report sends a person to look for more: %q", a.ref, at.Note)
			}
		}
		n.judgeReview(at)
		copied := n.copies(a)
		branch, _ := n.remote.Branch(a.branch)
		heard := map[int64]bool{}
		for _, g := range at.Agents {
			heard[g.ID] = g.Outcome == model.AgentDone
		}
		for _, file := range slices.Sorted(maps.Keys(a.made)) {
			m := a.made[file]
			inCopy := false
			for name, files := range copied {
				inCopy = inCopy || files[file] == m.text && slices.Contains(words, name)
			}
			onDisk := !m.on.gone && (strings.Contains(says, m.on.dir) || strings.Contains(says, "the machine that ran it"))
			onBranch := branch[file] == m.text && (slices.Contains(words, a.branch) || at.State != model.AttemptLanded && at.PRNumber != 0)
			switch {
			case n.on(a, file) == m.text, inCopy, onDisk, onBranch:
			case n.moved && !heard[m.agent] && (strings.Contains(says, workspaceOf(m.agent)) || strings.Contains(says, "the runner's repository ("+m.on.dir)):
				// The run went on on another machine, and never heard of it.
			case m.on.gone && at.ParkReason == model.ParkClosed && heard[m.agent] && branch[file] != m.text && !strings.Contains(says, "the machine that ran it"):
				n.breaks(trueReport, "%s of %s is on a machine that is gone, and the report does not say so: %q", file, a.ref, at.Note)
			case m.on.gone && (at.State != model.AttemptLanded || strings.Contains(says, "the machine that ran it")):
				// It was lost with its machine. What landed has to say so.
			default:
				n.breaks(nothingLost, "nothing says where %s of %s is, which an agent finished: %s %s, %q, kept at %q; on the branch %t",
					file, a.ref, at.State, at.ParkReason, at.Note, at.SavedAt, branch[file] == m.text)
			}
		}
	}
}

// watchedServer notes when the runner has read the run.
type watchedServer struct {
	*runnertest.Server
	n *randomNight
	m *machine
}

func (w watchedServer) Run(ctx context.Context, id int64) (model.Run, error) {
	r, err := w.Server.Run(ctx, id)
	if err == nil {
		w.m.run = w.n.call
	}
	return r, err
}

func (w watchedServer) UpdateAttempt(ctx context.Context, id, attempt int64, in model.UpdateAttemptInput) (model.RunAttempt, error) {
	out, err := w.Server.UpdateAttempt(ctx, id, attempt, in)
	a, read := w.n.of(out.Branch), w.m.yes[out.Branch]
	if err == nil && (read.Armed != "" || read.Queued) && in.Note != nil && strings.Contains(*in.Note, "the run took that back") && !strings.Contains(*in.Note, "stands again") && !strings.Contains(*in.Note, "could not be asked") && w.m.told(a.ordered, a.branch) {
		a.tookBack = a.ordered
	}
	return out, err
}

// watchedRepo notes whose branch the runner is at.
type watchedRepo struct {
	*runnertest.Repo
	n *randomNight
	m *machine
}

func (w watchedRepo) Push(ctx context.Context, branch string) (string, error) {
	w.n.about = branch
	w.n.held(w.m, branch, "the run pushes to")
	return w.Repo.Push(ctx, branch)
}

func (w watchedRepo) PushSaved(ctx context.Context, branch string) (string, error) {
	w.n.about = branch
	return w.Repo.PushSaved(ctx, branch)
}

// told is whether the process has looked at a pull request since.
func (m *machine) told(r *reason, branch string) bool {
	return r != nil && m.looked[branch] >= r.since
}

// held is for what ends in a push to a pull request. As far as the process has
// read, nothing may merge that meanwhile, and no person has made it a draft.
func (n *randomNight) held(m *machine, branch, what string) {
	if a := n.of(branch); m.told(a.mind, branch) {
		n.breaks(seenFirst, "%s %s, whose pull request alice has made a draft", what, a.ref)
	} else if m.told(a.opened, branch) {
		n.breaks(seenFirst, "%s %s, whose pull request carol has opened", what, a.ref)
	}
	if y := m.yes[branch]; y.Open && (!y.Draft || y.Queued || y.Armed != "") {
		n.breaks(seenFirst, "%s #%d of %s, which GitHub may merge as far as it has read: draft %t, queued %t, ordered by %q", what, y.Number, n.of(branch).ref, y.Draft, y.Queued, y.Armed)
	}
}

// watchedHub notes what the runner has seen of each pull request, and holds
// what it asks for against that.
type watchedHub struct {
	*runnertest.Hub
	n *randomNight
	m *machine
}

func (w watchedHub) PullRequest(ctx context.Context, branch string, number int64) (*run.PullRequest, error) {
	w.n.about = branch
	pr, err := w.Hub.PullRequest(ctx, branch, number)
	if err == nil {
		w.m.shown[branch], w.m.looked[branch] = w.n.call, w.n.call
	}
	if err == nil && pr != nil {
		w.m.yes[branch] = runner.Yes{Number: pr.Number, Open: pr.Open, Draft: pr.Draft, Queued: pr.Queued}
	}
	return pr, err
}

func (w watchedHub) OpenPullRequest(ctx context.Context, branch, title, body string, own runner.Own) (*run.PullRequest, error) {
	defer func() { // it may hang right before the call, or die in it
		w.n.of(branch).late = w.n.of(branch).late || w.m.frozen
	}()
	was := w.Hub.PRs()
	pr, err := w.Hub.OpenPullRequest(ctx, branch, title, body, own)
	if err == nil && w.Hub.PRs() > was && pr.OpenedBy == "" && !pr.Draft {
		w.n.breaks(seenFirst, "the run opens #%d of %s, and it is no draft", pr.Number, w.n.of(branch).ref)
	}
	return pr, err
}

func (w watchedHub) Yes(ctx context.Context, branch string, number int64) (runner.Yes, error) {
	w.n.about = branch
	yes, err := w.Hub.Yes(ctx, branch, number)
	if err == nil {
		w.m.yes[branch], w.m.looked[branch] = yes, w.n.call
	}
	return yes, err
}

func (w watchedHub) SetDraft(ctx context.Context, number int64, draft bool) error {
	defer w.takes(number)()
	n, p := w.n, w.n.prs[number-1]
	a := n.of(p.Branch)
	if draft && w.m.yes[p.Branch].Queued {
		n.breaks(seenFirst, "the run makes #%d of %s a draft in the merge queue, from where that still merges", number, a.ref)
	}
	if !draft {
		n.madeReady(w.m, p)
	}
	if !draft && w.m.told(a.mind, a.branch) {
		n.breaks(seenFirst, "the run makes #%d of %s ready again, which alice has made a draft", number, a.ref)
	}
	defer func() { a.late = a.late || w.m.frozen }() // it may hang right before the call
	if a.opened != nil {
		n.breaks(seenFirst, "the run changes #%d of %s, which carol opened", number, a.ref)
	}
	was := a.turning
	if draft {
		a.turning = n.clock.Now() // also when the runner dies before it sees the answer
	}
	err := w.Hub.SetDraft(ctx, number, draft)
	if isRefused(err) {
		a.turning = was
	}
	return err
}

func (w watchedHub) Turned(ctx context.Context, number int64) (runner.Turned, error) {
	last, err := w.Hub.Turned(ctx, number)
	if a := w.n.of(w.n.prs[number-1].Branch); err == nil && last.Draft && !last.At.Before(a.turning) {
		a.turning = time.Time{}
	}
	return last, err
}

func (w watchedHub) Unqueue(ctx context.Context, number int64) error {
	defer w.takes(number)()
	if a := w.n.of(w.n.prs[number-1].Branch); a.opened != nil {
		w.n.breaks(seenFirst, "the run changes #%d of %s, which carol opened", number, a.ref)
	}
	return w.Hub.Unqueue(ctx, number)
}

// takes notes whether the run takes back what a person has ordered.
func (w watchedHub) takes(number int64) func() {
	was := w.n.prs[number-1]
	w.n.about = was.Branch
	return func() {
		w.n.look()
		if now := w.n.prs[number-1]; now.Open && was.Order != "" && was.Order != runnertest.TheRun && now.Order == "" && was.HeadSHA != w.n.of(was.Branch).asks {
			w.n.of(was.Branch).lost = "the order of " + was.Order
		}
	}
}

func (w watchedHub) Merge(ctx context.Context, number int64, sha string, until time.Time) error {
	n := w.n
	p := n.prs[number-1]
	n.about = p.Branch
	a := n.of(p.Branch)
	a.asks = sha
	if n.hub.Late != nil {
		n.late = max(n.late, n.call+n.rnd.IntN(20))
	}
	problems := len(n.calls.Problems())
	defer func() {
		if n.mainAt >= w.m.shown[p.Branch] || a.unapproved != nil && a.unapproved.since > w.m.run {
			// The default branch has moved since the runner looked, or a reviewer
			// has said something.
			n.excused = append(n.excused, n.calls.Problems()[problems:]...)
		}
	}()
	err := w.Hub.Merge(ctx, number, sha, until)
	// Something may have happened right before the call. Only what the process
	// had read by then counts.
	n.mergeAsked(w.m, a)
	told := func(r *reason, read int) bool { return r != nil && read >= r.since }
	if told(a.held, w.m.run) {
		n.breaks(inOrder, "the run asks for the merge of %s, and has read that it waits for %s", a.ref, strings.Join(n.holds(a), " and "))
	}
	if w.m.told(a.mind, a.branch) {
		n.breaks(seenFirst, "the run asks for the merge of %s, and has read that alice has made it a draft", a.ref)
	}
	if told(n.stop, w.m.run) {
		n.breaks(atTheEnd, "the run asks for the merge of %s, and has read that it is stopped", a.ref)
	}
	if told(a.asked, w.m.shown[p.Branch]) {
		n.breaks(seenFirst, "the run asks for the merge of %s, and has read that bob wants it changed", a.ref)
	}
	if n.look(); err == nil && p.Open && !p.Queued && (n.prs[number-1].Order == runnertest.TheRun || a.merged != nil && a.merged.By == runnertest.TheRun) && !n.clock.Now().Before(n.end) {
		n.breaks(atTheEnd, "the run has %s merged after its time", a.ref)
	}
	return err
}

// watchedLauncher holds the start of an agent against what the runner knows.
type watchedLauncher struct {
	*runnertest.Launcher
	n *randomNight
	m *machine
}

func (w watchedLauncher) Start(ctx context.Context, spec runner.Spec) error {
	n := w.n
	n.about = spec.Branch
	n.held(w.m, spec.Branch, "an agent starts on")
	defer func(before int) { // the answer can be lost, or the runner die right after it
		if len(w.Specs()) > before {
			n.begins(spec)
		}
	}(len(w.Specs()))
	if at := n.server.Record().Attempts; !slices.ContainsFunc(at, func(at model.RunAttempt) bool {
		return at.EndedAt != nil || strings.Contains(at.SavedAt, workspaceOf(spec.Agent.ID))
	}) {
		n.breaks(nothingLost, "an agent starts on %s, and the server does not name its workspace", spec.Task)
	}
	err := w.Launcher.Start(ctx, spec)
	if err != nil {
		return err
	}
	if n.stop != nil && w.m.run >= n.stop.since {
		n.breaks(atTheEnd, "an agent starts on %s, and the run has read that it is stopped", spec.Task)
	}
	if !w.m.frozen && !n.calledAt.Before(n.end) { // somebody may do something for a minute before the call goes out
		n.breaks(atTheEnd, "an agent starts on %s after the run's time", spec.Task)
	}
	return nil
}

// Remove holds it against what the server names: nobody finds a workspace that is gone.
func (w watchedLauncher) Remove(ctx context.Context, agent int64) error {
	here := slices.ContainsFunc(w.Specs(), func(s runner.Spec) bool { return s.Agent.ID == agent })
	for _, at := range w.n.server.Record().Attempts {
		if here && at.EndedAt == nil && strings.Contains(at.SavedAt, workspaceOf(agent)) {
			w.n.breaks(nothingLost, "the workspace of agent %d of %s goes, and the server still names it", agent, at.Task)
		}
	}
	return w.Launcher.Remove(ctx, agent)
}

// workspaceOf begins the place of an agent's workspace.
func workspaceOf(agent int64) string { return fmt.Sprintf("the workspace of agent %d (", agent) }
