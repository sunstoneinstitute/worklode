package sim

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/githubauth"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// The points of the score that only a project with a review gate can break. They are
// read off what the reviewers said and the server took (gateNight.words), and off what
// happened on GitHub. The server's own opinion of a change is never asked.

const (
	// theGate is who orders a merge when that is the server's loop, and overChecks a
	// person who merges on GitHub over everything it requires.
	theGate    = "the server"
	overChecks = "a person, over the checks"
)

const (
	// gateSees is how long the server and the runner have to act on what a reviewer
	// says, and gateHears how long the server has for what happens on GitHub, when
	// the delivery was lost.
	gateSees  = 2 * time.Minute
	gateHears = 5 * time.Minute
)

// serverCould is whether the server has had so long to act on something, with GitHub
// there.
func (g *gateNight) serverCould(at time.Time, need time.Duration) bool {
	if g.down {
		return false
	}
	for _, s := range g.outages {
		at = maxTime(at, minTime(s.to, g.w.now))
	}
	return g.w.now.Sub(at) >= need
}

// judgeStatus looks at a status that the server posts for the gate.
func (g *gateNight) judgeStatus(sha string, st githubauth.CommitStatus) {
	if !g.enforced() || st.State != "success" {
		return
	}
	for _, pr := range g.w.hub.prs {
		at := pr.head == sha || pr.inQueue != nil && pr.inQueue.sha == sha
		if at && pr.state == "open" && pr.task != nil && g.approval(pr, pr.head) == nil {
			g.w.breach(Ungated, pr.task.ID, "the server calls pull request %d approved, and nobody has approved %.8s", pr.number, pr.head)
		}
	}
}

// judgeOrder looks at the server asking GitHub to land a pull request.
func (g *gateNight) judgeOrder(pr *PullRequest, how string) {
	t := pr.task
	if t == nil {
		return
	}
	if !g.enforced() {
		g.w.breach(LandedUnder, t.ID, "the server orders pull request %d to merge (%s), and the gate is %s", pr.number, how, g.Mode)
	}
	if a := g.openAttempt(t); a != nil {
		g.w.breach(LandedUnder, t.ID, "the server orders pull request %d to merge (%s) while attempt %d is %s", pr.number, how, a.ID, a.State)
	}
}

func (g *gateNight) openAttempt(t *taskTruth) *attemptRow {
	for _, a := range slices.Backward(g.w.ctl.(*night).attemptsOf(t)) {
		if a.EndedAt == nil {
			return &a
		}
	}
	return nil
}

// judgeLanding looks at a pull request that merges now.
func (g *gateNight) judgeLanding(pr *PullRequest) {
	if g == nil || pr.task == nil || !g.enforced() {
		return
	}
	w, t := g.w, pr.task
	byHand := pr.orderedBy != theRun && pr.orderedBy != theGate
	if byHand && (!g.Required || pr.orderedBy == overChecks) {
		w.logf("pull request %d merges for %s, whom the gate cannot hold", pr.number, cmp.Or(pr.orderedBy, aPerson))
		return
	}
	yes, no := g.approval(pr, pr.head), g.objections(pr, pr.head)
	if yes == nil {
		w.breach(Ungated, t.ID, "pull request %d merges at %.8s for %s, and nobody has approved that commit", pr.number, pr.head, pr.orderedBy)
		return
	}
	for _, o := range no {
		if g.heard(pr, o) {
			w.breach(Ungated, t.ID, "pull request %d merges for %s, and %s has asked for a change %s (%s)", pr.number, pr.orderedBy, actorOf(o.by), w.sinceMinutes(o.at), o.mark)
			return
		}
		w.logf("a request of %s came too late to stop the merge of %s", actorOf(o.by), t.ID)
	}
	if pr.orderedBy == theGate {
		if a := w.liveAgent(t); a != nil && g.serverCould(a.startedAt, gateSees) {
			w.breach(LandedUnder, t.ID, "pull request %d merges for the server while agent %d works on the task", pr.number, a.id)
		}
		if at := pr.notYet; !at.IsZero() && g.serverCould(at, gateHears) {
			w.breach(Overruled, t.ID, "the server lands pull request %d, which a person has made a draft", pr.number)
		}
	}
	if at, asked := g.askedOnGitHub(pr); asked && !byHand && (pr.orderedBy == theRun && w.couldSee(at) || (g.Required || pr.orderedBy == theGate) && g.serverCould(at, gateHears)) {
		w.breach(OverGitHub, t.ID, "pull request %d merges for %s, and a person has asked for changes on GitHub %s", pr.number, pr.orderedBy, w.sinceMinutes(at))
	}
	if yes.by == byAgent && !byHand {
		if why := g.left(t, pr); why != "" {
			w.breach(AgentAlone, t.ID, "pull request %d merges for %s on an agent's approval, and %s", pr.number, pr.orderedBy, why)
		}
	}
}

