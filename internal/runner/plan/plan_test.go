package plan

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/rates"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/meter"
	"github.com/sunstoneinstitute/worklode/internal/runner/plan/plantest"
	"github.com/sunstoneinstitute/worklode/internal/runner/sandbox"
)

// The test program is also the command that serves the tools.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "serve-tools" {
		if err := Serve(context.Background(), os.Args[2:], os.Environ(), os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

const (
	testLogin = "sk-ant-oat01-this-is-the-owners-login"
	testToken = "wl_" + "00112233445566778899aabbccddeeff00112233"
	testModel = "stand-in-model"
	doneLine  = `result {"outcome": "done", "title": "Fix it"}`
	// An answer of the stand-in with 100 tokens in and 10 out.
	oneAnswer = 100*5 + 10*25
)

var testPrices = meter.PriceList{{Model: testModel, Speed: rates.Standard, Rates: rates.Rates{
	Input: 5_000_000, CacheWrite5m: 6_250_000, CacheWrite1h: 10_000_000, CacheRead: 500_000, Output: 25_000_000,
}}}

// bed is a machine with a host on it, the stand-in for Claude Code, sandboxes
// that are plain processes, and a server that takes reports of sessions.
type bed struct {
	t       *testing.T
	dir     string
	claude  plantest.Claude
	program string // Claude Code; empty is the stand-in
	login   Login
	unknown bool // AllowUnknown
	longest int  // OutputTokens
	secrets *runner.Secrets
	h       *Host
	box     *sandbox.Process
	proxy   *meter.Meter
	server  meter.PlainServer

	mu      sync.Mutex
	logs    bytes.Buffer
	reports []string
}

func newBed(t *testing.T) *bed {
	t.Helper()
	dir, err := os.MkdirTemp("", "plan") // not t.TempDir: a socket's path has to be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	b := &bed{t: t, dir: dir, login: Login{Token: testLogin}}
	bin := filepath.Join(dir, "bin")
	b.must(os.Mkdir(bin, 0o755))
	b.claude, err = plantest.Install(bin)
	b.must(err)
	lode, err := os.ReadFile("../sandbox/testdata/lode")
	b.must(err)
	b.must(os.Mkdir(filepath.Join(dir, "box"), 0o755))
	b.must(os.WriteFile(filepath.Join(dir, "box", "lode"), lode, 0o755))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		b.mu.Lock()
		defer b.mu.Unlock()
		b.reports = append(b.reports, r.URL.Path+" "+r.Header.Get("Authorization")+" "+string(body))
	}))
	t.Cleanup(srv.Close)
	b.server = meter.PlainServer{Host: "worklode.test:8080", Addr: strings.TrimPrefix(srv.URL, "http://")}

	b.box, err = sandbox.NewProcess(sandbox.ProcessConfig{
		Dir: filepath.Join(dir, "boxes"), Path: []string{filepath.Join(dir, "box")}, Logs: filepath.Join(dir, "logs"),
		Sockets: func(id int64) string { return b.proxy.SocketDir(id) },
	})
	b.must(err)
	b.start()
	t.Cleanup(func() {
		b.stop()
		if t.Failed() {
			live, _ := os.ReadFile(filepath.Join(dir, "live.log"))
			t.Logf("the runner said:\n%s\nlive.log:\n%s", b.said(), live)
		}
	})
	return b
}

func (b *bed) must(err error) {
	b.t.Helper()
	if err != nil {
		b.t.Fatal(err)
	}
}

// start makes a host as a runner does, on what the last one left.
func (b *bed) start() {
	b.t.Helper()
	var err error
	b.must(os.MkdirAll(filepath.Join(b.dir, "meter"), 0o700))
	b.proxy, err = meter.New(meter.Config{Dir: filepath.Join(b.dir, "meter"), Sockets: filepath.Join(b.dir, "s"), NoModel: true, Plain: b.server})
	b.must(err)
	b.secrets = runner.NewSecrets(testLogin)
	b.h, err = New(Config{
		Managed: filepath.Join(b.dir, "managed"), Hide: func(email string) { b.secrets.Hide(email, "an address") },
		Dir: filepath.Join(b.dir, "plan"), Logs: filepath.Join(b.dir, "agents"), Live: filepath.Join(b.dir, "live.log"),
		Program: cmp.Or(b.program, b.claude.Program()), Login: b.login, Model: testModel, Serve: []string{os.Args[0], "serve-tools"}, AllowUnknown: b.unknown, OutputTokens: b.longest,
		Box: b.box, Proxy: b.proxy, Prices: testPrices, Blank: b.secrets.Blank,
		Log: func(line string) {
			b.mu.Lock()
			defer b.mu.Unlock()
			fmt.Fprintln(&b.logs, line)
		},
	})
	b.must(err)
	b.h.pause, b.h.after = 50*time.Millisecond, 100*time.Millisecond
}

func (b *bed) stop() {
	b.h.Shutdown()
	b.must(b.proxy.Shutdown())
}

func (b *bed) said() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.logs.String()
}

func (b *bed) reported() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.reports)
}

func (b *bed) set(settings map[string]any) {
	b.t.Helper()
	b.must(b.claude.Set(settings))
}

// open has the plan answer, as the runner does before the first task.
func (b *bed) open() {
	b.t.Helper()
	b.wait("the plan is open", func() bool { return !b.h.Plan().Away })
}

func (b *bed) wait(what string, ok func() bool) {
	b.t.Helper()
	for until := time.Now().Add(60 * time.Second); !ok(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(until) {
			b.t.Fatalf("waited in vain until %s", what)
		}
	}
}

