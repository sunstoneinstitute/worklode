package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/docker/worker"
	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// Process runs agents as plain processes of this host, for tests and simulated
// nights. It isolates nothing: the agent has the runner's user, files and
// network. It behaves like Docker in everything a runner can see. The
// processes outlive the runner, a new Process on the same directory finds
// them, and Kill leaves none.
type Process struct {
	cfg ProcessConfig
}

// ProcessConfig says where a Process keeps its records and finds its programs.
type ProcessConfig struct {
	// Dir holds one directory per agent, and the records that survive a
	// restart.
	Dir string
	// Path is searched before PATH for claude and lode. StandIn fills a
	// directory for it.
	Path    []string
	Sockets func(agentID int64) string
	// Logs is the directory that keeps the end of every agent's log, as
	// <agent>.log, when its sandbox is removed. Empty keeps none.
	Logs string
	// Unsandboxed must be set to use a Process outside tests. Whoever sets it
	// lets the agent do anything the runner may do.
	Unsandboxed bool
}

// NewProcess returns a launcher without isolation. It refuses to outside a
// test, unless the caller has said that this is what it wants.
func NewProcess(cfg ProcessConfig) (*Process, error) {
	if !cfg.Unsandboxed && !testing.Testing() {
		return nil, errors.New("the process launcher does not isolate an agent; it is for tests and simulation only")
	}
	if !filepath.IsAbs(cfg.Dir) || cfg.Sockets == nil {
		return nil, errors.New("a process launcher needs an absolute directory and the meter's sockets")
	}
	if err := os.MkdirAll(filepath.Join(cfg.Dir, "scripts"), 0o755); err != nil {
		return nil, err
	}
	err := fs.WalkDir(worker.Files, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := worker.Files.ReadFile(name)
		if err != nil {
			return err
		}
		// Replaced, not rewritten: an agent of the last runner may be reading it.
		return replaceFile(filepath.Join(cfg.Dir, "scripts", name), b, 0o755)
	})
	if err != nil {
		return nil, err
	}
	return &Process{cfg: cfg}, nil
}

// StandIn puts the stand-in agent in dir under the name claude, for
// ProcessConfig.Path. See docker/worker/standin.py for what it does.
func StandIn(dir string) error {
	b, err := worker.Files.ReadFile("standin.py")
	if err != nil {
		return err
	}
	return replaceFile(filepath.Join(dir, "claude"), b, 0o755)
}

var _ runner.Launcher = (*Process)(nil)

// processRecord is what is kept about one agent, in agent.json.
type processRecord struct {
	RunID     int64
	AgentID   int64
	Workspace string
	Branch    string
	Base      string
	PID       int
	Born      string // when the kernel started PID, so a reused number is not mistaken for it
	StartedAt time.Time
}

func (p *Process) dir(agentID int64) string {
	return filepath.Join(p.cfg.Dir, strconv.FormatInt(agentID, 10))
}

// marker is in the environment of everything an agent starts, so that what
// leaves the process group is found too.
func (p *Process) marker(agentID int64) string { return "WORKLODE_SANDBOX=" + p.dir(agentID) }

