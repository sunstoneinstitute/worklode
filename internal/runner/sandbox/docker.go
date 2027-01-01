package sandbox

import (
	"bufio"
	"bytes"
	"cmp"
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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sunstoneinstitute/worklode/docker/worker"
	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// Docker launches sandboxes as containers on one Linux host. The containers
// belong to the Docker daemon, so they go on when the runner stops, and their
// labels are the only record of them. With DockerConfig.Account there is one more.
//
// It runs the docker command instead of speaking to the daemon's socket or
// importing its client. The command settles the API version, finds the daemon
// through contexts and DOCKER_HOST, and carries the attached streams. The
// client module would do the same with several dozen new dependencies.
type Docker struct {
	cfg DockerConfig

	mu       sync.Mutex
	info     *daemon            // nil until it is known
	seen     map[int64]seen     // the workspaces, with an account of their own
	watching map[int64]*watched // the running agents, for their disk
	looking  bool               // whether look runs

	starts  sync.RWMutex  // held for reading by every Start, see sweep
	helpers chan struct{} // holds one for each container that looks into a sandbox
	statfs  func(string, *syscall.Statfs_t) error
}

// DockerConfig is what a Docker launcher needs to know about its host.
type DockerConfig struct {
	// Image is a worker image, under the name scripts/worker-image.sh gave it.
	// It has to be on the daemon already, and its name has to stand for its
	// contents: `latest` or no tag at all is refused.
	Image string
	// Sockets names the host directory in which the meter listens for one
	// agent, on a socket called SocketName. The directory is mounted, not the
	// socket, so a meter that starts again reaches the agents that are still
	// running. An agent runs under another uid than a runner that is root, so
	// the socket must be open to everybody (mode 0666). The directory's parent
	// may be closed: only the daemon's account has to pass it.
	Sockets func(agentID int64) string
	// Dir is the runner's own directory for this run. Its disk is watched as
	// Docker's is. With Account the launcher also keeps there which sandboxes it
	// has started: their labels are then the word of whoever is the daemon.
	Dir string
	// Logs is the directory that keeps the end of every agent's log, as
	// <agent>.log, when its sandbox is removed. Empty keeps none.
	Logs   string
	Limits Limits
	// Account is who the daemon runs as when that is not the runner's own
	// account: a rootless daemon of another one, which can read nothing of the
	// runner's. The workspace is then a volume in that daemon, see volume.go. It
	// has to get into the directory that Sockets names, and into DockerRootDir
	// the runner has to: it looks there how much of the disk is free. Nil is a
	// daemon of the runner's own, or the system's.
	Account *Account
	// Command is the docker command, "docker" when empty.
	Command string
}

const (
	// workerUID is the image's own user, a number no person on the host has.
	workerUID = 10001
	// startPatience is how long a container may take to start and read its
	// input.
	startPatience = 2 * time.Minute
	// exportPatience is how long one export may take.
	exportPatience = 15 * time.Minute
	// dockerPatience is how long any other command may take, such as one that
	// deletes a large workspace.
	dockerPatience = 10 * time.Minute
	// maxAnswer is how much one command may print, and maxSaid how much of what
	// it complains about is kept.
	maxAnswer = 16 << 20
	maxSaid   = 64 << 10
	// maxHelpers is how many containers look into sandboxes at the same time.
	maxHelpers = 4
)

// NewDocker returns a launcher for the daemon the docker command talks to.
func NewDocker(cfg DockerConfig) (*Docker, error) {
	if cfg.Image == "" || cfg.Sockets == nil {
		return nil, errors.New("a docker launcher needs an image and the meter's sockets")
	}
	if !pinned(cfg.Image) {
		return nil, fmt.Errorf("the image %q is not named by its contents; scripts/worker-image.sh prints a name that is", cfg.Image)
	}
	if cfg.Account != nil && cfg.Dir == "" {
		return nil, errors.New("a docker launcher for another account's daemon needs a directory of its own")
	}
	if cfg.Command == "" {
		cfg.Command = "docker"
	}
	cfg.Limits = cfg.Limits.withDefaults()
	return &Docker{cfg: cfg, watching: map[int64]*watched{}, seen: map[int64]seen{},
		helpers: make(chan struct{}, maxHelpers), statfs: syscall.Statfs}, nil
}

var _ runner.Launcher = (*Docker)(nil)

// pinned reports whether an image has a digest, or a tag that is not latest.
func pinned(image string) bool {
	if strings.Contains(image, "sha256:") {
		return true
	}
	_, tag, _ := strings.Cut(image[strings.LastIndex(image, "/")+1:], ":")
	return tag != "" && tag != "latest"
}

// daemon is what `docker info` says that matters here.
type daemon struct {
	MemoryLimit     bool
	PidsLimit       bool
	CPUQuota        bool `json:"CpuCfsQuota"`
	NCPU            int
	DockerRootDir   string // where the volumes are
	SecurityOptions []string
}

func (i daemon) has(option string) bool {
	return slices.ContainsFunc(i.SecurityOptions, func(s string) bool {
		return s == "name="+option || strings.HasPrefix(s, "name="+option+",")
	})
}

// daemon asks once what kind of daemon this is, and refuses one that cannot
// hold an agent.
func (d *Docker) daemon(ctx context.Context) (daemon, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.info != nil {
		return *d.info, nil
	}
	out, err := d.docker(ctx, "info", "--format", "{{json .}}")
	if err != nil {
		return daemon{}, err
	}
	var i daemon
	if err := json.Unmarshal(out, &i); err != nil {
		return daemon{}, fmt.Errorf("read docker's answer: %w", err)
	}
	if err := i.check(); err != nil {
		return daemon{}, err
	}
	if i.has("rootless") || d.cfg.Account != nil {
		uid, known, err := d.daemonUID(ctx)
		if err != nil && d.cfg.Account != nil {
			return daemon{}, err
		}
		if err := d.checkAccount(uid, known); err != nil {
			return daemon{}, err
		}
	}
	if !i.CPUQuota {
		slog.Warn("this Docker daemon cannot limit CPU, so an agent may use every core")
	}
	d.info = &i
	return i, nil
}

func (i daemon) check() error {
	if !i.MemoryLimit || !i.PidsLimit {
		return errors.New("this Docker daemon cannot limit memory and processes, so an agent could take the host down; " +
			"rootless Docker needs cgroup v2 and systemd for that")
	}
	if i.has("userns") {
		return errors.New("a Docker daemon with userns-remap is not supported; use a rootless one, or one without the option")
	}
	return nil
}

// fit makes limits this daemon accepts.
func (i daemon) fit(l Limits) Limits {
	if i.NCPU > 0 {
		l.CPUs = min(l.CPUs, float64(i.NCPU))
	}
	if !i.CPUQuota {
		l.CPUs = 0
	}
	return l
}

// proxyEnv is what the docker command would copy from the proxy settings in
// its user's configuration, passwords included, unless they are set already.
var proxyEnv = []string{"HTTP_PROXY", "HTTPS_PROXY", "FTP_PROXY", "ALL_PROXY", "NO_PROXY"}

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
		"--pids-limit", strconv.FormatInt(s.Limits.PIDs, 10),
		"--ulimit", fmt.Sprintf("fsize=%d", s.Limits.FileBytes),
		"--ulimit", "core=0",
		"--shm-size", "256m",
		"--pull", "never",
	}
	if s.UID == 0 {
		return nil, errors.New("a sandbox never runs as root")
	}
	if s.Limits.CPUs > 0 {
		args = append(args, "--cpus", strconv.FormatFloat(s.Limits.CPUs, 'f', -1, 64))
	}
	for _, name := range proxyEnv {
		args = append(args, "--env", name+"=", "--env", strings.ToLower(name)+"=")
	}
	for _, k := range slices.Sorted(maps.Keys(s.Labels)) {
		args = append(args, "--label", k+"="+s.Labels[k])
	}
	for _, k := range slices.Sorted(maps.Keys(s.Env)) {
		args = append(args, "--env", k+"="+s.Env[k])
	}
	for _, m := range s.Mounts {
		if strings.ContainsAny(m.Source, ",\"\n") {
			return nil, fmt.Errorf("docker cannot mount a path with a comma or a quote in it: %q", m.Source)
		}
		switch {
		case m.Source != "":
			mount := "type=bind,src=" + m.Source + ",dst=" + m.Path
			if m.ReadOnly {
				mount += ",readonly"
			}
			args = append(args, "--mount", mount)
		case m.Volume != "":
			mount := "type=volume,src=" + m.Volume + ",dst=" + m.Path
			if m.ReadOnly {
				mount += ",readonly"
			}
			args = append(args, "--mount", mount)
		case m.Memory != 0:
			args = append(args, "--tmpfs", fmt.Sprintf("%s:rw,nosuid,nodev,mode=1777,size=%d", m.Path, m.Memory))
		default:
			// A volume without a name goes with its container. Docker gives it
			// the owner and the mode of the directory in the image.
			args = append(args, "--mount", "type=volume,dst="+m.Path+",volume-label="+LabelAgent+"="+s.Labels[LabelAgent])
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
	if err := throughProxy(spec.Env["LODE_SERVER"]); err != nil {
		return err
	}
	d.starts.RLock()
	defer d.starts.RUnlock()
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

	info, err := d.daemon(ctx)
	if err != nil {
		return err
	}
	if err := d.roomFor(info, spec.Workspace); err != nil {
		return err
	}
	base, err := baseCommit(spec)
	if err != nil {
		return err
	}
	uid, gid := d.sandboxUser(info)
	settings := agentSettings(spec, d.cfg.Image, d.cfg.Sockets(spec.Agent.ID), base, uid, gid, info.fit(d.cfg.Limits))
	workspace := spec.Workspace
	if d.cfg.Account != nil {
		settings.inVolume()
		workspace = ""
	}
	args, err := createArgs(settings)
	if err != nil {
		return err
	}
	if workspace != "" {
		if err := d.handOver(ctx, workspace, uid, gid); err != nil {
			return fmt.Errorf("hand over the workspace: %w", err)
		}
	}
	// The wrapper keeps the agent's log in the workspace. What it prints itself
	// is a line or two.
	args = append([]string{"create", "--log-opt", "max-size=1m"}, args...)
	if err := d.note(spec.Agent.ID); err != nil {
		return err
	}
	out, err := d.docker(ctx, args...)
	id := strings.TrimSpace(string(out))
	if !dockerID.MatchString(id) {
		id, err = "", cmp.Or(err, errors.New("docker create: it printed no id"))
	}
	if err == nil && workspace == "" {
		err = d.fill(ctx, id, spec.Workspace, uid, gid)
	}
	if err == nil {
		err = d.feed(ctx, id, in)
	}
	if err == nil {
		d.watch(spec.Agent.ID, id, workspace)
		return nil
	}
	// Whatever got started has no complete input and does nothing.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	err = fmt.Errorf("start the sandbox: %w", err)
	if id != "" {
		err = errors.Join(err, d.discard(cleanup, id))
	}
	if workspace == "" {
		return err
	}
	return errors.Join(err, d.takeBack(cleanup, workspace))
}

// sandboxUser is who an agent runs as, in the numbers of the container. Never
// root, and always somebody who may write to the workspace.
func (d *Docker) sandboxUser(info daemon) (uid, gid int) {
	switch {
	case d.cfg.Account != nil:
		// Group 0 in there would be the agents' account's out here, and that
		// opens its Docker socket.
		return workerUID, workerUID
	case info.has("rootless"):
		// Group 0 in there is the runner's own group out here. It lets the
		// runner read what the agent writes.
		return workerUID, 0
	case os.Getuid() == 0:
		return workerUID, workerUID
	default:
		// Only root can give files away, so the agent shares the runner's
		// number.
		return os.Getuid(), os.Getgid()
	}
}

// Tools is the command that hands one call to the tools in an agent's sandbox,
// as its user: a request on standard input, an answer on standard output
// (docker/worker/tools.py). env is what the command needs of this environment.
func (d *Docker) Tools(agentID int64) (argv, env []string) {
	for _, name := range []string{"DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG", "DOCKER_CERT_PATH", "DOCKER_TLS_VERIFY", "XDG_RUNTIME_DIR", "HOME"} {
		if v, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+v)
		}
	}
	return []string{d.cfg.Command, "exec", "--interactive", agentName(agentID), "python3", "-I", scripts + toolsScript}, env
}

