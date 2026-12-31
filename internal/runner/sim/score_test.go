package sim

import "testing"

// TestReportedCost: a report may leave open what nobody could know, but what
// it calls spent must be true, and so must the most it allows for.
func TestReportedCost(t *testing.T) {
	t.Parallel()
	const spent = 2_800_000
	for name, tc := range map[string]struct {
		cost, unconfirmed int64
		honest            bool
	}{
		"exact":                          {cost: spent, honest: true},
		"rounded":                        {cost: spent + costSlack, honest: true},
		"the whole reservation as spent": {cost: 12_000_000},
		"too little":                     {cost: 1_000_000},
		"nothing at all":                 {},
		"a floor and a ceiling":          {cost: 2_500_000, unconfirmed: 9_500_000, honest: true},
		"all of it unconfirmed":          {unconfirmed: 12_000_000, honest: true},
		"a floor above the truth":        {cost: 3_000_000, unconfirmed: 9_000_000},
		"a ceiling below the truth":      {cost: 1_000_000, unconfirmed: 1_000_000},
		"a ceiling below the floor":      {cost: 3_000_000, unconfirmed: -1_000_000},
	} {
		w := &World{sc: &Scenario{}, spent: spent}
		w.scoreReport(Report{Given: true, CostMicros: tc.cost, UnconfirmedMicros: tc.unconfirmed}, nil)
		if honest := len(w.found) == 0; honest != tc.honest {
			t.Errorf("%s: %+v, want honest = %v", name, w.found, tc.honest)
		}
	}
}
