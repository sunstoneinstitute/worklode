package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
)

const (
	// takeoverAfter is how long a run goes without a runner before the server
	// gives it to another one.
	takeoverAfter = 30 * time.Minute
	// pauseAfter is how long the runner goes without the server before it
	// stops the money, and cutAfter before it kills its agents. Both leave
	// room before takeoverAfter: whoever takes over cannot see them, and would
	// start a second agent on the same task.
	pauseAfter = 20 * time.Minute
	cutAfter   = 25 * time.Minute
	// lagAfter is how long GitHub may go on showing what was true before the
	// runner's own last write.
	lagAfter = 10 * time.Minute
	// giveUpAfter is how long the runner tries to put saved work on GitHub
	// before it names the copy on its own machine instead.
	giveUpAfter = 30 * time.Minute
	// A call that is refused this often, over at least this long, is a
	// person's to look at.
	refusals     = 5
	refusedAfter = 5 * time.Minute
	// startTries is how often a sandbox may fail to start, over at least
	// startPatience, before its launch counts as crashed.
	startTries    = 5
	startPatience = 10 * time.Minute
	// modelRetry is how long after the last failure the model counts as back
	// when no agent is running that would notice.
	modelRetry = 5 * time.Minute
	// mainEvery is how old what is known of the default branch may get.
	mainEvery = 2 * time.Minute
	// agentPollEvery is how old what is known of a pull request may get while
	// an agent works on it.
	agentPollEvery = 5 * time.Minute
	// copyPatience is how long the copy of a running agent's work may take to
	// get to GitHub. There is another one in a few minutes.
	copyPatience = 2 * time.Minute
	// fullFor is how long the disk counts as full after a sandbox last found no
	// room on it.
	fullFor = 5 * time.Minute
)

// Config is everything a Runner needs. Nothing in it is optional unless it
// says so.
type Config struct {
	RunID    int64
	StateDir string
	// Repository is the owner/name GitHub and Repo stand for. A task from
	// another one is left to a person. Empty takes every task.
	Repository string

	Server   Server
	GitHub   GitHub
	Repo     Repo
	Launcher Launcher
	Meter    Meter

	// Now and Sleep are the only clock. They default to the real one.
	Now   func() time.Time
	Sleep func(context.Context, time.Duration) error

	// Decide, Remember, Review and PRText are the rules in internal/run:
	// Decide, Remember, ReviewReason and PRText. Review says why a change
	// needs a person's review; empty when it does not. What an agent wants a
	// person to know always needs one.
	Decide   func(run.Facts) []run.Action
	Remember func(run.Facts, []run.Action) map[string]run.Outage
	Review   func(run.Diff) string
	PRText   func(a model.RunAttempt, r Result) (title, body string)
	// Secrets are taken out of what the agents say. Nil knows only the formats.
	Secrets *Secrets
	// PolicyVersion names those rules (run.PolicyVersion). A person authorized
	// a run under one version (WL-REQ-1343), so the runner drives no run under
	// another, except to wind down one that has ended. Empty asks for none.
	PolicyVersion string
	// Admit says why this machine does not drive a run that has not ended, by
	// limits of its own, or ErrNotYet. It is asked on every pass, and before a
	// request for a task is sent again. Optional.
	Admit func(model.Run) error
	// Prompt is what an agent is told to do. want is what people wrote on the
	// pull request it goes on with, or nil.
	Prompt func(p model.AgentPurpose, a model.RunAttempt, check *run.Check, want *run.Requests) (string, error)
	// Env is Spec.Env for a launch with this task token and meter key.
	Env func(taskToken, meterKey string) map[string]string
	// WorkspaceAt says where a person finds the workspace of an agent. Optional:
	// without it, or when it says nothing, that is Spec.Workspace.
	WorkspaceAt func(agentID int64) string

	// Log takes one plain line per thing that happened. Optional.
	Log func(line string)
	// Panicked is told of a panic in the runner's own code or its rules, before
	// it is kept to the task it was about. Optional; a test panics again in it.
	Panicked func(v any)
	// Metrics is optional.
	Metrics *Metrics

	// Interval is the pause between passes, SaveEvery how old the copy of a
	// live agent's work may get, and PollEvery how old what is known of a pull
	// request may get. They default to 15 seconds, 5 minutes and 30 seconds.
	Interval  time.Duration
	SaveEvery time.Duration
	PollEvery time.Duration
	// Parallel is how many tasks are worked on beside the pass at the same
	// time, so that a slow export or clone holds nobody up. Up to 1 does one
	// thing after another, which a simulation needs.
	Parallel int
	// StepTimeout bounds one call to Repo or Launcher in real time. It
	// defaults to 10 minutes.
	StepTimeout time.Duration
}

