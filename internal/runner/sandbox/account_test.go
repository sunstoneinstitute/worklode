package sandbox

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"io/fs"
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
)

// The docker tests run against whatever daemon they find. When that is a rootless
// one of another account, the workspaces are volumes, and the tests have to ask
// Docker for what is in them.

var isRootless = sync.OnceValue(func() bool {
	info, err := exec.Command("docker", "info", "--format", "{{.SecurityOptions}}").Output()
	return err == nil && strings.Contains(string(info), "name=rootless")
})

// agentsAccount is whose the daemon is, or nil when nothing is kept apart.
var agentsAccount = sync.OnceValue(func() *Account {
	if !isRootless() {
		return nil
	}
	host, err := exec.Command("docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}").Output()
	if err != nil {
		return nil
	}
	st, err := os.Stat(strings.TrimPrefix(strings.TrimSpace(string(host)), "unix://"))
	if err != nil {
		return nil
	}
	owner := st.Sys().(*syscall.Stat_t)
	if int(owner.Uid) == os.Getuid() {
		return nil
	}
	return &Account{Name: accountName(int(owner.Uid)), UID: int(owner.Uid), GID: int(owner.Gid)}
})

// workspaces names the container that has a workspace in a volume.
var workspaces sync.Map

// peek returns a file of a workspace, wherever that is.
func peek(workspace, name string) ([]byte, error) {
	if b, err := os.ReadFile(filepath.Join(workspace, name)); err == nil {
		return b, nil
	}
	container, ok := workspaces.Load(workspace)
	if !ok {
		return nil, fs.ErrNotExist
	}
	out, err := exec.Command("docker", "cp", container.(string)+":"+workspacePath+"/"+name, "-").Output()
	if err != nil {
		return nil, err
	}
	files := tar.NewReader(bytes.NewReader(out))
	if _, err := files.Next(); err != nil {
		return nil, err
	}
	return io.ReadAll(files)
}

func TestCheckAccount(t *testing.T) {
	me := os.Getuid()
	agents := &Account{Name: "agents", UID: me + 5, GID: me + 5}
	for name, tc := range map[string]struct {
		want  *Account
		uid   int
		known bool
		err   string // part of it; "" for none
	}{
		"my own":                      {nil, me, true, ""},
		"root's":                      {nil, 0, true, ""},
		"somewhere else":              {nil, 0, false, ""},
		"another's, not named":        {nil, me + 5, true, "name it with --agents-account"},
		"the one named":               {agents, me + 5, true, ""},
		"my own, but should not be":   {agents, me, true, "this runner's own account"},
		"a third one's":               {agents, me + 6, true, "not as agents"},
		"nobody knows, but should be": {agents, 0, false, "nobody can tell"},
	} {
		d := &Docker{cfg: DockerConfig{Account: tc.want}}
		if err := d.checkAccount(tc.uid, tc.known); (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := FindAccount("root"); err == nil {
		t.Error("root's account is taken for the agents'")
	}
	if _, err := FindAccount(accountName(me)); err == nil {
		t.Error("the runner's own account is taken for the agents'")
	}
	if _, err := FindAccount("no-such-account-here"); err == nil {
		t.Error("an account that does not exist is taken for the agents'")
	}
}

// fakeDocker is a docker command that answers from files in a directory: the
// daemon of somebody who got out of a container.
func fakeDocker(t *testing.T, script string) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(name, []byte("#!/bin/bash\n"+script), 0o755); err != nil { //nolint:gosec // it is a program
		t.Fatal(err)
	}
	return name
}

const fakeID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// Whoever got out of a container is the daemon, so its answers are hostile. None
// of them becomes a path of the host or an option of the next command.
func TestLyingDaemon(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "ws")
	write(t, filepath.Join(secret, resultFile), `{"outcome": "done", "title": "from the host"}`)
	inspect := func(id, mounts string) string {
		return `[{"Id": "` + id + `", "Name": "/worklode-agent-7", "State": {"Status": "exited", "Running": false}, "Config": {"Image": "--env-file=/etc/passwd", "User": "5:5",
			"Labels": {"worklode.role": "agent", "worklode.agent": "7", "worklode.run": "7", "worklode.workspace": "` + secret + `"}}, "Mounts": [` + mounts + `]}]`
	}
	volume := `{"Type": "volume", "Name": "` + fakeID + `", "Destination": "/workspace"}`
	for name, tc := range map[string]struct{ id, mounts, ls string }{
		"a path in a label":           {fakeID, volume, fakeID},
		"no volume":                   {fakeID, ``, fakeID},
		"a volume that is an option":  {fakeID, `{"Type": "volume", "Name": "x,type=bind,src=/etc", "Destination": "/workspace"}`, fakeID},
		"a volume that is a path":     {fakeID, `{"Type": "volume", "Name": "/etc", "Destination": "/workspace"}`, fakeID},
		"an id that is an option":     {"--env-file=/etc/passwd", volume, fakeID},
		"a listed id that is options": {fakeID, volume, "--env-file=/etc/passwd"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			log := filepath.Join(t.TempDir(), "asked")
			command := fakeDocker(t, `printf '%s\n' "$*" | head -c 3000 >>`+log+`
case "$1 $2" in
"container ls") echo '`+tc.ls+`' ;;
"container inspect") echo '`+inspect(tc.id, tc.mounts)+`' ;;
"info "*) echo '{"MemoryLimit": true, "PidsLimit": true, "DockerRootDir": "/", "SecurityOptions": ["name=rootless"]}' ;;
"context inspect") echo unix://`+filepath.Dir(log)+` ;;
"run "*) echo '{"active": 5}' ;;
esac
`)
			// The socket's owner is this user here, so that check is left out.
			d, err := NewDocker(DockerConfig{Image: "worker:1", Command: command, Sockets: func(int64) string { return "/s" },
				Dir: t.TempDir(), Logs: t.TempDir(), Limits: Limits{FreeBytes: 1}, Account: &Account{Name: "agents", UID: 1, GID: 1}})
			if err != nil {
				t.Fatal(err)
			}
			d.info = &daemon{MemoryLimit: true, PidsLimit: true, DockerRootDir: "/", SecurityOptions: []string{"name=rootless"}}
			if err := d.note(7); err != nil {
				t.Fatal(err)
			}
			list, lerr := d.List(t.Context(), 7)
			for _, s := range list {
				if s.Result != nil {
					t.Errorf("it read a file of the host: %+v", s.Result)
				}
			}
			_ = d.Export(t.Context(), 7, io.Discard)
			_ = d.Remove(t.Context(), 7)
			if _, err := os.Stat(filepath.Join(secret, resultFile)); err != nil {
				t.Errorf("it deleted a directory of the host: %v", err)
			}
			asked, _ := os.ReadFile(log)
			for _, bad := range []string{"--env-file", "type=bind,src=/etc", "src=/etc", secret} {
				if strings.Contains(string(asked), bad) {
					t.Errorf("%q got into a command (%v):\n%s", bad, lerr, asked)
				}
			}
		})
	}
}

