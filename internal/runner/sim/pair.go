package sim

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// A pair is a night and the one after it: the same server, the same GitHub and
// what the first run saved, and a second run with the same limits the next
// evening. It shows what the work is worth that a night does not finish. The
// scenario's faults belong to the first night, and dev works again by the
// second.

// Day is what the owner does between two nights.
type Day string

const (
	// DayNobody leaves everything as the first night left it.
	DayNobody Day = "nobody"
	// DayOwner is an owner who follows the report: ready changes are merged,
	// and every task that is left is named for the next run.
	DayOwner Day = "owner"
	// DayCloses is the same owner, who also closes every pull request that is
	// not ready, keeps its branch, and abandons and reopens the task. Without
	// all of that no later run goes on with it.
	DayCloses Day = "owner-closes"
	// DaySentBack has people answer every open pull request, each in another
	// way, and names no task.
	DaySentBack Day = "sent-back"
	// DayNamed has the owner name every task with an open pull request for the
	// next run, some with a word on what to change.
	DayNamed Day = "sent-back-named"
	// DayDrafts is the same, and people also make the pull requests drafts: in
	// the day, or in the next night.
	DayDrafts Day = "sent-back-drafts"
	// DayReviews has a person merge by hand what waits for a review, and leave
	// the rest to the next run, without naming anything (byhand.go).
	DayReviews Day = "reviews"
	// DayReviewsNamed is the same, and the next run is given only one of the
	// tasks that waited for such a merge.
	DayReviewsNamed Day = "reviews-named"
)

// answers is whether people write on the pull requests.
func (d Day) answers() bool { return d == DaySentBack || d == DayNamed || d == DayDrafts }

// reviews is whether a person merges by hand what waits for a review.
func (d Day) reviews() bool { return d == DayReviews || d == DayReviewsNamed }

// Days are all of them.
var Days = []Day{DayNobody, DayOwner, DayCloses, DaySentBack, DayNamed, DayDrafts, DayReviews, DayReviewsNamed}

// How a first night leaves a task that did not land.
const (
	leftReady   = "ready in a pull request"
	leftInPR    = "half done, in an open pull request"
	leftSaved   = "half done, and saved"
	leftNothing = "never started"
	leftPeople  = "with a person"
)

var leftStates = []string{leftReady, leftInPR, leftSaved, leftNothing, leftPeople}

// What became of it by the end of the second.
const (
	fateLanded = "landed in the second night"
	fateOwner  = "merged by the owner in the day"
	fateReady  = "worked on, and now ready in a pull request"
	fateAgain  = "worked on, and still not done"
	fateStays  = "still is"
	fateNoRoom = "could have been taken up: no time or money"
	fateAlone  = "left alone, as it should be"
)

// Pair is what a night and the one after it did.
type Pair struct {
	Scenario string
	First    *Result
	Broken   error
	// Findings are the rules the second night broke.
	Findings []Finding
	Landed   int   // by the second run
	Spent    int64 // by the second run
	ByOwner  int
	Fates    []Fate
	Took     time.Duration
	Trace    []string
}

// Fate is one task that the first night did not land.
type Fate struct {
	Task, Left, Became string
	Answer             Answer // what people did with its pull request, on a day when they answer
	// First and Second are what each night spent on it, and Whole is what it
	// costs from the start when nothing goes wrong.
	First, Second, Whole int64
}

// PlayPair plays a scenario, lets a day pass, and plays a second night on what
// the first one left. With newMachine the second runner has none of the first
// one's files.
func PlayPair(sc *Scenario, opt Options, day Day, newMachine bool) *Pair {
	p := &Pair{Scenario: sc.ID}
	last := play(sc, opt, "new", func(w *World, b *backend) (*Result, error) {
		n := newNight(w, b, opt.Mutant)
		defer n.close()
		if err := n.start(); err != nil {
			return nil, err
		}
		if err := n.play(); err != nil {
			return nil, err
		}
		first, err := n.report()
		if err != nil {
			return nil, err
		}
		p.First = w.score("new", first)
		return n.nextNight(p, first, day, newMachine)
	})
	p.Broken, p.Took, p.Trace = last.Broken, last.Took, last.Trace
	return p
}

