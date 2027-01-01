// Command nightsim plays whole nights of an unattended run in virtual time and
// scores them (internal/runner/sim). It is a tool for people who work on the
// runner; it is not built into any release.
//
//	go run -trimpath ./internal/runner/sim/cmd/nightsim internal/runner/sim/testdata
//	go run -trimpath ./internal/runner/sim/cmd/nightsim -random 200 -seed 7
//	go run -trimpath ./internal/runner/sim/cmd/nightsim -random 200 -hard
//	go run -trimpath ./internal/runner/sim/cmd/nightsim -totals-only <directory>
//
// It needs the Postgres the store tests use (TEST_POSTGRES_DSN).
package main

import (
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"

	"github.com/sunstoneinstitute/worklode/internal/runner/sim"
)

type options struct {
	controller string
	totalsOnly bool
	each       bool
	trace      bool
	mutant     string
	random     int
	hard       bool
	calm       bool
	held       bool
	armed      bool
	people     bool
	drafts     bool
	inOrder    bool
	gated      bool
	changes    string
	deaf       bool
	twice      string
	newMachine bool
	seed       int64
	write      string
	parallel   int
}

func main() {
	var o options
	flag.StringVar(&o.controller, "controller", "both", "which controller to play: new, today or both")
	flag.BoolVar(&o.totalsOnly, "totals-only", false, "print sums only, and nothing that could name a scenario, not even in an error")
	flag.BoolVar(&o.each, "each", false, "print a line for every night, and what went wrong in it")
	flag.BoolVar(&o.trace, "trace", false, "print everything that happens in every night")
	flag.StringVar(&o.mutant, "mutant", "", "take one safeguard out of the new controller; -mutant list names them")
	flag.IntVar(&o.random, "random", 0, "play this many random scenarios as well")
	flag.BoolVar(&o.hard, "hard", false, "make the random scenarios hard ones: many tasks, slow checks, faults together")
	flag.BoolVar(&o.calm, "calm", false, "leave the faults out, to see what the order of the tasks and the limits alone cost")
	flag.BoolVar(&o.held, "held", false, "make the random scenarios small ones around changes that need a person's review")
	flag.BoolVar(&o.armed, "armed", false, "the same nights as -held, and a person tells GitHub to merge every change before the last push")
	flag.BoolVar(&o.people, "people", false, "the same nights as -held, and people close, merge, stop or redirect pull requests between two calls of the runner")
	flag.BoolVar(&o.drafts, "drafts", false, "make the random scenarios small ones in which people make pull requests drafts that the run has made ready")
	flag.BoolVar(&o.gated, "gated", false, "make the random scenarios ones in a project with a review gate, with reviewers and trouble around them")
	flag.BoolVar(&o.inOrder, "in-order", false, "have some tasks of the random scenarios deploy after others")
	flag.StringVar(&o.changes, "changes", "", "have the random scenarios change the files of real changes, from this file: one change a line, its paths with tabs between them")
	flag.BoolVar(&o.deaf, "no-webhooks", false, "have GitHub tell the server nothing, as before the app is installed")
	flag.StringVar(&o.twice, "twice", "", "play each night and the one after it on what it left, with the new controller; between them \"nobody\" does anything, or the \"owner\" merges what is ready and names the rest, or \"owner-closes\" what is not ready too, or people answer the pull requests (\"sent-back\"), or name their tasks (\"sent-back-named\"), or also make them drafts (\"sent-back-drafts\"), or a person merges what waits for a review (\"reviews\"), and names one of the rest (\"reviews-named\")")
	flag.BoolVar(&o.newMachine, "new-machine", false, "with -twice, give the second night a runner that has none of the first one's files")
	flag.Int64Var(&o.seed, "seed", 1, "the first random scenario's seed")
	flag.StringVar(&o.write, "write", "", "write the random scenarios to this directory and play nothing")
	flag.IntVar(&o.parallel, "parallel", max(1, runtime.NumCPU()/2), "how many nights to play at once")
	flag.Parse()
	if o.totalsOnly && os.Getenv(muted) == "" {
		os.Exit(runMuted())
	}
	if err := run(os.Stdout, o, flag.Args()); err != nil {
		out := os.Stderr
		if o.totalsOnly {
			out = os.Stdout // the only one that is shown; run's own errors name nothing then
		}
		fmt.Fprintln(out, "nightsim:", err)
		os.Exit(1)
	}
}

// muted marks the process that plays the nights of -totals-only.
const muted = "NIGHTSIM_MUTED"

// runMuted plays in a second process and shows what that one prints on
// standard output, so that not even a crash can name a scenario. It returns
// the exit status.
func runMuted() int {
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "nightsim:", err)
		return 1
	}
	cmd := exec.Command(self, os.Args[1:]...)
	cmd.Env = append(os.Environ(), muted+"=1")
	cmd.Stdout = os.Stdout
	if cmd.Run() != nil {
		fmt.Fprintln(os.Stderr, "nightsim: the nights were not all played")
		return 1
	}
	return 0
}

