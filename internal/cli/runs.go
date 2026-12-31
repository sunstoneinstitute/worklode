// runs.go is the client and the rendering of an unattended run (WL-SPEC-86).
package cli

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// The calls of a run's runner. Together they are runner.Server, so they
// return no raw body.

func runPath(id int64, rest string) string {
	return "/api/v1/runs/" + strconv.FormatInt(id, 10) + rest
}

// runCall is doJSON for a caller that has no use for the raw body.
func runCall[T any](ctx context.Context, c *Client, method, path string, in any, what string) (T, error) {
	v, _, err := doJSON[T](ctx, c, method, path, in, what)
	return v, err
}

// Run calls GET /api/v1/runs/{id}.
func (c *Client) Run(ctx context.Context, id int64) (model.Run, error) {
	run, _, err := c.GetRun(ctx, id)
	return run, err
}

// RunnerBeat calls POST /api/v1/runs/{id}/runner.
func (c *Client) RunnerBeat(ctx context.Context, runID int64, in model.RunnerInput) (model.Run, error) {
	return runCall[model.Run](ctx, c, http.MethodPost, runPath(runID, "/runner"), in, "run")
}

// NextAttempt calls POST /api/v1/runs/{id}/attempts.
func (c *Client) NextAttempt(ctx context.Context, runID int64, in model.NextAttemptInput) (model.NextAttemptResponse, error) {
	return runCall[model.NextAttemptResponse](ctx, c, http.MethodPost, runPath(runID, "/attempts"), in, "attempt")
}

// StartAgent calls POST /api/v1/runs/{id}/attempts/{attempt}/agents.
func (c *Client) StartAgent(ctx context.Context, runID, attemptID int64, in model.StartAgentInput) (model.StartAgentResponse, error) {
	return runCall[model.StartAgentResponse](ctx, c, http.MethodPost,
		runPath(runID, fmt.Sprintf("/attempts/%d/agents", attemptID)), in, "agent")
}

// ReportAgent calls PATCH /api/v1/runs/{id}/agents/{agent}.
func (c *Client) ReportAgent(ctx context.Context, runID, agentID int64, in model.ReportAgentInput) (model.RunAgent, error) {
	return runCall[model.RunAgent](ctx, c, http.MethodPatch, runPath(runID, fmt.Sprintf("/agents/%d", agentID)), in, "agent")
}

// UpdateAttempt calls PATCH /api/v1/runs/{id}/attempts/{attempt}.
func (c *Client) UpdateAttempt(ctx context.Context, runID, attemptID int64, in model.UpdateAttemptInput) (model.RunAttempt, error) {
	return runCall[model.RunAttempt](ctx, c, http.MethodPatch, runPath(runID, fmt.Sprintf("/attempts/%d", attemptID)), in, "attempt")
}

// EndRun calls POST /api/v1/runs/{id}/stop. Without an epoch it is a person's
// stop.
func (c *Client) EndRun(ctx context.Context, runID int64, in model.EndRunInput) (model.Run, error) {
	run, _, err := c.StopRun(ctx, runID, in)
	return run, err
}

// The calls of a person's commands.

// GetRun calls GET /api/v1/runs/{id}.
func (c *Client) GetRun(ctx context.Context, id int64) (model.Run, []byte, error) {
	return doJSON[model.Run](ctx, c, http.MethodGet, runPath(id, ""), nil, "run")
}

// StartRun calls POST /api/v1/runs.
func (c *Client) StartRun(ctx context.Context, in model.StartRunInput) (model.Run, []byte, error) {
	return doJSON[model.Run](ctx, c, http.MethodPost, "/api/v1/runs", in, "run")
}

// StopRun is EndRun with the raw body.
func (c *Client) StopRun(ctx context.Context, id int64, in model.EndRunInput) (model.Run, []byte, error) {
	return doJSON[model.Run](ctx, c, http.MethodPost, runPath(id, "/stop"), in, "run")
}

// ListRuns calls GET /api/v1/runs.
func (c *Client) ListRuns(ctx context.Context, p model.RunListParams) (model.RunListResponse, []byte, error) {
	return doJSON[model.RunListResponse](ctx, c, http.MethodGet, withParams("/api/v1/runs", p), nil, "run list")
}

// PreviewRun calls GET /api/v1/runs/preview.
func (c *Client) PreviewRun(ctx context.Context, p model.RunPreviewParams) (model.RunPreview, []byte, error) {
	return doJSON[model.RunPreview](ctx, c, http.MethodGet, withParams("/api/v1/runs/preview", p), nil, "run preview")
}