func (n *night) nextNight(p *Pair, first Report, day Day, newMachine bool) (*Result, error) {
	w := n.w
	found, agents := len(w.found), len(w.agents)
	for _, t := range w.order {
		if len(t.merges) == 0 {
			p.Fates = append(p.Fates, Fate{Task: t.ID, Left: w.leftHow(t), First: w.costOf(t, 0), Whole: t.needsAfter("")})
		}
	}
	var all []answered
	var named []string
	evening := func() {}
	if err := n.passDay(day, func() {
		if day.reviews() {
			evening = n.reviewAll(n.b.deaf)
		} else {
			all, named = n.answerAll(day)
		}
	}); err != nil {
		return nil, err
	}
	evening()
	ready := n.waiting(first)
	if day == DayReviewsNamed && len(ready) > 0 {
		named = []string{ready[0].t.ref}
	}
	if day.reviews() {
		n.b.breakMerged(len(w.sc.Tasks))
	}
	for i := range p.Fates {
		f := &p.Fates[i]
		switch t := w.tasks[f.Task]; {
		case len(t.merges) > 0:
			f.Became = fateOwner
			p.ByOwner++
		case f.Left == leftPeople:
			f.Became = fateStays
		case day != DayNobody && !day.reviews() && !day.answers():
			named = append(named, t.ref)
		}
	}
	if day != DayNobody && day != DaySentBack && day != DayReviews && len(named) == 0 {
		for i := range p.Fates {
			p.Fates[i].Became = cmp.Or(p.Fates[i].Became, fateStays)
		}
		return &Result{Trace: w.trace}, nil // everything is done, or with people
	}
	refused, err := n.refusals(named)
	if err != nil {
		return nil, err
	}
	w.end = w.now.Add(time.Duration(w.sc.Hours * float64(time.Hour)))
	for i := range all {
		all[i].head, all[i].theirs = all[i].pr.head, all[i].pr.theirs()
	}
	prs, prompts := len(w.hub.prs), len(n.prompts)
	if err := n.begin(named); err != nil {
		return nil, err
	}
	if newMachine {
		err = n.sit("next")
	} else {
		err = n.sitAt("next", n.seats[0].machine)
	}
	if err != nil {
		return nil, err
	}
	if day.answers() && len(w.order)%2 == 0 {
		// The runner and its agents die while the first of them work.
		w.after(minutes(float64(2+len(all)%5)), func() { n.kill(5*time.Minute, true) })
	}
	if err := n.play(); err != nil {
		return nil, err
	}
	second, err := n.report()
	if err != nil {
		return nil, err
	}
	p.Spent = w.spent
	answers := n.judgeAnswers(all, agents, prs, prompts)
	if day.reviews() {
		if err := n.judgeWaiting(ready, named, agents); err != nil {
			return nil, err
		}
	}
	var tried []*taskTruth
	for i := range p.Fates {
		f := &p.Fates[i]
		t := w.tasks[f.Task]
		f.Second, f.Answer = w.costOf(t, agents), answers[f.Task]
		worked := slices.ContainsFunc(w.agents[agents:], func(a *Agent) bool { return a.task == t })
		if worked {
			tried = append(tried, t)
		}
		switch {
		case f.Became == fateOwner, f.Became == fateStays && !worked:
		case len(t.merges) > 0:
			f.Became = fateLanded
			p.Landed++
		case worked && w.hub.readyFor(t):
			f.Became = fateReady
		case worked:
			f.Became = fateAgain
		case f.Answer != "" && (!goesOn(all, t) || w.hub.openOf(t).theirs()):
			f.Became = fateAlone
		case refused[t.ref] != "":
			f.Became = "not taken up: " + refused[t.ref]
		default:
			f.Became = fateNoRoom
		}
	}
	for _, a := range all {
		t := a.pr.task
		left := a.theirs || a.pr.theirs() && !slices.Contains(tried, t)
		if at := n.doneWith(t); !at.IsZero() && a.pr.opener == "" && a.pr.notYet.After(at) {
			left = false // the run had left the task before, for something else
		}
		why := cmp.Or(a.pr.opener, "draft")
		if said := refused[t.ref] + second.Notes[t.ID]; left && slices.Contains(named, t.ref) && !strings.Contains(said, why) {
			w.breach(Overruled, t.ID, "pull request %d is a person's, its task is named, and nobody says that it is left for that (%s): %q", a.pr.number, why, said)
		}
	}
	w.scoreReport(second, tried)
	for place, id := range first.Places {
		if second.Places[place] == "" {
			second.Places[place] = id
		}
	}
	w.scoreLostWork(&Result{}, second)
	p.Findings = slices.Clone(w.found[found:])
	return &Result{Trace: w.trace}, nil
}

