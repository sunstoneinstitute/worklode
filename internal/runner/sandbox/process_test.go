package sandbox

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/meter"
)

// newBin fills a directory with the stand-ins for claude and lode.
func newBin(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	if err := StandIn(bin); err != nil {
		t.Fatal(err)
	}
	lode, err := os.ReadFile("testdata/lode")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "lode"), lode, 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

// wrapperEnv is every name worker.sh gives an agent.
func wrapperEnv() []string {
	names := slices.AppendSeq(slices.Collect(maps.Keys(meter.AgentEnv("", "", 0))), maps.Keys(meter.PackageEnv("")))
	return append(names, strings.Fields(`
		LODE_SERVER LODE_TOKEN ANTHROPIC_MODEL ANTHROPIC_DEFAULT_HAIKU_MODEL CLAUDE_CODE_EFFORT_LEVEL
		GIT_AUTHOR_NAME GIT_AUTHOR_EMAIL WORKLODE_BRANCH WORKLODE_PURPOSE WORKLODE_RESULT WORKLODE_TASK
		HOME TMPDIR CLAUDE_CODE_TMPDIR NODE_USE_ENV_PROXY CLAUDE_CODE_DISABLE_OFFICIAL_MARKETPLACE_AUTOINSTALL
		BASH_DEFAULT_TIMEOUT_MS BASH_MAX_TIMEOUT_MS CLAUDE_CODE_SESSIONEND_HOOKS_TIMEOUT_MS`)...)
}

// The meter says what an agent's environment has to be, and worker.sh sets it.
// This is what keeps the two lists the same.
func TestEnvironmentIsTheMeters(t *testing.T) {
	if SocketName != meter.SocketName {
		t.Errorf("the socket is %s here and %s for the meter", SocketName, meter.SocketName)
	}
	p, m := newProject(t), newMeter(t)
	l, err := NewProcess(ProcessConfig{Dir: t.TempDir(), Path: []string{newBin(t)}, Sockets: m.sockets, Logs: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	spec := testSpec(1, p.workspace(t), steps("sh env -0 >env.txt", doneLine))
	spec.Env["ANTHROPIC_MODEL"] = "main-model"
	start(t, l, spec)
	ended(t, l, spec)
	b, err := os.ReadFile(filepath.Join(spec.Workspace, ".worktrees", testBranch, "env.txt"))
	if err != nil {
		t.Fatalf("%v. The log:\n%s", err, agentLog(spec.Workspace))
	}
	got := map[string]string{}
	for _, pair := range strings.Split(strings.Trim(string(b), "\x00"), "\x00") {
		name, value, _ := strings.Cut(pair, "=")
		got[name] = value
	}

	base := got["ANTHROPIC_BASE_URL"]
	if !strings.HasPrefix(base, "http://127.0.0.1:") {
		t.Fatalf("ANTHROPIC_BASE_URL = %q", base)
	}
	for _, env := range []map[string]string{meter.AgentEnv(base, testMeterKey, 32000), meter.PackageEnv(base)} {
		for name, want := range env {
			if got[name] != want {
				t.Errorf("%s = %q, and the meter wants %q", name, got[name], want)
			}
		}
	}
	if got["ANTHROPIC_DEFAULT_HAIKU_MODEL"] != "main-model" {
		t.Errorf("work in the background uses %q", got["ANTHROPIC_DEFAULT_HAIKU_MODEL"])
	}
	// Anything else for claude has to be on this side's list, so that nobody
	// adds a switch here without a look at the meter.
	known := wrapperEnv()
	for name := range got {
		if (strings.Contains(name, "CLAUDE") || strings.Contains(name, "ANTHROPIC") || strings.HasPrefix(name, "DISABLE_")) && !slices.Contains(known, name) {
			t.Errorf("%s is set, and neither list has it", name)
		}
	}
}

func TestProcess(t *testing.T) {
	bin := newBin(t)
	dir := t.TempDir()
	var last atomic.Int64
	launcherTest{
		open: func(t *testing.T, m *fakeMeter) runner.Launcher {
			t.Helper()
			l, err := NewProcess(ProcessConfig{Dir: dir, Path: []string{bin}, Sockets: m.sockets, Logs: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			return l
		},
		id: func() int64 { return last.Add(1) },
	}.run(t)
}