func run(out io.Writer, o options, paths []string) error {
	// The server in the simulator logs what it does, task titles included.
	slog.SetDefault(slog.New(slog.DiscardHandler))
	if o.mutant == "list" {
		for _, m := range sim.Mutants {
			fmt.Fprintf(out, "%-14s %s\n", m.Name, m.What)
		}
		return nil
	}
	if o.totalsOnly && (o.each || o.trace || o.write != "" || o.mutant != "") {
		return fmt.Errorf("-totals-only goes with none of -each, -trace, -write and -mutant")
	}
	var players []func(*sim.Scenario, sim.Options) *sim.Result
	var totals []*sim.Totals
	if o.controller == "today" || o.controller == "both" {
		players, totals = append(players, sim.PlayLoop), append(totals, sim.NewTotals("today"))
	}
	if o.controller == "new" || o.controller == "both" {
		players, totals = append(players, sim.PlayNight), append(totals, sim.NewTotals("new"))
	}
	if len(players) == 0 {
		return fmt.Errorf("no controller %q", o.controller)
	}

	var scenarios []*sim.Scenario
	for _, path := range paths {
		files, err := sim.ScenarioFiles(path)
		if err != nil {
			if o.totalsOnly {
				return fmt.Errorf("a path given cannot be read")
			}
			return err
		}
		for _, file := range files {
			sc, err := sim.Load(file)
			if err != nil {
				if !o.totalsOnly {
					fmt.Fprintln(out, err)
				}
				for _, t := range totals {
					t.Add(&sim.Result{Broken: err})
				}
				continue
			}
			scenarios = append(scenarios, sc)
		}
	}
	var changes [][]string
	if o.changes != "" {
		data, err := os.ReadFile(o.changes)
		if err != nil {
			return err
		}
		for line := range strings.Lines(string(data)) {
			changes = append(changes, strings.Split(strings.TrimSpace(line), "\t"))
		}
	}
	for i := range o.random {
		random, seed := sim.Random, o.seed+int64(i)
		if o.hard {
			random = sim.Hard
		}
		if o.held {
			random = sim.Held
		}
		if o.armed {
			random = sim.Armed
		}
		if o.people {
			random = sim.People
		}
		if o.drafts {
			random = sim.Drafts
		}
		if o.gated {
			random = sim.Gated
		}
		sc := random(seed)
		if o.inOrder {
			sc = sim.InOrder(sc, seed)
		}
		if changes != nil {
			sc = sim.Touching(sc, changes, seed)
		}
		scenarios = append(scenarios, sc)
	}
	if o.calm {
		for _, sc := range scenarios {
			sc.Faults = nil
		}
	}
	if o.twice != "" {
		if o.totalsOnly {
			return fmt.Errorf("-totals-only does not go with -twice")
		}
		return playTwice(out, o, scenarios)
	}
	if o.write != "" {
		return sim.WriteScenarios(o.write, scenarios)
	}

	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, max(o.parallel, 1))
	for _, sc := range scenarios {
		for i, play := range players {
			wg.Add(1)
			slots <- struct{}{}
			go func() {
				defer func() { <-slots; wg.Done() }()
				r := play(sc, sim.Options{Trace: o.trace, Mutant: sim.Mutant(o.mutant), NoWebhooks: o.deaf})
				mu.Lock()
				defer mu.Unlock()
				totals[i].Add(r)
				for _, line := range r.Trace {
					fmt.Fprintln(out, line)
				}
				if o.each || o.trace {
					r.Print(out)
				}
			}()
		}
	}
	wg.Wait()
	sim.PrintTotals(out, totals...)
	if !o.totalsOnly {
		fmt.Fprintln(out)
		sim.PrintLosses(out, totals...)
	}
	return nil
}

// playTwice plays pairs of nights and prints what the second made of what the
// first left.
func playTwice(out io.Writer, o options, scenarios []*sim.Scenario) error {
	day := sim.Day(o.twice)
	if !slices.Contains(sim.Days, day) {
		return fmt.Errorf("-twice %q: want one of %v", o.twice, sim.Days)
	}
	totals := sim.NewPairTotals()
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan struct{}, max(o.parallel, 1))
	for _, sc := range scenarios {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer func() { <-slots; wg.Done() }()
			p := sim.PlayPair(sc, sim.Options{Trace: o.trace, Mutant: sim.Mutant(o.mutant), NoWebhooks: o.deaf}, day, o.newMachine)
			mu.Lock()
			defer mu.Unlock()
			totals.Add(p)
			for _, line := range p.Trace {
				fmt.Fprintln(out, line)
			}
			if o.each || o.trace {
				p.Print(out)
			}
		}()
	}
	wg.Wait()
	totals.Print(out)
	return nil
}
