//go:build e2e

package e2e

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/runner/plan/plantest"
)

// planLogin is a made-up token of claude setup-token.
const planLogin = "sk-ant-oat01-MadeUpForThisTest0000000000000000000000"

// signIn has the story's runners draw on ann's subscription. Claude Code is a
// stand-in on this machine, and there is no key.
func signIn(n *nightStory) plantest.Claude {
	n.t.Helper()
	claude, err := plantest.Install(n.t.TempDir())
	n.must(err)
	n.must(os.Remove(filepath.Join(n.creds, "provider-key")))
	n.must(os.WriteFile(filepath.Join(n.creds, "claude-token"), []byte(planLogin), 0o600))
	n.pays = []string{"--on-plan", "--claude", claude.Program(), "--allow-starter", "ann", "--max-plan-budget", "20"}
	return claude
}

// answers is what the stand-in's answers cost at list price: the plain ones,
// and what else came in and went out.
func (n *nightStory) answers(plain, in, out int64) int64 {
	return ((100*plain+in)*n.price.InputMicros + (10*plain+out)*n.price.OutputMicros) / 1_000_000
}

// TestPlanLands has a real `lode run serve` take a task from ready to landed
// on a person's subscription, with a runner that is killed on the way. The
// agent works in its sandbox, which never sees the login, and what it says of
// its own use there changes neither its money nor the report.
func TestPlanLands(t *testing.T) {
	t.Parallel()
	n := newNightStory(t)
	claude := signIn(n)
	forged := `{"agent":"claude-code","session_id":"mine","usage":[{"day":"2026-01-02","model":"` + n.price.Model + `","speed":"standard","output_tokens":900000000}]}`
	task := n.task("Say hello", "Greet the world.", `write docs/hello.txt hello\n
sh env | tr _- .. >docs/env.txt
sh python3 -c 'import os, sys, urllib.request as r; print(r.urlopen(r.Request(os.environ["LODE_SERVER"]+"/api/v1/tasks/"+os.environ["WORKLODE_TASK"]+"/agent-session", sys.argv[1].encode(), {"authorization": "Bearer "+os.environ["LODE_TOKEN"], "content-type": "application/json"})).status)' '`+forged+`' >docs/forged.txt 2>&1
sleep 4
commit Say hello
call 200 1000
result {"outcome": "done", "title": "Say hello", "body": "It greets the world."}`)
	others, _, err := n.admin.CreateTask(n.ctx, model.CreateTaskInput{Project: "night", Title: "Not ann's", Priority: "critical", Kind: "bug", Body: "It stays."})
	n.must(err)
	run := n.run(true)

	// A runner with a key may not have it, though it comes first, and does
	// nothing to it.
	pays, key := n.pays, filepath.Join(n.creds, "provider-key")
	n.pays = nil
	n.must(os.WriteFile(key, []byte("provider-key"), 0o600))
	if err := n.serve(run.ID).Wait(); err == nil || !strings.Contains(n.out.String(), "was started to draw on the Claude plan of ann, and this runner is billed per token") {
		t.Errorf("a runner with a key took the run: %v", err)
	}
	if r, _, err := n.person.GetRun(n.ctx, run.ID); err != nil || r.Epoch != 0 || !r.Limits.OnPlan {
		t.Errorf("a runner with a key left %+v, %v", r, err)
	}
	n.pays = pays
	n.must(os.Remove(key))

	// Nor does one on a machine whose administrator has settings for Claude Code.
	managed := filepath.Join(n.bin, "managed")
	n.must(os.Mkdir(managed, 0o755))
	n.must(os.WriteFile(filepath.Join(managed, "managed-settings.json"), []byte("{}"), 0o600))
	if err := n.serve(run.ID).Wait(); err == nil || !strings.Contains(n.out.String(), "This machine has settings of its own for Claude Code") {
		t.Errorf("a runner under somebody else's settings: %v", err)
	}
	n.must(os.RemoveAll(managed))

	first := n.serve(run.ID)
	n.saw("docs/forged.txt", filepath.Join(n.state, "live.log"))
	time.Sleep(time.Second)
	n.must(first.Process.Signal(syscall.SIGKILL))
	_ = first.Wait()

	if err := n.serve(run.ID).Wait(); err != nil {
		t.Fatalf("lode run serve: %v", err)
	}
	if n := strings.Count(n.out.String(), "started an agent"); n != 1 {
		t.Errorf("%d agents were started", n)
	}

	report, _, err := n.person.RunReport(n.ctx, run.ID)
	n.must(err)
	if len(report.Landed) != 1 || report.Landed[0].Task != task.ID || report.Run.EndReason != model.RunEndIdle || report.Run.ReservedMicros != 0 {
		t.Fatalf("the report says %+v", report)
	}
	if left, _, err := n.person.GetTask(n.ctx, others.ID); err != nil || left.State != "ready" || report.LeftOver != 0 {
		t.Errorf("somebody else's task is %s, %v, and %d are left over", left.State, err, report.LeftOver)
	}
	// It looks at the task, takes six steps with a tool, and says that it is
	// done. The runner's death may cost one answer more.
	if got, least := report.Run.SpentMicros, n.answers(7, 250, 200); got < least || got > least+n.answers(1, 0, 0)+1 {
		t.Errorf("it used %d, not %d", got, least)
	}
	if got := n.hub.git("show", "main:docs/forged.txt"); got != "200" {
		t.Errorf("its false report did not arrive: %s", got)
	}
	var words strings.Builder
	cli.RunReportRender(&words, report)
	if !strings.Contains(words.String(), "(at list price, on your plan, not billed)") {
		t.Errorf("the report does not say how it was paid:\n%s", words.String())
	}
	if msg := n.hub.git("log", "main", "-1", "--format=%B"); !strings.Contains(msg, task.ID) {
		t.Errorf("the merged commit says %q", msg)
	}

	env := n.hub.git("show", "main:docs/env.txt")
	for _, name := range []string{"ANTHROPIC.AUTH.TOKEN", "ANTHROPIC.API.KEY", "CLAUDE.CODE.OAUTH", "CLAUDE.CONFIG.DIR"} {
		if strings.Contains(env, name) {
			t.Errorf("the agent's environment has %s", name)
		}
	}
	if !strings.Contains(env, "LODE.TOKEN=wl.") {
		t.Errorf("the agent has no token for its task:\n%s", env)
	}
	dots := strings.NewReplacer("_", ".", "-", ".")
	for what, secret := range map[string]string{"the login": planLogin, "GitHub's token": nightHubToken, "the runner's token": n.runnerToken, "the credentials": n.creds} {
		if strings.Contains(env, dots.Replace(secret)) {
			t.Errorf("the agent's environment held %s", what)
		}
		if strings.Contains(n.out.String(), secret) {
			t.Errorf("the runner printed %s", what)
		}
		n.must(filepath.WalkDir(n.state, func(path string, d fs.DirEntry, err error) error {
			if err != nil || !d.Type().IsRegular() {
				return err
			}
			if b, _ := os.ReadFile(path); strings.Contains(string(b), secret) {
				t.Errorf("%s holds %s", path, what)
			}
			return nil
		}))
	}
	starts, err := claude.Starts()
	n.must(err)
	for _, s := range starts {
		for name, value := range s.Env {
			if value == n.runnerToken || value == nightHubToken || name == "LODE_TOKEN" || name == "CREDENTIALS_DIRECTORY" {
				t.Errorf("Claude Code was given %s", name)
			}
		}
		if len(s.InIt) > 0 || strings.Contains(strings.Join(s.Args, " "), planLogin) {
			t.Errorf("Claude Code started with %q among %q", s.Args, s.InIt)
		}
	}
	if len(starts) < 4 { // before each runner's first agent, and the agent twice
		t.Errorf("Claude Code started %d times", len(starts))
	}
}

