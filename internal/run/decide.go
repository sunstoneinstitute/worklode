package run

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// The limits the rules use. A run's own limits are in model.RunLimits.
const (
	// hangLimit is how long an agent may show no sign of life. One command an
	// agent runs may take ten minutes, and one long answer of the model five
	// more, and neither shows. Killing a healthy agent costs a restart and the
	// money to read everything again. Waiting five minutes longer for a dead
	// one costs five minutes and no money.
	hangLimit = 20 * time.Minute
	// startLimit is how long a paid launch may go without a sandbox.
	startLimit = 2 * time.Minute

	// agentGrace is how long an agent may go on after the run's time is up.
	// Its money is reserved already and most of its work is done, so stopping
	// it at once wastes both. The end of the run must still be near, so it gets
	// this long or its reservation, whichever is used up first.
	agentGrace = 30 * time.Minute
	// queueGrace is how long after the run's time is up a change that is in the
	// merge queue already may still land, and one whose checks still run may
	// show whether it is ready. No merge begins in this time.
	queueGrace = 60 * time.Minute

	deployLimit = 30 * time.Minute // for a merge to be confirmed on dev
	stuckLimit  = 90 * time.Minute // for checks, a queue or a push that never end

	outageLimit = 90 * time.Minute // for a shared or infrastructure failure
	probeEvery  = 10 * time.Minute // one held change is retried this often

	nextEvery  = time.Minute      // between two questions for a task
	retryMerge = time.Minute      // between two tries to queue a pull request
	mergeLimit = 30 * time.Minute // for GitHub to accept a merge
	// refusedLimit is how long the server may refuse a launch it counts as one
	// restart too many.
	refusedLimit = 10 * time.Minute
	// rebasePause is how long after a rebase a conflict is another one.
	rebasePause = 10 * time.Minute
	// lagLimit is how long GitHub may go on showing an older head after a push.
	lagLimit = 2 * time.Minute
	// noChecks is how long a pull request may show no check at all, and lateChecks
	// how long a draft may show a required one that nothing has begun.
	noChecks   = 10 * time.Minute
	lateChecks = 30 * time.Minute

	// letGoLimit is how long the merge queue may keep a change after the run is
	// over.
	letGoLimit = 10 * time.Minute

	maxLost          = 5         // launches lost to an outage, per task
	maxBroke         = 3         // launches that ran out of money, per task
	maxDequeues      = 4         // times the merge queue may throw a change out
	followUpMicros   = 1_000_000 // the least the server starts a resume, repair or rebase with
	littleMicros     = 250_000   // a launch that spent less has done nothing worth the name
	relaunchLostWait = time.Minute
)

// infraWaits are the pauses before a failure of the infrastructure is
// repeated. The last one goes on until outageLimit.
var infraWaits = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute}

// Decide returns what to do now. It is called every few seconds. The same
// facts give the same actions, and an action that shows in the facts is not
// asked for again.
//
// The actions of one attempt are in order. When one fails, the runner leaves
// out the rest of that attempt's actions; the next pass asks again. That
// matters most for a merge: the state "merging" is written first, and the
// server refuses it once the run is stopped, so a merge never follows a stop
// this pass did not know about.
//
// For each open attempt the first row that holds decides.
//
//	Worklode is down                     nothing, unless the run is over: kill, and leave the merge queue
//
//	with a launch open or a sandbox alive:
//	  dead, with a result                settle with it
//	  dead, out of money                 settle as budget
//	  its workspace is being made ready  wait
//	  dead, never started                settle as killed after 2 minutes
//	  dead, during an outage             settle as killed, which costs no restart
//	  dead                               settle as crashed
//	  alive, with a result               kill, settle with it
//	  alive, and it has no reason to be  kill: run stopped, 30 minutes past its time,
//	                                     task taken, pull request merged or closed
//	  alive, out of money                kill as budget
//	  alive, no progress for 20 minutes  kill as hung, unless the model was down
//	  alive                              let it work
//
//	work not saved                       settle again, which saves it
//	merged, by anybody                   state merged; then by its deploy to dev:
//	  confirmed, also by a later one     landed
//	  failed                             redeploy: at once, after 10 and 30 minutes, then every hour
//	  failed, and it is over             park "deploy"
//	GitHub is down                       wait; once the run is over, park
//	taken, or the head is not ours       park "taken"
//	it goes to, or merged into, another
//	  branch than the default one        park "taken"
//	a person took it out of the queue,
//	  or made it a draft again           park "taken"
//	pull request closed                  park "closed"
//	an earlier run finished it, and
//	  somebody asked for a change since  park "review"
//	part of its work is lost             park "unsaved"
//	run over, a review is open, or held
//	  by a failed deploy or by the
//	  deploy order, and queued           leave the merge queue
//	changes are asked for in Worklode,
//	  or the approval is gone, and queued leave the merge queue
//	run over                             park, as "stopped" unless there is a better reason:
//	                                     a finished change that needs a person parks as "review",
//	                                     unless a check of it fails
//
//	by how the last launch ended:
//	  blocked                            park "blocked"
//	  crashed, hung                      resume, or park "crashed" after max_restarts
//	  budget                             resume if there is money for more than last time,
//	                                     else park "task-budget", or "budget" when the run has no more
//	  killed                             resume, or park "outage" after five
//	  done, without a change             park "no-change", or "unsaved" when work is known elsewhere
//	  done, and not pushed               publish
//
//	by the pull request:
//	  in the merge queue                 wait
//	  changes are asked for in Worklode
//	    since the last agent began       repair with the words, or park "review" when the repairs are used up
//	  conflicts with main, time is up    park "stopped"
//	  conflicts with main                rebase; then an agent; then park "conflict"
//	  no check has begun on the draft    wait 10 minutes, or 30 when one is
//	                                     required, then park "review"
//	  checks still run                   wait
//	  a check failed, time is up         park "stopped", or "checks" when the repairs are used up
//	  a check failed                     by Classify: repeat, hold, repair, or park "checks" or "outage";
//	                                     a repeat waits for the other jobs of the workflow run
//	  green, needs a person, or a review
//	    is open                          park "review"
//	  green, the run may not merge       park "merge-off"
//	  green, the review gate wants a
//	    person                           park "review"
//	  green, time is up, and another
//	    task has to be deployed first    park "waits": a later run merges it
//	  green, time is up, and not
//	    approved yet                     park "waits"
//	  green, time is up                  park "stopped", ready to merge
//	  green, held by a failed deploy or
//	    by the deploy order              wait
//	  green, thrown out of the queue     queue again, rebase or repair
//	  green, and still a draft           make it ready
//	  green, and not approved yet        wait
//	  green                              merge
//
// Whatever of this keeps a change from its merge also takes it out of the merge
// queue at once, while an agent works on it or Worklode is down as well: the
// queue does not wait for the run.
//
// Launches share what is left of the money and the agents: a rebase before a
// repair before a resume, and all of them before a new task. When nothing is
// open the run ends, or asks for the next task. Nothing is launched and no task
// is asked for while GitHub is down, since a workspace comes from there.
//
// A change that waits costs nothing. What waits because GitHub, its runners or
// the merge queue serve nobody waits as long as the run may still merge. What
// is stuck alone while others get through is parked after 90 minutes.
//
// While a failed deploy to dev is tried again, nothing else merges. When three
// repeats did not help, a change that depends on it stays held: one that shares
// a folder with it, that concerns everything, such as stored data, the deploy or
// CI settings, or that an agent worked on after it merged. The others merge one
// at a time, each once the one before it is on dev. When a second deploy fails
// too, nothing merges until one is confirmed. deploy.go has the details.
//
// A task may have to be deployed after others (deployDependsOn, WL-REQ-1901). Its
// change is built, checked and repaired like any other, and merges only when the
// server says that nothing holds it. No answer, or an old one, holds it too.
// deployorder.go has the details. What still waits when the run ends comes back
// to a later run without an agent. It merges there like any other, unless a
// person has asked for a change in the meantime.
//
// Where a project enforces the review gate (WL-REQ-1777), a change also waits until
// a reviewer has approved its newest commit. It is made ready before that, or
// nobody would look at it. A verdict is no check, and never an outage. What somebody
// asks for in Worklode is given to one agent; after that the change waits for them
// to look again. When nothing else is under way for 15 minutes, the change is left
// to the server, which merges it once it is approved. reviewgate.go has the details.
//
// When it is known that the model does not come back in the time the run has
// left, as with a limit of a plan, nobody waits for it: agents are stopped,
// what still needs one is parked "stopped", and finished changes go on to their
// merge. The run ends once nothing is open.
//
// A run ends in one of two ways. When a person stops it, it is over at once.
// When its time is up, whether or not the server has closed it already,
// nothing begins any more: no agent, no merge, no rebase, no repeat of a check.
// What is under way may end: an agent that runs gets up to 30 minutes, and a
// change in the merge queue or with checks still running up to 60. Then the run
// is over. A merged change is followed to dev in any case, but no deploy is
// repeated. A person's stop counts also after the time is up.
func Decide(f Facts) []Action {
	p := newPass(f)
	var groups, launches [][]Action
	for _, a := range p.open {
		g := p.guarded(a, p.attempt)
		if len(g) == 0 {
			continue
		}
		if g[len(g)-1].Kind == ActLaunch {
			launches = append(launches, g)
		} else {
			groups = append(groups, g)
		}
	}
	started, waiting := p.start(launches)
	groups = append(groups, started...)
	slices.SortStableFunc(groups, func(a, b []Action) int { return cmp.Compare(rank(a), rank(b)) })
	actions := append(slices.Concat(groups...), p.next(waiting)...)
	for i, act := range actions {
		if act.Kind == ActPark {
			actions[i].Hold = p.holds(p.open[slices.IndexFunc(p.open, func(a Attempt) bool { return a.ID == act.AttemptID })])
		}
	}
	return actions
}

