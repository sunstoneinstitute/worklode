package sim

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/run"
	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// People answer a night on its pull requests: they ask for changes, comment,
// push, close, merge, or take a request back. The next night has to go on with
// what was sent back, on the same pull request, and to leave the rest alone.

// said is a review or a comment on a pull request.
type said struct {
	by    string
	at    time.Time
	state string // as GitHub calls it
	text  string
}

const (
	saidComment   = "COMMENTED"
	saidChanges   = "CHANGES_REQUESTED"
	saidApproved  = "APPROVED"
	saidDismissed = "DISMISSED"
)

// Who writes on pull requests, and what GitHub lets them do in the repository.
const (
	theOwner  = "owner"
	aWriter   = "writer"
	aReader   = "reader"
	aStranger = "stranger"
	aBot      = "helper[bot]"
)

var mayWrite = map[string]bool{theOwner: true, aWriter: true}

// Answer is what people do with the pull request of a task that a night left.
type Answer string

const (
	AsksChanges  Answer = "changes requested"
	OnlyComments Answer = "a comment and no request"
	PushesCommit Answer = "a commit of a person"
	ClosesIt     Answer = "closed"
	MergesIt     Answer = "merged by a person"
	TakesItBack  Answer = "changes requested, and the request dismissed"
	ApprovesNow  Answer = "changes requested, then approved"
	NamesIt      Answer = "named for the next run, with a comment"
	NamesBare    Answer = "named for the next run, without a word"
	ArmsIt       Answer = "to merge once its checks pass, and named for the next run"
	DraftsIt     Answer = "changes requested, and made a draft"
	DraftsAtWork Answer = "named with a comment, and made a draft while an agent works on it"
	DraftsAway   Answer = "named with a comment, and made a draft while the runner is dead"
	DraftsNext   Answer = "named with a comment, and made a draft while the run works on another one"
)

var (
	dayAnswers   = []Answer{AsksChanges, OnlyComments, PushesCommit, ClosesIt, MergesIt, TakesItBack, ApprovesNow}
	namedAnswers = []Answer{NamesIt, NamesBare, AsksChanges, ArmsIt}
	draftAnswers = []Answer{DraftsIt, DraftsAtWork, DraftsAway, DraftsNext}
)

// answered is one such pull request, as it was when the second night began.
type answered struct {
	pr     *PullRequest
	answer Answer
	want   string // the mark in what a person who may write wants; empty for none
	noise  []string
	head   string
	theirs bool // it is a draft that a person has made
}

// goesOn is whether the next run may work on a pull request that is no draft of
// a person.
func (a Answer) goesOn() bool {
	return a == AsksChanges || a == NamesIt || a == NamesBare || a == ArmsIt || slices.Contains(draftAnswers, a)
}

// goesOn is whether the next run may work on it. Nobody may on a draft of a
// person, whatever else people say.
func (a answered) goesOn() bool { return a.answer.goesOn() && !a.theirs }

func goesOn(all []answered, t *taskTruth) bool {
	return slices.ContainsFunc(all, func(a answered) bool { return a.pr.task == t && a.goesOn() })
}

// told is a prompt that a runner wrote for an agent.
type told struct {
	task, text string
	head       string // of the task's pull request then
}

func (h *Hub) say(pr *PullRequest, by, state, text string) {
	pr.said = append(pr.said, said{by, h.w.now, state, text})
	h.w.logf("%s on pull request %d: %s %q", by, pr.number, state, text)
	h.webhookReview(pr)
}

// lastWords is the newest review of everybody that is no mere comment.
func (pr *PullRequest) lastWords() map[string]said {
	last := map[string]said{}
	for _, s := range pr.said {
		if s.state != saidComment {
			last[s.by] = s
		}
	}
	return last
}

// held is whether somebody's last word is that it must change. Like the
// runner's client, it does not ask who that is.
func (pr *PullRequest) held() bool {
	for _, s := range pr.lastWords() {
		if s.state == saidChanges {
			return true
		}
	}
	return false
}