// RunReport calls GET /api/v1/runs/{id}/report.
func (c *Client) RunReport(ctx context.Context, id int64) (model.RunReport, []byte, error) {
	return doJSON[model.RunReport](ctx, c, http.MethodGet, runPath(id, "/report"), nil, "run report")
}

// USD renders micro-units of USD, the unit every amount of a run is in.
func USD(micros int64) string {
	return "$" + Money(fmt.Sprintf("%d.%06d", micros/1_000_000, micros%1_000_000))
}

// runWaits names the changes a run never merges itself (WL-REQ-1325).
// The part from "dependencies" on is the runner's own caution (internal/run/review.go).
const runWaits = "releases to production, migrations and any code that reads or writes stored data, sign-in, tokens, " +
	"secrets and permissions, deploy, CI and release settings, a removed or renamed command, route or " +
	"API field, dependencies, a removed or weakened test, what agents are told, code that starts programs, " +
	"files that cannot be read as text, and whatever the agent itself doubts"

// previewLines is how many tasks a preview names before it counts the rest.
const previewLines = 10

// RunPlanRender prints what a person agrees to when they start a run
// (WL-REQ-1346): the limits, what stops it, what it may merge, who answers for
// it, and the tasks it would take now.
func RunPlanRender(w io.Writer, l model.RunLimits, p model.RunPreview, person string) {
	fmt.Fprintf(w, "This run works on its own until %s.\n\n", LocalTime(l.ExpiresAt))
	merges := "no: every change waits for you as an open pull request"
	if l.MayMerge {
		merges = "yes, a change that passes its checks and needs no review; whatever the repository deploys on a merge is deployed then"
	}
	tasks := "any ready task that needs no person"
	if len(l.Tasks) > 0 {
		tasks = "only " + strings.Join(l.Tasks, ", ")
	}
	for _, f := range [][2]string{
		{"projects", strings.Join(l.Projects, ", ")},
		{"kinds", strings.Join(l.Kinds, ", ")},
		{"tasks", tasks},
		{"agents", fmt.Sprintf("%d at a time", l.MaxAgents)},
		{"budget", fmt.Sprintf("%s in all, at most %s for one task", USD(l.BudgetMicros), USD(l.TaskMicros))},
		{"retries", fmt.Sprintf("per task, %s after a crash and %s of failed checks; then the task waits for you",
			count(l.MaxRestarts, "restart"), count(l.MaxRepairs, "repair"))},
		{"stops", "when you say so (lode run stop), or when the time is up, the money is gone, or nothing is left to do"},
		{"merges", merges},
		{"waits for you", runWaits},
		{"accountable", person + ", who starts it"},
	} {
		fmt.Fprintf(w, "  %-15s%s\n", f[0]+":", wrapAt(w, f[1], 17))
	}

	if len(p.Eligible) == 0 {
		fmt.Fprint(w, "\nThere is no task it could take now.\n")
	} else {
		fmt.Fprintf(w, "\nIt can take %s now, in this order:\n", count(len(p.Eligible), "task"))
		shown := p.Eligible[:min(len(p.Eligible), previewLines)]
		TaskTable(w, shown)
		if more := len(p.Eligible) - len(shown); more > 0 {
			fmt.Fprintf(w, "and %d more\n", more)
		}
	}
	if len(p.Left) == 0 {
		return
	}
	fmt.Fprintf(w, "\nIt leaves out %s that cannot be done without you, or not yet:\n", count(len(p.Left), "task"))
	byReason := map[string][]string{}
	for _, o := range p.Left {
		byReason[o.Reason] = append(byReason[o.Reason], o.Task)
	}
	reasons := slices.SortedFunc(maps.Keys(byReason), func(a, b string) int {
		return cmp.Or(len(byReason[b])-len(byReason[a]), strings.Compare(a, b))
	})
	for _, r := range reasons {
		fmt.Fprintf(w, "  %s: %s\n", r, someIDs(byReason[r], 6))
	}
}

// count is "1 task" or "3 tasks".
func count(n int, noun string) string {
	if n != 1 {
		noun += "s"
	}
	return strconv.Itoa(n) + " " + noun
}

// someIDs names the first ids and counts the rest.
func someIDs(ids []string, most int) string {
	if len(ids) <= most {
		return strings.Join(ids, ", ")
	}
	return strings.Join(ids[:most], ", ") + fmt.Sprintf(" and %d more", len(ids)-most)
}

