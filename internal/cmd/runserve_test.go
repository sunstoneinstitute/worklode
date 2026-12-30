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
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	runrules "github.com/sunstoneinstitute/worklode/internal/run"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/runnertest"
)

// clearCredentials keeps what the machine running the test has out of it.
func clearCredentials(t *testing.T) {
	t.Helper()
	names := []string{credDirectory, "GITHUB_TOKEN", "GH_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "STATE_DIRECTORY"}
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
	got, err := readCredentials(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{credProviderKey: "from-the-variable", credGitHubToken: "from-a-file", credWorklode: "from-the-directory", credGitHubAppKey: ""}
	if !maps.Equal(got, want) {
		t.Errorf("got %v", got)
	}
	if v := os.Getenv(credWorklode); v != "from-the-directory" {
		t.Errorf("the client would read %q", v)
	}
	t.Setenv("ANTHROPIC_API_KEY", "somebody's")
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
			_, err := readCredentials(dir)
			if err == nil || strings.Contains(err.Error(), "secret-") {
				t.Errorf("got %v", err)
			}
		})
	}
}

func TestGitHubCredentialIsAnAppOrAToken(t *testing.T) {
	for name, tc := range map[string]struct {
		app, token, key string
		want            string // in the error; empty means it works
	}{
		"token":            {token: "t"},
		"nothing":          {want: "needs a GitHub App"},
		"both":             {app: "1", token: "t", want: "not both"},
		"app without key":  {app: "1", want: "needs both"},
		"key without app":  {key: "k", want: "needs both"},
		"a key that is no": {app: "1", key: "k", want: "no PEM block"},
	} {
		t.Run(name, func(t *testing.T) {
			c, err := githubCredential(serveOptions{appID: tc.app}, map[string]string{credGitHubToken: tc.token, credGitHubAppKey: tc.key})
			if tc.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				if got, err := c(t.Context()); got != tc.token || err != nil {
					t.Errorf("got %q, %v", got, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("got %v", err)
			}
		})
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
				err := drive(t.Context(), f, sigs, tc.stop, func(string) {})
				if !slices.Equal(f.told, tc.told) || f.at[len(f.at)-1] != tc.last || time.Since(f.start) != tc.took || (err != nil) != tc.fails {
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

// serveNight is `lode run serve` in a pretend world, down to the requests it
// makes to the server.
type serveNight struct {
	server *runnertest.Server
	boxes  *runnertest.Launcher
	opts   sandboxOptions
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

func TestRunServeWiring(t *testing.T) {
	clearCredentials(t)
	t.Setenv("HOME", t.TempDir())
	calls, clock := &runnertest.Calls{}, runnertest.NewClock()
	n := &serveNight{server: runnertest.NewServer(calls, clock, runnertest.Limits())}
	n.server.Stop()
	n.boxes = runnertest.NewLauncher(calls, clock, runnertest.NewMeter(calls, clock), nil)
	srv := httptest.NewServer(n)
	defer srv.Close()
	t.Setenv("LODE_SERVER", srv.URL)
	creds := t.TempDir()
	put(t, filepath.Join(creds, "lode-token"), "wl_runner")
	put(t, filepath.Join(creds, "github-token"), "gh-secret")
	put(t, filepath.Join(creds, "provider-key"), "provider-secret")
	state := t.TempDir()
	parts := serveParts{
		Decide: runnertest.Decide, Remember: runnertest.Remember,
		Review: func(runrules.Diff) string { return "" },
		PRText: func(model.RunAttempt, runner.Result) (string, string) { return "", "" },
		Prompt: func(model.AgentPurpose, model.RunAttempt, string, *runrules.Check) (string, error) { return "", nil },
		Launcher: func(o sandboxOptions) (runner.Launcher, error) {
			n.opts = o
			return n.boxes, nil
		},
	}
	serve := func(parts serveParts, more ...string) (string, error) {
		old := runServeParts
		runServeParts = parts
		defer func() { runServeParts = old }()
		cmd := newRunServeCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(append([]string{"1", "--github-repo", "o/r", "--model", "m", "--image", "worker:1", "--author", "Agents <agents@example.com>",
			"--state-dir", state, "--credentials-dir", creds}, more...))
		err := cmd.ExecuteContext(t.Context())
		return out.String(), err
	}
	out, err := serve(parts)
	if err != nil || !strings.Contains(out, "drives run 1 now") {
		t.Fatalf("%v\n%s", err, out)
	}
	if n.opts.Kind != "docker" || n.opts.Image != "worker:1" || !strings.HasPrefix(n.opts.Sockets(5), filepath.Join(state, "runs", "1", "sockets")) {
		t.Errorf("the launcher got %+v", n.opts)
	}
	if strings.Contains(out, "secret") {
		t.Errorf("it printed a credential:\n%s", out)
	}
	err = filepath.WalkDir(state, func(path string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		if b, _ := os.ReadFile(path); strings.Contains(string(b), "secret") || strings.Contains(string(b), "wl_runner") {
			t.Errorf("%s holds a credential", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		parts serveParts
		args  []string
		want  string
	}{
		"a model without a price": {parts, []string{"--model", "other"}, "no price for the model other"},
		"a build without rules":   {serveParts{}, nil, "cannot drive a run"},
		"an author without name":  {parts, []string{"--author", "agents@example.com"}, "--author must be like"},
		"a token and an App":      {parts, []string{"--github-app", "5"}, "not both"},
	} {
		if _, err := serve(tc.parts, tc.args...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