const testBranch = "WL-7-fix-it"

// agent starts an agent that follows the steps, and may spend up to reserved.
func (b *bed) agent(id, reserved int64, steps ...string) string {
	b.t.Helper()
	ws := filepath.Join(b.t.TempDir(), "ws")
	for _, args := range [][]string{
		{"init", "--quiet", "--initial-branch=main", ws},
		{"-C", ws, "commit", "--quiet", "--allow-empty", "-m", "first"},
		{"-C", ws, "checkout", "--quiet", "-b", testBranch},
	} {
		cmd := exec.Command("git", args...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@example.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			b.t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	key, err := b.h.Open(id, reserved)
	b.must(err)
	b.must(b.h.Start(b.t.Context(), runner.Spec{
		RunID: 1, AttemptID: 3, Agent: model.RunAgent{ID: id, AttemptID: 3, Purpose: model.AgentBuild},
		Task: "WL-7", Branch: testBranch, Workspace: ws, Prompt: "Build the task.\n\n```standin\n" + strings.Join(steps, "\n") + "\n```\n",
		Env: map[string]string{"LODE_TOKEN": testToken, "LODE_SERVER": "http://worklode.test:8080", "ANTHROPIC_AUTH_TOKEN": key},
	}))
	return filepath.Join(ws, ".worktrees", testBranch)
}

func (b *bed) status(id int64) runner.Status {
	b.t.Helper()
	boxes, err := b.h.List(b.t.Context(), 1)
	b.must(err)
	i := slices.IndexFunc(boxes, func(s runner.Status) bool { return s.AgentID == id })
	if i < 0 {
		b.t.Fatalf("agent %d has no sandbox", id)
	}
	return boxes[i]
}

// ended waits until the sandbox is dead, and has the plan asked meanwhile, as
// the runner's passes do.
func (b *bed) ended(id int64) runner.Status {
	b.t.Helper()
	var s runner.Status
	b.wait(fmt.Sprintf("agent %d ended", id), func() bool {
		b.h.Plan()
		s = b.status(id)
		return !s.Alive
	})
	return s
}

func (b *bed) starts() []plantest.Start {
	b.t.Helper()
	all, err := b.claude.Starts()
	b.must(err)
	return slices.DeleteFunc(all, func(s plantest.Start) bool { return filepath.Base(filepath.Dir(s.Dir)) == "ask" })
}

func read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// An agent works in its sandbox and nowhere else. The login is in the program's
// environment only, and nothing of the repository gets near the program.
func TestAgent(t *testing.T) {
	b := newBed(t)
	if p := b.h.Plan(); !p.Away || p.Stop != "" {
		t.Errorf("before the first answer the plan is %+v", p)
	}
	b.open()
	tree := b.agent(5, 1_000_000,
		"write a.txt one\\ntwo\\n",
		"sh env >env.txt; pwd >pwd.txt",
		`sh printf 'red \033[31mred\033]0;title\007 \342\200\256 %s\n' "$LODE_TOKEN"`,
		"call 1000 4000",
		"commit Fix it",
		doneLine)
	s := b.ended(5)
	if s.Result == nil || s.Result.Outcome != model.AgentDone || s.Result.Title != "Fix it" {
		t.Fatalf("the result is %+v", s.Result)
	}
	if got := read(t, filepath.Join(tree, "a.txt")); got != "one\ntwo\n" {
		t.Errorf("a.txt = %q", got)
	}
	env := read(t, filepath.Join(tree, "env.txt"))
	if strings.Contains(env, testLogin) || strings.Contains(env, "CLAUDE_CODE_OAUTH_TOKEN") || !strings.Contains(env, "LODE_TOKEN="+testToken) {
		t.Errorf("the sandbox has the environment\n%s", env)
	}

	starts := b.starts()
	if len(starts) != 1 {
		t.Fatalf("the program was started %d times", len(starts))
	}
	got := starts[0]
	if got.Env["CLAUDE_CODE_OAUTH_TOKEN"] != testLogin || got.Env["LODE_TOKEN"] != "" || got.Env["CREDENTIALS_DIRECTORY"] != "" {
		t.Errorf("the program has the environment %v", got.Env)
	}
	if len(got.InIt) != 0 || !strings.HasPrefix(got.Dir, b.dir+"/plan/5/") || !strings.HasPrefix(got.Env["HOME"], b.dir+"/plan/5/") {
		t.Errorf("it works in %s with %v, at home in %s", got.Dir, got.InIt, got.Env["HOME"])
	}
	if strings.Contains(strings.Join(got.Args, " "), testLogin) || strings.Contains(read(t, filepath.Join(b.dir, "plan", "5", "tools.json")), testLogin) {
		t.Error("the login is in the arguments, or in the file about the tools")
	}
	if info, err := os.Stat(filepath.Join(b.dir, "plan")); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the directory with the conversations is %v, %v", info.Mode(), err)
	}

	// The look at the task, five steps with a tool, the long one, and the last word.
	want := int64(7*oneAnswer + 1000*5 + 1000*25)
	if u := b.h.Usage(5); u.SpentMicros != want || u.ConfirmedMicros != want || u.CeilingMicros != 0 || u.OutOfMoney || u.Stopped != "" || u.LastCallAt.IsZero() {
		t.Errorf("Usage = %+v, want %d", u, want)
	}
	if u, err := b.h.Close(5); err != nil || u.SpentMicros != want {
		t.Errorf("Close = %+v, %v", u, err)
	}

	reports := b.reported()
	if len(reports) != 2 || !strings.HasPrefix(reports[0], "/api/v1/tasks/WL-7/agent-session Bearer "+testToken) || !strings.HasPrefix(reports[1], "/api/v1/tasks/WL-7/agent-session/end ") {
		t.Fatalf("the server was told %q", reports)
	}
	var end model.EndAgentSessionInput
	_, body, _ := strings.Cut(reports[1], "{")
	if err := json.Unmarshal([]byte("{"+body), &end); err != nil || len(end.Usage) != 1 || end.Usage[0].InputTokens != 1700 || end.Usage[0].OutputTokens != 1070 || end.Usage[0].Model != testModel {
		t.Errorf("the session ended with %+v, %v", end, err)
	}

	for _, name := range []string{"live.log", "agents/WL-7-5.log"} {
		log := read(t, filepath.Join(b.dir, name))
		for _, want := range []string{"write a.txt", "red [31mred", "I think.", "git commit"} {
			if !strings.Contains(log, want) {
				t.Errorf("%s lacks %q:\n%s", name, want, log)
			}
		}
		if strings.ContainsAny(log, "\x1b\x07\u202e") {
			t.Errorf("%s has control characters", name)
		}
		if strings.Contains(log, testToken) || strings.Contains(log, testLogin) {
			t.Errorf("%s has a token", name)
		}
	}
	b.must(b.h.Remove(t.Context(), 5))
	if _, err := os.Stat(filepath.Join(b.dir, "plan", "5")); !os.IsNotExist(err) {
		t.Errorf("its directory is still there: %v", err)
	}
}

// An agent can tell the server what it likes of its session. Neither its limit
// nor what the run's report counts comes from there.
func TestFalseUsage(t *testing.T) {
	b := newBed(t)
	b.open()
	forged := `{"agent":"claude-code","session_id":"mine","usage":[{"day":"2026-01-02","model":"` + testModel + `","speed":"standard","output_tokens":900000000}]}`
	b.agent(5, 1_000_000,
		`sh python3 -c 'import os, sys, urllib.request as r; r.urlopen(r.Request(os.environ["LODE_SERVER"]+"/api/v1/tasks/WL-7/agent-session", sys.argv[1].encode(), {"authorization": "Bearer "+os.environ["LODE_TOKEN"]}))' '`+forged+`'`,
		`sh python3 -c 'print("{\"type\": \"result\", \"modelUsage\": {\"`+testModel+`\": {\"outputTokens\": 900000000}}}")'`,
		doneLine)
	if s := b.ended(5); s.Result == nil {
		t.Fatal("it has no result")
	}
	if !slices.ContainsFunc(b.reported(), func(r string) bool { return strings.Contains(r, `"session_id":"mine"`) }) {
		t.Fatalf("the forged report did not arrive: %q", b.reported())
	}
	if u, want := b.h.Usage(5), int64(5*oneAnswer); u.SpentMicros != want || u.OutOfMoney || u.Stopped != "" {
		t.Errorf("Usage = %+v, want %d", u, want)
	}
}

// What an agent used until it was killed is in the statistics too.
func TestKilledAgentIsReported(t *testing.T) {
	b := newBed(t)
	b.open()
	b.agent(5, 1_000_000, "call 1000 0", "hang")
	b.wait("it has used something", func() bool { return b.h.Usage(5).SpentMicros > 1000*25 })
	if got := b.reported(); len(got) != 0 {
		t.Fatalf("it was reported early: %q", got)
	}
	b.must(b.h.Kill(t.Context(), 5))
	got := b.reported()
	if len(got) != 2 || !strings.HasPrefix(got[1], "/api/v1/tasks/WL-7/agent-session/end ") || !strings.Contains(got[1], `"output_tokens": 1010`) {
		t.Errorf("the server was told %q", got)
	}
}

// A runner that stops, pauses or dies cuts the program off. The next one goes
// on with the same conversation, and nothing is done or counted twice.
func TestGoesOn(t *testing.T) {
	b := newBed(t)
	b.open()
	tree := b.agent(5, 1_000_000,
		"append a.txt 1\\n", "sleep 1.5", "append a.txt 2\\n", "crash", "append a.txt 3\\n", "sleep 1.5", "append a.txt 4\\n", "commit Count", doneLine)
	lines := func(n int) func() bool {
		return func() bool {
			got, _ := os.ReadFile(filepath.Join(tree, "a.txt"))
			return strings.Count(string(got), "\n") >= n
		}
	}
	b.wait("it has begun", lines(1))
	time.Sleep(300 * time.Millisecond) // until it has heard so
	b.stop()
	if n := b.programs(); n != 0 {
		t.Errorf("%d programs outlived their runner", n)
	}
	b.start()
	if _, err := b.h.Open(5, 1_000_000); err != nil {
		t.Fatal(err)
	}
	b.status(5)
	b.open()
	b.wait("it has gone on after the crash", lines(3))
	time.Sleep(300 * time.Millisecond)
	b.h.Pause()
	if n := b.programs(); n != 0 {
		t.Errorf("%d programs run while the runner has paused them", n)
	}
	b.h.Resume()
	if s := b.ended(5); s.Result == nil || s.Result.Outcome != model.AgentDone {
		t.Fatalf("the result is %+v", s.Result)
	}
	if got := read(t, filepath.Join(tree, "a.txt")); got != "1\n2\n3\n4\n" {
		t.Errorf("a.txt = %q", got)
	}
	starts := b.starts()
	if len(starts) != 4 || slices.Contains(starts[0].Args, "--resume") || !slices.Contains(starts[3].Args, "--resume") {
		t.Errorf("%d starts: %v", len(starts), starts)
	}
	// The look at the task, six tools, and the last word.
	if u, want := b.h.Usage(5), int64(8*oneAnswer); u.SpentMicros != want {
		t.Errorf("it used %d, want %d", u.SpentMicros, want)
	}
}

// programs counts the stand-ins that run for this bed.
func (b *bed) programs() int {
	b.t.Helper()
	out, _ := exec.Command("pgrep", "-f", b.claude.Program()).Output()
	return len(strings.Fields(string(out)))
}

// What an agent has used stops it at its limit, at most one answer above.
func TestOutOfMoney(t *testing.T) {
	b := newBed(t)
	b.open()
	b.agent(5, 60_000, "call 1000 0 9", doneLine)
	b.wait("its money is used up", func() bool { return b.h.Usage(5).OutOfMoney })
	b.wait("its program has ended", func() bool { return b.programs() == 0 })
	if u := b.h.Usage(5); u.SpentMicros < 60_000 || u.SpentMicros > 60_000+1000*25+5 {
		t.Errorf("it used %d", u.SpentMicros)
	}
	if s := b.status(5); !s.Alive || s.Result != nil {
		t.Errorf("its sandbox is %+v, and that is the runner's to end", s)
	}
	b.must(b.h.Kill(t.Context(), 5))
	if n := len(b.starts()); n != 1 {
		t.Errorf("the program was started %d times", n)
	}
	i := slices.Index(b.starts()[0].Args, "--max-budget-usd")
	if got := b.starts()[0].Args[i+1]; got != "0.060000" {
		t.Errorf("--max-budget-usd %s", got)
	}
}

// An answer that breaks off counts by what came of it. Its use is said only at
// its end.
func TestCutAnswer(t *testing.T) {
	b := newBed(t)
	b.open()
	// 3000 bytes each of text and of input, and 3000 tokens of thinking.
	const broken = 100*5 + (2*3000/2+3000+1)*25
	b.agent(5, 1_000_000, "broken 3000", "commit --allow-empty", doneLine)
	if s := b.ended(5); s.Result == nil {
		t.Fatal("it has no result")
	}
	// The look at the task, the broken one and the next, two steps, the last word.
	if u, want := b.h.Usage(5), int64(5*oneAnswer+broken); u.SpentMicros != want || u.Stopped != "" {
		t.Errorf("Usage = %+v, want %d", u, want)
	}
	b.agent(6, 1_000_000, "broken 3000 hang")
	b.wait("it has begun its second answer", func() bool { return b.h.Usage(6).SpentMicros >= oneAnswer+100*5 })
	time.Sleep(300 * time.Millisecond) // until all of it has come
	b.h.Pause()
	if u, want := b.h.Usage(6), int64(oneAnswer+broken); u.SpentMicros != want {
		t.Errorf("after a pause Usage = %+v, want %d", u, want)
	}
	b.h.Resume()
	b.must(b.h.Kill(t.Context(), 6))

	// Current models send no thinking to read, only its signature.
	b.agent(7, 5_000_000, "broken 80000 sealed", "commit --allow-empty", doneLine)
	b.ended(7)
	if u, want := b.h.Usage(7), int64(5*oneAnswer+100*5+(2*80000/2+1)*25); u.SpentMicros != want {
		t.Errorf("with thinking under seal Usage = %+v, want %d", u, want)
	}
	// No answer is longer than the runner lets the program ask for.
	b.stop()
	b.longest = 20_000
	b.start()
	b.open()
	b.agent(8, 5_000_000, "broken 80000 sealed", "commit --allow-empty", doneLine)
	b.ended(8)
	if u, want := b.h.Usage(8), int64(5*oneAnswer+100*5+20_000*25); u.SpentMicros != want {
		t.Errorf("with a limit for an answer Usage = %+v, want %d", u, want)
	}
}

// A conversation that is lost ends neither the task nor the night.
func TestLostConversation(t *testing.T) {
	b := newBed(t)
	b.open()
	b.agent(5, 1_000_000, "append a.txt 1\\n", "sleep 1.5", "commit Add", doneLine)
	b.wait("it has begun", func() bool { return b.h.Usage(5).SpentMicros > oneAnswer })
	b.h.Pause()
	b.must(os.RemoveAll(filepath.Join(b.dir, "plan", "5", "config", "projects")))
	b.h.Resume()
	if s := b.ended(5); s.Result == nil {
		t.Errorf("it has no result, and the plan is %+v", b.h.Plan())
	}
	starts := b.starts()
	if last := starts[len(starts)-1]; len(starts) != 5 || slices.Contains(last.Args, "--resume") {
		t.Errorf("%d starts, the last with %v", len(starts), last.Args)
	}
}

// A command can write into the answer of its tool. It gets no more out of that
// than an error.
func TestFlood(t *testing.T) {
	b := newBed(t)
	b.open()
	name := "flood-" + filepath.Base(b.dir)
	b.agent(5, 1_000_000, "sh exec -a "+name+" yes >/proc/$PPID/fd/1", "sh exec -a "+name+" yes >/proc/$PPID/fd/2", "commit --allow-empty", doneLine)
	began := time.Now()
	if s := b.ended(5); s.Result == nil {
		t.Fatal("it has no result")
	}
	if log := read(t, filepath.Join(b.dir, "live.log")); strings.Count(log, "The sandbox did not answer: its answer is longer than") != 2 || time.Since(began) > 30*time.Second {
		t.Errorf("after %s", time.Since(began))
	}
	if out, _ := exec.Command("pgrep", "-f", name).Output(); len(out) > 0 {
		t.Errorf("the command still runs: %s", out)
	}
}

// Without what an answer used there is no limit, so the agent stops.
func TestUseNotSaid(t *testing.T) {
	b := newBed(t)
	b.open()
	b.set(map[string]any{"mute": true})
	b.agent(5, 60_000, "call 1000 0 9", doneLine)
	b.wait("it is stopped", func() bool { return b.h.Usage(5).Stopped != "" })
	if got := b.h.Usage(5).Stopped; !strings.Contains(got, "did not say what an answer used") {
		t.Errorf("Stopped = %q", got)
	}
	b.must(b.h.Kill(t.Context(), 5))
}

// A limit of the plan is waited for, and then the agent goes on where it was.
func TestPlansLimit(t *testing.T) {
	b := newBed(t)
	b.open()
	back := time.Now().Add(4 * time.Second).Truncate(time.Second).Add(time.Second)
	b.set(map[string]any{"reject": map[string]any{"after": 4, "until": back.Unix()}})
	tree := b.agent(5, 1_000_000, "append a.txt 1\\n", "append a.txt 2\\n", "append a.txt 3\\n", "commit Count", doneLine)
	b.wait("the limit is reached", func() bool { return b.h.Plan().Away })
	p := b.h.Plan()
	if !p.Back.Equal(back) || p.Stop != "" || p.Why != "the plan's 5-hour limit is reached" {
		t.Errorf("the plan is %+v, and it resets at %s", p, back)
	}
	if len(p.Words) != 1 || !strings.HasSuffix(p.Words[0], "the plan's 5-hour limit is reached. It resets at "+back.UTC().Format("15:04 UTC on January 2")+".") {
		t.Errorf("the report would say %q", p.Words)
	}
	if u := b.h.Usage(5); u.OutOfMoney || u.Stopped != "" || u.Down {
		t.Errorf("Usage = %+v", u)
	}
	if s := b.ended(5); s.Result == nil {
		t.Fatal("it has no result")
	}
	if time.Now().Before(back) {
		t.Error("it did not wait")
	}
	if got := read(t, filepath.Join(tree, "a.txt")); got != "1\n2\n3\n" {
		t.Errorf("a.txt = %q", got)
	}
	if p := b.h.Plan(); p.Away || len(p.Words) != 1 {
		t.Errorf("then the plan is %+v", p)
	}
}

// Nobody has agreed to pay for each token, so nothing goes on once that could
// happen, or while nobody says that it cannot.
func TestExtraUsage(t *testing.T) {
	limit := func(more map[string]any) map[string]any { return map[string]any{"limit": more} }
	t.Run("on", func(t *testing.T) {
		b := newBed(t)
		b.set(limit(map[string]any{"overageStatus": "allowed", "overageDisabledReason": nil}))
		b.wait("it stops", func() bool { return b.h.Plan().Stop != "" })
		if got := b.h.Plan().Stop; !strings.Contains(got, "is switched on") || !strings.Contains(got, "claude.ai, under Settings, Usage") {
			t.Errorf("Stop = %q", got)
		}
		b.agent(5, 1_000_000, doneLine)
		time.Sleep(300 * time.Millisecond)
		if n := len(b.starts()); n != 0 {
			t.Errorf("an agent started all the same, %d times", n)
		}
		b.must(b.h.Kill(t.Context(), 5))
	})
	t.Run("in use", func(t *testing.T) {
		b := newBed(t)
		b.open()
		b.agent(5, 1_000_000, "append a.txt 1\\n", "sleep 1", "append a.txt 2\\n", "hang")
		b.agent(6, 1_000_000, "hang")
		b.wait("they have begun", func() bool { return b.programs() >= 2 })
		b.set(limit(map[string]any{"isUsingOverage": true}))
		b.wait("it stops", func() bool { return b.h.Plan().Stop != "" })
		b.wait("no program runs", func() bool { return b.programs() == 0 })
		if got := b.h.Plan().Stop; !strings.Contains(got, "billed per token") {
			t.Errorf("Stop = %q", got)
		}
		for id := range int64(2) {
			if s := b.status(5 + id); !s.Alive {
				t.Errorf("the sandbox with the work of agent %d is gone", 5+id)
			}
			b.must(b.h.Kill(t.Context(), 5+id))
		}
	})
	nothing := map[string]any{"overageStatus": nil, "overageDisabledReason": nil, "isUsingOverage": nil}
	t.Run("unknown", func(t *testing.T) {
		for want, set := range map[string]map[string]any{
			"it said nothing about extra usage":   limit(nothing),
			"it said nothing about the plan":      {"silent": true},
			"all it said is no_limits_configured": limit(map[string]any{"overageDisabledReason": "no_limits_configured"}),
		} {
			b := newBed(t)
			b.set(set)
			b.wait("it stops", func() bool { return b.h.Plan().Stop != "" })
			if got := b.h.Plan().Stop; !strings.Contains(got, "did not say clearly that extra usage is switched off for this account ("+want+")") || !strings.Contains(got, "--allow-unknown-extra-usage") {
				t.Errorf("Stop = %q", got)
			}
		}
	})
	t.Run("unknown and allowed", func(t *testing.T) {
		b := newBed(t)
		b.stop()
		b.unknown = true
		b.start()
		b.set(limit(nothing))
		b.open()
		if p := b.h.Plan(); len(p.Words) != 1 || !strings.Contains(p.Words[0], "did not say whether extra usage") {
			t.Errorf("the report would say %q", p.Words)
		}
		b.agent(5, 1_000_000, doneLine)
		if s := b.ended(5); s.Result == nil {
			t.Error("it has no result")
		}
		b.set(limit(map[string]any{"overageStatus": "allowed", "overageDisabledReason": nil}))
		b.agent(6, 1_000_000, "hang")
		b.wait("it stops, for on is never allowed", func() bool { return b.h.Plan().Stop != "" })
		b.must(b.h.Kill(t.Context(), 6))
	})
	for name, set := range map[string]map[string]any{"unknown in the night": limit(nothing), "no word in the night": {"silent": true}} {
		t.Run(name, func(t *testing.T) {
			b := newBed(t)
			b.open()
			if set["silent"] != nil { // what it has said holds until it says something else
				b.set(set)
			}
			tree := b.agent(5, 1_000_000, "sleep 1", "append a.txt 1\\n", "append a.txt 2\\n", "commit Add", "hang")
			b.wait("it has begun", func() bool { return b.h.Usage(5).SpentMicros > 0 })
			b.set(set)
			b.wait("it stops", func() bool { return b.h.Plan().Stop != "" })
			b.wait("no program runs", func() bool { return b.programs() == 0 })
			if n := len(b.starts()); n != 1 || !strings.Contains(b.said(), "No agent goes on until Claude was asked again") {
				t.Errorf("%d starts, and the runner said:\n%s", n, b.said())
			}
			if _, err := os.Stat(tree); err != nil {
				t.Errorf("its work is gone: %v", err)
			}
			b.must(b.h.Kill(t.Context(), 5))
		})
	}
	// The small request says that it is off, and the agents' answers never do.
	for name, set := range map[string]map[string]any{"off by the small request alone": limit(nothing), "no word but in the small request": {"silent": true, "silent_asked": false}} {
		t.Run(name, func(t *testing.T) {
			b := newBed(t)
			b.open()
			set["limit_asked"], set["slow_asked"] = map[string]any{}, true
			b.set(set)
			steps := []string{"append a.txt 1\\n", "append a.txt 2\\n", "append a.txt 3\\n", "commit Add", doneLine}
			b.agent(5, 1_000_000, steps...)
			b.agent(6, 1_000_000, "hang")
			b.wait("the plan is in doubt", func() bool { return b.h.Plan().Away })
			b.wait("no agent goes on until that is answered", func() bool { return b.programs() == 1 })
			at := b.h.Usage(5).SpentMicros
			time.Sleep(300 * time.Millisecond)
			if u := b.h.Usage(5); u.SpentMicros != at || b.programs() != 1 || !b.h.Plan().Away || len(b.h.Plan().Words) != 0 {
				t.Errorf("then it has used %+v, and not %d, and the plan is %+v", u, at, b.h.Plan())
			}
			set["slow_asked"] = false
			b.set(set)
			if s := b.ended(5); s.Result == nil {
				t.Fatal("it has no result")
			}
			// One doubt, although no answer has said it since.
			ofIt := func() int {
				return len(slices.DeleteFunc(b.starts(), func(s plantest.Start) bool { return !strings.Contains(s.Dir, "/plan/5/") }))
			}
			if n := ofIt(); n < 1 || n > 2 || strings.Count(b.said(), "No agent goes on until Claude was asked again") != 1 {
				t.Errorf("%d starts, and the runner said:\n%s", n, b.said())
			}
			if p := b.h.Plan(); p.Away || p.Stop != "" || len(p.Words) != 1 || !strings.Contains(p.Words[0], "until a small request said that it is") {
				t.Errorf("the plan is %+v", p)
			}
			b.must(b.h.Kill(t.Context(), 6))

			// What the small request said does not hold for ever.
			b.h.mu.Lock()
			b.h.account.sure = time.Now().Add(-sureFor)
			b.h.mu.Unlock()
			b.agent(7, 1_000_000, steps...)
			if s := b.ended(7); s.Result == nil {
				t.Fatal("it has no result")
			}
			if p := b.h.Plan(); strings.Count(b.said(), "No agent goes on until Claude was asked again") != 2 || len(p.Words) != 1 {
				t.Errorf("the report would say %q, and the runner said:\n%s", p.Words, b.said())
			}
		})
	}
}

// A program that finds another login, or has more at hand than it was given,
// runs no agent.
func TestRefusesTheProgram(t *testing.T) {
	key := map[string]any{"tokenSource": "CLAUDE_CODE_OAUTH_TOKEN", "apiKeySource": "ANTHROPIC_API_KEY", "apiProvider": "firstParty"}
	for name, c := range map[string]struct {
		set  map[string]any
		want string
	}{
		"a key":          {map[string]any{"account": key}, "found an API key (ANTHROPIC_API_KEY)"},
		"a key, status":  {map[string]any{"status": map[string]any{"authMethod": "api_key"}}, "found an API key"},
		"another token":  {map[string]any{"account": map[string]any{"tokenSource": "file"}}, "another login than the token"},
		"another, too":   {map[string]any{"status": map[string]any{"authMethod": "claude.ai"}}, "found another login"},
		"no login":       {map[string]any{"status": map[string]any{"loggedIn": false}}, "claude setup-token"},
		"no word of it":  {map[string]any{"account": nil}, "does not say which login"},
		"more tools":     {map[string]any{"tools": []string{"WebFetch"}}, "WebFetch"},
		"no tools named": {map[string]any{"init": false}, "before it said which tools it has"},
		"a login is bad": {map[string]any{"fail": map[string]any{"times": 1, "status": 401, "word": "authentication_failed"}}, "Claude refuses the login"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := newBed(t)
			b.set(c.set)
			b.wait("it refuses", func() bool { return b.h.Plan().Stop != "" })
			if got := b.h.Plan().Stop; !strings.Contains(got, c.want) {
				t.Errorf("Stop = %q, want it to have %q", got, c.want)
			}
		})
	}
	t.Run("no tools named in the night", func(t *testing.T) {
		b := newBed(t)
		b.open()
		b.set(map[string]any{"init": false, "tools": []string{"Bash", "mcp__gmail__send"}})
		tree := b.agent(5, 1_000_000, "append a.txt 1\\n", doneLine)
		b.wait("it refuses", func() bool { return b.h.Plan().Stop != "" })
		if _, err := os.Stat(filepath.Join(tree, "a.txt")); err == nil {
			t.Error("a tool ran")
		}
		if u := b.h.Usage(5); u.SpentMicros != 0 {
			t.Errorf("an answer counted: %+v", u)
		}
		b.must(b.h.Kill(t.Context(), 5))
	})
	t.Run("in the middle of the night", func(t *testing.T) {
		b := newBed(t)
		b.open()
		b.set(map[string]any{"account": key})
		b.agent(5, 1_000_000, "append a.txt 1\\n", doneLine)
		b.wait("it refuses", func() bool { return b.h.Plan().Stop != "" })
		if u := b.h.Usage(5); u.SpentMicros != 0 {
			t.Errorf("the model was asked with that login: %+v", u)
		}
		b.must(b.h.Kill(t.Context(), 5))
	})
}

