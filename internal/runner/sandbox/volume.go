package sandbox

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/sunstoneinstitute/worklode/docker/worker"
)

// A workspace in a volume, for a daemon of another account (DockerConfig.Account).
//
// No file of one account is then opened by the other. The runner's clone goes
// into the container as a tar, the work comes out as a bundle, and the little
// that the runner wants to know in between comes from look.py. The daemon tells
// all of it, and whoever got out of a container is the daemon. So nothing it says
// is a path, a name or an option here before it was checked, and it is never more
// than fits.

const (
	// fillPatience is how long a clone may take on its way into a container.
	fillPatience = 8 * time.Minute
	// lookAgain is how old the news of a live workspace may be.
	lookAgain = time.Minute
	// lookPatience is how long one look may take.
	lookPatience = time.Minute
	// lookTries is how often a look at a dead workspace may fail before it
	// counts as one without a result.
	lookTries = 3
)

// The launcher's own record of what it has started: an empty file for each
// agent, from before its container is made until after it is gone.

func (d *Docker) records() string { return filepath.Join(d.cfg.Dir, "started") }

func (d *Docker) note(agentID int64) error {
	if d.cfg.Account == nil {
		return nil
	}
	err := os.MkdirAll(d.records(), 0o700)
	if err == nil {
		err = os.WriteFile(filepath.Join(d.records(), strconv.FormatInt(agentID, 10)), nil, 0o600)
	}
	if err != nil {
		return fmt.Errorf("write down that agent %d starts: %w", agentID, err)
	}
	return nil
}

func (d *Docker) forget(agentID int64) {
	if d.cfg.Account != nil {
		_ = os.Remove(filepath.Join(d.records(), strconv.FormatInt(agentID, 10))) // one too many finds no container
	}
}