// wrapAt wraps s for w's width, with indent spaces before every line but the
// first. Off a terminal it returns s as it is.
func wrapAt(w io.Writer, s string, indent int) string {
	width, ok := termWidth(w)
	if !ok {
		return s
	}
	return strings.Join(wrapWordsAt(s, max(clampWidth(width)-indent, 20)), "\n"+strings.Repeat(" ", indent))
}

// RunTable lists runs, newest first.
func RunTable(w io.Writer, runs []model.Run) {
	tbl := newTable(column{header: "RUN"}, column{header: "STATE"}, column{header: "PROJECTS"},
		column{header: "SPENT"}, column{header: "BUDGET"}, column{header: "STARTED"}, column{header: "ENDS"},
		column{header: "BY"})
	for _, r := range runs {
		state, ends := string(r.State), r.Limits.ExpiresAt
		if r.EndedAt != nil {
			state, ends = string(r.State)+": "+string(r.EndReason), *r.EndedAt
		}
		tbl.add(strconv.FormatInt(r.ID, 10), state, strings.Join(r.Limits.Projects, ","), upTo(r.SpentMicros, r.UnconfirmedMicros),
			USD(r.Limits.BudgetMicros), LocalTime(r.CreatedAt), LocalTime(ends), r.AuthorizedBy)
	}
	tbl.flush(w)
}

// RunRender prints one run: its limits, its runner, and every task it took.
func RunRender(w io.Writer, r model.Run) {
	fmt.Fprintf(w, "run %d  %s\n", r.ID, runState(r))
	l := r.Limits
	mayMerge := "no"
	if l.MayMerge {
		mayMerge = "yes"
	}
	runner := "none yet"
	if r.RunnerSeenAt != nil {
		runner = fmt.Sprintf("%s, last seen %s", r.Runner, LocalTime(*r.RunnerSeenAt))
	}
	for _, f := range [][2]string{
		{"started", LocalTime(r.CreatedAt) + " by " + r.AuthorizedBy},
		{"projects", strings.Join(l.Projects, ", ")},
		{"kinds", strings.Join(l.Kinds, ", ")},
		{"tasks", strings.Join(l.Tasks, ", ")},
		{"money", runMoney(r)},
		{"per task", fmt.Sprintf("%s, %s, %s", USD(l.TaskMicros), count(l.MaxRestarts, "restart"), count(l.MaxRepairs, "repair"))},
		{"agents", fmt.Sprintf("%d at a time", l.MaxAgents)},
		{"may merge", mayMerge},
		{"runner", runner},
		{"note", r.EndNote},
	} {
		if f[1] != "" {
			fmt.Fprintf(w, "  %-11s%s\n", f[0]+":", f[1])
		}
	}
	overspendRender(w, r)
	if len(r.Attempts) == 0 {
		return
	}
	fmt.Fprintln(w)
	tbl := newTable(column{header: "TASK"}, column{header: "STATE"}, column{header: "PR"},
		column{header: "AGENTS"}, column{header: "SPENT"}, titleColumn("TITLE"))
	for _, a := range r.Attempts {
		state := string(a.State)
		if a.ParkReason != "" {
			state += ": " + string(a.ParkReason)
		}
		pr := "-"
		if a.PRNumber > 0 {
			pr = "#" + strconv.FormatInt(a.PRNumber, 10)
		}
		tbl.add(a.Task, state, pr, strconv.Itoa(len(a.Agents)), upTo(a.SpentMicros, a.UnconfirmedMicros), string(a.TaskTitle))
	}
	tbl.flush(w)
	for _, a := range r.Attempts {
		var about []string
		if a.Note != "" {
			about = append(about, a.Note)
		}
		if a.SavedAt != "" {
			about = append(about, "Its work is in "+a.SavedAt+".")
		}
		if len(about) > 0 {
			fmt.Fprintf(w, "\n%s: %s\n", a.Task, strings.Join(about, " "))
		}
	}
}

// RunStoppedRender confirms a stop, and says what is still to come. A stop
// that found nothing left to stop did not change the run, and says that.
func RunStoppedRender(w io.Writer, r model.Run, changed bool) {
	open := RunOpenTasks(r)
	if !changed {
		fmt.Fprint(w, "Nothing changed: ")
	}
	fmt.Fprintf(w, "run %d %s.\n", r.ID, runState(r))
	if !changed && open == 0 {
		fmt.Fprintln(w, "None of its work is under way any more.")
	}
	if open > 0 {
		fmt.Fprintf(w, "Its runner now ends the agents and saves the work of %s; then see: lode run report %d\n",
			count(open, "task"), r.ID)
	}
}

