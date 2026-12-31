package cmd

import (
	"bytes"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/runner/plan/plantest"
	"github.com/sunstoneinstitute/worklode/internal/runner/runnertest"
)

const madeUpLogin = "sk-ant-oat01-MadeUpForThisTest0000000000000000000000"

// TestRunServeOnAPlan drives a run with nothing to do on a person's plan: no
// key is asked for, and only the owner of the login may use it.
func TestRunServeOnAPlan(t *testing.T) {
	clearCredentials(t)
	t.Setenv("HOME", t.TempDir())
	claude, err := plantest.Install(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	n := &serveNight{server: runnertest.NewServer(&runnertest.Calls{}, runnertest.NewClock(), runnertest.Limits())}
	n.server.Change(func(r *model.Run) { r.Limits.OnPlan = true })
	n.server.Stop()
	srv := httptest.NewServer(n)
	defer srv.Close()
	t.Setenv("LODE_SERVER", srv.URL)
	creds, state := t.TempDir(), t.TempDir()
	put(t, filepath.Join(creds, "lode-token"), "wl_runner")
	put(t, filepath.Join(creds, "github-token"), "ghs_secret")
	put(t, filepath.Join(creds, "claude-token"), madeUpLogin)
	call := func(args ...string) (string, error) {
		cmd := newRunServeCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(append(args, "--github-repo", "o/r", "--model", "m", "--sandbox", "process", "--author", "Agents <agents@example.com>",
			"--state-dir", state, "--credentials-dir", creds, "--claude", claude.Program()))
		err := cmd.ExecuteContext(t.Context())
		return out.String(), err
	}
	out, err := call("1", "--on-plan", "--allow-starter", "ann")
	if err != nil || !strings.Contains(out, "drives run 1 now") {
		t.Fatalf("%v\n%s", err, out)
	}
	leaks := func(where, text string) {
		if strings.Contains(text, madeUpLogin) || strings.Contains(text, "ghs_secret") {
			t.Errorf("%s holds a credential", where)
		}
	}
	leaks("its output", out)
	if err := filepath.WalkDir(state, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			b, _ := os.ReadFile(path)
			leaks(path, string(b))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"nobody named":        {[]string{"1", "--on-plan"}, "exactly one --allow-starter"},
		"two people":          {[]string{"1", "--on-plan", "--allow-starter", "ann", "--allow-starter", "bob"}, "exactly one --allow-starter"},
		"two logins":          {[]string{"1", "--on-plan", "--allow-starter", "ann", "--claude-dir", t.TempDir()}, "keep one"},
		"a login and a key":   {[]string{"1", "--claude-dir", t.TempDir()}, "--claude-dir is for a runner with --on-plan"},
		"extra usage, a key":  {[]string{"1", "--allow-unknown-extra-usage"}, "--allow-unknown-extra-usage is for a runner with --on-plan"},
		"a provider's place":  {[]string{"1", "--on-plan", "--allow-starter", "ann", "--provider-url", "https://provider.example"}, "none of the others can be"},
		"no program":          {[]string{"1", "--on-plan", "--allow-starter", "ann", "--claude", "/no/such/claude"}, "needs Claude Code on this machine"},
		"no cap":              {[]string{"--on-plan", "--allow-starter", "ann"}, "say with --max-plan-budget"},
		"the cap for a key":   {[]string{"--on-plan", "--allow-starter", "ann", "--max-budget", "50"}, "say with --max-plan-budget"},
		"the cap for a plan":  {[]string{"--max-plan-budget", "50"}, "say with --max-budget"},
		"a key, and no key":   {[]string{"1"}, "LODE_RUNNER_PROVIDER_KEY"},
		"a cap of nothing":    {[]string{"--on-plan", "--allow-starter", "ann", "--max-plan-budget", "0"}, "positive"},
		"a run of any number": {[]string{"no", "--on-plan", "--allow-starter", "ann"}, "named by its number"},
	} {
		// The last one of a flag counts.
		if name == "no program" {
			cmd := newRunServeCmd()
			cmd.SetArgs(append(tc.args, "--github-repo", "o/r", "--model", "m", "--sandbox", "process", "--author", "A <a@example.com>", "--state-dir", state, "--credentials-dir", creds))
			cmd.SilenceUsage, cmd.SilenceErrors = true, true
			err = cmd.ExecuteContext(t.Context())
		} else {
			_, err = call(tc.args...)
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}

	put(t, filepath.Join(creds, "claude-token"), "sk-ant-api03-MadeUpForThisTest00000000000000000000")
	if _, err := call("1", "--on-plan", "--allow-starter", "ann"); err == nil || !strings.Contains(err.Error(), "billed per token") {
		t.Errorf("an API key for a login: %v", err)
	}
}

// TestRunServeWithManagedSettings starts nothing where an administrator's
// settings come before the runner's.
func TestRunServeWithManagedSettings(t *testing.T) {
	n, creds, _, start := serviceBed(t, "alice")
	claude, err := plantest.Install(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(creds, "claude-token"), madeUpLogin)
	usual := managedSettings
	t.Cleanup(func() { managedSettings = usual })
	managedSettings = t.TempDir()
	put(t, filepath.Join(managedSettings, "managed-settings.json"), "{}")
	n.plan = planOptions{on: true, program: claude.Program(), self: []string{"/no/such/tools"}}
	err = <-start("m").done
	if err == nil || !strings.Contains(err.Error(), filepath.Join(managedSettings, "managed-settings.json")) {
		t.Errorf("it ended with %v", err)
	}
}

// TestRunServeWithoutTheLogin takes no run while Claude Code would use another
// login than the owner's, and takes it once that is mended.
func TestRunServeWithoutTheLogin(t *testing.T) {
	n, creds, _, start := serviceBed(t, "alice")
	claude, err := plantest.Install(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(creds, "claude-token"), madeUpLogin)
	n.plan = planOptions{on: true, program: claude.Program(), self: []string{"/no/such/tools"}}
	s := start("m")
	s.until("wait", func() bool { return strings.Contains(s.story(), "Waiting for a run") })
	if err := claude.Set(map[string]any{"status": map[string]any{"authMethod": "api_key", "apiKeySource": "somewhere"}}); err != nil {
		t.Fatal(err)
	}
	n.add(3, func(r *model.Run) { r.AuthorizedBy, r.Limits.OnPlan = "alice", true })
	s.until("refusal", func() bool {
		return strings.Contains(s.story(), "Trouble: Claude Code found an API key on this machine")
	})
	if got := s.drove(); len(got) != 0 || n.state(3) != model.RunActive {
		t.Errorf("it drove %q, and the run is %s", got, n.state(3))
	}
	if err := claude.Set(map[string]any{}); err != nil {
		t.Fatal(err)
	}
	s.until("end of the run", func() bool { return n.state(3) == model.RunEnded })
	s.leave(syscall.SIGTERM)
	if story := s.story(); strings.Contains(story, madeUpLogin) {
		t.Errorf("it printed the login:\n%s", story)
	}
}
