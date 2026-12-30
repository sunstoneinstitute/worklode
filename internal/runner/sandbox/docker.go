package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sunstoneinstitute/worklode/docker/worker"
	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// Docker launches sandboxes as containers on one Linux host. The containers
// belong to the Docker daemon, so they go on when the runner stops, and their
// labels are the only record of them.
//
// It runs the docker command instead of speaking to the daemon's socket or
// importing its client. The command settles the API version, finds the daemon
// through contexts and DOCKER_HOST, and carries the attached streams. The
// client module would do the same with several dozen new dependencies.
type Docker struct {
	cfg DockerConfig

	mu       sync.Mutex
	measured map[int64]time.Time // when an agent's disk use was last measured
}

// DockerConfig is what a Docker launcher needs to know about its host.
type DockerConfig struct {
	// Image is a worker image, built from docker/worker/Dockerfile.
	Image string
	// Sockets names the host directory in which the meter listens for one
	// agent, on a socket called SocketName. The directory is mounted, not the
	// socket, so a meter that starts again reaches the agents that are still
	// running. An agent runs under another uid than a runner that is root, so
	// the socket must be open to everybody (mode 0666). The directory's parent
	// may be closed: only the daemon has to pass it.
	Sockets func(agentID int64) string
	Limits  Limits
	// Command is the docker command, "docker" when empty.
	Command string
}

const (
	// workerUID is the image's own user. It is used when the runner is root;
	// otherwise the sandbox has the runner's uid, which owns the workspace.
	workerUID = 1000
	// startPatience is how long a container may take to start and read its
	// input.
	startPatience = 2 * time.Minute
	// exportPatience is how long one export may take.
	exportPatience = 15 * time.Minute
	// measureEvery spaces out the disk measurements of one sandbox.
	measureEvery = 2 * time.Minute
)

// NewDocker returns a launcher for the daemon the docker command talks to.
func NewDocker(cfg DockerConfig) (*Docker, error) {
	if cfg.Image == "" || cfg.Sockets == nil {
		return nil, errors.New("a docker launcher needs an image and the meter's sockets")
	}
	if cfg.Command == "" {
		cfg.Command = "docker"
	}
	cfg.Limits = cfg.Limits.withDefaults()
	return &Docker{cfg: cfg, measured: map[int64]time.Time{}}, nil
}

var _ runner.Launcher = (*Docker)(nil)

// createArgs asks Docker for a container that is s, and hardened the way every
// sandbox is.
func createArgs(s Settings) ([]string, error) {
	args := []string{
		"--name", s.Name,
		"--interactive", // standard input stays open until its first reader is gone
		"--hostname", s.Hostname,
		"--user", fmt.Sprintf("%d:%d", s.UID, s.GID),
		"--network", "none",
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges",
		"--read-only",
		"--restart", "no",
		"--memory", strconv.FormatInt(s.Limits.MemoryBytes, 10),
		"--memory-swap", strconv.FormatInt(s.Limits.MemoryBytes, 10), // the same, so no swap
		"--cpus", strconv.FormatFloat(s.Limits.CPUs, 'f', -1, 64),
		"--pids-limit", strconv.FormatInt(s.Limits.PIDs, 10),
		"--ulimit", fmt.Sprintf("fsize=%d", s.Limits.FileBytes),
		"--ulimit", "core=0",
		"--shm-size", "256m",
	}
	if s.UID == 0 {
		return nil, errors.New("a sandbox never runs as root")
	}
	for _, k := range slices.Sorted(maps.Keys(s.Labels)) {
		args = append(args, "--label", k+"="+s.Labels[k])
	}
	for _, k := range slices.Sorted(maps.Keys(s.Env)) {
		args = append(args, "--env", k+"="+s.Env[k])
	}
	for _, m := range s.Mounts {
		if strings.ContainsAny(m.Source+m.Path, ",\"\n") {
			return nil, fmt.Errorf("docker cannot mount a path with a comma or a quote in it: %q", m.Source)
		}
		switch {
		case m.Source != "":
			mount := "type=bind,src=" + m.Source + ",dst=" + m.Path
			if m.ReadOnly {
				mount += ",readonly"
			}
			args = append(args, "--mount", mount)
		case m.Memory != 0:
			args = append(args, "--tmpfs", fmt.Sprintf("%s:rw,nosuid,nodev,mode=1777,size=%d", m.Path, m.Memory))
		default:
			// A volume without a name goes with its container. Docker gives it
			// the owner and the mode of the directory in the image.
			args = append(args, "--mount", "type=volume,dst="+m.Path)
		}
	}
	if s.Command != nil {
		args = append(args, "--entrypoint", s.Command[0], s.Image)
		return append(args, s.Command[1:]...), nil
	}
	return append(args, s.Image), nil
}

