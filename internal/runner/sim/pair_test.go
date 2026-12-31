package sim

import (
	"testing"
	"time"
)

// TestSecondNight leaves one task half done for lack of money, and the next
// night finishes it: with the first one's machine, and with a new one that has
// only what is on GitHub.
func TestSecondNight(t *testing.T) {
	needsPostgres(t)
	for name, newMachine := range map[string]bool{"same machine": false, "new machine": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sc := &Scenario{Version: 1, ID: "pair", StartsAt: time.Date(2026, 12, 1, 20, 0, 0, 0, time.UTC), Hours: 3,
				Limits: Limits{BudgetUSD: 2, MaxAgents: 1, PerTaskUSD: 4}, CI: CI{Minutes: 5, Jobs: []string{"test"}},
				Tasks: []Task{{ID: "T1", Title: "One", Kind: "bug", Priority: "high", Plan: "none", Touches: []string{"internal/a/a.go"},
					CreatedAt: time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC),
					Work:      Work{Minutes: 30, CostUSD: 3, CommitsAt: []float64{10, 29}}}}}
			p := PlayPair(sc, Options{Trace: true}, DayOwner, newMachine)
			ok := p.Broken == nil && p.First.Landed == 0 && p.Landed == 1 && len(p.Findings) == 0 && len(p.Fates) == 1 &&
				p.Fates[0].Left == leftSaved && p.Fates[0].Became == fateLanded &&
				p.Fates[0].First+p.Fates[0].Second < p.Fates[0].Whole*11/10
			if !ok {
				for _, line := range p.Trace {
					t.Log(line)
				}
				t.Errorf("%v: %+v", p.Broken, p)
			}
		})
	}
}