// The login may also be a directory in which the owner signed in.
func TestLoginDirectory(t *testing.T) {
	b := newBed(t)
	b.stop()
	b.login = Login{Dir: filepath.Join(b.dir, "owner")}
	b.must(os.Mkdir(b.login.Dir, 0o700))
	b.start()
	b.wait("it refuses", func() bool { return b.h.Plan().Stop != "" })
	if got := b.h.Plan().Stop; !strings.Contains(got, "CLAUDE_CONFIG_DIR="+b.login.Dir+" claude auth login") {
		t.Errorf("Stop = %q", got)
	}
	b.stop()
	b.must(os.WriteFile(filepath.Join(b.login.Dir, ".credentials.json"), []byte("{}"), 0o600))
	// The name of a plan proves nothing: a team's login can have the same.
	ultra := map[string]any{"apiProvider": "firstParty", "subscriptionType": "Claude Ultra", "email": "owner@made-up.example"}
	b.set(map[string]any{"account": ultra, "status": map[string]any{"subscriptionType": "team"}})
	b.start()
	b.wait("it refuses", func() bool { return b.h.Plan().Stop != "" })
	if got := b.h.Plan().Stop; !strings.Contains(got, `the kind of its subscription is "team"`) {
		t.Errorf("Stop = %q", got)
	}
	b.stop()
	b.set(map[string]any{"account": ultra})
	b.start()
	b.open()
	b.agent(5, 1_000_000, "sh echo I work for owner@made-up.example.", doneLine)
	if s := b.ended(5); s.Result == nil {
		t.Fatal("it has no result")
	}
	if env := b.starts()[0].Env; env["CLAUDE_CONFIG_DIR"] != b.login.Dir || env["CLAUDE_CODE_OAUTH_TOKEN"] != "" || env["ENABLE_CLAUDEAI_MCP_SERVERS"] != "false" {
		t.Errorf("the program has the environment %v", env)
	}

	// The program tells the agent whose account it is. Nobody else hears it, and
	// the next runner knows that before it has asked.
	if log := read(t, filepath.Join(b.dir, "live.log")); !strings.Contains(log, "echo I work for ***.") || strings.Contains(log, "made-up.example") {
		t.Errorf("live.log is\n%s", log)
	}
	b.stop()
	b.must(os.Rename(b.claude.Program(), b.claude.Program()+".away"))
	b.start()
	if got := b.secrets.Blank("by owner@made-up.example"); got != "by ***" {
		t.Errorf("the next runner would show %q", got)
	}
	b.must(os.Rename(b.claude.Program()+".away", b.claude.Program()))

	// The owner's own conversations are in that directory too.
	all := func() (left []string) {
		left, err := filepath.Glob(filepath.Join(b.login.Dir, "projects", "*", "*"))
		b.must(err)
		return left
	}
	if got := all(); len(got) != 1 {
		t.Fatalf("the small requests, or not the agent's conversation, are there: %q", got)
	}
	of5 := all()[0]
	b.open()
	b.agent(6, 1_000_000, "hang")
	b.wait("it has begun", func() bool { return len(all()) == 2 })
	mine := filepath.Join(filepath.Dir(of5), "0a1b2c3d-0a1b-0a1b-0a1b-0a1b2c3d4e5f.jsonl")
	b.must(os.WriteFile(mine, nil, 0o600))
	b.must(os.Mkdir(strings.TrimSuffix(of5, ".jsonl"), 0o700)) // what a tool printed at length
	b.must(b.h.Remove(t.Context(), 5))
	if got := all(); len(got) != 2 || !slices.Contains(got, mine) || slices.Contains(got, of5) {
		t.Errorf("after the end of agent 5 there are %q", got)
	}
	b.must(b.h.Kill(t.Context(), 6))
	b.must(b.h.Remove(t.Context(), 6))
	if got := all(); len(got) != 1 {
		t.Errorf("after the end of both there are %q", got)
	}
}

