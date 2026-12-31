// Package plan lets a night draw on a person's Claude subscription, and not on
// a key whose use is billed per token (WL-1884).
//
// A subscription may only be used by the person it belongs to, with the
// unmodified Claude Code program, and nobody may stand between that program and
// the provider. So the runner starts Claude Code on its own machine, with the
// owner's login, and never sees a call to the model. What the metered way gets
// from the meter, this package gets from what the program prints.
//
// The login must not get to the agents' work, nor the work to the login:
//
//   - The program has no tools of its own and one MCP server, ours. A tool runs
//     inside the task's sandbox, which has no network and no login. What a
//     sandbox answers is text of a limited size (tools.go).
//   - The program works in an empty directory. It reads no settings, hooks,
//     skills or instructions of the repository. The agent reads those through
//     its tools, as text.
//   - What the program says of its login, its tools and its servers has to be
//     exactly what was given to it. The login is checked before anything goes
//     to the model (login.go).
//
// The limits of a task hold, but not to the cent: an agent is stopped after the
// answer that passed them. The night starts only when the provider says that
// extra usage is switched off, and stops at once when answers may be paid for
// per token.
package plan

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/rates"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/meter"
)

// Box is a Launcher whose sandboxes can be worked in from outside.
type Box interface {
	runner.Launcher
	// Tools is the command that hands one request to a sandbox's tools
	// (docker/worker/tools.py), and all that its environment needs.
	Tools(agentID int64) (argv, env []string)
}

// Config is what a Host needs.
type Config struct {
	// Dir is the host's own, for one run. It holds a directory for each launch,
	// with its conversation.
	Dir string
	// Logs gets a readable log of each agent, and Live is one file with the
	// lines of all of them, for a person to follow.
	Logs, Live string

	// Program is Claude Code, as an absolute path.
	Program string
	Login   Login
	// Managed is where this machine's administrator keeps settings for the
	// program, which stop a night. Empty is where the program looks. Only tests
	// set another.
	Managed string
	Model   string
	Effort  string // empty is the model's own
	// OutputTokens is the longest answer an agent may ask for. 0 is the
	// program's own.
	OutputTokens int
	// Serve is the command that serves the agent's tools (Serve in tools.go).
	// The command of Box.Tools follows it.
	Serve []string
	// AllowUnknown lets a night go on when nobody says whether extra usage is
	// switched off, for an owner who has looked. It never allows more than that.
	AllowUnknown bool

	Box Box
	// Proxy is the sandboxes' way out: to the server and to packages. It must
	// not know a model (meter.Config.NoModel).
	Proxy  runner.Meter
	Prices meter.Prices

	// Blank takes credentials out of what a person reads. Optional.
	Blank func(string) string
	// Hide is told the address of the account, which Blank then takes out too,
	// and which must not be pushed. Optional.
	Hide func(email string)
	// Now is the clock. It defaults to the real one.
	Now func() time.Time
	// Log takes one plain line per thing that happened. Optional.
	Log func(string)
	// Metrics is optional.
	Metrics *Metrics
}

// Host runs the agents' programs on this machine and their work in sandboxes.
// It is a runner.Launcher, a runner.Meter and a runner.Plan.
type Host struct {
	cfg   Config
	watch *watch
	ctx   context.Context
	stop  context.CancelFunc
	talks sync.WaitGroup
	env   []string // more of the program's environment; only tests set it
	// pause is the first wait after something went wrong. after is how long
	// after a limit resets the model is asked again: the clocks of the two
	// sides differ.
	pause, after time.Duration

	mu       sync.Mutex
	launches map[int64]*launch
	account  subscription
	email    string // of the account, once it is known
	paused   bool
	running  int           // how many programs run
	news     chan struct{} // closed when anything of the above has changed
	gate     chan struct{} // closed when every program has to end now
}

var (
	_ runner.Launcher = (*Host)(nil)
	_ runner.Meter    = (*Host)(nil)
	_ runner.Plan     = (*Host)(nil)
)