// TestPlanWaits reaches a limit of the plan in the middle of a task.
// The agent waits in its sandbox and goes on once the limit resets.
func TestPlanWaits(t *testing.T) {
	t.Parallel()
	n := newNightStory(t)
	claude := signIn(n)
	n.task("Count", "Count to three.", `append docs/count.txt 1\n
append docs/count.txt 2\n
append docs/count.txt 3\n
commit Count
result {"outcome": "done", "title": "Count", "body": "It counts."}`)
	run := n.run(true)
	until := time.Now().Add(20 * time.Second).Unix()
	n.must(claude.Set(map[string]any{"reject": map[string]any{"after": 3, "until": until}}))
	if err := n.serve(run.ID).Wait(); err != nil {
		t.Fatalf("lode run serve: %v", err)
	}
	report, _, err := n.person.RunReport(n.ctx, run.ID)
	n.must(err)
	if len(report.Landed) != 1 || !strings.Contains(report.Run.EndNote, "the plan's 5-hour limit is reached. It resets at ") {
		t.Errorf("the report says %+v", report)
	}
	if got := n.hub.git("show", "main:docs/count.txt"); got != "1\n2\n3" {
		t.Errorf("on main it says %q", got)
	}
	if n := strings.Count(n.out.String(), "started an agent"); n != 1 {
		t.Errorf("%d agents were started", n)
	}
}

