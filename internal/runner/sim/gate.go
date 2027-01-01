package sim

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// A night in a project with Worklode's review gate (WL-REQ-1777). The gate, its
// loop and the status it posts are the real server's: the loop's passes are made on
// the world's clock, and the server's own GitHub client talks to the world's GitHub
// (gatehub.go). Only who reviews, and what they say, is made up (reviewers.go). All
// of this is for practice nights: the contract does not have it.
//
// Limits: the repository has a merge queue, so the server's way to merge without
// one is not played. The queue tests each change on main alone, so what the server
// says of an entry on top of another one is not played either.

// Gate is the review gate of the night's project.
type Gate struct {
	Mode string `json:"mode"` // gateAdvisory, gateEnforce, or gateOff to compare with
	// Required is whether the ruleset of main asks for the status worklode/review.
	Required bool `json:"required,omitempty"`
	// People is a project that names no reviewer agent.
	People    bool       `json:"people,omitempty"`
	Reviewers []Reviewer `json:"reviewers,omitempty"`
	// Hours is how long the server and the reviewers go on after the run's report,
	// 2 when it is not given. With Again, another run begins then.
	Hours *float64 `json:"hours,omitempty"`
	Again bool     `json:"again,omitempty"`
}

// Reviewer is how one of the two reviewers treats a task, or every task that has no
// entry of its own.
type Reviewer struct {
	By   string `json:"by"` // byAgent or byPerson
	Task string `json:"task,omitempty"`
	// AfterMin is how long a change waits before they begin to read it, and ReadMin
	// how long that takes, a minute when it is not given.
	AfterMin float64  `json:"after_min"`
	ReadMin  *float64 `json:"read_min,omitempty"`
	// Asks is how often they ask for something before they approve, and How the way
	// they do: with asksVerdict, which is the default, asksThread or asksBoth.
	Asks int    `json:"asks,omitempty"`
	How  string `json:"how,omitempty"`
	// Keeps is a reviewer who never comes back to a thread, Silent one who never
	// answers at all, and Doubts an agent that approves and wants a person to look.
	Keeps  bool `json:"keeps,omitempty"`
	Silent bool `json:"silent,omitempty"`
	Doubts bool `json:"doubts,omitempty"`
	// Always is a person who reads every change, also when nobody asks them to.
	Always bool `json:"always,omitempty"`
}

const (
	gateOff      = "off"
	gateAdvisory = "advisory"
	gateEnforce  = "enforce"

	byAgent  = "agent"
	byPerson = "person"

	asksVerdict = "verdict"
	asksThread  = "thread"
	asksBoth    = "both"
)

const (
	// ReviewSays is one thing that a reviewer does, whoever they are and whatever
	// they do else: its cause is one of reviewActs.
	ReviewSays = "review_says"
	// StatusLate has GitHub refuse the server's statuses for some minutes, and
	// StatusTwice lose its answer to them, so that they are posted twice.
	StatusLate  = "status_late"
	StatusTwice = "status_twice"
	// WebhooksLate has every delivery from then on come so many minutes late, and
	// WebhooksLost none come for so many minutes.
	WebhooksLate = "webhooks_late"
	WebhooksLost = "webhooks_lost"
	// ServerRestart ends the server's process: at once, or by its cause when it next
	// asks GitHub to land something, before or after GitHub has done it.
	ServerRestart = "server_restart"
)

var gateFaults = []string{ReviewSays, StatusLate, StatusTwice, WebhooksLate, WebhooksLost, ServerRestart}

const (
	actApproves    = "approves"
	actApprovesOld = "approves_old" // the commit before the newest one
	actAsks        = "asks"
	actAsksThread  = "asks_thread"
	actWithdraws   = "withdraws"

	diesNow    = "now"
	diesBefore = "before_order"
	diesAfter  = "after_order"
)

var (
	reviewActs = []string{actApproves, actApprovesOld, actAsks, actAsksThread, actWithdraws}
	serverDies = []string{diesNow, diesBefore, diesAfter}
)

// What a reviewer has said is something that happens to a task, too.
const (
	gateApproved = "approved"
	gateAsked    = "asked"
)