// Start implements runner.Launcher.
func (d *Docker) Start(ctx context.Context, spec runner.Spec) error {
	if err := check(spec); err != nil {
		return err
	}
	in, err := input(spec)
	if err != nil {
		return err
	}
	switch have, err := d.find(ctx, spec.Agent.ID); {
	case errors.Is(err, ErrUnknown):
	case err != nil:
		return err
	case have.State.Status != "created":
		return nil
	default:
		// A Start that died before anything ran left this. Its input is gone.
		if err := d.discard(ctx, have.ID); err != nil {
			return err
		}
	}

	base, err := baseCommit(spec)
	if err != nil {
		return err
	}
	uid, gid := os.Getuid(), os.Getgid()
	if uid == 0 {
		uid, gid = workerUID, workerUID
		if err := giveTo(spec.Workspace, uid, gid); err != nil {
			return fmt.Errorf("hand over the workspace: %w", err)
		}
	}
	args, err := createArgs(agentSettings(spec, d.cfg.Image, d.cfg.Sockets(spec.Agent.ID), base, uid, gid, d.cfg.Limits))
	if err != nil {
		return err
	}
	// The wrapper keeps the agent's log in the workspace. What it prints itself
	// is a line or two.
	args = append([]string{"create", "--log-opt", "max-size=1m"}, args...)
	id, err := d.docker(ctx, args...)
	if err != nil {
		return fmt.Errorf("create the sandbox: %w", err)
	}
	if err := d.feed(ctx, strings.TrimSpace(string(id)), in); err != nil {
		// Whatever got started has no complete input and does nothing.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		return errors.Join(fmt.Errorf("start the sandbox: %w", err), d.discard(cleanup, agentName(spec.Agent.ID)))
	}
	return nil
}

// feed starts a created container, hands it its input and lets go of it once
// it says that it has read everything.
func (d *Docker) feed(ctx context.Context, id string, in []byte) error {
	ctx, cancel := context.WithTimeout(ctx, startPatience)
	defer cancel()
	// Killing this command, which is how the context ends it, detaches it. The
	// container goes on.
	cmd := exec.CommandContext(ctx, d.cfg.Command, "start", "--attach", "--interactive", id) //nolint:gosec // the operator's docker command
	cmd.Stdin = bytes.NewReader(in)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	line, readErr := bufio.NewReader(stdout).ReadString('\n')
	cancel()
	_ = cmd.Wait()
	if line == "ready\n" {
		return nil
	}
	return fmt.Errorf("it did not read its input: %s", oneLine(errorOutput(line, stderr.Bytes(), readErr)))
}

func errorOutput(line string, stderr []byte, err error) []byte {
	out := append([]byte(line), stderr...)
	if len(bytes.TrimSpace(out)) == 0 && err != nil {
		return []byte(err.Error())
	}
	return out
}

// container is the part of `docker container inspect` that is used here.
type container struct {
	ID    string `json:"Id"`
	State struct {
		Status     string
		Running    bool
		OOMKilled  bool
		ExitCode   int
		StartedAt  time.Time
		FinishedAt time.Time
	}
	Config struct {
		Image  string
		User   string
		Labels map[string]string
	}
}