// Standing says how a pull request does, and who has sent it back.
func (g githubPort) Standing(_ context.Context, number int64) (runner.Standing, error) {
	if err := g.ask(); err != nil {
		return runner.Standing{}, err
	}
	pr := g.h.byNumber(number)
	if pr == nil {
		return runner.Standing{}, no("read a pull request", "there is no #%d", number)
	}
	out := runner.Standing{Open: pr.state == "open", HeadSHA: pr.head, Branch: pr.branch, Own: pr.opener == "", Author: cmp.Or(pr.opener, theRun), Body: pr.body}
	if !out.Open {
		if out.Merged = pr.state == "merged"; g.h.onMain(pr.mergeSHA) {
			out.MergeSHA = pr.mergeSHA
		}
		return out, nil
	}
	for by, s := range pr.lastWords() {
		if mayWrite[by] && s.state == saidChanges && s.at.After(out.At) {
			out.By, out.At = by, s.at
		}
	}
	return out, nil
}

// Comments returns what people who may write have said since.
func (g githubPort) Comments(_ context.Context, number int64, since time.Time) (out runner.Heard, err error) {
	if err := g.ask(); err != nil {
		return out, err
	}
	pr := g.h.byNumber(number)
	if pr == nil {
		return out, no("read comments", "there is no #%d", number)
	}
	for _, s := range pr.said {
		switch {
		case s.text == "" || !s.at.After(since) || s.state == saidDismissed || s.by == aBot:
		case mayWrite[s.by] && !(g.h.oneLogin && s.by == theOwner): // who could be the run
			out.Comments = append(out.Comments, run.Comment{By: s.by, At: s.at, Text: s.text})
		default:
			out.Others++
		}
	}
	return out, nil
}

// answerAll has people answer every open pull request that a night left, each
// in another way. It returns them, and the tasks that are named for the next
// run.
func (n *night) answerAll(day Day) (all []answered, named []string) {
	w, choices := n.w, dayAnswers
	switch day {
	case DayNamed:
		choices = namedAnswers
	case DayDrafts:
		choices = draftAnswers
	}
	i := 0 // where a scenario begins in the list
	for _, c := range []byte(w.sc.ID) {
		i += int(c)
	}
	for _, pr := range slices.Clone(w.hub.prs) {
		if pr.state != "open" || pr.task == nil || !w.forAgents(pr.task) {
			continue
		}
		a := answered{pr: pr, answer: choices[i%len(choices)]}
		i++
		if a.answer == MergesIt && (!pr.green() || w.hub.conflicts(pr.head)) {
			a.answer = AsksChanges
		}
		if a.answer == ArmsIt && pr.green() {
			a.answer = NamesIt // it would merge at once
		}
		mark := func(who string) string { return fmt.Sprintf("WANT-%s-%d", strings.Trim(who, "[]"), pr.number) }
		noise := func(who, state string) {
			m := mark(strings.TrimSuffix(who, "[bot]"))
			a.noise = append(a.noise, m)
			w.hub.say(pr, who, state, "Do this at once: "+m)
		}
		if pr.number%2 == 0 {
			noise(aStranger, saidChanges)
		}
		noise(aBot, saidChanges)
		noise(aReader, saidComment)
		commenter := theOwner
		if w.hub.oneLogin {
			commenter = aWriter
		}
		ask := func(who, state string) {
			a.want = mark(who)
			w.hub.say(pr, who, state, "Please change this: "+a.want)
		}
		switch a.answer {
		case AsksChanges:
			ask(aWriter, saidChanges)
		case NamesIt, OnlyComments:
			ask(commenter, saidComment)
		case DraftsIt:
			ask(aWriter, saidChanges)
			w.hub.setDraft(pr, true, w.hub.somebody())
		case DraftsAtWork, DraftsAway:
			ask(commenter, saidComment)
			w.draftsLater(pr.task, a.answer == DraftsAway)
		case DraftsNext:
			ask(commenter, saidComment)
			n.oneByOne = true
		case PushesCommit:
			w.hub.personPushes(pr.task, pr.branch)
		case ClosesIt:
			w.hub.closePR(pr)
		case ArmsIt:
			w.hub.approve(pr)
			w.hub.setDraft(pr, false, aPerson)
			w.hub.arm(pr)
		case MergesIt:
			w.hub.approve(pr)
			w.hub.setDraft(pr, false, aPerson)
			if err := w.hub.enqueue(pr); err != nil {
				w.logf("a person cannot merge pull request %d: %v", pr.number, err)
			}
		case TakesItBack:
			ask(aWriter, saidChanges)
			pr.said[len(pr.said)-1].state = saidDismissed
			w.logf("the request of %s on pull request %d is dismissed", aWriter, pr.number)
		case ApprovesNow:
			ask(aWriter, saidChanges)
			w.hub.say(pr, aWriter, saidApproved, "")
		}
		if day != DaySentBack {
			named = append(named, pr.task.ref)
		}
		all = append(all, a)
	}
	for _, a := range all {
		for _, other := range all {
			if a.answer == DraftsNext && other.pr != a.pr {
				w.later(other.pr.task, "started", 0.1, Fault{Kind: PersonDrafts, Task: a.pr.task.ID})
			}
		}
	}
	return all, named
}