func (s *Scenario) checkGate(ids map[string]bool) error {
	g := s.Gate
	for _, f := range s.Faults {
		if g == nil && slices.Contains(gateFaults, f.Kind) {
			return unreadable("bad fault", "%s in a night with no gate", f.Kind)
		}
	}
	if g == nil {
		return nil
	}
	if !slices.Contains([]string{gateOff, gateAdvisory, gateEnforce}, g.Mode) {
		return unreadable("bad value", "gate %q", g.Mode)
	}
	if h := value(g.Hours, 0); h < 0 || h > 48 {
		return unreadable("bad value", "%v hours after the run", h)
	}
	for _, r := range g.Reviewers {
		switch {
		case r.By != byAgent && r.By != byPerson, r.By == byAgent && (g.People || r.Always), r.Task != "" && !ids[r.Task]:
			return unreadable("bad value", "reviewer %q of %q", r.By, r.Task)
		case r.AfterMin < 0 || value(r.ReadMin, 0) < 0 || r.Asks < 0, !slices.Contains([]string{"", asksVerdict, asksThread, asksBoth}, r.How):
			return unreadable("bad value", "reviewer %+v", r)
		}
	}
	return nil
}

// gateNight is what goes on around the gate in one night. It is nil in every night
// without one, and then none of its methods does anything.
type gateNight struct {
	*Gate
	w      *World
	b      *backend
	mutant Mutant

	reviewers map[string]*cli.Client // by who
	loops     api.GitHubLoops
	rng       *rand.Rand // what may as well happen a moment sooner or later

	down     bool          // the server's process is dead
	dies     string        // when it does, one of serverDies
	diesFor  time.Duration // how long it is away then
	passing  bool          // the loop is in a pass
	soon     bool          // a pass is due at once
	talking  bool          // a reviewer speaks, and what they say is not written down yet
	kicked   time.Time     // when something last happened that the loop looks at
	synced   time.Time
	lateBy   time.Duration // of webhooks
	lostTill time.Time     // of webhooks, too
	refuses  time.Time     // until when GitHub refuses statuses
	unposted bool          // GitHub asked for a status that nobody could post for longer than a run waits
	forgets  int           // answers to statuses that get lost
	outages  []stretch     // when a service was away, or an answer lost

	statuses map[string]map[string]string // commit: context: state
	posted   int                          // statuses in all
	computed map[int64]string             // what mergeable_state was last worked out for

	words   []*word
	marks   int
	reading map[string]bool // who reads what
	asks    map[string]int  // who and task: how often they have asked
	quietly bool            // the run is over: nothing pays for agents any more
	before  int             // the agents of an earlier run
	late    int             // merged after the reports
	forgot  int             // approved, and not merged by the end of it all
}

type stretch struct{ from, to time.Time }

// word is something a reviewer said that the server took.
type word struct {
	pr     *PullRequest
	by     string
	at     time.Time
	asks   bool   // else it approves
	head   string // of a verdict, the commit it is about
	mark   string // in what it asks for
	thread int64  // 0 for a verdict
	closed bool   // of a thread
	taken  bool   // it is no longer wanted: resolved before anybody answered
}

func newGate(w *World, b *backend, mutant Mutant) *gateNight {
	if w.sc.Gate == nil {
		return nil
	}
	seed := uint64(1)
	for _, c := range []byte(w.sc.ID) {
		seed = seed*31 + uint64(c)
	}
	return &gateNight{
		Gate: w.sc.Gate, w: w, b: b, mutant: mutant, rng: rand.New(rand.NewPCG(seed, 0x6a7e)), reviewers: map[string]*cli.Client{},
		statuses: map[string]map[string]string{}, computed: map[int64]string{}, reading: map[string]bool{}, asks: map[string]int{},
	}
}

func (g *gateNight) enforced() bool { return g != nil && g.Mode == gateEnforce }

// setUp gives the project its gate, and its reviewers their logins.
func (g *gateNight) setUp(ctx context.Context) error {
	if g == nil {
		return nil
	}
	settings := map[string]any{"review_gate": g.Mode}
	for who, kind := range map[string]string{byAgent: "agent", byPerson: "human"} {
		if who == byAgent && g.People {
			continue
		}
		client, _, err := g.b.actor(ctx, actorOf(who), kind)
		if err != nil {
			return err
		}
		g.reviewers[who] = client
		if who == byAgent {
			settings["review_agent"] = actorOf(who)
		} else if _, _, err := g.b.admin.AddCrewMember(ctx, projectID, actorOf(who), "member", false, false); err != nil {
			return fmt.Errorf("add the %s to the project: %w", actorOf(who), err)
		}
	}
	switch g.mutant {
	case NoGate:
		settings["review_gate"] = gateOff
	case StrictAdvice:
		settings["review_gate"] = gateEnforce
	}
	if _, _, err := g.b.admin.SetProjectSettings(ctx, projectID, settings); err != nil {
		return fmt.Errorf("set the review gate: %w", err)
	}
	return nil
}

// actorOf is a reviewer's name in Worklode.
func actorOf(who string) string { return "reviewing-" + who }

// The loop's passes.