// RunOpenTasks counts the tasks the run still holds. An ended run holds some
// until its runner has put their work away.
func RunOpenTasks(r model.Run) (open int) {
	for _, a := range r.Attempts {
		if a.EndedAt == nil {
			open++
		}
	}
	return open
}

// runState says in a few words where a run is.
func runState(r model.Run) string {
	if r.State != model.RunEnded {
		return string(r.State) + ", until " + LocalTime(r.Limits.ExpiresAt)
	}
	why := map[model.RunEndReason]string{
		model.RunEndStopped: "it was stopped",
		model.RunEndBudget:  "its money was gone",
		model.RunEndExpired: "its time was up",
		model.RunEndIdle:    "nothing was left to do",
	}[r.EndReason]
	if why == "" {
		why = string(r.EndReason)
	}
	var at time.Time
	if r.EndedAt != nil {
		at = *r.EndedAt
	}
	return "ended " + LocalTime(at) + ", " + why
}

func runMoney(r model.Run) string {
	s := fmt.Sprintf("%s of %s spent", USD(r.SpentMicros-r.UnconfirmedMicros), USD(r.Limits.BudgetMicros))
	if r.UnconfirmedMicros > 0 {
		s += fmt.Sprintf(", and up to %s more that nobody could confirm", USD(r.UnconfirmedMicros))
	}
	if r.ReservedMicros > 0 {
		s += fmt.Sprintf(", %s held for running agents", USD(r.ReservedMicros))
	}
	return s
}

// upTo is what something cost, in a table: the most it can have been when a
// part of it could not be confirmed.
func upTo(spent, unconfirmed int64) string {
	if unconfirmed > 0 {
		return "up to " + USD(spent)
	}
	return USD(spent)
}

// overspendRender says loudly that the runner's meter failed.
func overspendRender(w io.Writer, r model.Run) {
	if r.OverspentMicros > 0 {
		fmt.Fprintf(w, "WARNING: agents spent %s more than was reserved for them. "+
			"The meter is wrong: do not start another run before it is mended.\n", USD(r.OverspentMicros))
	}
}

// reportHeight is how many lines a report tries to fit. What needs the person
// is always listed in full; the landed list gives way, down to minLanded.
const (
	reportHeight = 30
	minLanded    = 3
)

// RunReportRender prints the morning report: the result in one line, then what
// needs the person with what to do about each, then what landed, then the rest
// as counts (WL-REQ-1768).
func RunReportRender(w io.Writer, rep model.RunReport) {
	r := rep.Run
	var needs, goesOn []model.RunReportItem
	for _, i := range rep.NeedsYou {
		if nextRunTakes(i) {
			goesOn = append(goesOn, i)
		} else {
			needs = append(needs, i)
		}
	}

	verb := "need"
	if len(needs) == 1 {
		verb = "needs"
	}
	fmt.Fprintf(w, "%d landed, %d %s you, %s.\n", len(rep.Landed), len(needs), verb, runMoney(r))
	fmt.Fprintf(w, "Run %d: %s.\n", r.ID, runState(r))
	overspendRender(w, r)
	used := 3

	if len(needs) > 0 {
		fmt.Fprint(w, "\nNeeds you\n")
		used += 2 + 2*len(needs)
		for _, i := range needs {
			fmt.Fprintf(w, "  %s  %s\n", i.Task, fitTitle(w, i))
			fmt.Fprintf(w, "      %s\n", wrapAt(w, parkedAdvice(i), 6))
		}
	}
	if len(rep.Landed) > 0 {
		fmt.Fprint(w, "\nLanded\n")
		shown := rep.Landed
		// The rest takes up to five lines: a blank one, three counts, "and n more".
		if room := max(reportHeight-used-2-5, minLanded); len(shown) > room {
			shown = shown[:room]
		}
		for _, i := range shown {
			fmt.Fprintf(w, "  %s  %s\n", i.Task, fitTitle(w, i))
		}
		if more := len(rep.Landed) - len(shown); more > 0 {
			fmt.Fprintf(w, "  and %d more\n", more)
		}
	}

	var rest []string
	if len(rep.Underway) > 0 {
		rest = append(rest, fmt.Sprintf("%s still under way: %s.", count(len(rep.Underway), "task"), reportIDs(rep.Underway)))
	}
	if len(goesOn) > 0 {
		rest = append(rest, fmt.Sprintf("%s not finished; the next run goes on with what was saved: %s.",
			count(len(goesOn), "task"), reportIDs(goesOn)))
	}
	if rep.LeftOver > 0 {
		rest = append(rest, count(rep.LeftOver, "task")+" ready that the run did not get to.")
	}
	if len(rest) > 0 {
		fmt.Fprintf(w, "\n%s\n", strings.Join(rest, "\n"))
	}
}

