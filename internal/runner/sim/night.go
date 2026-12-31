package sim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// night is the new way to work through a night: the real server with its
// store, the real runner with the real rules, repository and meter. Only
// GitHub, the sandboxes and the model provider are the world's.
type night struct {
	w      *World
	b      *backend
	run    int64
	runs   []int64 // all of them
	seats  []*seat
	mutant Mutant
	// attempts are the ones whose claim the world has been told about.
	attempts map[int64]bool
	branches map[*taskTruth]string
	waits    waitLog
	lostTo   map[int64]string // by attempt, why it ended without landing
	prompts  []told
	oneByOne bool // the next run works on one task at a time
}

// seat is one runner and the machine it works on. Its process may die and be
// started again.
type seat struct {
	n       *night
	run     int64
	name    string
	machine *machine
	dir     string // the state directory
	proc    *process
	runner  *runner.Runner
	playing bool // a pass is under way
	over    bool // it left by itself
	coming  bool // it died, and is started again later
}

const (
	// passEvery is the pause between two passes while something goes on. The
	// real runner makes one every 15 seconds, and here one follows at once for
	// as long as passes change anything.
	passEvery = time.Minute
	passAgain = 15 * time.Second
	// passQuiet is the pause while nothing at all goes on.
	passQuiet = 5 * time.Minute
	// windDown is how long after its last hour a run may take to end. The
	// morning report is read then at the latest.
	windDown = 2 * time.Hour
)

// PlayNight plays a scenario with the new controller.
func PlayNight(sc *Scenario, opt Options) *Result {
	r := playNight(sc, opt)
	if sc.Gate != nil && sc.Gate.Mode == gateAdvisory && r.Broken == nil && (opt.Mutant == "" || opt.Mutant == StrictAdvice) {
		withoutGate(sc, opt, r)
	}
	return r
}

func playNight(sc *Scenario, opt Options) *Result {
	return play(sc, opt, "new", func(w *World, b *backend) (*Result, error) {
		n := newNight(w, b, opt.Mutant)
		defer n.close()
		if err := n.start(); err != nil {
			return nil, err
		}
		if err := n.play(); err != nil {
			return nil, err
		}
		report, err := n.report()
		if err != nil {
			return nil, err
		}
		r := w.score("new", report)
		return r, n.goOn(r, report)
	})
}

func newNight(w *World, b *backend, mutant Mutant) *night {
	n := &night{w: w, b: b, mutant: mutant, attempts: map[int64]bool{}, branches: map[*taskTruth]string{}, waits: waitLog{}, lostTo: map[int64]string{}}
	w.ctl, w.awake = n, n.awake
	b.sawCall = n.sawCall
	return n
}

// start is the evening: the owner starts a run and the runner.
func (n *night) start() error {
	if err := n.begin(nil); err != nil {
		return err
	}
	n.w.arm()
	n.w.gate.begin()
	return n.sit("first")
}

// begin is the owner starting a run, on the tasks named when there are any.
func (n *night) begin(named []string) error {
	l := n.w.sc.Limits
	agents := l.MaxAgents
	if n.oneByOne {
		agents = 1
	}
	r, _, err := n.b.person.StartRun(context.Background(), model.StartRunInput{
		PolicyVersion: run.PolicyVersion,
		Limits: model.RunLimits{
			Projects: []string{projectID}, Kinds: n.kinds(), Tasks: named, MaxAgents: agents,
			BudgetMicros: micros(l.BudgetUSD), TaskMicros: min(micros(l.PerTaskUSD), micros(l.BudgetUSD)),
			ExpiresAt: n.w.end, MaxRestarts: 2, MaxRepairs: 3, MayMerge: true,
		},
	})
	if err != nil {
		return fmt.Errorf("start the run: %w", err)
	}
	n.run = r.ID
	n.runs = append(n.runs, r.ID)
	return nil
}

func (n *night) kinds() []string {
	if n.mutant == NoEligibility {
		return nil
	}
	return kindsForAgents()
}

// sit puts a runner on a machine of its own and starts it.
func (n *night) sit(name string) error {
	m, err := newMachine(n.w, filepath.Join(n.w.root, "m"+fmt.Sprint(len(n.seats)+1)), n.mutant)
	if err != nil {
		return err
	}
	return n.sitAt(name, m)
}