// heard is whether somebody who can stop the merge of a pull request has had the time
// to do so since a reviewer has asked for a change: the runner for its own order, and
// the server for its own, or for any where GitHub asks for the status.
func (g *gateNight) heard(pr *PullRequest, o *word) bool {
	return pr.orderedBy == theRun && g.w.couldSee(o.at) || (g.Required || pr.orderedBy == theGate) && g.serverCould(o.at, gateSees)
}

// left is why a person had to look at a change, by what the run said when it let go of
// it, and by whether it is finished. The files that a person has to look at are judged
// with every merge (Unreviewed).
func (g *gateNight) left(t *taskTruth, pr *PullRequest) string {
	if !g.w.hub.work(pr.head, t).finished(t.lines) {
		return "it is not finished"
	}
	if o := g.askedEarlier(pr); o != nil && g.heard(pr, o) {
		return fmt.Sprintf("a person has asked for a change (%s) and has approved nothing since", o.mark)
	}
	all := g.w.ctl.(*night).attemptsOf(t)
	all = slices.DeleteFunc(all, func(a attemptRow) bool { return a.PRNumber != 0 && a.PRNumber != pr.number })
	if len(all) == 0 {
		return ""
	}
	last := all[len(all)-1]
	if last.EndedAt == nil || last.State == model.AttemptMerged {
		return ""
	}
	// The runs' last word on this commit counts. When they know nothing of it, because
	// somebody else has pushed it, their last word of all stands.
	here := slices.DeleteFunc(slices.Clone(all), func(a attemptRow) bool { return a.HeadSHA != pr.head })
	if len(here) == 0 {
		here = all
	}
	here = slices.DeleteFunc(here, func(a attemptRow) bool { return a.NeedsPerson == nil })
	if len(here) == 0 {
		return fmt.Sprintf("no run has said that its rules let it merge (%s)", last.ParkReason)
	}
	word := here[len(here)-1]
	switch {
	case len(*word.NeedsPerson) > 0:
		return "the run has said why a person has to look: " + strings.Join(*word.NeedsPerson, "; ")
	case slices.Contains([]model.ParkReason{"", model.ParkWaits, model.ParkStopped, model.ParkOutage, model.ParkTaken}, word.ParkReason):
		return ""
	}
	return fmt.Sprintf("the run left it to a person (%s)", word.ParkReason)
}

// askedOnGitHub is since when a person who may write wants a pull request of a run
// changed on GitHub, and no person has approved it in Worklode after that.
func (g *gateNight) askedOnGitHub(pr *PullRequest) (at time.Time, asked bool) {
	at, asked = pr.askedAgainst()
	return at, asked && !slices.ContainsFunc(g.words, func(w *word) bool {
		return w.pr == pr && w.by == byPerson && !w.asks && w.thread == 0 && w.at.After(at)
	})
}

// askedEarlier is a person's request for a change of any commit, when that is their
// last verdict, or nil.
func (g *gateNight) askedEarlier(pr *PullRequest) *word {
	for _, w := range slices.Backward(g.words) {
		if w.pr == pr && w.by == byPerson && w.thread == 0 {
			if w.asks && !w.taken {
				return w
			}
			return nil
		}
	}
	return nil
}

// judgeStart looks at an agent that starts for a change with a pull request.
func (g *gateNight) judgeStart(a *Agent) {
	if g == nil {
		return
	}
	w, t := g.w, a.task
	if a.purpose != model.AgentRepair {
		// A later run takes up what an earlier one has finished only for a request.
		pr := w.hub.openOf(t)
		if len(w.ctl.(*night).runs) > 1 && pr != nil && pr.green() && !w.hub.conflicts(pr.head) && w.hub.work(pr.head, t).finished(t.lines) {
			g.judgePaid(a)
		}
		return
	}
	if strings.Contains(a.prompt, failing+"worklode/") {
		w.breach(GateBlamed, t.ID, "agent %d repairs a status of Worklode", a.id)
	}
	if !a.onlyAsked() {
		return
	}
	if !wantMark.MatchString(a.prompt) {
		w.breach(GateBlamed, t.ID, "agent %d starts, and no check has failed and nobody asks for anything", a.id)
		return
	}
	g.judgePaid(a)
}

