package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// --- fixtures ---------------------------------------------------------------

const (
	testBranch   = "WL-7-fix-it"
	testToken    = "wl_0123456789012345678901234567890123456789"
	testMeterKey = "meter-key-of-one-launch"
)

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "safe.directory=*"}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, name, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// project is a repository as the runner has it: a bare copy, and a way to make
// workspaces from it.
type project struct{ bare string }

func newProject(t *testing.T) project {
	t.Helper()
	src := t.TempDir()
	git(t, src, "init", "--quiet", "--initial-branch=main")
	write(t, filepath.Join(src, "a.txt"), "one\ntwo\nthree\n")
	write(t, filepath.Join(src, ".gitignore"), ".worktrees/\n*.log\n")
	git(t, src, "add", "-A")
	git(t, src, "commit", "--quiet", "-m", "first")
	write(t, filepath.Join(src, "b.txt"), "b\n")
	git(t, src, "add", "-A")
	git(t, src, "commit", "--quiet", "-m", "second")
	bare := filepath.Join(t.TempDir(), "bare.git")
	git(t, src, "clone", "--quiet", "--bare", src, bare)
	return project{bare}
}

// workspace is what runner.Repo.Prepare leaves: a full clone on the task
// branch, without a remote.
func (p project) workspace(t *testing.T) string {
	t.Helper()
	ws := filepath.Join(t.TempDir(), "ws")
	git(t, p.bare, "clone", "--quiet", "--no-hardlinks", p.bare, ws)
	git(t, ws, "checkout", "--quiet", "-b", testBranch)
	git(t, ws, "remote", "remove", "origin")
	return ws
}

// saved is an exported bundle, read the way the runner does: into a repository
// that has only what the workspace was made from.
type saved struct {
	t    *testing.T
	repo string
	size int
}

func (p project) export(t *testing.T, l runner.Launcher, agentID int64) saved {
	t.Helper()
	var bundle bytes.Buffer
	if err := l.Export(t.Context(), agentID, &bundle); err != nil {
		t.Fatalf("export: %v", err)
	}
	return p.read(t, bundle.Bytes())
}

func (p project) read(t *testing.T, bundle []byte) saved {
	t.Helper()
	dir := t.TempDir()
	file := filepath.Join(dir, "work.bundle")
	if err := os.WriteFile(file, bundle, 0o644); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(dir, "repo.git")
	git(t, dir, "clone", "--quiet", "--bare", p.bare, repo)
	git(t, repo, "-c", "transfer.fsckObjects=true", "fetch", "--quiet", file, "refs/*:refs/saved/*")
	return saved{t, repo, len(bundle)}
}

func (s saved) refs() []string {
	return strings.Fields(git(s.t, s.repo, "for-each-ref", "--format=%(refname:lstrip=2)", "refs/saved"))
}

func (s saved) has(ref string) bool {
	return exec.Command("git", "-C", s.repo, "rev-parse", "--verify", "--quiet", "refs/saved/"+ref).Run() == nil
}

func (s saved) file(ref, name string) string {
	s.t.Helper()
	return git(s.t, s.repo, "show", "refs/saved/"+ref+":"+name)
}

func (s saved) files(ref string) string {
	s.t.Helper()
	return git(s.t, s.repo, "ls-tree", "-r", "--name-only", "refs/saved/"+ref)
}

const (
	savedBranch   = "heads/" + testBranch
	savedSnapshot = "worklode/snapshot"
)

// fakeMeter stands where the runner's meter does: on a unix socket, answering
// for the model and refusing to be a proxy to anywhere but the hosts it knows.
type fakeMeter struct {
	dir   string // holds the socket
	proxy map[string]http.Handler

	mu    sync.Mutex
	keys  []string
	bytes int64
	asked []string // hosts asked of the proxy
}

