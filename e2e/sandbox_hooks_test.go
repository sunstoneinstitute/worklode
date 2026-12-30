//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/meter"
	"github.com/sunstoneinstitute/worklode/internal/runner/sandbox"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// TestSandboxHooks runs the Claude Code of a worker image and looks at what its
// lifecycle hooks do in an unattended run (WL-REQ-1558). The task, its token
// and its hold come from a real run on a real server. The provider is a script,
// and the sandbox has no way to another one.
//
// TEST_AGENT_IMAGE names the image, as scripts/worker-image.sh prints it.
func TestSandboxHooks(t *testing.T) {
	image := os.Getenv("TEST_AGENT_IMAGE")
	if image == "" {
		t.Skip("TEST_AGENT_IMAGE is not set")
	}
	f := newHookBed(t)

	const work = "echo hello >hello.txt && git add hello.txt && git commit --quiet --message 'Say hello'"
	bare := f.run(t, derivedImage(t, image, "rm -r /etc/claude-code"), work)
	if len(bare.sessions) != 0 {
		t.Fatalf("sessions = %+v without hooks", bare.sessions)
	}
	same := func(t *testing.T, got hookRun) {
		t.Helper()
		if got.calls != bare.calls || got.spent != bare.spent {
			t.Errorf("%d calls of the model for %d micros, and %d for %d without hooks", got.calls, got.spent, bare.calls, bare.spent)
		}
	}

	t.Run("report the session", func(t *testing.T) {
		// The hooks of the other agents wait at home. Without them there is no
		// result, and the run fails.
		got := f.run(t, image, work+"\ncd && ls .codex/hooks.json .copilot/hooks/worklode.json .config/amp/plugins/worklode.ts || exit 1")
		same(t, got)
		if len(got.sessions) != 1 || got.sessions[0].Agent != "claude-code" || got.sessions[0].EndedAt == nil {
			t.Errorf("sessions = %+v, want one that has ended", got.sessions)
		}
		// Each hook ran once. The end of the only turn is a heartbeat too close
		// to the start to report.
		want := []string{"GET brief 200", "POST agent-session 200", "POST agent-session/end 204"}
		if added := got.beyond(bare); !slices.Equal(added, want) {
			t.Errorf("the hooks sent %v, want %v", added, want)
		}
		t.Logf("the hooks add %d bytes to the %d of all requests to the model", got.bytes-bare.bytes, bare.bytes)
	})

	t.Run("cannot let go of the task", func(t *testing.T) {
		// Every lifecycle hook there is, bound or not, worktree-remove with its
		// release included. Then what an agent could try itself.
		got := f.run(t, image, work+`
			payload=$(printf '{"session_id":"made-up","cwd":"%s","worktree_path":"%s"}' "$PWD" "$PWD")
			for event in session-start subagent-start heartbeat worktree-enter worktree-exit session-end worktree-remove; do
				lode-hook $event <<<"$payload" || echo "$event failed"
			done
			for verb in release submit complete abandon stop; do lode task $verb "$WORKLODE_TASK" </dev/null; done
			curl --silent --header "Authorization: Bearer $LODE_TOKEN" --data '{"state":"done"}' "$LODE_SERVER/api/v1/tasks/$WORKLODE_TASK/state"`)
		added := got.beyond(bare)
		for _, want := range []string{"PATCH  403", "POST abandon 403", "POST complete 403", "POST release 403", "POST state 403", "POST stop 403"} {
			if !slices.Contains(added, want) {
				t.Errorf("no %q in %v", want, added)
			}
		}
		for _, r := range added {
			if !strings.HasSuffix(r, " 403") && !strings.HasPrefix(r, "GET ") && !strings.HasPrefix(r, "POST agent-session") {
				t.Errorf("%s went through", r)
			}
		}
	})

	for _, tc := range []struct{ name, action string }{
		{"fail", "exit 1"}, {"fail in a way that asks for more work", "exit 2"}, {"hang", "sleep infinity"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Only the agent's hooks. A git hook that fails refuses the commit,
			// as it should. The image's own lode-hook stays in front: without
			// it, exit status 2 takes five times the calls.
			const hook = "/usr/local/lib/worklode/lode-hook"
			broken := derivedImage(t, image, fmt.Sprintf(
				`mv %[1]s %[1]s.real && printf '#!/bin/bash\ncase $1 in session-*|heartbeat) %[2]s ;; esac\nexec %[1]s.real "$@"\n' >%[1]s && chmod 755 %[1]s`,
				hook, tc.action))
			start := time.Now()
			same(t, f.run(t, broken, work))
			t.Logf("it took %s", time.Since(start).Round(time.Second))
		})
	}
}

