package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func renderRun(render func(w io.Writer)) string {
	var b strings.Builder
	render(&b)
	return b.String()
}

func wantAll(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in:\n%s", w, got)
		}
	}
}

func testRun() model.Run {
	started := time.Date(2026, 7, 19, 22, 0, 0, 0, time.UTC)
	ended := started.Add(8 * time.Hour)
	return model.Run{
		ID: 12, State: model.RunEnded, CreatedAt: started, EndedAt: &ended, EndReason: model.RunEndExpired,
		AuthorizedBy: "ada", SpentMicros: 41_204_000,
		Limits: model.RunLimits{Projects: []string{"worklode"}, Kinds: []string{"bug", "chore"}, MaxAgents: 3,
			BudgetMicros: 60_000_000, TaskMicros: 10_000_000, ExpiresAt: ended, MaxRestarts: 1, MaxRepairs: 2},
	}
}

func reportItems(n int, reason model.ParkReason) (out []model.RunReportItem) {
	for i := range n {
		out = append(out, model.RunReportItem{Task: fmt.Sprintf("WL-%d", i+1), Title: "Fix the thing", Reason: reason,
			State: model.AttemptParked, Repo: "sunstone/worklode", PRNumber: int64(100 + i), SpentMicros: 1_500_000})
	}
	return out
}

func TestRunReportRender(t *testing.T) {
	t.Parallel()
	rep := model.RunReport{Run: testRun(), Landed: reportItems(9, ""), LeftOver: 4,
		NeedsYou: []model.RunReportItem{
			{Task: "WL-50", Title: "Change a table", Reason: model.ParkReview, Repo: "sunstone/worklode", PRNumber: 7, Note: "It adds a\nmigration."},
			{Task: "WL-51", Title: "Which colour", Reason: model.ParkBlocked, Note: "The task names no colour"},
			{Task: "WL-52", Title: "Cut short", Reason: model.ParkStopped},
			{Task: "WL-53", Title: "Cut short with a pull request", Reason: model.ParkStopped, Repo: "sunstone/worklode", PRNumber: 8},
		}}
	got := renderRun(func(w io.Writer) { RunReportRender(w, rep) })
	lines := strings.Split(strings.TrimRight(got, "\n"), "\n")
	if want := "9 landed, 3 need you, $41.20 of $60.00 spent."; lines[0] != want {
		t.Errorf("first line = %q, want %q", lines[0], want)
	}
	if len(lines) > reportHeight {
		t.Errorf("%d lines, want at most %d:\n%s", len(lines), reportHeight, got)
	}
	wantAll(t, got,
		"its time was up",
		"The change is done and needs your review. It adds a migration. Read #7 and merge it.",
		"Its agent could not go on. The task names no colour. Answer in the task, then name it in the next run (--task WL-51).",
		"The run ended before it was finished. Look at #8.",
		"1 task not finished; the next run goes on with what was saved: WL-52.",
		"4 tasks ready that the run did not get to.")
	if a, b := strings.Index(got, "Needs you"), strings.Index(got, "Landed\n"); a < 0 || b < a {
		t.Errorf("what needs the person must come first:\n%s", got)
	}
	if strings.Contains(got, "WARNING") {
		t.Errorf("a warning without a reason:\n%s", got)
	}

	// A long night: the landed list gives way, what needs the person does not.
	rep.Landed = reportItems(40, "")
	rep.NeedsYou = reportItems(6, model.ParkChecks)
	got = renderRun(func(w io.Writer) { RunReportRender(w, rep) })
	if n := strings.Count(got, "\n"); n > reportHeight {
		t.Errorf("%d lines, want at most %d:\n%s", n, reportHeight, got)
	}
	if n := strings.Count(got, "Checks still fail"); n != 6 {
		t.Errorf("%d of 6 tasks that need the person are listed", n)
	}
	wantAll(t, got, "40 landed, 6 need you", "more\n")

	// A quiet one, still going on, with a broken meter.
	r := testRun()
	r.State, r.EndedAt, r.ReservedMicros, r.OverspentMicros = model.RunActive, nil, 10_000_000, 250_000
	got = renderRun(func(w io.Writer) {
		RunReportRender(w, model.RunReport{Run: r, NeedsYou: reportItems(1, model.ParkReview), Underway: reportItems(2, "")})
	})
	wantAll(t, got, "0 landed, 1 needs you, $41.20 of $60.00 spent, $10.00 held for running agents.",
		"Run 12: active, until", "WARNING: agents spent $0.25 more", "2 tasks still under way: WL-1, WL-2.")
	if strings.Contains(got, "Landed\n") {
		t.Errorf("an empty list is printed:\n%s", got)
	}
}

