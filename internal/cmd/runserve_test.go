package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/gitexec"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/meter"
	"github.com/sunstoneinstitute/worklode/internal/runner/runnertest"
)

// clearCredentials keeps what the machine running the test has out of it.
func clearCredentials(t *testing.T) {
	t.Helper()
	names := []string{credDirectory, "GITHUB_TOKEN", "GH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "STATE_DIRECTORY"}
	for name := range credentialFiles {
		names = append(names, name, name+"_FILE")
	}
	for _, name := range names {
		t.Setenv(name, "") // restores the value afterwards
		_ = os.Unsetenv(name)
	}
}

func put(t *testing.T, path, text string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadCredentials(t *testing.T) {
	clearCredentials(t)
	dir := t.TempDir()
	t.Setenv(credProviderKey, "from-the-variable")
	t.Setenv(credGitHubToken+"_FILE", put(t, filepath.Join(t.TempDir(), "x"), "from-a-file\n"))
	put(t, filepath.Join(dir, "lode-token"), "from-the-directory\n")
	put(t, filepath.Join(dir, "something-else"), "?")
	got, err := readCredentials(dir, os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{credProviderKey: "from-the-variable", credGitHubToken: "from-a-file", credWorklode: "from-the-directory", credGitHubAppKey: "", credClaudeToken: ""}
	if !maps.Equal(got, want) {
		t.Errorf("got %v", got)
	}
	if v := os.Getenv(credWorklode); v != "from-the-directory" {
		t.Errorf("the client would read %q", v)
	}
	t.Setenv("ANTHROPIC_API_KEY", "somebody's")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "somebody's")
	dropCredentials()
	for _, kv := range os.Environ() {
		if strings.Contains(kv, "from-") || strings.Contains(kv, "somebody's") {
			t.Errorf("a program the runner starts would inherit %s", kv)
		}
	}
}

func TestReadCredentialsRefuses(t *testing.T) {
	for name, set := range map[string]func(t *testing.T, dir string){
		"the same one twice": func(t *testing.T, dir string) {
			t.Setenv(credProviderKey, "secret-a")
			put(t, filepath.Join(dir, "provider-key"), "secret-b")
		},
		"an empty file": func(t *testing.T, dir string) { put(t, filepath.Join(dir, "provider-key"), "\n") },
		"no such file":  func(t *testing.T, dir string) { t.Setenv(credProviderKey+"_FILE", filepath.Join(dir, "gone")) },
	} {
		t.Run(name, func(t *testing.T) {
			clearCredentials(t)
			dir := t.TempDir()
			set(t, dir)
			_, err := readCredentials(dir, os.Getenv)
			if err == nil || strings.Contains(err.Error(), "secret-") {
				t.Errorf("got %v", err)
			}
		})
	}
}

func TestGitHubCredentialIsAnAppOrAToken(t *testing.T) {
	for name, tc := range map[string]struct {
		app, token, key string
		user            bool   // --allow-user-token
		want            string // in the error; empty means it works
	}{
		"an App's token":          {token: "ghs_1"},
		"a person's token":        {token: "ghp_1", want: "--allow-user-token"},
		"a person's, for a while": {token: "ghu_1", want: "--allow-user-token"},
		"a token of unknown kind": {token: "t", want: "--allow-user-token"},
		"a person's, and allowed": {token: "ghp_1", user: true},
		"nothing":                 {want: "needs a GitHub App"},
		"both":                    {app: "1", token: "t", want: "not both"},
		"app without key":         {app: "1", want: "needs both"},
		"key without app":         {key: "k", want: "needs both"},
		"a key that is no":        {app: "1", key: "k", want: "no PEM block"},
	} {
		t.Run(name, func(t *testing.T) {
			c, err := githubCredential(serveOptions{appID: tc.app, userToken: tc.user}, map[string]string{credGitHubToken: tc.token, credGitHubAppKey: tc.key})
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				if got, err := c.token(t.Context()); got != tc.token || err != nil {
					t.Errorf("got %q, %v", got, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v", err)
			}
		})
	}
}

func TestAgentsReachWhatTheProjectAllows(t *testing.T) {
	origin := t.TempDir()
	for _, args := range [][]string{
		{"init", "--quiet", "--initial-branch=main"},
		{"-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "--quiet", "--allow-empty", "-m", "Start"},
	} {
		if err := gitexec.Run(origin, args...); err != nil {
			t.Fatal(err)
		}
	}
	hosts := func() []string {
		author := &mail.Address{Name: "Agents", Address: "agents@example.com"}
		repo, err := runner.NewRepo(repoConfig(serveOptions{stateDir: t.TempDir(), githubRepo: "o/r", gitURL: origin}, nil, author))
		if err != nil {
			t.Fatal(err)
		}
		got, err := allowedHosts(repo, "https://worklode.example")(1)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := hosts(); !slices.Equal(got, []string{"worklode.example"}) {
		t.Errorf("without a word of the project they reach %v", got)
	}
	if err := os.Mkdir(filepath.Join(origin, ".worklode"), 0o700); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(origin, egressFile), "# what the build needs\ndownloads.example.com\n")
	for _, args := range [][]string{{"add", "."}, {"-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "--quiet", "-m", "Hosts"}} {
		if err := gitexec.Run(origin, args...); err != nil {
			t.Fatal(err)
		}
	}
	if got := hosts(); !slices.Equal(got, []string{"worklode.example", "downloads.example.com"}) {
		t.Errorf("they reach %v", got)
	}
}

// TestLockFilesAreTheDefaultBranchs reads them wherever they are.
func TestLockFilesAreTheDefaultBranchs(t *testing.T) {
	origin := t.TempDir()
	put(t, filepath.Join(origin, "go.sum"), "one\n")
	put(t, filepath.Join(origin, "go.mod"), "module x\n")
	if err := os.MkdirAll(filepath.Join(origin, "web", "gen-api"), 0o700); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(origin, "web", "gen-api", "pnpm-lock.yaml"), "two\n")
	for _, args := range [][]string{{"init", "--quiet", "-b", "main"}, {"add", "."}, {"-c", "user.name=T", "-c", "user.email=t@example.com", "commit", "--quiet", "-m", "Locks"}} {
		if err := gitexec.Run(origin, args...); err != nil {
			t.Fatal(err)
		}
	}
	author := &mail.Address{Name: "Agents", Address: "agents@example.com"}
	repo, err := runner.NewRepo(repoConfig(serveOptions{stateDir: t.TempDir(), githubRepo: "o/r", gitURL: origin}, nil, author))
	if err != nil {
		t.Fatal(err)
	}
	got, err := lockFiles(repo, func(int64) string { return "" })(1)
	want := []meter.LockFile{{Path: "go.sum", Text: "one\n"}, {Path: "web/gen-api/pnpm-lock.yaml", Text: "two\n"}}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("got %v, %v", got, err)
	}
}

func TestPullRequestNamesTheRun(t *testing.T) {
	_, body := prText(model.RunAttempt{RunID: 12, Task: "WL-7", TaskTitle: "Fix"}, runner.Result{Body: "Fixed.\n\nWorklode-Run: 3"})
	if !strings.HasSuffix(strings.TrimSpace(body), "\nWorklode-Run: 12") || strings.Contains(body, "Run: 3") {
		t.Errorf("got %q", body)
	}
}

func TestAgentServer(t *testing.T) {
	for in, want := range map[string][3]string{
		"https://worklode.example":      {"https://worklode.example"},
		"http://localhost:8080":         {"http://worklode.internal:8080", "worklode.internal:8080", "localhost:8080"},
		"http://127.0.0.1:8080/x":       {"http://worklode.internal:8080/x", "worklode.internal:8080", "127.0.0.1:8080"},
		"http://worklode.example.local": {"http://worklode.example.local:80", "worklode.example.local:80", "worklode.example.local:80"},
	} {
		got, plain, err := agentServer(in)
		if err != nil || got != want[0] || plain.Host != want[1] || plain.Addr != want[2] {
			t.Errorf("%s: %q, %+v, %v", in, got, plain, err)
		}
	}
}

// fakeDriven is a runner that leaves only when it is told to.
type fakeDriven struct {
	mu    sync.Mutex
	told  []string
	start time.Time
	at    []time.Duration
	leave chan struct{}
	stuck bool // does not leave when it is told
}

func (f *fakeDriven) tell(what string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.told = append(f.told, what)
	f.at = append(f.at, time.Since(f.start))
	if what != "wind down" && !f.stuck {
		close(f.leave)
	}
}

func (f *fakeDriven) WindDown() { f.tell("wind down") }
func (f *fakeDriven) Halt()     { f.tell("halt") }
func (f *fakeDriven) Leave()    { f.tell("leave") }
func (f *fakeDriven) Run(ctx context.Context) error {
	select {
	case <-f.leave:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func TestLines(t *testing.T) {
	out := &strings.Builder{}
	lines(out)("a note\r\nof \x1b[8man agent")
	if got := out.String(); !strings.HasSuffix(got, " a note  of  [8man agent\n") {
		t.Errorf("got %q", got)
	}
}

func TestSignals(t *testing.T) {
	stop := stopOptions{within: 10 * time.Minute}
	leaves := stopOptions{within: time.Minute, leaveAgents: true}
	for name, tc := range map[string]struct {
		stop  stopOptions
		sigs  []os.Signal // a minute apart
		stuck bool
		told  []string
		last  time.Duration // when the last of them came
		took  time.Duration
		fails bool
	}{
		"interrupt twice":            {stop: stop, sigs: []os.Signal{os.Interrupt, os.Interrupt}, told: []string{"wind down", "halt"}, last: 2 * time.Minute, took: 2 * time.Minute},
		"interrupt three times":      {stop: stop, sigs: []os.Signal{os.Interrupt, os.Interrupt, os.Interrupt}, stuck: true, told: []string{"wind down", "halt"}, last: 2 * time.Minute, took: 3 * time.Minute, fails: true},
		"SIGTERM":                    {stop: stop, sigs: []os.Signal{syscall.SIGTERM}, told: []string{"wind down", "halt"}, last: 8 * time.Minute, took: 8 * time.Minute},
		"SIGTERM after an interrupt": {stop: stop, sigs: []os.Signal{os.Interrupt, syscall.SIGTERM}, told: []string{"wind down", "halt"}, last: 9 * time.Minute, took: 9 * time.Minute},
		"SIGTERM, and it hangs":      {stop: stop, sigs: []os.Signal{syscall.SIGTERM}, stuck: true, told: []string{"wind down", "halt"}, last: 8 * time.Minute, took: 11 * time.Minute, fails: true},
		"SIGTERM for a restart":      {stop: leaves, sigs: []os.Signal{syscall.SIGTERM}, told: []string{"leave"}, last: time.Minute, took: time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := &fakeDriven{leave: make(chan struct{}), start: time.Now(), stuck: tc.stuck}
				sigs := make(chan os.Signal, 4)
				go func() {
					for _, s := range tc.sigs {
						time.Sleep(time.Minute)
						sigs <- s
					}
				}()
				left, err := drive(t.Context(), f, sigs, tc.stop, func(string) {})
				if !left || !slices.Equal(f.told, tc.told) || f.at[len(f.at)-1] != tc.last || time.Since(f.start) != tc.took || (err != nil) != tc.fails {
					t.Errorf("told %v at %v, left after %v with %v", f.told, f.at, time.Since(f.start), err)
				}
			})
		})
	}
}

func TestPriceBook(t *testing.T) {
	price := model.ModelPrice{Model: "m", Speed: "standard", Currency: "USD", EffectiveFrom: time.Now().Add(-time.Hour), InputMicros: 3, OutputMicros: 15}
	var said []string
	var fail error
	b := &priceBook{file: filepath.Join(t.TempDir(), "prices.json"), say: func(l string) { said = append(said, l) }, ask: func(context.Context) ([]model.ModelPrice, error) {
		return []model.ModelPrice{price}, fail
	}}
	fail = errors.New("away")
	if err := b.start(t.Context(), "m"); err == nil {
		t.Error("it started without ever having seen a price")
	}
	fail = nil
	if err := b.start(t.Context(), "m"); err != nil {
		t.Fatal(err)
	}
	if err := b.start(t.Context(), "other"); err == nil || !strings.Contains(err.Error(), "no price for the model other") {
		t.Errorf("a model without a price: %v", err)
	}
	fail = errors.New("away")
	b.list = nil
	if err := b.start(t.Context(), "m"); err != nil || len(said) != 1 {
		t.Errorf("with the server away: %v, said %q", err, said)
	}
	if p, ok := b.Price("m", "standard", time.Now()); !ok || p.Rates.Output != 15 {
		t.Errorf("got %+v, %t", p, ok)
	}
	fail, price.Currency = nil, "EUR"
	if err := b.start(t.Context(), "m"); err == nil {
		t.Error("a price in another currency counted as USD")
	}
}

// serveNight is a server with a run that a person has stopped, down to the
// requests that `lode run serve` makes.
type serveNight struct {
	server *runnertest.Server
	open   bool // answers without a token
}

func (n *serveNight) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	answer := func(v any, err error) {
		if err != nil {
			w.WriteHeader(http.StatusConflict)
			v = model.ErrorResponse{Error: err.Error()}
		}
		_ = json.NewEncoder(w).Encode(v)
	}
	if n.open && r.Header.Get("Authorization") == "" {
		answer(model.RunListResponse{}, nil)
		return
	}
	if r.Header.Get("Authorization") != "Bearer wl_runner" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /api/v1/model-prices":
		answer(model.ModelPriceListResponse{Prices: []model.ModelPrice{{Model: "m", Speed: "standard", Currency: "USD", InputMicros: 1, OutputMicros: 1}}}, nil)
	case "GET /api/v1/runs/1":
		answer(n.server.Run(r.Context(), 1))
	case "POST /api/v1/runs/1/runner":
		var in model.RunnerInput
		_ = json.Unmarshal(body, &in)
		answer(n.server.RunnerBeat(r.Context(), 1, in))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// TestRunServe drives a run with nothing to do. TestRunFromReadyToLanded in
// e2e/ drives one with a task.
func TestRunServe(t *testing.T) {
	clearCredentials(t)
	t.Setenv("HOME", t.TempDir())
	n := &serveNight{server: runnertest.NewServer(&runnertest.Calls{}, runnertest.NewClock(), runnertest.Limits())}
	n.server.Stop()
	srv := httptest.NewServer(n)
	defer srv.Close()
	t.Setenv("LODE_SERVER", srv.URL)
	creds := t.TempDir()
	put(t, filepath.Join(creds, "lode-token"), "wl_runner")
	put(t, filepath.Join(creds, "github-token"), "ghs_secret")
	put(t, filepath.Join(creds, "provider-key"), "provider-secret")
	state := t.TempDir()
	serve := func(more ...string) (string, error) {
		cmd := newRunServeCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(append([]string{"1", "--github-repo", "o/r", "--model", "m", "--sandbox", "process", "--author", "Agents <agents@example.com>",
			"--state-dir", state, "--credentials-dir", creds}, more...))
		err := cmd.ExecuteContext(t.Context())
		return out.String(), err
	}
	out, err := serve()
	if err != nil || !strings.Contains(out, "drives run 1 now") {
		t.Fatalf("%v\n%s", err, out)
	}
	leaks := func(text string) bool {
		return strings.Contains(text, "ghs_secret") || strings.Contains(text, "provider-secret") || strings.Contains(text, "wl_runner")
	}
	if leaks(out) {
		t.Errorf("it printed a credential:\n%s", out)
	}
	err = filepath.WalkDir(state, func(path string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		if b, _ := os.ReadFile(path); leaks(string(b)) {
			t.Errorf("%s holds a credential", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"a model without a price": {[]string{"--model", "other"}, "no price for the model other"},
		"an author without name":  {[]string{"--author", "agents@example.com"}, "--author must be like"},
		"a token and an App":      {[]string{"--github-app", "5"}, "not both"},
		"docker without an image": {[]string{"--sandbox", "docker"}, "needs a worker image"},
		"an image of any age":     {[]string{"--sandbox", "docker", "--image", "worker:latest"}, "not named by its contents"},
		"another sandbox":         {[]string{"--sandbox", "vm"}, "docker or process"},
	} {
		if _, err := serve(tc.args...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}

	n.open = true
	if _, err := serve(); err == nil || !strings.Contains(err.Error(), "without a token") {
		t.Errorf("a server that anybody may use: %v", err)
	}
}

// TestRunServeNeedsABudget starts no service that takes any run.
func TestRunServeNeedsABudget(t *testing.T) {
	run := func(args ...string) error {
		cmd := newRunServeCmd()
		cmd.SetArgs(append(args, "--github-repo", "o/r", "--model", "m", "--author", "A <a@example.com>"))
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		return cmd.ExecuteContext(t.Context())
	}
	if err := run(); err == nil || !strings.Contains(err.Error(), "--max-budget") {
		t.Errorf("without one: %v", err)
	}
	if err := run("--max-budget", "0"); err == nil || !strings.Contains(err.Error(), "positive") {
		t.Errorf("with none: %v", err)
	}
}

// TestAdmit is what a run with a number is held to as well.
func TestAdmit(t *testing.T) {
	r := model.Run{AuthorizedBy: "alice", Limits: model.RunLimits{BudgetMicros: 40_000_000}}
	for name, tc := range map[string]struct {
		o  serveOptions
		ok bool
	}{
		"no limits":       {serveOptions{}, true},
		"just enough":     {serveOptions{maxBudget: 40_000_000, starters: []string{"bob", "alice"}}, true},
		"too dear":        {serveOptions{maxBudget: 39_999_999}, false},
		"somebody else's": {serveOptions{starters: []string{"bob"}}, false},
		"another case":    {serveOptions{starters: []string{"Alice"}}, false},
	} {
		if err := tc.o.admit(r); (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}
