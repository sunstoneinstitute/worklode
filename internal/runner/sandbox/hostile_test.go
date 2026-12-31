package sandbox

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// Tests with a daemon that belongs to whoever got out of a container.

// disks answers statfs with what is free in GiB on made-up disks. A directory
// that is on none of them does not exist, and "" is every one.
func disks(free map[string]int64) func(string, *syscall.Statfs_t) error {
	return func(dir string, st *syscall.Statfs_t) error {
		for on, n := range free {
			if dir == on || strings.HasPrefix(dir, on+"/") {
				*st = syscall.Statfs_t{Bsize: 1, Blocks: 1 << 50, Bavail: uint64(n * gib), Bfree: uint64(n * gib)}
				return nil
			}
		}
		return syscall.ENOENT
	}
}

// hostile is a launcher for the daemon of another account that the script plays.
func hostile(t *testing.T, script string) *Docker {
	t.Helper()
	d, err := NewDocker(DockerConfig{Image: "worker:1", Command: fakeDocker(t, script), Sockets: func(int64) string { return "/s" },
		Dir: t.TempDir(), Account: &Account{Name: "agents", UID: 1, GID: 1}, Limits: Limits{FreeBytes: 100 * gib, DiskBytes: 40 * gib}})
	if err != nil {
		t.Fatal(err)
	}
	// The socket's owner is this user here, so that check is left out.
	d.info = &daemon{MemoryLimit: true, PidsLimit: true, DockerRootDir: "/docker", SecurityOptions: []string{"name=rootless"}}
	return d
}

// asked counts the docker commands of this kind in a log that a script keeps.
func asked(t *testing.T, log, verb string) int {
	t.Helper()
	b, err := os.ReadFile(log)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	n := 0
	for l := range strings.Lines(string(b)) {
		if strings.HasPrefix(l, verb) {
			n++
		}
	}
	return n
}

// The daemon says where its data is. A disk that it names and that always has
// room hides nothing: the runner's own disk counts as well.
func TestDiskThatTheDaemonNames(t *testing.T) {
	for name, tc := range map[string]struct {
		root string
		free map[string]int64 // GiB
		err  string           // when a sandbox shall start; "" for none
		full bool             // whether every sandbox ends
	}{
		"room":                        {"/docker", map[string]int64{"/docker": 900, "/state": 900}, "", false},
		"Docker's disk is full":       {"/docker", map[string]int64{"/docker": 90, "/state": 900}, "not enough disk", true},
		"another disk has room":       {"/dev/shm", map[string]int64{"/dev/shm": 900, "/state": 90}, "not enough disk", true},
		"a directory that is not":     {"/gone", map[string]int64{"/state": 900}, "/gone", true},
		"not a directory at all":      {"--x", map[string]int64{"--x": 900, "/state": 900}, "--x", true},
		"nothing":                     {"", map[string]int64{"": 900, "/state": 900}, "where its data is", true},
		"the runner's is not there":   {"/docker", map[string]int64{"/docker": 900}, "/state", true},
		"a workspace that went is no": {"/docker", map[string]int64{"/docker": 900, "/state": 900}, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dead, log := filepath.Join(t.TempDir(), "dead"), filepath.Join(t.TempDir(), "log")
			d := hostile(t, `echo "$*" >>`+log+`
case "$1 $2" in
"kill "*) touch `+dead+` ;;
"container inspect") r=true; [ -e `+dead+` ] && r=false
  echo '[{"Id": "`+fakeID+`", "Name": "/worklode-agent-7", "State": {"Status": "x", "Running": '$r'}, "Config": {"Labels": {"worklode.role": "agent", "worklode.agent": "7"}}}]' ;;
esac`)
			d.cfg.Dir, d.statfs, d.info.DockerRootDir = "/state", disks(tc.free), tc.root
			if err := d.roomFor(*d.info, "/state/work/7"); (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
				t.Errorf("a sandbox would start with: %v", err)
			}
			ctx, stop := d.whileRoom(t.Context(), *d.info)
			defer stop()
			d.watch(7, fakeID, "")
			d.mu.Lock()
			d.watching[7].next = time.Now().Add(time.Hour) // no measurement
			d.mu.Unlock()
			for range 40 {
				if _, err := os.Stat(dead); err == nil {
					break
				}
				time.Sleep(50 * time.Millisecond)
			}
			if _, err := os.Stat(dead); (err == nil) != tc.full {
				t.Errorf("ended: %v, want %v", err == nil, tc.full)
			}
			// An export goes on down to half of that.
			if low := tc.full && tc.free[tc.root] != 90 && tc.free["/state"] != 90; low && ctx.Err() == nil {
				t.Error("an export goes on although nobody can see the disk")
			}
			d.unwatch(7)
		})
	}

	// With one account the daemon may be in a machine of its own, as on a Mac.
	d := &Docker{statfs: disks(map[string]int64{"/state": 900})}
	if err := d.roomFor(daemon{DockerRootDir: "/var/lib/docker"}, "/state/work/7"); err != nil {
		t.Errorf("with one account: %v", err)
	}
}

// What comes out of a sandbox lands on the runner's disk, so it ends where the
// runner would not take it over any more.
func TestExportIsBounded(t *testing.T) {
	d := hostile(t, `case "$1 $2" in
"container inspect") echo '[{"Id": "`+fakeID+`", "Name": "/worklode-agent-7", "Config": {"User": "5:5", "Labels": {"worklode.role": "agent", "worklode.agent": "7"}},
  "Mounts": [{"Type": "volume", "Name": "`+fakeID+`", "Destination": "/workspace"}]}]' ;;
"run "*) exec head -c 700M /dev/zero ;;
esac`)
	d.statfs = disks(map[string]int64{"": 900}) // all of them
	var n count
	if err := d.Export(t.Context(), 7, &n); err == nil || !strings.Contains(err.Error(), "512 MiB") || n > runner.MaxBundle {
		t.Errorf("%d MiB came out, %v", n>>20, err)
	}
}