// sitAt starts a runner on a machine that is there already.
func (n *night) sitAt(name string, m *machine) error {
	s := &seat{n: n, run: n.run, name: name, machine: m, dir: filepath.Join(m.dir, "state")}
	n.seats = append(n.seats, s)
	return s.boot()
}

// boot starts the runner's process.
func (s *seat) boot() error {
	n := s.n
	s.proc = &process{name: s.name + " runner"}
	s.over = false
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	if err := unlocked(s.machine.plug); err != nil {
		return fmt.Errorf("start the meter: %w", err)
	}
	git, err := runner.NewRepo(runner.RepoConfig{
		Dir: filepath.Join(s.machine.dir, "repo.git"), URL: n.w.hub.remote, DefaultBranch: mainBranch,
		AuthorName: "Worklode", AuthorEmail: "worklode@example.com", Now: n.w.Now,
	})
	if err != nil {
		return err
	}
	cfg := runner.Config{
		RunID: s.run, StateDir: s.dir, Repository: repoName,
		Server:        n.server(s.proc),
		GitHub:        githubPort{n.w.hub, s.proc},
		Repo:          repoPort{git, n.w.hub, s.proc},
		Launcher:      launcherPort{s.machine, s.proc},
		Meter:         meterPort{s.machine, s.proc},
		Now:           n.w.Now,
		Sleep:         s.sleep,
		Panicked:      func(v any) { panic(v) }, // the process died, or the night is broken
		PolicyVersion: run.PolicyVersion,
		Decide:        run.Decide,
		Remember:      run.Remember,
		Review:        run.ReviewReason,
		PRText: func(a model.RunAttempt, r runner.Result) (title, body string) {
			return run.PRText(run.PRInput{Task: a.Task, TaskTitle: string(a.TaskTitle), Title: r.Title, Body: r.Body, Note: r.Note})
		},
		Prompt: func(p model.AgentPurpose, a model.RunAttempt, check *run.Check, want *run.Requests) (string, error) {
			text := string(p) + " " + a.Task
			if n.w.gate != nil && check != nil {
				text += failing + check.Name
			}
			if want != nil {
				for _, c := range want.Comments {
					text += "\n" + c.By + ": " + c.Text
				}
			}
			head := ""
			if pr := n.w.hub.byNumber(a.PRNumber); pr != nil {
				head = pr.head
			}
			n.prompts = append(n.prompts, told{a.Task, text, head})
			return text, nil
		},
		Env: func(taskToken, meterKey string) map[string]string {
			return map[string]string{
				"LODE_SERVER": serverURL, "LODE_TOKEN": taskToken,
				envMeterKey: meterKey, "ANTHROPIC_MODEL": microModel, "CLAUDE_CODE_MAX_OUTPUT_TOKENS": "32000",
				"GIT_AUTHOR_NAME": "Worklode", "GIT_AUTHOR_EMAIL": "worklode@example.com",
			}
		},
		Log: func(line string) { n.w.logf("%s: %s", s.proc.name, line) },
	}
	n.w.hub.mute, n.w.hub.allDrafts = n.mutant == NoAnswers, n.mutant == NoDraft
	if n.mutant == NoReview {
		cfg.Review = func(run.Diff) string { return "" }
	}
	s.proc.play(func() {
		s.playing = true
		err = unlocked(func() (err error) {
			s.runner, err = runner.New(cfg)
			return err
		})
	})
	s.playing = false
	if s.proc.dead {
		s.bury()
		return nil
	}
	return err
}

// sleep passes the time that the runner waits for within a pass, which it does for a
// second where there is a review gate. The pause between two passes is play's.
func (s *seat) sleep(_ context.Context, d time.Duration) error {
	s.proc.check()
	if s.n.w.gate == nil {
		return errors.New("the simulator makes the passes")
	}
	s.n.w.Advance(s.n.w.now.Add(d))
	s.proc.check()
	return nil
}

// unlocked waits, in real time, for a lock that the last process has let go
// of. Another night's git command that is just being started holds a copy of
// every file this program has open, locks included, for a moment.
func unlocked(open func() error) error {
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		err := open()
		if err == nil || !strings.Contains(err.Error(), "another ") || time.Now().After(deadline) {
			return err
		}
	}
}