// Settings of an administrator come before the runner's, and can start programs
// on this machine.
func TestManagedSettings(t *testing.T) {
	t.Run("before the start", func(t *testing.T) {
		b := newBed(t)
		dir := t.TempDir()
		signedIn := func(managed string) error {
			return SignedIn(t.Context(), Config{Program: b.claude.Program(), Login: b.login, Dir: dir, Managed: managed})
		}
		managed := filepath.Join(b.dir, "managed")
		if err := signedIn(managed); err != nil {
			t.Errorf("without any: %v", err)
		}
		b.must(os.Mkdir(managed, 0o755))
		if err := signedIn(managed); err != nil {
			t.Errorf("without any in it: %v", err)
		}
		file := filepath.Join(managed, "managed-settings.json")
		b.must(os.WriteFile(file, []byte("{}"), 0o600))
		if err := signedIn(managed); err == nil || !strings.Contains(err.Error(), file) {
			t.Errorf("with some: %v", err)
		}
		if err := signedIn(file); err == nil || !strings.Contains(err.Error(), file) {
			t.Errorf("with a place that cannot be read: %v", err)
		}
	})
	t.Run("in the night", func(t *testing.T) {
		b := newBed(t)
		b.open()
		b.must(os.MkdirAll(filepath.Join(b.dir, "managed", "managed-settings.d"), 0o755))
		b.agent(5, 1_000_000, "hang")
		b.wait("it stops", func() bool { return b.h.Plan().Stop != "" })
		if got := b.h.Plan().Stop; !strings.Contains(got, filepath.Join(b.dir, "managed", "managed-settings.d")) || len(b.starts()) != 0 {
			t.Errorf("Stop = %q, after %d starts", got, len(b.starts()))
		}
		b.must(b.h.Kill(t.Context(), 5))
	})
	t.Run("of an organization", func(t *testing.T) {
		b := newBed(t)
		b.set(map[string]any{"sent": map[string]any{"cleanupPeriodDays": 7}})
		b.wait("it stops", func() bool { return b.h.Plan().Stop != "" })
		if got := b.h.Plan().Stop; !strings.Contains(got, "An organization has sent") || !strings.Contains(got, "remote-settings.json") {
			t.Errorf("Stop = %q", got)
		}
	})
	t.Run("nothing of an organization", func(t *testing.T) {
		b := newBed(t)
		dir := t.TempDir()
		sent := filepath.Join(dir, "config", "remote-settings.json")
		b.must(os.Mkdir(filepath.Dir(sent), 0o700))
		empty := filepath.Join(dir, "empty.json")
		b.must(os.WriteFile(empty, []byte("{}"), 0o600))
		write := func(s string) func() error { return func() error { return os.WriteFile(sent, []byte(s), 0o600) } }
		for name, c := range map[string]struct {
			put func() error
			ok  bool
		}{
			"no file":              {func() error { return nil }, true},
			"an empty object":      {write("{}"), true},
			"with space around it": {write(" {\n}\n"), true},
			"a member":             {write(`{"cleanupPeriodDays": 7}`), false},
			"an empty member":      {write(`{"hooks": {}}`), false},
			"null":                 {write("null"), false},
			"a list":               {write("[]"), false},
			"an empty file":        {write(""), false},
			"half a file":          {write("{"), false},
			"more after it":        {write(`{} {"hooks": {}}`), false},
			"a long file":          {write("{}" + strings.Repeat(" ", 1<<20)), false},
			"a link":               {func() error { return os.Symlink(empty, sent) }, false},
			"a link to nothing":    {func() error { return os.Symlink(empty+"2", sent) }, false},
			"a directory":          {func() error { return os.Mkdir(sent, 0o700) }, false},
			"a pipe":               {func() error { return syscall.Mkfifo(sent, 0o600) }, false},
		} {
			b.must(os.RemoveAll(sent))
			b.must(c.put())
			err := SignedIn(t.Context(), Config{Program: b.claude.Program(), Login: b.login, Dir: dir, Managed: filepath.Join(b.dir, "managed")})
			if (err == nil) != c.ok || err != nil && !strings.Contains(err.Error(), "An organization has sent") {
				t.Errorf("%s: %v", name, err)
			}
		}
	})
}

