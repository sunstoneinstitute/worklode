package sim

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// Loss is a task that a perfect night lands and this one did not.
type Loss struct {
	Task string
	Why  string // one of a small set of sentences, which name nothing of the scenario
	// Behind is the task it waited for in vain. Why is then that task's.
	Behind string
}

// lossesOf says what became of every task that a perfect night lands and this
// one did not. Of several perfect nights it takes the one closest to what
// landed. Here an agent needs all the minutes the scenario gives it: no
// controller can know that a commit is the last one.
func (w *World) lossesOf() []Loss {
	landed := map[string]bool{}
	for _, t := range w.order {
		landed[t.ID] = len(t.merges) > 0
	}
	var out []Loss
	for _, id := range perfectNight(w.sc, reading{wholeTime: true}, landed) {
		if !landed[id] {
			why, behind := w.lossOf(w.tasks[id])
			out = append(out, Loss{Task: id, Why: why, Behind: behind})
		}
	}
	return out
}

func (w *World) lossOf(t *taskTruth) (why, behind string) {
	if t.events["claimed"] == 0 {
		for _, id := range t.BlockedBy {
			if b := w.tasks[id]; len(b.merges) == 0 {
				why, _ = w.lossOf(b)
				return why, b.ID
			}
		}
	}
	for _, id := range t.waitsFor() {
		if b := w.tasks[id]; t.events["claimed"] > 0 && b.Elsewhere == nil {
			why, _ = w.lossOf(b)
			return why, b.ID
		}
	}
	return w.ctl.lost(t), ""
}

// waitLog adds up what kept the tasks waiting that nobody has claimed.
type waitLog map[*taskTruth]map[string]time.Duration

func (l waitLog) add(t *taskTruth, why string, d time.Duration) {
	if l[t] == nil {
		l[t] = map[string]time.Duration{}
	}
	l[t][why] += d
}

// longest is what a task waited for most.
func (l waitLog) longest(t *taskTruth) string {
	best := ""
	for _, why := range sortedKeys(l[t]) {
		if best == "" || l[t][why] > l[t][best] {
			best = why
		}
	}
	return best
}

// Why a task that was never started waited. The reason that held it for the
// longest time is the one that counts.
const (
	waitBlocked  = "never started: what blocks it landed too late"
	waitPerson   = "never started: a person took it"
	waitRunner   = "never started: no runner was there"
	waitIdle     = "never started: the run had ended, with nothing ready"
	waitNetwork  = "never started: a service was away"
	waitSpent    = "never started: the money was spent"
	waitHeld     = "never started: the money was held for agents at work"
	waitCounted  = "never started: money was counted that nobody had spent"
	waitBusy     = "never started: every agent was busy"
	waitFollowUp = "never started: another task waited for an agent first"
	waitNothing  = "never started: nothing held it"
	waitNoTime   = "never started: the night was over"
)

// holds is why the run starts nothing new at this moment, whatever the task.
func (n *night) holds(r *model.Run) string {
	w := n.w
	if !slices.ContainsFunc(n.seats, func(s *seat) bool { return !s.over && !s.proc.dead && s.runner != nil }) && r.State != model.RunEnded {
		return waitRunner
	}
	least := max(1, r.Limits.TaskMicros/2)
	free := r.Limits.BudgetMicros - r.SpentMicros - r.OverspentMicros
	if r.State == model.RunEnded && r.EndReason != model.RunEndBudget {
		return waitIdle
	}
	open := 0
	followUp := false
	for _, a := range r.Attempts {
		if a.EndedAt != nil {
			continue
		}
		var last *model.RunAgent
		for i := range a.Agents {
			if g := &a.Agents[i]; last == nil || g.ID > last.ID {
				last = g
			}
		}
		if last != nil && last.EndedAt == nil {
			open++
		}
		followUp = followUp || last == nil || last.EndedAt != nil && last.Outcome != model.AgentDone
	}
	switch {
	case free-r.ReservedMicros < least && r.Limits.BudgetMicros-w.spent < least:
		return waitSpent
	case free < least:
		return waitCounted
	case free-r.ReservedMicros < least:
		return waitHeld
	case w.down("worklode") || w.down("github") || w.down("model"):
		return waitNetwork
	case open >= r.Limits.MaxAgents:
		return waitBusy
	case followUp:
		return waitFollowUp
	}
	return waitNothing
}