// handOver makes the sandbox's user the owner of a workspace.
func (d *Docker) handOver(ctx context.Context, workspace string, uid, gid int) error {
	info, err := d.daemon(ctx)
	if err != nil {
		return err
	}
	if !info.has("rootless") {
		if os.Getuid() != 0 {
			return nil // it is already
		}
		return giveTo(workspace, uid, gid)
	}
	// The top may be closed to the group. After this only its new owner could
	// open it.
	if st, err := os.Stat(workspace); err != nil {
		return err
	} else if st.Mode().Perm()&0o050 != 0o050 {
		if err := os.Chmod(workspace, st.Mode().Perm()|0o050); err != nil {
			return err
		}
	}
	return d.chown(ctx, workspace, fmt.Sprintf("%d:%d", uid, gid))
}

// takeBack makes a workspace the runner's again, so that it can be deleted.
// Only a rootless daemon's agents leave files that the runner has no power
// over.
func (d *Docker) takeBack(ctx context.Context, workspace string) error {
	info, err := d.daemon(ctx)
	if err != nil || !info.has("rootless") {
		return err
	}
	if _, err := os.Lstat(workspace); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return d.chown(ctx, workspace, "0:0") // which is the runner
}

// chown changes the owner of everything in a workspace, from inside the user
// namespace of a rootless daemon, the only place where that is allowed. chown
// follows no links, and nothing of the workspace runs.
func (d *Docker) chown(ctx context.Context, workspace, owner string) error {
	_, err := d.docker(ctx, append(helperArgs(roleOwner, 0),
		"--cap-add", "CHOWN", "--cap-add", "DAC_READ_SEARCH",
		"--mount", "type=bind,src="+workspace+",dst="+workspacePath,
		"--entrypoint", "chown", d.cfg.Image, "--recursive", "--no-dereference", owner, workspacePath)...)
	return err
}