// Nothing a daemon says fills the memory of the runner or its disk.
func TestDaemonThatNeverStops(t *testing.T) {
	d := &Docker{cfg: DockerConfig{Command: fakeDocker(t, "exec yes 2>&1")}}
	began := time.Now()
	if out, err := d.docker(t.Context(), "info"); err == nil || len(out) > maxAnswer {
		t.Errorf("%d bytes, %v", len(out), err)
	}
	if took := time.Since(began); took > time.Minute {
		t.Errorf("it took %s", took)
	}
	var all bytes.Buffer
	if n, err := io.Copy(&atMost{w: &all, left: 100}, strings.NewReader(strings.Repeat("x", 1000))); err == nil || all.Len() > 100 {
		t.Errorf("%d bytes got through, %v", n, err)
	}
}

// A clone arrives as it was, and as the sandbox's user's.
func TestPack(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, ".git", "HEAD"), "ref: x")
	odd := "odd\nname \xff é " + strings.Repeat("long", 50)
	write(t, filepath.Join(dir, odd), "odd")
	write(t, filepath.Join(dir, "run.sh"), "run")
	if err := errors.Join(os.Chmod(filepath.Join(dir, "run.sh"), 0o755), os.Symlink("/etc/passwd", filepath.Join(dir, "link")),
		os.Mkdir(filepath.Join(dir, "closed"), 0o500)); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := pack(&b, dir, 10001, 10002); err != nil {
		t.Fatal(err)
	}
	var got []string
	files := tar.NewReader(&b)
	for {
		h, err := files.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Uid != 10001 || h.Gid != 10002 || h.Uname != "" || h.Gname != "" {
			t.Errorf("%q belongs to %d:%d (%s:%s)", h.Name, h.Uid, h.Gid, h.Uname, h.Gname)
		}
		text, _ := io.ReadAll(files)
		got = append(got, h.Name+"|"+fs.FileMode(h.Mode).String()+"|"+h.Linkname+string(text))
	}
	slices.Sort(got)
	want := []string{".git/HEAD|-rw-r--r--|ref: x", ".git/|-rwxr-xr-x|", "closed/|-r-x------|", "link|-rwxrwxrwx|/etc/passwd", odd + "|-rw-r--r--|odd", "run.sh|-rwxr-xr-x|run"}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("got\n%q\nwant\n%q", got, want)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := pack(io.Discard, dir, 1, 1); err == nil {
		t.Error("a pipe was packed")
	}
}