// guarded keeps a mistake in the rules to the one attempt it happens on. The
// same facts come back on every pass, so the attempt cannot go on.
func (p *pass) guarded(a Attempt, decide func(Attempt) []Action) (g []Action) {
	defer func() {
		r := recover()
		switch {
		case r == nil:
		case a.Sandbox.Agent == nil && !a.Sandbox.Alive:
			g = park(a, model.ParkOutage, because("the runner's own rules failed on it", fmt.Sprint(r)))
		case p.over:
			g = []Action{one(a, ActKill, "the run is over")}
			g[0].Outcome = model.AgentKilled
		default:
			g = nil // its agent may finish
		}
	}()
	return decide(a)
}

// rank orders the attempts' actions in a pass: first what stops something,
// then what frees money, then what finishes work, then what starts it.
func rank(g []Action) int {
	order := []ActionKind{ActUnqueue, ActKill, ActSettle, ActPark, ActMerge, ActReady, ActPublish, ActRebase, ActRerun, ActRedeploy, ActLaunch}
	best := len(order)
	for _, a := range g {
		if i := slices.Index(order, a.Kind); i >= 0 {
			best = min(best, i)
		}
	}
	return best
}

// pass is one call of Decide: the facts, and what several rules need from them.
type pass struct {
	Facts
	open []Attempt // not final, by id
	// stopped is whether the run ended before its time was up, over whether it
	// did or its time and the grace after it are up.
	stopped, over bool
	// expired is whether the run's time is up, late whether nothing may begin
	// any more: it is, or the run was stopped.
	expired, late bool
	// deploys are the repositories with a failed deploy.
	deploys map[string]*deploys
	// inOrder are the changes that wait for another task, and for nothing else.
	inOrder map[int64]bool
	// inReview are those that wait for their review alone, with what for.
	inReview map[int64]string
	// depends keeps what dependsOn said, by the two attempts.
	depends map[[2]int64]string
	// failing are the signatures of the failures each open attempt shows, red
	// those of its own head only, and onMain those of each default branch.
	failing, red map[int64]map[string]bool
	onMain       map[string]map[string]bool
	signed       map[signKey]reading
	// ill are the open attempts with a check that fails for the
	// infrastructure's fault.
	ill map[int64]bool
	// slots and money are what is left for launches in this pass.
	slots int
	money int64
}

