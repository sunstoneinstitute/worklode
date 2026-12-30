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

// fakeRunServer answers what `lode run` asks for, and keeps the bodies of the
// writes.
func fakeRunServer(t *testing.T) (starts, stops *[]string) {
	t.Helper()
	starts, stops = &[]string{}, &[]string{}
	run := model.Run{ID: 7, State: model.RunActive, AuthorizedBy: "ada", Limits: model.RunLimits{BudgetMicros: 40_000_000}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var out any
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/whoami":
			out = model.WhoAmI{ID: "ada"}
		case "GET /api/v1/runs/preview":
			out = model.RunPreview{Eligible: []model.Task{{ID: "COW-1", Title: "Do it"}}, Left: []model.RunLeftOut{}}
		case "GET /api/v1/runs":
			out = model.RunListResponse{Runs: []model.Run{run}}
		case "POST /api/v1/runs":
			*starts = append(*starts, string(body))
			out = run
		case "POST /api/v1/runs/7/stop":
			*stops = append(*stops, string(body))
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
	return starts, stops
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
	lode("started", "start", "--budget", "20", "--for", "2h", "--yes")
	if _, err := runLode(t, "run", "start", "--budget", "20", "--for", "2h", "--yes"); err == nil {
		t.Error("a second run started in the same project")
	}
	lode("by alice", "show")
	lode("active", "list", "--live")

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
