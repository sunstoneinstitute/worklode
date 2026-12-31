package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// fakeRunServer answers what `lode run` asks for. It keeps the bodies of the
// starts, and in more those of the stops and the queries of the previews.
func fakeRunServer(t *testing.T) (starts, more *[]string) {
	t.Helper()
	starts, more = &[]string{}, &[]string{}
	run := model.Run{ID: 7, State: model.RunActive, AuthorizedBy: "ada", Limits: model.RunLimits{BudgetMicros: 40_000_000}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var out any
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/whoami":
			out = model.WhoAmI{ID: "ada"}
		case "GET /api/v1/runs/preview":
			*more = append(*more, r.URL.RawQuery)
			out = model.RunPreview{Eligible: []model.Task{{ID: "COW-1", Title: "Do it"}}, Left: []model.RunLeftOut{}}
		case "GET /api/v1/runs":
			out = model.RunListResponse{Runs: []model.Run{run}}
		case "POST /api/v1/runs":
			*starts = append(*starts, string(body))
			started := run
			started.Limits.OnPlan = strings.Contains(string(body), `"on_plan":true`)
			out = started
		case "POST /api/v1/runs/7/stop":
			*more = append(*more, string(body))
			if run.State != model.RunEnded {
				run.State, run.EndReason, run.EndedAt = model.RunEnded, model.RunEndStopped, new(time.Now())
			}
			out = run
		case "GET /api/v1/runs/7":
			out = run
		case "GET /api/v1/runs/7/report":
			out = model.RunReport{Run: run}
		default:
			w.WriteHeader(http.StatusNotFound)
			out = model.ErrorResponse{Error: "no " + r.URL.Path}
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("LODE_SERVER", srv.URL)
	t.Setenv("LODE_TOKEN", "wl_test")
	t.Setenv("LODE_PROJECT", "cow")
	t.Setenv("HOME", t.TempDir())
	return starts, more
}

// lodeRun runs `lode run <args>` with stdin as the answer to a prompt.
func lodeRun(stdin io.Reader, args ...string) (stdout, stderr string, err error) {
	var out, errw bytes.Buffer
	root := newRootCmd()
	root.SetArgs(append([]string{"run"}, args...))
	root.SetIn(stdin)
	root.SetOut(&out)
	root.SetErr(&errw)
	err = root.Execute()
	return out.String(), errw.String(), err
}

func TestRunStartAsksFirst(t *testing.T) {
	starts, _ := fakeRunServer(t)
	args := []string{"start", "--project", "cow", "--budget", "40", "--for", "8h"}
	for answer, wantStart := range map[string]bool{"y\n": true, "yes\n": true, "\n": false, "n\n": false, "": false} {
		*starts = nil
		out, _, err := lodeRun(strings.NewReader(answer), args...)
		if started := len(*starts) == 1; started != wantStart || (err == nil) != wantStart {
			t.Errorf("answer %q: started %v, %v, want %v", answer, started, err, wantStart)
		}
		if !strings.Contains(out, "$40.00 in all, at most $10.00") || !strings.Contains(out, "ada, who starts it") ||
			!strings.Contains(out, "bug, chore, feature") {
			t.Errorf("the limits are not shown before asking:\n%s", out)
		}
	}

	// Nobody can answer on a pipe or a closed input, so nothing starts.
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close() //nolint:errcheck // read only
	*starts = nil
	if _, _, err := lodeRun(null, args...); err == nil || !strings.Contains(err.Error(), "--yes") || len(*starts) != 0 {
		t.Errorf("without a terminal: %v, %d starts", err, len(*starts))
	}
}

func TestRunStartSendsEveryLimit(t *testing.T) {
	starts, _ := fakeRunServer(t)
	before := time.Now()
	out, errw, err := lodeRun(strings.NewReader(""), "start", "--project", "cow", "--project", "hen", "--kind", "bug,chore",
		"--task", "COW-1", "--budget", "$12.50", "--task-budget", "0.75", "--for", "90m", "--agents", "2",
		"--restarts", "0", "--repairs", "4", "--merge", "--yes", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains((*starts)[0], "on_plan") || !strings.Contains(errw, "billed per token") {
		t.Errorf("nobody asked for a plan, and it sent %s and said\n%s", (*starts)[0], errw)
	}
	var in model.StartRunInput
	if err := json.Unmarshal([]byte((*starts)[0]), &in); err != nil {
		t.Fatal(err)
	}
	l := in.Limits
	if strings.Join(l.Projects, ",") != "cow,hen" || strings.Join(l.Kinds, ",") != "bug,chore" || strings.Join(l.Tasks, ",") != "COW-1" ||
		l.BudgetMicros != 12_500_000 || l.TaskMicros != 750_000 || l.MaxAgents != 2 || l.MaxRestarts != 0 || l.MaxRepairs != 4 ||
		!l.MayMerge || in.PolicyVersion == "" {
		t.Errorf("sent %+v", in)
	}
	if d := l.ExpiresAt.Sub(before); d < 89*time.Minute || d > 91*time.Minute {
		t.Errorf("expires in %s, want 90m", d)
	}
	var run model.Run
	if err := json.Unmarshal([]byte(out), &run); err != nil || run.ID != 7 {
		t.Errorf("--json printed more than the run: %v\n%s", err, out)
	}
	if !strings.Contains(errw, "$12.50 in all") {
		t.Errorf("the limits are not shown with --json:\n%s", errw)
	}
}

// TestRunStartOnPlan: who starts a run says that it draws on their plan, and is
// asked with those words. The server hears of it before the preview.
func TestRunStartOnPlan(t *testing.T) {
	starts, previews := fakeRunServer(t)
	for plan, want := range map[bool]string{true: "counted at list price on your Claude plan, not billed", false: "billed per token"} {
		*starts, *previews = nil, nil
		args := []string{"start", "--project", "cow", "--budget", "40", "--for", "8h"}
		if plan {
			args = append(args, "--on-plan")
		}
		out, errw, err := lodeRun(strings.NewReader("y\n"), args...)
		if err != nil || len(*starts) != 1 || strings.Contains((*starts)[0], `"on_plan":true`) != plan {
			t.Fatalf("on a plan %t: %v, it sent %v", plan, err, *starts)
		}
		if len(*previews) != 1 || strings.Contains((*previews)[0], "on_plan=true") != plan {
			t.Errorf("on a plan %t: it asked for the preview %v", plan, *previews)
		}
		if !strings.Contains(out, want) || !strings.Contains(errw, "Start this run, "+want+"? [y/N]") {
			t.Errorf("on a plan %t: it said\n%s\n%s", plan, out, errw)
		}
	}
}

func TestRunStartPreviewStartsNothing(t *testing.T) {
	starts, _ := fakeRunServer(t)
	out, _, err := lodeRun(strings.NewReader("y\n"), "start", "--project", "cow", "--budget", "3", "--for", "1h", "--preview")
	if err != nil || len(*starts) != 0 || !strings.Contains(out, "COW-1") || !strings.Contains(out, "at most $3.00 for one task") {
		t.Errorf("preview: %v, %d starts\n%s", err, len(*starts), out)
	}
	out, _, err = lodeRun(nil, "start", "--project", "cow", "--budget", "3", "--for", "1h", "--preview", "--json")
	var p model.RunPreview
	if err != nil || json.Unmarshal([]byte(out), &p) != nil || len(p.Eligible) != 1 {
		t.Errorf("preview --json: %v\n%s", err, out)
	}
}

func TestRunStartNeedsItsLimits(t *testing.T) {
	starts, _ := fakeRunServer(t)
	for _, args := range [][]string{
		{"--for", "8h"}, {"--budget", "40"}, {"--budget", "0", "--for", "8h"}, {"--budget", "-1", "--for", "8h"},
		{"--budget", "1e3", "--for", "8h"}, {"--budget", "0.0000001", "--for", "8h"}, {"--budget", "ten", "--for", "8h"},
		{"--budget", "99999999999999999999", "--for", "8h"}, {"--budget", "40", "--for", "0s"}, {"--budget", "40", "--for", "-1h"},
		{"--budget", "40", "--for", "8h", "--task-budget", "."}, {"--budget", "40", "--for", "8h", "--preview"},
	} {
		if _, _, err := lodeRun(nil, append([]string{"start", "--project", "cow", "--yes"}, args...)...); err == nil {
			t.Errorf("lode run start --yes %v succeeded", args)
		}
	}
	if len(*starts) != 0 {
		t.Errorf("%d runs started", len(*starts))
	}
}

func TestRunStopShowListReport(t *testing.T) {
	_, stops := fakeRunServer(t)
	out, _, err := lodeRun(nil, "stop", "7", "--note", "enough")
	if err != nil || len(*stops) != 1 || (*stops)[0] != `{"note":"enough"}` || !strings.Contains(out, "it was stopped") ||
		strings.Contains(out, "Nothing changed") {
		t.Errorf("stop: %v %v\n%s", err, *stops, out)
	}
	if out, _, err := lodeRun(nil, "stop", "7"); err != nil || !strings.Contains(out, "Nothing changed: run 7 ended") {
		t.Errorf("stop again: %v\n%s", err, out)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"show", "7"}, "run 7  ended"},
		{[]string{"list", "--project", "cow"}, "ended: stopped"},
		{[]string{"report", "7"}, "0 landed, 0 need you, $0.00 of $40.00 spent."},
		{[]string{"report", "7", "--json"}, `"needs_you"`},
		{[]string{"show", "7", "--json"}, `"end_reason":"stopped"`},
		{[]string{"list", "--project", "cow", "--json"}, `"runs"`},
	} {
		if out, _, err := lodeRun(nil, tc.args...); err != nil || !strings.Contains(out, tc.want) {
			t.Errorf("lode run %v: %v, want %q in:\n%s", tc.args, err, tc.want, out)
		}
	}
	if _, _, err := lodeRun(nil, "show", "seven"); err == nil || !strings.Contains(err.Error(), "lode run list") {
		t.Errorf("show of no number: %v", err)
	}
}