func newMeter(t *testing.T) *fakeMeter {
	t.Helper()
	// The runner keeps the sockets of all agents under a closed directory.
	parent, err := os.MkdirTemp("", "meter") // not t.TempDir: a socket's path has to be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(parent) })
	m := &fakeMeter{dir: filepath.Join(parent, "1")}
	if err := os.Mkdir(m.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	mode := os.FileMode(0o700)
	if a := agentsAccount(); a != nil {
		mode = 0o710
		if err := os.Chown(parent, -1, a.GID); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(parent, mode); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", filepath.Join(m.dir, SocketName))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(m.dir, SocketName), 0o666); err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: m}
	go srv.Serve(ln) //nolint:errcheck
	t.Cleanup(func() { srv.Close() })
	return m
}

func (m *fakeMeter) sockets(int64) string { return m.dir }

func (m *fakeMeter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect || r.URL.IsAbs() {
		m.mu.Lock()
		m.asked = append(m.asked, r.Host)
		m.mu.Unlock()
		if h := m.proxy[r.Host]; h != nil && r.URL.IsAbs() {
			h.ServeHTTP(w, r)
			return
		}
		http.Error(w, "this host is not allowed", http.StatusForbidden)
		return
	}
	n, _ := io.Copy(io.Discard, r.Body)
	m.mu.Lock()
	m.bytes += n
	m.keys = append(m.keys, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	m.mu.Unlock()
	w.Header().Set("Content-Type", "text/event-stream")
	fmt.Fprint(w, "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
}

func (m *fakeMeter) calls() ([]string, int64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.keys...), m.bytes
}

// testSpec is a launch whose prompt is a script for the stand-in agent.
func testSpec(agentID int64, workspace, script string) runner.Spec {
	return runner.Spec{
		RunID: agentID, AttemptID: 3, // one run per test, so that List sees only its own
		Agent: model.RunAgent{ID: agentID, AttemptID: 3, Purpose: model.AgentBuild},
		Task:  "WL-7", Branch: testBranch, Workspace: workspace,
		Prompt: "Build the task.\n\n" + script,
		Env: map[string]string{
			"LODE_TOKEN": testToken, "LODE_SERVER": "http://worklode.test",
			"ANTHROPIC_AUTH_TOKEN": testMeterKey, "CLAUDE_CODE_MAX_OUTPUT_TOKENS": "32000",
		},
	}
}

func steps(lines ...string) string {
	return "```standin\n" + strings.Join(lines, "\n") + "\n```\n"
}

const doneLine = `result {"outcome": "done", "title": "Fix it", "body": "It was broken.", "note": ""}`

// status returns the one sandbox of a run.
func status(t *testing.T, l runner.Launcher, runID int64) runner.Status {
	t.Helper()
	list, err := l.List(t.Context(), runID)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("run %d has %d sandboxes, want 1: %+v", runID, len(list), list)
	}
	return list[0]
}

func agentLog(workspace string) string {
	b, _ := peek(workspace, logFile)
	return string(b)
}

// eventually waits for a condition, and shows the agent's log when it does not
// come true.
func eventually(t *testing.T, workspace, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(90 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("waited in vain until %s. The log:\n%s", what, agentLog(workspace))
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// ended waits until the agent is dead.
func ended(t *testing.T, l runner.Launcher, spec runner.Spec) runner.Status {
	t.Helper()
	var s runner.Status
	eventually(t, spec.Workspace, "the agent ended", func() bool {
		s = status(t, l, spec.RunID)
		return !s.Alive
	})
	return s
}

func logged(workspace, text string) func() bool {
	return func() bool { return strings.Contains(agentLog(workspace), text) }
}

func start(t *testing.T, l runner.Launcher, spec runner.Spec) {
	t.Helper()
	t.Cleanup(func() {
		ctx := context.Background()
		if err := l.Kill(ctx, spec.Agent.ID); err != nil {
			t.Errorf("kill: %v", err)
		}
		if err := l.Remove(ctx, spec.Agent.ID); err != nil {
			t.Errorf("remove: %v", err)
		}
	})
	if err := l.Start(t.Context(), spec); err != nil {
		t.Fatalf("start: %v", err)
	}
	if _, ok := l.(*Docker); ok {
		workspaces.Store(spec.Workspace, agentName(spec.Agent.ID))
	}
}

// --- what both launchers do the same ------------------------------------------

// launcherTest is one launcher under test. open may be called again for a
// launcher that knows nothing but what the last one left behind. ids are
// unique on this host, so tests of several checkouts do not meet.
type launcherTest struct {
	open func(t *testing.T, m *fakeMeter) runner.Launcher
	id   func() int64
}

func (lt launcherTest) run(t *testing.T) {
	for name, test := range map[string]func(*testing.T){
		"Done":           lt.testDone,
		"Crash":          lt.testCrash,
		"KillMidEdit":    lt.testKillMidEdit,
		"Restart":        lt.testRestart,
		"AskedToFinish":  lt.testAskedToFinish,
		"NoResult":       lt.testNoResult,
		"CarriedOver":    lt.testCarriedOver,
		"Refused":        lt.testRefused,
		"HostileRepo":    lt.testHostileWorkspace,
		"UnknownSandbox": lt.testUnknown,
		"MeterRestarts":  lt.testMeterRestarts,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t)
		})
	}
}

// An agent that works, calls the model, commits and says so.
func (lt launcherTest) testDone(t *testing.T) {
	p, m := newProject(t), newMeter(t)
	l := lt.open(t, m)
	spec := testSpec(lt.id(), p.workspace(t), steps(
		`write a.txt one\n2\nthree\n`, "commit Change a", "call 500 3000", doneLine))
	before := time.Now().Add(-time.Second)
	start(t, l, spec)
	s := ended(t, l, spec)

	if s.ExitCode != 0 || s.Result == nil {
		t.Fatalf("got %+v, want exit 0 and a result. The log:\n%s", s, agentLog(spec.Workspace))
	}
	if want := (runner.Result{Outcome: model.AgentDone, Title: "Fix it", Body: "It was broken."}); *s.Result != want {
		t.Errorf("result = %+v, want %+v", *s.Result, want)
	}
	for what, at := range map[string]time.Time{"started": s.StartedAt, "ended": s.EndedAt, "active": s.ActiveAt} {
		if at.Before(before) || at.After(time.Now().Add(time.Second)) {
			t.Errorf("%s at %v, outside the test", what, at)
		}
	}
	if keys, n := m.calls(); len(keys) != 1 || keys[0] != testMeterKey || n < 3000 {
		t.Errorf("the meter saw keys %v and %d bytes", keys, n)
	}
	got := p.export(t, l, spec.Agent.ID)
	if text := got.file(savedBranch, "a.txt"); text != "one\n2\nthree" {
		t.Errorf("a.txt on the branch = %q", text)
	}
	if refs := got.refs(); len(refs) != 1 {
		t.Errorf("a clean workspace was exported with more than its branch: %v", refs)
	}
	if err := l.Remove(t.Context(), spec.Agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(spec.Workspace); !os.IsNotExist(err) {
		t.Errorf("the workspace is still there: %v", err)
	}
	if list, err := l.List(t.Context(), spec.RunID); err != nil || len(list) != 0 {
		t.Errorf("after Remove, List = %v, %v", list, err)
	}
	// Its log is the one thing that stays.
	kept, err := os.ReadFile(filepath.Join(logsOf(l), fmt.Sprintf("%d.log", spec.Agent.ID)))
	if err != nil || !strings.Contains(string(kept), "worker: finished") {
		t.Errorf("the kept log = %q, %v", kept, err)
	}
}

func logsOf(l runner.Launcher) string {
	switch l := l.(type) {
	case *Docker:
		return l.cfg.Logs
	case *Process:
		return l.cfg.Logs
	}
	return ""
}

// The agent owns its log, so the runner takes only what is safe from it.
func TestKeepLog(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		make func(file string) error
		want string // "" for no file
	}{
		"plain":      {func(f string) error { return os.WriteFile(f, []byte("a\n\x1b[2J\x1b]0;x\x07b\tc\r\n\xff"), 0o600) }, "a\n[2J]0;xb\tc\n?"},
		"long":       {func(f string) error { return os.WriteFile(f, []byte(strings.Repeat("x", maxLog)+"the end"), 0o600) }, strings.Repeat("x", maxLog-7) + "the end"},
		"none":       {func(string) error { return nil }, ""},
		"a link out": {func(f string) error { return os.Symlink(outside, f) }, ""},
		"a pipe":     {func(f string) error { return syscall.Mkfifo(f, 0o600) }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			workspace, dir := t.TempDir(), filepath.Join(t.TempDir(), "logs")
			file := filepath.Join(workspace, logFile)
			if err := errors.Join(os.MkdirAll(filepath.Dir(file), 0o755), tc.make(file)); err != nil {
				t.Fatal(err)
			}
			keepLog(workspace, dir, 7)
			got, err := os.ReadFile(filepath.Join(dir, "7.log"))
			if string(got) != tc.want || (tc.want == "") != errors.Is(err, os.ErrNotExist) {
				t.Errorf("kept %d bytes, %v; want %d", len(got), err, len(tc.want))
			}
		})
	}
}

