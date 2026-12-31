//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/rates"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/meter"
	"github.com/sunstoneinstitute/worklode/internal/runner/prompt"
	"github.com/sunstoneinstitute/worklode/internal/runner/sandbox"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// sandboxServer is the server's address as a sandbox knows it. It does not
// resolve: only the meter knows where it is.
const sandboxServer = "worklode.test:8080"

// TestSandboxWorksATask sends an agent through a sandbox with the real lode,
// the real meter and a real server: it enters with `lode work next` through the
// meter's socket, reads its brief, calls the model, commits in the worktree,
// and its work comes out as a bundle (WL-REQ-30, WL-REQ-31). A stand-in takes
// the place of Claude Code, and a small server that of the provider.
//
// The sandbox is a plain process, so that this needs no image. With
// TEST_WORKER_IMAGE naming a build of .worklode/Dockerfile's `standin`
// target, it is a container.
func TestSandboxWorksATask(t *testing.T) {
	ctx := context.Background()
	st := store.OpenTestStore(t)
	handler, _, err := api.NewServer(st, api.Config{BootstrapToken: bootstrapToken})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptestServer(t, handler)
	admin := cli.NewClient(cli.Config{ServerURL: srv, Token: bootstrapToken})
	if _, _, err := admin.CreateProject(ctx, model.CreateProjectInput{ID: "sb", Name: "Sandbox", Key: "SB"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := admin.CreateActor(ctx, model.CreateActorInput{ID: "agent-1", Kind: "agent", DisplayName: "Agent One"}); err != nil {
		t.Fatal(err)
	}
	token, _, err := admin.CreateToken(ctx, "agent-1", "e2e sandbox", nil)
	if err != nil {
		t.Fatal(err)
	}
	task, _, err := admin.CreateTask(ctx, model.CreateTaskInput{
		Project: "sb", Title: "Say hello", Priority: "high", Kind: "feature",
		// The stand-in finds its script in the brief that the real lode gets it.
		Body: "Greet the world.\n\n```standin\nwrite hello.txt hello\\n\ncommit Say hello\ncall 200 1000\n" +
			"write rest.txt not committed\\n\nsh git log -1 --format=%B; pwd\n" +
			"result {\"outcome\": \"blocked\", \"note\": \"Whom to greet?\"}\n```\n",
	})
	if err != nil {
		t.Fatal(err)
	}

	workspace := initE2EGitRepo(t)
	branch := task.ID + "-say-hello"
	e2eGit(t, workspace, "checkout", "--quiet", "-b", branch)

	id := time.Now().UnixMicro() // the names of containers are shared by everybody
	m := sandboxMeter(t, srv, func(w http.ResponseWriter, _ *http.Request) {
		sayAnswer(w, sandboxModel, `{"type":"text","text":""}`, `{"type":"text_delta","text":"hi"}`, "end_turn")
	})
	key, err := m.Open(id, 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	launcher := sandboxLauncher(t, m)
	text, err := prompt.For(prompt.Input{Purpose: model.AgentBuild, Task: task.ID, Branch: branch, DefaultBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	spec := runner.Spec{
		RunID: id, AttemptID: 7,
		Agent: model.RunAgent{ID: id, AttemptID: 7, Purpose: model.AgentBuild},
		Task:  task.ID, Branch: branch, Workspace: workspace, Prompt: text,
		Env: map[string]string{
			"LODE_SERVER": "http://" + sandboxServer, "LODE_TOKEN": token.Token,
			"ANTHROPIC_AUTH_TOKEN": key, "CLAUDE_CODE_MAX_OUTPUT_TOKENS": "200", "ANTHROPIC_MODEL": sandboxModel,
			"GIT_AUTHOR_NAME": "Agent One", "GIT_AUTHOR_EMAIL": "agent-1@example.com",
		},
	}
	t.Cleanup(func() {
		if err := launcher.Kill(ctx, id); err != nil {
			t.Error(err)
		}
		if err := launcher.Remove(ctx, id); err != nil {
			t.Error(err)
		}
	})
	if err := launcher.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	log := func() string {
		b, _ := os.ReadFile(filepath.Join(workspace, ".git", "worklode-agent.log"))
		return string(b)
	}
	s := sandboxEnd(t, launcher, id, log)
	if s.Result == nil || s.Result.Outcome != model.AgentBlocked || s.Result.Note != "Whom to greet?" {
		t.Fatalf("got %+v. The log:\n%s", s, log())
	}

	// 300 tokens at 1 and 50 at 5 micros.
	if u, err := m.Close(id); err != nil || u.SpentMicros != 550 || u.OutOfMoney || u.Stopped != "" {
		t.Errorf("the meter counted %+v, %v. The log:\n%s", u, err, log())
	}

	detail, _, err := admin.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if detail.State != "in_progress" || detail.Lease == nil {
		t.Fatalf("the task is %s with lease %+v", detail.State, detail.Lease)
	}
	if !strings.HasSuffix(detail.Lease.Worktree, "/.worktrees/"+branch) {
		t.Errorf("the lease is held by %s", detail.Lease.Worktree)
	}

	bundle := filepath.Join(t.TempDir(), "work.bundle")
	var out bytes.Buffer
	if err := launcher.Export(ctx, id, &out); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bundle, out.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	e2eGit(t, repo, "init", "--quiet")
	e2eGit(t, repo, "fetch", "--quiet", bundle, "refs/*:refs/saved/*")
	if got := e2eGit(t, repo, "show", "refs/saved/heads/"+branch+":hello.txt"); got != "hello" {
		t.Errorf("hello.txt = %q", got)
	}
	if got := e2eGit(t, repo, "show", "refs/saved/worklode/snapshot:rest.txt"); got != "not committed" {
		t.Errorf("rest.txt = %q", got)
	}
	// The hooks that `lode install` puts into the clone work in there too.
	if got := e2eGit(t, repo, "log", "-1", "--format=%an %B", "refs/saved/heads/"+branch); !strings.Contains(got, "Worklode-Task: "+task.ID) ||
		!strings.HasPrefix(got, "Agent One Say hello") {
		t.Errorf("the commit says %q. The log:\n%s", got, log())
	}
}

func httptestServer(t *testing.T, h http.Handler) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln) //nolint:errcheck
	t.Cleanup(func() { srv.Close() })
	return "http://" + ln.Addr().String()
}

const sandboxModel = "stand-in-model"

// sandboxLimits ask for less room than the defaults, which are for a server.
var sandboxLimits = sandbox.Limits{DiskBytes: 4 << 30, FreeBytes: 1 << 30}

// sandboxEnd waits for an agent to end.
func sandboxEnd(t *testing.T, launcher runner.Launcher, id int64, log func() string) runner.Status {
	t.Helper()
	for deadline := time.Now().Add(3 * time.Minute); ; time.Sleep(200 * time.Millisecond) {
		list, err := launcher.List(t.Context(), id)
		if err != nil || len(list) != 1 {
			t.Fatalf("list = %+v, %v", list, err)
		}
		if !list[0].Alive {
			return list[0]
		}
		if time.Now().After(deadline) {
			t.Fatalf("the agent did not end. Its log:\n%s", log())
		}
	}
}

// sayAnswer streams an answer of one block, for 300 tokens in and 50 out.
func sayAnswer(w http.ResponseWriter, model, block, delta, stop string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, e := range []string{
		`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"` + model + `","content":[],"stop_reason":null,"usage":{"input_tokens":300,"output_tokens":1}}}`,
		`{"type":"content_block_start","index":0,"content_block":` + block + `}`,
		`{"type":"content_block_delta","index":0,"delta":` + delta + `}`,
		`{"type":"content_block_stop","index":0}`,
		`{"type":"message_delta","delta":{"stop_reason":"` + stop + `","stop_sequence":null},"usage":{"input_tokens":300,"output_tokens":50}}`,
		`{"type":"message_stop"}`,
	} {
		var kind struct{ Type string }
		_ = json.Unmarshal([]byte(e), &kind)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind.Type, e)
	}
}

// sandboxMeter returns a meter whose agents reach the server at target, by the
// name sandboxServer, and a provider that gives the answers of answer.
func sandboxMeter(t *testing.T, target string, answer http.HandlerFunc) *meter.Meter {
	t.Helper()
	provider := httptestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "provider-key" && r.Header.Get("Authorization") != "Bearer provider-key" {
			t.Errorf("the provider was called with %v", r.Header)
		}
		answer(w, r)
	}))
	dir, err := os.MkdirTemp("", "meter") // a socket's path has to be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	m, err := meter.New(meter.Config{
		Dir: dir, Sockets: filepath.Join(dir, "s"),
		ProviderURL: provider, ProviderKey: "provider-key",
		Prices: meter.PriceList{{
			Model: sandboxModel, Speed: rates.Standard,
			Rates: rates.Rates{Input: 1_000_000, CacheWrite5m: 1_250_000, CacheWrite1h: 2_000_000, CacheRead: 100_000, Output: 5_000_000},
		}},
		Plain: meter.PlainServer{Host: sandboxServer, Addr: strings.TrimPrefix(target, "http://")},
		Proxy: func(*http.Request) (*url.URL, error) { return nil, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := m.Shutdown(); err != nil {
			t.Error(err)
		}
	})
	return m
}

