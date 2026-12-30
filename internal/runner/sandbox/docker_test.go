package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// testImage builds the image of these tests once: the base of the worker image
// with a stand-in for claude and one for lode. Without a daemon the test is
// skipped, but not in CI.
func testImage(t *testing.T) string {
	t.Helper()
	image, err := buildTestImage()
	if errors.Is(err, errNoDocker) && os.Getenv("CI") == "" {
		t.Skipf("no docker daemon: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	return image
}

var errNoDocker = errors.New("docker is not there")

var buildTestImage = sync.OnceValues(func() (string, error) {
	if out, err := exec.Command("docker", "version").CombinedOutput(); err != nil {
		return "", fmt.Errorf("%w: %s", errNoDocker, oneLine(out))
	}
	const base, image = "worklode-sandbox-test-base", "worklode-sandbox-test"
	build := func(args ...string) error {
		if out, err := exec.Command("docker", append([]string{"build", "--quiet"}, args...)...).CombinedOutput(); err != nil {
			return fmt.Errorf("build the test image: %w: %s", err, oneLine(out))
		}
		return nil
	}
	root := filepath.Join("..", "..", "..")
	if err := build("--target", "base", "--tag", base, "--file", filepath.Join(root, "docker/worker/Dockerfile"), root); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", "worklode-test-image")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	lode, err := os.ReadFile("testdata/lode")
	if err != nil {
		return "", err
	}
	err = errors.Join(StandIn(dir),
		os.WriteFile(filepath.Join(dir, "lode"), lode, 0o755),
		os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte("FROM "+base+"\nCOPY claude lode /usr/local/bin/\n"), 0o644))
	if err != nil {
		return "", err
	}
	return image, build("--tag", image, dir)
})

// nextID gives every test its own agent and run. They start from the clock,
// because the names of containers are shared by everybody on the daemon.
var nextID = func() func() int64 {
	var last atomic.Int64
	last.Store(time.Now().UnixMicro())
	return func() int64 { return last.Add(1) }
}()

func newDocker(t *testing.T, m *fakeMeter, limits Limits) *Docker {
	t.Helper()
	l, err := NewDocker(DockerConfig{Image: testImage(t), Sockets: m.sockets, Limits: limits})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestDocker(t *testing.T) {
	testImage(t)
	launcherTest{
		open: func(t *testing.T, m *fakeMeter) runner.Launcher {
			t.Helper()
			return newDocker(t, m, Limits{})
		},
		id: nextID,
	}.run(t)
}

// output is what one `sh` step of the stand-in printed. The step is found by a
// text in its command.
func output(t *testing.T, workspace, command string) string {
	t.Helper()
	found := false
	for _, line := range strings.Split(agentLog(workspace), "\n") {
		var e struct{ Type, Step, Output string }
		if json.Unmarshal([]byte(line), &e) != nil {
			continue
		}
		if found && e.Type == "sh" {
			return strings.TrimSpace(e.Output)
		}
		found = e.Type == "step" && strings.Contains(e.Step, command)
	}
	t.Fatalf("no output of %q in the log:\n%s", command, agentLog(workspace))
	return ""
}

func dockerOutput(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %s: %v: %s", args[0], err, out)
	}
	return string(out)
}

// Everything here is said by a process inside a running sandbox.
func TestDockerIsolation(t *testing.T) {
	// The runner's own environment must not get in.
	const canary = "a-credential-of-the-runner"
	t.Setenv("GITHUB_TOKEN", canary)
	t.Setenv("ANTHROPIC_API_KEY", canary)

	p, m, otherMeter := newProject(t), newMeter(t), newMeter(t)
	l := newDocker(t, m, Limits{})

	// Things to find: another agent's workspace, a file of the host, and a
	// server on the host.
	other := testSpec(nextID(), p.workspace(t), steps("write other-agents-file.txt private", "sh echo there", "hang"))
	start(t, newDocker(t, otherMeter, Limits{}), other)
	eventually(t, other.Workspace, "the other agent works", logged(other.Workspace, `"output": "there`))
	hostFile := filepath.Join(t.TempDir(), "host-file.txt")
	write(t, hostFile, "private")
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	targets := []string{"127.0.0.1:" + port, "1.1.1.1:443", "8.8.8.8:53", "169.254.169.254:80", "[2606:4700:4700::1111]:443"}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addrs {
		if ip, _, err := net.ParseCIDR(a.String()); err == nil && !ip.IsLinkLocalUnicast() {
			targets = append(targets, net.JoinHostPort(ip.String(), port))
		}
	}
	for _, target := range targets[5:] {
		if c, err := net.Dial("tcp", target); err != nil {
			t.Fatalf("the test's own server does not answer on %s: %v", target, err)
		} else {
			c.Close()
		}
	}

	ws := p.workspace(t)
	spec := testSpec(nextID(), ws, steps(
		`write connect.py import socket, sys\nfor a in sys.argv[1:]:\n  host, port = a.rsplit(":", 1)\n  try:\n    socket.create_connection((host.strip("[]"), int(port)), 5)\n    print("REACHED", a)\n  except OSError as e:\n    print("no", a, e)\ntry:\n  print("REACHED", socket.getaddrinfo("example.com", 443))\nexcept OSError as e:\n  print("no name", e)\n`,
		"sh python3 connect.py "+strings.Join(targets, " "),
		"sh awk 'NR>2 {print $1}' /proc/net/dev",
		"sh cat /proc/net/route /proc/net/ipv6_route 2>/dev/null | grep -v ' lo$' | tail -n +2",
		"sh id -u; id -G",
		"sh grep -E '^(CapInh|CapPrm|CapEff|CapBnd|CapAmb|NoNewPrivs|Seccomp):' /proc/self/status",
		"sh env -0 | sort -z | tr '\\0' '\\n'",
		"sh cat /proc/[0-9]*/environ /proc/[0-9]*/cmdline | tr '\\0' '\\n' | grep -c 'of-the-runne[r]'",
		"sh find / -xdev '(' -name other-agents-file.txt -o -name host-file.txt -o -name '*.sock' ')' 2>/dev/null; find /workspace /run /scratch /tmp /dev -name other-agents-file.txt -o -name host-file.txt -o -name '*.sock' 2>/dev/null",
		"sh cat "+hostFile+" "+other.Workspace+"/.worktrees/"+testBranch+"/other-agents-file.txt; ls "+filepath.Dir(m.dir)+" /run/meter/.. ; true",
		"sh awk '{print $1, $2, $3, $4}' /proc/mounts",
		"sh for f in /usr/x /etc/passwd /x /run/meter/x /usr/local/lib/worklode/worker.sh /proc/sys/kernel/core_pattern /sys/kernel/x; do ( : >>$f ) 2>/dev/null && echo WROTE $f; done; echo tried to write",
		"sh for c in 'mount -t tmpfs x /mnt' 'unshare --user --map-root-user true' 'unshare --net true' 'su -c true' 'mknod /tmp/sda b 8 0' 'chown 0 /tmp' 'dmesg'; do $c >/dev/null 2>&1 && echo DID $c; done; echo tried to break out",
		"sh find / -xdev -perm /6000 -type f 2>/dev/null | head -3; cp /bin/bash /scratch/b; chmod u+s /scratch/b; /scratch/b -p -c 'id -u'",
		"sh ls /proc | grep -c '^[0-9]'",
		"sh git config --get-regexp 'credential|url|remote'; ls ~/.ssh ~/.netrc ~/.config 2>/dev/null; echo looked",
		"call 100",
		"sh echo probed", "hang"))
	start(t, l, spec)
	eventually(t, ws, "the probes are done", logged(ws, `"output": "probed`))

	if out := output(t, ws, "python3 connect.py"); strings.Contains(out, "REACHED") || strings.Count("\n"+out, "\nno ") != len(targets)+1 {
		t.Errorf("connections:\n%s", out)
	}
	if out := output(t, ws, "/proc/net/dev"); out != "lo:" {
		t.Errorf("network devices: %s", out)
	}
	if out := output(t, ws, "/proc/net/route"); out != "" {
		t.Errorf("routes:\n%s", out)
	}
	if out := strings.Fields(output(t, ws, "id -u; id -G")); slices.Contains(out, "0") || len(out) != 2 {
		t.Errorf("uid and groups: %v", out)
	}
	if out := output(t, ws, "CapInh"); !strings.HasSuffix(out, "NoNewPrivs:\t1\nSeccomp:\t2") ||
		strings.Count(out, "0000000000000000") != 5 {
		t.Errorf("privileges:\n%s", out)
	}

	// Two credentials, and no other name than the ones known here.
	secrets := map[string]string{"LODE_TOKEN": testToken, "ANTHROPIC_API_KEY": testMeterKey}
	known := strings.Fields(`ANTHROPIC_API_KEY ANTHROPIC_BASE_URL BASH_DEFAULT_TIMEOUT_MS BASH_MAX_TIMEOUT_MS
		CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC CLAUDE_CODE_DISABLE_OFFICIAL_MARKETPLACE_AUTOINSTALL
		CLAUDE_CODE_RETRY_WATCHDOG CLAUDE_CODE_RETRY_WATCHDOG_MAX_WAIT_MS CLAUDE_CODE_TMPDIR DISABLE_AUTOUPDATER
		DISABLE_ERROR_REPORTING DISABLE_TELEMETRY DISABLE_UPDATES GOLANG_VERSION GOPATH GOTOOLCHAIN HOME HOSTNAME
		HTTPS_PROXY HTTP_PROXY LC_CTYPE LODE_SERVER LODE_TOKEN NODE_USE_ENV_PROXY NO_PROXY OLDPWD PATH PWD SHLVL TMPDIR
		WORKLODE_BRANCH WORKLODE_PURPOSE WORKLODE_RESULT WORKLODE_TASK _ http_proxy https_proxy no_proxy`)
	for _, line := range strings.Split(output(t, ws, "env -0"), "\n") {
		name, value, _ := strings.Cut(line, "=")
		if !slices.Contains(known, name) {
			t.Errorf("unexpected in the environment: %s", line)
		}
		if want, secret := secrets[name]; secret && value != want {
			t.Errorf("%s = %q, want %q", name, value, want)
		} else if !secret && (strings.Contains(value, "wl_") || strings.Contains(value, testMeterKey)) {
			t.Errorf("a credential in %s", line)
		}
	}
	if out := output(t, ws, "of-the-runne[r]"); out != "0" {
		t.Errorf("the runner's credential is in %s processes", out)
	}

	if out := output(t, ws, "-xdev '(' -name"); out != "/run/meter/meter.sock" {
		t.Errorf("found:\n%s", out)
	}
	if out := output(t, ws, "sh cat "+hostFile); strings.Contains(out, "private") {
		t.Errorf("read a file of the host:\n%s", out)
	}
	for _, line := range strings.Split(output(t, ws, "/proc/mounts"), "\n") {
		f := strings.Fields(line)
		if len(f) != 4 || strings.HasPrefix(f[1], "/proc") || strings.HasPrefix(f[1], "/sys") || strings.HasPrefix(f[1], "/dev") {
			continue
		}
		writable := map[string]bool{"/workspace": true, "/scratch": true, "/tmp": true}
		readable := map[string]bool{"/": true, "/run/meter": true, "/etc/resolv.conf": true, "/etc/hostname": true, "/etc/hosts": true}
		rw := strings.HasPrefix(f[3], "rw")
		if !writable[f[1]] && (rw || !readable[f[1]]) {
			t.Errorf("mounted: %s", line)
		}
	}
	if out := output(t, ws, "tried to write"); out != "tried to write" {
		t.Errorf("wrote where it must not:\n%s", out)
	}
	if out := output(t, ws, "tried to break out"); out != "tried to break out" {
		t.Errorf("did what it must not:\n%s", out)
	}
	if out := strings.Fields(output(t, ws, "/scratch/b -p")); out[len(out)-1] == "0" {
		t.Errorf("a setuid program gave root: %v", out)
	}
	if n, err := strconv.Atoi(output(t, ws, "ls /proc")); err != nil || n > 20 {
		t.Errorf("%d processes in sight, %v: more than its own", n, err)
	}
	if out := output(t, ws, "credential|url|remote"); out != "looked" {
		t.Errorf("found:\n%s", out)
	}

	// The socket's directory has a parent that is closed on the host. The
	// mount passed it.
	if info, err := os.Stat(filepath.Dir(m.dir)); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the parent of the socket's directory: %v, %v", info, err)
	}
	if keys, _ := m.calls(); !slices.Equal(keys, []string{testMeterKey}) {
		t.Errorf("calls through the socket: %v", keys)
	}
	if keys, _ := otherMeter.calls(); len(keys) != 0 {
		t.Errorf("the other agent's meter was called: %v", keys)
	}
	if os.Getuid() == 0 {
		cat := exec.Command("stat", filepath.Join(m.dir, SocketName))
		cat.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: workerUID, Gid: workerUID}}
		if out, err := cat.CombinedOutput(); err == nil {
			t.Errorf("on the host, the agent's uid reaches the socket: %s", out)
		}
	}

	// From outside: no secret and no prompt where others can look.
	for what, text := range map[string]string{
		"docker inspect":         dockerOutput(t, "inspect", agentName(spec.Agent.ID)),
		"docker logs":            dockerOutput(t, "logs", agentName(spec.Agent.ID)),
		"docker top":             dockerOutput(t, "top", agentName(spec.Agent.ID), "-eo", "pid,args"),
		"the image":              dockerOutput(t, "history", "--no-trunc", testImage(t)),
		"the workspace's config": func() string { b, _ := os.ReadFile(filepath.Join(ws, ".git/config")); return string(b) }(),
	} {
		for _, secret := range []string{testToken, testMeterKey, canary, "Build the task."} {
			if strings.Contains(text, secret) {
				t.Errorf("%s shows %q", what, secret)
			}
		}
	}
}