const (
	// The server looks every 10 seconds. Here it does for a while after something
	// has happened, and else less often, because it would find nothing new.
	gateBusy  = 10 * time.Second
	gateCalm  = time.Minute
	gateIdle  = 3 * time.Minute
	gateSyncs = 3 * time.Minute
	// runWaits is how long a run waits for a review when nothing else is left.
	runWaits = 15 * time.Minute
	// deskEvery is how often a reviewer looks for work.
	deskEvery = 2 * time.Minute
)

// begin starts the loop and the reviewers with the night.
func (g *gateNight) begin() {
	if g == nil {
		return
	}
	g.kicked, g.synced = g.w.now, g.w.now
	var tick, desk func()
	tick = func() {
		g.pass()
		every := gateIdle
		switch since := g.w.now.Sub(g.kicked); {
		case since < time.Minute:
			every = gateBusy
		case since < 20*time.Minute:
			every = gateCalm
		}
		g.w.after(every, tick)
	}
	desk = func() {
		g.look()
		g.w.after(deskEvery, desk)
	}
	g.w.after(0, tick)
	g.w.after(time.Minute, desk)
}

type serverDied struct{}

// pass is what the server's loops do in one turn.
func (g *gateNight) pass() {
	if g.down || g.passing {
		return
	}
	g.passing = true
	defer func() {
		g.passing = false
		if r := recover(); r != nil {
			if _, ok := r.(serverDied); !ok {
				panic(r)
			}
		}
		select {
		case <-g.loops.ReviewKick:
			g.kicked = g.w.now
			g.passSoon(time.Second)
		default:
		}
	}()
	ctx := context.Background()
	if g.w.now.Sub(g.synced) >= gateSyncs {
		g.synced = g.w.now
		g.loops.ReviewSync(ctx)
	}
	if g.mutant == NoWaiting {
		g.landAll()
	}
	g.loops.LostPushes(ctx)
	g.loops.MergeStatus(ctx)
	if g.loops.ReviewGate(ctx) {
		g.passSoon(time.Second)
	}
}

// landAll is the server without its safeguard: it orders every merge that is
// approved.
func (g *gateNight) landAll() {
	h := g.w.hub
	for _, pr := range slices.Clone(h.prs) {
		if pr.state == "open" && pr.task != nil && g.approval(pr, pr.head) != nil && pr.green() && !pr.draft && !slices.Contains(h.queue, pr) {
			g.judgeOrder(pr, "queue")
			pr.orderedBy = theGate
			h.enqueue(pr) //nolint:errcheck // then not
		}
	}
}

// poke makes the pass that the server has asked itself for. It may fall between two
// calls of the runner, or a second after them.
func (g *gateNight) poke() {
	if g == nil || g.down {
		return
	}
	select {
	case <-g.loops.ReviewKick:
	default:
		if g.passing || g.rng.IntN(12) > 0 { // the loop's own turn can come at any time
			return
		}
	}
	g.kicked = g.w.now
	switch {
	case g.talking:
		g.passSoon(time.Duration(g.rng.IntN(2)) * time.Second)
	case !g.passing && !g.soon && g.rng.IntN(2) == 0:
		g.pass()
	default:
		g.passSoon(time.Second)
	}
}

func (g *gateNight) passSoon(d time.Duration) {
	if g.soon {
		return
	}
	g.soon = true
	g.w.after(d, func() {
		g.soon = false
		g.pass()
	})
}

// die ends the server's process, and starts another one on the same database. What
// the loop had to do again it has forgotten.
func (g *gateNight) die(away time.Duration) {
	if g.down {
		return
	}
	w := g.w
	g.down, g.dies = true, ""
	back := w.now.Add(max(away, time.Second))
	w.logf("the server dies")
	g.unposted = g.unposted || g.Required && away >= runWaits
	w.netLoss["worklode"] = maxTime(w.netLoss["worklode"], back)
	g.away(back)
	w.at(back, func() {
		if err := g.b.boot(); err != nil {
			panic(fmt.Sprintf("the server does not start again: %v", err))
		}
		w.logf("the server is back")
		g.down, g.kicked = false, w.now
		g.passSoon(0)
	})
}

// away notes that a service cannot be reached until then.
func (g *gateNight) away(until time.Time) {
	if g != nil {
		g.outages = append(g.outages, stretch{g.w.now, until})
	}
}

// delivers takes over a webhook that does not arrive now.
func (g *gateNight) delivers(event string, payload any) bool {
	if g == nil {
		return false
	}
	w := g.w
	deliver := func() {
		if g.down {
			w.logf("the server is not there for a %s event", event)
			return
		}
		g.b.deliver(event, payload)
		g.poke()
	}
	switch {
	case w.now.Before(g.lostTill) || g.down:
		w.logf("a %s event is lost", event)
	case g.lateBy > 0:
		w.after(g.lateBy, deliver)
	case g.passing && g.rng.IntN(2) == 0:
		w.after(time.Second, deliver) // GitHub's answer is first
	default:
		return false
	}
	return true
}