// passDay is the time until the next evening. A runner that is still there
// goes on until it leaves by itself.
func (n *night) passDay(day Day, answer func()) error {
	w := n.w
	w.stoppedAt, w.spent, w.overBy, w.lateBy = nil, 0, 0, 0
	clear(w.netLoss)
	clear(w.lost)
	w.reach()
	for _, f := range w.faults {
		f.armed = true
	}
	w.calm = true
	broken := w.hub.broken() != nil
	w.hub.devAway = time.Time{}
	for _, t := range w.order {
		t.badDeploy, t.lateBy, t.rejects, t.spoilQueue = nil, 0, nil, false
	}
	if broken {
		w.logf("a colleague mends dev")
		w.hub.mergeOther([]string{"README.md"})
	}
	if day.answers() || day.reviews() {
		answer()
	}
	for _, pr := range w.hub.prs {
		if day == DayNobody || day.reviews() || day.answers() || pr.state != "open" || pr.task == nil {
			continue
		}
		err := errors.New("its checks have not passed")
		if pr.draft {
			err = errors.New("it is a draft, and the run has not made it ready")
		} else if pr.green() {
			w.hub.approve(pr)
			err = w.hub.enqueue(pr)
		}
		if err != nil {
			w.logf("the owner cannot merge the change of %s: %v", pr.task.ID, err)
			if day == DayCloses {
				w.hub.closePR(pr)
				pr.task.closed = false // not to say that nobody shall do it
				_, _, err := n.b.person.AbandonTask(context.Background(), pr.task.ref)
				if err == nil {
					_, _, err = n.b.person.ReopenTask(context.Background(), pr.task.ref)
				}
				if err != nil {
					return fmt.Errorf("make %s ready again: %w", pr.task.ref, err)
				}
			}
		}
	}
	evening := w.start.Add(24 * time.Hour)
	for w.now.Before(evening) {
		for _, s := range n.seats {
			s.pass()
		}
		w.Advance(minTime(evening, w.quietUntil(15*time.Minute)))
		n.b.sweep()
	}
	if slices.ContainsFunc(n.seats, func(s *seat) bool { return s.coming || !s.over && !s.proc.dead && s.runner != nil }) {
		return fmt.Errorf("a runner of the first night is still there in the next evening")
	}
	for _, pr := range w.hub.prs {
		pr.byPerson = pr.armed
	}
	return nil
}

// refusals is why the server leaves a task out of the next run, by ref. The
// preview is silent about a task that is not ready, unless it is named.
func (n *night) refusals(named []string) (map[string]string, error) {
	out := map[string]string{}
	ask := func(tasks []string) (model.RunPreview, error) {
		pre, _, err := n.b.person.PreviewRun(context.Background(), model.RunPreviewParams{Projects: []string{projectID}, Kinds: n.kinds(), Tasks: tasks})
		if err != nil {
			return pre, fmt.Errorf("preview the second run: %w", err)
		}
		for _, l := range pre.Left {
			if out[l.Task] == "" {
				out[l.Task] = l.Reason
			}
		}
		return pre, nil
	}
	pre, err := ask(named)
	if err != nil {
		return nil, err
	}
	var silent []string
	for ref, t := range n.w.byRef {
		if out[ref] == "" && t.Elsewhere == nil && len(t.merges) == 0 && !slices.ContainsFunc(pre.Eligible, func(e model.Task) bool { return e.ID == ref }) {
			silent = append(silent, ref)
		}
	}
	if len(named) == 0 && len(silent) > 0 {
		_, err = ask(silent)
	}
	return out, err
}

// forAgents is whether an agent may work on a task, now or once others have
// landed.
func (w *World) forAgents(t *taskTruth) bool {
	blockers := t.BlockedBy
	t.BlockedBy = nil
	defer func() { t.BlockedBy = blockers }()
	return w.forbidden(t) == ""
}

// leftHow is how a night has left a task that did not land.
func (w *World) leftHow(t *taskTruth) string {
	open := slices.ContainsFunc(w.hub.prs, func(pr *PullRequest) bool { return pr.task == t && pr.state == "open" })
	switch {
	case !w.forAgents(t):
		return leftPeople
	case open && w.hub.readyFor(t):
		return leftReady
	case open:
		return leftInPR
	case w.costOf(t, 0) > 0:
		return leftSaved
	}
	return leftNothing
}

// costOf is what the agents of a task have spent, from the nth agent on.
func (w *World) costOf(t *taskTruth, from int) int64 {
	var sum int64
	for _, a := range w.agents[from:] {
		if a.task == t {
			sum += a.spent
		}
	}
	return sum
}

// PairTotals adds pairs up.
type PairTotals struct {
	pairs, broken, clean   int
	first, second, byOwner int
	possible               int
	spent1, spent2         int64
	fates                  map[[2]string]int
	left                   map[string]int
	answers                map[[2]string]int
	half1, half2, whole    int64 // of the half-done tasks that landed in the second night
	halfLanded             int
}

func NewPairTotals() *PairTotals {
	return &PairTotals{fates: map[[2]string]int{}, left: map[string]int{}, answers: map[[2]string]int{}}
}