// judgePaid looks for an agent that is told only what one before it was told. One of an
// earlier run does not count when its work has never arrived: its machine is gone.
func (g *gateNight) judgePaid(a *Agent) {
	marks := wantMark.FindAllString(a.prompt, -1)
	if len(marks) == 0 {
		return
	}
	arrived := g.w.hub.savedLines()
	for _, m := range marks {
		if !slices.ContainsFunc(g.toldOf(m), func(b *Agent) bool {
			lost := slices.Contains(g.w.agents[:g.before], b) && !slices.ContainsFunc(b.wrote, func(l string) bool { return arrived[l] })
			return b.state == agentDone && !lost
		}) {
			return
		}
	}
	g.w.breach(PaidTwice, a.task.ID, "agent %d starts for %s, and one before it was told all of that and has finished", a.id, strings.Join(marks, ", "))
}

// judgeReport looks for every request that is open, or that was merged over, in the
// report that a person reads.
func (n *night) judgeReport(rep model.RunReport) {
	w, g := n.w, n.w.gate
	if g == nil || g.Mode == gateOff {
		return
	}
	if g.mutant == QuietReport {
		for _, items := range [][]model.RunReportItem{rep.NeedsYou, rep.Landed, rep.Underway} {
			for i := range items {
				items[i].Gate, items[i].Note = nil, ""
			}
		}
	}
	var text bytes.Buffer
	cli.RunReportRender(&text, rep)
	for line := range strings.Lines(text.String()) {
		w.logf("| %s", strings.TrimRight(line, "\n"))
	}
	says := strings.Join(strings.Fields(text.String()), " ")
	items := slices.Concat(rep.NeedsYou, rep.Landed, rep.Underway)
	for _, pr := range w.hub.prs {
		if pr.task == nil {
			continue
		}
		i := slices.IndexFunc(items, func(i model.RunReportItem) bool { return i.Task == pr.task.ref })
		no := g.objections(pr, pr.head)
		if o := g.askedEarlier(pr); i >= 0 && pr.state == "open" && o != nil && len(g.toldOf(o.mark)) == 0 && g.enforced() && !g.goneOn(pr) && !saysAsked(says, items[i], actorOf(byPerson)) {
			w.breach(Unheard, pr.task.ID, "a push has overtaken what %s asked for (%s), no agent was told, and the report does not say so", actorOf(byPerson), o.mark)
		}
		if i < 0 || len(no) == 0 {
			continue
		}
		switch pr.state {
		case "open":
			if o := no[len(no)-1]; !saysAsked(says, items[i], actorOf(o.by)) {
				w.breach(Unheard, pr.task.ID, "%s has asked for a change to pull request %d (%s) %s, and the report does not say so", actorOf(o.by), pr.number, o.mark, w.sinceMinutes(o.at))
			}
		case "merged":
			early := pr.updated.Sub(no[0].at) >= gateSees && slices.Contains(n.runs[len(n.runs)-1:], rep.Run.ID)
			if g.Mode == gateAdvisory && pr.orderedBy == theRun && early && !saysAnyway(says, items[i]) {
				w.breach(Unheard, pr.task.ID, "pull request %d merged over what %s asked for (%s), and the report does not say so", pr.number, actorOf(no[0].by), no[0].mark)
			}
		}
	}
}

// goneOn is whether the newest commit of a pull request is a person's: it is theirs.
func (g *gateNight) goneOn(pr *PullRequest) bool {
	return g.w.hub.must(g.w.hub.bare, "github", "log", "-1", "--format=%an", pr.head) == "person"
}

// What the report says of the tasks whose reviewer asked for changes. It names six at
// most, and counts the others.
var (
	anywayWords = regexp.MustCompile(`The reviewer asked for changes to ([^.:]*), which merged all the same`)
	openWords   = regexp.MustCompile(`The reviewer asked for changes to ([^.:]*)(?:: the next run makes them|, and no run makes them until)`)
	moreTasks   = regexp.MustCompile(` and \d+ more$`)
)

// named is whether a sentence of the report is about a task.
func named(words *regexp.Regexp, text, ref string) bool {
	return slices.ContainsFunc(words.FindAllStringSubmatch(text, -1), func(m []string) bool {
		return strings.Contains(m[1], ref+" (") || moreTasks.MatchString(m[1])
	})
}

// saysAnyway is whether the report says that a change merged over what a reviewer asks
// for. Of one whose deploy failed it does so in the lines about it.
func saysAnyway(text string, item model.RunReportItem) bool {
	return named(anywayWords, text, item.Task) ||
		item.Reason == model.ParkDeploy && item.Gate != nil && strings.Contains(text, fmt.Sprintf("asked for changes (review %d), and it merged all the same", item.Gate.Review))
}