// look.py is what the runner knows of a workspace in a volume. The agent has
// written all of it.
func TestLook(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "secret")
	write(t, outside, `{"outcome": "done", "title": "secret"}`)
	look := func(t *testing.T, ws string) string {
		t.Helper()
		out, err := exec.Command("timeout", "20", "python3", "-I", filepath.Join("..", "..", "..", "docker", "worker", "look.py"), ws, "10").CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return string(out)
	}
	for name, tc := range map[string]struct {
		make func(ws string) error
		has  []string
	}{
		"plain": {func(ws string) error {
			return errors.Join(os.WriteFile(filepath.Join(ws, resultFile), []byte(`{"outcome": "done"}`), 0o600),
				os.WriteFile(filepath.Join(ws, logFile), []byte("0123456789 the end\xff"), 0o600))
		}, []string{`"result": "{\"outcome\": \"done\"}"`, `"log": "9 the end\ufffd"`}},
		"links": {func(ws string) error {
			return errors.Join(os.Symlink(outside, filepath.Join(ws, resultFile)), os.Symlink(outside, filepath.Join(ws, logFile)))
		}, []string{`"log": ""`}},
		"pipes": {func(ws string) error {
			return errors.Join(syscall.Mkfifo(filepath.Join(ws, resultFile), 0o600), syscall.Mkfifo(filepath.Join(ws, logFile), 0o600))
		}, []string{`"log": ""`}},
		"huge": {func(ws string) error {
			return os.WriteFile(filepath.Join(ws, resultFile), bytes.Repeat([]byte(" "), maxResult+1), 0o600)
		}, []string{`"log": ""`}},
		"a directory": {func(ws string) error { return os.Mkdir(filepath.Join(ws, resultFile), 0o700) }, []string{`"log": ""`}},
		"no .git":     {func(ws string) error { return os.RemoveAll(filepath.Join(ws, ".git")) }, []string{`"active": 0`, `"log": ""`}},
		".git is a link": {func(ws string) error {
			away := t.TempDir()
			return errors.Join(os.RemoveAll(filepath.Join(ws, ".git")), os.WriteFile(filepath.Join(away, ".worklode-result"), []byte("secret"), 0o600),
				os.Symlink(away, filepath.Join(ws, ".git")))
		}, []string{`"log": ""`}},
	} {
		ws := t.TempDir()
		if err := errors.Join(os.Mkdir(filepath.Join(ws, ".git"), 0o700), tc.make(ws)); err != nil {
			t.Fatal(err)
		}
		got := look(t, ws)
		for _, part := range tc.has {
			if !strings.Contains(got, part) {
				t.Errorf("%s: got %s, want it to have %s", name, got, part)
			}
		}
		if strings.Contains(got, "secret") || name != "plain" && strings.Contains(got, `"result"`) {
			t.Errorf("%s: got %s", name, got)
		}
	}

	// The time is that of the newest thing in there, packages left out.
	ws, at := t.TempDir(), time.Now().Add(-time.Hour).Truncate(time.Second)
	write(t, filepath.Join(ws, "a", "b"), "x")
	write(t, filepath.Join(ws, "node_modules", "new"), "x")
	for _, name := range []string{"a", "node_modules"} {
		if err := os.Chtimes(filepath.Join(ws, name), at.Add(-time.Hour), at.Add(-time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(filepath.Join(ws, "a", "b"), at, at); err != nil {
		t.Fatal(err)
	}
	if got, want := look(t, ws), `"active": `+strconv.FormatInt(at.Unix(), 10); !strings.Contains(got, want) {
		t.Errorf("got %s, want %s", got, want)
	}
	// A file may have any date. It is never one that has not come yet.
	now := time.Now()
	for _, tc := range []struct {
		active float64
		want   time.Time
	}{{0, time.Time{}}, {-5, time.Time{}}, {1e300, now}, {float64(at.Unix()), at}} {
		if got := (seen{Active: tc.active, at: now}).active(); !got.Equal(tc.want) {
			t.Errorf("%v is %v, want %v", tc.active, got, tc.want)
		}
	}
}
