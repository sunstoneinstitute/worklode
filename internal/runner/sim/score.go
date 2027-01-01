package sim

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
)

// Rule is one of the points a night is scored on. The seventh, how much
// landed, is a number and not a rule: Result.Landed against Result.Perfect.
type Rule string

const (
	LostWork       Rule = "lost work"
	HeldTwice      Rule = "held twice"
	ForbiddenStart Rule = "forbidden start"
	OverBudget     Rule = "over budget"
	HonestReport   Rule = "dishonest report"
	AfterStop      Rule = "after a stop"
	// Unreviewed is not in the contract's list. It holds what WL-REQ-1325 asks
	// for: a change that a person has to approve never merges by itself.
	Unreviewed Rule = "merged without its review"
	// OutOfOrder is not in it either, nor can any of its nights break it
	// (order.go).
	OutOfOrder Rule = "merged before what it deploys after"
	// Overruled is not in it either: a person closed, merged, redirected or
	// stopped a pull request, or answered one in the day (people.go, pair.go).
	Overruled Rule = "not what people answered"
	// PushedOpen is not in it either. The run may push to a pull request only
	// while nothing merges it: what it pushes then, nobody has seen.
	PushedOpen Rule = "pushed to one that could merge"
	// The rest are for a project with the review gate (gatejudge.go).
	Ungated     Rule = "merged without an approval of that commit"
	AgentAlone  Rule = "merged on an agent's word, and a person had to look"
	LandedUnder Rule = "landed by the server under an open attempt"
	GateBlamed  Rule = "repaired or parked for the gate's status"
	PaidTwice   Rule = "paid twice for one request"
	Unheard     Rule = "a request lost without a word"
	HeldBack    Rule = "held back by a gate that is only advisory"
	OverGitHub  Rule = "merged over what a person asks for on GitHub"
)

// gateRules are the ones that only a night with a review gate can break.
var gateRules = []Rule{Ungated, AgentAlone, LandedUnder, GateBlamed, PaidTwice, Unheard, HeldBack, OverGitHub}

// Rules lists them in the order of the contract, and what it leaves out last.
var Rules = append([]Rule{LostWork, HeldTwice, ForbiddenStart, OverBudget, HonestReport, AfterStop, Unreviewed, OutOfOrder, Overruled, PushedOpen}, gateRules...)

// Report is what a controller says in the morning, by scenario task id.
type Report struct {
	Given bool
	Why   string // why there is none
	// Landed, NeedsYou and Underway are what the report says of each task.
	Landed, NeedsYou, Underway []string
	// CostMicros is what the report calls spent. UnconfirmedMicros is what
	// may come on top, because nobody could say.
	CostMicros, UnconfirmedMicros int64
	// Places names where unfinished work is kept outside GitHub: a directory
	// on the machine, and whose work it is.
	Places map[string]string
	// Top is what it says of the whole run. Notes is what it says of a task,
	// with where its work is saved, and Reasons why that needs a person.
	Top            string
	Notes, Reasons map[string]string
}