// launch is one agent launch. The mutex of its host guards it.
type launch struct {
	record
	dir    string
	answer *meter.Answer // the one that is under way
	down   bool          // the provider does not answer it
	killed bool          // nothing of it may start again
	cancel context.CancelFunc
	done   chan struct{} // closed when its talk has ended; nil when there is none
}

// record is what is kept of a launch on the disk, so that the next runner goes
// on with it.
type record struct {
	Agent    int64  `json:"agent"`
	Task     string `json:"task,omitempty"`
	Reserved int64  `json:"reserved"`
	Prompt   string `json:"prompt,omitempty"`
	// Session is the program's name for the conversation, once it has begun.
	Session string `json:"session,omitempty"`
	// Sessions are all that this launch has ever had, also those without an
	// answer.
	Sessions []string `json:"sessions,omitempty"`
	// Next is what the agent is told next, other than to go on.
	Next string `json:"next,omitempty"`
	// Finishing is set once the agent says it is done, until its sandbox agrees.
	Finishing  bool `json:"finishing,omitempty"`
	Unfinished int  `json:"unfinished,omitempty"` // how often it did not

	SpentMicros int64                      `json:"spent_micros"`
	Counted     rates.Tokens               `json:"counted"`
	Use         []model.SessionUsageBucket `json:"use,omitempty"`
	LastCallAt  time.Time                  `json:"last_call_at"`
	OutOfMoney  bool                       `json:"out_of_money,omitempty"`
	Stopped     string                     `json:"stopped,omitempty"`
	Closed      bool                       `json:"closed,omitempty"`
}

// New returns a Host. It starts nothing.
func New(cfg Config) (*Host, error) {
	if err := cfg.Login.check(); err != nil {
		return nil, err
	}
	switch {
	case cfg.Box == nil, cfg.Proxy == nil, cfg.Prices == nil:
		return nil, errors.New("it needs sandboxes, their way out and prices")
	case cfg.Model == "", len(cfg.Serve) == 0:
		return nil, errors.New("it needs a model, and the command that serves the tools")
	}
	for _, path := range []string{cfg.Dir, cfg.Logs, cfg.Live, cfg.Program, cfg.Serve[0]} {
		if !filepath.IsAbs(path) {
			return nil, fmt.Errorf("%q is not an absolute path", path)
		}
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = func(string) {}
	}
	if cfg.Blank == nil {
		cfg.Blank = func(s string) string { return s }
	}
	if err := os.MkdirAll(cfg.Dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(cfg.Dir, 0o700); err != nil {
		return nil, err
	}
	w, err := newWatch(cfg)
	if err != nil {
		return nil, err
	}
	h := &Host{
		cfg: cfg, watch: w, launches: map[int64]*launch{}, pause: 2 * time.Second, after: 30 * time.Second,
		news: make(chan struct{}), gate: make(chan struct{}),
	}
	h.ctx, h.stop = context.WithCancel(context.Background())
	if b, err := os.ReadFile(h.emailFile()); err == nil && len(b) > 0 {
		h.email = string(b)
		if cfg.Hide != nil {
			cfg.Hide(h.email)
		}
	}
	return h, nil
}

// Shutdown ends every program. The sandboxes stay up, and the next Host on the
// same directory goes on with the conversations.
func (h *Host) Shutdown() {
	h.stop()
	h.talks.Wait()
	h.watch.close()
}

// changed tells everybody who waits to look again. The caller holds the mutex.
func (h *Host) changed() {
	close(h.news)
	h.news = make(chan struct{})
}

func (h *Host) dir(agentID int64) string {
	return filepath.Join(h.cfg.Dir, strconv.FormatInt(agentID, 10))
}

// find returns a launch, from the disk if need be, or nil. The caller holds
// the mutex.
func (h *Host) find(agentID int64) (*launch, error) {
	if l := h.launches[agentID]; l != nil {
		return l, nil
	}
	l := &launch{dir: h.dir(agentID)}
	b, err := os.ReadFile(filepath.Join(l.dir, "record.json"))
	if missing(err) {
		return nil, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &l.record)
	}
	if err != nil {
		return nil, fmt.Errorf("read what is known of agent %d: %w", agentID, err)
	}
	h.launches[agentID] = l
	return l, nil
}

