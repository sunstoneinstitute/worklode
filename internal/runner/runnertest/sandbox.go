package runnertest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// Meter is a meter whose books outlive the runner.
type Meter struct {
	*Calls
	Clock *Clock

	mu       sync.Mutex
	accounts map[int64]*account
	paused   bool
	serving  map[int64]bool // since the runner was last started
	down     bool
}

type account struct {
	reserved, spent int64
	allowed         int64 // what the server knows that it may spend
	waits           int64 // what a call that waits for the server would bring it to
	last            time.Time
	short, closed   bool
	stopped         string
}

// ahead is what an agent may spend before the server knows of it.
const ahead = 2_000_000

var _ runner.Meter = (*Meter)(nil)

// NewMeter returns a meter that knows no agent.
func NewMeter(calls *Calls, clock *Clock) *Meter {
	return &Meter{Calls: calls, Clock: clock, accounts: map[int64]*account{}, serving: map[int64]bool{}}
}

// Restart is what happens to the meter when the runner's process starts anew.
func (m *Meter) Restart() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.paused = false
	clear(m.serving)
}

// SetDown says whether the model provider is away.
func (m *Meter) SetDown(down bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.down = down
}

// Stop makes the meter refuse every further call of a launch, and say why.
func (m *Meter) Stop(agent int64, why string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.accounts[agent].stopped = why
}

// Paused reports whether every key is refused.
func (m *Meter) Paused() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.paused
}

// Open is for runner.Meter.
func (m *Meter) Open(agent, reserved int64) (key string, err error) {
	err = m.Do("meter.Open", func() error {
		m.mu.Lock()
		defer m.mu.Unlock()
		a := m.accounts[agent]
		if a == nil {
			a = &account{reserved: reserved, allowed: ahead}
			m.accounts[agent] = a
		}
		if a.closed {
			return errors.New("the account is closed")
		}
		m.serving[agent] = true
		key = fmt.Sprintf("meter-key-%d", agent)
		return nil
	})
	return key, err
}

// Usage is for runner.Meter. It cannot fail.
func (m *Meter) Usage(agent int64) runner.Usage {
	m.mu.Lock()
	defer m.mu.Unlock()
	a := m.accounts[agent]
	if a == nil {
		return runner.Usage{Stopped: "no such agent"}
	}
	return runner.Usage{SpentMicros: a.spent, ConfirmedMicros: a.spent, CeilingMicros: min(max(a.spent+ahead, a.waits), a.reserved),
		LastCallAt: a.last, OutOfMoney: a.short, Down: m.down, Stopped: a.stopped}
}

// Allow is for runner.Meter.
func (m *Meter) Allow(agent, ceiling int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if a := m.accounts[agent]; a != nil {
		a.allowed = max(a.allowed, ceiling)
	}
}

// Close is for runner.Meter.
func (m *Meter) Close(agent int64) (u runner.Usage, err error) {
	err = m.Do("meter.Close", func() error {
		m.mu.Lock()
		defer m.mu.Unlock()
		a := m.accounts[agent]
		if a == nil {
			return errors.New("no such agent")
		}
		a.closed = true
		u = runner.Usage{SpentMicros: a.spent, ConfirmedMicros: a.spent, LastCallAt: a.last, OutOfMoney: a.short}
		return nil
	})
	return u, err
}

// Pause is for runner.Meter.
func (m *Meter) Pause() { m.setPaused(true) }

// Resume is for runner.Meter.
func (m *Meter) Resume() { m.setPaused(false) }

func (m *Meter) setPaused(p bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.paused = p
}

// spend is an agent's calls so far. It reports whether they were let through.
func (m *Meter) spend(agent, total int64, at time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	a := m.accounts[agent]
	switch {
	case a == nil || a.closed || a.stopped != "" || m.paused || m.down || !m.serving[agent]:
		return false
	case total <= a.spent:
		return true
	case total > a.reserved:
		a.short = true
		return false
	case total > a.allowed:
		a.waits = total
		return false
	}
	a.spent, a.last = total, at
	return true
}

// Script is what one agent does.
type Script struct {
	Takes time.Duration // how long it runs
	Quiet time.Duration // how long before that it stops showing progress
	// First is what it does to its workspace right away, and Last what it does
	// before it ends.
	First, Last func(dir string)
	// Result is what it says at the end; nil when it dies.
	Result *runner.Result
	Spends int64 // over the time it runs, evenly
}

// Launcher runs scripts for sandboxes.
type Launcher struct {
	*Calls
	Clock *Clock
	Meter *Meter
	// Script says what a launch does.
	Script func(runner.Spec) Script
	// Bundle writes the content of a workspace. It defaults to what Repo in
	// this package reads.
	Bundle func(spec runner.Spec, base string, w io.Writer) error
	// Base names the commit a new workspace is on, for Bundle. Optional.
	Base func(spec runner.Spec) string

	mu     sync.Mutex
	boxes  map[int64]*box
	starts map[int64]int
	specs  []runner.Spec
}

type box struct {
	spec      runner.Spec
	script    Script
	base      string
	start     time.Time
	end       time.Time // of the script, or when it was killed
	over      bool
	killed    bool
	exitCode  int
	lastAlive time.Time
}

var _ runner.Launcher = (*Launcher)(nil)

// NewLauncher returns a launcher without sandboxes.
func NewLauncher(calls *Calls, clock *Clock, meter *Meter, script func(runner.Spec) Script) *Launcher {
	return &Launcher{Calls: calls, Clock: clock, Meter: meter, Script: script, boxes: map[int64]*box{}, starts: map[int64]int{}}
}