// An agent that dies says nothing, and its work is still there.
func (lt launcherTest) testCrash(t *testing.T) {
	p, m := newProject(t), newMeter(t)
	l := lt.open(t, m)
	spec := testSpec(lt.id(), p.workspace(t), steps(
		`write c.txt committed\n`, "commit Add c", `append c.txt not committed\n`, doneLine, "crash"))
	start(t, l, spec)
	s := ended(t, l, spec)
	if s.Result != nil || s.ExitCode == 0 {
		t.Errorf("a crash gave exit %d and result %+v", s.ExitCode, s.Result)
	}
	got := p.export(t, l, spec.Agent.ID)
	if text := got.file(savedBranch, "c.txt"); text != "committed" {
		t.Errorf("c.txt on the branch = %q", text)
	}
	if text := got.file(savedSnapshot, "c.txt"); text != "committed\nnot committed" {
		t.Errorf("c.txt in the snapshot = %q", text)
	}
}

// SIGKILL in the middle of an edit loses nothing, and leaves nothing running.
func (lt launcherTest) testKillMidEdit(t *testing.T) {
	p, m := newProject(t), newMeter(t)
	l := lt.open(t, m)
	spec := testSpec(lt.id(), p.workspace(t), steps(
		`write a.txt one\nedited\nthree\n`, `write new/deep.txt untracked\n`, "write noise.log ignored",
		`write staged.txt staged\n`, "sh git add staged.txt && rm b.txt",
		// Goes on in a session of its own, writing all the time.
		"sh setsid bash -c 'while :; do echo x >>busy.txt; sleep 0.01; done' >/dev/null 2>&1 &",
		"sh echo all set", "hang"))
	start(t, l, spec)
	eventually(t, spec.Workspace, "the edits are made", logged(spec.Workspace, `"output": "all set`))

	// A live sandbox can be exported too.
	if text := p.export(t, l, spec.Agent.ID).file(savedSnapshot, "a.txt"); text != "one\nedited\nthree" {
		t.Errorf("a.txt in the live snapshot = %q", text)
	}
	if !status(t, l, spec.RunID).Alive {
		t.Fatal("exporting ended the agent")
	}
	for range 2 { // the second finds nothing to do
		if err := l.Kill(t.Context(), spec.Agent.ID); err != nil {
			t.Fatal(err)
		}
	}
	size := func() int {
		b, err := peek(spec.Workspace, ".worktrees/"+testBranch+"/busy.txt")
		if err != nil {
			t.Fatal(err)
		}
		return len(b)
	}
	at := size()
	time.Sleep(300 * time.Millisecond)
	if size() != at {
		t.Error("something still runs after Kill")
	}
	s := status(t, l, spec.RunID)
	if s.Alive || s.Result != nil || s.ExitCode != 137 {
		t.Errorf("after Kill: %+v", s)
	}
	index, err := peek(spec.Workspace, ".git/worktrees/"+testBranch+"/index")
	if err != nil {
		t.Fatal(err)
	}
	got := p.export(t, l, spec.Agent.ID)
	for name, want := range map[string]string{
		"a.txt": "one\nedited\nthree", "new/deep.txt": "untracked", "staged.txt": "staged",
	} {
		if text := got.file(savedSnapshot, name); text != want {
			t.Errorf("%s in the snapshot = %q, want %q", name, text, want)
		}
	}
	if files := got.files(savedSnapshot); strings.Contains(files, "noise.log") || strings.Contains(files, "b.txt") {
		t.Errorf("the snapshot holds an ignored or a deleted file:\n%s", files)
	}
	if after, _ := peek(spec.Workspace, ".git/worktrees/"+testBranch+"/index"); !bytes.Equal(index, after) {
		t.Error("Export touched the agent's index")
	}
}