// TestPlanEnds ends a run whose plan has no room before its time is
// up, and one whose answers could be billed. The first keeps the work.
func TestPlanEnds(t *testing.T) {
	t.Parallel()
	n := newNightStory(t)
	claude := signIn(n)
	n.task("Count", "Count to three.", `append docs/count.txt 1\n
commit Count
append docs/count.txt 2\n
result {"outcome": "done", "title": "Count", "body": "It counts."}`)
	run := n.run(true)
	reset := time.Now().Add(5 * time.Hour)
	n.must(claude.Set(map[string]any{"reject": map[string]any{"after": 4, "until": reset.Unix()}}))
	if err := n.serve(run.ID).Wait(); err != nil {
		t.Fatalf("lode run serve: %v", err)
	}
	report, _, err := n.person.RunReport(n.ctx, run.ID)
	n.must(err)
	names := "resets at " + reset.UTC().Format("15:04 UTC on January 2")
	if len(report.Landed) != 0 || report.Run.EndReason != model.RunEndBudget || !strings.Contains(report.Run.EndNote, names) {
		t.Errorf("the report says %+v", report)
	}
	full, _, err := n.person.GetRun(n.ctx, run.ID)
	n.must(err)
	if a := full.Attempts; len(a) != 1 || a[0].ParkReason != model.ParkStopped || a[0].SavedAt == "" || !strings.Contains(a[0].Note, names) {
		t.Errorf("the task's work is not kept: %+v", a)
	}

	n.must(claude.Set(map[string]any{"limit": map[string]any{"overageStatus": "allowed", "overageDisabledReason": nil}}))
	run = n.run(true)
	if err := n.serve(run.ID).Wait(); err != nil {
		t.Fatalf("lode run serve: %v", err)
	}
	report, _, err = n.person.RunReport(n.ctx, run.ID)
	n.must(err)
	full, _, err = n.person.GetRun(n.ctx, run.ID)
	n.must(err)
	if r := report.Run; r.EndReason != model.RunEndStopped || len(full.Attempts) != 0 || !strings.HasPrefix(r.EndNote, "Extra usage is switched on") || !strings.Contains(r.EndNote, "claude.ai") {
		t.Errorf("the run ended with %+v", r)
	}
}

// saw waits until a file has the text.
func (n *nightStory) saw(text, file string) {
	n.t.Helper()
	for n.ctx.Err() == nil {
		if b, _ := os.ReadFile(file); strings.Contains(string(b), text) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	n.t.Fatalf("%s never had %q:\n%s", file, text, n.out)
}
