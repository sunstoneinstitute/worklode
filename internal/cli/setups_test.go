package cli_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

func ptr[T any](v T) *T { return &v }

func TestSetupsRender(t *testing.T) {
	base := model.Setup{Agent: "claude-code", Model: "model-base", Effort: "high"}
	cheap := model.Setup{Agent: "claude-code", Model: "model-cheap"}
	var buf bytes.Buffer
	cli.SetupsRender(&buf, model.SetupRecommendations{Project: "demo", Kinds: []model.SetupRecommendation{
		{Kind: "bug", Status: model.SetupCheaper, Setup: &cheap, Baseline: base, Reason: "because it does",
			Note: "something else passes more", RiskPoints: 2.5, Evidence: []model.SetupEvidence{
				{Setup: cheap, Verdict: model.EvidencePasses, Tasks: 40, NeitherPassed: 3, PassRate: 0.9, BaselinePassRate: 0.925,
					LowerBound: -0.021, CostPerPass: "1.004000", BaselineCostPerPass: "4.000000", Currency: "USD", Saving: ptr(0.75)},
				{Setup: base, Verdict: model.EvidenceNotComparable},
			}},
		{Kind: "chore", Status: model.SetupNone, Baseline: base, Reason: "no trials of chore tasks yet",
			RiskPoints: 10, RiskDefault: true},
	}})
	want := []string{
		"baseline: claude-code/model-base/high",
		"",
		"KIND   USE                      LIMIT                 WHY",
		"bug    claude-code/model-cheap  -2.5 points (set)     because it does; something else passes more",
		"chore  -                        -10 points (default)  no trials of chore tasks yet",
		"",
		"KIND  COMPARED                     SHARED TASKS           PASSED  BASELINE  AT WORST     COST/PASS  BASELINE  VERDICT",
		"bug   claude-code/model-cheap      40 (neither passed 3)  90%     92%       -2.1 points  1.00 USD   4.00 USD  passes",
		"bug   claude-code/model-base/high  0                      -       -         -            -          -         not comparable",
	}
	if got := strings.TrimRight(buf.String(), "\n"); got != strings.Join(want, "\n") {
		t.Errorf("got:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
}

func TestBriefSetupRender(t *testing.T) {
	base := model.Setup{Agent: "claude-code", Model: "model-base", Effort: "high"}
	cheap := model.Setup{Agent: "claude-code", Model: "model-cheap", Effort: "low"}
	for name, c := range map[string]struct {
		brief model.Brief
		want  string
	}{
		"an older server": {model.Brief{}, ""},
		"cheaper": {model.Brief{Setup: &model.SetupRecommendation{Status: model.SetupCheaper, Setup: &cheap, Reason: "it passes", RiskPoints: 10, RiskDefault: true},
			Lease: &model.Lease{Setup: &cheap}},
			"setup: use claude-code/model-cheap/low: it passes; limit -10 points (default)\n"},
		"baseline, with a better one": {model.Brief{Setup: &model.SetupRecommendation{Status: model.SetupBaseline, Setup: &base, Reason: "nothing is proven", Note: "X passes more", RiskPoints: 5}},
			"setup: use claude-code/model-base/high, the baseline: nothing is proven; limit -5 points (set)\n  note: X passes more\n"},
		"no trials, claimed for one": {model.Brief{Setup: &model.SetupRecommendation{Status: model.SetupNone, Reason: "no trials of bug tasks yet"}, Lease: &model.Lease{Setup: &cheap, SetupChosen: true}},
			"setup: no recommendation, no trials of bug tasks yet\n  this lease was claimed for claude-code/model-cheap/low\n"},
	} {
		var buf bytes.Buffer
		cli.BriefSetupRender(&buf, c.brief)
		if buf.String() != c.want {
			t.Errorf("%s: got %q\nwant %q", name, buf.String(), c.want)
		}
	}
}

func TestClaimSetupLine(t *testing.T) {
	setup := &model.Setup{Agent: "claude-code", Model: "m", Effort: "low"}
	var buf bytes.Buffer
	cli.ClaimSetupLine(&buf, nil, false)
	cli.ClaimSetupLine(&buf, setup, true)
	cli.ClaimSetupLine(&buf, setup, false)
	if want := "setup: claude-code/m/low, as you stated\nsetup: use claude-code/m/low (why: lode project setups)\n"; buf.String() != want {
		t.Errorf("got %q, want %q", buf.String(), want)
	}
}