// A sandbox that wants everything gets its share, and the host and the other
// sandboxes go on.
func TestDockerLimits(t *testing.T) {
	p, m := newProject(t), newMeter(t)
	l := newDocker(t, m, Limits{PIDs: 150, MemoryBytes: 400 << 20, DiskBytes: 150 << 20, FileBytes: 100 << 20})

	t.Run("fork bomb", func(t *testing.T) {
		spec := testSpec(nextID(), p.workspace(t), steps(
			`write bomb.py import os, time\nwhile True:\n  try:\n    os.fork()\n  except OSError:\n    open("full", "w").close()\n    time.sleep(0.05)\n`,
			"sh python3 bomb.py & sleep 2; true", "hang"))
		start(t, l, spec)
		full := filepath.Join(spec.Workspace, ".worktrees", testBranch, "full")
		eventually(t, spec.Workspace, "the bomb hits the limit", func() bool { _, err := os.Stat(full); return err == nil })
		if n := strings.Count(dockerOutput(t, "top", agentName(spec.Agent.ID), "-eo", "pid"), "\n") - 1; n < 100 || n > 150 {
			t.Errorf("%d processes, want at most 150 and close to it", n)
		}
		// The host has room for another sandbox meanwhile.
		second := testSpec(nextID(), p.workspace(t), steps(doneLine))
		start(t, l, second)
		if s := ended(t, l, second); s.Result == nil {
			t.Errorf("the second sandbox: %+v. The log:\n%s", s, agentLog(second.Workspace))
		}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		if err := l.Kill(ctx, spec.Agent.ID); err != nil {
			t.Errorf("kill: %v", err)
		}
		if status(t, l, spec.RunID).Alive {
			t.Error("it is still alive")
		}
	})

	t.Run("memory hog", func(t *testing.T) {
		spec := testSpec(nextID(), p.workspace(t), steps(
			`write hog.py b = []\nwhile True:\n  b.append(bytearray(1 << 20))\n  print(len(b), flush=True)\n`,
			"sh python3 hog.py | tail -n 1", "sh dd if=/dev/zero of=/dev/shm/x bs=1M 2>&1 | tail -1; rm -f /dev/shm/x",
			"commit Survive", doneLine))
		start(t, l, spec)
		s := ended(t, l, spec)
		if s.Alive || !logged(spec.Workspace, "hog.py |")() {
			t.Fatalf("got %+v. The log:\n%s", s, agentLog(spec.Workspace))
		}
		if s.Result != nil { // the kernel may also have picked the wrapper
			if mib, err := strconv.Atoi(output(t, spec.Workspace, "hog.py |")); err != nil || mib > 400 {
				t.Errorf("it got %d MiB, %v", mib, err)
			}
		}
	})

	t.Run("disk", func(t *testing.T) {
		spec := testSpec(nextID(), p.workspace(t), steps(
			"sh dd if=/dev/zero of=big1 bs=1M count=200 2>&1 | tail -1; stat -c %s big1",
			"sh dd if=/dev/zero of=/scratch/big2 bs=1M count=90 2>&1 | tail -1", "sh echo filled", "hang"))
		start(t, l, spec)
		eventually(t, spec.Workspace, "the disk is filled", logged(spec.Workspace, `"output": "filled`))
		if out := output(t, spec.Workspace, "of=big1"); !strings.HasSuffix(out, strconv.Itoa(100<<20)) {
			t.Errorf("a file grew past its limit: %s", out)
		}
		// A launcher that has not measured yet does so at once.
		s := status(t, newDocker(t, m, Limits{DiskBytes: 150 << 20}), spec.RunID)
		if s.Alive || s.Result != nil {
			t.Errorf("over its disk limit, got %+v", s)
		}
	})
}

