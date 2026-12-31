// Package sandbox launches the agents of an unattended run (WL-SPEC-86), each
// alone in a place that holds only its own task's token.
//
// Two launchers implement runner.Launcher. Docker is the real one, for a
// single Linux host. Process runs the same scripts as plain processes, with no
// isolation at all, and is for tests and simulated nights.
//
// # What a sandbox can reach
//
// It has no network. The runner's meter listens on a unix socket; the
// directory that holds it is the only host path in the sandbox besides the
// workspace. The model, the Worklode server and the project's packages are
// reached through that socket or not at all, so what is allowed is decided in
// one place, outside (WL-REQ-29). The task token and the meter key are the only
// credentials it holds (WL-REQ-1559). They arrive on standard input, so they
// show neither in `docker inspect` nor on a command line.
//
// # Who trusts what
//
// The workspace is the runner's until Start and hostile from then on. The host
// only ever lists it, reads its Result as a plain file and deletes it, and all
// three stay inside it whatever symlinks it holds. Git runs on it inside a
// sandbox, in Export too. With an account of its own for the agents' daemon the
// host does not touch it at all.
//
// # The Docker daemon
//
// Docker takes the daemon from DOCKER_HOST, or from the current context, like
// every docker command. It touches only what carries its own labels, so it can
// share a daemon with others.
//
// Whoever may use a system daemon is root on its host. A rootless daemon takes
// that away, and whoever gets out of a container is then the user that the
// daemon runs as. That can be the runner's own, who can read the runner's
// credentials, or one that has nothing (DockerConfig.Account). With the second
// the two share no files: a workspace is a volume of the daemon, see volume.go.
// The daemon itself is then not trusted either, because that user is the daemon.
//
// Rootless Docker enforces a limit only when the user's systemd has the cgroup
// controller for it, which takes cgroup v2:
//
//   - memory and processes: delegated by default. Without them, or without
//     systemd, Docker would drop the limits in silence. Start refuses then,
//     because one agent could take the host down.
//   - CPU: not delegated by default. Without it an agent may use every core,
//     which is logged. `Delegate=cpu` for user@.service brings the limit back.
//   - disk: no Docker daemon limits it here. The launcher watches it instead,
//     see disk.go.
//
// AppArmor does not work in a rootless daemon either. Seccomp does. A system
// daemon with userns-remap is refused: nobody could give it a workspace.
//
// # A Kubernetes Job
//
// WL-REQ-1562 names a Job as the executor of dispatch. Everything specific to
// Docker is in docker.go; Settings says what a sandbox is without saying how
// to ask for it. A launcher for Jobs would do this:
//
//   - Start creates a Secret with the input (see input), a PersistentVolumeClaim
//     holding the workspace, and a Job named Settings.Name with
//     backoffLimit 0 and restartPolicy Never, because the runner decides on
//     restarts. A container gets Settings.Env, plus WORKLODE_INPUT pointing at the
//     mounted Secret. Isolation becomes securityContext (runAsNonRoot,
//     readOnlyRootFilesystem, no privilege escalation, all capabilities
//     dropped, the default seccomp profile),
//     automountServiceAccountToken false and enableServiceLinks false. Volume
//     mounts become an emptyDir with a sizeLimit, or one in memory. Pods have
//     no "no network" switch: a NetworkPolicy that denies everything takes its
//     place, and the meter's socket is served by a sidecar in the pod which
//     forwards to the runner's meter, the one destination the policy allows.
//     AlreadyExists is success.
//   - List selects Jobs by LabelRun and reads the pod's terminated state. The
//     Result and ActiveAt come from inside: the sidecar can read both and
//     publish them, since the runner does not share a disk with the pod.
//   - Kill deletes the pod with grace period 0 and waits until it is gone, not
//     until the call returns. A node that does not answer cannot confirm that,
//     and then the agent is not dead: the volume must stay ReadWriteOncePod.
//   - Export runs a second Job from exportSettings with the claim mounted read
//     only, and takes the bundle from its log stream or a sidecar's port.
//   - Remove deletes the Job, the Secret and the claim.
package sandbox

