// runs.go is the client and the rendering of an unattended run (WL-SPEC-86).
package cli

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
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

// RunPayment is how a run with these limits is paid for, in the words of the
// question before it starts.
func RunPayment(l model.RunLimits) string {
	if l.OnPlan {
		return "counted at list price on your Claude plan, not billed"
	}
	return "billed per token"
}

// RunPlanRender prints what a person agrees to when they start a run
// (WL-REQ-1346): the limits, how it is paid for, what stops it, what it may
// merge, who answers for it, the tasks it would take now, and what becomes of
// the runs in the same projects that nobody has taken up.
func RunPlanRender(w io.Writer, l model.RunLimits, p model.RunPreview, person string, waiting []model.Run) {
	Fprintf(w, "This run works on its own until %s.\n", LocalTime(l.ExpiresAt))
	for _, r := range waiting {
		line := fmt.Sprintf("It takes the place of run %d, which %s started at %s and no night machine has taken up.",
			r.ID, r.AuthorizedBy, LocalTime(r.CreatedAt))
		if !r.GivesWay(person, time.Now()) {
			line = fmt.Sprintf("Run %d is in its way: %s started it at %s and no night machine has taken it up yet. Until %s only %s can start another in its place.",
				r.ID, r.AuthorizedBy, LocalTime(r.CreatedAt), LocalTime(r.CreatedAt.Add(model.RunReplaceWait)), r.AuthorizedBy)
		}
		fmt.Fprintf(w, "%s\n", wrapAt(w, line, 0))
	}
	fmt.Fprintln(w)
	merges := "no: every change waits for you as an open pull request"
	if l.MayMerge {
		merges = "yes, a change that passes its checks and needs no review; whatever the repository deploys on a merge is deployed then"
	}
	whose, gone, left := "", "the money is gone", "that cannot be done without you, or not yet"
	if l.OnPlan {
		whose, gone, left = "you filed or are assigned by the start and that ", "the budget or the plan is used up", "that are not yours, or cannot be done without you, or not yet"
	}
	tasks := "any ready task that " + whose + "needs no person, and first the pull requests of earlier runs on which somebody " +
		"who may write to the repository requests changes, or that only waited for another task"
	if len(l.Tasks) > 0 {
		tasks = "only " + strings.Join(l.Tasks, ", ")
	}
	for _, f := range [][2]string{
		{"projects", strings.Join(l.Projects, ", ")},
		{"kinds", strings.Join(l.Kinds, ", ")},
		{"tasks", tasks},
		{"agents", fmt.Sprintf("%d at a time", l.MaxAgents)},
		{"budget", fmt.Sprintf("%s in all, at most %s for one task", USD(l.BudgetMicros), USD(l.TaskMicros))},
		{"payment", RunPayment(l)},
		{"retries", fmt.Sprintf("per task, %s after a crash and %s of failed checks; then the task waits for you",
			count(l.MaxRestarts, "restart"), count(l.MaxRepairs, "repair"))},
		{"stops", "when you say so (lode run stop), or when the time is up, " + gone + ", or nothing is left to do"},
		{"merges", merges},
		{"waits for you", runWaits},
		{"accountable", person + ", who starts it"},
	} {
		fmt.Fprintf(w, "  %-15s%s\n", f[0]+":", wrapAt(w, f[1], 17))
	}

	if len(p.Eligible) == 0 {
		fmt.Fprint(w, "\nThere is no task it could take now.\n")
	} else {
		Fprintf(w, "\nIt can take %s now, in this order:\n", count(len(p.Eligible), "task"))
		shown := slices.Clone(p.Eligible[:min(len(p.Eligible), previewLines)])
		for i := range shown {
			shown[i].Title = model.Markdown(OneLine(string(shown[i].Title)))
		}
		TaskTable(w, shown)
		if more := len(p.Eligible) - len(shown); more > 0 {
			Fprintf(w, "and %d more\n", more)
		}
	}
	var held []string
	for _, t := range p.Eligible {
		if on := p.WaitsFor[t.ID]; len(on) > 0 {
			held = append(held, t.ID+" (after "+waitIDs(on)+")")
		}
	}
	if len(held) > 0 {
		fmt.Fprintf(w, "\n%s\n", wrapAt(w, "These can merge only after another task: "+someIDs(held, 6)+".", 0))
	}
	if len(p.Left) == 0 {
		return
	}
	Fprintf(w, "\nIt leaves out %s %s:\n", count(len(p.Left), "task"), left)
	for _, l := range leftOutLines(p.Left, true) {
		Fprintf(w, "  %s\n", l)
	}
}