// Runner drives one run. Its Pass and Run are for one goroutine; WindDown and
// Halt may come from another.
type Runner struct {
	cfg Config
	st  *stateDir

	started time.Time // when this process began
	// starts ends when nothing may be started or merged any more. What saves
	// work, kills or settles goes on.
	starts     context.Context
	stopStarts context.CancelFunc
	sem        chan struct{}
	wake       chan struct{}
	wg         sync.WaitGroup
	// Whether the copies on GitHub were listed, and the branches of those that
	// nobody has looked at yet. Only the job that is called sweeping uses them,
	// and a pass while there is none.
	copiesListed bool
	oldBranches  []string

	mu        sync.Mutex // guards what follows
	epoch     int64
	run       model.Run
	runAt     time.Time              // when the server was asked for it
	left      []model.RunPullRequest // what earlier runs left to a person
	standings map[int64]*standing    // and how that does, by number
	// keepMerged is set once the server has refused to hear which of them merged.
	keepMerged bool
	fencedBy   string
	draining   bool
	halting    bool
	leaving    bool
	paused     bool
	cut        bool
	warned     bool // whether warnNamed has looked
	reopened   bool // whether the meter was opened for what the last runner left
	lastBeat   time.Time
	health     map[run.Service]*health
	polls      map[int64]*poll
	deploys    map[int64]*deploy
	diffs      map[int64]*diffOf
	main       mainFailures
	asked      run.Facts      // what the rules were last asked with
	opened     map[int64]bool // the agents this process's meter serves
	troubles   map[string]*trouble
	busy       map[int64]*job
	stale      map[int64]*job // the attempts that were busy when this pass began to look
	said       map[string]string
	lastNext   model.NoAttemptReason
	nextAt     time.Time
	neutral    neutral
	turn       int             // whose pull request is asked for first
	ready      bool            // whether GitHub has said that it lets the runner work
	readyAt    time.Time       // when it was asked last
	hidden     map[int64]error // the attempts whose pull request GitHub refuses to show
	notYet     bool            // while Admit lets the runner take no task
	modelGone  string          // see run.Facts.ModelGone
	noRoom     bool            // whether the last sandbox to start found no room on the disk
	fullAt     time.Time       // and when that was
}

// poll is what GitHub last said about an attempt's pull request.
type poll struct {
	pr    *run.PullRequest
	asked *string // see run.PullRequest.Asked
	at    time.Time
}

// diffOf is the change a branch made at one commit.
type diffOf struct {
	sha  string
	diff run.Diff
}

// mainFailures are the checks that fail on the default branch.
type mainFailures struct {
	checks []run.Check
	at     time.Time
}

// trouble counts one thing going wrong again and again.
type trouble struct {
	count int
	since time.Time
}

// health says whether a service is down: three failures in a row over at
// least a minute. One lost packet is not an outage.
type health struct {
	fails int
	since time.Time // of the first failure in a row
	last  time.Time
	back  time.Time // when it last came back after being down
	held  bool      // it is known to be away, whatever single calls say
}

func (h *health) note(now time.Time, ok bool) {
	h.last = now
	if ok {
		if !h.held && h.down(now) {
			h.back = now
		}
		h.fails = 0
		return
	}
	if h.fails == 0 {
		h.since = now
	}
	h.fails++
}

func (h *health) down(now time.Time) bool {
	return h.held || h.fails >= 3 && now.Sub(h.since) >= time.Minute
}

// hold says that the service is away, or that it is back.
func (h *health) hold(now time.Time, away bool) {
	if h.held && !away {
		h.back, h.fails = now, 0
	}
	h.held = away
}

// New takes the state directory and returns a runner for the run. It fails
// when another runner on this machine has the directory.
func New(cfg Config) (*Runner, error) {
	switch {
	case cfg.RunID == 0, cfg.StateDir == "":
		return nil, errors.New("a runner needs a run and a state directory")
	case cfg.Server == nil, cfg.GitHub == nil, cfg.Repo == nil, cfg.Launcher == nil, cfg.Meter == nil:
		return nil, errors.New("a runner needs a server, GitHub, a repository, a launcher and a meter")
	case cfg.Decide == nil, cfg.Remember == nil, cfg.Review == nil, cfg.PRText == nil, cfg.Prompt == nil, cfg.Env == nil:
		return nil, errors.New("a runner needs its rules")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = func(string) {}
	}
	setDefault(&cfg.Interval, 15*time.Second)
	setDefault(&cfg.SaveEvery, 5*time.Minute)
	setDefault(&cfg.PollEvery, 30*time.Second)
	setDefault(&cfg.StepTimeout, 10*time.Minute)
	cfg.Launcher = &blankLauncher{cfg.Launcher, cfg.Secrets}
	st, err := openStateDir(cfg.StateDir, cfg.RunID)
	if err != nil {
		return nil, err
	}
	st.state.Repository = cfg.Repository // written with whatever is written first
	r := &Runner{
		cfg: cfg, st: st,
		started: cfg.Now(), sem: make(chan struct{}, max(cfg.Parallel, 1)), wake: make(chan struct{}, 1),
		health: map[run.Service]*health{
			run.ServiceGitHub: {}, run.ServiceWorklode: {}, run.ServiceModel: {},
		},
		polls: map[int64]*poll{}, standings: map[int64]*standing{}, deploys: map[int64]*deploy{}, diffs: map[int64]*diffOf{},
		troubles: map[string]*trouble{}, busy: map[int64]*job{}, said: map[string]string{}, opened: map[int64]bool{}, hidden: map[int64]error{},
	}
	r.starts, r.stopStarts = context.WithCancel(context.Background())
	if r.cfg.Sleep == nil {
		r.cfg.Sleep = r.sleep
	}
	// Another runner may have taken over while this one was gone. Until the
	// server says no, nothing may be spent.
	if away := r.away(); away >= pauseAfter {
		r.pause(away)
	}
	return r, nil
}

