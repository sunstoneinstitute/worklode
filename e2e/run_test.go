//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
	rules "github.com/sunstoneinstitute/worklode/internal/run"
	"github.com/sunstoneinstitute/worklode/internal/runner/sandbox"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

const (
	nightRepo     = "acme/night"
	nightHubToken = "ghs_theappsowntoken"
)

// TestRunFromReadyToLanded has a real `lode run serve` take a task from ready
// to landed (WL-REQ-31). The server, the runner, its meter, its repository and
// the worker's scripts are the real ones, each program in a process of its own.
// GitHub is a small server in front of a real git repository, the model a
// server that says one word, and Claude Code the stand-in that follows the
// script in the task.
//
// The repository is a private one without branch rules, a merge queue or
// required checks. In the middle of the agent's work the runner is killed, and
// a new one goes on.
func TestRunFromReadyToLanded(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	bin := t.TempDir()
	buildInto(t, bin, "lode", "lode-hook", "lode-server")
	if err := sandbox.StandIn(bin); err != nil {
		t.Fatal(err)
	}
	server := nightServer(t, bin)
	admin := cli.NewClient(cli.Config{ServerURL: server, Token: bootstrapToken})
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	token := func(id, kind string) string {
		t.Helper()
		_, _, err := admin.CreateActor(ctx, model.CreateActorInput{ID: id, Kind: kind, DisplayName: id})
		must(err)
		tok, _, err := admin.CreateToken(ctx, id, "e2e", nil)
		must(err)
		return tok.Token
	}
	_, _, err := admin.CreateProject(ctx, model.CreateProjectInput{ID: "night", Name: "Night", Key: "NI"})
	must(err)
	_, _, err = admin.AddRepo(ctx, "night", nightRepo, "")
	must(err)
	task, _, err := admin.CreateTask(ctx, model.CreateTaskInput{
		Project: "night", Title: "Say hello", Priority: "high", Kind: "bug",
		Body: "Greet the world.\n\n```standin\nwrite docs/hello.txt hello\\n\nsh env | tr _- .. >docs/env.txt\n" +
			"sh for m in example.com/named example.com/other; do python3 -c 'import sys, urllib.request as r; print(r.urlopen(sys.argv[1]).read().decode())' $GOPROXY/$m/@v/v1.2.3.info; done >docs/packages.txt 2>&1 || true\ncommit Say hello\n" +
			"sleep 4\ncall 200 1000\nresult {\"outcome\": \"done\", \"title\": \"Say hello\", \"body\": \"It greets the world.\"}\n```\n",
	})
	must(err)
	prices, err := admin.ModelPrices(ctx)
	must(err)
	i := slices.IndexFunc(prices, func(p model.ModelPrice) bool {
		return p.Currency == "USD" && p.Speed == "standard" && p.EffectiveFrom.Before(time.Now())
	})
	if i < 0 {
		t.Fatal("the server has no price in USD")
	}
	person := cli.NewClient(cli.Config{ServerURL: server, Token: token("ann", "human")})
	run, _, err := person.StartRun(ctx, model.StartRunInput{PolicyVersion: rules.PolicyVersion, Limits: model.RunLimits{
		Projects: []string{"night"}, MaxAgents: 2, BudgetMicros: 20_000_000, TaskMicros: 5_000_000,
		ExpiresAt: time.Now().Add(time.Hour), MaxRestarts: 1, MaxRepairs: 1, MayMerge: true,
	}})
	must(err)

	hub := newNightHub(t)
	creds, state := t.TempDir(), t.TempDir()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	must(err)
	runnerToken := token("night-runner", "agent")
	for name, text := range map[string]string{
		"lode-token": runnerToken, "provider-key": "provider-key",
		"github-app-key": string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})),
	} {
		must(os.WriteFile(filepath.Join(creds, name), []byte(text), 0o600))
	}
	out := &syncBuffer{}
	serve := func() *exec.Cmd {
		cmd := exec.CommandContext(ctx, filepath.Join(bin, "lode"), "run", "serve", strconv.FormatInt(run.ID, 10),
			"--github-repo", nightRepo, "--github-app", "5", "--github-url", hub.url, "--git-url", "file://"+hub.dir,
			"--sandbox", "process", "--model", prices[i].Model, "--author", "Night agents <agents@example.com>",
			"--provider-url", modelProvider(t), "--max-output-tokens", "200", "--state-dir", state, "--interval", "1s")
		cmd.Env = []string{
			"PATH=" + bin + string(filepath.ListSeparator) + os.Getenv("PATH"), "HOME=" + t.TempDir(),
			"LODE_SERVER=" + server, "CREDENTIALS_DIRECTORY=" + creds,
		}
		cmd.Stdout, cmd.Stderr = out, out
		must(cmd.Start())
		return cmd
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the runner said:\n%s", out)
			logs, _ := filepath.Glob(filepath.Join(state, "runs", "*", "work", "*", ".git", "worklode-agent.log"))
			for _, name := range logs {
				b, _ := os.ReadFile(name)
				t.Logf("%s:\n%s", name, b)
			}
			killAgents(state)
		}
	})

	first := serve()
	gone := make(chan error, 1)
	go func() { gone <- first.Wait() }()
	for !strings.Contains(out.String(), "started an agent") {
		select {
		case err := <-gone:
			t.Fatalf("the first runner left before it started an agent: %v", err)
		case <-time.After(50 * time.Millisecond):
		}
	}
	must(first.Process.Signal(syscall.SIGKILL))
	<-gone
	if err := serve().Wait(); err != nil {
		t.Fatalf("lode run serve: %v", err)
	}

	if n := strings.Count(out.String(), "started an agent"); n != 1 {
		t.Errorf("%d agents were started, so the second runner did not take over the first one's", n)
	}

	report, _, err := person.RunReport(ctx, run.ID)
	must(err)
	if len(report.Landed) != 1 || report.Landed[0].Task != task.ID || report.Run.EndReason != model.RunEndIdle || report.Run.ReservedMicros != 0 {
		t.Fatalf("the report says %+v", report)
	}
	if want := 300*prices[i].InputMicros/1_000_000 + 50*prices[i].OutputMicros/1_000_000; report.Run.SpentMicros < want || report.Run.SpentMicros > want+1 {
		t.Errorf("it cost %d, not %d", report.Run.SpentMicros, want)
	}
	if detail, _, err := admin.GetTask(ctx, task.ID); err != nil || detail.State == "ready" || detail.State == "in_progress" || detail.Lease != nil {
		t.Errorf("the task is %s, held by %+v, %v", detail.State, detail.Lease, err)
	}
	if got := hub.git("show", "main:docs/hello.txt"); got != "hello" {
		t.Errorf("on main it says %q", got)
	}
	if msg := hub.git("log", "main", "-1", "--format=%B"); !strings.Contains(msg, task.ID) {
		t.Errorf("the merged commit says %q", msg)
	}
	if n := hub.git("rev-list", "--count", "main"); n != "2" {
		t.Errorf("main has %s commits, so more than one thing merged", n)
	}

	// The agent held its task's token and the meter's key, and nothing else. It
	// spelled them with dots, because no token as it is gets out of the runner.
	env, dots := hub.git("show", "main:docs/env.txt"), strings.NewReplacer("_", ".", "-", ".")
	if !strings.Contains(env, "LODE.TOKEN=wl.") || !strings.Contains(env, "ANTHROPIC.AUTH.TOKEN=wlmeter.") {
		t.Errorf("the agent's environment is not what it should be:\n%s", env)
	}
	for what, secret := range map[string]string{"GitHub's token": nightHubToken, "the provider's key": "=provider-key", "the runner's token": runnerToken, "the credentials": creds} {
		if strings.Contains(env, dots.Replace(secret)) {
			t.Errorf("the agent's environment held %s", what)
		}
		if strings.Contains(out.String(), secret) {
			t.Errorf("the runner printed %s", what)
		}
	}
	// It gets the packages that a lock file names, and no other.
	if got := hub.git("show", "main:docs/packages.txt"); strings.Count(got, `{"Version":"v1.2.3"}`) != 1 || !strings.Contains(got, "Not in the lock files") {
		t.Errorf("asked for two packages, the agent got\n%s", got)
	}
	if left, _ := filepath.Glob(filepath.Join(state, "runs", "*", "work", "*")); len(left) != 0 {
		t.Errorf("workspaces are left: %v", left)
	}
}

