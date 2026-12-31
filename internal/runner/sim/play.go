package sim

import (
	"errors"
	"fmt"
	"os"
	"runtime/debug"
	"slices"
	"time"
)

// Options change how a night is played.
type Options struct {
	// Trace keeps a line for everything that happens.
	Trace bool
	// Dir is where the night's scratch directory is made; empty is the
	// system's.
	Dir string
	// Mutant takes one safeguard out of the new controller, to prove that the
	// score sees it (mutant.go). Empty is the controller as it is.
	Mutant Mutant
	// NoWebhooks is a server that GitHub tells nothing. It knows only what the
	// controller says.
	NoWebhooks bool
}

// slowest is the longest a night may take in real time. A controller that goes
// round in circles is stopped there.
const slowest = 5 * time.Minute

var errTooSlow = errors.New("the night took too long to play")

// Mutant names a safeguard that is taken out.
type Mutant string

// PlayLoop plays a scenario with today's agent loop.
//
// It knows nothing of the review gate, so a night with one is played without it.
func PlayLoop(sc *Scenario, opt Options) *Result {
	if sc.Gate != nil {
		sc = sc.clone()
		sc.Gate = nil
		sc.Faults = slices.DeleteFunc(slices.Clone(sc.Faults), func(f Fault) bool { return slices.Contains(gateFaults, f.Kind) })
	}
	return play(sc, opt, "today", func(w *World, b *backend) (*Result, error) {
		l, err := newLoop(w, b)
		if err != nil {
			return nil, err
		}
		w.ctl = l
		w.arm()
		l.open()
		for w.now.Before(w.end) {
			w.Advance(minTime(w.end, w.now.Add(5*time.Minute)))
			b.sweep()
		}
		return w.score("today", l.report()), nil
	})
}

// play sets a night up and lets run play it and score what it left behind. A
// night the simulator itself cannot play is Broken and scores nothing.
func play(sc *Scenario, opt Options, name string, run func(*World, *backend) (*Result, error)) (result *Result) {
	began := time.Now()
	sc = sc.clone()
	broken := func(err error) *Result {
		return &Result{Scenario: sc.ID, Controller: name, Broken: err, Took: time.Since(began)}
	}
	var w *World
	defer func() {
		if r := recover(); r != nil {
			result = broken(fmt.Errorf("%v", r))
			if w != nil {
				w.logf("%s", debug.Stack())
				result.Trace = w.trace
			}
		}
	}()
	dir, err := os.MkdirTemp(scratch(opt.Dir), "night-")
	if err != nil {
		return broken(err)
	}
	defer os.RemoveAll(dir)
	w, err = newWorld(sc, dir)
	if err != nil {
		return broken(err)
	}
	w.keepTrace = opt.Trace
	b, err := newBackend(w, opt)
	if err != nil {
		return broken(err)
	}
	defer b.close() //nolint:errcheck // a database left behind is no result
	w.armElsewhere(b)
	result, err = run(w, b)
	if err != nil {
		result = broken(err)
		result.Trace = w.trace
		return result
	}
	result.Took = time.Since(began)
	return result
}

// scratch is where a night's files go: memory when there is some, because the
// runner makes sure that every state it writes is on disk.
func scratch(dir string) string {
	if dir != "" {
		return dir
	}
	const memory = "/dev/shm"
	if probe, err := os.MkdirTemp(memory, "night-"); err == nil {
		os.Remove(probe) //nolint:errcheck // an empty directory in memory
		return memory
	}
	return ""
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}