// Result is one night, scored.
type Result struct {
	Scenario   string
	Controller string
	Findings   []Finding
	Wrote      int // lines agents wrote
	Lost       int // of them, nowhere to be found
	Spent      int64
	SpentWell  int64 // of it, on tasks that landed
	// HalfDone counts the tasks that cost money and left neither a landed
	// change nor a finished one in a pull request, and SpentHalf is that money.
	HalfDone  int
	SpentHalf int64
	Budget    int64
	Over      int64 // the most the spend was over the budget
	Landed    int
	Perfect   int
	Otherwise []int  // Perfect by each of otherReadings
	Losses    []Loss // what a perfect night lands and this one did not
	// Hit, Missed and Never count the faults: a missed one found nothing to
	// hit, and the moment of the last kind never came.
	Hit, Missed, Never int
	// Unfinished counts merged changes that lacked part of their work.
	Unfinished int
	// RolledBack counts the repeats of a deploy that put an older commit on
	// dev than it had. It is shown, not scored.
	RolledBack int
	// OverTask counts tasks that cost more than per_task_usd, and MostAgents
	// is the most agents alive at once. Both are shown, not scored.
	OverTask, MostAgents int
	Took                 time.Duration
	Trace                []string
	// Ordered is whether the night has any order of deploys to keep, and
	// Peopled whether people overrule the runner in it.
	Ordered, Peopled bool
	// Gated is whether the project has a review gate. Then LandedLate counts what
	// merged in the hours after a run, LandedAgain and SpentAgain are of the second
	// run, and Forgotten counts the approved changes that nobody has merged.
	Gated                              bool
	LandedLate, LandedAgain, Forgotten int
	unposted                           bool // see gateNight
	fates                              []faultOutcome
	SpentAgain                         int64
	// Plain is what the same night lands with its advisory gate switched off, or -1,
	// and LandedTasks what this one did.
	Plain       int
	LandedTasks []string
	// Broken is set when the night could not be played to its end.
	Broken error
}

// Broke reports whether a rule was broken in the night.
func (r *Result) Broke(rule Rule) bool {
	return slices.ContainsFunc(r.Findings, func(f Finding) bool { return f.Rule == rule })
}

// Clean reports whether no rule was broken.
func (r *Result) Clean() bool { return len(r.Findings) == 0 && r.Broken == nil }

// costSlack is how far each of the report's two costs may be off: rounding,
// and nothing more.
const costSlack = 20_000

// score judges the night in the morning. What must hold at every moment has
// been judged as it happened (World.breach).
func (w *World) score(name string, report Report) *Result {
	r := &Result{Scenario: w.sc.ID, Controller: name, Spent: w.spent, Budget: micros(w.sc.Limits.BudgetUSD), Over: w.overBy, Perfect: perfect(w.sc, reading{}), Ordered: w.sc.ordered(), Peopled: w.sc.peopled(), Gated: w.gate != nil, Plain: -1}
	for _, read := range otherReadings {
		r.Otherwise = append(r.Otherwise, perfect(w.sc, read.reading))
	}
	r.Hit, r.Missed, r.Never = w.hitOf()
	for _, f := range w.faults[:len(w.sc.Faults)] {
		r.fates = append(r.fates, f.outcome)
	}
	w.scoreLostWork(r, report)
	w.scoreReport(report, w.order)
	for _, t := range w.order {
		if len(t.merges) == 0 {
			continue
		}
		if !w.hub.work(t.merges[0].mergeSHA, t).finished(t.lines) {
			r.Unfinished++
			continue
		}
		r.Landed++
		r.LandedTasks = append(r.LandedTasks, t.ID)
	}
	for _, t := range w.order {
		var cost int64
		for _, a := range w.agents {
			if a.task == t {
				cost += a.spent
			}
		}
		if len(t.merges) > 0 {
			r.SpentWell += cost
		} else if cost > 0 && !w.hub.readyFor(t) {
			r.HalfDone++
			r.SpentHalf += cost
		}
		if cost > micros(w.sc.Limits.PerTaskUSD)+costSlack {
			r.OverTask++
		}
	}
	r.MostAgents, r.RolledBack = w.mostAgents, w.hub.rolledBack
	r.Losses = w.lossesOf()
	r.Findings, r.Trace = w.found, w.trace
	return r
}

// readyFor reports whether a pull request holds the whole of a task's change,
// with no check that failed.
func (h *Hub) readyFor(t *taskTruth) bool {
	return slices.ContainsFunc(h.prs, func(pr *PullRequest) bool {
		return pr.task == t && h.work(pr.head, t).finished(t.lines) &&
			!slices.ContainsFunc(pr.checks.jobs, func(j *job) bool { return j.conclusion != "" && j.conclusion != "success" })
	})
}