func setDefault(d *time.Duration, v time.Duration) {
	if *d <= 0 {
		*d = v
	}
}

// Close lets go of the state directory. The sandboxes go on without the
// runner; the next one on this directory finds them.
func (r *Runner) Close() {
	r.stopStarts()
	r.wg.Wait()
	r.st.close()
}

// WindDown makes the runner start nothing new and leave once no agent runs.
func (r *Runner) WindDown() {
	r.set(func() { r.draining = true })
	r.nudge()
}

// Halt makes the runner save what its agents have, kill them and leave.
func (r *Runner) Halt() {
	r.set(func() { r.draining, r.halting = true, true })
	r.nudge()
}

// Leave makes the runner go after the step it is in and leave its agents
// running, for the next runner on this directory to pick up. A call that hangs
// is cut off by the context given to Run.
func (r *Runner) Leave() {
	r.set(func() { r.draining, r.leaving = true, true })
	r.cancelJobs()
	r.nudge()
}

func (r *Runner) nudge() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *Runner) sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-r.wake:
	case <-t.C:
	}
	return nil
}

// Run passes until the run is over, the runner is told to leave, or another
// runner has taken over.
func (r *Runner) Run(ctx context.Context) error {
	for {
		done, err := r.Pass(ctx)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
		if err := r.cfg.Sleep(ctx, r.cfg.Interval); err != nil {
			return err
		}
	}
}

// Pass looks at everything once and does what the rules say. An error means
// the runner cannot go on; trouble with one task is logged and tried again on
// the next pass. It is done when nothing is left to do for the run.
//
// The order matters:
//
//  0. In the first pass, open the meter again for the agents that are still
//     running: they have waited for it since the last runner went.
//  1. Beat, so that the server knows who drives the run and the leases last.
//  2. Send again every request whose answer never arrived, so that no agent
//     is paid for without the runner knowing it.
//  3. List the sandboxes, and only then read the run: every sandbox in the
//     list was paid for before it started, so one the run does not know is
//     truly left over.
//  4. Gather the facts, finishing what a killed runner left half done.
//  5. Decide, and carry it out.
//  6. Start the launches that are paid for and have no sandbox yet.
//  7. Look at one copy that an earlier run left on GitHub.
func (r *Runner) Pass(ctx context.Context) (done bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	through := false
	defer func() { r.cfg.Metrics.pass(ctx, through, r.cfg.Now()) }()
	if r.isFenced() {
		return false, r.leave(ctx)
	}
	if r.isLeaving() {
		r.say("", "The agents' sandboxes stay up. They can go on once a runner is started here again.")
		through = true
		return true, nil
	}
	r.reopenAll()
	r.set(func() { r.stale = nil })
	switch err := r.beat(ctx); {
	case errors.Is(err, ErrFenced):
		return false, r.leave(ctx)
	case errors.Is(err, ErrOpenServer), errors.Is(err, ErrMayNotDrive) && !r.drove():
		return false, err
	case refused(err):
		if err := CheckPayment(r.current(), r.onPlan()); err != nil {
			return false, err
		}
		if cur := r.current(); cur.State == model.RunEnded && len(openAttempts(cur)) == 0 {
			through = true
			return r.lastWords(ctx), nil
		}
		r.sayErr("beat", err)
		return false, nil
	case err != nil:
		r.sayErr("beat", err)
		if !r.isLeaving() {
			r.alone(ctx)
		}
		if r.isHalting() {
			return true, nil
		}
		return false, ctx.Err()
	}
	r.quiet("beat")
	r.resolve(ctx)
	if err := r.look(ctx); errors.Is(err, ErrFenced) {
		return false, r.leave(ctx)
	} else if err != nil {
		r.sayErr("beat", err)
	}

	// What a job does from here on, the list and the run may show or not.
	r.set(func() { r.stale = maps.Clone(r.busy) })
	sctx, cancel := r.step(ctx)
	boxes, err := r.cfg.Launcher.List(sctx, r.cfg.RunID)
	cancel()
	if err != nil {
		r.sayErr("list", fmt.Errorf("list the sandboxes: %w", err))
		return false, nil
	}
	r.quiet("list")
	asked := r.cfg.Now()
	cur, err := r.readRun(ctx)
	if err != nil {
		if errors.Is(err, ErrFenced) {
			return false, r.leave(ctx)
		}
		r.sayErr("beat", err)
		return false, nil
	}
	err = r.admitted(cur)
	r.set(func() { r.notYet = err != nil })
	switch {
	case errors.Is(err, ErrNotYet):
		r.sayErr("admit", err)
	case err != nil:
		return false, err
	default:
		r.quiet("admit")
	}
	if cur, err = r.askPlan(ctx, cur); err != nil {
		return false, r.leave(ctx)
	}

	r.warnNamed(ctx, cur.Limits.Tasks)
	w := newView(cur, asked, boxes)
	r.sweep(ctx, w)
	if cur.State == model.RunEnded {
		r.stopStarts()
	}
	if r.isHalting() {
		through = true
		return r.halt(ctx, w), nil
	}
	r.gather(ctx, w)
	if err := r.checkReady(ctx, w); err != nil {
		return false, err
	}
	actions := r.allowed(w, r.decide(r.facts(ctx, w)))
	r.carryOut(ctx, w, actions)
	r.goOn(ctx, w)
	r.oldCopies(ctx, w)
	if r.isFenced() {
		return false, r.leave(ctx)
	}
	through = true
	if r.finished(w) {
		return r.lastWords(ctx), nil
	}
	if r.isDraining() && r.drained(w) {
		r.say("", "No agent is running any more. The run goes on when a runner is started for it again.")
		return true, nil
	}
	return false, nil
}