import (
	"bytes"
	"cmp"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/gitexec"
	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// ErrUnknown is returned for a sandbox the launcher has no record of.
var ErrUnknown = errors.New("no such sandbox")

// allowedEnv is every name a Spec may put in a sandbox. Refusing the rest
// means a mistake in the runner cannot hand an agent the runner's own
// credentials.
var allowedEnv = map[string]bool{
	"LODE_SERVER":          true, // by a name other than localhost, see throughProxy
	"LODE_TOKEN":           true, // the token of this task
	"ANTHROPIC_AUTH_TOKEN": true, // the meter's key for this launch
	// The output limit of one call. The meter holds its price until the call
	// ends, see meter.AgentEnv.
	"CLAUDE_CODE_MAX_OUTPUT_TOKENS": true,
	// The model, for the main work and for what Claude Code does in the
	// background.
	"ANTHROPIC_MODEL":          true,
	"CLAUDE_CODE_EFFORT_LEVEL": true,
	"GIT_AUTHOR_NAME":          true,
	"GIT_AUTHOR_EMAIL":         true,
}

// input is what worker.sh reads from its standard input: everything that may
// be secret, and the prompt.
func input(spec runner.Spec) ([]byte, error) {
	var b bytes.Buffer
	for _, name := range slices.Sorted(maps.Keys(spec.Env)) {
		if !allowedEnv[name] {
			return nil, fmt.Errorf("%s may not be given to a sandbox", name)
		}
		b.WriteString(name + "=" + spec.Env[name] + "\x00")
	}
	b.WriteString("\x00" + spec.Prompt + "\x00")
	if want := len(spec.Env) + 2; bytes.Count(b.Bytes(), []byte{0}) != want {
		return nil, errors.New("the prompt or the environment holds a NUL byte")
	}
	return b.Bytes(), nil
}

// publicEnv is what worker.sh finds in its environment from the start.
func publicEnv(spec runner.Spec) map[string]string {
	env := map[string]string{
		"WORKLODE_TASK":    spec.Task,
		"WORKLODE_BRANCH":  spec.Branch,
		"WORKLODE_PURPOSE": string(spec.Agent.Purpose),
	}
	if spec.OnlyTools {
		env["WORKLODE_TOOLS"] = "1"
	}
	return env
}

// scripts is where the image has the scripts of docker/worker.
const scripts = "/usr/local/lib/worklode/"

// toolsScript answers one call of an agent's tool from inside its sandbox, see
// runner.Spec.OnlyTools.
const toolsScript = "tools.py"

// throughProxy refuses a server address that does not get through the meter.
// Programs in a sandbox look for localhost in the sandbox itself, and the meter
// takes names only, no IP addresses.
func throughProxy(server string) error {
	u, err := url.Parse(server)
	if err != nil {
		return fmt.Errorf("LODE_SERVER: %w", err)
	}
	host := u.Hostname()
	if host == "" {
		return fmt.Errorf("LODE_SERVER is %q, which names no host", server)
	}
	if _, err := netip.ParseAddr(host); err == nil || host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return fmt.Errorf("LODE_SERVER is %s, which a sandbox cannot reach; "+
			"give the server a name other than localhost, and that name to the meter (meter.PlainServer)", server)
	}
	return nil
}

// check refuses a Spec no launcher could run.
func check(spec runner.Spec) error {
	switch {
	case spec.RunID <= 0 || spec.Agent.ID <= 0 || spec.AttemptID <= 0:
		return errors.New("the run, the attempt and the agent each need an id")
	case spec.Task == "" || spec.Branch == "" || spec.Agent.Purpose == "":
		return errors.New("the task, the branch and the purpose are needed")
	case spec.Prompt == "":
		return errors.New("the prompt is empty")
	case !filepath.IsAbs(spec.Workspace):
		return fmt.Errorf("the workspace %q is not an absolute path", spec.Workspace)
	}
	return nil
}