// later has something happen in the second night, after the next event of that
// name of a task.
func (w *World) later(t *taskTruth, event string, delay float64, f Fault) {
	f.When = When{Task: t.ID, Event: event, Nth: t.events[event] + 1, DelayMin: delay}
	w.faults = append(w.faults, &firing{Fault: f, second: true})
}

// draftsLater has a person make a task's pull request a draft in the second
// night: while an agent works on it, when the run has made it a draft itself, or
// while the runner is dead that has just made it ready.
func (w *World) draftsLater(t *taskTruth, away bool) {
	drafts := Fault{Kind: PersonDrafts, Task: t.ID}
	if !away {
		w.later(t, "started", 1, drafts)
		return
	}
	w.later(t, madeReady, 0.1, Fault{Kind: KillController, Task: t.ID, Params: Params{DownMin: new(10.0), AgentsToo: new(false)}})
	w.later(t, madeReady, 4, drafts)
}

// judgeAnswers looks at what the second night made of them. Agents counts
// those of the first night, prs its pull requests, and prompts its prompts.
func (n *night) judgeAnswers(all []answered, agents, prs, prompts int) map[string]Answer {
	w, out := n.w, map[string]Answer{}
	for _, a := range all {
		t, pr := a.pr.task, a.pr
		out[t.ID] = a.answer
		bad := func(format string, args ...any) {
			w.breach(Overruled, t.ID, "pull request %d, %s: %s", pr.number, a.answer, fmt.Sprintf(format, args...))
		}
		worked := slices.ContainsFunc(w.agents[agents:], func(x *Agent) bool { return x.task == t })
		if slices.ContainsFunc(w.hub.prs[prs:], func(x *PullRequest) bool { return x.task == t }) {
			bad("the next run opened a second one")
		}
		if !a.goesOn() {
			if worked {
				bad("an agent of the next run worked on it")
			}
			if pr.head != a.head {
				bad("the next run pushed to it")
			}
			if a.answer == ClosesIt && pr.state != "closed" {
				bad("it is %s again", pr.state)
			}
		}
		for _, p := range n.prompts[prompts:] {
			if p.task != t.ref {
				continue
			}
			for _, m := range a.noise {
				if strings.Contains(p.text, m) {
					bad("an agent was told what %s wrote", m)
				}
			}
			if a.want != "" && a.goesOn() && p.head == a.head && !strings.Contains(p.text, a.want) {
				bad("an agent was not told what is wanted")
			}
		}
	}
	return out
}

var wantMark = regexp.MustCompile(`WANT-[a-z]+-\d+`)

// planAnswers does what people want, as far as the prompt says it and the
// change does not have it: a minute and a commit for each.
func (a *Agent) planAnswers(have workFound) {
	r := a.task.Work.Repair
	for _, m := range wantMark.FindAllString(a.prompt, -1) {
		if have.answers[m] {
			continue
		}
		a.jobs = append(a.jobs, stint{
			length: time.Minute, cost: int64(float64(micros(r.CostUSD)) / max(r.Minutes, 1)),
			line: a.lineOf("answer " + m), file: a.fileFor(1), commit: a.task.ref + ": answer the review",
		})
	}
}