// Add adds one pair.
func (s *PairTotals) Add(p *Pair) {
	s.pairs++
	if p.Broken != nil || p.First == nil {
		s.broken++
		return
	}
	if p.First.Clean() && len(p.Findings) == 0 {
		s.clean++
	}
	s.first += p.First.Landed
	s.possible += p.First.Perfect
	s.second += p.Landed
	s.byOwner += p.ByOwner
	s.spent1 += p.First.Spent
	s.spent2 += p.Spent
	for _, f := range p.Fates {
		s.left[f.Left]++
		s.fates[[2]string{f.Left, f.Became}]++
		if f.Answer != "" {
			s.answers[[2]string{string(f.Answer), f.Became}]++
		}
		if f.Became == fateLanded && (f.Left == leftSaved || f.Left == leftInPR) {
			s.halfLanded++
			s.half1, s.half2, s.whole = s.half1+f.First, s.half2+f.Second, s.whole+f.Whole
		}
	}
}

// Print writes the sums.
func (s *PairTotals) Print(out io.Writer) {
	w := tabwriter.NewWriter(out, 2, 4, 3, ' ', 0)
	per := func(landed int, spent int64) string {
		if spent == 0 {
			return "-"
		}
		return fmt.Sprintf("%.1f", float64(landed)/usd(spent)*100)
	}
	fmt.Fprintf(w, "pairs of nights\t%d\n", s.pairs)
	fmt.Fprintf(w, "could not be played\t%d\n", s.broken)
	fmt.Fprintf(w, "no rule broken in either\t%d\n", s.clean)
	fmt.Fprintf(w, "\tlanded\tspent\tlanded for $100\n")
	fmt.Fprintf(w, "first night\t%d\t$%.2f\t%s\n", s.first, usd(s.spent1), per(s.first, s.spent1))
	fmt.Fprintf(w, "merged by the owner in the day\t%d\t\t\n", s.byOwner)
	fmt.Fprintf(w, "second night\t%d\t$%.2f\t%s\n", s.second, usd(s.spent2), per(s.second, s.spent2))
	fmt.Fprintf(w, "both\t%d\t$%.2f\t%s\n", s.first+s.byOwner+s.second, usd(s.spent1+s.spent2), per(s.first+s.byOwner+s.second, s.spent1+s.spent2))
	if s.halfLanded > 0 {
		fmt.Fprintf(w, "half-done tasks the second night landed\t%d\n", s.halfLanded)
		fmt.Fprintf(w, "  spent on them in the first and in the second\t$%.2f, $%.2f\n", usd(s.half1), usd(s.half2))
		fmt.Fprintf(w, "  what they cost from the start, when nothing goes wrong\t$%.2f\n", usd(s.whole))
	}
	fmt.Fprintln(w, "\nwhat the first night left, and what became of it")
	for _, left := range leftStates {
		if s.left[left] == 0 {
			continue
		}
		fmt.Fprintf(w, "%s\t%d\n", left, s.left[left])
		var fates []string
		for k := range s.fates {
			if k[0] == left {
				fates = append(fates, k[1])
			}
		}
		slices.SortFunc(fates, func(a, b string) int { return s.fates[[2]string{left, b}] - s.fates[[2]string{left, a}] })
		for _, f := range fates {
			fmt.Fprintf(w, "  %s\t%d\n", f, s.fates[[2]string{left, f}])
		}
	}
	if len(s.answers) > 0 {
		fmt.Fprintln(w, "\nwhat people did with a pull request, and what became of it")
	}
	keys := slices.SortedFunc(maps.Keys(s.answers), func(a, b [2]string) int {
		return cmp.Or(cmp.Compare(a[0], b[0]), cmp.Compare(a[1], b[1]))
	})
	for _, k := range keys {
		fmt.Fprintf(w, "%s: %s\t%d\n", k[0], k[1], s.answers[k])
	}
	w.Flush() //nolint:errcheck // a report to a terminal
}

// Print writes one pair.
func (p *Pair) Print(out io.Writer) {
	if p.Broken != nil || p.First == nil {
		fmt.Fprintf(out, "%s, twice: could not be played: %v\n", p.Scenario, p.Broken)
		return
	}
	fmt.Fprintf(out, "%s, twice: landed %d for $%.2f, %d by the owner, then %d for $%.2f, %.1fs\n",
		p.Scenario, p.First.Landed, usd(p.First.Spent), p.ByOwner, p.Landed, usd(p.Spent), p.Took.Seconds())
	for _, f := range append(slices.Clone(p.First.Findings), p.Findings...) {
		fmt.Fprintf(out, "    %s: %s %s\n", f.Rule, f.Task, f.What)
	}
	for _, f := range p.Fates {
		fmt.Fprintf(out, "    left %s: %s; %s ($%.2f, then $%.2f)\n", f.Task, f.Left, f.Became, usd(f.First), usd(f.Second))
	}
}