// strike makes a fault of the gate happen.
func (g *gateNight) strike(t *taskTruth, kind string, p Params) bool {
	w := g.w
	switch kind {
	case ReviewSays:
		if p.During != nil {
			return w.hub.acts(t, p, func(*PullRequest) { g.act(t, *p.By, *p.Cause) })
		}
		return g.act(t, *p.By, *p.Cause)
	case StatusLate:
		g.refuses = w.now.Add(minutes(*p.Minutes))
		g.unposted = g.unposted || g.Required && minutes(*p.Minutes) >= runWaits
	case StatusTwice:
		g.forgets += value(p.Calls, 1)
	case WebhooksLate:
		g.lateBy = minutes(*p.Minutes)
	case WebhooksLost:
		g.lostTill = w.now.Add(minutes(*p.Minutes))
	case ServerRestart:
		away := minutes(value(p.DownMin, 0))
		if how := value(p.Cause, diesNow); how != diesNow {
			g.dies, g.diesFor = how, away
			return true
		}
		g.die(away)
	}
	return true
}

// goOn is the time after a run's report. The server and the reviewers are still
// there, and with Again the owner starts another run after it, which goes on with
// what the first one left.
func (n *night) goOn(r *Result, first Report) error {
	w, g := n.w, n.w.gate
	if g == nil {
		return nil
	}
	n.idle()
	if g.Again {
		spent, landed := w.spent, w.countLanded()
		w.end, w.stoppedAt, w.spent, w.overBy = w.now.Add(time.Duration(w.sc.Hours*float64(time.Hour))), nil, 0, 0
		if w.hub.broken() != nil {
			for _, t := range w.order {
				t.badDeploy = nil
			}
			w.logf("a colleague mends dev")
			w.hub.mergeOther([]string{"README.md"})
		}
		agents := len(w.agents)
		g.before = agents
		if err := n.begin(nil); err != nil {
			return err
		}
		if err := n.sitAt("next", n.seats[0].machine); err != nil {
			return err
		}
		if err := n.play(); err != nil {
			return err
		}
		second, err := n.report()
		if err != nil {
			return err
		}
		var tried []*taskTruth
		for _, t := range w.order {
			if slices.ContainsFunc(w.agents[agents:], func(a *Agent) bool { return a.task == t }) {
				tried = append(tried, t)
			}
		}
		w.scoreReport(second, tried)
		for place, id := range first.Places {
			if second.Places[place] == "" {
				second.Places[place] = id
			}
		}
		w.scoreLostWork(&Result{}, second)
		r.SpentAgain, r.LandedAgain = w.spent, w.countLanded()-landed
		w.spent += spent
		n.idle()
	}
	n.judgeGateEnd()
	r.LandedLate, r.Forgotten, r.unposted = g.late, g.forgot, g.unposted
	r.Findings, r.Trace = w.found, w.trace
	return nil
}

func (w *World) countLanded() (sum int) {
	for _, t := range w.order {
		if len(t.merges) > 0 {
			sum++
		}
	}
	return sum
}

// idle lets the hours after a run pass.
func (n *night) idle() {
	w, g := n.w, n.w.gate
	g.quietly = true
	before := w.countLanded()
	for until := w.now.Add(time.Duration(value(g.Hours, 2) * float64(time.Hour))); w.now.Before(until); {
		w.Advance(minTime(until, w.now.Add(5*time.Minute)))
		if !g.down {
			n.b.sweep()
		}
	}
	g.quietly = false
	g.late += w.countLanded() - before
}

// attemptRow is an attempt as the server has it.
type attemptRow struct {
	model.RunAttempt
	run int64
}

// attemptsOf reads all attempts at a task, over all runs of the night, oldest first.
func (n *night) attemptsOf(t *taskTruth) []attemptRow {
	var out []attemptRow
	for _, id := range n.runs {
		r, err := n.b.person.Run(context.Background(), id)
		if err != nil {
			panic(fmt.Sprintf("simulator: %v", err))
		}
		for _, a := range r.Attempts {
			if a.Task == t.ref {
				out = append(out, attemptRow{a, id})
			}
		}
	}
	slices.SortFunc(out, func(a, b attemptRow) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

// answeredAt is what the server says to the runner of what was answered.
var answeredAt = regexp.MustCompile(`,"answered_at":"[^"]*"`)

// jsonOf is a value as GitHub sends it.
func jsonOf(v any) []byte {
	out, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("simulator: %v", err))
	}
	return out
}