// killAgents ends what a failed test leaves running.
func killAgents(state string) {
	dirs, _ := filepath.Glob(filepath.Join(state, "runs", "*", "sandboxes"))
	for _, dir := range dirs {
		l, err := sandbox.NewProcess(sandbox.ProcessConfig{Dir: dir, Sockets: func(int64) string { return "" }})
		if err != nil {
			continue
		}
		agents, _ := filepath.Glob(filepath.Join(dir, "[0-9]*"))
		for _, a := range agents {
			id, _ := strconv.ParseInt(filepath.Base(a), 10, 64)
			_ = l.Kill(context.Background(), id)
		}
	}
}

// nightServer starts a real lode-server on a database of its own, and returns
// its address.
func nightServer(t *testing.T, bin string) string {
	t.Helper()
	var name string
	if err := store.OpenTestStore(t).DBForTests().QueryRow(`SELECT current_database()`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	dsn, err := url.Parse(store.TestDSN())
	if err != nil {
		t.Fatal(err)
	}
	dsn.Path = "/" + name
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	log := &syncBuffer{}
	cmd := exec.Command(filepath.Join(bin, "lode-server"), "-listen", addr, "-admin-listen", "127.0.0.1:0")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "LODE_DSN=" + dsn.String(),
		"LODE_BOOTSTRAP_TOKEN=" + bootstrapToken, "LODE_PUBLIC_URL=http://" + addr}
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Signal(syscall.SIGTERM)
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("the server said:\n%s", log)
		}
	})
	for range 200 {
		if c, err := net.Dial("tcp", addr); err == nil {
			c.Close()
			return "http://" + addr
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("the server did not start:\n%s", log)
	return ""
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// nightHub is what the runner needs of GitHub: a bare repository, one pull
// request at a time, two checks of which the slow one is still running at the
// first look, and a deployment of whatever is on main.
type nightHub struct {
	t        *testing.T
	url, dir string

	mu     sync.Mutex
	pull   map[string]any // nil until it is opened
	branch string
	looks  int // at the checks of the pull request's head
}

func newNightHub(t *testing.T) *nightHub {
	h := &nightHub{t: t, dir: filepath.Join(t.TempDir(), "origin.git")}
	repo := initE2EGitRepo(t)
	if err := os.MkdirAll(filepath.Join(repo, "tools"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tools", "go.sum"), []byte("example.com/named v1.2.3 h1:"+strings.Repeat("A", 43)+"=\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e2eGit(t, repo, "add", "tools")
	e2eGit(t, repo, "commit", "--quiet", "--amend", "--no-edit")
	e2eGit(t, repo, "clone", "--quiet", "--bare", ".", h.dir)
	h.url = httptestServer(t, h)
	return h
}

func (h *nightHub) git(args ...string) string {
	h.t.Helper()
	return e2eGit(h.t, h.dir, args...)
}

// longAgo is when everything happened, so that nobody waits for a late check.
const longAgo = "2020-01-02T03:04:05Z"

func (h *nightHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	reply := func(code int, v any) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	type obj = map[string]any
	type list = []any
	path, ok := strings.CutPrefix(r.URL.Path, "/repos/"+nightRepo)
	switch {
	case r.URL.Path == "/app/installations/9/access_tokens":
		reply(http.StatusCreated, obj{"token": nightHubToken, "expires_at": time.Now().Add(time.Hour)})
		return
	case path == "/installation":
		reply(http.StatusOK, obj{"id": 9, "permissions": obj{"contents": "write", "pull_requests": "write", "actions": "write",
			"checks": "read", "statuses": "read", "deployments": "read", "metadata": "read"}})
		return
	case !ok || r.Header.Get("Authorization") != "Bearer "+nightHubToken:
		h.t.Errorf("GitHub was asked for %s %s without the App's token", r.Method, r.URL)
		reply(http.StatusUnauthorized, obj{"message": "Bad credentials"})
		return
	}
	body := obj{}
	if r.Method != http.MethodGet {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	head := func() string { return h.git("rev-parse", "refs/heads/"+h.branch) }
	what, rest, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	switch r.Method + " " + what {
	case "GET ":
		reply(http.StatusOK, obj{"default_branch": "main", "allow_squash_merge": true})
	case "GET rules":
		reply(http.StatusForbidden, obj{"message": "Upgrade to GitHub Pro or make this repository public to enable this feature."})
	case "GET branches":
		reply(http.StatusOK, obj{"commit": obj{"sha": h.git("rev-parse", "main")}})
	case "GET pulls":
		switch {
		case strings.HasSuffix(rest, "/reviews"):
			reply(http.StatusOK, list{})
		case rest != "":
			if h.pull["merged"] != true {
				h.pull["head"] = obj{"sha": head()}
			}
			reply(http.StatusOK, h.pull)
		case h.pull == nil:
			reply(http.StatusOK, list{})
		default:
			reply(http.StatusOK, list{h.pull})
		}
	case "POST pulls":
		h.branch = fmt.Sprint(body["head"])
		h.pull = obj{"number": 1, "state": "open", "title": body["title"], "body": body["body"], "head": obj{"sha": head()},
			"base": obj{"ref": "main"}, "mergeable": true, "updated_at": longAgo}
		reply(http.StatusCreated, h.pull)
	case "PUT pulls":
		sha := head()
		if h.looks < 2 {
			h.t.Error("asked to merge while a check still ran")
		}
		if body["sha"] != sha {
			reply(http.StatusConflict, obj{"message": "Head branch was modified."})
			return
		}
		tree := h.git("merge-tree", "--write-tree", "main", sha)
		merged := h.git("commit-tree", tree, "-p", "main", "-m", fmt.Sprint(h.pull["title"]))
		h.git("update-ref", "refs/heads/main", merged)
		h.pull["state"], h.pull["merged"], h.pull["merge_commit_sha"] = "closed", true, merged
		reply(http.StatusOK, obj{"merged": true, "sha": merged})
	case "GET commits":
		sha, kind, _ := strings.Cut(rest, "/")
		mine := h.pull != nil && sha == head()
		check := func(id int, name, status string) obj {
			c := obj{"id": id, "name": name, "status": status, "app": obj{"slug": "github-actions"}, "check_suite": obj{"id": 1}}
			if status == "completed" {
				c["conclusion"], c["completed_at"] = "success", longAgo
			}
			return c
		}
		slow := "completed"
		if h.looks == 0 {
			slow = "in_progress"
		}
		switch {
		case kind == "check-runs" && mine:
			h.looks++
			reply(http.StatusOK, obj{"check_runs": list{check(1, "quick", "completed"), check(2, "slow", slow)}})
		case kind == "check-runs":
			reply(http.StatusOK, obj{"check_runs": list{}})
		case kind == "check-suites":
			reply(http.StatusOK, obj{"check_suites": list{}})
		default:
			reply(http.StatusOK, list{})
		}
	case "GET actions":
		reply(http.StatusOK, obj{"workflow_runs": list{}})
	case "GET compare":
		from, to, _ := strings.Cut(rest, "...")
		behind, _ := strconv.Atoi(h.git("rev-list", "--count", to+".."+from))
		status := "ahead"
		if behind > 0 {
			status = "diverged"
		}
		reply(http.StatusOK, obj{"behind_by": behind, "status": status})
	case "GET deployments":
		if rest != "" {
			reply(http.StatusOK, list{obj{"state": "success"}})
			return
		}
		reply(http.StatusOK, list{obj{"id": 3, "sha": h.git("rev-parse", "main")}})
	default:
		h.t.Errorf("GitHub was asked for %s %s", r.Method, r.URL)
		reply(http.StatusNotFound, obj{"message": "Not Found"})
	}
}