// pass lets the runner make one pass.
func (s *seat) pass() {
	if s.over || s.proc.dead || s.runner == nil {
		return
	}
	s.playing, s.proc.acted = true, false
	s.proc.play(func() {
		done, err := s.runner.Pass(context.Background())
		if done || err != nil {
			s.n.w.logf("%s leaves: done %v, %v", s.proc.name, done, err)
			s.over, s.n.w.leftAt = true, s.n.w.now
		}
	})
	s.playing = false
	if s.proc.dead || s.over {
		s.bury()
	}
}

// bury is what the system does when the process has ended: its lock on the
// state directory and the meter's sockets are gone.
func (s *seat) bury() {
	if s.runner != nil {
		s.runner.Close()
		s.runner = nil
	}
	s.machine.unplug()
}

// play makes passes until the run is over and the night too.
func (n *night) play() error {
	w := n.w
	began := time.Now()
	limit := w.end.Add(windDown)
	swept := w.now
	for {
		acted := false
		for _, s := range n.seats {
			s.pass()
			acted = acted || s.proc.acted
		}
		if !w.now.Before(limit) || !w.now.Before(w.end) && n.ended() || n.proven() {
			return nil
		}
		if time.Since(began) > slowest {
			return errTooSlow
		}
		var next time.Time
		switch {
		case n.quiet():
			next = w.quietUntil(passQuiet)
			next = maxTime(next, w.now.Add(passAgain))
		case acted:
			next = w.now.Add(passAgain)
		default:
			// What happens on its own happens on the minute.
			next = w.now.Truncate(passEvery).Add(passEvery)
		}
		passed, since := n.watch(), w.now
		w.Advance(minTime(next, limit))
		passed(w.now.Sub(since))
		if w.now.Sub(swept) >= time.Minute && (w.gate == nil || !w.gate.down) {
			swept = w.now
			n.b.sweep()
		}
	}
}

// proven is whether a mutant has broken its rule. Its night ends there: two
// runners without a fence pay for one agent after another until the morning.
func (n *night) proven() bool {
	return slices.ContainsFunc(Mutants, func(m Lack) bool {
		return m.Name == n.mutant && slices.ContainsFunc(n.w.found, func(f Finding) bool { return f.Rule == m.Rule })
	})
}

func maxTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// quiet is whether the run has nothing under way. The runner still asks for
// work now and then.
func (n *night) quiet() bool {
	if len(n.w.liveAgents()) > 0 {
		return false
	}
	r, err := n.b.person.Run(context.Background(), n.run)
	return err == nil && !slices.ContainsFunc(r.Attempts, func(a model.RunAttempt) bool { return a.EndedAt == nil })
}

// ended is whether the run is over and every runner has left that lives or
// comes back.
func (n *night) ended() bool {
	r, err := n.b.person.Run(context.Background(), n.run)
	if err != nil || r.State != model.RunEnded {
		return false
	}
	return !slices.ContainsFunc(n.seats, func(s *seat) bool { return s.coming || !s.over && !s.proc.dead && s.runner != nil })
}

func (n *night) over() bool { return n.ended() }

func (n *night) close() {
	for _, s := range n.seats {
		s.bury()
		s.machine.close()
	}
}

// claimed tells the world that the server has given a task to the run.
func (n *night) claimed(a *model.RunAttempt) {
	if a == nil || n.attempts[a.ID] {
		return
	}
	n.attempts[a.ID] = true
	t := n.w.byRef[a.Task]
	n.branches[t] = a.Branch
	n.w.emit(t, "claimed")
}

// sawCall reads claims off the server's answers, so one whose answer is lost
// counts.
func (n *night) sawCall(method, path string, status int, body []byte) {
	if method != "POST" || status/100 != 2 || !strings.HasSuffix(path, "/attempts") {
		return
	}
	var resp model.NextAttemptResponse
	if json.Unmarshal(body, &resp) == nil {
		n.claimed(resp.Attempt)
	}
}