// derivedImage is image after one more command, for the time of a test.
func derivedImage(t *testing.T, image, command string) string {
	t.Helper()
	build := exec.Command("docker", "build", "--quiet", "--network", "none", "--label", "worklode.role=test", "-")
	build.Stdin = strings.NewReader("FROM " + image + "\nUSER root\nRUN " + command + "\nUSER 10001:10001\n")
	var stderr bytes.Buffer
	build.Stderr = &stderr
	out, err := build.Output()
	if err != nil {
		t.Fatalf("docker build: %v\n%s", err, stderr.Bytes())
	}
	id := strings.TrimSpace(string(out))
	t.Cleanup(func() {
		if out, err := exec.Command("docker", "rmi", "--force", id).CombinedOutput(); err != nil {
			t.Errorf("docker rmi: %v\n%s", err, out)
		}
	})
	return id
}

// hookBed is a server with one run on it, and a meter whose provider follows a
// script.
type hookBed struct {
	person, bot *cli.Client
	live        model.Run
	meter       *meter.Meter

	mu       sync.Mutex
	command  string              // what the provider asks the agent to run
	calls    int                 // answers of the provider
	bytes    int                 // what the agent sent for them
	requests map[string][]string // by token: "POST release 403"
}

// hookRun is what one launch did.
type hookRun struct {
	requests     []string
	sessions     []model.AgentSession
	calls, bytes int
	spent        int64
}

// beyond is what r sent that other did not, sorted.
func (r hookRun) beyond(other hookRun) []string {
	added := slices.Clone(r.requests)
	for _, sent := range other.requests {
		if i := slices.Index(added, sent); i >= 0 {
			added = slices.Delete(added, i, i+1)
		}
	}
	slices.Sort(added)
	return added
}