// A sandbox outlives its runner, and starting it again changes nothing.
func (lt launcherTest) testRestart(t *testing.T) {
	p, m := newProject(t), newMeter(t)
	first := lt.open(t, m)
	spec := testSpec(lt.id(), p.workspace(t), steps("sh echo started >>times.txt", "sleep 3", "commit Count", doneLine))
	start(t, first, spec)
	if err := first.Start(t.Context(), spec); err != nil {
		t.Fatalf("a second Start: %v", err)
	}
	second := lt.open(t, m)
	if !status(t, second, spec.RunID).Alive {
		t.Fatalf("a new launcher does not see the agent. The log:\n%s", agentLog(spec.Workspace))
	}
	if err := second.Start(t.Context(), spec); err != nil {
		t.Fatalf("Start from a new launcher: %v", err)
	}
	if err := second.Remove(t.Context(), spec.Agent.ID); err == nil {
		t.Fatal("Remove took a running agent")
	}
	s := ended(t, second, spec)
	if s.Result == nil || s.ExitCode != 0 {
		t.Fatalf("got %+v. The log:\n%s", s, agentLog(spec.Workspace))
	}
	if err := second.Start(t.Context(), spec); err != nil { // dead counts as existing
		t.Fatal(err)
	}
	if text := p.export(t, second, spec.Agent.ID).file(savedBranch, "times.txt"); text != "started" {
		t.Errorf("the agent ran more than once: %q", text)
	}
}