// baseCommit is the commit a workspace is on before its agent starts. Export
// needs it to leave out the history the runner has. The workspace is still the
// runner's own clone here. The -c options keep it that way for one that an
// earlier, failed Start left behind.
func baseCommit(spec runner.Spec) (string, error) {
	git := func(args ...string) (string, error) {
		return gitexec.Text(spec.Workspace, append([]string{
			"-c", "safe.directory=*", "-c", "core.fsmonitor=false", "-c", "core.hooksPath=/dev/null",
		}, args...)...)
	}
	on, err := git("symbolic-ref", "--short", "HEAD")
	if err != nil {
		return "", fmt.Errorf("read the workspace: %w", err)
	}
	if on != spec.Branch {
		return "", fmt.Errorf("the workspace is on %s, not on %s", on, spec.Branch)
	}
	base, err := git("rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return "", fmt.Errorf("read the workspace: %w", err)
	}
	return base, nil
}

// The labels a sandbox carries. They are all a launcher needs to find it again
// after the runner restarts.
const (
	LabelRun       = "worklode.run"
	LabelAgent     = "worklode.agent"
	LabelRole      = "worklode.role"
	labelWorkspace = "worklode.workspace"
	labelBranch    = "worklode.branch"
	labelBase      = "worklode.base"

	RoleAgent  = "agent"
	RoleExport = "export"
	roleOwner  = "owner" // changes who owns a workspace, for a rootless daemon

	roleMeasure = "measure" // finds out how much disk a sandbox takes
	roleLook    = "look"    // says what is in a workspace that is a volume
)

// Where things are inside a sandbox. The paths of the workspace end up in the
// lease's holder and in the worktree's git files, so every launch of an
// attempt must see the same ones.
const (
	workspacePath = "/workspace"
	scratchPath   = "/scratch"
	socketPath    = "/run/meter"
	// SocketName is the file the meter listens on, in the directory
	// DockerConfig.Sockets names. It is meter.SocketName.
	SocketName = "meter.sock"
)

// Settings is one sandbox as any container runtime needs to know it. What is
// the same for every sandbox is not a field: no network, no root, no
// capabilities and no way to gain any, a read-only root file system, never
// restarted.
type Settings struct {
	Name     string
	Labels   map[string]string
	Image    string
	Command  []string // instead of the image's entry point; nil keeps that
	Hostname string
	UID, GID int
	Env      map[string]string // visible to whoever may inspect it: nothing secret
	Mounts   []Mount
	Limits   Limits
}

// Mount is one writable or shared place in a sandbox.
type Mount struct {
	Path   string
	Source string // a host directory; empty for a volume or scratch space
	Volume string // one that exists already; empty for scratch space
	Memory int64  // for scratch space: bytes of memory it may take; 0 puts it on disk
	// ReadOnly applies to a host directory and to a volume.
	ReadOnly bool
}

// Limits bound what one sandbox may use. A zero takes the default.
type Limits struct {
	CPUs        float64 // never more than the host has
	MemoryBytes int64   // there is no swap on top of it
	PIDs        int64
	// DiskBytes bounds the workspace and the scratch space together. Docker
	// has no quota for either on most file systems, so the launcher measures
	// and kills, the way the kubelet evicts a pod. FreeBytes is what the host
	// keeps: every sandbox ends before less is free, and none starts that could
	// get there within its own DiskBytes. disk.go says what that is worth.
	// FileBytes is the kernel's own limit on any single file.
	DiskBytes int64
	FreeBytes int64
	FileBytes int64
}

const gib = 1 << 30

// DefaultLimits fit the host the first runs share with CI, 48 cores and 251 GB
// (docs/self-hosted-runner.md): four agents leave it a third of the cores.
var DefaultLimits = Limits{
	CPUs:        8,
	MemoryBytes: 16 * gib,
	PIDs:        4096,
	DiskBytes:   40 * gib,
	FreeBytes:   100 * gib, // more than the memory of four agents and some seconds of writing
	FileBytes:   8 * gib,
}

func (l Limits) withDefaults() Limits {
	l.CPUs = cmp.Or(l.CPUs, DefaultLimits.CPUs)
	l.MemoryBytes = cmp.Or(l.MemoryBytes, DefaultLimits.MemoryBytes)
	l.PIDs = cmp.Or(l.PIDs, DefaultLimits.PIDs)
	l.DiskBytes = cmp.Or(l.DiskBytes, DefaultLimits.DiskBytes)
	l.FreeBytes = cmp.Or(l.FreeBytes, DefaultLimits.FreeBytes)
	l.FileBytes = cmp.Or(l.FileBytes, DefaultLimits.FileBytes)
	return l
}

