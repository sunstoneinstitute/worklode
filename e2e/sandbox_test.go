//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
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
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/prompt"
	"github.com/sunstoneinstitute/worklode/internal/runner/sandbox"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// sandboxServer is the server's address as a sandbox knows it. It does not
// resolve: only the runner's proxy knows where it is.
const sandboxServer = "worklode.test"

// TestSandboxWorksATask sends an agent through a sandbox with the real lode
// and a real server: it enters with `lode work next` through the proxy on the
// meter's socket, reads its brief, commits in the worktree, and its work comes
// out as a bundle (WL-REQ-30, WL-REQ-31). A stand-in takes the model's place.
//
// The sandbox is a plain process, so that this needs no image. With
// TEST_WORKER_IMAGE naming a build of docker/worker/Dockerfile's `standin`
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
		Body: "Greet the world.\n\n```standin\nwrite hello.txt hello\\n\ncommit Say hello\n" +
			"write rest.txt not committed\\n\nsh git log -1 --format=%B; pwd\n" +
			"result {\"outcome\": \"blocked\", \"note\": \"Whom to greet?\"}\n```\n",
	})
	if err != nil {
		t.Fatal(err)
	}

	workspace := initE2EGitRepo(t)
	branch := task.ID + "-say-hello"
	e2eGit(t, workspace, "checkout", "--quiet", "-b", branch)

	launcher := sandboxLauncher(t, srv)
	text, err := prompt.For(prompt.Input{Purpose: model.AgentBuild, Task: task.ID, Branch: branch, DefaultBranch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	id := time.Now().UnixMicro() // the names of containers are shared by everybody
	spec := runner.Spec{
		RunID: id, AttemptID: 7,
		Agent: model.RunAgent{ID: id, AttemptID: 7, Purpose: model.AgentBuild},
		Task:  task.ID, Branch: branch, Workspace: workspace, Prompt: text,
		Env: map[string]string{
			"LODE_SERVER": "http://" + sandboxServer, "LODE_TOKEN": token.Token, "ANTHROPIC_API_KEY": "none",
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
	var s runner.Status
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(200 * time.Millisecond) {
		list, err := launcher.List(ctx, id)
		if err != nil || len(list) != 1 {
			t.Fatalf("list = %+v, %v", list, err)
		}
		if s = list[0]; !s.Alive {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the agent did not end. Its log:\n%s", log())
		}
	}
	if s.Result == nil || s.Result.Outcome != model.AgentBlocked || s.Result.Note != "Whom to greet?" {
		t.Fatalf("got %+v. The log:\n%s", s, log())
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

// sandboxLauncher returns a launcher whose sandboxes reach the server at
// target, by the name sandboxServer, and nothing else.
func sandboxLauncher(t *testing.T, target string) runner.Launcher {
	t.Helper()
	sockets, err := os.MkdirTemp("", "meter") // a socket's path has to be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(sockets) })
	socket := filepath.Join(sockets, sandbox.SocketName)
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.Chmod(sockets, 0o755), os.Chmod(socket, 0o666)); err != nil {
		t.Fatal(err)
	}
	to, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(to)
	meter := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != sandboxServer {
			http.Error(w, "this host is not allowed", http.StatusForbidden)
			return
		}
		r.URL.Host, r.URL.Scheme = "", ""
		forward.ServeHTTP(w, r)
	})}
	go meter.Serve(ln) //nolint:errcheck
	t.Cleanup(func() { meter.Close() })
	where := func(int64) string { return sockets }

	if image := os.Getenv("TEST_WORKER_IMAGE"); image != "" {
		l, err := sandbox.NewDocker(sandbox.DockerConfig{Image: image, Sockets: where})
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	bin := t.TempDir()
	for _, name := range []string{"lode", "lode-hook"} {
		build := exec.Command("go", "build", "-trimpath", "-o", filepath.Join(bin, name), "./cmd/"+name)
		build.Dir = ".."
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", name, err, out)
		}
	}
	if err := sandbox.StandIn(bin); err != nil {
		t.Fatal(err)
	}
	l, err := sandbox.NewProcess(sandbox.ProcessConfig{Dir: t.TempDir(), Path: []string{bin}, Sockets: where})
	if err != nil {
		t.Fatal(err)
	}
	return l
}