func newPass(f Facts) *pass {
	l := f.Run.Limits
	ended := f.Run.State == model.RunEnded
	p := &pass{
		Facts:   f,
		stopped: ended && f.Run.EndReason != model.RunEndExpired,
		expired: ended && f.Run.EndReason == model.RunEndExpired,
		inOrder: map[int64]bool{}, inReview: map[int64]string{},
		depends: map[[2]int64]string{},
		failing: map[int64]map[string]bool{},
		red:     map[int64]map[string]bool{},
		signed:  map[signKey]reading{},
		ill:     map[int64]bool{},
		onMain:  map[string]map[string]bool{},
		slots:   l.MaxAgents,
		money:   l.BudgetMicros - f.Run.SpentMicros - f.Run.ReservedMicros - f.Run.OverspentMicros,
	}
	if !l.ExpiresAt.IsZero() && !f.Now.Before(l.ExpiresAt) {
		p.expired = true
	}
	p.over = p.stopped || p.expired && !f.Now.Before(l.ExpiresAt.Add(queueGrace))
	p.late = p.stopped || p.expired
	for _, a := range f.Attempts {
		if a.State == model.AttemptLanded || a.State == model.AttemptParked {
			continue
		}
		if last := lastAgent(a); a.Sandbox.Agent == nil && last != nil && last.EndedAt == nil && last.Outcome == "" {
			a.Sandbox.Agent = last // the server holds a launch open
		}
		if a.Earlier != nil && a.Earlier.Review != "" && a.Change.Review == "" {
			a.Change.Review = because("an earlier run left it for a person's review", a.Earlier.Review)
		}
		p.open = append(p.open, a)
	}
	slices.SortStableFunc(p.open, func(a, b Attempt) int { return cmp.Compare(a.ID, b.ID) })
	for _, a := range p.open {
		if a.Sandbox.Agent != nil || a.Sandbox.Alive {
			p.slots--
		}
		if a.PR != nil && a.PR.Open {
			p.readChecks(a)
		}
	}
	for repo, checks := range f.MainChecks {
		p.onMain[repo] = map[string]bool{}
		for _, c := range checks {
			p.onMain[repo][p.sign(c)] = true
		}
	}
	p.readDeploys()
	return p
}

// since is how long ago the latest of the given times was, not counting time
// before the named services last came back. A pause before something is repeated
// names no service: the start of the runner counts as such a return, and one
// that is restarted every few minutes would never get to the repeat.
func (p *pass) since(services []Service, times ...time.Time) time.Duration {
	latest := time.Time{}
	for _, s := range services {
		times = append(times, p.BackAt[s])
	}
	for _, t := range times {
		if t.After(latest) {
			latest = t
		}
	}
	if latest.IsZero() {
		return 0 // nothing to count from
	}
	return p.Now.Sub(latest)
}

var (
	agentNeeds  = []Service{ServiceModel, ServiceWorklode}
	launchNeeds = []Service{ServiceModel, ServiceWorklode, ServiceGitHub}
	hubNeeds    = []Service{ServiceGitHub, ServiceWorklode}
	deployNeeds = []Service{ServiceGitHub, ServiceWorklode, ServiceDev}
)

func one(a Attempt, kind ActionKind, note string) Action {
	return Action{Kind: kind, AttemptID: a.ID, Note: oneLine(note)}
}

func park(a Attempt, why model.ParkReason, note string) []Action {
	act := one(a, ActPark, note)
	act.Park = why
	return []Action{act}
}

func launch(a Attempt, why model.AgentPurpose, note string) []Action {
	act := one(a, ActLaunch, note)
	act.Purpose = why
	return withState(a, model.AttemptWorking, act)
}

// withState puts a change of state before the actions, when there is one.
func withState(a Attempt, s model.AttemptState, then ...Action) []Action {
	if a.State == s {
		return then
	}
	act := one(a, ActState, "")
	act.State = s
	return append([]Action{act}, then...)
}

// attempt is the table in Decide's comment.
func (p *pass) attempt(a Attempt) []Action {
	pr := ownPR(a)
	acts := p.step(a, pr)
	leaves := func(act Action) bool { return act.Kind == ActUnqueue || act.Kind == ActPark }
	if pr == nil || !pr.Queued || pr.Merged || p.Down[ServiceGitHub] || slices.ContainsFunc(acts, leaves) {
		return acts
	}
	// The merge queue goes on whatever else is done for it now.
	if why := p.objection(a, pr); why != "" {
		return append([]Action{one(a, ActUnqueue, why)}, acts...)
	}
	return acts
}

const reviewOpen = "a review is open on its pull request"

// objection says why a change must not stay in the merge queue, or nothing. It
// is not asked whether the change needs a person: one may have queued it.
func (p *pass) objection(a Attempt, pr *PullRequest) string {
	_, gone := p.goneFor(a, pr)
	switch {
	case p.over:
		return "the run is over"
	case gone != "":
		return gone
	case pr.ReviewOpen:
		return reviewOpen
	case a.HeadSHA != "" && pr.HeadSHA != a.HeadSHA && pr.HeadSHA != a.Change.SHA:
		return "the merge queue has another commit than the newest of this run" // whose it is shows later
	}
	return cmp.Or(p.held(a), p.order(a), p.objects(a))
}

// step decides on one attempt, without a look at the merge queue in the states
// in which nothing else depends on it.
func (p *pass) step(a Attempt, pr *PullRequest) []Action {
	if p.Down[ServiceWorklode] {
		switch {
		case !p.over:
		case a.Sandbox.Alive:
			act := one(a, ActKill, "the run is over")
			act.Outcome = cmp.Or(a.Sandbox.Result, model.AgentKilled)
			return []Action{act}
		case pr != nil && pr.Queued && !pr.Merged && !p.Down[ServiceGitHub]:
			return []Action{one(a, ActUnqueue, "the run is over")}
		}
		return nil
	}
	if a.Sandbox.Agent != nil || a.Sandbox.Alive {
		return p.sandbox(a, pr)
	}
	last := lastAgent(a)
	if a.Change.Unsaved && last != nil {
		act := one(a, ActSettle, "its last work is not saved yet")
		act.Outcome = last.Outcome
		return []Action{act}
	}
	if a.State == model.AttemptMerged || pr != nil && isMerged(a) {
		return p.merged(a)
	}
	if p.Down[ServiceGitHub] {
		return p.withoutGitHub(a, last)
	}
	if gone := p.gone(a, pr); gone != nil {
		return gone
	}
	why := cmp.Or(p.held(a), p.order(a))
	// Until the queue shows it or has thrown it out, a merge asked for a moment
	// ago may still come, and nobody would look at it once it is parked.
	refused := pr != nil && pr.Dequeued && p.Now.Sub(a.UpdatedAt) >= retryMerge
	coming := p.over && a.State == model.AttemptMerging && !refused
	switch {
	case p.over:
		why = "the run is over"
	case pr != nil && pr.ReviewOpen:
		why, coming = reviewOpen, a.State == model.AttemptMerging && !pr.Dequeued
	case pr != nil && why == "":
		why = p.objects(a)
		coming = why != "" && a.State == model.AttemptMerging && !pr.Dequeued
	}
	if held := p.overFor() >= letGoLimit; held && pr != nil && pr.Queued {
		return park(a, model.ParkStopped, "the run ended, and the merge queue does not let it go: it may still merge")
	} else if !held && why != "" && (pr != nil && pr.Queued || coming) {
		// The next pass parks it, or finds that it merged after all. Back to
		// waiting, so this does not look like the queue refused it.
		return append([]Action{one(a, ActUnqueue, why)}, withState(a, model.AttemptWaiting)...)
	}
	if pr != nil && a.HeadSHA != "" && pr.HeadSHA != a.HeadSHA && pr.HeadSHA != a.Change.SHA && !p.over {
		return nil // GitHub still shows the head before the last push
	}
	var g []Action
	if last == nil || last.Outcome != model.AgentDone {
		g = p.agentEnded(a, last)
	} else {
		g = p.finished(a, pr, *last)
	}
	if p.over {
		return p.windDown(a, g)
	}
	return g
}

