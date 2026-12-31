package sim

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestGateScenario: what a scenario can say of a review gate, and what not.
func TestGateScenario(t *testing.T) {
	read := func(change func(*Scenario)) error {
		sc, err := Load(filepath.Join(testdata, "suite-gate.json"))
		if err != nil {
			t.Fatal(err)
		}
		change(sc)
		return sc.check()
	}
	if err := read(func(*Scenario) {}); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Scenario){
		"no such gate":              func(s *Scenario) { s.Gate.Mode = "strict" },
		"faults without a gate":     func(s *Scenario) { s.Gate = nil },
		"nobody's reviewer":         func(s *Scenario) { s.Gate.Reviewers[0].By = "somebody" },
		"no such task":              func(s *Scenario) { s.Gate.Reviewers[0].Task = "T99" },
		"no such way to ask":        func(s *Scenario) { s.Gate.Reviewers[0].How = "loudly" },
		"an agent nobody has named": func(s *Scenario) { s.Gate.People = true },
		"no such act": func(s *Scenario) {
			s.Faults = append(s.Faults, Fault{Kind: ReviewSays, Task: "T1", When: When{Minute: new(1.0)}, Params: Params{By: new(byAgent), Cause: new("sighs")}})
		},
	} {
		if err := read(change); err == nil {
			t.Errorf("%s: the scenario is taken", name)
		}
	}
}

// TestGateWords: what the judge makes of the words of reviewers.
func TestGateWords(t *testing.T) {
	pr := &PullRequest{number: 1, head: "b"}
	verdict := func(by, head string, asks bool) *word { return &word{pr: pr, by: by, head: head, asks: asks} }
	thread := func(by string, closed bool) *word {
		return &word{pr: pr, by: by, asks: true, thread: 1, closed: closed}
	}
	for name, c := range map[string]struct {
		words     []*word
		yes       string
		objecting int
	}{
		"nobody":                               {},
		"an approval":                          {words: []*word{verdict(byAgent, "b", false)}, yes: byAgent},
		"an approval of an older commit":       {words: []*word{verdict(byAgent, "a", false)}},
		"a request about an older commit":      {words: []*word{verdict(byAgent, "a", true), verdict(byAgent, "b", false)}, yes: byAgent},
		"a request":                            {words: []*word{verdict(byAgent, "b", true)}, objecting: 1},
		"thinks again":                         {words: []*word{verdict(byAgent, "b", false), verdict(byAgent, "b", true)}, objecting: 1},
		"a person before an agent":             {words: []*word{verdict(byAgent, "b", false), verdict(byPerson, "b", false)}, yes: byPerson},
		"a person overrules the agent":         {words: []*word{verdict(byAgent, "b", true), verdict(byPerson, "b", false)}, yes: byPerson},
		"an agent does not overrule a person":  {words: []*word{verdict(byPerson, "b", true), verdict(byAgent, "b", false)}, yes: byAgent, objecting: 1},
		"a thread stands after a push":         {words: []*word{thread(byAgent, false), verdict(byPerson, "b", false)}, yes: byPerson, objecting: 1},
		"a thread is resolved":                 {words: []*word{thread(byAgent, true), verdict(byAgent, "b", false)}, yes: byAgent},
		"a word about another pull request":    {words: []*word{{pr: &PullRequest{}, by: byAgent, head: "b"}}},
		"a verdict and a thread both count":    {words: []*word{thread(byAgent, false), verdict(byAgent, "b", true)}, objecting: 2},
		"the last of three verdicts is theirs": {words: []*word{verdict(byAgent, "b", true), verdict(byAgent, "b", false), verdict(byAgent, "b", true)}, objecting: 1},
	} {
		g := &gateNight{words: c.words}
		yes := ""
		if w := g.approval(pr, "b"); w != nil {
			yes = w.by
		}
		if no := len(g.objections(pr, "b")); yes != c.yes || no != c.objecting {
			t.Errorf("%s: approved by %q with %d against it, want %q and %d", name, yes, no, c.yes, c.objecting)
		}
	}
}

// TestGateOnlyWhereItIs: a night without a gate has nothing of one, and says nothing
// about it.
func TestGateOnlyWhereItIs(t *testing.T) {
	var g *gateNight
	g.poke()
	g.begin()
	g.away(time.Time{})
	g.judgeLanding(nil)
	g.judgeStart(nil)
	if g.enforced() || g.delivers("push", nil) || g.holds("a") != "" || g.setUp(t.Context()) != nil {
		t.Error("a night without a gate has one")
	}
	var out strings.Builder
	totals := NewTotals("new")
	totals.Add(&Result{})
	PrintTotals(&out, totals)
	for _, word := range []string{"gate", string(Ungated), string(PaidTwice)} {
		if strings.Contains(out.String(), word) {
			t.Errorf("the totals of a night without a gate say %q", word)
		}
	}
	for seed := range int64(30) {
		for _, s := range []*Scenario{Random(seed), Held(seed), People(seed), Drafts(seed)} {
			if s.Gate != nil {
				t.Errorf("%s has a gate", s.ID)
			}
		}
		if Gated(seed).Gate == nil {
			t.Errorf("seed %d has no gate", seed)
		}
	}
}