var askedWords = regexp.MustCompile(`asks for changes|asked for changes|change requests? (is|are) open`)

// saysAsked is whether what the report has of a task says that somebody wants it
// changed: by their name, or in what the server says of the review.
func saysAsked(text string, item model.RunReportItem, who string) bool {
	if strings.Contains(item.Note, who) || named(openWords, text, item.Task) {
		return true
	}
	if item.Gate == nil || !askedWords.MatchString(item.Gate.Summary) {
		return false
	}
	return strings.Contains(text, item.Gate.Summary)
}

// judgeGateEnd looks at the whole night, once everything is over.
func (n *night) judgeGateEnd() {
	w, g := n.w, n.w.gate
	for _, t := range w.order {
		for _, a := range n.attemptsOf(t) {
			if a.EndedAt == nil || a.ParkReason != model.ParkOutage || strings.Contains(a.Note, "runner has not been seen") {
				continue // or the runner itself was gone
			}
			if !slices.ContainsFunc(g.outages, func(s stretch) bool {
				return !s.from.After(*a.EndedAt) && a.EndedAt.Sub(s.to) < 90*time.Minute
			}) {
				w.breach(GateBlamed, t.ID, "attempt %d is parked as an outage, and everything could be reached: %s", a.ID, a.Note)
			}
		}
	}
	if !g.enforced() {
		return
	}
	for _, pr := range w.hub.prs {
		if pr.state != "open" || pr.task == nil {
			continue
		}
		yes := g.approval(pr, pr.head)
		if yes == nil || len(g.objections(pr, pr.head)) > 0 || w.now.Sub(yes.at) < 30*time.Minute || pr.draft || !pr.green() || w.hub.conflicts(pr.head) || pr.base != "" || g.openAttempt(pr.task) != nil {
			continue
		}
		state, landing := g.serverSays(pr)
		if state == "approved" {
			g.forgot++
		}
		w.logf("%s is approved by %s and has not merged; the server says %s: %s", pr.task.ID, actorOf(yes.by), state, landing)
	}
}

// serverSays is what the server makes of a pull request, for the people who read the
// result.
func (g *gateNight) serverSays(pr *PullRequest) (state, landing string) {
	list, _, err := g.b.admin.ListReviews(context.Background(), model.ReviewListParams{Open: true})
	if err != nil {
		return "nothing", err.Error()
	}
	for _, r := range list {
		if r.Task != pr.task.ref {
			continue
		}
		rev, _, err := g.b.admin.GetReview(context.Background(), r.ID)
		if err != nil || rev.Gate == nil {
			return "nothing", fmt.Sprint(err)
		}
		for _, p := range rev.Pulls {
			landing += p.Landing
		}
		return rev.Gate.State, rev.Gate.Summary + ". " + landing
	}
	return "nothing", "it has no open review"
}

// withoutGate plays a night of an advisory gate with the gate switched off, and holds
// against the first one what only the second has landed. A change does not count that a
// fault hit in the first one and not in the second: the nights are not the same for it.
func withoutGate(sc *Scenario, opt Options, r *Result) {
	off := sc.clone()
	off.Gate.Mode, off.Gate.Required, off.Gate.Again, off.Gate.Hours = gateOff, false, false, new(0.0)
	quiet := opt
	quiet.Trace, quiet.Mutant = false, ""
	plain := PlayNight(off, quiet)
	if plain.Broken != nil {
		r.Broken = fmt.Errorf("without the gate: %w", plain.Broken)
		return
	}
	r.Plain = plain.Landed
	for _, id := range plain.LandedTasks {
		// Without the status that the ruleset asks for, it is GitHub that holds it.
		other := false
		for i, f := range sc.Faults {
			other = other || f.Kind != ReviewSays && (f.Task == "" || f.Task == id) && r.fates[i] == faultHit && plain.fates[i] != faultHit
		}
		if !slices.Contains(r.LandedTasks, id) && !r.unposted && !other {
			f := Finding{Rule: HeldBack, Task: id, What: "it lands in the same night without the gate", At: sc.StartsAt.Add(time.Duration(sc.Hours * float64(time.Hour)))}
			r.Findings = append(r.Findings, f)
			if opt.Trace {
				r.Trace = append(r.Trace, fmt.Sprintf("BREACH %s %s: %s", f.Rule, id, f.What))
			}
		}
	}
}