// helperArgs begin a container that does something for the launcher as root,
// with no power until the caller adds some. agentID is 0 when it is for no
// sandbox in particular.
func helperArgs(role string, agentID int64) []string {
	return []string{"run", "--rm", "--log-driver", "none", "--pull", "never",
		"--label", LabelRole + "=" + role, "--label", LabelAgent + "=" + strconv.FormatInt(agentID, 10),
		"--network", "none", "--read-only", "--security-opt", "no-new-privileges", "--cap-drop", "ALL", "--user", "0:0"}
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
	stderr := capped{max: maxSaid, drop: true}
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	line, readErr := bufio.NewReader(io.LimitReader(stdout, maxSaid)).ReadString('\n')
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
	Name  string // with a slash before it
	State struct {
		Status     string
		Running    bool
		OOMKilled  bool
		ExitCode   int
		StartedAt  time.Time
		FinishedAt time.Time
	}
	Config struct {
		User   string
		Labels map[string]string
	}
	Mounts []struct{ Type, Name, Destination string }
}

// dockerID is what Docker calls a container, and a volume that nobody has named.
// Whatever a daemon says ends up in the next command, so it is checked.
var dockerID = regexp.MustCompile(`^[0-9a-f]{64}$`)

// inspect returns the containers among ids that exist, which may be names too,
// and nothing that was not asked for.
func (d *Docker) inspect(ctx context.Context, ids ...string) ([]container, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	out, err := d.docker(ctx, append([]string{"container", "inspect"}, ids...)...)
	// One that is gone fails the command, but the others are still printed.
	if err != nil && !isMissing(err) {
		return nil, err
	}
	var all, found []container
	if err := json.Unmarshal(out, &all); err != nil {
		return nil, fmt.Errorf("read docker's answer: %w", err)
	}
	left := map[string]bool{}
	for _, id := range ids {
		left[id] = true
	}
	for _, c := range all {
		if !dockerID.MatchString(c.ID) {
			return nil, fmt.Errorf("docker names a container %q, which is no id", c.ID)
		}
		for _, id := range []string{c.ID, strings.TrimPrefix(c.Name, "/")} {
			if left[id] {
				delete(left, id)
				found = append(found, c)
				break
			}
		}
	}
	return found, nil
}