// The wrapper asks once more when the agent forgets its result or a commit.
func (lt launcherTest) testAskedToFinish(t *testing.T) {
	p, m := newProject(t), newMeter(t)
	l := lt.open(t, m)
	spec := testSpec(lt.id(), p.workspace(t), steps(`write d.txt d\n`, doneLine)+
		"\n```standin continue\ncommit Add d\n"+doneLine+"\n```\n")
	start(t, l, spec)
	if s := ended(t, l, spec); s.Result == nil {
		t.Fatalf("no result. The log:\n%s", agentLog(spec.Workspace))
	}
	got := p.export(t, l, spec.Agent.ID)
	if got.has(savedSnapshot) || got.file(savedBranch, "d.txt") != "d" {
		t.Errorf("the change is not committed: %v", got.refs())
	}
}

// An agent that never writes a usable result counts as crashed.
func (lt launcherTest) testNoResult(t *testing.T) {
	p, m := newProject(t), newMeter(t)
	l := lt.open(t, m)
	spec := testSpec(lt.id(), p.workspace(t), steps(`result {"outcome": "superb"}`)+
		"\n```standin continue\nresult [1]\n```\n")
	start(t, l, spec)
	if s := ended(t, l, spec); s.Result != nil || s.ExitCode == 0 {
		t.Errorf("got %+v", s)
	}
}

// Work that was not committed when the last agent died is in front of the next
// one, not committed.
func (lt launcherTest) testCarriedOver(t *testing.T) {
	p, m := newProject(t), newMeter(t)
	l := lt.open(t, m)
	ws := p.workspace(t)
	write(t, filepath.Join(ws, "a.txt"), "half done\n")
	write(t, filepath.Join(ws, "e.txt"), "new\n")
	spec := testSpec(lt.id(), ws, steps("sh git status --porcelain", "commit Finish", doneLine))
	start(t, l, spec)
	if s := ended(t, l, spec); s.Result == nil || !logged(ws, `" M a.txt\n?? e.txt\n"`)() {
		t.Fatalf("got %+v. The log:\n%s", s, agentLog(ws))
	}
	if got := p.export(t, l, spec.Agent.ID); got.file(savedBranch, "a.txt") != "half done" || got.file(savedBranch, "e.txt") != "new" {
		t.Error("the change is not on the branch")
	}
}

