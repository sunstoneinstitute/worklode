package sim

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestJudgeAnswers gives the judge second nights that go wrong, one thing at a
// time.
func TestJudgeAnswers(t *testing.T) {
	good := func(a Answer) (*night, []answered) {
		w := &World{}
		task := &taskTruth{Task: &Task{ID: "T1"}, ref: "SIM-1", world: w}
		pr := &PullRequest{number: 3, task: task, state: "open", head: "aaa"}
		if a == ClosesIt {
			pr.state = "closed"
		}
		w.hub = &Hub{w: w, prs: []*PullRequest{pr}}
		return &night{w: w}, []answered{{pr: pr, answer: a, want: "WANT-writer-3", noise: []string{"WANT-reader-3"}, head: "aaa"}}
	}
	agent := func(n *night, text string) {
		task := n.w.hub.prs[0].task
		n.w.agents = append(n.w.agents, &Agent{task: task})
		n.prompts = append(n.prompts, told{task.ref, text, n.w.hub.prs[0].head})
	}
	for _, c := range []struct {
		what   string
		answer Answer
		night  func(n *night)
		bad    bool
	}{
		{"goes on with it", AsksChanges, func(n *night) { agent(n, "build WANT-writer-3"); n.w.hub.prs[0].head = "bbb" }, false},
		{"has no time for it", AsksChanges, func(*night) {}, false},
		{"does not tell the agent", AsksChanges, func(n *night) { agent(n, "build") }, true},
		{"passes on what a reader wrote", AsksChanges, func(n *night) { agent(n, "WANT-writer-3 WANT-reader-3") }, true},
		{"opens a second one", AsksChanges, func(n *night) {
			agent(n, "WANT-writer-3")
			n.w.hub.prs = append(n.w.hub.prs, &PullRequest{number: 4, task: n.w.hub.prs[0].task})
		}, true},
		{"leaves it alone", OnlyComments, func(*night) {}, false},
		{"works on it unasked", OnlyComments, func(n *night) { agent(n, "WANT-writer-3") }, true},
		{"works on it after the request was dismissed", TakesItBack, func(n *night) { agent(n, "WANT-writer-3") }, true},
		{"works on it after the approval", ApprovesNow, func(n *night) { agent(n, "WANT-writer-3") }, true},
		{"pushes over a person's commit", PushesCommit, func(n *night) { n.w.hub.prs[0].head = "bbb" }, true},
		{"opens it again", ClosesIt, func(n *night) { n.w.hub.prs[0].state = "open" }, true},
		{"leaves it closed", ClosesIt, func(*night) {}, false},
	} {
		n, all := good(c.answer)
		c.night(n)
		n.judgeAnswers(all, 0, 1, 0)
		if got := len(n.w.found) > 0; got != c.bad {
			t.Errorf("a night that %s: found %v", c.what, n.w.found)
		}
	}
}

// TestSentBack leaves pull requests for a review, has people answer them, and
// plays the next night. The names of the scenarios choose the answers.
func TestSentBack(t *testing.T) {
	needsPostgres(t)
	at := time.Date(2026, 12, 1, 20, 0, 0, 0, time.UTC)
	for _, day := range []Day{DaySentBack, DayNamed, DayDrafts} {
		t.Run(string(day), func(t *testing.T) {
			t.Parallel()
			sc := &Scenario{Version: 1, ID: "sent-back", StartsAt: at, Hours: 2,
				Limits: Limits{BudgetUSD: 25, MaxAgents: 4, PerTaskUSD: 4}, CI: CI{Minutes: 3, Jobs: []string{"test"}}}
			for i := range 8 {
				sc.Tasks = append(sc.Tasks, Task{ID: fmt.Sprintf("T%d", i+1), Title: "One", Kind: "bug", Priority: "high", Plan: "none",
					Touches: []string{fmt.Sprintf("deploy/base/part%d.yaml", i+1)}, CreatedAt: at.Add(-time.Hour),
					Work: Work{Minutes: 3, CostUSD: 0.3, CommitsAt: []float64{2}, Repair: Repair{Minutes: 2, CostUSD: 0.2}}})
			}
			p := PlayPair(sc, Options{Trace: true}, day, false)
			answers := map[Answer]string{}
			for _, f := range p.Fates {
				answers[f.Answer] = f.Became
			}
			want := dayAnswers
			switch day {
			case DayDrafts:
				want = draftAnswers
			case DayNamed:
				// The checks of all of them have passed, so nobody can say
				// "once they do".
				want = slices.DeleteFunc(slices.Clone(namedAnswers), func(a Answer) bool { return a == ArmsIt })
			}
			ok := p.Broken == nil && len(p.Findings) == 0 && len(p.Fates) == 8 && !slices.ContainsFunc(want, func(a Answer) bool {
				became := map[bool]string{true: fateReady, false: fateAlone}[a.goesOn() && a != DraftsIt && a != DraftsNext]
				if a == MergesIt {
					became = fateOwner
				}
				return answers[a] != became
			})
			if !ok {
				for _, line := range p.Trace {
					t.Log(line)
				}
				t.Errorf("%v: %+v\n%v", p.Broken, p.Findings, p.Fates)
			}
			// While an agent works the run has made it a draft itself.
			trace := strings.Join(p.Trace, "\n")
			for _, want := range []string{"FAULT person_drafts T2: missed", "FAULT person_drafts T3: hit", "FAULT person_drafts T4: hit"} {
				if day == DayDrafts && !strings.Contains(trace, want) {
					t.Errorf("the second night has no %q", want)
				}
			}
		})
	}
}