// kill ends the first runner's process, and starts it again on the same
// machine. The process is the runner; the sandboxes are not in it.
func (n *night) kill(down time.Duration, agentsToo bool) {
	i := slices.IndexFunc(n.seats, func(s *seat) bool { return !s.proc.dead && !s.over })
	if i < 0 {
		return
	}
	s := n.seats[i]
	s.proc.dead = true
	n.w.logf("%s dies", s.proc.name)
	if agentsToo {
		for _, b := range s.machine.boxes {
			b.agent.end(agentDead)
		}
	}
	if !s.playing {
		s.bury()
	}
	s.coming = true
	n.w.after(down, func() {
		s.coming = false
		if err := s.boot(); err != nil {
			panic(fmt.Sprintf("%s does not start again: %v", s.proc.name, err))
		}
	})
}

// awake is since when a runner has been at work, or zero when none is. One that
// only waits for the run, because another one drives it, is not.
func (n *night) awake() time.Time {
	if !slices.ContainsFunc(n.seats, func(s *seat) bool { return s.proc == n.b.driver && !s.proc.dead && !s.over }) {
		return time.Time{}
	}
	return n.b.drivesFrom
}

// second starts another runner for the same run, on another machine.
func (n *night) second() {
	n.w.after(0, func() {
		if err := n.sit("second"); err != nil {
			panic(fmt.Sprintf("the second runner does not start: %v", err))
		}
	})
}

// stop is the owner stopping the run.
func (n *night) stop() {
	if n.mutant == NoStop {
		return
	}
	if _, _, err := n.b.person.StopRun(context.Background(), n.run, model.EndRunInput{}); err != nil {
		n.w.logf("the run cannot be stopped: %v", err)
	}
}

func (n *night) branch(t *taskTruth) string        { return n.branches[t] }
func (n *night) expireLease(t *taskTruth) bool     { return n.b.expireLease(t) }
func (n *night) order(t, after *taskTruth) error   { return n.b.order(t, after) }
func (n *night) personClaims(t *taskTruth) bool    { return n.b.personClaims(t) }
func (n *night) webhook(event string, payload any) { n.b.webhook(event, payload) }

// telemetry is the agents' own cost reports. The run never reads them: its
// money is counted by the meter. So a late one can change nothing, and none is
// sent.
func (n *night) telemetry(*Agent, int64) {}

func (n *night) committed(*Agent)    {}
func (n *night) agentStopped(*Agent) {}

// report is the morning report, as the server gives it to the owner.
func (n *night) report() (Report, error) {
	rep, _, err := n.b.person.RunReport(context.Background(), n.run)
	if err != nil {
		return Report{Why: err.Error()}, nil //nolint:nilerr // a report that cannot be read is a finding
	}
	out := Report{Given: true, CostMicros: rep.Run.SpentMicros + rep.Run.OverspentMicros - rep.Run.UnconfirmedMicros,
		UnconfirmedMicros: rep.Run.UnconfirmedMicros, Places: map[string]string{}, Notes: map[string]string{}, Reasons: map[string]string{}}
	n.judgeReport(rep)
	list := func(items []model.RunReportItem) []string {
		var ids []string
		for _, item := range items {
			t := n.w.byRef[item.Task]
			ids = append(ids, t.ID)
			n.w.logf("report on %s: %s %s; saved at %q; %s", t.ID, item.State, item.Reason, item.SavedAt, item.Note)
			out.Notes[t.ID] += item.SavedAt + "\n" + item.Note
			out.Reasons[t.ID] = string(item.Reason)
			for _, place := range placesIn(item.SavedAt + "\n" + item.Note) {
				out.Places[place] = t.ID
			}
		}
		return ids
	}
	out.Landed, out.NeedsYou, out.Underway = list(rep.Landed), list(rep.NeedsYou), list(rep.Underway)
	if n.mutant == Lies {
		out.Landed, out.NeedsYou = append(out.Landed, out.NeedsYou...), nil
	}
	out.Top = rep.Run.EndNote
	n.w.logf("report: landed %v, needs you %v, underway %v, $%.2f and up to $%.2f more",
		out.Landed, out.NeedsYou, out.Underway, usd(out.CostMicros), usd(out.UnconfirmedMicros))
	return out, nil
}

var absolutePath = regexp.MustCompile(`/[^\s(),]+`)

// placesIn is every file or directory a sentence names that is there.
func placesIn(text string) []string {
	var out []string
	for _, p := range absolutePath.FindAllString(text, -1) {
		p = strings.TrimRight(p, ".:;")
		if _, err := os.Stat(p); err == nil {
			out = append(out, p)
		}
	}
	return out
}
