package sim

import (
	"fmt"
	"math/rand/v2"
	"slices"
)

// Gated is a night of one of the other generators in a project with a review gate:
// reviewers who approve, ask, wait, or say nothing, and trouble on every way between
// them, the server, GitHub and the runner. What it adds is drawn apart from the night.
func Gated(seed int64) *Scenario {
	g := &generator{rand.New(rand.NewPCG(uint64(seed), 0x6a7ed))}
	var s *Scenario
	switch n := g.between(1, 10); {
	case n <= 4:
		s = Held(seed)
	case n <= 6:
		s = People(seed)
	case n <= 8:
		s = Drafts(seed)
	default:
		s = Random(seed)
	}
	s.ID, s.Source = fmt.Sprintf("gated-%d", seed), "random, around a review gate, from "+s.ID
	if len(s.Faults) > 4 && g.chance(0.6) { // else the trouble of the night hides the gate's
		g.Shuffle(len(s.Faults), func(i, j int) { s.Faults[i], s.Faults[j] = s.Faults[j], s.Faults[i] })
		s.Faults = s.Faults[:4]
	}
	if g.chance(0.6) { // else a person has to look at most changes in any case
		for i := range s.Tasks {
			if g.chance(0.8) {
				s.Tasks[i].Touches, s.Tasks[i].Work.Repair.Touches = []string{fmt.Sprintf("internal/part%d/part%d.go", i+1, i+1)}, nil
			}
		}
	}
	gate := &Gate{Mode: gateEnforce, Required: g.chance(0.5), People: g.chance(0.15), Again: g.chance(0.3)}
	if g.chance(0.2) {
		gate.Mode = gateAdvisory
	}
	s.Gate = gate
	wait := func() float64 {
		return pick(g, []float64{0, 1, float64(g.between(2, 12)), float64(g.between(2, 12)), float64(g.between(15, 60)), float64(g.between(60, 240))})
	}
	treat := func(by, task string) Reviewer {
		r := Reviewer{By: by, Task: task, AfterMin: wait(), How: pick(g, []string{"", asksThread, asksBoth})}
		if r.How == "" && g.chance(0.5) {
			r.How = asksVerdict
		}
		if g.chance(0.45) {
			r.Asks = pick(g, []int{1, 1, 1, 2, 2, 5})
		}
		if g.chance(0.3) {
			r.ReadMin = new(float64(pick(g, []int{0, 3, 10})))
		}
		r.Keeps, r.Silent = g.chance(0.1), g.chance(0.1)
		if by == byAgent {
			r.Doubts = g.chance(0.1)
		} else {
			r.Always = g.chance(0.25)
		}
		return r
	}
	for _, by := range []string{byAgent, byPerson} {
		if by == byAgent && gate.People || by == byPerson && !gate.People && g.chance(0.3) {
			continue // nobody
		}
		gate.Reviewers = append(gate.Reviewers, treat(by, ""))
		for _, t := range s.Tasks {
			if g.chance(0.3) {
				gate.Reviewers = append(gate.Reviewers, treat(by, t.ID))
			}
		}
	}
	ci := int(s.CI.Minutes)
	add := func(kind string, when When, task string, p Params) {
		s.Faults = append(s.Faults, Fault{Kind: kind, When: when, Task: task, Params: p})
	}
	some := func() When {
		t := pick(g, s.Tasks)
		return When{Task: t.ID, Event: pick(g, []string{"pr_opened", madeReady, madeReady, gateApproved, gateApproved, gateAsked, "queued", "queued", "merged"}), Nth: 1, DelayMin: pick(g, []float64{0, 0.02, 0.1, 1, float64(g.between(0, ci))})}
	}
	for _, t := range s.Tasks {
		if !g.chance(0.45) {
			continue
		}
		by, says := byAgent, pick(g, append(slices.Clone(reviewActs), actAsks, actAsksThread, actApproves))
		if gate.People || g.chance(0.5) {
			by = byPerson
		}
		when := When{Task: t.ID, Nth: 1, Event: pick(g, []string{madeReady, gateApproved, gateAsked, "queued", "pushed"}), DelayMin: pick(g, []float64{0, 0.1, 1, float64(g.between(0, ci))})}
		if g.chance(0.3) {
			when.Nth = 2
		}
		p := Params{By: &by, Cause: &says}
		if g.chance(0.3) { // between two calls of the runner
			p.During = new(pick(g, []string{duringAsk, duringPush, duringOpen, duringOrder, duringOrder, duringOrder}))
		}
		add(ReviewSays, when, t.ID, p)
		if g.chance(0.3) { // and thinks better of it, or adds to it
			when.DelayMin += pick(g, []float64{0, 0.02, 0.5, 3})
			add(ReviewSays, when, t.ID, Params{By: &by, Cause: new(pick(g, []string{actWithdraws, actAsks, actAsksThread, actApproves}))})
		}
	}
	for range g.between(1, 4) {
		switch g.between(0, 6) {
		case 0:
			add(StatusLate, some(), "", Params{Minutes: new(float64(pick(g, []int{1, 5, 20, 90})))})
		case 1:
			add(StatusTwice, some(), "", Params{Calls: new(g.between(1, 3))})
		case 2:
			add(WebhooksLate, some(), "", Params{Minutes: new(pick(g, []float64{0.1, 0.5, 2, 6}))})
		case 3:
			add(WebhooksLost, some(), "", Params{Minutes: new(float64(pick(g, []int{1, 5, 30, 600})))})
		case 4, 5:
			add(ServerRestart, some(), "", Params{DownMin: new(pick(g, []float64{0.05, 1, 5, 25})), Cause: new(pick(g, serverDies))})
		case 6:
			add(KillController, some(), "", Params{DownMin: new(float64(pick(g, []int{1, 10, 60, 900}))), AgentsToo: new(g.chance(0.5))})
		}
	}
	if err := s.check(); err != nil {
		panic(fmt.Sprintf("simulator: the generator made a bad scenario: %v", err))
	}
	return s
}