// inspect returns the containers among ids that exist.
func (d *Docker) inspect(ctx context.Context, ids ...string) ([]container, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	out, err := d.docker(ctx, append([]string{"container", "inspect"}, ids...)...)
	// One that is gone fails the command, but the others are still printed.
	if err != nil && !isMissing(err) {
		return nil, err
	}
	var found []container
	if err := json.Unmarshal(out, &found); err != nil {
		return nil, fmt.Errorf("read docker's answer: %w", err)
	}
	return found, nil
}

// find returns one agent's container, or ErrUnknown.
func (d *Docker) find(ctx context.Context, agentID int64) (container, error) {
	found, err := d.inspect(ctx, agentName(agentID))
	if err != nil {
		return container{}, err
	}
	if len(found) == 0 {
		return container{}, fmt.Errorf("agent %d: %w", agentID, ErrUnknown)
	}
	return found[0], nil
}

// List implements runner.Launcher. It also ends a sandbox that has filled more
// disk than its limit.
func (d *Docker) List(ctx context.Context, runID int64) ([]runner.Status, error) {
	out, err := d.docker(ctx, "container", "ls", "--all", "--quiet", "--no-trunc",
		"--filter", "label="+LabelRole+"="+RoleAgent,
		"--filter", "label="+LabelRun+"="+strconv.FormatInt(runID, 10))
	if err != nil {
		return nil, err
	}
	found, err := d.inspect(ctx, strings.Fields(string(out))...)
	if err != nil {
		return nil, err
	}
	var list []runner.Status
	for _, c := range found {
		id, err := strconv.ParseInt(c.Config.Labels[LabelAgent], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("container %s has no agent id", c.ID)
		}
		if c.State.Running && d.overDisk(ctx, id, c.ID) {
			if err := d.Kill(ctx, id); err != nil {
				return nil, err
			}
			if c, err = d.find(ctx, id); err != nil {
				return nil, err
			}
		}
		workspace := c.Config.Labels[labelWorkspace]
		s := runner.Status{
			AgentID:   id,
			Alive:     c.State.Running,
			StartedAt: c.State.StartedAt,
			ActiveAt:  lastActive(workspace),
		}
		if !s.Alive {
			s.EndedAt = c.State.FinishedAt
			s.ExitCode = c.State.ExitCode
			s.Result = readResult(workspace)
		}
		list = append(list, s)
	}
	slices.SortFunc(list, func(a, b runner.Status) int { return int(a.AgentID - b.AgentID) })
	return list, nil
}