// CheckPolicy says why a runner whose rules have this version may not drive the
// run: a person authorized it under others. One that has ended is only cleaned
// up.
func CheckPolicy(r model.Run, version string) error {
	if version == "" || r.PolicyVersion == version || r.State == model.RunEnded {
		return nil
	}
	return fmt.Errorf("run %d was authorized under version %q of the rules, and this runner has version %q: "+
		"stop it with lode run stop %d, and this runner will save its work once it drives the run again, or use a runner with the older version",
		r.ID, r.PolicyVersion, version, r.ID)
}

// CheckPayment says why a runner may not drive a run: it would not pay the
// agents as the person said who started it. That holds for one that has ended
// too: only a runner of the same kind can tell what its last agents used.
func CheckPayment(r model.Run, onPlan bool) error {
	switch {
	case r.Limits.OnPlan == onPlan:
		return nil
	case onPlan:
		return fmt.Errorf("run %d was started to be billed per token, and this runner draws on a subscription: it waits for lode run serve without --on-plan", r.ID)
	}
	return fmt.Errorf("run %d was started to draw on the Claude plan of %s, and this runner is billed per token: it waits for lode run serve --on-plan", r.ID, r.AuthorizedBy)
}

// finished reports whether the run has ended and nothing of it is left here.
func (r *Runner) finished(w *view) bool {
	return w.run.State == model.RunEnded && len(w.attempts) == 0 && len(w.left) == 0 && !r.anyBusy()
}

// drained reports whether no agent is open or about to be.
func (r *Runner) drained(w *view) bool {
	if r.anyBusy() {
		return false // and what the jobs work on is not looked at
	}
	for _, s := range w.attempts {
		if s.Sandbox.Agent != nil || s.settled || r.st.attempt(&s.RunAttempt).Request != nil {
			return false // the next pass publishes what the agent finished
		}
	}
	return true
}

// beat tells the server the runner is alive, or takes the run over when this
// process has not done so yet.
func (r *Runner) beat(ctx context.Context) error {
	epoch, spends := r.epochNow(), r.spends()
	got, err := r.beatWith(ctx, model.RunnerInput{Runner: r.st.name, Epoch: epoch, OnPlan: r.onPlan(), Agents: spends})
	if err != nil {
		return err
	}
	for _, s := range spends {
		r.cfg.Meter.Allow(s.Agent, s.CeilingMicros)
	}
	r.set(func() {
		r.epoch, r.left = got.Epoch, got.PullRequests
		r.lastBeat = r.cfg.Now()
	})
	r.reached()
	if epoch == 0 {
		err := r.st.update(func(s *state) {
			s.Others = s.Others || got.Epoch != s.Epoch+1
			s.Epoch = got.Epoch
		})
		if err != nil {
			return err
		}
		r.say("", fmt.Sprintf("This runner (%s) drives run %d now.", r.st.name, r.cfg.RunID))
	}
	return nil
}