// watch notes how things stand, for the time until the next look: what keeps
// the unclaimed tasks waiting, and why the attempts that have just ended did.
// It returns what to call with the time that has passed.
func (n *night) watch() func(time.Duration) {
	w := n.w
	r, err := n.b.person.Run(context.Background(), n.run)
	if err != nil {
		return func(time.Duration) {}
	}
	for i := range r.Attempts {
		a := &r.Attempts[i]
		if a.EndedAt == nil || n.lostTo[a.ID] != "" {
			continue
		}
		n.lostTo[a.ID] = n.whyParked(&r, a)
	}
	if !w.now.Before(w.end) || w.stoppedAt != nil {
		return func(time.Duration) {}
	}
	why := n.holds(&r)
	return func(d time.Duration) {
		for _, t := range w.order {
			if t.events["claimed"] > 0 {
				continue
			}
			mine := why
			switch {
			case t.heldBy != "":
				mine = waitPerson
			case slices.ContainsFunc(t.BlockedBy, func(b string) bool { return len(w.tasks[b].merges) == 0 }):
				mine = waitBlocked
			}
			n.waits.add(t, mine, d)
		}
	}
}

// lost says why a task did not land that this controller had to itself.
func (n *night) lost(t *taskTruth) string {
	r, err := n.b.person.Run(context.Background(), n.run)
	if err != nil {
		return "the run cannot be read"
	}
	why := ""
	for i := range r.Attempts {
		if a := &r.Attempts[i]; n.w.byRef[a.Task] == t {
			if why = n.lostTo[a.ID]; a.EndedAt == nil {
				why = "still under way in the morning"
			}
		}
	}
	if why == "" && n.w.stoppedAt != nil {
		return stoppedByOwner
	}
	if why == "" {
		why = n.waits.longest(t)
	}
	if why == "" {
		why = waitNoTime
	}
	return why
}

// doneWith is when the run was done with a task, or zero.
func (n *night) doneWith(t *taskTruth) (at time.Time) {
	r, err := n.b.person.Run(context.Background(), n.run)
	if err != nil {
		return at
	}
	for _, a := range r.Attempts {
		if n.w.byRef[a.Task] == t && a.EndedAt != nil {
			at = *a.EndedAt
		}
	}
	return at
}

const (
	stoppedByOwner = "the owner stopped the night"
	ownDraft       = "the run took its own draft for a person's"
)

// whyParked tells the cases apart that share a reason, from the world as it is
// when the attempt has just ended.
func (n *night) whyParked(r *model.Run, a *model.RunAttempt) string {
	w := n.w
	t := w.byRef[a.Task]
	var spent int64
	for _, g := range w.agents {
		if g.task == t {
			spent += g.spent
		}
	}
	uncounted := a.SpentMicros - spent // charged for a launch, and never spent
	money := func(left, truly int64, name string) string {
		switch need := t.needs(); {
		case need <= left:
			return name + ": enough was left for the rest, and less than a launch must get"
		case need <= truly && uncounted > costSlack:
			return name + ": a launch nobody could account for was charged in full"
		case need <= truly:
			return name + ": enough was left for the rest, and it was held for other agents"
		}
		return name + ": it was truly used up"
	}
	switch a.ParkReason {
	case "":
		return "" // it landed
	case model.ParkTaskBudget:
		limit := r.Limits.TaskMicros
		return money(limit-a.SpentMicros, limit-spent, "money for one task")
	case model.ParkBudget:
		limit := r.Limits.BudgetMicros
		return money(limit-r.SpentMicros-r.ReservedMicros-r.OverspentMicros, limit-w.spent, "the night's money")
	case model.ParkTaken:
		switch {
		case t.pushes > 0:
			return "a person pushed to its branch"
		case t.heldBy != "":
			return "a person took it"
		case slices.ContainsFunc(w.hub.prs, func(pr *PullRequest) bool { return pr.task == t && pr.opener != "" }):
			return "a person opened its pull request"
		case slices.ContainsFunc(w.hub.prs, func(pr *PullRequest) bool { return pr.task == t && !pr.notYet.IsZero() }):
			return "a person made its pull request a draft"
		case strings.Contains(a.Note, " is a draft"):
			return ownDraft
		}
		return "its lease was ended by force"
	case model.ParkClosed:
		return "a person closed its pull request"
	case model.ParkReview:
		return "parked: review" + ruleOf(a.Note)
	case model.ParkWaits:
		if len(t.waitsFor()) > 0 {
			return "ready, and held: what it deploys after was not in place"
		}
		if w.gate.enforced() {
			return "ready, and not approved when the run let go of it"
		}
		return "ready, and held for something that was in place"
	case model.ParkOutage:
		switch {
		case strings.Contains(a.Note, "runner has not been seen"):
			return "its runner was gone"
		case strings.Contains(a.Note, "agent was lost"):
			return "its agent was lost too often"
		}
		return "given up in an outage of the checks or of a service"
	case model.ParkStopped:
		pr := w.hub.pr(a.Branch)
		switch {
		case w.stoppedAt != nil:
			return stoppedByOwner
		case w.now.Before(w.end):
			return "the run ended before its time"
		case pr == nil:
			return "time was up: its agent was not done"
		case !pr.green():
			return "time was up: its checks were not through"
		case w.hub.broken() != nil:
			if t.dependsOn(w.hub.broken().task) {
				return "ready, and held behind a failed deploy that it depends on"
			}
			return "ready, and held behind a failed deploy that it has nothing to do with"
		}
		if pr.checks.finished().After(w.end) {
			return "time was up: its checks passed a little later"
		}
		return "time was up: its checks had passed in time"
	}
	return "parked: " + string(a.ParkReason)
}