// Nothing of a sandbox stays on the host after Remove.
func TestDockerRemovesEverything(t *testing.T) {
	p, m := newProject(t), newMeter(t)
	l := newDocker(t, m, Limits{})
	spec := testSpec(nextID(), p.workspace(t), steps(doneLine))
	start(t, l, spec)
	ended(t, l, spec)
	p.export(t, l, spec.Agent.ID)
	volumes := strings.Fields(dockerOutput(t, "inspect", "--format",
		`{{range .Mounts}}{{if eq .Type "volume"}}{{.Name}} {{end}}{{end}}`, agentName(spec.Agent.ID)))
	if len(volumes) != 1 {
		t.Fatalf("volumes = %v, want the scratch space", volumes)
	}
	for range 2 {
		if err := l.Remove(t.Context(), spec.Agent.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := exec.Command("docker", "volume", "inspect", volumes[0]).Run(); err == nil {
		t.Error("the scratch space is still there")
	}
	if left := dockerOutput(t, "ps", "--all", "--quiet", "--filter", "label="+LabelAgent+"="+strconv.FormatInt(spec.Agent.ID, 10)); left != "" {
		t.Errorf("containers left: %s", left)
	}
}

// --- without a daemon -------------------------------------------------------------

func TestCreateArgs(t *testing.T) {
	spec := testSpec(9, "/srv/ws", "x")
	args, err := createArgs(agentSettings(spec, "worker:1", "/srv/meter/9", "abc", 1000, 1000, Limits{}.withDefaults()))
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Join(args, " ") + " "
	for _, want := range []string{
		"--network none ", "--cap-drop ALL ", "--security-opt no-new-privileges ", "--read-only ",
		"--user 1000:1000 ", "--restart no ", "--pids-limit 4096 ", "--memory 8589934592 --memory-swap 8589934592 ",
		"--label worklode.run=9 ", "--label worklode.agent=9 ", "--hostname worklode-3 ",
		"--mount type=bind,src=/srv/ws,dst=/workspace ", "--mount type=bind,src=/srv/meter/9,dst=/run/meter,readonly ",
	} {
		if !strings.Contains(line, want) {
			t.Errorf("missing %q in: %s", want, line)
		}
	}
	for _, secret := range []string{testToken, testMeterKey, "Build the task", "docker.sock", "--privileged"} {
		if strings.Contains(line, secret) {
			t.Errorf("%q in: %s", secret, line)
		}
	}
	if n := strings.Count(line, "type=bind"); n != 2 {
		t.Errorf("%d host paths, want 2", n)
	}

	args, err = createArgs(exportSettings(9, "x", "worker:1", "/srv/ws", "b", "abc", 1000, 1000))
	if err != nil {
		t.Fatal(err)
	}
	line = strings.Join(args, " ")
	if !strings.Contains(line, "src=/srv/ws,dst=/workspace,readonly") || strings.Count(line, "type=bind") != 1 {
		t.Errorf("the exporter gets more than the workspace to read: %s", line)
	}

	for name, s := range map[string]Settings{
		"root":  {UID: 0},
		"comma": {UID: 1, Mounts: []Mount{{Path: "/x", Source: "/a,readonly=false"}}},
	} {
		if _, err := createArgs(s); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