// TestUnconfirmedSpend: what a dead runner's agents may have cost is told
// apart from what they did cost.
func TestUnconfirmedSpend(t *testing.T) {
	t.Parallel()
	r := testRun()
	r.SpentMicros, r.UnconfirmedMicros = 12_000_000, 9_200_000
	r.Attempts = []model.RunAttempt{{Task: "WL-1", State: model.AttemptParked, SpentMicros: 12_000_000, UnconfirmedMicros: 9_200_000}}
	item := reportItems(1, model.ParkCrashed)
	item[0].SpentMicros, item[0].UnconfirmedMicros = 12_000_000, 9_200_000
	const money = "$2.80 of $60.00 spent, and up to $9.20 more that nobody could confirm"
	got := renderRun(func(w io.Writer) { RunReportRender(w, model.RunReport{Run: r, NeedsYou: item}) })
	wantAll(t, got, "1 needs you, "+money+".\n", "(up to $12.00")
	got = renderRun(func(w io.Writer) { RunRender(w, r) })
	wantAll(t, got, money+"\n", "up to $12.00")
	wantAll(t, renderRun(func(w io.Writer) { RunTable(w, []model.Run{r}) }), "up to $12.00")
}

// TestParkedAdvice: every reason has words of its own.
func TestParkedAdvice(t *testing.T) {
	t.Parallel()
	seen := map[string]model.ParkReason{}
	for _, r := range []model.ParkReason{model.ParkReview, model.ParkMergeOff, model.ParkChecks, model.ParkConflict,
		model.ParkCrashed, model.ParkTaskBudget, model.ParkBudget, model.ParkBlocked, model.ParkClosed, model.ParkTaken,
		model.ParkDeploy, model.ParkNoChange, model.ParkOutage} {
		got := parkedAdvice(model.RunReportItem{Task: "WL-1", Reason: r, PRNumber: 3, SavedAt: "saved/x"})
		if strings.Contains(got, "left it to you") {
			t.Errorf("%s has no advice", r)
		}
		if other, ok := seen[got]; ok {
			t.Errorf("%s and %s read the same", r, other)
		}
		seen[got] = r
	}
	// It sends nobody to a pull request that does not exist, and has nobody merge
	// one that is not all of the change.
	for _, tc := range []struct {
		pr         int64
		saved, end string
	}{
		{3, "", "Read #3 and merge it."},
		{3, "x.bundle", "Read #3, and what is in x.bundle, before you merge."},
		{0, "x.bundle", "It is in x.bundle."},
	} {
		got := parkedAdvice(model.RunReportItem{Task: "WL-1", Reason: model.ParkReview, PRNumber: tc.pr, SavedAt: tc.saved, Note: "It says why."})
		if want := "The change is done and needs your review. It says why. " + tc.end; got != want {
			t.Errorf("got  %q\nwant %q", got, want)
		}
	}
	for _, r := range []model.ParkReason{model.ParkMergeOff, model.ParkChecks, model.ParkConflict, model.ParkOutage, model.ParkStopped} {
		if got := parkedAdvice(model.RunReportItem{Task: "WL-1", Reason: r, SavedAt: "x.bundle"}); strings.Contains(got, "pull request") || !strings.Contains(got, "x.bundle") {
			t.Errorf("%s: %q", r, got)
		}
	}
	if got := parkedAdvice(model.RunReportItem{Reason: "new-one"}); !strings.Contains(got, "new-one") {
		t.Errorf("an unknown reason is hidden: %q", got)
	}
}

// TestRunPlanRender covers what WL-REQ-1346 wants a person to see first.
func TestRunPlanRender(t *testing.T) {
	t.Parallel()
	l := testRun().Limits
	p := model.RunPreview{}
	for i := range 12 {
		p.Eligible = append(p.Eligible, model.Task{ID: fmt.Sprintf("WL-%d", i), Title: "Do it", Kind: "bug"})
		p.Left = append(p.Left, model.RunLeftOut{Task: fmt.Sprintf("WL-9%d", i), Reason: "only a person may do it"})
	}
	p.Left = append(p.Left, model.RunLeftOut{Task: "WL-5", Reason: "it is blocked"})
	got := renderRun(func(w io.Writer) { RunPlanRender(w, l, p, "ada") })
	wantAll(t, got, LocalTime(l.ExpiresAt), "worklode", "bug, chore", "3 at a time", "$60.00 in all, at most $10.00 for one task",
		"1 restart after a crash and 2 repairs of failed checks", "lode run stop",
		"no: every change waits for you", "migrations", "releases to production", "ada, who starts it",
		"It can take 12 tasks now", "and 2 more\n", "leaves out 13 tasks", "only a person may do it: WL-90, WL-91, WL-92, WL-93, WL-94, WL-95 and 6 more")
	l.MayMerge, l.Tasks = true, []string{"WL-7", "WL-8"}
	got = renderRun(func(w io.Writer) { RunPlanRender(w, l, model.RunPreview{}, "ada") })
	wantAll(t, got, "only WL-7, WL-8", "yes, a change that passes its checks and needs no review", "no task it could take now")
}

