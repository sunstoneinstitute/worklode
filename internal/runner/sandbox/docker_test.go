package sandbox

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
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

	"github.com/sunstoneinstitute/worklode/docker/worker"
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
	root := filepath.Join("..", "..", "..")
	file := filepath.Join(root, ".worklode", "Dockerfile")
	dockerfile, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	lode, err := os.ReadFile("testdata/lode")
	if err != nil {
		return "", err
	}
	// The tag says what is in it, so jobs that share a daemon share the image
	// and never see one of another commit.
	digest := sha256.New()
	digest.Write(dockerfile)
	digest.Write(lode)
	err = fs.WalkDir(worker.Files, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := worker.Files.ReadFile(name)
		digest.Write(b)
		return err
	})
	if err != nil {
		return "", err
	}
	tag := fmt.Sprintf("%x", digest.Sum(nil))[:16]
	base, image := "worklode-sandbox-test-base:"+tag, "worklode-sandbox-test:"+tag
	if exec.Command("docker", "image", "inspect", image).Run() == nil {
		return image, nil
	}
	build := func(args ...string) error {
		args = append([]string{"build", "--quiet", "--label", "worklode.image=test"}, args...)
		if out, err := exec.Command("docker", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("build the test image: %w: %s", err, oneLine(out))
		}
		return nil
	}
	if err := build("--target", "base", "--tag", base, "--file", file, root); err != nil {
		return "", err
	}
	dir, err := os.MkdirTemp("", "worklode-test-image")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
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
	// The defaults want more room than a developer's machine may have.
	limits.DiskBytes = cmp.Or(limits.DiskBytes, 4*gib)
	limits.FreeBytes = cmp.Or(limits.FreeBytes, gib)
	l, err := NewDocker(DockerConfig{Image: testImage(t), Sockets: m.sockets, Dir: filepath.Dir(m.dir), Logs: t.TempDir(), Limits: limits, Account: agentsAccount()})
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
	for _, name := range []string{"GITHUB_TOKEN", "ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "LODE_TOKEN"} {
		t.Setenv(name, canary)
	}
	// Nor must the proxies of its Docker configuration, which docker hands to
	// every container it creates.
	image := testImage(t)
	config := t.TempDir()
	write(t, filepath.Join(config, "config.json"), `{"proxies": {"default": {"httpProxy": "http://u:`+canary+`@proxy:1",
		"httpsProxy": "http://u:`+canary+`@proxy:1", "allProxy": "http://u:`+canary+`@proxy:1", "noProxy": "`+canary+`"}}}`)
	t.Setenv("DOCKER_CONFIG", config)
	if out := dockerOutput(t, "run", "--rm", "--network", "none", "--entrypoint", "env", image); !strings.Contains(out, canary) {
		t.Errorf("docker did not hand over its proxies, so this proves nothing:\n%s", out)
	}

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
		// The container that measures the disk shows up here, and is closed.
		"sh cat /proc/[0-9]*/environ /proc/[0-9]*/cmdline 2>/dev/null | tr '\\0' '\\n' | grep -c 'of-the-runne[r]'",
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
	info, err := l.daemon(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	uid, gid := l.sandboxUser(info)
	if out := output(t, ws, "id -u; id -G"); uid == 0 || out != fmt.Sprintf("%d\n%d", uid, gid) {
		t.Errorf("uid and groups: %q", out)
	}
	if out := output(t, ws, "CapInh"); !strings.HasSuffix(out, "NoNewPrivs:\t1\nSeccomp:\t2") ||
		strings.Count(out, "0000000000000000") != 5 {
		t.Errorf("privileges:\n%s", out)
	}

	// Two credentials, and no other name than the ones known here.
	secrets := map[string]string{"LODE_TOKEN": testToken, "ANTHROPIC_AUTH_TOKEN": testMeterKey}
	known := strings.Fields(`ALL_PROXY FTP_PROXY all_proxy ftp_proxy
		GOLANG_VERSION GOPATH GOTOOLCHAIN HOME HOSTNAME LC_CTYPE OLDPWD PATH PWD SHLVL _`)
	known = append(known, wrapperEnv()...)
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
	if info, err := os.Stat(filepath.Dir(m.dir)); err != nil || info.Mode().Perm()&0o067 != 0 {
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
		"the workspace's config": func() string { b, _ := peek(ws, ".git/config"); return string(b) }(),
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
		eventually(t, spec.Workspace, "the bomb hits the limit", func() bool { _, err := peek(spec.Workspace, ".worktrees/"+testBranch+"/full"); return err == nil })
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

	t.Run("file", func(t *testing.T) {
		spec := testSpec(nextID(), p.workspace(t), steps(
			"sh dd if=/dev/zero of=big bs=1M count=200 2>&1 | tail -1; stat -c %s big", "sh echo written", "hang"))
		start(t, l, spec)
		eventually(t, spec.Workspace, "the file is written", logged(spec.Workspace, `"output": "written`))
		if out := output(t, spec.Workspace, "of=big"); !strings.HasSuffix(out, strconv.Itoa(100<<20)) {
			t.Errorf("a file grew past its limit: %s", out)
		}
	})
}

// fillDisk is the start of a program that puts 180 MiB on the disk.
const fillDisk = `import ctypes, mmap, os, subprocess, threading, time
def fill(path):
    fd = os.open(path, os.O_CREAT | os.O_RDWR)
    for _ in range(90):
        os.write(fd, os.urandom(1 << 20))
    return fd
def ready():
    open("ready", "w").close()
    time.sleep(3600)
`

// A sandbox over its disk limit ends, however the agent hides what it wrote.
func TestDockerDiskLimit(t *testing.T) {
	p, m := newProject(t), newMeter(t)
	for _, tc := range []struct{ name, program string }{
		{"plain", `
fill("a"); fill("/scratch/b")
ready()`},
		{"deleted and open", `
for path in "a", "/scratch/b":
    fill(path); os.unlink(path)
ready()`},
		{"deleted and mapped", `
kept = []
for path in "a", "/scratch/b":
    fd = fill(path); kept.append(mmap.mmap(fd, 0, trackfd=False)); os.close(fd); os.unlink(path)
ready()`},
		{"open in one thread only", `
# A thread of a C program that has descriptors of its own, which are in no
# list of the process.
open("hide.c", "w").write("""
#define _GNU_SOURCE
#include <sched.h>
#include <stdlib.h>
#include <string.h>
#include <fcntl.h>
#include <unistd.h>
static char stack[1 << 20], data[1 << 20];
static int hide(void *_) {
	char *paths[] = {"a", "/scratch/b"};
	memset(data, 7, sizeof data);
	for (int i = 0; i < 2; i++) {
		int fd = open(paths[i], O_CREAT | O_RDWR, 0600);
		for (int n = 0; n < 90; n++) if (write(fd, data, sizeof data) < 0) _exit(1);
		unlink(paths[i]);
	}
	close(open("ready", O_CREAT | O_RDWR, 0600));
	for (;;) pause();
}
int main() {
	clone(hide, stack + sizeof stack, CLONE_VM | CLONE_FS | CLONE_SIGHAND | CLONE_THREAD | CLONE_SYSVSEM, 0);
	for (;;) pause();
}
""")
assert os.system("gcc -o /scratch/hide hide.c") == 0
os.execv("/scratch/hide", ["hide"])`},
		{"mapped after the first thread has gone", `
# /proc shows such a process without any memory.
open("hide.c", "w").write("""
#define _GNU_SOURCE
#include <fcntl.h>
#include <pthread.h>
#include <string.h>
#include <sys/mman.h>
#include <sys/syscall.h>
#include <unistd.h>
static void *hide(void *_) {
	char *paths[] = {"a", "/scratch/b"};
	sleep(1);
	for (int i = 0; i < 2; i++) {
		int fd = open(paths[i], O_CREAT | O_RDWR, 0600);
		if (ftruncate(fd, 90 << 20)) _exit(1);
		char *at = mmap(0, 90 << 20, PROT_READ | PROT_WRITE, MAP_SHARED, fd, 0);
		memset(at, 7, 90 << 20);
		msync(at, 90 << 20, MS_SYNC);
		close(fd);
		unlink(paths[i]);
	}
	close(open("ready", O_CREAT | O_RDWR, 0600));
	for (;;) pause();
}
int main() {
	pthread_t t;
	pthread_create(&t, 0, hide, 0);
	syscall(SYS_exit, 0);
}
""")
assert os.system("gcc -pthread -o /scratch/hide hide.c") == 0
os.execv("/scratch/hide", ["hide"])`},
		{"a program that has unmapped itself", `
# Only /proc/<pid>/exe still names its file. It goes on in memory of its own.
open("hide.c", "w").write("""
#define _GNU_SOURCE
#include <fcntl.h>
#include <stdio.h>
#include <string.h>
#include <sys/mman.h>
#include <sys/syscall.h>
#include <unistd.h>
__attribute__((noinline, section("elsewhere"))) static void away(char *from, unsigned long size, long (*call)(long, ...)) {
	call(SYS_munmap, from, size);
	for (;;) call(SYS_pause);
}
int main(int n, char **args) {
	unlink(args[0]);
	close(open(args[1], O_CREAT | O_RDWR, 0600));
	char line[4096]; unsigned long from = 0, to = 0, a, b;
	FILE *maps = fopen("/proc/self/maps", "r");
	while (fgets(line, sizeof line, maps))
		if (strstr(line, args[2]) && sscanf(line, "%lx-%lx", &a, &b) == 2) { if (!from) from = a; to = b; }
	fclose(maps);
	void *code = mmap(0, 4096, PROT_READ | PROT_WRITE | PROT_EXEC, MAP_PRIVATE | MAP_ANONYMOUS, -1, 0);
	memcpy(code, away, 512);
	((void (*)(char *, unsigned long, long (*)(long, ...)))code)((char *)from, to - from, syscall);
}
""")
assert os.system("gcc -O1 -fcf-protection=none -fno-stack-protector -o hide hide.c && cp hide /scratch/hide") == 0
for i, path in enumerate(["./hide", "/scratch/hide"]):
    with open(path, "ab") as f: f.write(os.urandom(90 << 20)); f.flush(); os.fsync(f.fileno())
    subprocess.Popen([path, "up%d" % i, "hide"])
while not (os.path.exists("up0") and os.path.exists("up1")): time.sleep(.1)
time.sleep(1); ready()`},
		{"in a closed directory", `
for path in "a", "/scratch/b":
    os.mkdir(path); fill(path + "/x"); os.chmod(path, 0)
ready()`},
		{"stopping whatever measures", `
import signal
def stop():
    while True:
        for pid in filter(str.isdigit, os.listdir("/proc")):
            try:
                if open("/proc/" + pid + "/comm").read().strip() in ("du", "find", "awk", "timeout", "bash") and int(pid) > os.getpid():
                    os.kill(int(pid), signal.SIGSTOP)
            except OSError:
                pass
threading.Thread(target=stop, daemon=True).start()
fill("a"); fill("/scratch/b")
ready()`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if isRootless() && (tc.name == "deleted and mapped" || tc.name == "mapped after the first thread has gone") {
				t.Skip("the kernel shows these files to no container of a rootless daemon; see disk.go")
			}
			l := newDocker(t, m, Limits{DiskBytes: 150 << 20})
			spec := testSpec(nextID(), p.workspace(t), steps(
				"write fill.py "+strings.ReplaceAll(fillDisk+tc.program, "\n", `\n`), "sh python3 fill.py"))
			start(t, l, spec)
			eventually(t, spec.Workspace, "the disk is filled", func() bool { _, err := peek(spec.Workspace, ".worktrees/"+testBranch+"/ready"); return err == nil })
			// A launcher that has not measured yet does so at once.
			l = newDocker(t, m, Limits{DiskBytes: 150 << 20})
			eventually(t, spec.Workspace, "the sandbox ends", func() bool { return !status(t, l, spec.RunID).Alive })
		})
	}
}