func (p *Process) load(agentID int64) (processRecord, error) {
	var r processRecord
	b, err := os.ReadFile(filepath.Join(p.dir(agentID), "agent.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return r, fmt.Errorf("agent %d: %w", agentID, ErrUnknown)
	}
	if err != nil {
		return r, err
	}
	return r, json.Unmarshal(b, &r)
}

// Tools is like Docker.Tools.
func (p *Process) Tools(agentID int64) (argv, env []string) {
	return []string{"python3", "-I", filepath.Join(p.cfg.Dir, "scripts", toolsScript)},
		[]string{p.marker(agentID), "WORKLODE_SCRATCH=" + filepath.Join(p.dir(agentID), "scratch")}
}

// supervise runs the wrapper and records how it ended, which only its parent
// can know.
const supervise = `bash "$1/scripts/worker.sh"; echo $? >"$2/exit.tmp"; mv "$2/exit.tmp" "$2/exit"`

// Start implements runner.Launcher.
func (p *Process) Start(ctx context.Context, spec runner.Spec) error {
	if err := check(spec); err != nil {
		return err
	}
	in, err := input(spec)
	if err != nil {
		return err
	}
	if _, err := p.load(spec.Agent.ID); !errors.Is(err, ErrUnknown) {
		return err
	}
	base, err := baseCommit(spec)
	if err != nil {
		return err
	}
	dir := p.dir(spec.Agent.ID)
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(dir, "scratch"), 0o755); err != nil {
		return err
	}
	errFile, err := os.Create(filepath.Join(dir, "stderr"))
	if err != nil {
		return err
	}
	defer errFile.Close()

	cmd := exec.Command("bash", "-c", supervise, "worklode-agent", p.cfg.Dir, dir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Dir = dir
	cmd.Stderr = errFile
	// The host's environment stays out, as it does in a container.
	cmd.Env = []string{
		"PATH=" + strings.Join(append(slices.Clone(p.cfg.Path), os.Getenv("PATH")), string(filepath.ListSeparator)),
		"LANG=C.UTF-8",
		p.marker(spec.Agent.ID),
		"WORKLODE_WORKSPACE=" + spec.Workspace,
		"WORKLODE_SCRATCH=" + filepath.Join(dir, "scratch"),
		"WORKLODE_SOCKET=" + filepath.Join(p.cfg.Sockets(spec.Agent.ID), SocketName),
	}
	for k, v := range maps.All(publicEnv(spec)) {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	record, err := json.Marshal(processRecord{
		RunID: spec.RunID, AgentID: spec.Agent.ID, Workspace: spec.Workspace, Branch: spec.Branch, Base: base,
		PID: cmd.Process.Pid, Born: born(cmd.Process.Pid), StartedAt: time.Now(),
	})
	if err == nil {
		// Before the input, so that nothing works without a record.
		err = replaceFile(filepath.Join(dir, "agent.json"), record, 0o644)
	}
	if err == nil {
		_, err = stdin.Write(in)
	}
	stdin.Close()
	var line string
	if err == nil {
		line, _ = bufio.NewReader(stdout).ReadString('\n')
	}
	// Reaps it, or it would look alive for as long as this process runs.
	go func() { _ = cmd.Wait() }()
	if line == "ready\n" {
		return nil
	}
	said, _ := os.ReadFile(errFile.Name())
	return errors.Join(fmt.Errorf("start agent %d: it did not read its input: %s", spec.Agent.ID, oneLine(said)), err,
		p.Kill(context.WithoutCancel(ctx), spec.Agent.ID), os.RemoveAll(dir))
}

// List implements runner.Launcher.
func (p *Process) List(ctx context.Context, runID int64) ([]runner.Status, error) {
	entries, err := os.ReadDir(p.cfg.Dir)
	if err != nil {
		return nil, err
	}
	var list []runner.Status
	for _, e := range entries {
		id, err := strconv.ParseInt(e.Name(), 10, 64)
		if err != nil {
			continue
		}
		r, err := p.load(id)
		if errors.Is(err, ErrUnknown) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if r.RunID != runID {
			continue
		}
		s := runner.Status{AgentID: id, Alive: r.alive(), StartedAt: r.StartedAt, ActiveAt: lastActive(r.Workspace)}
		if !s.Alive {
			// A container takes everything in it along when its first process
			// ends.
			if err := p.end(ctx, r); err != nil {
				return nil, err
			}
			if s.EndedAt, s.ExitCode, err = p.exit(id); err != nil {
				return nil, err
			}
			s.Result = readResult(r.Workspace)
		}
		list = append(list, s)
	}
	slices.SortFunc(list, func(a, b runner.Status) int { return int(a.AgentID - b.AgentID) })
	return list, nil
}

// exit reads how an agent's wrapper ended. One that left no word was killed.
func (p *Process) exit(agentID int64) (time.Time, int, error) {
	name := filepath.Join(p.dir(agentID), "exit")
	b, err := os.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		b = []byte("137")
		err = replaceFile(name, b, 0o644)
	}
	if err != nil {
		return time.Time{}, 0, err
	}
	info, err := os.Stat(name)
	if err != nil {
		return time.Time{}, 0, err
	}
	code, err := strconv.Atoi(strings.TrimSpace(string(b)))
	return info.ModTime(), code, err
}

// Kill implements runner.Launcher.
func (p *Process) Kill(ctx context.Context, agentID int64) error {
	r, err := p.load(agentID)
	if errors.Is(err, ErrUnknown) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := p.end(ctx, r); err != nil {
		return err
	}
	_, _, err = p.exit(agentID)
	return err
}

// end kills the agent's process group, and whatever left it, until nothing is
// found any more.
func (p *Process) end(ctx context.Context, r processRecord) error {
	for {
		pids := p.stragglers(r.AgentID)
		if r.alive() {
			_ = syscall.Kill(-r.PID, syscall.SIGKILL)
			pids = append(pids, r.PID)
		}
		if len(pids) == 0 {
			return nil
		}
		for _, pid := range pids {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// stragglers finds the agent's processes by their environment. It needs /proc:
// elsewhere only the process group is known.
func (p *Process) stragglers(agentID int64) []int {
	entries, _ := os.ReadDir("/proc")
	mark := []byte("\x00" + p.marker(agentID) + "\x00")
	var pids []int
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		env, err := os.ReadFile(filepath.Join("/proc", e.Name(), "environ"))
		if err == nil && bytes.Contains(append([]byte{0}, env...), mark) {
			pids = append(pids, pid)
		}
	}
	return pids
}

func (r processRecord) alive() bool { return r.Born != "" && born(r.PID) == r.Born }

// born is when a process was started, or "" when it is not there. A zombie is
// not there.
func born(pid int) string {
	out, err := exec.Command("ps", "-o", "stat=", "-o", "lstart=", "-p", strconv.Itoa(pid)).Output()
	state, start, _ := strings.Cut(strings.TrimSpace(string(out)), " ")
	if err != nil || strings.HasPrefix(state, "Z") {
		return ""
	}
	return strings.TrimSpace(start)
}

// Export implements runner.Launcher.
func (p *Process) Export(ctx context.Context, agentID int64, w io.Writer) error {
	r, err := p.load(agentID)
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(p.dir(agentID), "export-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	cmd := exec.CommandContext(ctx, "bash", filepath.Join(p.cfg.Dir, "scripts", "export.sh"), //nolint:gosec // our own script
		r.Workspace, r.Branch, r.Base, tmp)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	cmd.Stdout = w
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("export agent %d: %w: %s", agentID, err, oneLine(stderr.Bytes()))
	}
	return nil
}

// Remove implements runner.Launcher.
func (p *Process) Remove(_ context.Context, agentID int64) error {
	r, err := p.load(agentID)
	if errors.Is(err, ErrUnknown) {
		return nil
	}
	if err != nil {
		return err
	}
	if r.alive() {
		return fmt.Errorf("agent %d is still running", agentID)
	}
	keepLog(r.Workspace, p.cfg.Logs, agentID)
	if err := removeWorkspace(r.Workspace); err != nil {
		return fmt.Errorf("remove the workspace of agent %d: %w", agentID, err)
	}
	// Go's module cache is read-only, so the scratch space needs the same care.
	return removeWorkspace(p.dir(agentID))
}

// replaceFile writes a file so that a reader sees all of it or none.
func replaceFile(name string, b []byte, mode fs.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(name), ".new-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // fails once it is renamed
	_, err = f.Write(b)
	if err = errors.Join(err, f.Chmod(mode), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), name)
}