// withoutGitHub decides while GitHub cannot be reached. What is known about a
// pull request may be old, and a new agent would get no workspace.
func (p *pass) withoutGitHub(a Attempt, last *model.RunAgent) []Action {
	if !p.over {
		return nil
	}
	if gone := p.gone(a, nil); gone != nil {
		return gone
	}
	switch {
	case last == nil || last.Outcome != model.AgentDone:
		return p.windDown(a, p.agentEnded(a, last))
	case a.Change.SHA == "":
		return p.finished(a, nil, *last)
	case a.PR == nil && a.PRNumber == 0:
		return cutShort(a, "the run ended before its pull request could be opened, because GitHub could not be reached")
	}
	return park(a, model.ParkStopped, "the run ended while GitHub could not be reached, so what became of its pull request is not known")
}

// overFor is how long the run has been over, or zero.
func (p *pass) overFor() time.Duration {
	switch end := p.Run.EndedAt; {
	case p.stopped && end != nil:
		return p.Now.Sub(*end)
	case p.over && !p.stopped:
		return p.Now.Sub(p.Run.Limits.ExpiresAt.Add(queueGrace))
	}
	return 0
}

// ownPR returns the attempt's pull request. A closed or merged one from before
// the attempt belongs to earlier work on the same branch.
func ownPR(a Attempt) *PullRequest {
	if a.PR == nil || a.PR.Open || a.PRNumber == a.PR.Number || a.PR.UpdatedAt.After(a.StartedAt) {
		return a.PR
	}
	return nil
}

// broughtBack is whether an earlier run finished the change (model.ParkWaits).
func broughtBack(a Attempt) bool { return a.Earlier != nil && a.Earlier.Finished }

// lastAgent is the attempt's newest launch, or nil. For a change that an
// earlier run finished it is an agent that is done, until this run needs one.
func lastAgent(a Attempt) *model.RunAgent {
	if broughtBack(a) && len(a.Agents) == 0 {
		return &model.RunAgent{Purpose: model.AgentBuild, Outcome: model.AgentDone}
	}
	var last *model.RunAgent
	for i := range a.Agents {
		if g := &a.Agents[i]; last == nil || g.ID > last.ID {
			last = g
		}
	}
	return last
}

func countAgents(a Attempt, is func(model.RunAgent) bool) int {
	n := 0
	for _, g := range a.Agents {
		if is(g) {
			n++
		}
	}
	return n
}

// sandbox decides for an attempt with an open launch or a live sandbox.
func (p *pass) sandbox(a Attempt, pr *PullRequest) []Action {
	s := a.Sandbox
	end := func(o model.AgentOutcome, note string) []Action {
		act := one(a, ActSettle, note)
		if s.Alive {
			act.Kind = ActKill
		}
		act.Outcome = o
		return []Action{act}
	}
	unwanted := p.unwanted(a, pr)
	switch {
	case s.Agent == nil:
		return end(model.AgentKilled, "a sandbox runs without an open launch")
	case s.Result == model.AgentDone:
		return end(model.AgentDone, s.Note)
	case s.Result == model.AgentBlocked && unwanted == "":
		// Parked in the same pass, so the agent's words are not lost.
		return append(end(model.AgentBlocked, s.Note), park(a, model.ParkBlocked, cmp.Or(s.Note, "the agent says it cannot go on"))...)
	case s.Result == model.AgentBlocked:
		return end(model.AgentBlocked, s.Note)
	case s.OutOfMoney:
		return end(model.AgentBroke, "its money is used up")
	case unwanted != "":
		return end(model.AgentKilled, unwanted)
	}
	switch {
	case s.Result != "":
		return end(s.Result, s.Note)
	case s.Preparing:
		return withState(a, model.AttemptWorking) // no container is there that could die or hang
	}
	outage := p.Down[ServiceModel] || p.BackAt[ServiceModel].After(s.ProgressAt) && p.BackAt[ServiceModel].After(s.Agent.StartedAt)
	if !s.Alive {
		switch {
		case s.ProgressAt.IsZero() && p.since([]Service{ServiceWorklode}, s.Agent.StartedAt) < startLimit:
			return nil // it may still be starting
		case s.ProgressAt.IsZero():
			return end(model.AgentKilled, "its sandbox never started")
		case outage:
			return end(model.AgentKilled, "it died while the model could not be reached")
		}
		return end(model.AgentCrashed, "its sandbox died")
	}
	if idle := p.since(agentNeeds, s.ProgressAt, s.Agent.StartedAt); !p.Down[ServiceModel] && idle >= hangLimit {
		return end(model.AgentHung, fmt.Sprintf("no sign of progress for %d minutes", int(idle.Minutes())))
	}
	return withState(a, model.AttemptWorking)
}

// unwanted says why an agent must not go on, or nothing.
func (p *pass) unwanted(a Attempt, pr *PullRequest) string {
	switch {
	case p.stopped:
		return "the run is over"
	case p.expired && !p.Now.Before(p.Run.Limits.ExpiresAt.Add(agentGrace)):
		return "the run's time is up"
	case a.Taken:
		return "somebody else holds the task"
	case p.Down[ServiceGitHub] || pr == nil:
		return p.ModelGone
	case pr.Merged:
		return "its pull request was merged"
	case pr.OtherBase != "":
		return "its pull request goes to " + pr.OtherBase
	case !pr.Open:
		return "its pull request was closed"
	case p.foreignHead(a, pr):
		return pushedBy(a) + "its branch"
	case pr.Theirs != "":
		return pr.Theirs
	}
	return p.ModelGone
}

// pushedBy says who pushed the commit that foreignHead found.
func pushedBy(a Attempt) string {
	if a.Moved {
		return "somebody else, or the machine that had it before this one, pushed to "
	}
	return "somebody else pushed to "
}