// Specs returns every launch that led to a sandbox.
func (l *Launcher) Specs() []runner.Spec {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.specs)
}

// Left returns the agents whose sandbox still exists.
func (l *Launcher) Left() []int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []int64
	for id := range l.boxes {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// Crash ends every live sandbox at once, as a reboot does.
func (l *Launcher) Crash() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.play()
	for _, b := range l.boxes {
		if !b.over {
			b.over, b.killed, b.end = true, true, l.Clock.Now()
		}
	}
}

// Vanish loses every sandbox without a trace, as a machine that is replaced.
func (l *Launcher) Vanish() {
	l.mu.Lock()
	defer l.mu.Unlock()
	clear(l.boxes)
}

// play moves every sandbox on to now.
func (l *Launcher) play() {
	now := l.Clock.Now()
	for id, b := range l.boxes {
		if b.over {
			continue
		}
		at := now
		if now.After(b.end) {
			at = b.end
		}
		spent := b.script.Spends
		if b.script.Takes > 0 {
			spent = int64(float64(spent) * float64(at.Sub(b.start)) / float64(b.script.Takes))
		}
		if !l.Meter.spend(id, spent, at) && spent > 0 {
			// It waits for the model, which costs it time and nothing else.
			b.end = b.end.Add(now.Sub(b.lastAlive))
			b.start = b.start.Add(now.Sub(b.lastAlive))
			b.lastAlive = now
			continue
		}
		b.lastAlive = now
		if !now.Before(b.end) {
			b.over = true
			if b.script.Last != nil {
				b.script.Last(b.spec.Workspace)
			}
			if b.script.Result == nil {
				b.exitCode = 137
			}
		}
	}
}

// Start is for runner.Launcher.
func (l *Launcher) Start(_ context.Context, spec runner.Spec) error {
	return l.Do("launcher.Start", func() error {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.play()
		if l.boxes[spec.Agent.ID] != nil {
			return nil
		}
		for name := range spec.Env {
			if !slices.Contains([]string{"LODE_TOKEN", "LODE_SERVER", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_MODEL", "CLAUDE_CODE_EFFORT_LEVEL", "CLAUDE_CODE_MAX_OUTPUT_TOKENS", "GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL"}, name) {
				return fmt.Errorf("%s may not be given to a sandbox", name)
			}
		}
		for id, b := range l.boxes {
			if b.spec.AttemptID == spec.AttemptID && !b.over {
				l.problem("agent %d started on %s while agent %d still ran", spec.Agent.ID, spec.Task, id)
			}
		}
		if l.starts[spec.Agent.ID]++; l.starts[spec.Agent.ID] > 1 {
			l.problem("agent %d was started again after its sandbox was removed", spec.Agent.ID)
		}
		if _, err := os.Stat(spec.Workspace); err != nil {
			return fmt.Errorf("the workspace: %w", err)
		}
		now := l.Clock.Now()
		b := &box{spec: spec, script: l.Script(spec), start: now, lastAlive: now}
		b.end = now.Add(b.script.Takes)
		if l.Base != nil {
			b.base = l.Base(spec)
		}
		if b.script.First != nil {
			b.script.First(spec.Workspace)
		}
		l.boxes[spec.Agent.ID] = b
		l.specs = append(l.specs, spec)
		return nil
	})
}

// List is for runner.Launcher.
func (l *Launcher) List(_ context.Context, runID int64) (out []runner.Status, err error) {
	err = l.Do("launcher.List", func() error {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.play()
		now := l.Clock.Now()
		for id, b := range l.boxes {
			if b.spec.RunID != runID {
				continue
			}
			s := runner.Status{AgentID: id, Alive: !b.over, StartedAt: b.start, ActiveAt: now, ExitCode: b.exitCode}
			if quiet := b.end.Add(-b.script.Quiet); now.After(quiet) {
				s.ActiveAt = quiet
			}
			if b.over {
				s.EndedAt = b.end
				if !b.killed {
					s.Result = b.script.Result
				}
			}
			out = append(out, s)
		}
		slices.SortFunc(out, func(a, b runner.Status) int { return int(a.AgentID - b.AgentID) })
		return nil
	})
	return out, err
}

var errNoSandbox = errors.New("no such sandbox")

func (l *Launcher) with(name string, agent int64, fn func(*box) error) error {
	return l.Do(name, func() error {
		l.mu.Lock()
		defer l.mu.Unlock()
		l.play()
		b := l.boxes[agent]
		if b == nil {
			return errNoSandbox
		}
		return fn(b)
	})
}

// Kill is for runner.Launcher.
func (l *Launcher) Kill(_ context.Context, agent int64) error {
	return l.with("launcher.Kill", agent, func(b *box) error {
		if !b.over {
			b.over, b.killed, b.end, b.exitCode = true, true, l.Clock.Now(), 137
		}
		return nil
	})
}

// Export is for runner.Launcher.
func (l *Launcher) Export(_ context.Context, agent int64, w io.Writer) error {
	return l.with("launcher.Export", agent, func(b *box) error {
		if l.Bundle != nil {
			return l.Bundle(b.spec, b.base, w)
		}
		return bundle(b.spec.Workspace, w)
	})
}

// Remove is for runner.Launcher.
func (l *Launcher) Remove(_ context.Context, agent int64) error {
	err := l.with("launcher.Remove", agent, func(b *box) error {
		if !b.over {
			l.problem("the sandbox of agent %d was removed alive", agent)
		}
		delete(l.boxes, agent)
		return os.RemoveAll(b.spec.Workspace)
	})
	if errors.Is(err, errNoSandbox) {
		return nil
	}
	return err
}