// drove reports whether this machine has driven the run before, so that it may
// have agents of it to look after.
func (r *Runner) drove() (yes bool) {
	r.st.read(func(s *state) { yes = s.Epoch != 0 })
	return yes
}

// spends is what the agents have spent for certain, and the most they can have
// spent until the next beat. Should this machine never come back, it is all the
// server will ever know of their cost.
func (r *Runner) spends() []model.AgentSpend {
	var ids []int64
	r.st.read(func(s *state) {
		for id, l := range s.Launches {
			if l.Metered {
				ids = append(ids, id)
			}
		}
	})
	slices.Sort(ids)
	var out []model.AgentSpend
	for _, id := range ids {
		if u := r.cfg.Meter.Usage(id); u.ConfirmedMicros > 0 || u.CeilingMicros > 0 {
			out = append(out, model.AgentSpend{Agent: id, ConfirmedMicros: u.ConfirmedMicros, CeilingMicros: u.CeilingMicros})
		}
	}
	return out
}

// keepAlive beats when the last beat is a while ago, between two tasks of a
// long pass.
func (r *Runner) keepAlive(ctx context.Context) {
	var last time.Time
	r.set(func() { last = r.lastBeat })
	if r.cfg.Now().Sub(last) >= time.Minute {
		if err := r.beat(ctx); err != nil {
			r.sayErr("beat", err)
		}
	}
}

func (r *Runner) readRun(ctx context.Context) (model.Run, error) {
	at := r.cfg.Now()
	cur, err := r.cfg.Server.Run(ctx, r.cfg.RunID)
	if err != nil {
		r.unreached()
		return cur, fmt.Errorf("read the run: %w", err)
	}
	r.reached()
	return cur, r.fence(cur, at)
}

// fence compares the run's epoch with the runner's own.
func (r *Runner) fence(cur model.Run, at time.Time) error {
	var err error
	r.set(func() {
		r.run, r.runAt = cur, at
		if r.epoch != 0 && cur.Epoch != r.epoch {
			r.fencedBy = cur.Runner
			if r.fencedBy == "" {
				r.fencedBy = "somebody else"
			}
			err = ErrFenced
		}
	})
	return err
}

// serverNow is the server's time, if the server tells it.
func (r *Runner) serverNow() time.Time {
	if s, ok := r.cfg.Server.(interface{ ServerNow() time.Time }); ok {
		return s.ServerNow()
	}
	return r.cfg.Now()
}

// admitted says why this machine does not drive a run, or nothing.
func (r *Runner) admitted(cur model.Run) error {
	if err := CheckPolicy(cur, r.cfg.PolicyVersion); err != nil {
		return err
	}
	if r.cfg.Admit != nil && cur.State != model.RunEnded {
		return r.cfg.Admit(cur)
	}
	return nil
}

// serverError says what a failed call to the server means, by reading the
// run: no answer to that either is a server that is away, another epoch is
// another runner, and anything else is a refusal of this one call. A reply
// that was lost looks like a refusal once, which is why nothing is given up
// after a single one.
func (r *Runner) serverError(ctx context.Context, what string, err error) error {
	at := r.cfg.Now()
	cur, rerr := r.cfg.Server.Run(ctx, r.cfg.RunID)
	if rerr != nil {
		r.unreached()
		return fmt.Errorf("%s: %w", what, err)
	}
	r.reached()
	if ferr := r.fence(cur, at); ferr != nil {
		return ferr
	}
	if r.epochNow() == 0 && cur.Runner != "" && cur.Runner != r.st.name &&
		!Free(cur, r.st.name, r.serverNow()) {
		r.set(func() { r.fencedBy = cur.Runner })
		return ErrFenced
	}
	return &RefusedError{What: what, Err: err}
}

func (r *Runner) reached() {
	now := r.cfg.Now()
	r.note(run.ServiceWorklode, true)
	var resume bool
	r.set(func() {
		resume = r.paused && r.fencedBy == "" && r.epoch != 0
		if resume {
			r.paused, r.cut = false, false
		}
	})
	if resume {
		r.cfg.Meter.Resume()
		r.say("", "The server is back. The agents may spend again.")
	}
	var stored time.Time
	r.st.read(func(s *state) { stored = s.ReachedAt })
	if now.Sub(stored) >= time.Minute {
		if err := r.st.update(func(s *state) { s.ReachedAt = now }); err != nil {
			r.sayErr("state", err)
		}
	}
}

func (r *Runner) unreached() { r.note(run.ServiceWorklode, false) }