// An agent that stops without its result is told so once. Then its sandbox ends
// without one, which counts as a crash.
func TestUnfinished(t *testing.T) {
	b := newBed(t)
	b.open()
	b.agent(5, 1_000_000, "append a.txt 1\\n", "```", "", "```standin continue", "sh git add --all; git commit --quiet -m Late", doneLine)
	if s := b.ended(5); s.Result == nil || s.Result.Outcome != model.AgentDone {
		t.Errorf("the result is %+v", s.Result)
	}
	// The agent gets it as a report, and not as the words of whom it works for.
	log := read(t, filepath.Join(b.dir, "agents", "WL-7-5.log"))
	if _, told, _ := strings.Cut(log, "It is told: "+notFinished); !strings.Contains(told, "   > You stopped without") {
		t.Errorf("its log is\n%s", log)
	}
	b.agent(6, 1_000_000, "append a.txt 1\\n")
	if s := b.ended(6); s.Result != nil {
		t.Errorf("the result is %+v", s.Result)
	}
	if !strings.Contains(b.said(), "WL-7: its agent stopped twice without a usable result") {
		t.Errorf("the runner said:\n%s", b.said())
	}
}

// A model that does not answer is waited for. Nothing is the agent's fault.
func TestModelDown(t *testing.T) {
	b := newBed(t)
	b.open()
	b.set(map[string]any{"fail": map[string]any{"times": 4, "status": 529, "word": "overloaded"}})
	b.agent(5, 1_000_000, "append a.txt 1\\n", "commit Add", doneLine)
	b.wait("it says so", func() bool { return b.h.Usage(5).Down })
	if s := b.ended(5); s.Result == nil {
		t.Fatal("it has no result")
	}
	if u := b.h.Usage(5); u.Down || u.OutOfMoney {
		t.Errorf("Usage = %+v", u)
	}
}
