// Package runnertest holds pretend versions of everything a runner talks to:
// the server, GitHub, the sandboxes, the meter and the repository. They share
// a clock and one place that decides what goes wrong, and they keep a list of
// what no correct runner does, such as two agents on one task.
//
// What a fake holds outlives the runner, as the real thing does, so a test can
// stop a runner anywhere and start another one.
package runnertest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

// Clock is time that passes only when somebody sleeps.
type Clock struct {
	mu  sync.Mutex
	now time.Time
}

// NewClock starts at a fixed time.
func NewClock() *Clock { return &Clock{now: time.Date(2026, 1, 2, 22, 0, 0, 0, time.UTC)} }

// Now is for runner.Config.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// Sleep is for runner.Config.
func (c *Clock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	return ctx.Err()
}

// Fault is what goes wrong with one call.
type Fault int

// The faults. After Kill and LoseReply the call has taken effect.
const (
	None      Fault = iota
	Kill            // the runner's process dies before it sees the answer
	LoseReply       // the answer does not arrive
	Fail            // the call does not arrive
)

// Killed is what a call panics with when its fault is Kill.
type Killed struct{ Call string }

var (
	errLost = errors.New("connection reset by peer")
	errDown = errors.New("connection refused")
)

// Calls counts the calls to every fake that shares it, and decides what goes
// wrong with each. Its zero value lets everything work.
type Calls struct {
	// Fault is asked about every call, numbered from 1.
	Fault func(n int, name string) Fault

	mu       sync.Mutex
	names    []string
	problems []string
}

// Names returns every call so far.
func (c *Calls) Names() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.names)
}

// Count returns how many calls had this name.
func (c *Calls) Count(name string) int {
	n := 0
	for _, s := range c.Names() {
		if s == name {
			n++
		}
	}
	return n
}

// Problems returns what the runner did that it must never do.
func (c *Calls) Problems() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.problems)
}

func (c *Calls) problem(format string, args ...any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.problems = append(c.problems, fmt.Sprintf(format, args...))
}

// Do makes one call: it runs fn, unless the call does not arrive.
func (c *Calls) Do(name string, fn func() error) error {
	c.mu.Lock()
	c.names = append(c.names, name)
	n, decide := len(c.names), c.Fault
	c.mu.Unlock()
	fault := None
	if decide != nil {
		fault = decide(n, name)
	}
	if fault == Fail {
		return fmt.Errorf("%s: %w", name, errDown)
	}
	err := fn()
	switch fault {
	case Kill:
		panic(Killed{Call: name})
	case LoseReply:
		return fmt.Errorf("%s: %w", name, errLost)
	}
	return err
}
