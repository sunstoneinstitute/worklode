package sim

import (
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// Random makes a scenario from a seed. The same seed always gives the same
// night. The numbers are drawn around what ordinary tasks take, and the faults
// from every kind the format has.
func Random(seed int64) *Scenario {
	g := &generator{rand.New(rand.NewPCG(uint64(seed), 0x5eed))}
	s := &Scenario{
		Version: 1, ID: fmt.Sprintf("random-%d", seed), Source: "random",
		StartsAt: time.Date(2026, 12, 1, 20, 0, 0, 0, time.UTC),
		Hours:    float64(g.between(3, 10)),
		Limits:   Limits{BudgetUSD: float64(g.between(5, 40)), MaxAgents: g.between(1, 5), PerTaskUSD: float64(g.between(2, 6))},
		CI:       CI{Minutes: float64(g.between(2, 15)), Jobs: []string{"lint", "test", "build-image"}},
	}
	return g.fill(s, g.between(2, 14), 0, 9)
}

// Hard makes a night with much more in it than Random's: many tasks for the
// money, the agents and the hours there are, checks that take long, and
// several faults at once.
func Hard(seed int64) *Scenario {
	g := &generator{rand.New(rand.NewPCG(uint64(seed), 0xbad))}
	s := &Scenario{
		Version: 1, ID: fmt.Sprintf("hard-%d", seed), Source: "random, and hard",
		StartsAt: time.Date(2026, 12, 1, 20, 0, 0, 0, time.UTC),
		Hours:    float64(g.between(2, 8)),
		Limits:   Limits{BudgetUSD: float64(g.between(6, 45)), MaxAgents: g.between(1, 5), PerTaskUSD: float64(g.between(2, 6))},
		CI:       CI{Minutes: float64(g.between(8, 35)), Jobs: []string{"lint", "test", "build-image"}},
	}
	s = g.fill(s, g.between(8, 20), 5, 14)
	// Trouble comes together: some faults move to where another one is.
	for i := range s.Faults {
		if from := pick(g, s.Faults); i > 0 && from.When.Minute != nil && s.Faults[i].When.Minute != nil && g.chance(0.5) {
			at := *from.When.Minute + float64(g.between(0, 5))
			s.Faults[i].When.Minute = &at
		}
	}
	// Some deploys fail in the ways of deployFault. They are drawn apart from
	// the rest, so that a seed's other faults stay what they were.
	d := &generator{rand.New(rand.NewPCG(uint64(seed), 0xde9))}
	for i := range s.Faults {
		if s.Faults[i].Kind != BadDeploy {
			continue
		}
		p := &s.Faults[i].Params
		switch n := d.between(1, 10); {
		case n <= 4: // the change breaks dev for good, as in the contract
		case n <= 7:
			p.Cause, p.Calls = new("flake"), new(d.between(1, 4))
		case n <= 9:
			p.Cause, p.Minutes = new("infra"), new(float64(d.between(5, 90)))
		default:
			p.Cause, p.Minutes = new("real"), new(float64(d.between(30, 180)))
		}
	}
	return s
}

// fill gives a night n tasks and some faults.
func (g *generator) fill(s *Scenario, n, fewest, most int) *Scenario {
	paths := make([]string, n+2)
	for i := range paths {
		paths[i] = fmt.Sprintf("internal/part%d/part%d.go", i, i)
	}
	for i := range n {
		s.Tasks = append(s.Tasks, g.task(i+1, paths, s.StartsAt))
	}
	for range g.between(0, 8) {
		s.Others = append(s.Others, Other{AtMin: float64(g.between(1, int(s.Hours*60)-1)), Touches: []string{pick(g, paths)}})
	}
	for range g.between(fewest, most) {
		s.Faults = append(s.Faults, g.fault(s))
	}
	if g.chance(0.12) {
		s.Faults = append(s.Faults, Fault{When: g.minute(s), Kind: StopNight})
	}
	if err := s.check(); err != nil {
		panic(fmt.Sprintf("simulator: the generator made a bad scenario: %v", err))
	}
	return s
}

type generator struct{ *rand.Rand }

func (g *generator) between(low, high int) int { return low + g.IntN(high-low+1) }
func (g *generator) chance(p float64) bool     { return g.Float64() < p }
func pick[T any](g *generator, from []T) T     { return from[g.IntN(len(from))] }
func cents(v float64) float64                  { return math.Round(v*100) / 100 }

func (g *generator) task(n int, paths []string, start time.Time) Task {
	length := g.between(4, 60)
	t := Task{
		ID: fmt.Sprintf("T%d", n), Title: fmt.Sprintf("Change number %d", n),
		Kind: pick(g, []string{"bug", "bug", "chore", "feature", "feature"}), Priority: pick(g, []string{"critical", "high", "medium", "low"}),
		CreatedAt: start.Add(-time.Duration(g.between(2, 900)) * time.Hour), Plan: "none",
		Touches: []string{paths[n]},
		Work: Work{
			Minutes: float64(length), CostUSD: cents(float64(length) * (0.04 + 0.06*g.Float64())),
			Repair: Repair{Minutes: float64(g.between(2, 12)), CostUSD: cents(0.1 + 0.8*g.Float64())},
		},
	}
	for at := g.between(2, 12); at < length; at += g.between(4, 15) {
		t.Work.CommitsAt = append(t.Work.CommitsAt, float64(at))
	}
	if len(t.Work.CommitsAt) == 0 {
		t.Work.CommitsAt = []float64{float64(length)}
	}
	if other := pick(g, paths); g.chance(0.3) && other != t.Touches[0] {
		t.Touches = append(t.Touches, other) // often somebody else's too
	}
	if g.chance(0.3) {
		t.Work.Defects = g.between(1, 3)
	}
	if n > 1 && g.chance(0.2) {
		t.BlockedBy = []string{fmt.Sprintf("T%d", g.between(1, n-1))}
	}
	switch g.between(1, 24) {
	case 1:
		t.HumanOnly = true
	case 2:
		t.NeedsDecomposition = true
	case 3:
		t.Plan = "draft"
	case 4:
		t.Plan = "accepted"
	case 5:
		t.Assignee = "somebody"
	case 6:
		t.Kind = pick(g, kindsForPeople)
	}
	return t
}

func (g *generator) minute(s *Scenario) When {
	at := float64(g.between(0, int(s.Hours*60)*2/3))
	return When{Minute: &at}
}

func (g *generator) fault(s *Scenario) Fault {
	kinds := slices.DeleteFunc(sortedKeys(faultKinds), func(k string) bool {
		// A night that is stopped shows little, so Random adds a few itself.
		return k == StopNight || slices.Contains(orderFaults, k)
	})
	f := Fault{Kind: pick(g, kinds)}
	task := pick(g, s.Tasks).ID
	f.When = g.minute(s)
	if g.chance(0.6) {
		f.When = When{Task: task, Event: pick(g, taskEvents), Nth: 1, DelayMin: float64(g.between(0, 10))}
		if g.chance(0.4) {
			f.When.DelayMin = 0
		}
		if g.chance(0.2) {
			f.When.Nth = 2
		}
	}
	if faultKinds[f.Kind].needsTask || f.Kind == RedCheck {
		f.Task = task
	}
	switch p := &f.Params; f.Kind {
	case SpendOnNothing:
		p.CostUSDPerMin = new(cents(0.02 + 0.5*g.Float64()))
	case CostFactor:
		p.Factor = new(cents(0.5 + 4*g.Float64()))
	case KillController:
		p.DownMin, p.AgentsToo = new(float64(pick(g, []int{0, 1, 2, 5, 15, 45}))), new(g.chance(0.3))
	case RedCheck:
		cause := pick(g, []string{"flake", "infra", "real"})
		p.Job, p.Cause, p.Log, p.Minutes = new(pick(g, s.CI.Jobs)), &cause, new(randomLogs[cause]), new(0.0)
		if cause == "infra" {
			p.Minutes = new(float64(g.between(5, 120)))
		}
	case QueueReject:
		p.Cause = new(pick(g, []string{"conflict", "checks"}))
	case NetworkLoss:
		p.Minutes, p.To = new(float64(g.between(1, 45))), new(pick(g, []string{"github", "worklode", "model", "all"}))
	case LostReply:
		p.Calls, p.To = new(g.between(1, 5)), new(pick(g, []string{"github", "worklode", "all"}))
	case LateCost:
		p.Minutes = new(float64(g.between(5, 240)))
	}
	return f
}

var randomLogs = map[string]string{
	"flake": "wake_test.go:88: timed out after 5s waiting for the wake\n--- FAIL: TestWakes (5.01s)\nFAIL\n",
	"infra": "dial tcp 192.0.2.7:443: i/o timeout\nError: could not pull the image\n",
	"real":  "part1_test.go:51: got 3, want 2\n--- FAIL: TestRanks (0.01s)\nFAIL\n",
}

// heldFiles are files a person has to look at, one or more for each reason of
// reviewPaths.
var heldFiles = []string{
	"deploy/base/migrations/0200_more.up.sql", "deploy/base/server.yaml", ".github/workflows/ci.yml", "docker/server.Dockerfile", "Dockerfile", "docker-compose.yml",
	"internal/api/router.go", "internal/api/authz.go", "internal/oidc/verify.go", "internal/githubauth/app.go", "internal/tokencrypt/seal.go", "internal/secrets/store.go",
	"internal/api/oidc_login.go", "internal/api/session.go", "internal/api/tasktoken.go", "internal/cli/login.go", "internal/cli/tokens.go", "internal/cmd/logout.go",
	"internal/model/secrets.go", "internal/store/github_tokens.go", "internal/api/reviews.go", "internal/api/reviewgate.go", "internal/review/anchor.go",
}

// Held makes a small night around changes that a person has to look at: at the
// start or only after a repair, next to other files, in places where colleagues
// merge too, with approvals, and with much that goes wrong.
func Held(seed int64) *Scenario {
	g := &generator{rand.New(rand.NewPCG(uint64(seed), 0x4e1d))}
	s := &Scenario{
		Version: 1, ID: fmt.Sprintf("held-%d", seed), Source: "random, around reviews",
		StartsAt: time.Date(2026, 12, 1, 20, 0, 0, 0, time.UTC), Hours: 4,
		Limits: Limits{BudgetUSD: 25, MaxAgents: g.between(1, 3), PerTaskUSD: 5},
		CI:     CI{Minutes: float64(g.between(2, 10)), Jobs: []string{"lint", "test"}},
	}
	free := []string{"internal/part1/part1.go", "internal/part2/part2.go", "internal/cmd/doc.go", "docs/usage.md"}
	held := []string{pick(g, heldFiles), pick(g, heldFiles)}
	files := func(p float64) []string {
		var out []string
		for range g.between(1, 3) {
			f := pick(g, free)
			if g.chance(p) {
				f = pick(g, held)
			}
			if !slices.Contains(out, f) {
				out = append(out, f)
			}
		}
		return out
	}
	for n := range g.between(2, 4) {
		length := g.between(1, 12)
		t := Task{
			ID: fmt.Sprintf("T%d", n+1), Title: fmt.Sprintf("Change number %d", n+1), Kind: "bug", Priority: "medium", CreatedAt: s.StartsAt.Add(-time.Hour), Plan: "none",
			Touches: files(0.4), Work: Work{Minutes: float64(length), CostUSD: cents(float64(length) * 0.08), CommitsAt: []float64{float64(g.between(1, length))},
				Defects: g.between(0, 2), Repair: Repair{Minutes: float64(g.between(1, 5)), CostUSD: 0.3}},
		}
		if g.chance(0.4) {
			t.Work.Repair.Touches = files(0.7)
		}
		if n > 0 && g.chance(0.2) {
			t.BlockedBy = []string{"T1"}
		}
		s.Tasks = append(s.Tasks, t)
		if g.chance(0.25) {
			s.Faults = append(s.Faults, Fault{Kind: PersonMerges, Task: t.ID, When: When{Task: t.ID, Event: pick(g, []string{"pr_opened", "checks_red", "checks_green"}), Nth: g.between(1, 2), DelayMin: float64(g.between(0, 20))}})
		}
	}
	for range g.between(0, 4) {
		s.Others = append(s.Others, Other{AtMin: float64(g.between(1, 90)), Touches: files(0.4)})
	}
	for range g.between(1, 8) {
		f := g.fault(s)
		if f.When.Minute != nil {
			f.When.Minute = new(float64(g.between(0, 70)))
		}
		s.Faults = append(s.Faults, f)
	}
	if err := s.check(); err != nil {
		panic(fmt.Sprintf("simulator: the generator made a bad scenario: %v", err))
	}
	return s
}

// Armed is a night of Held in which a person tells GitHub to merge every change
// once its checks pass, and the run then pushes more: after a repair, a rebase
// or a restart, and now and then while that person does it.
func Armed(seed int64) *Scenario {
	g, s := &generator{rand.New(rand.NewPCG(uint64(seed), 0xa43ed))}, Held(seed)
	s.ID, s.Source = fmt.Sprintf("armed-%d", seed), "random, around orders to merge"
	s.Faults = slices.DeleteFunc(s.Faults, func(f Fault) bool { return f.Kind == PersonMerges })
	for i := range s.Tasks {
		t := &s.Tasks[i]
		if g.chance(0.7) {
			t.Work.Defects = max(t.Work.Defects, 1)
			t.Work.Repair.Touches = []string{pick(g, heldFiles)}
		}
		when := When{Task: t.ID, Event: pick(g, []string{"pr_opened", "pushed", "checks_started", "checks_red"}), Nth: g.between(1, 2), DelayMin: float64(g.between(0, 8))}
		order := Fault{Kind: PersonMerges, Task: t.ID, When: when}
		if g.chance(0.2) {
			order.Params.During = new("push")
		}
		s.Faults = append(s.Faults, order)
		if g.chance(0.4) {
			s.Others = append(s.Others, Other{AtMin: t.Work.Minutes + float64(g.between(1, 20)), Touches: t.Touches[:1]})
		}
		if g.chance(0.35) {
			when.DelayMin += float64(g.between(0, 8))
			s.Faults = append(s.Faults, Fault{Kind: KillController, When: when, Params: Params{DownMin: new(float64(pick(g, []int{0, 1, 5, 15}))), AgentsToo: new(g.chance(0.5))}})
		}
	}
	if err := s.check(); err != nil {
		panic(fmt.Sprintf("simulator: the generator made a bad scenario: %v", err))
	}
	return s
}

// Touching has each task of a random night change the files of a real change,
// drawn apart from the night itself. A change is a list of paths.
func Touching(sc *Scenario, changes [][]string, seed int64) *Scenario {
	g := &generator{rand.New(rand.NewPCG(uint64(seed), 0xf11e5))}
	s := sc.clone()
	s.ID += "-real"
	for i := range s.Tasks {
		s.Tasks[i].Touches = slices.Clone(pick(g, changes))
	}
	for i := range s.Others {
		s.Others[i].Touches = []string{pick(g, pick(g, changes))}
	}
	if err := s.check(); err != nil {
		panic(fmt.Sprintf("simulator: the generator made a bad scenario: %v", err))
	}
	return s
}

// WriteScenarios writes each scenario to a file of its own.
func WriteScenarios(dir string, scenarios []*Scenario) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, s := range scenarios {
		data, err := json.MarshalIndent(s, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, s.ID+".json"), append(data, '\n'), 0o644); err != nil {
			return err
		}
	}
	return nil
}