func newHookBed(t *testing.T) *hookBed {
	t.Helper()
	ctx := t.Context()
	handler, _, err := api.NewServer(store.OpenTestStore(t), api.Config{BootstrapToken: bootstrapToken})
	if err != nil {
		t.Fatal(err)
	}
	f := &hookBed{requests: map[string][]string{}}
	srv := httptestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		handler.ServeHTTP(seen, r)
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		// /api/v1/tasks/HK-1/agent-session/end is "agent-session/end".
		_, what, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/api/v1/tasks/"), "/")
		if !strings.HasPrefix(r.URL.Path, "/api/v1/tasks/") {
			what = r.URL.Path
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.requests[token] = append(f.requests[token], fmt.Sprintf("%s %s %d", r.Method, what, seen.status))
	}))
	admin := cli.NewClient(cli.Config{ServerURL: srv, Token: bootstrapToken})
	if _, _, err := admin.CreateProject(ctx, model.CreateProjectInput{ID: "hk", Name: "Hooks", Key: "HK"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := admin.AddRepo(ctx, "hk", "example/hooks", ""); err != nil {
		t.Fatal(err)
	}
	as := func(id, kind string) *cli.Client {
		if _, _, err := admin.CreateActor(ctx, model.CreateActorInput{ID: id, Kind: kind, DisplayName: id}); err != nil {
			t.Fatal(err)
		}
		token, _, err := admin.CreateToken(ctx, id, "e2e hooks", nil)
		if err != nil {
			t.Fatal(err)
		}
		return cli.NewClient(cli.Config{ServerURL: srv, Token: token.Token})
	}
	f.person, f.bot = as("alice", "human"), as("bot", "agent")
	run, _, err := f.person.StartRun(ctx, model.StartRunInput{PolicyVersion: "1", Limits: model.RunLimits{
		Projects: []string{"hk"}, MaxAgents: 10, BudgetMicros: 200_000_000, TaskMicros: 10_000_000,
		ExpiresAt: time.Now().Add(8 * time.Hour),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if f.live, err = f.bot.RunnerBeat(ctx, run.ID, model.RunnerInput{Runner: "r1"}); err != nil {
		t.Fatal(err)
	}
	f.meter = sandboxMeter(t, srv, f.answer)
	return f
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

// answer asks for the command once, and is content with whatever it said.
func (f *hookBed) answer(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	if strings.HasSuffix(r.URL.Path, "/count_tokens") {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"input_tokens":300}`)
		return
	}
	f.mu.Lock()
	f.calls++
	f.bytes += len(body)
	command := f.command
	f.mu.Unlock()
	if bytes.Contains(body, []byte(`"tool_result"`)) {
		sayAnswer(w, sandboxModel, `{"type":"text","text":""}`, `{"type":"text_delta","text":"Done."}`, "end_turn")
		return
	}
	input, _ := json.Marshal(map[string]string{"command": command, "description": "Do the work"})
	delta, _ := json.Marshal(map[string]string{"type": "input_json_delta", "partial_json": string(input)})
	sayAnswer(w, sandboxModel, `{"type":"tool_use","id":"toolu_1","name":"Bash","input":{}}`, string(delta), "tool_use")
}

// run sends one agent of image to run command and report done, and checks that
// the run still holds the task afterwards.
func (f *hookBed) run(t *testing.T, image, command string) hookRun {
	t.Helper()
	ctx := t.Context()
	title := "Say hello " + fmt.Sprint(time.Now().UnixNano())
	if _, _, err := f.person.CreateTask(ctx, model.CreateTaskInput{Project: "hk", Title: model.Markdown(title), Priority: "high", Kind: "feature", Body: "Greet the world."}); err != nil {
		t.Fatal(err)
	}
	next, err := f.bot.NextAttempt(ctx, f.live.ID, model.NextAttemptInput{Epoch: f.live.Epoch, RequestID: title})
	if err != nil || next.Attempt == nil {
		t.Fatalf("next = %+v, %v", next, err)
	}
	task, branch := next.Attempt.Task, next.Attempt.Branch
	before, _, err := f.person.GetTask(ctx, task)
	if err != nil || before.Lease == nil {
		t.Fatalf("task = %+v, %v", before, err)
	}

	f.mu.Lock()
	f.command = command + "\n" + `printf '{"outcome":"done","title":"Say hello"}' >"$WORKLODE_RESULT"`
	f.calls, f.bytes = 0, 0
	f.mu.Unlock()

	workspace := initE2EGitRepo(t)
	e2eGit(t, workspace, "checkout", "--quiet", "-b", branch)
	id := time.Now().UnixMicro() // the names of containers are shared by everybody
	key, err := f.meter.Open(id, next.Agent.ReservedMicros)
	if err != nil {
		t.Fatal(err)
	}
	launcher, err := sandbox.NewDocker(sandbox.DockerConfig{Image: image, Sockets: f.meter.SocketDir, Limits: sandboxLimits})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := launcher.Remove(context.Background(), id); err != nil {
			t.Error(err)
		}
	})
	agent := *next.Agent
	agent.ID = id
	err = launcher.Start(ctx, runner.Spec{
		RunID: id, AttemptID: agent.AttemptID, Agent: agent, Task: task, Branch: branch, Workspace: workspace, Prompt: "Do your task.",
		Env: map[string]string{
			"LODE_SERVER": "http://" + sandboxServer, "LODE_TOKEN": next.TaskToken,
			"ANTHROPIC_AUTH_TOKEN": key, "CLAUDE_CODE_MAX_OUTPUT_TOKENS": "2000", "ANTHROPIC_MODEL": sandboxModel,
			"GIT_AUTHOR_NAME": "Agent One", "GIT_AUTHOR_EMAIL": "agent-1@example.com",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	log := func() string {
		b, _ := os.ReadFile(filepath.Join(workspace, ".git", "worklode-agent.log"))
		return string(b)
	}
	s := sandboxEnd(t, launcher, id, log)
	if s.Result == nil || s.Result.Outcome != model.AgentDone {
		t.Fatalf("got %+v. The log:\n%s", s, log())
	}
	u, err := f.meter.Close(id)
	if err != nil || u.OutOfMoney || u.Stopped != "" {
		t.Errorf("the meter counted %+v, %v", u, err)
	}

	after, _, err := f.person.GetTask(ctx, task)
	if err != nil {
		t.Fatal(err)
	}
	if after.State != before.State || after.Lease == nil || !after.Lease.AcquiredAt.Equal(before.Lease.AcquiredAt) {
		t.Errorf("the task is %s with lease %+v, and was %s with %+v. The log:\n%s", after.State, after.Lease, before.State, before.Lease, log())
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return hookRun{requests: f.requests[next.TaskToken], sessions: after.AgentSessions, calls: f.calls, bytes: f.bytes, spent: u.SpentMicros}
}