// modelProvider says one word to everything, for 300 tokens in and 50 out.
func modelProvider(t *testing.T) string {
	t.Helper()
	return httptestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "provider-key" && r.Header.Get("Authorization") != "Bearer provider-key" {
			t.Errorf("the provider was called with %v", r.Header)
		}
		var asked struct{ Model string }
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
			t.Errorf("the provider was sent no JSON: %v", err)
		}
		sayAnswer(w, asked.Model, `{"type":"text","text":""}`, `{"type":"text_delta","text":"hi"}`, "end_turn")
	}))
}

// buildInto builds commands of this module into dir. Their runner looks for this
// machine's settings for Claude Code in managed under dir, and not where the
// machine may have some.
func buildInto(t *testing.T, dir string, names ...string) {
	t.Helper()
	link := fmt.Sprintf("-ldflags=-X 'github.com/sunstoneinstitute/worklode/internal/cmd.managedSettings=%s'", filepath.Join(dir, "managed"))
	for _, name := range names {
		build := exec.Command("go", "build", "-trimpath", link, "-o", filepath.Join(dir, name), "./cmd/"+name)
		build.Dir = ".."
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", name, err, out)
		}
	}
}

func sandboxLauncher(t *testing.T, m *meter.Meter) runner.Launcher {
	t.Helper()
	if image := os.Getenv("TEST_WORKER_IMAGE"); image != "" {
		l, err := sandbox.NewDocker(sandbox.DockerConfig{Image: image, Sockets: m.SocketDir, Limits: sandboxLimits})
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	bin := t.TempDir()
	buildInto(t, bin, "lode", "lode-hook")
	if err := sandbox.StandIn(bin); err != nil {
		t.Fatal(err)
	}
	l, err := sandbox.NewProcess(sandbox.ProcessConfig{Dir: t.TempDir(), Path: []string{bin}, Sockets: m.SocketDir})
	if err != nil {
		t.Fatal(err)
	}
	return l
}