// overDisk measures what a sandbox has written, from inside it. A sandbox that
// cannot be measured, because it is out of processes for example, is left for
// the next time.
func (d *Docker) overDisk(ctx context.Context, agentID int64, id string) bool {
	d.mu.Lock()
	due := time.Since(d.measured[agentID]) > measureEvery
	if due {
		d.measured[agentID] = time.Now()
	}
	d.mu.Unlock()
	if !due {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// Files vanish while du runs, which it reports as a failure. The total on
	// its last line is good all the same.
	out, _ := d.docker(ctx, "exec", id, "du", "--summarize", "--total", "--block-size=1", workspacePath, scratchPath)
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	total, rest, _ := strings.Cut(lines[len(lines)-1], "\t")
	used, err := strconv.ParseInt(total, 10, 64)
	if err != nil || rest != "total" || used <= d.cfg.Limits.DiskBytes {
		return false
	}
	slog.Warn("ending a sandbox that is over its disk limit",
		"agent", agentID, "used_bytes", used, "limit_bytes", d.cfg.Limits.DiskBytes)
	return true
}

// Kill implements runner.Launcher. The daemon reports a container as stopped
// only when the kernel has ended everything in its process namespace.
func (d *Docker) Kill(ctx context.Context, agentID int64) error {
	for {
		c, err := d.find(ctx, agentID)
		if errors.Is(err, ErrUnknown) {
			return nil
		}
		if err != nil {
			return err
		}
		if !c.State.Running && c.State.Status != "removing" {
			return nil
		}
		if _, err := d.docker(ctx, "kill", c.ID); err != nil && !isMissing(err) && !strings.Contains(err.Error(), "is not running") {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Export implements runner.Launcher.
func (d *Docker) Export(ctx context.Context, agentID int64, w io.Writer) error {
	c, err := d.find(ctx, agentID)
	if err != nil {
		return err
	}
	script, err := worker.Files.ReadFile("export.sh")
	if err != nil {
		return err
	}
	var uid, gid int
	if _, err := fmt.Sscanf(c.Config.User, "%d:%d", &uid, &gid); err != nil {
		return fmt.Errorf("agent %d runs as %q: %w", agentID, c.Config.User, err)
	}
	name := "worklode-export-" + strconv.FormatInt(agentID, 10) + "-" + strings.ToLower(rand.Text()[:8])
	labels := c.Config.Labels
	args, err := createArgs(exportSettings(agentID, name, c.Config.Image,
		labels[labelWorkspace], labels[labelBranch], labels[labelBase], uid, gid))
	if err != nil {
		return err
	}
	// The bundle must not end up in the daemon's logs.
	args = append([]string{"run", "--rm", "--log-driver", "none"}, args...)

	ctx, cancel := context.WithTimeout(ctx, exportPatience)
	defer cancel()
	cmd := exec.CommandContext(ctx, d.cfg.Command, args...) //nolint:gosec // the operator's docker command
	cmd.Stdin = bytes.NewReader(script)
	cmd.Stdout = w
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		// The command may have died without its container.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		return errors.Join(fmt.Errorf("export agent %d: %w: %s", agentID, err, oneLine(stderr.Bytes())),
			d.discard(cleanup, name))
	}
	return nil
}

// Remove implements runner.Launcher. The workspace goes first: while the
// container is there, the launcher still knows where it was.
func (d *Docker) Remove(ctx context.Context, agentID int64) error {
	c, err := d.find(ctx, agentID)
	if errors.Is(err, ErrUnknown) {
		return nil
	}
	if err != nil {
		return err
	}
	if c.State.Running {
		return fmt.Errorf("agent %d is still running", agentID)
	}
	exports, err := d.docker(ctx, "container", "ls", "--all", "--quiet", "--no-trunc",
		"--filter", "label="+LabelRole+"="+RoleExport,
		"--filter", "label="+LabelAgent+"="+strconv.FormatInt(agentID, 10))
	if err != nil {
		return err
	}
	if err := d.discard(ctx, strings.Fields(string(exports))...); err != nil {
		return err
	}
	if err := removeWorkspace(c.Config.Labels[labelWorkspace]); err != nil {
		return fmt.Errorf("remove the workspace of agent %d: %w", agentID, err)
	}
	d.mu.Lock()
	delete(d.measured, agentID)
	d.mu.Unlock()
	return d.discard(ctx, c.ID)
}

// discard removes containers with their unnamed volumes, whatever state they
// are in. One that is not there is no error.
func (d *Docker) discard(ctx context.Context, ids ...string) error {
	if len(ids) == 0 {
		return nil
	}
	_, err := d.docker(ctx, append([]string{"container", "rm", "--force", "--volumes"}, ids...)...)
	if err != nil && !isMissing(err) && !strings.Contains(err.Error(), "already in progress") {
		return err
	}
	return nil
}

// docker runs one docker command and returns what it printed, also when it
// failed.
func (d *Docker) docker(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, d.cfg.Command, args...) //nolint:gosec // the operator's docker command
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		verb := args[0]
		if verb == "container" {
			verb = args[1]
		}
		return out, fmt.Errorf("docker %s: %w: %s", verb, err, oneLine(stderr.Bytes()))
	}
	return out, nil
}

// isMissing reports whether docker says that a container does not exist.
func isMissing(err error) bool {
	return strings.Contains(strings.ToLower(err.Error()), "no such container")
}