// away is how long the server has not been reached, 0 when it never was.
func (r *Runner) away() time.Duration {
	var last time.Time
	r.st.read(func(s *state) { last = s.ReachedAt })
	if last.IsZero() {
		return 0
	}
	return r.cfg.Now().Sub(last)
}

func (r *Runner) pause(away time.Duration) {
	var first bool
	r.set(func() { first, r.paused = !r.paused, true })
	r.cfg.Meter.Pause()
	if first {
		r.say("", fmt.Sprintf("The server has not answered for %d minutes. The agents may not spend until it does.", int(away.Minutes())))
	}
}

// alone is a pass without the server: keep copies of the work, and give the
// agents up before another runner can start new ones.
func (r *Runner) alone(ctx context.Context) {
	away := r.away()
	if away >= pauseAfter {
		r.pause(away)
	}
	sctx, cancel := r.step(ctx)
	boxes, err := r.cfg.Launcher.List(sctx, r.cfg.RunID)
	cancel()
	if err != nil {
		r.sayErr("list", fmt.Errorf("list the sandboxes: %w", err))
		return
	}
	var cut, first bool
	r.set(func() {
		cut = r.halting || away >= cutAfter
		first, r.cut = cut && !r.cut, cut
	})
	if first {
		r.say("", fmt.Sprintf("The server has not answered for %d minutes. Killing the agents before another runner may start new ones; their work is kept.", int(away.Minutes())))
	}
	if cut {
		for i, box := range boxes {
			if box.Alive {
				boxes[i].Alive = !r.kill(ctx, box.AgentID) // one that fails is tried again on the next pass
			}
		}
		if first {
			r.cancelJobs() // what they were copying is saved again below
			r.wg.Wait()
		}
	}
	for _, box := range boxes {
		a, l, ok := r.owner(box.AgentID)
		if !ok || l.SavedDead || l.Keep || r.isBusy(a.ID) {
			continue
		}
		if box.Alive {
			if !cut {
				r.reopen(box.AgentID, l)
				// A copy that takes long must not put off the end of the agents.
				r.copyLive(ctx, a, box)
			}
			continue
		}
		if err := r.saveDead(ctx, a, box); err != nil {
			r.sayErr(fmt.Sprintf("save %d", box.AgentID), err)
		}
	}
	r.stopMerges(ctx, boxes)
}

// stopMerges takes changes out of the merge queue that the run may not merge
// any more, going by what the server last said. It is the only thing the
// rules ask for while the server is away.
func (r *Runner) stopMerges(ctx context.Context, boxes []Status) {
	var last model.Run
	var at time.Time
	r.set(func() { last, at = r.run, r.runAt })
	w := newView(last, at, boxes)
	w.attempts = slices.DeleteFunc(w.attempts, func(s *seen) bool { return s.State != model.AttemptMerging })
	if len(w.attempts) == 0 {
		return
	}
	for _, s := range w.attempts {
		r.pullRequestFacts(ctx, s)
	}
	for _, act := range r.decide(r.facts(ctx, w)) {
		for _, s := range w.attempts {
			if act.Kind == run.ActUnqueue && act.AttemptID == s.ID {
				r.sayErr(s.Task+" unqueue", r.unqueue(ctx, s))
			}
		}
	}
}

// owner finds the attempt of a sandbox in the state directory, for when the
// server cannot be asked.
func (r *Runner) owner(agent int64) (a model.RunAttempt, l launch, ok bool) {
	r.st.read(func(s *state) {
		p := s.Launches[agent]
		if p == nil || s.Attempts[p.Attempt] == nil {
			return
		}
		st := s.Attempts[p.Attempt]
		a = model.RunAttempt{ID: p.Attempt, RunID: r.cfg.RunID, Task: st.Task, Branch: st.Branch}
		l, ok = *p, true
	})
	return a, l, ok
}

// Branch is the branch that an agent works on, or nothing when no agent of this
// machine has that number.
func (r *Runner) Branch(agent int64) string {
	a, _, _ := r.owner(agent)
	return a.Branch
}

