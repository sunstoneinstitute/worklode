package sandbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sunstoneinstitute/worklode/docker/worker"
	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// The disk of the sandboxes. Docker limits it only on a file system with
// project quotas, and an ordinary ext4 host has none. So a Docker launcher
// watches, from the moment it starts or first lists a sandbox:
//
//   - Every second it asks the kernel how much is free where the workspaces and
//     Docker's volumes are, and on the runner's own disk. Below Limits.FreeBytes
//     it ends every sandbox. No agent can deceive this, and it covers whatever the
//     next one misses.
//   - Every two minutes it measures each sandbox, and ends one that is over
//     Limits.DiskBytes. measure.sh does that in a container of its own, out of
//     the agent's reach. An agent can still make it fail, with more files than
//     can be counted in a minute. So the third failure in a row ends the sandbox
//     as well.
//
// What an agent can still do between two looks at the free space is write.
// noprealloc.py takes away the calls that reserve space without writing. So all
// sandboxes together get at most what their memory holds as unwritten pages,
// Limits.MemoryBytes each, and what the disk writes in the second between two
// looks and the few that ending them takes. Limits.FreeBytes has to be more.
//
// Between two measurements an agent can go over its own limit by what the disk
// writes in two minutes, or in the six that three failures may take, but
// never so far that less than Limits.FreeBytes is left. The same holds for what
// the measurement is known to miss: a deleted file whose only descriptor is on
// its way through a unix socket, directories that move about while du walks,
// and on a rootless daemon deleted files that are mapped and not open.
//
// A runner that is not running does not watch. It measures at once when it is
// back, and an agent has no model meanwhile, because the meter is gone too.
//
// All of this asks the daemon to end a sandbox. With an account of its own for
// the daemon (DockerConfig.Account), whoever got out of a container is the daemon
// and need not obey. Then only root can end it, so the host has to look at the free
// disk as well.

const (
	// lookEvery spaces out the looks at the host's free space.
	lookEvery = time.Second
	// measureEvery spaces out the measurements of one sandbox.
	measureEvery = 2 * time.Minute
	// measurePatience is how long one measurement may take.
	measurePatience = time.Minute
	// measureAgain is when a measurement that failed is repeated.
	measureAgain = 30 * time.Second
	// measureFailures in a row count as over the limit.
	measureFailures = 3
)

// watched is a sandbox whose disk is looked after.
type watched struct {
	container string
	workspace string
	next      time.Time // when to measure it
	measuring bool
	failed    int // measurements in a row
}

// watch looks after the disk of a running sandbox until unwatch.
func (d *Docker) watch(agentID int64, containerID, workspace string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.watching[agentID] != nil {
		return
	}
	d.watching[agentID] = &watched{container: containerID, workspace: workspace}
	if !d.looking {
		d.looking = true
		go d.look()
	}
}

func (d *Docker) unwatch(agentID int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.watching, agentID)
}

// look goes on for as long as there is a sandbox to look after.
func (d *Docker) look() {
	for {
		d.mu.Lock()
		root, all := d.info.DockerRootDir, maps.Clone(d.watching)
		d.mu.Unlock()

		var workspaces []string
		for _, w := range all {
			workspaces = append(workspaces, w.workspace)
		}
		free, err := d.freeSpace(root, workspaces...)
		full := err == nil && free < d.cfg.Limits.FreeBytes
		if err != nil {
			slog.Error("cannot see how much of the disk is free", "error", err)
			// Its owner has taken the directory away.
			full = d.cfg.Account != nil
		} else if full {
			slog.Error("the disk is nearly full, so every sandbox ends", "free_bytes", free, "limit_bytes", d.cfg.Limits.FreeBytes)
		}
		var ends sync.WaitGroup
		for id, w := range all {
			if full {
				ends.Go(func() { d.end(id) })
			} else if d.due(w) {
				go d.measure(id, w)
			}
		}
		ends.Wait()

		time.Sleep(lookEvery)
		d.mu.Lock()
		if len(d.watching) == 0 {
			d.looking = false
			d.mu.Unlock()
			return
		}
		d.mu.Unlock()
	}
}

func (d *Docker) due(w *watched) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if w.measuring || time.Now().Before(w.next) {
		return false
	}
	w.measuring = true
	return true
}

// measure finds out what one sandbox takes, and ends it when that is too much
// or cannot be found out.
func (d *Docker) measure(agentID int64, w *watched) {
	d.helpers <- struct{}{}
	defer func() { <-d.helpers }()
	ctx, cancel := context.WithTimeout(context.Background(), 2*measurePatience)
	defer cancel()
	used, err := d.used(ctx, agentID, w.container)
	if err != nil {
		// It may just have ended.
		if c, ferr := d.find(ctx, agentID); errors.Is(ferr, ErrUnknown) || ferr == nil && !c.State.Running {
			d.unwatch(agentID)
			return
		}
	}
	d.mu.Lock()
	over := w.measured(used, err, d.cfg.Limits.DiskBytes, time.Now())
	d.mu.Unlock()
	if err != nil {
		slog.Warn("cannot measure the disk of a sandbox", "agent", agentID, "ending_it", over, "error", err)
	} else if over {
		slog.Warn("ending a sandbox over its disk limit", "agent", agentID, "used_bytes", used, "limit_bytes", d.cfg.Limits.DiskBytes)
	}
	if over {
		d.end(agentID)
	}
}