// TestRunCommandsAgainstTheAPI drives a run's life through the commands and
// the real server: every default comes from the current project.
func TestRunCommandsAgainstTheAPI(t *testing.T) {
	st, c := lifecycleTestServer(t)
	setupProject(t, c)
	if err := st.AddRepo(t.Context(), "proj", "acme/app"); err != nil {
		t.Fatal(err)
	}
	setupRepoConfig(t, "proj")
	ready := addTask(t, "--title", "Mend the pump", "--kind", "bug")
	addTask(t, "--title", "Look into pumps", "--kind", "spike")

	lode := func(want string, args ...string) string {
		t.Helper()
		out, err := runLode(t, append([]string{"run"}, args...)...)
		if err != nil || !strings.Contains(out, want) {
			t.Fatalf("lode run %v: %v, want %q in:\n%s", args, err, want, out)
		}
		return out
	}
	lode("Mend the pump", "start", "--budget", "20", "--for", "2h", "--preview")
	lode("the run does not take tasks of its kind", "start", "--budget", "20", "--for", "2h", "--preview")
	lode("only "+ready.ID, "start", "--budget", "20", "--for", "2h", "--task", ready.ID, "--preview")
	if _, err := runLode(t, "run", "show"); err == nil || !strings.Contains(err.Error(), "has had no run") {
		t.Errorf("show before any run: %v", err)
	}
	lode("billed per token. It does nothing until", "start", "--budget", "20", "--for", "2h", "--yes")
	// Nobody has taken it up, so the next one takes its place.
	lode("It takes the place of run 1, which alice started at ", "start", "--budget", "20", "--for", "2h", "--on-plan", "--yes")
	lode("none yet: it waits for a night machine that is signed in to the Claude plan of alice", "show")
	lode("ended: replaced", "list")
	lode("It takes the place of run 2, ", "start", "--budget", "20", "--for", "2h", "--yes")
	lode("by alice", "show")
	lode("active", "list", "--live")
	// Somebody else cannot do that to a run that has only just started.
	if err := st.CreateActor(t.Context(), "ben", "human", "Ben", false); err != nil {
		t.Fatal(err)
	}
	bens, err := st.CreateToken(t.Context(), "ben", "test token", nil)
	if err != nil {
		t.Fatal(err)
	}
	alices := os.Getenv("LODE_TOKEN")
	t.Setenv("LODE_TOKEN", bens)
	out, err := runLode(t, "run", "start", "--budget", "20", "--for", "2h", "--yes")
	if err == nil || !strings.Contains(err.Error(), "run 3 waits for a night machine, and alice started it only") || !strings.Contains(out, "only alice can start another in its place") {
		t.Errorf("ben starts one in its place: %v\n%s", err, out)
	}
	t.Setenv("LODE_TOKEN", alices)

	runs, _, err := c.ListRuns(t.Context(), model.RunListParams{Live: true})
	if err != nil || len(runs.Runs) != 1 {
		t.Fatalf("live runs: %+v, %v", runs, err)
	}
	id := runs.Runs[0].ID
	r, err := c.RunnerBeat(t.Context(), id, model.RunnerInput{Runner: "r1"})
	if err != nil {
		t.Fatal(err)
	}
	n, err := c.NextAttempt(t.Context(), id, model.NextAttemptInput{Epoch: r.Epoch, RequestID: "a"})
	if err != nil || n.Attempt == nil || n.Attempt.Task != ready.ID {
		t.Fatalf("next = %+v, %v, want %s", n, err, ready.ID)
	}
	lode("1 task still under way: "+ready.ID, "report")
	if _, err := runLode(t, "run", "start", "--budget", "20", "--for", "2h", "--yes"); err == nil || !strings.Contains(err.Error(), "still under way") {
		t.Errorf("a second run started beside one that is driven: %v", err)
	}

	// The runner ends the run for lack of money while the agent still works. A
	// person's stop reaches it without naming the run.
	if _, err := c.EndRun(t.Context(), id, model.EndRunInput{Epoch: r.Epoch, Reason: model.RunEndBudget}); err != nil {
		t.Fatal(err)
	}
	lode("its money was gone", "show")
	if out := lode("the work of 1 task", "stop", "--note", "enough"); !strings.Contains(out, "it was stopped") || strings.Contains(out, "Nothing changed") {
		t.Errorf("stop of the ended run:\n%s", out)
	}
	lode("Nothing changed", "stop")
	lode("enough", "show")
	lode("it was stopped", "report")

	if _, err := c.ReportAgent(t.Context(), id, n.Agent.ID, model.ReportAgentInput{Epoch: r.Epoch, Outcome: model.AgentKilled}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.UpdateAttempt(t.Context(), id, n.Attempt.ID, model.UpdateAttemptInput{Epoch: r.Epoch,
		State: new(model.AttemptParked), ParkReason: new(model.ParkStopped)}); err != nil {
		t.Fatal(err)
	}
	if _, err := runLode(t, "run", "stop"); err == nil || !strings.Contains(err.Error(), "no run is under way") {
		t.Errorf("stop with nothing left: %v", err)
	}
	lode("None of its work is under way", "stop", fmt.Sprint(id))
}