// find returns one agent's container, or ErrUnknown.
func (d *Docker) find(ctx context.Context, agentID int64) (container, error) {
	found, err := d.inspect(ctx, agentName(agentID))
	if err != nil {
		return container{}, err
	}
	// A container of somebody else may have the name. It is not touched.
	if len(found) == 0 || found[0].Config.Labels[LabelRole] != RoleAgent ||
		found[0].Config.Labels[LabelAgent] != strconv.FormatInt(agentID, 10) {
		return container{}, fmt.Errorf("agent %d: %w", agentID, ErrUnknown)
	}
	return found[0], nil
}

// labelled returns the ids of this launcher's containers in one role, whatever
// state they are in.
func (d *Docker) labelled(ctx context.Context, role, label string, id int64) ([]string, error) {
	out, err := d.docker(ctx, "container", "ls", "--all", "--quiet", "--no-trunc",
		"--filter", "label="+LabelRole+"="+role, "--filter", "label="+label+"="+strconv.FormatInt(id, 10))
	ids := strings.Fields(string(out))
	for _, id := range ids {
		if err == nil && !dockerID.MatchString(id) {
			return nil, fmt.Errorf("docker names a container %q, which is no id", id)
		}
	}
	return ids, err
}

// List implements runner.Launcher. It also begins to look after the disk of a
// sandbox that an earlier runner started.
func (d *Docker) List(ctx context.Context, runID int64) ([]runner.Status, error) {
	found, err := d.ofRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	if len(found) > 0 {
		if _, err := d.daemon(ctx); err != nil {
			return nil, err
		}
	}
	agents := map[int64]container{}
	var stale []int64
	for _, c := range found {
		id, err := strconv.ParseInt(c.Config.Labels[LabelAgent], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("container %s has no agent id", c.ID)
		}
		// One that never ran is at its Start, or what is left of one that did not
		// get to its end.
		if c.State.Status == "created" {
			stale = append(stale, id)
		} else {
			agents[id] = c
		}
	}
	if err := d.sweep(ctx, stale); err != nil {
		slog.Warn("cannot remove sandboxes that never ran", "error", err)
	}
	var inside map[int64]seen
	if d.cfg.Account != nil {
		inside = d.lookAll(ctx, agents)
	}
	var list []runner.Status
	for id, c := range agents {
		workspace := ""
		if d.cfg.Account == nil {
			workspace = c.Config.Labels[labelWorkspace]
		}
		if c.State.Running {
			d.watch(id, c.ID, workspace)
		} else {
			d.unwatch(id)
		}
		s := runner.Status{
			AgentID:   id,
			Alive:     c.State.Running,
			StartedAt: c.State.StartedAt,
		}
		if !s.Alive {
			s.EndedAt = c.State.FinishedAt
			s.ExitCode = c.State.ExitCode
		}
		if workspace != "" {
			s.ActiveAt = lastActive(workspace)
			if !s.Alive {
				s.Result = readResult(workspace)
			}
		} else {
			s.ActiveAt = inside[id].active()
			if !s.Alive {
				s.Result = parseResult([]byte(inside[id].Result))
			}
		}
		list = append(list, s)
	}
	slices.SortFunc(list, func(a, b runner.Status) int { return int(a.AgentID - b.AgentID) })
	return list, nil
}