func TestRunRenderAndTable(t *testing.T) {
	t.Parallel()
	r := testRun()
	r.EndReason, r.EndNote = model.RunEndStopped, "enough"
	r.Attempts = []model.RunAttempt{
		{Task: "WL-1", TaskTitle: "One", State: model.AttemptLanded, PRNumber: 4, SpentMicros: 2_000_000, Agents: make([]model.RunAgent, 2)},
		{Task: "WL-2", TaskTitle: "Two", State: model.AttemptParked, ParkReason: model.ParkCrashed, Note: "It ran out of memory.", SavedAt: "saved/2"},
	}
	got := renderRun(func(w io.Writer) { RunRender(w, r) })
	wantAll(t, got, "run 12  ended", "it was stopped", "enough", "none yet", "$41.20 of $60.00 spent", "#4", "parked: crashed",
		"WL-2: It ran out of memory. Its work is in saved/2.")
	got = renderRun(func(w io.Writer) { RunTable(w, []model.Run{r}) })
	wantAll(t, got, "RUN", "ended: stopped", "$60.00", "ada")
	got = renderRun(func(w io.Writer) { RunStoppedRender(w, r, true) })
	wantAll(t, got, "run 12 ended", "2 tasks", "lode run report 12")
	if strings.Contains(got, "Nothing changed") {
		t.Errorf("a stop that counted says nothing changed:\n%s", got)
	}
	got = renderRun(func(w io.Writer) { RunStoppedRender(w, r, false) })
	wantAll(t, got, "Nothing changed: run 12 ended", "it was stopped", "2 tasks")
	r.EndReason = model.RunEndExpired
	for i := range r.Attempts {
		r.Attempts[i].EndedAt = new(time.Now())
	}
	got = renderRun(func(w io.Writer) { RunStoppedRender(w, r, false) })
	wantAll(t, got, "Nothing changed: run 12 ended", "its time was up", "None of its work is under way any more.")
}

// TestRunClientPaths pins the request each call of a runner makes.
func TestRunClientPaths(t *testing.T) {
	t.Parallel()
	var got, body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got, body = r.Method+" "+r.URL.RequestURI(), string(b)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 5, "epoch": 2, "reason": "budget"})
	}))
	defer srv.Close()
	c := NewClient(Config{ServerURL: srv.URL, Token: "wl_test"})
	ctx := context.Background()
	for _, tc := range []struct {
		want, body string
		call       func() error
	}{
		{"GET /api/v1/runs/1", "", func() error { _, err := c.Run(ctx, 1); return err }},
		{"POST /api/v1/runs/1/runner", `"epoch":2`, func() error {
			r, err := c.RunnerBeat(ctx, 1, model.RunnerInput{Runner: "a", Epoch: 2})
			if r.Epoch != 2 {
				t.Errorf("run = %+v", r)
			}
			return err
		}},
		{"POST /api/v1/runs/1/attempts", `"request_id":"x"`, func() error {
			n, err := c.NextAttempt(ctx, 1, model.NextAttemptInput{RequestID: "x"})
			if n.Reason != model.NoAttemptBudget {
				t.Errorf("next = %+v", n)
			}
			return err
		}},
		{"POST /api/v1/runs/1/attempts/2/agents", `"purpose":"repair"`, func() error {
			_, err := c.StartAgent(ctx, 1, 2, model.StartAgentInput{Purpose: model.AgentRepair})
			return err
		}},
		{"PATCH /api/v1/runs/1/agents/3", `"spent_micros":9`, func() error {
			_, err := c.ReportAgent(ctx, 1, 3, model.ReportAgentInput{SpentMicros: 9})
			return err
		}},
		{"PATCH /api/v1/runs/1/attempts/2", `"note":"n"`, func() error {
			_, err := c.UpdateAttempt(ctx, 1, 2, model.UpdateAttemptInput{Note: new("n")})
			return err
		}},
		{"POST /api/v1/runs/1/stop", `"reason":"idle"`, func() error {
			_, err := c.EndRun(ctx, 1, model.EndRunInput{Reason: model.RunEndIdle})
			return err
		}},
		{"GET /api/v1/runs?live=true&project=p", "", func() error {
			_, _, err := c.ListRuns(ctx, model.RunListParams{Project: "p", Live: true})
			return err
		}},
		{"GET /api/v1/runs/preview?kind=bug&kind=chore&project=p&task=WL-1", "", func() error {
			_, _, err := c.PreviewRun(ctx, model.RunPreviewParams{Projects: []string{"p"}, Kinds: []string{"bug", "chore"}, Tasks: []string{"WL-1"}})
			return err
		}},
		{"GET /api/v1/runs/1/report", "", func() error { _, _, err := c.RunReport(ctx, 1); return err }},
		{"GET /api/v1/model-prices", "", func() error { _, err := c.ModelPrices(ctx); return err }},
	} {
		if err := tc.call(); err != nil {
			t.Errorf("%s: %v", tc.want, err)
		}
		if got != tc.want || !strings.Contains(body, tc.body) {
			t.Errorf("request = %s %s, want %s with %s", got, body, tc.want, tc.body)
		}
	}
}
