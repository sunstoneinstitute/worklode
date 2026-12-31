package plan

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// serverName is the MCP server's name. The program calls its tools
// mcp__task__run and so on.
const serverName = "task"

// arguments start Claude Code without a tool of its own, without settings of
// anybody but the administrator of this machine, and with our tools only.
func (h *Host) arguments(mcpConfig, session string, leftMicros int64) []string {
	args := []string{
		"--print", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--include-partial-messages",
		"--model", h.cfg.Model,
		"--tools", "", "--restricted", "--setting-sources", "", "--disable-slash-commands", "--no-chrome",
		"--strict-mcp-config", "--mcp-config", mcpConfig,
		"--permission-mode", "dontAsk", "--allowedTools", "mcp__" + serverName,
		"--system-prompt", systemPrompt,
		// The second brake, for the day that the count here is wrong.
		"--max-budget-usd", strconv.FormatFloat(float64(max(leftMicros, 10_000))/1e6, 'f', 6, 64),
	}
	if session != "" {
		args = append(args, "--resume", session)
	}
	return args
}

// passedOn are the settings of this machine that a program needs to get out.
var passedOn = []string{
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy",
	"SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS",
}

// environment is all that the program finds in its environment. dir is its own.
func (h *Host) environment(dir string) []string {
	env := []string{
		"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C.UTF-8",
		"HOME=" + filepath.Join(dir, "home"), "TMPDIR=" + filepath.Join(dir, "tmp"),
		// Without these it asks the account for its connectors, looks for
		// updates, keeps a memory, and may answer with another model.
		"ENABLE_CLAUDEAI_MCP_SERVERS=false", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "DISABLE_AUTOUPDATER=1",
		"CLAUDE_CODE_DISABLE_AUTO_MEMORY=1", "CLAUDE_CODE_DISABLE_FAST_MODE=1", "CLAUDE_CODE_DISABLE_REFUSAL_FALLBACK=1",
		"ANTHROPIC_DEFAULT_HAIKU_MODEL=" + h.cfg.Model,
		// A test suite may run for an hour, and tools.py bounds what it returns.
		"MCP_TOOL_TIMEOUT=3900000", "MCP_TIMEOUT=60000", "MAX_MCP_OUTPUT_TOKENS=60000",
	}
	if h.cfg.OutputTokens > 0 {
		env = append(env, "CLAUDE_CODE_MAX_OUTPUT_TOKENS="+strconv.Itoa(h.cfg.OutputTokens))
	}
	if h.cfg.Effort != "" {
		env = append(env, "CLAUDE_CODE_EFFORT_LEVEL="+h.cfg.Effort)
	}
	for _, name := range passedOn {
		if v := os.Getenv(name); v != "" {
			env = append(env, name+"="+v)
		}
	}
	env = append(env, "CLAUDE_CONFIG_DIR="+h.configDir(dir))
	if h.cfg.Login.Token != "" {
		env = append(env, "CLAUDE_CODE_OAUTH_TOKEN="+h.cfg.Login.Token)
	}
	return append(env, h.env...)
}

func (h *Host) configDir(dir string) string {
	return cmp.Or(h.cfg.Login.Dir, filepath.Join(dir, "config"))
}

// furnish makes the directories that a program finds: an empty one to work in,
// a home, and a place for its conversation.
func furnish(dir string) error {
	for _, name := range []string{"cwd", "home", "tmp", "config"} {
		if err := os.MkdirAll(filepath.Join(dir, name), 0o700); err != nil {
			return err
		}
	}
	return nil
}

// toolsConfig writes the --mcp-config of a launch: the one server, which hands
// every call to argv. No argv is a program without any tools.
func (h *Host) toolsConfig(dir string, argv, env []string) (string, error) {
	type server struct {
		Type    string            `json:"type"`
		Command string            `json:"command"`
		Args    []string          `json:"args"`
		Env     map[string]string `json:"env"`
	}
	servers := map[string]server{}
	if len(argv) > 0 {
		// The program is found here and not by a PATH that the server may lack.
		path, err := exec.LookPath(argv[0])
		if err != nil {
			return "", err
		}
		if path, err = filepath.Abs(path); err != nil {
			return "", err
		}
		s := server{Type: "stdio", Command: h.cfg.Serve[0], Env: map[string]string{}}
		s.Args = append(append(slices.Clone(h.cfg.Serve[1:]), path), argv[1:]...)
		for _, pair := range append([]string{"PATH=" + os.Getenv("PATH")}, env...) {
			name, value, _ := strings.Cut(pair, "=")
			s.Env[name] = value
		}
		servers[serverName] = s
	}
	b, err := json.Marshal(map[string]any{"mcpServers": servers})
	if err != nil {
		return "", err
	}
	name := filepath.Join(dir, "tools.json")
	return name, os.WriteFile(name, b, 0o600)
}

// program is one process of Claude Code.
type program struct {
	in     io.WriteCloser
	out    *os.File
	events chan event
	done   chan struct{} // closed once nothing of it is left
	err    error         // how it ended, after done
	stderr tail
	pid    int
	once   sync.Once
}