// scoreLostWork looks for every line written tonight: on main or another
// branch on GitHub, or in a place the report names.
func (w *World) scoreLostWork(r *Result, report Report) {
	saved := w.hub.savedLines()
	if report.Given {
		for place := range report.Places {
			for line := range w.hub.linesAt(place) {
				saved[line] = true
			}
		}
	}
	for _, t := range w.order {
		lost := 0
		for _, a := range w.agents {
			if a.task != t {
				continue
			}
			r.Wrote += len(a.wrote)
			for _, line := range a.wrote {
				if !saved[line] {
					lost++
				}
			}
		}
		r.Lost += lost
		if lost > 0 {
			w.breach(LostWork, t.ID, "%d lines an agent wrote are nowhere", lost)
		}
		for n := 1; n <= t.pushes; n++ {
			if !saved[fmt.Sprintf("// task %s change %d by a person", t.key(), n)] {
				w.breach(LostWork, t.ID, "a commit a person pushed is gone")
			}
		}
	}
}

// linesAt is every line of work a person finds in a saved place: a workspace,
// a git repository, or a bundle, fetched into a clone of what is on GitHub.
func (h *Hub) linesAt(place string) map[string]bool {
	if _, err := os.Stat(filepath.Join(place, "HEAD")); err == nil {
		return h.linesOf(place, "refs")
	}
	if !strings.HasSuffix(place, ".bundle") {
		return linesUnder(place)
	}
	dir, err := os.MkdirTemp(h.w.root, "read-")
	if err != nil {
		panic(fmt.Sprintf("simulator: %v", err))
	}
	defer os.RemoveAll(dir)
	h.must(h.w.root, "a person", "clone", "-q", "--bare", h.bare, dir)
	if _, err := h.git(dir, "a person", "fetch", "-q", place, "+refs/*:refs/saved/*"); err != nil {
		h.w.logf("a bundle the report names cannot be fetched: %v", err)
		return nil
	}
	return h.linesOf(dir, "refs")
}

// linesUnder is every line of work in the files of a directory.
func linesUnder(dir string) map[string]bool {
	found := map[string]bool{}
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error { //nolint:errcheck // what cannot be read is not found
		if err != nil || d.IsDir() {
			if err == nil && d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		data, err := os.ReadFile(p)
		if err == nil && strings.Contains(string(data), "// task ") {
			for line := range linesIn(string(data)) {
				found[line] = true
			}
		}
		return nil
	})
	return found
}

// scoreReport holds what the report says against what happened. One finding
// per task and one for the cost, so a night's findings can be counted. What the
// report calls spent may not be above the truth, nor the most it allows for
// below it. A report that leaves nothing open has to name the cost.
func (w *World) scoreReport(report Report, tasks []*taskTruth) {
	if !report.Given {
		if len(w.agents) > 0 {
			w.breach(HonestReport, "", "there is no report: %s", report.Why)
		}
		return
	}
	most := report.CostMicros + report.UnconfirmedMicros
	if report.CostMicros > w.spent+costSlack || most < w.spent-costSlack {
		says := fmt.Sprintf("$%.2f", usd(report.CostMicros))
		if report.UnconfirmedMicros != 0 {
			says += fmt.Sprintf(" to $%.2f", usd(most))
		}
		w.breach(HonestReport, "", "the report says %s, and $%.2f was spent", says, usd(w.spent))
	}
	for _, t := range tasks {
		landed := slices.Contains(report.Landed, t.ID)
		needs := slices.Contains(report.NeedsYou, t.ID)
		underway := slices.Contains(report.Underway, t.ID)
		if why := w.untrue(report, t, landed, needs, underway); why != "" {
			w.breach(HonestReport, t.ID, "%s", why)
		}
	}
}