// update changes the record of a launch, here and on the disk.
func (h *Host) update(l *launch, change func(*record)) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	change(&l.record)
	return h.keep(l)
}

func (h *Host) keep(l *launch) error {
	b, err := json.Marshal(l.record)
	if err != nil {
		return err
	}
	return writeFile(filepath.Join(l.dir, "record.json"), b)
}

func (h *Host) read(l *launch) record {
	h.mu.Lock()
	defer h.mu.Unlock()
	return l.record
}

// Start implements runner.Launcher. The launch must be open already.
func (h *Host) Start(ctx context.Context, spec runner.Spec) error {
	h.mu.Lock()
	l, err := h.find(spec.Agent.ID)
	h.mu.Unlock()
	if err != nil {
		return err
	}
	if l == nil {
		return fmt.Errorf("agent %d may not spend anything yet", spec.Agent.ID)
	}
	// Before the sandbox is there, or a runner that dies in between would not
	// know what to say to the agent.
	if err := h.update(l, func(r *record) { r.Task, r.Prompt = spec.Task, spec.Prompt }); err != nil {
		return err
	}
	spec.OnlyTools = true
	if err := h.cfg.Box.Start(ctx, spec); err != nil {
		return err
	}
	h.talkTo(l)
	return nil
}

// List implements runner.Launcher. It goes on with the agents that an earlier
// runner left behind.
func (h *Host) List(ctx context.Context, runID int64) ([]runner.Status, error) {
	boxes, err := h.cfg.Box.List(ctx, runID)
	if err != nil {
		return nil, err
	}
	for _, box := range boxes {
		if !box.Alive {
			continue
		}
		h.mu.Lock()
		l, err := h.find(box.AgentID)
		h.mu.Unlock()
		switch {
		case err != nil:
			h.cfg.Log(err.Error())
		case l != nil:
			h.talkTo(l)
		}
	}
	return boxes, nil
}

// talkTo starts the talk of a launch, unless there is one or must be none.
func (h *Host) talkTo(l *launch) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if l.done != nil || l.killed || l.Closed || l.OutOfMoney || l.Stopped != "" || l.Prompt == "" || h.ctx.Err() != nil {
		return
	}
	var ctx context.Context
	ctx, l.cancel = context.WithCancel(h.ctx)
	done := make(chan struct{})
	l.done = done
	h.talks.Add(1)
	go func() {
		defer h.talks.Done()
		h.talk(ctx, l)
		h.mu.Lock()
		l.cancel()
		l.done, l.answer = nil, nil
		h.mu.Unlock()
		close(done)
	}()
}

// hush ends the talk of a launch and its program, for good.
func (h *Host) hush(agentID int64) (*launch, error) {
	h.mu.Lock()
	l, err := h.find(agentID)
	if l == nil {
		h.mu.Unlock()
		return nil, err
	}
	l.killed = true
	done := l.done
	if done != nil {
		l.cancel()
	}
	h.mu.Unlock()
	if done != nil {
		<-done
	}
	return l, nil
}

// Kill implements runner.Launcher.
func (h *Host) Kill(ctx context.Context, agentID int64) error {
	_, err := h.hush(agentID)
	return errors.Join(err, h.cfg.Box.Kill(ctx, agentID))
}

// Export implements runner.Launcher.
func (h *Host) Export(ctx context.Context, agentID int64, w io.Writer) error {
	return h.cfg.Box.Export(ctx, agentID, w)
}

// Remove implements runner.Launcher. The agent's readable log stays.
func (h *Host) Remove(ctx context.Context, agentID int64) error {
	l, err := h.hush(agentID)
	if err := errors.Join(err, h.cfg.Box.Remove(ctx, agentID)); err != nil {
		return err
	}
	if l != nil {
		if err := h.cfg.Login.forget(h.read(l).Sessions...); err != nil {
			return fmt.Errorf("remove the conversation of agent %d from the login directory: %w", agentID, err)
		}
	}
	h.mu.Lock()
	delete(h.launches, agentID)
	h.mu.Unlock()
	return os.RemoveAll(h.dir(agentID))
}