// measured takes in the end of a measurement, and reports whether the sandbox
// has to end.
func (w *watched) measured(used int64, err error, limit int64, now time.Time) (over bool) {
	w.measuring = false
	if err != nil {
		w.failed++
		w.next = now.Add(measureAgain)
		return w.failed >= measureFailures
	}
	w.failed = 0
	w.next = now.Add(measureEvery)
	return used > limit
}

func (d *Docker) end(agentID int64) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := d.Kill(ctx, agentID); err != nil {
		slog.Error("cannot end a sandbox that takes too much disk", "agent", agentID, "error", err)
	}
}

// used is how many bytes of disk a sandbox takes, deleted files that it still
// holds included.
func (d *Docker) used(ctx context.Context, agentID int64, containerID string) (int64, error) {
	script, err := worker.Files.ReadFile("measure.sh")
	if err != nil {
		return 0, err
	}
	patience := strconv.Itoa(int(measurePatience.Seconds()))
	args := append(helperArgs(roleMeasure, agentID),
		"--cap-add", "DAC_READ_SEARCH", // every directory, whatever its mode
		// What another user's processes have open, and what they have mapped.
		// A rootless daemon's containers do not get the second.
		"--cap-add", "SYS_PTRACE", "--cap-add", "CHECKPOINT_RESTORE",
		"--pid", "container:"+containerID, "--volumes-from", containerID+":ro",
		"--memory", "1g", "--pids-limit", "64",
		// Nothing that the agent wrote may be found as a command.
		"--env", "PATH=/usr/bin:/bin", "--env", "HOME=/", "--workdir", "/",
		"--entrypoint", "timeout", d.cfg.Image, "--kill-after=5", patience,
		"bash", "-c", string(script), "measure", workspacePath, scratchPath)
	out, err := d.docker(ctx, args...)
	if err != nil {
		return 0, err
	}
	used, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("read the measurement: %w", err)
	}
	return used, nil
}

// roomFor refuses to start a sandbox that could fill the disk without going
// over its own limit.
func (d *Docker) roomFor(info daemon, workspace string) error {
	free, err := d.freeSpace(info.DockerRootDir, workspace)
	if err != nil {
		return fmt.Errorf("cannot see how much of the disk is free: %w", err)
	}
	if need := d.cfg.Limits.FreeBytes + d.cfg.Limits.DiskBytes; free < need {
		return fmt.Errorf("%w: %.1f GiB are, and a sandbox starts from %.1f", runner.ErrNoRoom, float64(free)/gib, float64(need)/gib)
	}
	return nil
}

// whileRoom is ctx until the disk has less than half of Limits.FreeBytes left.
// An export has to work when a sandbox ended because the disk is nearly full:
// after it the workspace can go. But it copies what the agent did not commit.
func (d *Docker) whileRoom(ctx context.Context, info daemon) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	go func() {
		for ctx.Err() == nil {
			if free, err := d.freeSpace(info.DockerRootDir); err != nil {
				cancel(err)
			} else if free < d.cfg.Limits.FreeBytes/2 {
				cancel(runner.ErrNoRoom)
			}
			select {
			case <-ctx.Done():
			case <-time.After(lookEvery):
			}
		}
	}()
	return ctx, func() { cancel(nil) }
}

// freeSpace is what an ordinary user may still write on the fullest of the
// disks that hold the daemon's data, the runner's own directory and these
// workspaces. A workspace that is gone does not count. A disk that has nearly no
// room for another file, whatever its size, has none.
//
// Where the data is, the daemon says. With one account it may be in a machine of
// its own, where nobody can look. With an account of its own it has to be a
// directory of this host, though not necessarily the right one: the runner's own
// disk is what nobody can lie about.
func (d *Docker) freeSpace(root string, workspaces ...string) (int64, error) {
	least := int64(-1)
	for i, dir := range append([]string{root, d.cfg.Dir}, workspaces...) {
		needed := i < 2 && d.cfg.Account != nil
		if needed && !filepath.IsAbs(dir) {
			return 0, fmt.Errorf("Docker does not say where its data is, but %q", dir)
		}
		if dir == "" {
			continue
		}
		var st syscall.Statfs_t
		err := d.statfs(dir, &st)
		if errors.Is(err, syscall.ENOENT) && !needed {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("%s: %w", dir, err)
		}
		free := int64(st.Bavail) * int64(st.Bsize) //nolint:unconvert // the types differ between systems
		if st.Files > 0 && st.Ffree < st.Files/20 {
			free = 0
		}
		if least < 0 || free < least {
			least = free
		}
	}
	if least < 0 {
		return 0, errors.New("none of its directories can be seen; the Docker daemon has to be on this host")
	}
	return least, nil
}