type count int64

func (c *count) Write(p []byte) (int, error) { *c += count(len(p)); return len(p), nil }

var _ io.Writer = (*count)(nil)

// The daemon shows forty containers that nobody has started. The runner starts
// nothing for them, and for its own not all at the same time.
func TestContainersOfOthers(t *testing.T) {
	dir := t.TempDir()
	log, busy := filepath.Join(dir, "log"), filepath.Join(dir, "busy")
	if err := os.Mkdir(busy, 0o700); err != nil {
		t.Fatal(err)
	}
	d := hostile(t, `echo "$(echo "$*" | tr '\n' ' ' | head -c 300)" >>`+log+` # one write, as several run at a time
case "$1 $2" in
"container ls") for i in {10..49}; do printf '%064d\n' $i; done ;;
"container inspect") echo '['; c=
  for i in {10..49}; do echo "$c"'{"Id": "'$(printf %064d $i)'", "Name": "/worklode-agent-'$i'", "State": {"Status": "running", "Running": true},
    "Config": {"Labels": {"worklode.role": "agent", "worklode.run": "1", "worklode.agent": "'$i'"}},
    "Mounts": [{"Type": "volume", "Name": "'$(printf %064d $i)'", "Destination": "/workspace"}]}'; c=,; done; echo ']' ;;
"run "*) touch `+busy+`/$$; ls `+busy+` | wc -l >>`+dir+`/most; sleep 0.3; rm `+busy+`/$$; echo '{"active": 5}' ;;
esac`)
	d.statfs = disks(map[string]int64{"": 900}) // all of them
	d.looking = true                            // and nothing measures them meanwhile
	for id := int64(10); id < 22; id++ {
		if err := d.note(id); err != nil {
			t.Fatal(err)
		}
	}
	list, err := d.List(t.Context(), 1)
	if err != nil || len(list) != 12 || list[0].AgentID != 10 || list[11].AgentID != 21 {
		t.Errorf("it lists %d sandboxes, %v", len(list), err)
	}
	if n := asked(t, log, "run"); n != 12 {
		t.Errorf("it looked into %d workspaces, and has 12", n)
	}
	most, _ := os.ReadFile(filepath.Join(dir, "most"))
	for l := range strings.Lines(string(most)) {
		if n, _ := strconv.Atoi(strings.TrimSpace(l)); n > maxHelpers {
			t.Errorf("%d containers of its own ran at the same time", n)
			break
		}
	}
	for id := int64(10); id < 22; id++ {
		d.unwatch(id)
	}

	// A runner that starts again knows them, until they are gone.
	d.forget(10)
	again := &Docker{cfg: d.cfg}
	if ids, err := again.started(); err != nil || len(ids) != 11 || ids[0] != 11 {
		t.Errorf("after a new start it knows %v, %v", ids, err)
	}
}

// look.py bounds what it prints, but it runs in the daemon's container.
func TestLongAnswers(t *testing.T) {
	d := hostile(t, `case "$1" in run)
  printf '{"active": 5, "result": "'; head -c 2M /dev/zero | tr '\0' r; printf '", "log": "'; head -c 2M /dev/zero | tr '\0' l; echo 'end"}' ;;
esac`)
	s, err := d.lookInto(t.Context(), 7, fakeID, maxLog)
	if err != nil {
		t.Fatal(err)
	}
	if s.Result != "" || len(s.Log) != maxLog || !strings.HasSuffix(s.Log, "lend") {
		t.Errorf("a result of %d bytes and a log of %d", len(s.Result), len(s.Log))
	}
}

// What a Start left that did not get to its end goes with the next look, but
// not while a Start is at work.
func TestSweep(t *testing.T) {
	for name, apart := range map[string]bool{"two accounts": true, "one account": false} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			gone, log := filepath.Join(dir, "gone"), filepath.Join(dir, "log")
			d := hostile(t, `echo "$*" >>`+log+`
[ -e `+gone+` ] && exit
case "$1 $2" in
"container ls") echo `+fakeID+` ;;
"container inspect") echo '[{"Id": "`+fakeID+`", "Name": "/worklode-agent-7", "State": {"Status": "created"},
  "Config": {"Labels": {"worklode.role": "agent", "worklode.agent": "7", "worklode.run": "1"}}}]' ;;
"container rm") touch `+gone+` ;;
esac`)
			if !apart {
				d.cfg.Account = nil
			} else if err := d.note(7); err != nil {
				t.Fatal(err)
			}
			d.starts.RLock()
			if list, err := d.List(t.Context(), 1); err != nil || len(list) != 0 || asked(t, log, "container rm") != 0 {
				t.Errorf("while a Start is at work: %v, %v, %d removed", list, err, asked(t, log, "container rm"))
			}
			d.starts.RUnlock()
			if list, err := d.List(t.Context(), 1); err != nil || len(list) != 0 || asked(t, log, "container rm --force --volumes "+fakeID) != 1 {
				t.Errorf("after it: %v, %v, %d removed", list, err, asked(t, log, "container rm"))
			}
			if ids, err := d.started(); err != nil || len(ids) != 0 {
				t.Errorf("it still knows %v, %v", ids, err)
			}
		})
	}
	if _, err := NewDocker(DockerConfig{Image: "worker:1", Sockets: func(int64) string { return "/s" }, Account: &Account{UID: 1}}); err == nil {
		t.Error("a launcher that cannot keep what it has started was made")
	}
}