// Start takes no Spec that would hand over too much or could not work.
func (lt launcherTest) testRefused(t *testing.T) {
	p, m := newProject(t), newMeter(t)
	l := lt.open(t, m)
	for name, change := range map[string]func(*runner.Spec){
		"a credential":  func(s *runner.Spec) { s.Env["GITHUB_TOKEN"] = "x" },
		"a real key":    func(s *runner.Spec) { s.Env["ANTHROPIC_API_KEY"] = "x" },
		"a NUL":         func(s *runner.Spec) { s.Prompt = "a\x00b" },
		"no prompt":     func(s *runner.Spec) { s.Prompt = "" },
		"no agent":      func(s *runner.Spec) { s.Agent.ID = 0 },
		"other branch":  func(s *runner.Spec) { s.Branch = "main" },
		"no workspace":  func(s *runner.Spec) { s.Workspace = filepath.Join(s.Workspace, "missing") },
		"relative path": func(s *runner.Spec) { s.Workspace = "ws" },
	} {
		spec := testSpec(lt.id(), p.workspace(t), steps("hang"))
		change(&spec)
		if err := l.Start(t.Context(), spec); err == nil {
			t.Errorf("%s: Start succeeded", name)
		}
		if list, err := l.List(t.Context(), spec.RunID); err != nil || len(list) != 0 {
			t.Errorf("%s: left %v behind, %v", name, list, err)
		}
	}
}