// leftOutLines says why tasks were left out, a line for each reason, the most
// frequent first. With counts it also says how many each time.
func leftOutLines(left []model.RunLeftOut, counts bool) (lines []string) {
	byReason := map[string][]string{}
	for _, o := range left {
		byReason[o.Reason] = append(byReason[o.Reason], o.Task)
	}
	reasons := slices.SortedFunc(maps.Keys(byReason), func(a, b string) int {
		return cmp.Or(len(byReason[b])-len(byReason[a]), strings.Compare(a, b))
	})
	for _, r := range reasons {
		ids, many := byReason[r], ""
		if counts && len(ids) > 1 {
			many = fmt.Sprintf(" (%d tasks)", len(ids))
		}
		lines = append(lines, r+many+": "+someIDs(ids, 6))
	}
	return lines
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
// first. Off a terminal s stays one line.
func wrapAt(w io.Writer, s string, indent int) string {
	s = OneLine(s)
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
		spent := upTo(r.SpentMicros, r.UnconfirmedMicros)
		if r.Limits.OnPlan {
			spent += " on plan"
		}
		tbl.add(strconv.FormatInt(r.ID, 10), state, strings.Join(r.Limits.Projects, ","), spent,
			USD(r.Limits.BudgetMicros), LocalTime(r.CreatedAt), LocalTime(ends), r.AuthorizedBy)
	}
	tbl.flush(w)
}