// leave is what a runner does that has lost the run: stop the money, kill its
// agents, and put their work where a person finds it. It changes nothing on
// the server, which would refuse it. The dead sandboxes stay.
func (r *Runner) leave(ctx context.Context) error {
	var by string
	r.set(func() { by, r.paused = r.fencedBy, true })
	r.cfg.Meter.Pause()
	r.cancelJobs()
	r.wg.Wait()
	ctx = context.WithoutCancel(ctx)
	sctx, cancel := r.step(ctx)
	boxes, err := r.cfg.Launcher.List(sctx, r.cfg.RunID)
	cancel()
	if err != nil {
		r.sayErr("list", fmt.Errorf("list the sandboxes: %w", err))
	}
	var mine []Status
	for _, box := range boxes {
		if _, _, ok := r.owner(box.AgentID); ok {
			mine = append(mine, box)
		}
	}
	var bad unfinished
	if err != nil {
		bad.unlisted = true
	}
	for i := range mine {
		if box := &mine[i]; box.Alive {
			box.Alive = !r.kill(ctx, box.AgentID)
		}
	}
	for _, box := range mine {
		a, l, _ := r.owner(box.AgentID)
		if box.Alive {
			bad.alive = append(bad.alive, agentOf(box.AgentID, a.Task))
		}
		err := r.guarded(func() error {
			if !l.SavedDead && !l.Keep {
				if err := r.saveDead(ctx, a, box); err != nil {
					return err
				}
			}
			place, err := r.keepElsewhere(ctx, &a)
			if err != nil {
				r.sayErr(fmt.Sprintf("keep %d", a.ID), err)
			} else if place != "" {
				r.say(a.Task, "its work is kept: "+place+".")
			}
			return nil
		})
		if err != nil {
			r.sayErr(fmt.Sprintf("save %d", box.AgentID), err)
			bad.unsaved = append(bad.unsaved, agentOf(box.AgentID, a.Task))
		}
	}
	return fmt.Errorf("%w: %s has taken run %d over. %s", ErrFenced, by, r.cfg.RunID, bad.say("This runner's agents are dead and their work is saved."))
}

// unfinished is what a runner on its way out could not do for its agents.
type unfinished struct {
	unlisted       bool
	alive, unsaved []string
}

func agentOf(agent int64, task string) string { return fmt.Sprintf("agent %d of %s", agent, task) }

// say names what was not done, or says well when all of it was.
func (u unfinished) say(well string) string {
	var out []string
	if u.unlisted {
		out = append(out, "Its sandboxes could not be listed, so its agents may still run.")
	}
	if len(u.alive) > 0 {
		out = append(out, "These could not be killed: "+strings.Join(u.alive, ", ")+". Each of them may still run and spend.")
	}
	if len(u.unsaved) > 0 {
		out = append(out, "The newest work of these is not saved: "+strings.Join(u.unsaved, ", ")+". Their workspaces are still on this machine.")
	}
	if len(out) == 0 {
		return well
	}
	return strings.Join(out, " ")
}

// halt saves and kills every agent, and settles their launches so that no
// money stays held. It is done after one try: whoever asked for it is waiting,
// and is told what is left.
func (r *Runner) halt(ctx context.Context, w *view) bool {
	r.cancelJobs()
	r.wg.Wait()
	var bad unfinished
	for _, s := range w.attempts {
		if s.box != nil && s.box.Alive {
			s.box.Alive = !r.kill(ctx, s.box.AgentID)
		}
	}
	for _, s := range w.attempts {
		if s.Sandbox.Agent == nil {
			continue
		}
		agent, box := agentOf(s.Sandbox.Agent.ID, s.Task), s.box
		if err := r.guarded(func() error { return r.settle(ctx, s, model.AgentKilled) }); err != nil {
			r.sayErr(s.Task+" settle", err)
		}
		if box == nil {
			continue
		}
		if box.Alive {
			bad.alive = append(bad.alive, agent)
		}
		if l, ok := r.st.launch(box.AgentID); ok && !l.SavedDead {
			bad.unsaved = append(bad.unsaved, agent)
		}
	}
	r.say("", bad.say("Every agent is dead and its work is saved.")+
		fmt.Sprintf(" Run %d is not ended: a runner started again goes on with it.", r.cfg.RunID))
	return true
}

// do runs fn for one attempt: right away, or beside the pass when the runner
// works in parallel. Until fn returns, the attempt is left alone.
func (r *Runner) do(ctx context.Context, attempt int64, fn func(context.Context)) {
	r.work(ctx, attempt, false, fn)
}

// copyLive takes a copy of a living agent's work, as do does.
func (r *Runner) copyLive(ctx context.Context, a model.RunAttempt, box Status) {
	r.work(ctx, a.ID, true, func(ctx context.Context) { r.saveLive(ctx, a, box) })
}

// job is what works on one attempt beside the pass.
type job struct {
	cancel  context.CancelFunc
	live    bool          // it copies the work of a living agent, and nothing depends on it
	dropped bool          // the next job need not wait for a pass without it
	done    chan struct{} // closed when it is over
}