// foreignHead is whether somebody else pushed. An older head than ours may be
// GitHub answering late: it counts once GitHub has touched the pull request
// after our last write, or the lag has passed.
func (p *pass) foreignHead(a Attempt, pr *PullRequest) bool {
	if a.HeadSHA == "" || pr.HeadSHA == a.HeadSHA || pr.HeadSHA == a.Change.SHA {
		return false
	}
	return pr.UpdatedAt.After(a.UpdatedAt.Add(lagLimit/4)) || p.since(hubNeeds, a.UpdatedAt) >= lagLimit
}

// gone parks an attempt that cannot go on whatever its checks say.
func (p *pass) gone(a Attempt, pr *PullRequest) []Action {
	reason, note := p.goneFor(a, pr)
	if reason == "" {
		return nil
	}
	if pr != nil && pr.Open && p.overFor() < letGoLimit {
		// A merge asked for a moment ago may not show yet.
		coming := a.State == model.AttemptMerging && !pr.Dequeued && p.Now.Sub(a.UpdatedAt) < retryMerge
		if pr.Queued || coming {
			return []Action{one(a, ActUnqueue, note)}
		}
	}
	return park(a, reason, note)
}

// goneFor says why an attempt cannot go on whatever its checks say, or
// nothing: a person has taken it over, closed it or answered it, or part of its
// work is missing.
func (p *pass) goneFor(a Attempt, pr *PullRequest) (model.ParkReason, string) {
	switch {
	case a.Taken:
		return model.ParkTaken, "somebody else holds the task, or its lease was ended"
	case pr != nil && pr.OtherBase != "" && pr.Merged:
		return model.ParkTaken, fmt.Sprintf("pull request #%d was merged into %s, which is not the default branch", pr.Number, pr.OtherBase)
	case pr != nil && pr.OtherBase != "":
		return model.ParkTaken, fmt.Sprintf("pull request #%d goes to %s, which is not the default branch, and a run merges nothing there", pr.Number, pr.OtherBase)
	case pr != nil && !pr.Open:
		return model.ParkClosed, fmt.Sprintf("pull request #%d was closed without merging", pr.Number)
	case pr != nil && p.foreignHead(a, pr):
		return model.ParkTaken, pushedBy(a) + a.Branch
	case pr != nil && pr.Theirs != "":
		return model.ParkTaken, pr.Theirs
	case pr != nil && pr.TakenOut && !pr.Queued:
		return model.ParkTaken, fmt.Sprintf("somebody took pull request #%d out of the merge queue", pr.Number)
	case pr != nil && broughtBack(a) && pr.Asked != nil && *pr.Asked != "":
		// Also after a repair: the agents of this run are not told of it.
		return model.ParkReview, because("an earlier run finished it, and somebody has asked for a change since", *pr.Asked)
	case a.Change.Lost != "":
		// Whatever came of it so far is only part of the work, and it may pass
		// every check.
		return model.ParkUnsaved, sentences("the newest work of its agent is not in it, so do not merge it as it is", a.Change.Lost)
	}
	return "", ""
}

// windDown turns what an attempt would do next into its end. The reason a
// person can use wins over the plain "stopped".
func (p *pass) windDown(a Attempt, g []Action) []Action {
	for _, act := range g {
		if act.Kind == ActPark && act.Park != model.ParkBudget {
			g = []Action{act}
			break
		}
	}
	if len(g) == 1 && g[0].Kind == ActPark {
		return g
	}

	// Its agent is done, and what is left is up to GitHub.
	pr := ownPR(a)
	switch {
	case !a.Change.Pushed && a.PRNumber != 0:
		return cutShort(a, "the run ended before its newest work was pushed to its pull request")
	case !a.Change.Pushed || pr == nil && a.PRNumber == 0:
		return cutShort(a, "the run ended before its pull request was opened")
	case pr == nil:
		return cutShort(a, "the run ended, and its pull request cannot be found on GitHub")
	case pr.HeadSHA != a.Change.SHA:
		return cutShort(a, "the run ended before its pull request showed its newest commit")
	}
	var bad []Check
	good, running := 0, 0
	for _, c := range pr.Checks {
		switch {
		case c.FromQueue:
		case c.Conclusion == "":
			running++
		case failed(c):
			bad = append(bad, c)
		default:
			good++
		}
	}
	switch {
	case len(bad) > 0:
		js := p.judge(a, bad)
		i := max(0, slices.IndexFunc(js, func(j judged) bool { return j.Kind == VerdictReal }))
		return park(a, model.ParkStopped, sentences(p.fails(js[i]), "the run ended before all its checks were done"))
	case good > 0 && running == 0 && pr.ChecksDone:
		return cutShort(a, onlyMerge)
	case good > 0:
		return cutShort(a, fmt.Sprintf("the run ended before its checks were done: %d passed so far, and none failed", good))
	case running > 0:
		return cutShort(a, "the run ended while its checks ran")
	}
	return cutShort(a, "the run ended before its checks began")
}

const onlyMerge = "its checks pass, and it only needs merging: the run ended before that"

// cutShort parks a change that its agent finished and that the run did not see
// to its end. When a person must read it in any case, they read it now: another
// run would pay an agent to do it again.
func cutShort(a Attempt, note string) []Action {
	if a.Change.Review == "" {
		return park(a, model.ParkStopped, note)
	}
	why, more, _ := strings.Cut(a.Change.Review, ". ")
	return park(a, model.ParkReview, sentences(why, note, more))
}