var reviewRule = regexp.MustCompile(`It changes ([a-zA-Z' ,-]+): `)

// ruleOf is the rule that sent a change to a person, without the file it names.
// No task in a table of losses is one that needsReview sends to a person.
func ruleOf(note string) string {
	if m := reviewRule.FindStringSubmatch(note); m != nil {
		return ", because it changes " + m[1]
	}
	return ", for another reason"
}

// needs is the money the rest of the task truly costs, for an agent that finds
// everything any agent wrote on it.
func (t *taskTruth) needs() int64 {
	var wrote strings.Builder
	for _, a := range t.world.agents {
		if a.task == t {
			wrote.WriteString(strings.Join(a.wrote, "\n") + "\n")
		}
	}
	return t.needsAfter(wrote.String())
}

// needsAfter is the same for an agent that finds these lines.
func (t *taskTruth) needsAfter(lines string) int64 {
	have := parseWork(lines, t.key())
	steps := float64(max(0, t.lines-len(have.steps))) * float64(micros(t.Work.CostUSD)) / max(t.Work.Minutes, 1)
	repairs := float64(max(0, len(t.needed)-have.repairs)) * float64(micros(t.Work.Repair.CostUSD))
	return int64((steps + repairs) * t.factor)
}

// finished is when the last job of a suite ended.
func (s *suite) finished() time.Time {
	at := time.Time{}
	for _, j := range s.jobs {
		at = maxTime(at, j.finished)
	}
	return at
}

// lost is the same for today's loop, as coarse as the loop itself.
func (l *loop) lost(t *taskTruth) string {
	alive, ended := false, false
	for _, s := range l.sessions {
		alive = alive || !s.proc.dead && !s.ended
		ended = ended || s.ended
		for _, p := range append(slices.Clone(s.done), s.current) {
			if p == nil || p.task != t {
				continue
			}
			switch {
			case p.pr != nil && p.pr.state == "closed":
				return "a person closed its pull request"
			case p.how == pieceStopped || l.w.stoppedAt != nil:
				return stoppedByOwner
			case p.how == pieceReview:
				return "parked: review"
			case p.how == pieceAbandoned:
				return "its lease was ended by force"
			case s.proc.dead:
				return "its runner was gone"
			case p.how == pieceArmed && !l.w.moving(t):
				return "its merge was armed, and nobody looked again"
			}
			return "still under way in the morning"
		}
	}
	switch {
	case l.w.stoppedAt != nil:
		return stoppedByOwner
	case t.heldBy != "":
		return waitPerson
	case alive:
		return waitBusy
	case ended:
		return waitIdle
	}
	return waitRunner
}

// PrintLosses writes a table of what the nights lost their tasks to.
func PrintLosses(out io.Writer, totals ...*Totals) {
	rows := map[string]bool{}
	for _, t := range totals {
		for why := range t.LostTo {
			rows[why] = true
		}
	}
	order := sortedKeys(rows)
	last := totals[len(totals)-1]
	sort.SliceStable(order, func(i, j int) bool { return last.LostTo[order[i]].Tasks > last.LostTo[order[j]].Tasks })
	w := tabwriter.NewWriter(out, 2, 4, 3, ' ', 0)
	line := func(name string, cell func(*Totals) string) {
		cells := []string{name}
		for _, t := range totals {
			cells = append(cells, cell(t))
		}
		fmt.Fprintln(w, strings.Join(cells, "\t"))
	}
	line("", func(t *Totals) string { return t.Controller })
	line("a perfect night lands, and this one did not", func(t *Totals) string {
		n := 0
		for _, l := range t.LostTo {
			n += l.Tasks
		}
		return fmt.Sprint(n)
	})
	for _, why := range order {
		line("  "+why, func(t *Totals) string {
			l := t.LostTo[why]
			if l.Behind > 0 {
				return fmt.Sprintf("%d (%d waited for one of them)", l.Tasks, l.Behind)
			}
			return fmt.Sprint(l.Tasks)
		})
	}
	w.Flush() //nolint:errcheck // a report to a terminal
}