// RunRender prints one run: its limits, its runner, and every task it took.
func RunRender(w io.Writer, r model.Run) {
	Fprintf(w, "run %d  %s\n", r.ID, runState(r))
	l := r.Limits
	mayMerge := "no"
	if l.MayMerge {
		mayMerge = "yes"
	}
	runner := runNoRunner(r)
	if r.RunnerSeenAt != nil {
		runner = fmt.Sprintf("%s, last seen %s", OneLine(r.Runner), LocalTime(*r.RunnerSeenAt))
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
		{"note", OneLine(r.EndNote)},
	} {
		if f[1] != "" {
			Fprintf(w, "  %-11s%s\n", f[0]+":", f[1])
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
		tbl.add(a.Task, state, pr, strconv.Itoa(len(a.Agents)), upTo(a.SpentMicros, a.UnconfirmedMicros), OneLine(string(a.TaskTitle)))
	}
	tbl.flush(w)
	for _, a := range r.Attempts {
		var about []string
		if a.Note != "" {
			about = append(about, OneLine(a.Note))
		}
		if a.SavedAt != "" {
			about = append(about, "Its work is in "+OneLine(a.SavedAt)+".")
		}
		if o := a.MergeOrder; o != nil && len(o.WaitsFor) > 0 {
			about = append(about, "It may merge only after "+waitsText(o.WaitsFor)+".")
		}
		if said := gateSays(a.Gate); said != "" {
			about = append(about, said)
		}
		if len(about) > 0 {
			Fprintf(w, "\n%s: %s\n", a.Task, strings.Join(about, " "))
		}
	}
}

// runNoRunner says of a run that nobody has taken up which kind of night machine
// it waits for: one that pays another way passes it by.
func runNoRunner(r model.Run) string {
	switch {
	case r.State == model.RunEnded:
		return "no night machine took it up"
	case r.Limits.OnPlan:
		return "none yet: it waits for a night machine that is signed in to the Claude plan of " + r.AuthorizedBy + " (lode run serve --on-plan)"
	}
	return "none yet: it waits for a night machine that pays per token (lode run serve without --on-plan)"
}

// RunStoppedRender confirms a stop, and says what is still to come. A stop
// that found nothing left to stop did not change the run, and says that.
func RunStoppedRender(w io.Writer, r model.Run, changed bool) {
	open := RunOpenTasks(r)
	if !changed {
		fmt.Fprint(w, "Nothing changed: ")
	}
	Fprintf(w, "run %d %s.\n", r.ID, runState(r))
	if !changed && open == 0 {
		fmt.Fprintln(w, "None of its work is under way any more.")
	}
	if open > 0 {
		Fprintf(w, "Its runner now ends the agents and saves the work of %s; then see: lode run report %d\n",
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
	budget := "its money was gone"
	if r.Limits.OnPlan {
		budget = "its budget or the plan was used up"
	}
	why := map[model.RunEndReason]string{
		model.RunEndStopped: "it was stopped",
		model.RunEndBudget:  budget,
		model.RunEndExpired: "its time was up",
		model.RunEndIdle:    "nothing was left to do",
		// Nobody had taken it up.
		model.RunEndReplaced: "the next run took its place",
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
	if r.Limits.OnPlan {
		s += " (at list price, on your plan, not billed)"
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

// overspendRender says loudly that the runner's meter failed. On a plan, an
// answer is counted only once it is there, so a little too much is normal.
func overspendRender(w io.Writer, r model.Run) {
	switch {
	case r.OverspentMicros <= 0:
	case r.Limits.OnPlan:
		Fprintf(w, "Agents used %s more than was set aside for them: on a plan, an agent can end only after the answer that passes its limit.\n", USD(r.OverspentMicros))
	default:
		Fprintf(w, "WARNING: agents spent %s more than was reserved for them. "+
			"The meter is wrong: do not start another run before it is mended.\n", USD(r.OverspentMicros))
	}
}

// reportHeight is how many lines a report tries to fit. What needs the person
// is always listed in full; the landed list gives way, down to minLanded.
const (
	reportHeight = 30
	minLanded    = 3
	endNoteRunes = 700 // of the note on the whole run, which is about nine lines
)

// RunReportRender prints the morning report: the result in one line, then what
// needs the person with what to do about each, then what landed, then the rest
// as counts (WL-REQ-1768).
func RunReportRender(w io.Writer, rep model.RunReport) {
	r := rep.Run
	var needs, held, goesOn, reviewed []model.RunReportItem
	for _, i := range rep.NeedsYou {
		switch {
		case waitsForReview(i) && i.Gate.State != "needs_person" && !leftToYou(i.Gate):
			reviewed = append(reviewed, i)
		case nextRunTakes(i):
			goesOn = append(goesOn, i)
		case onlyWaits(i):
			held = append(held, i)
		default:
			needs = append(needs, i)
		}
	}
	groups := waitGroups(held)

	verb := "need"
	if len(needs) == 1 {
		verb = "needs"
	}
	waiting := ""
	if len(held) > 0 {
		waiting = fmt.Sprintf(", %d finished and held by another task", len(held))
	}
	if len(reviewed) > 0 {
		waiting += fmt.Sprintf(", %d in review", len(reviewed))
	}
	Fprintf(w, "%d landed, %d %s you%s, %s.\n", len(rep.Landed), len(needs), verb, waiting, runMoney(r))
	Fprintf(w, "Run %d: %s.\n", r.ID, runState(r))
	overspendRender(w, r)
	used := 3
	if note := OneLine(r.EndNote); note != "" {
		if c := []rune(note); len(c) > endNoteRunes {
			note = string(c[:endNoteRunes]) + "… The whole note is in: lode run show " + strconv.FormatInt(r.ID, 10)
		}
		note = wrapAt(w, "Note: "+note, 2)
		used += 1 + strings.Count(note, "\n")
		fmt.Fprintln(w, note)
	}

	if len(needs) > 0 {
		fmt.Fprint(w, "\nNeeds you\n")
		used += 2 + 2*len(needs)
		cut, back := false, false
		for _, i := range needs {
			advice := parkedAdvice(i)
			cut = cut || strings.Contains(advice, moreToRead)
			back = back || strings.Contains(advice, sendBack)
			Fprintf(w, "  %s  %s\n", i.Task, fitTitle(w, i))
			fmt.Fprintf(w, "      %s\n", wrapAt(w, advice, 6))
			if said := gateSaysOf(i); said != "" {
				used++
				fmt.Fprintf(w, "      %s\n", wrapAt(w, said, 6))
			}
			for _, l := range byHand(i) {
				used++
				Fprintf(w, "      %s\n", l)
			}
			if at := slices.IndexFunc(groups, func(g waitGroup) bool { return g.on.Task == i.Task }); at >= 0 {
				used += 2
				fmt.Fprintf(w, "      %s\n", wrapAt(w, groups[at].then(i.Repo), 6))
				groups = slices.Delete(groups, at, at+1)
			}
		}
		if back {
			used += 2 // it takes two lines on a terminal
			fmt.Fprintf(w, "  %s\n", wrapAt(w, "To send one back, write on its pull request what to change, and request changes "+
				"there or name the task in the next run (--task <task>).", 2))
		}
		if cut {
			used++
			Fprintf(w, "  %s The whole note is in: lode run show %d\n", moreToRead, r.ID)
		}
	}
	if len(groups) > 0 {
		used += 2 + 3*len(groups)
		fmt.Fprint(w, "\nHolds up finished work\n")
		for _, g := range groups {
			Fprintf(w, "  %s  %s\n", g.on.Task, fitTail(w, g.on.Task, string(g.on.Title), "  ("+strings.ReplaceAll(g.on.State, "_", " ")+")"))
			fmt.Fprintf(w, "      %s\n", wrapAt(w, g.first()+" "+g.then(""), 6))
		}
	}
	if len(rep.NotTaken) > 0 {
		lines := leftOutLines(rep.NotTaken, false)
		used += 2 + len(lines)
		fmt.Fprint(w, "\nNamed, but not taken\n")
		for _, l := range lines {
			fmt.Fprintf(w, "  %s\n", wrapAt(w, l, 4))
		}
	}
	if len(rep.StillOpen) > 0 {
		used += 2
		fmt.Fprintf(w, "\n%s\n", wrapAt(w, stillOpen(rep.StillOpen), 2))
	}
	if len(reviewed) > 0 {
		used += 3
		fmt.Fprintf(w, "\n%s\n", wrapAt(w, inReview(reviewed), 2))
	}
	if len(rep.Landed) > 0 {
		fmt.Fprint(w, "\nLanded\n")
		shown := rep.Landed
		// The rest takes up to five lines: a blank one, three counts, "and n more".
		if room := max(reportHeight-used-2-5, minLanded); len(shown) > room {
			shown = shown[:room]
		}
		for _, i := range shown {
			Fprintf(w, "  %s  %s\n", i.Task, fitTitle(w, i))
		}
		if more := len(rep.Landed) - len(shown); more > 0 {
			Fprintf(w, "  and %d more\n", more)
		}
		if how := deployNotes(rep.Landed); how != "" {
			fmt.Fprintf(w, "  %s\n", wrapAt(w, "Deploys: "+how+".", 2))
		}
		if ids := changesAsked(rep.Landed, func(g *model.RunGate) bool { return g.Mode == "advisory" }); len(ids) > 0 {
			fmt.Fprintf(w, "  %s\n", wrapAt(w, "The reviewer asked for changes to "+someIDs(ids, 6)+
				", which merged all the same: the review gate is only advisory.", 2))
		}
	}

	var rest []string
	if len(rep.Underway) > 0 {
		rest = append(rest, fmt.Sprintf("%s still under way: %s.", count(len(rep.Underway), "task"), reportIDs(rep.Underway)))
	}
	if len(goesOn) > 0 {
		rest = append(rest, fmt.Sprintf("The next run goes on by itself with %s: %s.",
			count(len(goesOn), "task"), reportIDs(goesOn)))
	}
	// Of what is in review, inReview has said it.
	open := slices.Concat(goesOn, held)
	if ids := changesAsked(open, func(g *model.RunGate) bool { return !leftToYou(g) }); len(ids) > 0 {
		rest = append(rest, "The reviewer asked for changes to "+someIDs(ids, 6)+": the next run makes them.")
	}
	if ids := changesAsked(open, leftToYou); len(ids) > 0 {
		rest = append(rest, "The reviewer asked for changes to "+someIDs(ids, 6)+", and no run makes them until a person asks as well.")
	}
	// Of a run that is narrowed to named tasks, NotTaken has said it already.
	if rep.LeftOver > 0 && (len(r.Limits.Tasks) == 0 || r.State != model.RunEnded) {
		rest = append(rest, count(rep.LeftOver, "task")+" ready that the run did not get to.")
	}
	if len(rest) > 0 {
		fmt.Fprintln(w)
		for _, line := range rest {
			Fprintln(w, line)
		}
	}
}

// gateSays says in one line whose review a pull request waits for, or "" without
// a review gate and for one that is not open any more. Why it needs a person can
// be long, and is in the review.
func gateSays(g *model.RunGate) string {
	if g == nil || g.HeadSHA == "" {
		return ""
	}
	says := g.Summary
	if g.State == "needs_person" {
		says = "a person has to approve it"
	} else if leftToYou(g) {
		says += ", and no run makes them until a person asks as well"
	}
	if g.Review == 0 {
		return "Review: " + says + "."
	}
	return fmt.Sprintf("Review: %s (lode review show %d).", says, g.Review)
}

// gateSaysOf is gateSays for a change of the report, which can have merged by now.
func gateSaysOf(i model.RunReportItem) string {
	switch g := i.Gate; {
	case i.Reason != model.ParkDeploy:
		return gateSays(g)
	case g != nil && g.Mode == "advisory" && g.State == "rejected" && g.HeadSHA != "":
		return "The reviewer asked for changes (" + asksIn(g) + "), and it merged all the same: the review gate is only advisory."
	}
	return ""
}

// leftToYou reports whether a reviewer agent asks for changes that no run makes: the
// change needs a person, and none has asked for them.
func leftToYou(g *model.RunGate) bool {
	return g.State == "rejected" && len(g.NeedsPerson) > 0 &&
		!slices.ContainsFunc(g.Asked, func(q model.GateRequest) bool { return q.Person })
}

// changesAsked names the tasks whose review asks for changes and that match is for,
// with the review that has the words.
func changesAsked(items []model.RunReportItem, match func(*model.RunGate) bool) (tasks []string) {
	for _, i := range items {
		if g := i.Gate; g != nil && g.HeadSHA != "" && g.State == "rejected" && match(g) {
			tasks = append(tasks, i.Task+" ("+asksIn(g)+")")
		}
	}
	return tasks
}

// asksIn says where the words are of who asks for changes.
func asksIn(g *model.RunGate) string {
	if g.Review == 0 {
		return "on GitHub"
	}
	return fmt.Sprintf("review %d", g.Review)
}

// waitsForReview reports whether a finished change waits for nothing but its
// review: the gate is enforced, and has not approved it yet.
func waitsForReview(i model.RunReportItem) bool {
	return i.Reason == model.ParkWaits && len(i.WaitsFor) == 0 && i.PRNumber > 0 && i.SavedAt == "" &&
		i.Gate != nil && i.Gate.Mode == "enforce" && i.Gate.HeadSHA != "" && i.Gate.State != "approved"
}

// inReview names in one line the finished changes that wait for their review, by
// what the gate says of them.
func inReview(items []model.RunReportItem) string {
	const most = 6
	s, last := "", ""
	for _, i := range items[:min(len(items), most)] {
		if says := OneLine(i.Gate.Summary); s == "" || says != last {
			last = says
			s += "; " + strings.ToLower(says[:min(len(says), 1)]) + says[min(len(says), 1):] + ": "
		} else {
			s += ", "
		}
		s += fmt.Sprintf("%s (#%d)", i.Task, i.PRNumber)
	}
	if more := len(items) - most; more > 0 {
		s += fmt.Sprintf(" and %d more", more)
	}
	return fmt.Sprintf("Finished, in review: %s. Worklode merges what is approved, or the next run does.", strings.TrimPrefix(s, "; "))
}

// stillOpen names in one line what earlier runs left, by run, because that run's
// report says what to do about it.
func stillOpen(left []model.RunLeftBefore) string {
	const most = 6
	s, run := "", int64(0)
	for _, l := range left[:min(len(left), most)] {
		if l.Run != run {
			run = l.Run
			s += fmt.Sprintf("; run %d: %s", l.Run, l.Task)
		} else {
			s += ", " + l.Task
		}
	}
	if more := len(left) - most; more > 0 {
		s += fmt.Sprintf(" and %d more", more)
	}
	return fmt.Sprintf("Still open from earlier runs: %s (%s).", count(len(left), "task"), strings.TrimPrefix(s, "; "))
}

// onlyWaits reports whether a parked task is finished and needs nothing but
// the tasks that hold its merge.
func onlyWaits(i model.RunReportItem) bool {
	return i.Reason == model.ParkWaits && len(i.WaitsFor) > 0 && i.PRNumber > 0 && i.SavedAt == ""
}

// waitGroup is a task that holds up finished work, and that work in an order in
// which it can merge.
type waitGroup struct {
	on    model.MergeWait
	items []model.RunReportItem
}

// waitGroups puts each finished change under the first task that holds it. When
// that one is finished too and waits itself, both are under what holds that.
func waitGroups(held []model.RunReportItem) (groups []waitGroup) {
	placed := map[string]bool{}
	var place func(i model.RunReportItem)
	place = func(i model.RunReportItem) {
		if placed[i.Task] {
			return
		}
		placed[i.Task] = true
		for _, w := range i.WaitsFor {
			if at := slices.IndexFunc(held, func(o model.RunReportItem) bool { return o.Task == w.Task }); at >= 0 {
				place(held[at])
			}
		}
		on := i.WaitsFor[0]
		at := slices.IndexFunc(groups, func(g waitGroup) bool {
			return g.on.Task == on.Task || slices.ContainsFunc(g.items, func(o model.RunReportItem) bool { return o.Task == on.Task })
		})
		if at < 0 {
			at = len(groups)
			groups = append(groups, waitGroup{on: on})
		}
		groups[at].items = append(groups[at].items, i)
	}
	for _, i := range held {
		place(i)
	}
	return groups
}

// first says what has to happen to the task before what waits for it can merge.
func (g waitGroup) first() string {
	merged := slices.Contains([]string{"merged", "deployed_dev", "deployed_prod", "released"}, g.on.State)
	switch {
	case g.on.Needs == model.NeedsLook:
		return "It has merged, but Worklode has heard of no deploy of its repository. Look whether it is deployed."
	case g.on.Needs == model.NeedsDeploy && merged:
		return "It has merged and has to be deployed first."
	case g.on.Needs == model.NeedsDeploy:
		return "It has to be merged and deployed first."
	case merged:
		return "It has merged, but not all of it is on the default branch. Look at its pull requests."
	}
	return "It has to be merged first."
}

// then names what can merge after the task, short for a pull request in repo.
func (g waitGroup) then(repo string) string {
	names, order := make([]string, len(g.items)), ""
	for n, i := range g.items {
		pr := fmt.Sprintf("#%d", i.PRNumber)
		if i.Repo != repo {
			pr = i.Repo + pr
		}
		// Nothing more is to say of a task that only has to merge and comes before.
		also := slices.DeleteFunc(slices.Clone(i.WaitsFor), func(w model.MergeWait) bool {
			if slices.ContainsFunc(g.items[:n], func(o model.RunReportItem) bool { return o.Task == w.Task }) {
				order = " in this order"
				return w.Needs == model.NeedsMerge
			}
			return w.Task == g.on.Task && w.Needs != model.NeedsDeploy
		})
		for k := range also {
			if also[k].Task == g.on.Task {
				also[k].Parent = "" // parents says it
			}
		}
		names[n] = pr + " (" + i.Task
		if len(also) > 0 {
			names[n] += ", once " + waitsText(also)
		}
		names[n] += ")"
	}
	who := ", or let the next run do it"
	if g.on.Needs == model.NeedsLook {
		who = "" // it cannot tell either
	}
	return strings.TrimSpace("After that merge" + order + " " + strings.Join(names, ", ") + who + ". " + g.parents())
}

// parents names the edges through which the task holds others that do not have
// one themselves: the pull request of such a task does not say that it waits.
func (g waitGroup) parents() string {
	of := map[string][]string{}
	for _, i := range g.items {
		for _, w := range i.WaitsFor {
			if w.Task == g.on.Task && w.Parent != "" {
				of[w.Parent] = append(of[w.Parent], i.Task)
			}
		}
	}
	var out []string
	for _, p := range slices.Sorted(maps.Keys(of)) {
		verb := "is"
		if len(of[p]) > 1 {
			verb = "are"
		}
		out = append(out, fmt.Sprintf("%s %s part of %s, which deploys after %s.", someIDs(of[p], 6), verb, p, g.on.Task))
	}
	return strings.Join(out, " ")
}

// waitsText says when a merge that waits for ws is free, as in "WL-1 is merged
// and WL-2 is deployed".
func waitsText(ws []model.MergeWait) string {
	parts := make([]string, len(ws))
	for i, w := range ws {
		parts[i] = w.Task + " is " + string(w.Needs)
		if w.Needs == model.NeedsLook {
			parts[i] = "somebody has looked whether " + w.Task + " is deployed"
		}
		if w.Parent != "" {
			parts[i] += " (it is part of " + w.Parent + ", which deploys after " + w.Task + ")"
		}
	}
	return strings.Join(parts, " and ")
}

func waitIDs(ws []model.MergeWait) string {
	ids := make([]string, len(ws))
	for i, w := range ws {
		ids[i] = w.Task
		if w.Parent != "" {
			ids[i] += " as part of " + w.Parent
		}
	}
	return strings.Join(ids, " and ")
}

// nextRunTakes reports whether a parked task needs nobody. Either it stopped for
// a reason outside itself, and has no open pull request to keep the next run
// away, or it is finished and what held its merge is out of the way.
func nextRunTakes(i model.RunReportItem) bool {
	switch i.Reason {
	case model.ParkBudget, model.ParkStopped, model.ParkOutage:
		return i.PRNumber == 0
	case model.ParkWaits:
		return len(i.WaitsFor) == 0 && i.PRNumber > 0 && i.SavedAt == "" && !waitsForReview(i)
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
	return fitTail(w, i.Task, string(i.Title), tail+")")
}

// fitTail is a title and what follows it, the title cut to keep the line of the
// task inside a terminal.
func fitTail(w io.Writer, task, text, tail string) string {
	title := []rune(OneLine(text))
	if width, ok := termWidth(w); ok && width > 0 {
		if room := max(width-len(task)-4-len([]rune(tail)), 10); len(title) > room {
			title = append(title[:room-1], '…')
		}
	}
	return string(title) + tail
}

// workflowDeploy is how the rules of a run note that GitHub showed them no
// deployment, and a workflow's success stood in for it (internal/run/deploy.go).
var workflowDeploy = regexp.MustCompile(`(?i)the workflow (\S+) succeeded, and that counts as its deploy to dev\.?`)

// deployNotes says in one line how somebody knows that the landed tasks arrived,
// where that is not plain.
func deployNotes(landed []model.RunReportItem) string {
	of := map[string][]string{}
	var how []string
	for _, i := range landed {
		note := OneLine(i.Note)
		if m := workflowDeploy.FindStringSubmatch(note); m != nil && !slices.Contains(how, "seen as success of "+m[1]) {
			how = append(how, "seen as success of "+m[1])
		}
		if rest := strings.Trim(workflowDeploy.ReplaceAllString(note, ""), " ."); rest != "" {
			of[rest] = append(of[rest], i.Task)
		}
	}
	for _, note := range slices.Sorted(maps.Keys(of)) {
		how = append(how, strings.Join(of[note], ", ")+": "+note)
	}
	return strings.Join(how, "; ")
}

// These are the runner's words for a change that no machine may push
// (internal/runner/carry.go). Where they change and these do not, the report
// shows the note as it is and leaves the push out.
var (
	// keptFiles names the files that hold the work: base.bundle, for git fetch,
	// and base.patch, for reading. Older work can be somewhere else.
	keptFiles = regexp.MustCompile(`^(.+?)\.bundle and \.patch on (\S+)(?: and (.+))?$`)
	// patchAdvice is what the note says to do. The lines of byHand say it better.
	patchAdvice = regexp.MustCompile(`(If the \.patch file is good|Revoke that if it is real|To push it yourself), git fetch \S+ from the \.bundle file, ` +
		`(?:take it out of every commit, and )?push it (?:and open its pull request|to #\d+, which is older)\.?`)
)

// workflowChange begins the note of a change that is good to push as it is, if
// a person finds nothing in it.
const workflowChange = "It changes files under .github/workflows,"

// byHand is what a person does with a finished change that is only in files on
// the runner's machine, in lines to copy as they are: read the patch, take the
// commits from the bundle and, unless something in them has to go first, push
// them. It is nothing for any other task.
func byHand(i model.RunReportItem) []string {
	at := keptFiles.FindStringSubmatch(Clean(i.SavedAt))
	if at == nil || i.Reason != model.ParkReview || i.Branch == "" {
		return nil
	}
	word := func(s string) string {
		if strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_./%:@+=-") == "" {
			return s
		}
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
	}
	branch := word(OneLine(i.Branch))
	lines := []string{"Read the patch on " + at[2] + ":", "  " + at[1] + ".patch"}
	if at[3] != "" {
		lines = append(lines, "Older work of it is in "+at[3]+".")
	}
	fetch := []string{"  git fetch origin", "  git fetch " + word(at[1]+".bundle") + " " + branch + ":" + branch}
	if !strings.HasPrefix(i.Note, workflowChange) {
		return append(append(lines, "To mend it there, in a clone of "+i.Repo+":"), fetch...)
	}
	lines = append(append(lines, "If it is good, run there, in a clone of "+i.Repo+":"), fetch...)
	lines = append(lines, "  git push origin "+branch)
	if i.PRNumber > 0 {
		return append(lines, fmt.Sprintf("That brings #%d up to date.", i.PRNumber))
	}
	return append(lines, "  gh pr create --head "+branch+" --fill")
}

// moreToRead stands in a task's lines where its note was cut, and sendBack
// where a run can go on with its pull request: how is said once, below the list.
const (
	moreToRead = "[…]"
	sendBack   = "or send it back"
)

// parkedAdvice says in at most three short sentences what happened to a task
// the run left, what the person does about it, and where its work is. The run's
// own words come in as far as there is room. It names a pull request only when
// there is one, and has nobody merge one while newer work is beside it.
func parkedAdvice(i model.RunReportItem) string {
	saved, pr := Clean(i.SavedAt), ""
	if i.PRNumber > 0 {
		pr = fmt.Sprintf("#%d", i.PRNumber)
	}
	where := ""
	switch {
	case saved != "" && pr != "":
		where = "Newer work is in " + saved + "."
	case saved != "":
		where = "Its work is in " + saved + "."
	}
	// either picks by whether there is a pull request.
	either := func(with, without string) string {
		if pr != "" {
			return with
		}
		return without
	}
	next := "the next run (--task " + i.Task + ")"
	goOn := either("Finish "+pr+" yourself, "+sendBack+".", "Name the task in "+next+".")
	partly := saved != "" && pr != ""
	const notYet = " yet: it may not be the whole change."
	publish := "No change of it is there: name the task in " + next + "."
	switch {
	case partly:
		publish = "Do not merge " + pr + notYet
	case pr != "":
		publish = "Read " + pr + " and merge it, " + sendBack + "."
	case saved != "":
		publish = "Read it, then push it and open its pull request yourself."
	}

	// lead is what happened in the report's words. The note's first sentence
	// goes on from it, stands in for it, or is dropped because it says the same.
	const (
		goesOn = iota
		standsIn
		dropped
	)
	lead, note, do := "", standsIn, goOn
	switch i.Reason {
	case model.ParkDeploy:
		lead, do = "It merged, and the deploy to dev failed", either("Look at the deploy of "+pr+" first.", "Look at the deploy to dev first.")
		if len(i.DeployFailed) > 0 {
			lead = "Merged, its deploy to " + strings.Join(i.DeployFailed, " and ") + " failed"
		}
	case model.ParkReview:
		lead, note, do = "It needs your review", goesOn, publish
		if pr != "" && !partly {
			do = "Merge " + pr + ", " + sendBack + "."
		}
	case model.ParkMergeOff:
		lead, do = "It is done, and this run may not merge", publish
	case model.ParkBlocked:
		lead, note = "Its agent could not go on", goesOn
		do = either("Answer on "+pr+" and finish it yourself, "+sendBack, "Answer in the task and name it in "+next)
		if where != "" { // one sentence, to leave room for what the agent asks
			do += "; " + strings.ToLower(where[:1]) + strings.TrimSuffix(where[1:], ".")
		}
		do, where = do+".", ""
	case model.ParkChecks:
		lead, do = "Its checks still fail after the last repair", either("Mend "+pr+", close it, "+sendBack+".", goOn)
	case model.ParkConflict:
		lead, do = "It conflicts with main", either("Rebase "+pr+" and settle the conflict, "+sendBack+".", goOn)
	case model.ParkClosed:
		lead, note = "Somebody closed "+either(pr, "it on GitHub"), dropped
		// No run goes on with a pull request that a person closed.
		do = either("Abandon the task; to start again, correct and reopen it, and name it in the next run.",
			"Correct the task and name it in "+next+", or abandon it.")
	case model.ParkTaken:
		lead, do = "Somebody took it over from the run", "Leave it to them"+either(": what the run did is on "+pr, "")+"."
	case model.ParkUnsaved:
		lead, note = "Its agent's newest work could not be saved", dropped
		do = either("Do not merge "+pr+" before the missing work is on it.", "Look for what is missing, then name it in "+next+".")
	case model.ParkCrashed:
		lead = "Its agent died or hung too often"
	case model.ParkNoChange:
		lead, do = "Its agent changed nothing", "Complete the task if it is done already, or write into it what is missing."
		switch {
		case partly:
			do = publish
		case pr != "":
			do = "Read " + pr + " and merge it if it is all the task needs, " + sendBack + "."
		}
	case model.ParkTaskBudget:
		lead, note = "It used the whole budget for one task", dropped
		do = either("Finish "+pr+" yourself, or name the task in the next run with a higher --task-budget.",
			"Split the task, or name it with a higher --task-budget in "+next+".")
	case model.ParkOutage:
		lead, do = "A service or the checks stayed broken", either("Run the checks of "+pr+" again, then read it and merge it.", "The next run goes on with it.")
		if partly {
			do = "Run its checks again, but do not merge " + pr + notYet
		}
	case model.ParkBudget, model.ParkStopped:
		lead = "The run ended before it was finished"
		if i.Reason == model.ParkBudget {
			lead, note = "The run's budget ran out before it was finished", dropped
		}
		do = either("Read "+pr+" and merge it if its checks passed, "+sendBack+".", "The next run goes on with it.")
		if partly {
			do = publish
		}
	case model.ParkWaits:
		lead, note, do = "It is finished, and had to wait for another task", dropped, publish
		if waitsForReview(i) {
			lead, do = "It is finished, and waits for its review", "Read "+pr+" and approve it, "+sendBack+"."
		}
	default:
		lead, note, do = "The run left it to you ("+string(i.Reason)+")", goesOn, either("Look at "+pr+".", goOn)
	}

	room := 1 // for a second sentence of the note
	if where != "" {
		room = 0
	}
	if byHand(i) != nil {
		// Its lines follow, and say where the work is and what to do with it.
		do, where, room = "", "", 3
		i.Note = patchAdvice.ReplaceAllStringFunc(i.Note, func(s string) string {
			switch {
			case strings.HasPrefix(s, "Revoke"):
				return "Revoke that if it is real, and take it out of every commit before you push."
			case strings.HasPrefix(s, "To push"):
				return "Take it out of every commit before you push."
			}
			return ""
		})
	}
	said, more := noteSentences(i.Note)
	first := lead + "."
	switch {
	case len(said) == 0:
	case note == dropped:
		// Why work could not be saved is worth reading, wherever it is.
		more = more || len(said) > 1 || i.Reason == model.ParkUnsaved
		said = nil
	case note == goesOn:
		first, said = lead+": "+said[0], said[1:]
	default:
		first, said = said[0], said[1:]
		if c := first[0]; c >= 'a' && c <= 'z' {
			first = strings.ToUpper(first[:1]) + first[1:]
		}
	}
	if len(said) > room {
		said, more = said[:room], true
	}
	if len(i.WaitsFor) > 0 && pr != "" && i.Reason != model.ParkClosed && i.Reason != model.ParkTaken {
		do += " It may merge only after " + waitsText(i.WaitsFor) + "."
	}
	parts := append([]string{first}, said...)
	if more {
		parts = append(parts, moreToRead)
	}
	return strings.Join(strings.Fields(strings.Join(append(parts, do, where), " ")), " ")
}

// sentenceRunes is how much the report prints of one sentence of a note.
const sentenceRunes = 160

// noteSentences splits a note into sentences, and says whether it had to cut
// one that has no end.
func noteSentences(note string) (out []string, cut bool) {
	words := strings.Fields(Clean(note))
	for from, n := 0, 0; n < len(words); n++ {
		last := n == len(words)-1
		ends := strings.ContainsAny(words[n][len(words[n])-1:], ".!?")
		if !ends && !last {
			continue
		}
		s := strings.Join(words[from:n+1], " ")
		from = n + 1
		if !ends {
			s += "."
		}
		if r := []rune(s); len(r) > sentenceRunes {
			s, cut = string(r[:sentenceRunes]), true
			if at := strings.LastIndexByte(s, ' '); at > 0 {
				s = s[:at]
			}
			s += "…"
		}
		out = append(out, s)
	}
	return out, cut
}
