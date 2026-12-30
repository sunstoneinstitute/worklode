package cli_test

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

func TestMergedTasksRender(t *testing.T) {
	at := time.Date(2026, 5, 10, 23, 30, 0, 0, time.UTC)
	setup := func(m, effort string) model.MergedTaskSetup {
		return model.MergedTaskSetup{Setup: model.Setup{Agent: "claude-code", Model: m, Effort: effort}}
	}
	unpriced := setup("model-new", "low")
	unpriced.UnpricedTokens = 7
	m := model.MergedTasks{
		Currency: "USD", Split: "2026-05-10",
		Periods: []model.MergedTaskPeriod{
			{Label: "all", Totals: []model.MergedTaskTotals{
				{Tasks: 4, Covered: 1, Cost: "2.500000", CostPerTask: "2.500000", CostMedian: "2.500000",
					FirstChecksPassed: 1, FirstChecksKnown: 2, Reopened: 1, WithFixes: 1},
				{Kind: "bug", Tasks: 4},
			}},
			{Label: "before", Totals: []model.MergedTaskTotals{{}}},
			{Label: "after", Totals: []model.MergedTaskTotals{{Tasks: 4}}},
		},
		Tasks: []model.MergedTask{
			{Task: "WL-4", Title: "Fix it", Kind: "bug", MergedAt: at, Telemetry: "complete", CostAmount: "2.500000",
				PRs:      []model.MergedTaskPR{{Number: 12}, {Number: 14}},
				Setups:   []model.MergedTaskSetup{setup("model-a", "high"), setup("model-b", "")},
				Intended: &model.Setup{Agent: "claude-code", Model: "model-a", Effort: "low"}, IntendedChosen: true,
				FirstChecks: "failed", Reopened: true, Fixes: []string{"WL-9"}},
			{Task: "WL-3", Title: "B", Kind: "bug", MergedAt: at, Telemetry: "partial", CostAmount: "1.000000", FirstChecks: "passed",
				Setups: []model.MergedTaskSetup{unpriced}, Intended: &model.Setup{Agent: "claude-code", Model: "model-a"}},
			{Task: "WL-2", Title: "C", Kind: "bug", MergedAt: at, Telemetry: "partial", FirstChecks: "unknown"},
			{Task: "WL-1", Title: "D", Kind: "bug", MergedAt: at, Telemetry: "none", FirstChecks: "unknown"},
		},
	}
	var buf bytes.Buffer
	cli.MergedTasksRender(&buf, m, "last 30 days")
	want := `merged tasks, last 30 days; amounts in USD, over the tasks whose whole cost is known

MERGED             KIND  TASKS  COST KNOWN  COST/TASK  MEDIAN  CHECKS PASSED FIRST TIME  REOPENED  NEEDED A FIX
any time           all   4      1 of 4      2.50       2.50    50% (1 of 2)              1         1
any time           bug   4      0 of 4      -          -       -                         0         0
before 2026-05-10  all   0      0 of 0      -          -       -                         0         0
from 2026-05-10    all   4      0 of 4      -          -       -                         0         0
no price on file for model-new: 1 of these tasks used it, so their cost is not fully known

TASK  TITLE   KIND  MERGED      PR       COST          DONE BY CLAIMED FOR FIRST CHECKS  AFTERWARDS
WL-4  Fix it  bug   2026-05-10  #12 #14  2.50          claude-code/model-a/high, claude-code/model-b claude-code/model-a/low (chosen) failed        reopened, fixed by WL-9
WL-3  B       bug   2026-05-10  -        over 1.00  claude-code/model-new/low claude-code/model-a passed        -
WL-2  C       bug   2026-05-10  -        no price      - - unknown       -
WL-1  D       bug   2026-05-10  -        no telemetry  - - unknown       -
`
	squeeze := func(s string) string {
		var out []string
		for _, l := range strings.Split(strings.TrimSpace(s), "\n") {
			out = append(out, strings.Join(strings.Fields(l), " "))
		}
		return strings.Join(out, "\n")
	}
	if got := buf.String(); squeeze(got) != squeeze(want) {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}

	buf.Reset()
	cli.MergedTasksRender(&buf, model.MergedTasks{Currency: "USD"}, "all time")
	if !strings.Contains(buf.String(), "no merged tasks") {
		t.Errorf("empty window = %q", buf.String())
	}
}