// AddFlags defines a flag for each limit an operator may want to change. A
// cobra command takes them with Flags().AddGoFlagSet.
func (l *Limits) AddFlags(fs *flag.FlagSet) {
	*l = l.withDefaults()
	fs.Float64Var(&l.CPUs, "sandbox-cpus", l.CPUs, "CPUs one agent may use")
	fs.Int64Var(&l.PIDs, "sandbox-pids", l.PIDs, "processes and threads one agent may have")
	fs.Var((*gibibytes)(&l.MemoryBytes), "sandbox-memory-gib", "memory one agent may use, in GiB")
	fs.Var((*gibibytes)(&l.DiskBytes), "sandbox-disk-gib", "disk one agent may fill, in GiB")
	fs.Var((*gibibytes)(&l.FreeBytes), "sandbox-disk-free-gib", "disk the host keeps free, in GiB: below it every agent ends")
}

// gibibytes is a number of bytes that is given in GiB on the command line.
type gibibytes int64

func (g *gibibytes) String() string { return strconv.FormatInt(int64(*g)/gib, 10) }

func (g *gibibytes) Set(s string) error {
	n, err := strconv.ParseInt(s, 10, 32)
	if err != nil || n < 1 {
		return errors.New("want a whole number of GiB")
	}
	*g = gibibytes(n * gib)
	return nil
}

// agentName is the sandbox's name. Two launches of one agent collide on it,
// which is what makes Start safe to repeat.
func agentName(agentID int64) string { return "worklode-agent-" + strconv.FormatInt(agentID, 10) }

// agentSettings is the sandbox an agent works in.
func agentSettings(spec runner.Spec, image, sockets, base string, uid, gid int, limits Limits) Settings {
	return Settings{
		Name: agentName(spec.Agent.ID),
		Labels: map[string]string{
			LabelRun:       strconv.FormatInt(spec.RunID, 10),
			LabelAgent:     strconv.FormatInt(spec.Agent.ID, 10),
			LabelRole:      RoleAgent,
			labelWorkspace: spec.Workspace,
			labelBranch:    spec.Branch,
			labelBase:      base,
		},
		Image: image,
		// Part of the lease's holder, so it stays the same when a second agent
		// goes on with the attempt.
		Hostname: "worklode-" + strconv.FormatInt(spec.AttemptID, 10),
		UID:      uid,
		GID:      gid,
		Env:      publicEnv(spec),
		Mounts: []Mount{
			{Path: workspacePath, Source: spec.Workspace},
			{Path: socketPath, Source: sockets, ReadOnly: true},
			{Path: scratchPath},
			{Path: "/tmp", Memory: 1 << 30},
		},
		Limits: limits,
	}
}

// inVolume takes the host out of a sandbox's workspace: it is a volume without a
// name, which goes with the container.
func (s *Settings) inVolume() {
	delete(s.Labels, labelWorkspace)
	s.Mounts[0] = Mount{Path: workspacePath}
}

// exportSettings is the sandbox that reads a workspace, live or dead, and
// writes its bundle to standard output. It holds no credential and reaches
// nothing, not even the meter. The script comes on standard input.
func exportSettings(agentID int64, name, image, workspace, branch, base string, uid, gid int) Settings {
	return Settings{
		Name: name,
		Labels: map[string]string{
			LabelAgent: strconv.FormatInt(agentID, 10),
			LabelRole:  RoleExport,
		},
		Image:    image,
		Command:  []string{"bash", "-s", "--", workspacePath, branch, base, scratchPath},
		Hostname: "worklode-export",
		UID:      uid,
		GID:      gid,
		Mounts: []Mount{
			{Path: workspacePath, Source: workspace, ReadOnly: true},
			{Path: scratchPath},
			{Path: "/tmp", Memory: 64 << 20},
		},
		Limits: Limits{MemoryBytes: 2 << 30, CPUs: 2, PIDs: 256}.withDefaults(),
	}
}

// oneLine trims what a program printed to something fit for an error message.
func oneLine(b []byte) string {
	s := strings.Join(strings.Fields(strings.ToValidUTF8(string(b), "?")), " ")
	if len(s) > 500 {
		s = "..." + s[len(s)-500:]
	}
	return s
}