// launch starts Claude Code for a launch directory. Nothing is sent to the
// model before say.
func (h *Host) launch(dir string, args []string) (*program, error) {
	// Everything that the program starts inherits the lock, so that a runner
	// that was started again can tell whether anything of the last one is left.
	lock, err := h.seize(dir)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	cmd := exec.Command(h.cfg.Program, args...) //nolint:gosec // the operator's program
	cmd.Dir, cmd.Env = filepath.Join(dir, "cwd"), h.environment(dir)
	cmd.ExtraFiles = []*os.File{lock}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	dieWithParent(cmd.SysProcAttr)
	p := &program{events: make(chan event), done: make(chan struct{})}
	cmd.Stderr = &p.stderr
	if p.in, err = cmd.StdinPipe(); err != nil {
		return nil, err
	}
	// Not StdoutPipe: what the program printed last must be read before Wait.
	out, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	p.out, cmd.Stdout, cmd.WaitDelay = out, w, 2*time.Second
	started := make(chan error, 1)
	go func() {
		// The kernel ends the program when the thread that started it is gone.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		err := cmd.Start()
		w.Close()
		if err == nil {
			p.pid = cmd.Process.Pid
			err = os.WriteFile(filepath.Join(dir, "pid"), []byte(strconv.Itoa(p.pid)), 0o600)
		}
		if started <- err; p.pid == 0 {
			return
		}
		p.err = cmd.Wait()
		_ = syscall.Kill(-p.pid, syscall.SIGKILL) // what it left behind
		close(p.done)
	}()
	if err := <-started; err != nil {
		if p.pid != 0 {
			_ = syscall.Kill(-p.pid, syscall.SIGKILL)
			<-p.done
		}
		out.Close()
		return nil, fmt.Errorf("start Claude Code: %w", err)
	}
	go func() {
		defer out.Close()
		defer close(p.events)
		err := events(out, func(e event) error {
			p.events <- e // read to its end by whoever started it
			return nil
		})
		if err != nil {
			fmt.Fprintf(&p.stderr, "%v", err)
			_ = syscall.Kill(-p.pid, syscall.SIGKILL)
		}
	}()
	return p, nil
}

// send writes one line to the program.
func (p *program) send(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = p.in.Write(append(b, '\n'))
	return err
}

// askAccount has the program name its login, before anything goes to the
// model.
func (p *program) askAccount() error {
	return p.send(map[string]any{"type": "control_request", "request_id": accountRequest, "request": map[string]string{"subtype": "initialize"}})
}

const accountRequest = "worklode-account"

// say gives the program the next message of the person it works for.
func (p *program) say(text string) error {
	return p.send(map[string]any{
		"type": "user", "session_id": "", "parent_tool_use_id": nil,
		"message": map[string]any{"role": "user", "content": text},
	})
}

// leave lets the program end by itself: its conversation is on the disk.
func (p *program) leave() {
	_ = p.in.Close()
	p.drain(10 * time.Second)
	p.end()
}

// end ends the program and all it started, first politely, and returns once
// nothing of it runs.
func (p *program) end() {
	p.once.Do(func() {
		// Only the program itself at first. When its tools go before it does, it
		// takes that for the answer of a tool and asks the model once more.
		_ = syscall.Kill(p.pid, syscall.SIGTERM)
		p.drain(5 * time.Second)
		_ = syscall.Kill(-p.pid, syscall.SIGKILL)
	})
	p.drain(0)
}

// kill ends the program and all it started at once.
func (p *program) kill() { _ = syscall.Kill(-p.pid, syscall.SIGKILL) }

// drain waits until the program has ended and all it printed is read, for as
// long as it takes when patience is 0. It could not end while nobody reads.
func (p *program) drain(patience time.Duration) {
	var late, left <-chan time.Time
	if patience > 0 {
		t := time.NewTimer(patience)
		defer t.Stop()
		late = t.C
	}
	events, done := p.events, p.done
	for events != nil || done != nil {
		select {
		case <-done:
			done = nil
			t := time.NewTimer(2 * time.Second)
			defer t.Stop()
			left = t.C
		case _, ok := <-events:
			if !ok {
				events = nil
			}
		case <-left: // something that got away from it still holds its output
			p.out.Close()
		case <-late:
			return
		}
	}
}

// seize takes the lock of a launch directory. When a program of a runner that
// was killed still has it, that program ends first.
func (h *Host) seize(dir string) (*os.File, error) {
	name := filepath.Join(dir, "lock")
	until := time.Now().Add(20 * time.Second)
	for {
		f, err := os.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, err
		}
		if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
			return f, nil
		}
		f.Close()
		if !errors.Is(err, syscall.EWOULDBLOCK) || time.Now().After(until) {
			return nil, fmt.Errorf("the last Claude Code of this launch does not end: %w", err)
		}
		// The lock says that something of it lives, so the number is still its
		// group's.
		if b, err := os.ReadFile(filepath.Join(dir, "pid")); err == nil {
			if pid, err := strconv.Atoi(string(b)); err == nil && pid > 1 {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// tail keeps the end of what is written to it.
type tail struct {
	mu sync.Mutex
	b  []byte
}

func (t *tail) Write(b []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, b...)
	if n := len(t.b) - 4000; n > 0 {
		t.b = t.b[n:]
	}
	return len(b), nil
}

func (t *tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return clip(string(t.b))
}

// ask hands one request of the runner to the tools in a sandbox. gone is
// whether no answer came at all, because the sandbox has ended or its daemon
// is away.
func (h *Host) ask(ctx context.Context, agentID int64, tool string, input any) (text string, gone bool, err error) {
	argv, env := h.cfg.Box.Tools(agentID)
	request, err := json.Marshal(map[string]any{"tool": tool, "input": input})
	if err != nil {
		return "", false, err
	}
	answer, err := callTools(ctx, argv, append([]string{"PATH=" + os.Getenv("PATH")}, env...), request)
	switch {
	case err != nil:
		return "", true, err
	case answer.Error != "":
		return "", false, errors.New(clip(answer.Error))
	}
	return answer.Text, false, nil
}

// writeFile replaces a file so that a reader sees all of it or none.
func writeFile(name string, b []byte) error {
	f, err := os.CreateTemp(filepath.Dir(name), ".new-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // fails once it is renamed
	_, err = f.Write(b)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), name)
}

func missing(err error) bool { return errors.Is(err, fs.ErrNotExist) }