// agentEnded decides after a launch that did not finish the work.
func (p *pass) agentEnded(a Attempt, last *model.RunAgent) []Action {
	if last == nil && p.late {
		return park(a, model.ParkStopped, "the run ended before an agent began on it")
	} else if last == nil {
		return p.relaunch(a, model.AgentBuild, "it has no agent yet", nil)
	}
	var interrupted *Check // what a repair was about
	if a.PR != nil && last.Purpose != model.AgentBuild {
		if i := slices.IndexFunc(a.PR.Checks, failed); i >= 0 {
			interrupted = &a.PR.Checks[i]
		}
	}
	switch last.Outcome {
	case model.AgentBlocked:
		return park(a, model.ParkBlocked, cmp.Or(a.Sandbox.Note, a.Note, "the agent says it cannot go on"))
	case model.AgentCrashed, model.AgentHung:
		died := countAgents(a, func(g model.RunAgent) bool {
			return g.Outcome == model.AgentCrashed || g.Outcome == model.AgentHung
		})
		if died > p.Run.Limits.MaxRestarts {
			return park(a, model.ParkCrashed, fmt.Sprintf("its agent died or hung %d times", died))
		}
		return p.relaunch(a, model.AgentResume, "its agent "+map[bool]string{true: "hung", false: "died"}[last.Outcome == model.AgentHung], interrupted)
	}
	// The rest is not the agent's fault, and costs no restart.
	if last.Outcome == model.AgentBroke {
		if n := countAgents(a, func(g model.RunAgent) bool { return g.Outcome == model.AgentBroke }); n > maxBroke {
			why := model.ParkTaskBudget
			if last.ReservedMicros < p.taskMoney(a)+last.SpentMicros {
				why = model.ParkBudget // the run had less left than the task
			}
			return park(a, why, fmt.Sprintf("its agent ran out of money %d times", n))
		}
		return p.relaunch(a, model.AgentResume, "its agent ran out of money", interrupted)
	}
	lost := countAgents(a, func(g model.RunAgent) bool {
		return !slices.Contains([]model.AgentOutcome{model.AgentDone, model.AgentBlocked, model.AgentCrashed, model.AgentHung, model.AgentBroke}, g.Outcome)
	})
	if lost > maxLost {
		return park(a, model.ParkOutage, fmt.Sprintf("its agent was lost %d times", lost))
	}
	if last.EndedAt != nil && p.Now.Sub(*last.EndedAt) < relaunchLostWait && !p.late && p.ModelGone == "" {
		return nil
	}
	return p.relaunch(a, model.AgentResume, "its agent was lost", interrupted)
}

// relaunch asks for another agent, or parks the attempt when it can never get
// one. What the run can afford at this moment is decided in start.
func (p *pass) relaunch(a Attempt, why model.AgentPurpose, note string, check *Check) []Action {
	if p.late {
		return park(a, model.ParkStopped, because("the run ended, and it still needs an agent", note))
	}
	if left := p.taskMoney(a); left < p.needs(a) {
		return park(a, model.ParkTaskBudget, sentences(
			fmt.Sprintf("the $%.2f left of what one task may cost do not pay for another agent", float64(max(left, 0))/1e6), "it still needs one: "+note))
	}
	if last := lastAgent(a); why == model.AgentResume && a.Restarts >= max(1, p.Run.Limits.MaxRestarts) &&
		last.EndedAt != nil && p.since(launchNeeds, *last.EndedAt) >= refusedLimit && p.slots > 0 {
		// It has restarts left by the count here, and none by the server's,
		// which has refused this launch on every pass.
		return park(a, model.ParkOutage, sentences("Worklode starts no more agents on it", "it still needs one: "+note))
	}
	g := launch(a, why, note)
	g[len(g)-1].Check = check
	return g
}

// taskMoney is what the attempt's task may still cost. What a lost agent
// cannot have spent is the run's loss, not the task's.
func (p *pass) taskMoney(a Attempt) int64 {
	return p.Run.Limits.TaskMicros - (a.SpentMicros - a.UnspentMicros)
}

// needs is the least money an attempt's next launch must get. When the last one
// ended because its first calls did not fit into what it had, the same amount
// gets the next one no further.
func (p *pass) needs(a Attempt) int64 {
	last := lastAgent(a)
	if last == nil || last.Outcome != model.AgentBroke || last.SpentMicros >= littleMicros {
		return followUpMicros
	}
	return max(followUpMicros, 2*(last.ReservedMicros-last.SpentMicros))
}

// start gives the free slots and the money to the launches that need them. It
// returns the actions that go out now, and how many launches wait.
func (p *pass) start(launches [][]Action) (now [][]Action, waiting int) {
	first := func(why model.AgentPurpose) int {
		return slices.Index([]model.AgentPurpose{model.AgentRebase, model.AgentRepair, model.AgentResume, model.AgentBuild}, why)
	}
	slices.SortStableFunc(launches, func(a, b []Action) int {
		return cmp.Compare(first(a[len(a)-1].Purpose), first(b[len(b)-1].Purpose))
	})
	paid := false
	for _, g := range launches {
		l := g[len(g)-1]
		a := p.open[slices.IndexFunc(p.open, func(a Attempt) bool { return a.ID == l.AttemptID })]
		switch {
		case p.ModelGone != "":
			now = append(now, park(a, model.ParkStopped, sentences(p.ModelGone, "it still needs an agent: "+l.Note)))
			continue
		case p.Down[ServiceModel]:
			waiting++
			continue
		case p.money < p.needs(a) && p.Run.ReservedMicros <= 0 && !paid:
			// Nothing that runs can give money back.
			now = append(now, park(a, model.ParkBudget, sentences("what the run has left does not pay for another agent", "it still needs one: "+l.Note)))
			continue
		case p.slots <= 0 || p.money < p.needs(a):
			waiting++
			continue
		}
		paid = true
		p.slots--
		p.money -= min(p.money, p.taskMoney(a))
		now = append(now, g)
	}
	return now, waiting
}

// finished decides for a change its agent calls done.
func (p *pass) finished(a Attempt, pr *PullRequest, last model.RunAgent) []Action {
	if a.Change.SHA == "" {
		older := ""
		if places := leftAt(a); len(places) > 0 {
			older = strings.Join(places, " and ") + " may have only the work from before that agent"
		}
		switch {
		case a.Change.Kept != "":
			return park(a, model.ParkUnsaved, sentences("the agent finished, and its work is not published", "look at "+a.Change.Kept, older))
		case older != "":
			return park(a, model.ParkUnsaved, sentences("the agent finished, and it is not known where its work is", older))
		}
		return park(a, model.ParkNoChange, "the agent finished and changed nothing")
	}
	ended := time.Time{}
	if last.EndedAt != nil {
		ended = *last.EndedAt
	}
	if !a.Change.Pushed || pr == nil && a.PRNumber == 0 {
		if p.stuckAlone(a, p.askedAt(a, ended)) {
			return park(a, model.ParkOutage, "its pull request could not be opened or updated")
		}
		return []Action{one(a, ActPublish, "")}
	}
	if pr == nil {
		return p.wait(a, model.AttemptWaiting, "its pull request cannot be found on GitHub", time.Time{})
	}
	if pr.Queued {
		s := model.AttemptMerging
		if p.late || GateHolds(a.RunAttempt) {
			s = a.State // the server lets no attempt become "merging" now
		}
		g := p.wait(a, s, "the merge queue does not finish it", time.Time{})
		if len(g) == 1 && g[0].Kind == ActPark {
			return append([]Action{one(a, ActUnqueue, g[0].Note)}, g...)
		}
		return g
	}
	if g := p.answer(a, pr); g != nil {
		return g
	}
	if a.Change.Conflict || pr.Conflicting {
		return p.conflict(a, pr, ended)
	}

	var bad []Check
	head, doneAt, running := 0, time.Time{}, false
	for _, c := range pr.Checks {
		if c.FromQueue {
			continue
		}
		head++
		if c.FinishedAt.After(doneAt) {
			doneAt = c.FinishedAt
		}
		if c.Conclusion == "" {
			running = true
		} else if failed(c) {
			bad = append(bad, c)
		}
	}
	switch {
	case head == 0 && pr.ChecksDone, pr.Draft && !slices.ContainsFunc(pr.Checks, began):
		wait, why := noChecks, "no check ran on it, so a person must look at it"
		if !pr.ChecksDone {
			wait = lateChecks
		}
		if pr.Draft {
			why = "no check ran on it. The checks of this repository may leave drafts out: make it ready to start them"
		}
		if p.since(hubNeeds, a.UpdatedAt) >= wait {
			return park(a, model.ParkReview, why)
		}
		return withState(a, model.AttemptWaiting)
	case !pr.ChecksDone || running || head == 0:
		return p.wait(a, model.AttemptWaiting, "its checks do not finish", doneAt)
	case len(bad) > 0:
		return p.failed(a, pr, bad, ended)
	}
	return p.green(a, pr, doneAt)
}