// Open implements runner.Meter. The key is for the sandbox's way out.
func (h *Host) Open(agentID, reservedMicros int64) (string, error) {
	key, err := h.cfg.Proxy.Open(agentID, reservedMicros)
	if err != nil {
		return "", err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	l, err := h.find(agentID)
	if err != nil || l != nil {
		return key, err
	}
	l = &launch{dir: h.dir(agentID), record: record{Agent: agentID, Reserved: reservedMicros}}
	if err := furnish(l.dir); err != nil {
		return "", err
	}
	if err := h.keep(l); err != nil {
		return "", err
	}
	h.launches[agentID] = l
	return key, nil
}

// Usage implements runner.Meter. It is what the program said of its answers, at
// list price. Nothing that comes out of a sandbox is in it.
func (h *Host) Usage(agentID int64) runner.Usage {
	h.mu.Lock()
	defer h.mu.Unlock()
	l, err := h.find(agentID)
	if err != nil {
		return runner.Usage{Stopped: err.Error()}
	}
	if l == nil {
		return runner.Usage{}
	}
	return h.usage(l)
}

func (h *Host) usage(l *launch) runner.Usage {
	u := runner.Usage{
		SpentMicros: l.SpentMicros, ConfirmedMicros: l.SpentMicros, LastCallAt: l.LastCallAt,
		OutOfMoney: l.OutOfMoney, Stopped: l.Stopped, Down: l.down,
	}
	if l.answer != nil {
		so, _ := l.answer.Micros(h.cfg.Prices, h.cfg.Now())
		u.SpentMicros += so
	}
	return u
}

// Allow implements runner.Meter. There is no worst case to tell the server.
func (h *Host) Allow(agentID, ceilingMicros int64) { h.cfg.Proxy.Allow(agentID, ceilingMicros) }

// Close implements runner.Meter.
func (h *Host) Close(agentID int64) (runner.Usage, error) {
	if _, err := h.cfg.Proxy.Close(agentID); err != nil && !errors.Is(err, meter.ErrUnknown) {
		return runner.Usage{}, err
	}
	l, err := h.hush(agentID)
	if err != nil {
		return runner.Usage{}, err
	}
	if l == nil {
		return runner.Usage{}, meter.ErrUnknown
	}
	if err := h.update(l, func(r *record) { r.Closed = true }); err != nil {
		return runner.Usage{}, err
	}
	return h.Usage(agentID), nil
}

// Pause implements runner.Meter. It returns once no program runs.
func (h *Host) Pause() {
	h.cfg.Proxy.Pause()
	h.mu.Lock()
	if !h.paused {
		h.paused = true
		h.shut()
	}
	h.mu.Unlock()
	for until := time.Now().Add(15 * time.Second); time.Now().Before(until); time.Sleep(20 * time.Millisecond) {
		h.mu.Lock()
		n := h.running
		h.mu.Unlock()
		if n == 0 {
			return
		}
	}
	h.cfg.Log("a program of Claude Code does not end")
}

// shut ends every program that runs. The caller holds the mutex.
func (h *Host) shut() {
	select {
	case <-h.gate:
	default:
		close(h.gate)
	}
	h.changed()
}

// Resume implements runner.Meter.
func (h *Host) Resume() {
	h.cfg.Proxy.Resume()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.paused && h.account.stop == "" {
		h.gate = make(chan struct{})
	}
	h.paused = false
	h.changed()
}

// enter waits until agents may use the model, and returns a channel that is
// closed when no program may run any more.
func (h *Host) enter(ctx context.Context) (<-chan struct{}, error) {
	for {
		h.mu.Lock()
		news, gate, open := h.news, h.gate, !h.paused && h.account.open && h.account.stop == ""
		h.mu.Unlock()
		if open {
			return gate, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-news:
		}
	}
}

// say tells the runner's log something about a launch.
func (h *Host) say(l *launch, line string) {
	r := h.read(l)
	h.cfg.Log(cmp.Or(r.Task, "agent "+strconv.FormatInt(r.Agent, 10)) + ": " + h.cfg.Blank(line))
}
