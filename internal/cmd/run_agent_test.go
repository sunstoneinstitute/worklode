package cmd

import (
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestAgentOfARunWorksWithLode gives the command line the token that an agent
// of an unattended run gets. The commands it is told to use work, and reach
// what its task names in another project and nothing else there.
func TestAgentOfARunWorksWithLode(t *testing.T) {
	st, c := lifecycleTestServer(t)
	setupProject(t, c)
	ctx := t.Context()
	fail := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	fail(st.AddRepo(ctx, "proj", "acme/proj"))
	_, _, err := c.CreateProject(ctx, model.CreateProjectInput{ID: "far", Name: "Far", Key: "FAR"})
	fail(err)
	spec := func(project, slug string) {
		t.Helper()
		_, _, err := c.CreateDoc(ctx, model.CreateDocInput{Project: project, Kind: "spec", Slug: slug,
			Body: model.Markdown("---\nstatus: draft\n---\n\n# " + slug + "\n\n## 1. Scope {#sec-1}\n\nScope of " + slug + ".\n")})
		fail(err)
	}
	spec("proj", "near-spec")
	spec("far", "named-spec")
	spec("far", "other-spec")
	task, _, err := c.CreateTask(ctx, model.CreateTaskInput{Project: "proj", Title: "Fix the thing", Priority: "high", Kind: "feature",
		Body: "As FAR-SPEC-1 and FAR-REQ-1 say.\n"})
	fail(err)

	fail(st.CreateActor(ctx, "bot", "agent", "Bot", false))
	token, err := st.CreateToken(ctx, "bot", "runner", nil)
	fail(err)
	bot := cli.NewClient(cli.Config{ServerURL: c.ServerURL(), Token: token})
	run, _, err := c.StartRun(ctx, model.StartRunInput{PolicyVersion: "1", Limits: model.RunLimits{Projects: []string{"proj"}, MaxAgents: 1,
		BudgetMicros: 60_000_000, TaskMicros: 10_000_000, ExpiresAt: time.Now().Add(time.Hour)}})
	fail(err)
	run, err = bot.RunnerBeat(ctx, run.ID, model.RunnerInput{Runner: "r1"})
	fail(err)
	next, err := bot.NextAttempt(ctx, run.ID, model.NextAttemptInput{Epoch: run.Epoch, RequestID: "1"})
	fail(err)

	t.Setenv("LODE_TOKEN", next.TaskToken)
	root := initGitRepo(t)
	gitIn(t, root, "remote", "add", "origin", "https://github.com/acme/proj.git")
	t.Chdir(root)
	works := func(want string, args ...string) {
		t.Helper()
		if out, err := runLode(t, args...); err != nil || !strings.Contains(out, want) {
			t.Errorf("lode %s: %v, %s; want %q", strings.Join(args, " "), err, out, want)
		}
	}
	works(`"claimed":true`, "work", "next", task.ID, "--json")
	works("As FAR-SPEC-1", "task", "brief", task.ID)
	works("As FAR-SPEC-1", "show", task.ID)
	works("Scope of near-spec", "show", "PROJ-SPEC-1", "--inline")
	works("Scope of near-spec", "show", "PROJ-REQ-1", "--inline")
	works("1 rules", "show", "PROJ-REQ-1", "--closure")
	works("Scope of named-spec", "show", "FAR-SPEC-1", "--inline")
	works("Scope of named-spec", "show", "FAR-SPEC-1#sec-1")
	works("Scope of named-spec", "show", "FAR-REQ-1", "--inline")
	works("PROJ-REQ-1", "rule", "list")
	works("PROJ-REQ-1", "rule", "list", "--doc", "PROJ-SPEC-1")
	works("near-spec", "doc", "list")
	works("", "search", "scope")
	works("", "skill", "list")
	works("PROJ-2", "task", "add", "--title", "Look again", "--draft", "--follow-up-to", task.ID, "--kind", "chore", "--priority", "low")

	for _, args := range [][]string{{"show", "FAR-SPEC-2"}, {"show", "FAR-REQ-2"}, {"rule", "list", "--project", "far"},
		{"search", "scope", "--project", "far"}} {
		if out, _ := runLode(t, args...); strings.Contains(out, "other-spec") {
			t.Errorf("lode %s = %s, want nothing of the other project", strings.Join(args, " "), out)
		}
	}
}

// TestReportSaysHowToSendATaskBack does what the report of a run says about a
// task that it left with a pull request: naming it is enough, unless a person
// closed the pull request.
func TestReportSaysHowToSendATaskBack(t *testing.T) {
	for _, tc := range []struct {
		reason model.ParkReason
		says   string
		steps  []string // before the next run takes the task by name
	}{
		{model.ParkCrashed, "or name the task in the next run (--task <task>)", nil},
		{model.ParkClosed, "Abandon the task; to start again, correct and reopen it, and name it in the next run.", []string{"abandon", "reopen"}},
	} {
		t.Run(string(tc.reason), func(t *testing.T) {
			st, c := lifecycleTestServer(t)
			setupProject(t, c)
			ctx := t.Context()
			fail := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			fail(st.AddRepo(ctx, "proj", "acme/proj"))
			task, _, err := c.CreateTask(ctx, model.CreateTaskInput{Project: "proj", Title: "Fix the thing", Priority: "high", Kind: "feature"})
			fail(err)
			fail(st.CreateActor(ctx, "bot", "agent", "Bot", false))
			token, err := st.CreateToken(ctx, "bot", "runner", nil)
			fail(err)
			bot := cli.NewClient(cli.Config{ServerURL: c.ServerURL(), Token: token})
			run, _, err := c.StartRun(ctx, model.StartRunInput{PolicyVersion: "1", Limits: model.RunLimits{Projects: []string{"proj"}, MaxAgents: 1,
				BudgetMicros: 60_000_000, TaskMicros: 10_000_000, ExpiresAt: time.Now().Add(time.Hour)}})
			fail(err)
			run, err = bot.RunnerBeat(ctx, run.ID, model.RunnerInput{Runner: "r1"})
			fail(err)
			next, err := bot.NextAttempt(ctx, run.ID, model.NextAttemptInput{Epoch: run.Epoch, RequestID: "1"})
			fail(err)
			_, err = bot.ReportAgent(ctx, run.ID, next.Agent.ID, model.ReportAgentInput{Epoch: run.Epoch, SpentMicros: 1, Outcome: model.AgentCrashed})
			fail(err)
			_, err = bot.UpdateAttempt(ctx, run.ID, next.Attempt.ID, model.UpdateAttemptInput{Epoch: run.Epoch, State: new(model.AttemptParked),
				ParkReason: &tc.reason, HeadSHA: new("abc"), PRNumber: new(int64(2))})
			fail(err)

			root := initGitRepo(t)
			gitIn(t, root, "remote", "add", "origin", "https://github.com/acme/proj.git")
			t.Chdir(root)
			report, err := runLode(t, "run", "report")
			fail(err)
			if !strings.Contains(report, tc.says) {
				t.Errorf("the report does not say %q:\n%s", tc.says, report)
			}
			takes := func() bool {
				t.Helper()
				out, err := runLode(t, "run", "start", "--budget", "20", "--for", "2h", "--task", task.ID, "--preview")
				fail(err)
				return strings.Contains(out, "It can take 1 task now")
			}
			if len(tc.steps) > 0 && takes() {
				t.Error("the next run takes the task without these steps, so the report should not ask for them")
			}
			for _, step := range tc.steps {
				_, err := runLode(t, "task", step, task.ID)
				fail(err)
			}
			if !takes() {
				t.Error("the next run does not take the task after what the report says")
			}
		})
	}
}