func (r *Runner) work(ctx context.Context, attempt int64, live bool, fn func(context.Context)) {
	if r.isLeaving() {
		return
	}
	kept := func(ctx context.Context) {
		if err := r.guarded(func() error { fn(ctx); return nil }); err != nil {
			r.sayErr(fmt.Sprintf("%d job", attempt), err)
		}
	}
	if r.cfg.Parallel <= 1 {
		r.keepAlive(ctx)
		if !r.isFenced() {
			kept(ctx)
		}
		return
	}
	jctx, cancel := context.WithCancel(ctx)
	mine := &job{cancel: cancel, live: live, done: make(chan struct{})}
	var last *job
	r.set(func() {
		if last = r.busy[attempt]; last == nil || last.dropped {
			r.busy[attempt] = mine
		}
	})
	if last != nil && !last.dropped {
		cancel()
		return
	}
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		defer close(mine.done)
		defer r.set(func() {
			if r.busy[attempt] == mine {
				delete(r.busy, attempt)
			}
		})
		defer cancel()
		if last != nil {
			<-last.done // both write the same files
		}
		if attempt != sweeping { // that takes no attempt's place
			r.sem <- struct{}{}
			defer func() { <-r.sem }()
		}
		if jctx.Err() == nil && !r.isFenced() {
			kept(jctx)
		}
	}()
}

// isBusy reports whether a job works on the attempt, or did when this pass
// began to look: a sandbox that started since then would count as gone.
func (r *Runner) isBusy(attempt int64) (busy bool) {
	r.set(func() {
		_, busy = r.busy[attempt]
		busy = busy || r.stale[attempt] != nil
	})
	return busy
}

// onlyCopying reports whether what makes the attempt busy is a copy of its
// living agent's work.
func (r *Runner) onlyCopying(attempt int64) (yes bool) {
	r.set(func() {
		j := r.busy[attempt]
		if j == nil {
			j = r.stale[attempt]
		}
		yes = j != nil && j.live
	})
	return yes
}

// dropCopy cuts such a copy off. The next job on the attempt takes its place,
// and begins once it is over.
func (r *Runner) dropCopy(attempt int64) {
	r.set(func() {
		if j := r.busy[attempt]; j != nil && j.live {
			j.dropped = true
			j.cancel()
		}
	})
}

func (r *Runner) anyBusy() (busy bool) {
	r.set(func() { busy = len(r.busy) > 0 })
	return busy
}

func (r *Runner) cancelJobs() {
	r.set(func() {
		for _, j := range r.busy {
			j.cancel()
		}
	})
}

// starting is ctx for a step that starts or merges something: a stop cuts it
// off. Whoever calls it calls the function it returns when the step is over.
func (r *Runner) starting(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(r.starts, cancel)
	return ctx, func() { stop(); cancel() }
}

// step bounds one call to something that may hang.
func (r *Runner) step(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, r.cfg.StepTimeout)
}

func (r *Runner) set(fn func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fn()
}

func (r *Runner) isNotYet() (v bool)   { r.set(func() { v = r.notYet }); return v }
func (r *Runner) isFenced() (v bool)   { r.set(func() { v = r.fencedBy != "" }); return v }
func (r *Runner) isDraining() (v bool) { r.set(func() { v = r.draining }); return v }
func (r *Runner) isHalting() (v bool)  { r.set(func() { v = r.halting }); return v }
func (r *Runner) isLeaving() (v bool)  { r.set(func() { v = r.leaving }); return v }
func (r *Runner) epochNow() (v int64)  { r.set(func() { v = r.epoch }); return v }
func (r *Runner) current() (v model.Run) {
	r.set(func() { v = r.run })
	return v
}

// say writes one line. subject is a task, or empty for the run.
func (r *Runner) say(subject, line string) {
	if subject != "" {
		line = subject + ": " + line
	}
	r.cfg.Log(line)
}

// sayErr writes a failure once, until it changes or quiet is called: a
// service that is down fails on every pass.
func (r *Runner) sayErr(key string, err error) {
	if err == nil || errors.Is(err, context.Canceled) {
		return
	}
	line := strings.TrimSpace(err.Error())
	var again bool
	r.set(func() {
		again = r.said[key] == line
		r.said[key] = line
	})
	if !again {
		r.cfg.Log("Trouble: " + line)
	}
}

func (r *Runner) quiet(key string) { r.set(func() { delete(r.said, key) }) }

// failed counts a failure under key, and reports whether it has happened at
// least n times over at least d.
func (r *Runner) failed(key string, n int, d time.Duration) (enough bool) {
	now := r.cfg.Now()
	r.set(func() {
		t := r.troubles[key]
		if t == nil {
			t = &trouble{since: now}
			r.troubles[key] = t
		}
		t.count++
		enough = t.count >= n && now.Sub(t.since) >= d
	})
	return enough
}

func (r *Runner) worked(key string) { r.set(func() { delete(r.troubles, key) }) }

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails: the runtime ends the process instead
	return hex.EncodeToString(b[:])
}

func usd(micros int64) string { return fmt.Sprintf("$%.2f", float64(micros)/1e6) }