// nextRunTakes reports whether a parked task needs nobody: it stopped for a
// reason outside itself, and it has no open pull request to keep the next run
// away.
func nextRunTakes(i model.RunReportItem) bool {
	switch i.Reason {
	case model.ParkBudget, model.ParkStopped, model.ParkOutage:
		return i.PRNumber == 0
	}
	return false
}

func reportIDs(items []model.RunReportItem) string {
	ids := make([]string, len(items))
	for i, it := range items {
		ids[i] = it.Task
	}
	return someIDs(ids, 6)
}

// fitTitle is an item's title with its pull request and cost, cut to keep the
// line inside a terminal.
func fitTitle(w io.Writer, i model.RunReportItem) string {
	tail := "  (" + upTo(i.SpentMicros, i.UnconfirmedMicros)
	if i.PRNumber > 0 {
		tail += fmt.Sprintf(", %s#%d", i.Repo, i.PRNumber)
	}
	tail += ")"
	title := []rune(string(i.Title))
	if width, ok := termWidth(w); ok && width > 0 {
		if room := max(width-len(i.Task)-4-len([]rune(tail)), 10); len(title) > room {
			title = append(title[:room-1], '…')
		}
	}
	return string(title) + tail
}

// parkedAdvice says in plain sentences why the run left a task, in the run's
// own words too when it has any, and what the person does about it.
func parkedAdvice(i model.RunReportItem) string {
	work := "its saved work"
	if i.SavedAt != "" {
		work = i.SavedAt
	}
	pr := work // there is no pull request
	if i.PRNumber > 0 {
		pr = fmt.Sprintf("#%d", i.PRNumber)
	}
	again := "name it in the next run (--task " + i.Task + ")"
	var why, do string
	switch i.Reason {
	case model.ParkDeploy:
		why, do = "It merged, but the deploy to dev failed.", "Look at the deploy before anything else."
	case model.ParkReview:
		why, do = "The change is done and needs your review.", "Read "+pr+" and merge it."
		switch {
		case i.PRNumber == 0:
			do = "It is in " + work + "."
		case i.SavedAt != "":
			do = "Read " + pr + ", and what is in " + work + ", before you merge."
		}
	case model.ParkMergeOff:
		why, do = "The change is done, and this run was not allowed to merge.", "Merge "+pr+"."
	case model.ParkBlocked:
		why, do = "Its agent could not go on.", "Answer in the task, then "+again+"."
	case model.ParkChecks:
		why, do = "Checks still fail after the last repair.", "Mend "+pr+", or close it."
	case model.ParkConflict:
		why, do = "It conflicts with main.", "Rebase "+pr+" and settle the conflict."
	case model.ParkClosed:
		why, do = "Somebody closed its pull request.", "Say in the task what should be different, or abandon it."
	case model.ParkTaken:
		why, do = "Somebody took it over from the run.", "What the agent did is in "+work+"."
	case model.ParkUnsaved:
		why, do = "Its agent's newest work could not be saved.", "Look at "+work+" and at the kept copy, then "+again+"."
	case model.ParkCrashed:
		why, do = "Its agent died or hung too often.", "Look at "+work+", then "+again+"."
	case model.ParkNoChange:
		why, do = "Its agent changed nothing.", "Complete the task if it is done already, or say what is missing."
	case model.ParkTaskBudget:
		why, do = "It used all the money one task may cost.", "Split it, or give it more and "+again+"."
	case model.ParkOutage:
		why, do = "A service or the checks stayed broken.", "Look at "+pr+" when they work again."
	case model.ParkBudget, model.ParkStopped:
		why, do = "The run ended before it was finished.", "Look at "+pr+"."
	default:
		why = "The run left it to you (" + string(i.Reason) + ")."
	}
	note := strings.Join(strings.Fields(i.Note), " ")
	if note != "" && !strings.ContainsAny(note[len(note)-1:], ".!?") {
		note += "."
	}
	if note != "" && note[0] >= 'a' && note[0] <= 'z' {
		note = strings.ToUpper(note[:1]) + note[1:]
	}
	return strings.Join(strings.Fields(why+" "+note+" "+do), " ")
}
