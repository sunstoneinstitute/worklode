// mergedtasks.go is the client and the tables for what merged tasks cost and
// how well they held up.
package cli

import (
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// MergedTasks calls GET /api/v1/projects/{id}/merged-tasks.
func (c *Client) MergedTasks(ctx context.Context, id string, p model.MergedTasksParams) (model.MergedTasks, []byte, error) {
	return doJSON[model.MergedTasks](ctx, c, http.MethodGet,
		withParams("/api/v1/projects/"+url.PathEscape(id)+"/merged-tasks", p), nil, "merged tasks")
}

// MergedTasksRender prints the totals per kind, then the tasks. window is the
// human label for the requested period ("last 30 days", "all time").
func MergedTasksRender(w io.Writer, m model.MergedTasks, window string) {
	fmt.Fprintf(w, "merged tasks, %s; amounts in %s, over the tasks whose whole cost is known\n\n", window, m.Currency)
	if len(m.Tasks) == 0 {
		fmt.Fprintln(w, "no merged tasks")
		return
	}
	split := len(m.Periods) > 1
	cols := []column{{header: "KIND"}, {header: "TASKS"}, {header: "COST KNOWN"}, {header: "COST/TASK"}, {header: "MEDIAN"},
		{header: "CHECKS PASSED FIRST TIME"}, {header: "REOPENED"}, {header: "NEEDED A FIX"}}
	if split {
		cols = append([]column{{header: "MERGED"}}, cols...)
	}
	t := newTable(cols...)
	for _, p := range m.Periods {
		for _, r := range p.Totals {
			cells := []string{mergedKind(r.Kind), strconv.Itoa(r.Tasks), fmt.Sprintf("%d of %d", r.Covered, r.Tasks),
				moneyOrDash(r.CostPerTask), moneyOrDash(r.CostMedian), firstCheckShare(r),
				strconv.Itoa(r.Reopened), strconv.Itoa(r.WithFixes)}
			if split {
				cells = append([]string{periodLabel(p.Label, m.Split)}, cells...)
			}
			t.add(cells...)
		}
	}
	t.flush(w)
	unpricedModels(w, m.Tasks)

	fmt.Fprintln(w)
	t = newTable(column{header: "TASK"}, titleColumn("TITLE"), column{header: "KIND"}, column{header: "MERGED"}, column{header: "PR"},
		column{header: "COST"}, titleColumn("DONE BY"), titleColumn("CLAIMED FOR"), column{header: "FIRST CHECKS"}, column{header: "AFTERWARDS"})
	for _, x := range m.Tasks {
		t.add(x.Task, x.Title, x.Kind, x.MergedAt.UTC().Format(time.DateOnly), prNumbers(x.PRs),
			mergedCost(x), doneBy(x.Setups), claimedFor(x), x.FirstChecks, aftermath(x))
	}
	t.flush(w)
}

// unpricedModels names the models with no price on file, since a price is what
// brings their tasks into the averages.
func unpricedModels(w io.Writer, tasks []model.MergedTask) {
	count := map[string]int{}
	for _, t := range tasks {
		seen := map[string]bool{}
		for _, s := range t.Setups {
			if s.UnpricedTokens > 0 && !seen[s.Model] {
				seen[s.Model] = true
				count[s.Model]++
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(count)) {
		fmt.Fprintf(w, "no price on file for %s: %d of these tasks used it, so their cost is not fully known\n", name, count[name])
	}
}

func mergedKind(kind string) string {
	if kind == "" {
		return "all"
	}
	return kind
}

func periodLabel(label, split string) string {
	switch label {
	case model.PeriodBefore:
		return "before " + split
	case model.PeriodAfter:
		return "from " + split
	}
	return "any time"
}

func moneyOrDash(amount string) string {
	if amount == "" {
		return "-"
	}
	return Money(amount)
}

// firstCheckShare counts only the tasks whose first checks are on record, and
// says how many those are.
func firstCheckShare(r model.MergedTaskTotals) string {
	if r.FirstChecksKnown == 0 {
		return "-"
	}
	return fmt.Sprintf("%s (%d of %d)", sharePercent(float64(r.FirstChecksPassed)/float64(r.FirstChecksKnown)),
		r.FirstChecksPassed, r.FirstChecksKnown)
}

// mergedCost never prints 0 for a task nobody reported usage for.
func mergedCost(t model.MergedTask) string {
	switch {
	case t.Telemetry == model.TelemetryNone:
		return "no telemetry"
	case t.CostAmount == "":
		return "no price"
	case t.Telemetry == model.TelemetryPartial:
		return "over " + Money(t.CostAmount)
	}
	return Money(t.CostAmount)
}

func prNumbers(prs []model.MergedTaskPR) string {
	nums := make([]string, len(prs))
	for i, pr := range prs {
		nums[i] = "#" + strconv.Itoa(pr.Number)
	}
	return dash(strings.Join(nums, " "))
}

func doneBy(setups []model.MergedTaskSetup) string {
	names := make([]string, len(setups))
	for i, s := range setups {
		names[i] = s.String()
	}
	return dash(strings.Join(names, ", "))
}

// claimedFor is the setup the task was meant to use, marked when a claimer
// chose it.
func claimedFor(t model.MergedTask) string {
	if t.Intended == nil {
		return "-"
	}
	if t.IntendedChosen {
		return t.Intended.String() + " (chosen)"
	}
	return t.Intended.String()
}

func aftermath(t model.MergedTask) string {
	var out []string
	if t.Reopened {
		out = append(out, "reopened")
	}
	if len(t.Fixes) > 0 {
		out = append(out, "fixed by "+strings.Join(t.Fixes, " "))
	}
	return dash(strings.Join(out, ", "))
}