func (d *Docker) started() ([]int64, error) {
	files, err := os.ReadDir(d.records())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read which agents were started: %w", err)
	}
	var ids []int64
	for _, f := range files {
		if id, err := strconv.ParseInt(f.Name(), 10, 64); err == nil {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// seen is what look.py says about a workspace.
type seen struct {
	Active float64 `json:"active"`
	Result string  `json:"result"`
	Log    string  `json:"log"`

	at    time.Time // when it was asked
	final bool      // whether the sandbox was dead, so that nothing changes
}

// VolumeOf says for a person where the workspace of an agent is, with an account
// of its own.
func VolumeOf(agentID int64) string {
	return workspacePath + " in the container " + agentName(agentID)
}

// active is when anything in the workspace last changed.
func (s seen) active() time.Time {
	switch now := float64(s.at.UnixMilli()) / 1000; {
	case s.Active <= 0:
		return time.Time{}
	case s.Active > now: // it is the agent's word, and a file may have any date
		return s.at
	}
	return time.UnixMilli(int64(s.Active * 1000))
}

// fill copies the runner's clone into the volume of a container that has not
// started yet, and deletes it. Every file belongs to the sandbox's user in there.
func (d *Docker) fill(ctx context.Context, containerID, workspace string, uid, gid int) error {
	ctx, cancel := context.WithTimeout(ctx, fillPatience)
	defer cancel()
	cmd := exec.CommandContext(ctx, d.cfg.Command, "cp", "-", containerID+":"+workspacePath) //nolint:gosec // the operator's docker command
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	said := &capped{max: maxSaid, drop: true}
	cmd.Stdout, cmd.Stderr = said, said
	if err := cmd.Start(); err != nil {
		return err
	}
	err = errors.Join(pack(in, workspace, uid, gid), in.Close())
	if werr := cmd.Wait(); werr != nil {
		err = fmt.Errorf("docker cp: %w: %s", errors.Join(werr, err), oneLine(said.Bytes()))
	}
	if err != nil {
		return err
	}
	return removeWorkspace(workspace)
}

// pack writes a directory as a tar in which everything belongs to uid. The runner
// alone has written to the directory.
func pack(w io.Writer, dir string, uid, gid int) error {
	t := tar.NewWriter(w)
	err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, err := filepath.Rel(dir, path)
		if err != nil || name == "." {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		link := ""
		switch {
		case info.IsDir(), info.Mode().IsRegular():
		case info.Mode()&fs.ModeSymlink != 0:
			if link, err = os.Readlink(path); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%s is neither a file, a directory nor a link", name)
		}
		h, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		h.Name, h.Uid, h.Gid, h.Uname, h.Gname = name, uid, gid, "", ""
		if info.IsDir() {
			h.Name += "/"
		}
		if err := t.WriteHeader(h); err != nil || !info.Mode().IsRegular() {
			return err
		}
		f, err := os.Open(path) //nolint:gosec // in the runner's own clone
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(t, f)
		return err
	})
	return errors.Join(err, t.Close())
}

// lookInto asks a container of its own what is in a sandbox's workspace. It sees
// nothing else of the sandbox, and cannot write to it.
func (d *Docker) lookInto(ctx context.Context, agentID int64, volume string, logBytes int) (seen, error) {
	if volume == "" {
		return seen{}, errors.New("it has no workspace")
	}
	script, err := worker.Files.ReadFile("look.py")
	if err != nil {
		return seen{}, err
	}
	select {
	case d.helpers <- struct{}{}:
		defer func() { <-d.helpers }()
	case <-ctx.Done():
		return seen{}, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(ctx, 2*lookPatience)
	defer cancel()
	args := append(helperArgs(roleLook, agentID),
		"--cap-add", "DAC_READ_SEARCH", // whatever its modes are
		"--mount", "type=volume,src="+volume+",dst="+workspacePath+",readonly",
		"--memory", "1g", "--pids-limit", "64",
		"--env", "PATH=/usr/local/bin:/usr/bin:/bin", "--env", "HOME=/", "--workdir", "/",
		"--entrypoint", "timeout", d.cfg.Image, "--kill-after=5", strconv.Itoa(int(lookPatience.Seconds())),
		"python3", "-I", "-c", string(script), workspacePath, strconv.Itoa(logBytes))
	at := time.Now()
	out, err := d.docker(ctx, args...)
	if err != nil {
		return seen{}, err
	}
	s := seen{at: at}
	if err := json.Unmarshal(out, &s); err != nil {
		return seen{}, fmt.Errorf("read what is in the workspace: %w", err)
	}
	// look.py has the same limits, in a container of that daemon.
	if len(s.Result) > maxResult {
		s.Result = ""
	}
	s.Log = s.Log[max(0, len(s.Log)-maxLog):]
	return s, nil
}

// lookAll returns what is known of the workspaces of these sandboxes, and asks
// where that is too old. A look that fails holds up nobody: a live sandbox is then
// as active as it was, and a dead one has no result, like one that crashed.
func (d *Docker) lookAll(ctx context.Context, found map[int64]container) map[int64]seen {
	var (
		mu   sync.Mutex
		all  = map[int64]seen{}
		wait sync.WaitGroup
	)
	for id, c := range found {
		d.mu.Lock()
		last, known := d.seen[id]
		d.mu.Unlock()
		if known && (last.final || c.State.Running && time.Since(last.at) < lookAgain) {
			mu.Lock()
			all[id] = last
			mu.Unlock()
			continue
		}
		wait.Go(func() {
			s, err := d.lookInto(ctx, id, c.workspaceVolume(), 0)
			for try := 1; err != nil && !c.State.Running && try < lookTries && ctx.Err() == nil; try++ {
				time.Sleep(time.Second)
				s, err = d.lookInto(ctx, id, c.workspaceVolume(), 0)
			}
			if err != nil {
				slog.Warn("cannot look into a workspace", "agent", id, "alive", c.State.Running, "error", err)
				s = seen{Active: last.Active, at: time.Now()}
			}
			s.final = !c.State.Running && ctx.Err() == nil
			d.mu.Lock()
			d.seen[id] = s
			d.mu.Unlock()
			mu.Lock()
			all[id] = s
			mu.Unlock()
		})
	}
	wait.Wait()
	return all
}

// workspaceVolume is the name of the volume an agent works in, or nothing.
func (c container) workspaceVolume() string {
	for _, m := range c.Mounts {
		if m.Type == "volume" && m.Destination == workspacePath && dockerID.MatchString(m.Name) {
			return m.Name
		}
	}
	return ""
}

// capped keeps the first bytes of what a program prints. Then it drops the rest,
// or stops the program. The buffer has a name because io.Copy would go round
// Write if capped had the buffer's other methods.
type capped struct {
	buf  bytes.Buffer
	max  int
	drop bool
}

func (c *capped) Bytes() []byte { return c.buf.Bytes() }

func (c *capped) Write(p []byte) (int, error) {
	if room := c.max - c.buf.Len(); len(p) > room {
		c.buf.Write(p[:max(room, 0)])
		if !c.drop {
			return 0, fmt.Errorf("it printed more than %d bytes", c.max)
		}
		return len(p), nil
	}
	return c.buf.Write(p)
}

// atMost passes on up to left bytes, and fails after that with left below 0.
type atMost struct {
	w    io.Writer
	left int64
}

func (a *atMost) Write(p []byte) (int, error) {
	if a.left -= int64(len(p)); a.left < 0 {
		return 0, errors.New("that is too much")
	}
	return a.w.Write(p)
}