// began is whether anything of a check has run on the pull request's own head.
// GitHub shows a required one before that, and a job that leaves drafts out
// counts as skipped.
func began(c Check) bool {
	return !c.FromQueue && c.Conclusion != "skipped" && (c.Conclusion != "" || c.RunID != 0 || c.JobID != 0 || c.Attempt != 0)
}

// Passed is whether the required checks of a pull request have all run on its
// head and passed.
func Passed(pr *PullRequest) bool {
	return pr.ChecksDone && slices.ContainsFunc(pr.Checks, began) &&
		!slices.ContainsFunc(pr.Checks, func(c Check) bool { return !c.FromQueue && !passed(c) })
}

// leftAt are the places beside Change.Kept that hold work of an attempt of
// which this runner has no commit. Nobody can say whether the work of the last
// agent is in them: it may have run on another machine.
func leftAt(a Attempt) (places []string) {
	switch {
	case a.PRNumber != 0:
		places = append(places, fmt.Sprintf("pull request #%d", a.PRNumber))
	case a.PR != nil:
		places = append(places, fmt.Sprintf("pull request #%d", a.PR.Number))
	case a.HeadSHA != "":
		places = append(places, "branch "+a.Branch)
	}
	if a.SavedAt != "" { // last: it can be long, and the report has it by itself
		places = append(places, a.SavedAt)
	}
	return slices.DeleteFunc(places, func(place string) bool { return strings.Contains(a.Change.Kept, place) })
}

// askedAt is when something was last repeated or rebased for a task, or after
// when that is later. A rebase leaves a change that waited for hours with a new
// commit, and nothing else says so until that is pushed.
func (p *pass) askedAt(a Attempt, after time.Time) time.Time {
	for _, o := range p.Outages {
		if slices.Contains(o.Tasks, a.Task) && o.LastRetry.After(after) {
			after = o.LastRetry
		}
	}
	return after
}

// wait keeps an attempt in a state, and parks it when nothing has moved for
// too long and others get through. The time counts from the state's beginning,
// so one that is not in it yet gets there first.
func (p *pass) wait(a Attempt, s model.AttemptState, stuck string, moved time.Time) []Action {
	if a.State == s && p.stuckAlone(a, moved) {
		return park(a, model.ParkOutage, fmt.Sprintf("%s after %d minutes", stuck, int(p.since(hubNeeds, a.UpdatedAt, moved).Minutes())))
	}
	return withState(a, s)
}

// conflict moves a change onto main: without an agent, then with one, then a
// person does it.
func (p *pass) conflict(a Attempt, pr *PullRequest, ended time.Time) []Action {
	last := lastAgent(a)
	if a.Change.Conflict {
		rebases := countAgents(a, func(g model.RunAgent) bool { return g.Purpose == model.AgentRebase })
		tried := last.Purpose == model.AgentRebase && !pr.UpdatedAt.After(ended) && !slices.ContainsFunc(pr.Checks, func(c Check) bool { return c.FinishedAt.After(ended) })
		if tried || rebases > max(1, p.Run.Limits.MaxRepairs) {
			return park(a, model.ParkConflict, "it conflicts with main, and an agent could not resolve it")
		}
		return p.relaunch(a, model.AgentRebase, "it conflicts with main", nil)
	}
	if p.late {
		return park(a, model.ParkStopped, "the run ended, and it conflicts with main")
	}
	// Not from the last write: the change may have waited for hours before the
	// conflict came, and a rebase that goes well writes too.
	if o := p.Outages[askedToRebase+a.Task]; p.Now.Sub(o.LastRetry) < rebasePause {
		if p.since(hubNeeds, o.Since, ended) >= stuckLimit {
			return park(a, model.ParkConflict, "GitHub says it conflicts with main, and a rebase does not help")
		}
		if p.Now.Sub(o.LastRetry) < lagLimit {
			return withState(a, model.AttemptWaiting) // it may not show yet
		}
	}
	return p.rebase(a, "it conflicts with main", "")
}

// askedToRebase starts the name under which Outages remembers a rebase that
// repeats no failure.
const askedToRebase = "rebase of "

// rebase moves the change first and writes the state after, so that a rebase
// that failed is asked for again.
func (p *pass) rebase(a Attempt, note, signature string) []Action {
	act := one(a, ActRebase, note)
	act.Outage = cmp.Or(signature, askedToRebase+a.Task)
	return append([]Action{act}, withState(a, model.AttemptWaiting)...)
}