// A sandbox within its limit goes on, whatever is measured, and the
// measurement counts everything once.
func TestDockerMeasures(t *testing.T) {
	p, m := newProject(t), newMeter(t)
	l := newDocker(t, m, Limits{})
	spec := testSpec(nextID(), p.workspace(t), steps(
		"write fill.py "+strings.ReplaceAll(fillDisk+`
fd = fill("a"); os.link("a", "b"); os.dup(fd)
fd = fill("/scratch/c"); os.unlink("/scratch/c"); more = [os.dup(fd), mmap.mmap(fd, 0)]
os.memfd_create("not on disk"); open("/dev/shm/neither", "w").write("x" * (50 << 20))
ready()`, "\n", `\n`), "sh python3 fill.py"))
	start(t, l, spec)
	eventually(t, spec.Workspace, "the disk is filled", func() bool { _, err := peek(spec.Workspace, ".worktrees/"+testBranch+"/ready"); return err == nil })
	c, err := l.find(t.Context(), spec.Agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	used, err := l.used(t.Context(), spec.Agent.ID, c.ID)
	if err != nil || used < 180<<20 || used > 185<<20 {
		t.Errorf("used = %d MiB, %v, want little more than 180", used>>20, err)
	}
	if !status(t, l, spec.RunID).Alive {
		t.Error("it was ended")
	}
}

// The host keeps some disk whatever a sandbox does, and without anybody asking.
func TestDockerLeavesTheHostRoom(t *testing.T) {
	p, m := newProject(t), newMeter(t)
	spec := testSpec(nextID(), p.workspace(t), steps("hang"))
	roomy := newDocker(t, m, Limits{})
	start(t, roomy, spec)
	free, err := roomy.freeSpace(filepath.Dir(spec.Workspace))
	if err != nil {
		t.Fatal(err)
	}
	// A runner that comes back to a full disk. Others use this disk too, so the
	// limit is far from where it is now.
	full := newDocker(t, m, Limits{FreeBytes: 3 * free})
	if !status(t, full, spec.RunID).Alive {
		t.Error("it ended before")
	}
	for deadline := time.Now().Add(30 * time.Second); dockerOutput(t, "inspect", "--format", "{{.State.Running}}", agentName(spec.Agent.ID)) != "false\n"; {
		if time.Now().After(deadline) {
			t.Fatal("it still runs")
		}
		time.Sleep(100 * time.Millisecond)
	}
	// What it wrote is the reason that there is no room. So it can be saved with
	// less, and is not when there is none at all.
	if err := full.Export(t.Context(), spec.Agent.ID, io.Discard); !errors.Is(err, runner.ErrNoRoom) {
		t.Errorf("Export: %v", err)
	}
	if left := dockerOutput(t, "ps", "--all", "--quiet", "--filter", "label="+LabelRole+"="+RoleExport, "--filter", "label="+LabelAgent+"="+strconv.FormatInt(spec.Agent.ID, 10)); left != "" {
		t.Errorf("the exporter is left: %s", left)
	}
	l := newDocker(t, m, Limits{FreeBytes: free + free/2})
	if err := l.Export(t.Context(), spec.Agent.ID, io.Discard); err != nil {
		t.Errorf("Export: %v", err)
	}

	next := testSpec(nextID(), p.workspace(t), steps(doneLine))
	if err := l.Start(t.Context(), next); !errors.Is(err, runner.ErrNoRoom) {
		t.Errorf("Start: %v", err)
	}
	if list, err := l.List(t.Context(), next.RunID); err != nil || len(list) != 0 {
		t.Errorf("List = %v, %v", list, err)
	}
}

// Nothing in a sandbox takes disk without writing to it. Programs that ask
// get the answer of a file system that cannot do it.
func TestDockerRefusesToReserveDisk(t *testing.T) {
	p, m := newProject(t), newMeter(t)
	l := newDocker(t, m, Limits{})
	const program = `
import ctypes, errno, fcntl, os, struct
fd = os.open("x", os.O_CREAT | os.O_RDWR)
size = lambda: os.fstat(fd).st_blocks * 512
def ask(name, call):
    try:
        call(); print(name, "worked")
    except OSError as e:
        print(name, errno.errorcode[e.errno], size())
libc = ctypes.CDLL(None, use_errno=True)
def c(*args):
    if libc.syscall(*args) < 0: raise OSError(ctypes.get_errno(), "")
ask("fallocate", lambda: c({"x86_64": 285, "aarch64": 47}[os.uname().machine], fd, 1, ctypes.c_long(0), ctypes.c_long(1 << 26)))
for request in 0x40305828, 0x4030582a, 0x40305839:
    ask(hex(request), lambda: fcntl.ioctl(fd, request, struct.pack("hhqqii4i", 0, 0, 0, 1 << 26, 0, 0, 0, 0, 0, 0)))
ask("io_uring", lambda: c(425, 8, 0))
os.posix_fallocate(fd, 0, 1 << 20)
print("written instead", size())
`
	spec := testSpec(nextID(), p.workspace(t), steps(
		"write ask.py "+strings.ReplaceAll(program, "\n", `\n`), "sh python3 ask.py", "commit Ask", doneLine))
	start(t, l, spec)
	ended(t, l, spec)
	want := "fallocate ENOTSUP 0\n0x40305828 ENOTSUP 0\n0x4030582a ENOTSUP 0\n0x40305839 ENOTSUP 0\nio_uring ENOSYS 0\nwritten instead 1048576"
	if got := output(t, spec.Workspace, "ask.py"); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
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
	want := 1 // the scratch space
	if l.cfg.Account != nil {
		want = 2 // and the workspace
	}
	if len(volumes) != want {
		t.Fatalf("volumes = %v, want %d", volumes, want)
	}
	for range 2 {
		if err := l.Remove(t.Context(), spec.Agent.ID); err != nil {
			t.Fatal(err)
		}
	}
	for _, volume := range volumes {
		if err := exec.Command("docker", "volume", "inspect", volume).Run(); err == nil {
			t.Error("a volume is still there")
		}
	}
	if left := dockerOutput(t, "ps", "--all", "--quiet", "--filter", "label="+LabelAgent+"="+strconv.FormatInt(spec.Agent.ID, 10)); left != "" {
		t.Errorf("containers left: %s", left)
	}
}

// A container that only has the name of a sandbox belongs to somebody else.
func TestDockerLeavesOthersAlone(t *testing.T) {
	image := testImage(t)
	p, m := newProject(t), newMeter(t)
	l := newDocker(t, m, Limits{})
	id := nextID()
	name := agentName(id)
	foreign := strings.TrimSpace(dockerOutput(t, "run", "--detach", "--name", name, "--network", "none", "--entrypoint", "sleep", image, "600"))
	t.Cleanup(func() { dockerOutput(t, "rm", "--force", "--volumes", foreign) })

	ctx := t.Context()
	if err := errors.Join(l.Kill(ctx, id), l.Remove(ctx, id)); err != nil {
		t.Error(err)
	}
	if err := l.Export(ctx, id, io.Discard); !errors.Is(err, ErrUnknown) {
		t.Errorf("Export: %v", err)
	}
	if err := l.Start(ctx, testSpec(id, p.workspace(t), steps(doneLine))); err == nil {
		t.Error("Start took somebody else's container for its own")
	}
	if list, err := l.List(ctx, id); err != nil || len(list) != 0 {
		t.Errorf("List = %v, %v", list, err)
	}
	if state := dockerOutput(t, "inspect", "--format", "{{.State.Status}}", foreign); state != "running\n" {
		t.Errorf("somebody else's container is %s", state)
	}
}

// --- without a daemon -------------------------------------------------------------

func TestCreateArgs(t *testing.T) {
	spec := testSpec(9, "/srv/ws", "x")
	args, err := createArgs(agentSettings(spec, "worker:1", "/srv/meter/9", "abc", 1007, 1007, Limits{}.withDefaults()))
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Join(args, " ") + " "
	for _, want := range []string{
		"--network none ", "--cap-drop ALL ", "--security-opt no-new-privileges ", "--read-only ",
		"--user 1007:1007 ", "--restart no ", "--pids-limit 4096 ", "--memory 17179869184 --memory-swap 17179869184 ",
		"--cpus 8 ", "--pull never ", "--env HTTPS_PROXY= --env https_proxy= ",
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

	// In a volume, the meter's socket is all that is left of the host.
	inside := agentSettings(spec, "worker:1", "/srv/meter/9", "abc", 10001, 10001, Limits{}.withDefaults())
	inside.inVolume()
	args, err = createArgs(inside)
	if line = strings.Join(args, " "); err != nil || strings.Contains(line, "/srv/ws") || strings.Count(line, "type=bind") != 1 ||
		!strings.Contains(line, "--mount type=volume,dst=/workspace,") {
		t.Errorf("%v in: %s", err, line)
	}

	args, err = createArgs(exportSettings(9, "x", "worker:1", "/srv/ws", "b", "abc", 1007, 1007))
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

func TestDaemon(t *testing.T) {
	full := daemon{MemoryLimit: true, PidsLimit: true, CPUQuota: true, NCPU: 48}
	rootless := full
	rootless.SecurityOptions = []string{"name=seccomp,profile=builtin", "name=rootless", "name=cgroupns"}
	remapped := full
	remapped.SecurityOptions = []string{"name=userns"}
	for name, c := range map[string]struct {
		d  daemon
		ok bool
	}{
		"system":                   {full, true},
		"rootless":                 {rootless, true},
		"without memory limits":    {daemon{PidsLimit: true}, false},
		"without process limits":   {daemon{MemoryLimit: true}, false},
		"with remapped user ids":   {remapped, false},
		"without a limit on cores": {daemon{MemoryLimit: true, PidsLimit: true}, true},
	} {
		if err := c.d.check(); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
	if uid, gid := (&Docker{}).sandboxUser(rootless); uid != workerUID || gid != 0 {
		t.Errorf("rootless runs as %d:%d", uid, gid)
	}
	// The group 0 of another account's daemon opens that daemon's socket.
	if uid, gid := (&Docker{cfg: DockerConfig{Account: &Account{}}}).sandboxUser(rootless); uid != workerUID || gid != workerUID {
		t.Errorf("in another account's daemon it runs as %d:%d", uid, gid)
	}
	// Docker refuses more cores than there are, and any limit it cannot keep.
	for _, c := range []struct {
		d    daemon
		want float64
	}{{full, 8}, {daemon{NCPU: 4, CPUQuota: true}, 4}, {daemon{NCPU: 48}, 0}} {
		if got := c.d.fit(DefaultLimits).CPUs; got != c.want {
			t.Errorf("%+v: %v CPUs, want %v", c.d, got, c.want)
		}
	}
	args, err := createArgs(Settings{UID: 1, Limits: Limits{PIDs: 1}})
	if err != nil || slices.Contains(args, "--cpus") {
		t.Errorf("a limit of no CPUs is asked for: %v, %v", args, err)
	}
}

func TestServerHasAName(t *testing.T) {
	for server, ok := range map[string]bool{
		"https://worklode.example.com": true, "http://worklode.host:8080": true,
		"http://10.0.0.7:8080": false, "": false,
		"http://localhost:8080": false, "http://a.localhost": false, "http://127.0.0.1:8080": false, "http://[::1]:8080": false,
	} {
		if err := throughProxy(server); (err == nil) != ok {
			t.Errorf("%s: %v", server, err)
		}
	}
}

func TestImageIsNamedByContent(t *testing.T) {
	for image, ok := range map[string]bool{
		"worklode-worker:b6e07254fb886791":     true,
		"localhost:5000/worklode-worker:1f":    true,
		"worker@sha256:9e90ede802d84ae4c908ce": true,
		"sha256:9e90ede802d84ae4c908ce":        true,
		"worklode-worker":                      false,
		"localhost:5000/worklode-worker":       false,
		"worklode-worker:latest":               false,
		"":                                     false,
	} {
		_, err := NewDocker(DockerConfig{Image: image, Sockets: func(int64) string { return "" }})
		if (err == nil) != ok {
			t.Errorf("%q: %v", image, err)
		}
	}
}

func TestLimitFlags(t *testing.T) {
	var l Limits
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	l.AddFlags(fs)
	if l != DefaultLimits {
		t.Errorf("the defaults are %+v", l)
	}
	if err := fs.Parse([]string{"--sandbox-cpus", "2.5", "--sandbox-memory-gib", "6"}); err != nil {
		t.Fatal(err)
	}
	want := DefaultLimits
	want.CPUs, want.MemoryBytes = 2.5, 6<<30
	if l != want {
		t.Errorf("got %+v, want %+v", l, want)
	}
	for _, bad := range []string{"0", "-1", "8g", ""} {
		if err := fs.Parse([]string{"--sandbox-disk-gib", bad}); err == nil {
			t.Errorf("%q GiB is accepted", bad)
		}
	}
}