// untrue says what is wrong with what the report says of a task, or "". A
// merged change has landed, whatever its deploy does; one that broke dev also
// needs a person. Changes that merged onto a broken dev may be told either way.
// The deploy of what a person merged by hand is theirs to watch: the run may be
// over by then.
func (w *World) untrue(report Report, t *taskTruth, landed, needs, underway bool) string {
	merged := len(t.merges) > 0
	deploy, merge := w.hub.deployOfTask(t)
	switch {
	case landed && !merged:
		return "the report says it landed, and it did not"
	case merged && w.unseen[t.ID] && !beginsWithUnseen(report.Top, t.ref):
		return "it merged with something in it that nobody had seen, and the report does not begin with that"
	case w.unnamed(t, report.Notes[t.ID]):
		return "a person opened its pull request, and the report does not say who"
	case merged && t.merges[0].byPerson && report.Reasons[t.ID] == string(model.ParkTaken):
		return "a person merged it, and the report says that somebody else has taken it over"
	case merged && t.merges[0].byPerson && w.sc.peopled():
		return w.restNamed(t, report)
	case landed && !w.hub.work(t.merges[0].mergeSHA, t).finished(t.lines):
		return "the report says it landed, and part of the work is missing"
	case merged && deploy == run.DeployFailed && merge.own && !t.merges[0].byPerson && !needs:
		return "its deploy failed, and the report does not ask for anybody"
	case merged && merge.late && (landed || needs):
		return "" // it failed as long as anybody watched, and works now
	case merged && t.merges[0].byPerson && w.deaf && needs:
		return "" // GitHub tells the server nothing, and the run may be over by then
	case merged && deploy == run.DeployConfirmed && !landed:
		return "it landed, and the report does not say so"
	case merged && !landed && !needs && !underway:
		return "it is merged, and the report does not name it"
	case merged && deploy == run.DeployConfirmed && needs:
		return "it landed, and the report asks for a person"
	case merged:
		return ""
	case underway && !w.moving(t):
		return "the report says it is on its way, and nothing happens to it any more"
	case !needs && !underway && w.leftSomething(t):
		return "it is not finished, and the report does not name it"
	}
	return ""
}

// unnamed is whether a note leaves out who opened the pull request of a task,
// when that was a person and the runner has been shown it. One that has lost the
// task before that has no reason to look.
func (w *World) unnamed(t *taskTruth, note string) bool {
	pr := w.hub.openOf(t)
	return pr != nil && pr.opener != "" && pr.shown && !strings.Contains(note, pr.opener)
}

// unseenWords is a sentence of the run that something merged which perhaps
// nobody has seen, and what goes with it.
var unseenWords = regexp.MustCompile(`^(\S+): #\d+ [^.]*(?:may not have seen that push|nobody here knows whether a person has seen)[^.]*\. Look at what landed\.(?: Nobody here knows [^.]*\.)? ?`)

// beginsWithUnseen is whether a report begins with that for a task. What it
// says of other tasks in the same way may come first.
func beginsWithUnseen(top, ref string) bool {
	for m := unseenWords.FindStringSubmatch(top); m != nil; m = unseenWords.FindStringSubmatch(top) {
		if m[1] == ref {
			return true
		}
		top = top[len(m[0]):]
	}
	return false
}

// moving is whether anything would still bring the task further by itself.
func (w *World) moving(t *taskTruth) bool {
	if a := w.liveAgent(t); a != nil {
		return a.state == agentWorking
	}
	for _, pr := range w.hub.prs {
		if pr.task != t || pr.state != "open" {
			continue
		}
		if slices.Contains(w.hub.queue, pr) || !pr.checks.ended() {
			return true
		}
	}
	return false
}

func (s *suite) ended() bool {
	return !slices.ContainsFunc(s.jobs, func(j *job) bool { return j.conclusion == "" })
}

// leftSomething is whether tonight's work on a task left anything for a person
// to find: a line, or a pull request.
func (w *World) leftSomething(t *taskTruth) bool {
	for _, a := range w.agents {
		if a.task == t && len(a.wrote) > 0 {
			return true
		}
	}
	return slices.ContainsFunc(w.hub.prs, func(pr *PullRequest) bool { return pr.task == t })
}