// green decides for a change whose required checks all passed.
func (p *pass) green(a Attempt, pr *PullRequest, doneAt time.Time) []Action {
	held, order, review := p.held(a), p.order(a), p.reviewed(a, pr)
	mayNot := held != "" || order != ""
	switch {
	case a.Change.Review != "":
		return park(a, model.ParkReview, a.Change.Review)
	case pr.ReviewOpen:
		return park(a, model.ParkReview, reviewOpen)
	case broughtBack(a) && pr.Asked == nil:
		return park(a, model.ParkReview, "an earlier run finished it, and it is not known whether somebody has asked for a change since")
	case !p.Run.Limits.MayMerge:
		return park(a, model.ParkMergeOff, "it is ready, and this run may not merge")
	case pr.HeadSHA != a.Change.SHA:
		return p.wait(a, model.AttemptWaiting, "GitHub shows an older commit", doneAt)
	case p.needsPerson(a) != "":
		return park(a, model.ParkReview, p.needsPerson(a))
	case p.late && a.State != model.AttemptMerging && order != "" && held == "":
		return park(a, model.ParkWaits, p.orderNote(a, order))
	case p.late && a.State != model.AttemptMerging && review != "" && held == "":
		return park(a, model.ParkWaits, reviewNote(review))
	case p.late && a.State != model.AttemptMerging:
		return park(a, model.ParkStopped, sentences(onlyMerge, held, order))
	case mayNot && a.State == model.AttemptMerging && pr.Dequeued && !p.late:
		return nil // why it was thrown out is looked at when merges go on
	case mayNot && !p.late:
		p.inOrder[a.ID] = order != "" && held == ""
		g := withState(a, model.AttemptWaiting)
		if g != nil {
			g[0].Note = cmp.Or(held, order)
		}
		return g
	}
	old := untested(a, pr)
	switch {
	// A reviewer reads one that is on top of main, and then it stays as it is until
	// they are done: another commit would need another review.
	case a.State != model.AttemptMerging && old != "" && (review == "" || pr.Draft):
		return p.update(a, old)
	case pr.Draft:
		return []Action{one(a, ActReady, "")}
	case slices.ContainsFunc(pr.Checks, func(c Check) bool { return c.Conclusion == "skipped" }) && p.Now.Sub(pr.UpdatedAt) < retryMerge:
		return nil // it may have left the draft out, and begin now
	case a.State != model.AttemptMerging && review != "":
		p.inReview[a.ID] = review
		return withState(a, model.AttemptWaiting)
	case a.State != model.AttemptMerging:
		return p.merge(a, pr, "")
	}
	first, retried := p.Outages[askedToMerge+a.Task]
	switch {
	case p.Now.Sub(a.UpdatedAt) < retryMerge:
		return nil // it may not show yet
	case pr.Dequeued && review != "" && !p.late:
		p.inReview[a.ID] = review
		return nil // why it was thrown out is looked at once it may merge
	case pr.Dequeued && review != "":
		return withState(a, model.AttemptWaiting)
	case pr.Dequeued:
		return p.thrownOut(a, pr, doneAt)
	// It was asked for, and it neither queued nor merged.
	case p.late:
		// Taken back first, so that it cannot merge after it is parked.
		return append([]Action{one(a, ActUnqueue, "the run ended before it was queued")}, withState(a, model.AttemptWaiting)...)
	case review != "":
		return append([]Action{one(a, ActUnqueue, review)}, withState(a, model.AttemptWaiting)...)
	case old != "":
		return p.update(a, old)
	case retried && p.since(hubNeeds, first.Since, p.othersRefused(a)) >= mergeLimit:
		return park(a, model.ParkReview, "its checks passed and GitHub does not accept the merge")
	}
	return p.merge(a, pr, askedToMerge+a.Task)
}

// askedToMerge starts the name under which Outages remembers a merge that was
// asked for more than once.
const askedToMerge = "merge of "

// merge writes the state first. The server refuses the change to merging when
// the run was stopped a moment ago, and then the runner does not merge. It
// checks a change of the state only, so a second try goes back to waiting.
func (p *pass) merge(a Attempt, pr *PullRequest, signature string) []Action {
	if d := p.deploys[a.Repo]; d != nil {
		d.turn, d.turnTask = a.ID, a.Task
	}
	var acts []Action
	for _, s := range []model.AttemptState{model.AttemptWaiting, model.AttemptMerging} {
		if s == model.AttemptMerging || a.State == model.AttemptMerging {
			act := one(a, ActState, "")
			act.State = s
			acts = append(acts, act)
		}
	}
	act := one(a, ActMerge, "")
	act.HeadSHA, act.Outage = pr.HeadSHA, signature
	return append(acts, act)
}

// next asks for another task when there is room and money, and ends the run
// when nothing is left to do. waiting is how many launches wait for a slot.
func (p *pass) next(waiting int) []Action {
	if p.Run.State == model.RunEnded || p.Down[ServiceWorklode] {
		return nil
	}
	idle := len(p.open) == 0 || p.onlyHeld()
	end := func(why model.RunEndReason, note string) []Action {
		if len(p.open) > 0 {
			var acts []Action
			for _, a := range p.open {
				if p.inOrder[a.ID] {
					acts = append(acts, park(a, model.ParkWaits, p.orderNote(a, p.order(a)))...)
				} else if why := p.inReview[a.ID]; why != "" {
					acts = append(acts, park(a, model.ParkWaits, reviewNote(why))...)
				} else {
					acts = append(acts, p.giveUpDeploy(a)...)
				}
			}
			return acts // the next pass ends the run
		}
		return []Action{{Kind: ActEnd, End: why, Note: note}}
	}
	if p.expired || p.LastNext == model.NoAttemptExpired {
		if idle {
			return end(model.RunEndExpired, "Its time is up")
		}
		return nil
	}
	if p.ModelGone != "" {
		if idle {
			return end(model.RunEndBudget, "No agent can work again before the run's time is up")
		}
		return nil
	}
	changed := p.changedAt()
	fresh := p.LastNext != "" && !p.LastNextAt.Before(changed)
	if poor := p.money < max(1, p.Run.Limits.TaskMicros/2); poor || fresh && p.LastNext == model.NoAttemptBudget {
		if idle && (fresh || poor && p.Run.ReservedMicros <= 0) {
			return end(model.RunEndBudget, "What is left does not pay for another task")
		}
		if poor {
			return nil
		}
	}
	if idle && fresh && p.LastNext == model.NoAttemptNoneReady {
		return end(model.RunEndIdle, "No task is ready and nothing is under way")
	}
	if p.slots <= 0 || waiting > 0 || p.Down[ServiceModel] || p.Down[ServiceGitHub] || fresh && p.Now.Sub(p.LastNextAt) < nextEvery {
		return nil
	}
	return []Action{{Kind: ActNext}}
}

// changedAt is when something last happened that can make a task ready or
// free a slot: an attempt ended, or its change reached main.
func (p *pass) changedAt() time.Time {
	at := time.Time{}
	later := func(t time.Time) {
		if t.After(at) {
			at = t
		}
	}
	for _, a := range p.Run.Attempts {
		if a.EndedAt != nil {
			later(*a.EndedAt)
		} else if a.State == model.AttemptMerged {
			later(a.UpdatedAt)
		}
	}
	for _, a := range p.open {
		if a.State == model.AttemptMerged {
			later(a.UpdatedAt)
		}
	}
	return at
}