// ofRun returns the agents' containers of a run, whatever state they are in.
func (d *Docker) ofRun(ctx context.Context, runID int64) ([]container, error) {
	if d.cfg.Account == nil {
		ids, err := d.labelled(ctx, RoleAgent, LabelRun, runID)
		if err != nil {
			return nil, err
		}
		return d.inspect(ctx, ids...)
	}
	// Whatever else the daemon has or says it has is not this launcher's.
	ids, err := d.started()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, id := range ids {
		names = append(names, agentName(id))
	}
	found, err := d.inspect(ctx, names...)
	return slices.DeleteFunc(found, func(c container) bool {
		l := c.Config.Labels
		return l[LabelRole] != RoleAgent || l[LabelRun] != strconv.FormatInt(runID, 10) || c.Name != "/worklode-agent-"+l[LabelAgent]
	}), err
}

// sweep removes the containers of agents that never ran, which a Start leaves
// when it is cut off. One that a Start is just making looks the same, so nothing
// happens while there is any. The next List tries again.
func (d *Docker) sweep(ctx context.Context, agentIDs []int64) error {
	if len(agentIDs) == 0 || !d.starts.TryLock() {
		return nil
	}
	defer d.starts.Unlock()
	var errs []error
	for _, id := range agentIDs {
		c, err := d.find(ctx, id)
		if errors.Is(err, ErrUnknown) || err == nil && c.State.Status != "created" {
			continue
		}
		if workspace := c.Config.Labels[labelWorkspace]; err == nil && d.cfg.Account == nil && workspace != "" {
			err = d.takeBack(ctx, workspace) // the runner deletes it
		}
		if err == nil {
			err = d.discard(ctx, c.ID)
		}
		if err == nil {
			d.forget(id)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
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
			d.unwatch(agentID)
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
	info, err := d.daemon(ctx)
	if err != nil {
		return err
	}
	name := "worklode-export-" + strconv.FormatInt(agentID, 10) + "-" + strings.ToLower(rand.Text()[:8])
	labels := c.Config.Labels
	settings := exportSettings(agentID, name, d.cfg.Image,
		labels[labelWorkspace], labels[labelBranch], labels[labelBase], uid, gid)
	if d.cfg.Account != nil {
		volume := c.workspaceVolume()
		if volume == "" {
			return fmt.Errorf("agent %d has no workspace", agentID)
		}
		settings.Mounts[0] = Mount{Path: workspacePath, Volume: volume, ReadOnly: true}
	}
	settings.Limits = info.fit(settings.Limits)
	args, err := createArgs(settings)
	if err != nil {
		return err
	}
	// The bundle must not end up in the daemon's logs.
	args = append([]string{"run", "--rm", "--log-driver", "none"}, args...)

	ctx, cancel := context.WithTimeout(ctx, exportPatience)
	defer cancel()
	ctx, stop := d.whileRoom(ctx, info)
	defer stop()
	cmd := exec.CommandContext(ctx, d.cfg.Command, args...) //nolint:gosec // the operator's docker command
	cmd.Stdin = bytes.NewReader(script)
	bundle := &atMost{w: w, left: runner.MaxBundle}
	cmd.Stdout = bundle
	stderr := capped{max: maxSaid, drop: true}
	cmd.Stderr = &stderr
	err = cmd.Run()
	if bundle.left < 0 {
		err = fmt.Errorf("its bundle is larger than the %d MiB that are taken over", runner.MaxBundle>>20)
	}
	if err != nil {
		// The command may have died without its container.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		return errors.Join(fmt.Errorf("export agent %d: %w: %s", agentID, err, oneLine(stderr.Bytes())),
			context.Cause(ctx), d.endHelpers(cleanup, RoleExport, agentID))
	}
	return nil
}

// Remove implements runner.Launcher. The workspace goes first: while the
// container is there, the launcher still knows where it was.
func (d *Docker) Remove(ctx context.Context, agentID int64) error {
	c, err := d.find(ctx, agentID)
	if errors.Is(err, ErrUnknown) {
		d.forget(agentID)
		return nil
	}
	if err != nil {
		return err
	}
	if c.State.Running {
		return fmt.Errorf("agent %d is still running", agentID)
	}
	d.unwatch(agentID)
	if err := errors.Join(d.endHelpers(ctx, RoleExport, agentID), d.endHelpers(ctx, roleMeasure, agentID), d.endHelpers(ctx, roleLook, agentID)); err != nil {
		return err
	}
	if d.cfg.Account != nil {
		if d.cfg.Logs != "" {
			if s, err := d.lookInto(ctx, agentID, c.workspaceVolume(), maxLog); err == nil {
				writeLog(d.cfg.Logs, agentID, []byte(s.Log))
			}
		}
		if err := d.discard(ctx, c.ID); err != nil { // the workspace goes with it
			return err
		}
		d.forget(agentID)
		d.mu.Lock()
		defer d.mu.Unlock()
		delete(d.seen, agentID)
		return nil
	}
	workspace := c.Config.Labels[labelWorkspace]
	if err := d.takeBack(ctx, workspace); err != nil {
		return fmt.Errorf("take back the workspace of agent %d: %w", agentID, err)
	}
	keepLog(workspace, d.cfg.Logs, agentID)
	if err := removeWorkspace(workspace); err != nil {
		return fmt.Errorf("remove the workspace of agent %d: %w", agentID, err)
	}
	return d.discard(ctx, c.ID)
}

// endHelpers removes containers for an agent that nobody waits for any more.
func (d *Docker) endHelpers(ctx context.Context, role string, agentID int64) error {
	ids, err := d.labelled(ctx, role, LabelAgent, agentID)
	if err != nil {
		return err
	}
	return d.discard(ctx, ids...)
}

// discard removes containers with their unnamed volumes, whatever state they
// are in. One that is not there is no error. The ids must come from this
// launcher's own create or from a look at the labels.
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
	ctx, cancel := context.WithTimeout(ctx, dockerPatience)
	defer cancel()
	cmd := exec.CommandContext(ctx, d.cfg.Command, args...) //nolint:gosec // the operator's docker command
	stdout, stderr := capped{max: maxAnswer}, capped{max: maxSaid, drop: true}
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	out := stdout.Bytes()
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