// Nothing in a workspace gets the host to run, read or wait for anything.
func (lt launcherTest) testHostileWorkspace(t *testing.T) {
	p, m := newProject(t), newMeter(t)
	l := lt.open(t, m)
	outside := t.TempDir()
	write(t, filepath.Join(outside, "secret.txt"), "the host's secret")
	ran := filepath.Join(outside, "ran")
	run := "touch " + ran
	spec := testSpec(lt.id(), p.workspace(t), steps(
		`write kept.txt work\n`,
		// Everything git can be told to run, in the clone and in the worktree.
		"sh cd /; cd - >/dev/null; root=$(git rev-parse --git-common-dir); for h in pre-commit post-index-change reference-transaction post-checkout; do printf '#!/bin/sh\\n"+run+"\\n' >$root/hooks/$h; chmod +x $root/hooks/$h; done; true",
		`sh for k in core.fsmonitor core.sshCommand core.pager diff.external filter.evil.clean filter.evil.smudge filter.evil.process core.editor gpg.program core.alternateRefsCommand uploadpack.packObjectsHook; do git config $k '`+run+`'; done; git config filter.evil.required true; git config alias.add '!`+run+`'; git config core.worktree `+outside,
		`write .gitattributes * filter=evil diff=evil\n`,
		"sh ln -s "+outside+" dir-link; ln -s "+outside+"/secret.txt file-link",
		// A repository inside the worktree, with a config of its own.
		"sh env -i PATH=$PATH HOME=$HOME git init -q sub; cd sub; env -i PATH=$PATH HOME=$HOME git commit -q --allow-empty -m x; git config --file .git/config core.fsmonitor '"+run+"'",
		// A worktree that claims to live elsewhere.
		"sh root=$(readlink -f ../../.git); mkdir $root/worktrees/zz; echo "+outside+"/.git >$root/worktrees/zz/gitdir; cp $root/HEAD $root/worktrees/zz/HEAD",
		// The files the host reads, made into traps.
		"sh rm -f ../../.git/.worklode-result; ln -s "+outside+"/secret.txt ../../.git/.worklode-result",
		"sh mkdir closed; touch closed/f; chmod 000 closed",
		"sh rm -f "+ran, // whatever the agent itself set off is its own affair
		"sh echo trap set", "hang"))
	start(t, l, spec)
	eventually(t, spec.Workspace, "the traps are set", logged(spec.Workspace, `"output": "trap set`))
	if err := l.Kill(t.Context(), spec.Agent.ID); err != nil {
		t.Fatal(err)
	}
	if s := status(t, l, spec.RunID); s.Result != nil {
		t.Errorf("a planted link was read as a result: %+v", s.Result)
	}
	got := p.export(t, l, spec.Agent.ID)
	if text := got.file(savedSnapshot, "kept.txt"); text != "work" {
		t.Errorf("the work is lost: %q", text)
	}
	if all := git(t, got.repo, "rev-list", "--objects", "--all"); strings.Contains(all, "secret.txt") {
		t.Errorf("the bundle holds a file from outside:\n%s", all)
	}
	if text := got.file(savedSnapshot, "file-link"); text != filepath.Join(outside, "secret.txt") {
		t.Errorf("a link was followed: %q", text)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("something from the workspace ran on the host")
	}
	// The traps are real: git on the workspace walks into them.
	trap := spec.Workspace
	if _, err := os.Stat(trap); err != nil {
		trap = t.TempDir()
		dockerOutput(t, "cp", agentName(spec.Agent.ID)+":"+workspacePath+"/.git", trap)
	}
	_ = exec.Command("git", "-c", "safe.directory=*", "-C", trap, "status").Run()
	if _, err := os.Stat(ran); err != nil {
		t.Error("the traps do not work, so this test proves nothing")
	}
	if err := l.Remove(t.Context(), spec.Agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(spec.Workspace); !os.IsNotExist(err) {
		t.Errorf("the workspace is still there: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "secret.txt")); err != nil {
		t.Errorf("Remove followed a link: %v", err)
	}
}

func (lt launcherTest) testUnknown(t *testing.T) {
	l := lt.open(t, newMeter(t))
	id := lt.id()
	if err := l.Kill(t.Context(), id); err != nil {
		t.Errorf("Kill: %v", err)
	}
	if err := l.Remove(t.Context(), id); err != nil {
		t.Errorf("Remove: %v", err)
	}
	if err := l.Export(t.Context(), id, io.Discard); err == nil {
		t.Error("Export of nothing succeeded")
	}
}

// The meter goes away with the runner and comes back on a new socket.
func (lt launcherTest) testMeterRestarts(t *testing.T) {
	p, m := newProject(t), newMeter(t)
	l := lt.open(t, m)
	socket := filepath.Join(m.dir, SocketName)
	if err := os.Rename(socket, socket+".old"); err != nil {
		t.Fatal(err)
	}
	spec := testSpec(lt.id(), p.workspace(t), steps("sh echo calling", "call 100", doneLine))
	start(t, l, spec)
	eventually(t, spec.Workspace, "the agent calls", logged(spec.Workspace, `"output": "calling`))
	time.Sleep(time.Second)
	if err := os.Rename(socket+".old", socket); err != nil {
		t.Fatal(err)
	}
	if s := ended(t, l, spec); s.Result == nil {
		t.Fatalf("got %+v. The log:\n%s", s, agentLog(spec.Workspace))
	}
	if keys, _ := m.calls(); len(keys) != 1 {
		t.Errorf("the meter saw %d calls", len(keys))
	}
}

// --- without any sandbox --------------------------------------------------------

func TestReadResultRefusesOddFiles(t *testing.T) {
	good, _ := json.Marshal(runner.Result{Outcome: model.AgentBlocked, Note: "need a key"})
	for name, make := range map[string]struct {
		file func(name string) error
		want bool
	}{
		"good":      {func(n string) error { return os.WriteFile(n, good, 0o644) }, true},
		"half":      {func(n string) error { return os.WriteFile(n, good[:10], 0o644) }, false},
		"empty":     {func(n string) error { return os.WriteFile(n, nil, 0o644) }, false},
		"huge":      {func(n string) error { return os.WriteFile(n, bytes.Repeat([]byte(" "), maxResult+1), 0o644) }, false},
		"directory": {func(n string) error { return os.Mkdir(n, 0o755) }, false},
		"pipe":      {func(n string) error { return exec.Command("mkfifo", n).Run() }, false},
	} {
		ws := t.TempDir()
		if err := os.Mkdir(filepath.Join(ws, ".git"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := make.file(filepath.Join(ws, resultFile)); err != nil {
			t.Fatal(err)
		}
		if got := readResult(ws); (got != nil) != make.want {
			t.Errorf("%s: got %+v", name, got)
		}
	}
}
