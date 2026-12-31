package sandbox

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// toolbox is a launcher whose sandboxes offer their tools.
type toolbox interface {
	runner.Launcher
	Tools(agentID int64) (argv, env []string)
}

// ask hands one request to the tools in a sandbox, as the runner does.
func ask(ctx context.Context, t *testing.T, l toolbox, agentID int64, tool string, input any) (text, problem string, err error) {
	t.Helper()
	request, err := json.Marshal(map[string]any{"tool": tool, "input": input})
	if err != nil {
		t.Fatal(err)
	}
	argv, env := l.Tools(agentID)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, env...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	cmd.Cancel, cmd.WaitDelay = stdin.Close, 10*time.Second // the end of its input is how a call is given up
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, err := stdin.Write(append(request, '\n')); err != nil {
		return "", "", err
	}
	out, _ := io.ReadAll(stdout)
	if err := cmd.Wait(); err != nil {
		return "", "", err
	}
	var answer struct{ Text, Error string }
	if err := json.Unmarshal(out, &answer); err != nil {
		t.Fatalf("the tools answered %q", out)
	}
	return answer.Text, answer.Error, nil
}

// in is the input of a tool.
type in = map[string]any

func testTools(t *testing.T, open func(t *testing.T, m *fakeMeter) toolbox, id func() int64) {
	t.Helper()
	begin := func(t *testing.T, m *fakeMeter) (runner.Spec, toolbox, func(tool string, input in) string) {
		t.Helper()
		p := newProject(t)
		l := open(t, m)
		spec := testSpec(id(), p.workspace(t), "not for the sandbox")
		spec.OnlyTools = true
		start(t, l, spec)
		do := func(tool string, input in) string {
			t.Helper()
			text, problem, err := ask(t.Context(), t, l, spec.Agent.ID, tool, input)
			if err != nil {
				t.Fatalf("%s: %v. The log:\n%s", tool, err, agentLog(spec.Workspace))
			}
			if problem != "" {
				return "ERROR " + problem
			}
			return text
		}
		if got := do("ready", in{"wait_seconds": 60}); !strings.HasSuffix(got, "/.worktrees/"+testBranch) {
			t.Fatalf("ready = %q. The log:\n%s", got, agentLog(spec.Workspace))
		}
		return spec, l, do
	}
	want := func(t *testing.T, got string, parts ...string) {
		t.Helper()
		for _, part := range parts {
			if !strings.Contains(got, part) {
				t.Errorf("got %q, want it to have %q", got, part)
			}
		}
	}

	t.Run("files", func(t *testing.T) {
		_, _, do := begin(t, newMeter(t))
		want(t, do("read", in{"path": "a.txt"}), "1\tone\n2\ttwo\n3\tthree")
		want(t, do("read", in{"path": "a.txt", "offset": 2, "limit": 1}), "2\ttwo\n", "Read on with offset 3")
		want(t, do("read", in{"path": "a.txt", "offset": 9}), "only 3 lines")
		want(t, do("read", in{"path": "none.txt"}), "ERROR", "No such file")
		want(t, do("read", in{"path": "."}), "ERROR", "directory")
		want(t, do("read", in{"path": 7}), "ERROR", "not a text")
		want(t, do("read", in{"path": "/dev/zero"}), "ERROR", "not a plain file")
		want(t, do("write", in{"path": "new/dir/c.txt", "content": "x\r\nx\n"}), "Wrote")
		want(t, do("edit", in{"path": "new/dir/c.txt", "old": "x", "new": "y"}), "ERROR", "2 times")
		want(t, do("edit", in{"path": "new/dir/c.txt", "old": "x", "new": "y", "all": true}), "in 2 places")
		want(t, do("edit", in{"path": "new/dir/c.txt", "old": "absent", "new": "y"}), "ERROR", "must match exactly")
		want(t, do("run", in{"command": "od -c new/dir/c.txt"}), `y  \r  \n   y  \n`)
		want(t, do("run", in{"command": "printf 'a%.0s' $(seq 9000) > long.txt; for i in $(seq 5000); do echo line $i; done > many.txt; head -c 100 /dev/zero > zero.bin"}), "printed nothing")
		want(t, do("read", in{"path": "long.txt"}), "[the line goes on]")
		if got := do("read", in{"path": "many.txt"}); strings.Count(got, "\n") != 2000 {
			t.Errorf("read %d lines at once", strings.Count(got, "\n"))
		}
		want(t, do("read", in{"path": "zero.bin"}), "ERROR", "not a text file")

		want(t, do("search", in{"pattern": `li\w+ 49\d9$`}), "many.txt:4909:line 4909")
		want(t, do("search", in{"pattern": "TWO", "ignore_case": true, "glob": "*.txt"}), "a.txt:2:two")
		want(t, do("search", in{"pattern": "two", "path": "a.txt", "context": 1}), "a.txt-1-one", "a.txt:2:two")
		want(t, do("search", in{"pattern": "line", "files_only": true}), "many.txt")
		want(t, do("search", in{"pattern": "line", "limit": 3}), "many.txt:3:line 3", "There is more")
		want(t, do("search", in{"pattern": "nowhere-at-all"}), "Nothing found")
		want(t, do("search", in{"pattern": "("}), "ERROR")
		want(t, do("search", in{"pattern": "--help"}), "Nothing found")
		want(t, do("find", in{"pattern": "*.txt"}), "a.txt\n", "new/dir/c.txt")
		want(t, do("find", in{"pattern": "new/**"}), "new/dir/c.txt")
		want(t, do("run", in{"command": `mkdir -p "$TMPDIR/out/deep"; echo needle > "$TMPDIR/out/deep/n.go"; echo "$TMPDIR/out"`}), "/out")
		outside := strings.TrimSpace(do("run", in{"command": `echo "$TMPDIR/out"`}))
		want(t, do("find", in{"pattern": "*.go", "path": outside}), "deep/n.go")
		want(t, do("search", in{"pattern": "needle", "path": outside}), "deep/n.go:1:needle")
	})

	t.Run("commands", func(t *testing.T) {
		spec, l, do := begin(t, newMeter(t))
		want(t, do("run", in{"command": "echo out; echo err >&2; exit 3"}), "out\nerr\n", "[exit status 3]")
		want(t, do("run", in{"command": "env"}), "LODE_TOKEN="+testToken, "HTTPS_PROXY=http://127.0.0.1:", "WORKLODE_RESULT=")
		got := do("run", in{"command": "seq 100000"})
		want(t, got, "1\n2\n", "99999\n100000\n", "left out")
		if len(got) > 31_000 {
			t.Errorf("%d characters of output", len(got))
		}
		began := time.Now()
		want(t, do("run", in{"command": "echo begun; sleep 100 & sleep 100", "timeout_seconds": 1}), "begun", "ended after 1 seconds")
		if took := time.Since(began); took > 20*time.Second {
			t.Errorf("a command with a second to run took %s", took)
		}

		want(t, do("run", in{"command": "echo first; until [ -e go ]; do sleep 0.1; done; echo second; exit 4", "background": true}), "command ")
		n := 0
		for n = 1; n < 20 && !strings.Contains(do("output", in{"command": n}), "first"); n++ {
		}
		want(t, do("output", in{"command": n}), "Nothing new", "still runs")
		do("write", in{"path": "go", "content": ""})
		got = do("output", in{"command": n, "wait_seconds": 30})
		want(t, got, "second\n", "ended with exit status 4")
		if strings.Contains(got, "first") {
			t.Errorf("output shown before came again: %q", got)
		}
		want(t, do("run", in{"command": "echo $$ > pid; exec sleep 1000", "background": true}), "background")
		want(t, do("output", in{"command": n + 1, "wait_seconds": 1}), "still runs")
		want(t, do("output", in{"command": n + 1, "stop": true}), "It was stopped")
		want(t, do("run", in{"command": "kill -0 $(cat pid)"}), "exit status 1")
		want(t, do("output", in{"command": 99}), "ERROR", "No command 99")

		// When nobody waits for the answer any more, the command ends too.
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			time.Sleep(3 * time.Second)
			cancel()
		}()
		if _, _, err := ask(ctx, t, l, spec.Agent.ID, "run", in{"command": "echo $$ > pid2; exec sleep 1000"}); err == nil {
			t.Error("a call that was given up came back")
		}
		want(t, do("run", in{"command": "for i in $(seq 100); do kill -0 $(cat pid2) 2>/dev/null || exit 7; sleep 0.1; done"}), "exit status 7")
	})

	t.Run("the end", func(t *testing.T) {
		spec, l, do := begin(t, newMeter(t))
		want(t, do("finish", nil), "stopped without writing your result file", "$WORKLODE_RESULT")
		do("write", in{"path": "a.txt", "content": "changed\n"})
		want(t, do("run", in{"command": `echo '{"outcome": "done", "title": "Change a"}' >"$WORKLODE_RESULT"`}), "")
		want(t, do("finish", nil), "uncommitted changes")
		want(t, do("run", in{"command": "git commit --quiet --all -m change"}), "")
		if text, problem, err := ask(t.Context(), t, l, spec.Agent.ID, "finish", nil); err == nil && text+problem != "" { // it may also be cut off by the end
			t.Errorf("finish = %q, %q", text, problem)
		}
		s := ended(t, l, spec)
		if s.Result == nil || s.Result.Outcome != model.AgentDone || s.Result.Title != "Change a" || s.ExitCode != 0 {
			t.Errorf("the sandbox ended as %+v with %+v. The log:\n%s", s, s.Result, agentLog(spec.Workspace))
		}
	})

	// A command can write into the answer of its call. The runner hangs up then,
	// and nothing goes on in the sandbox either.
	t.Run("a flood", func(t *testing.T) {
		spec, l, do := begin(t, newMeter(t))
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		argv, env := l.Tools(spec.Agent.ID)
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, env...)
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		mark := fmt.Sprintf("flood-%d-%d", os.Getpid(), spec.Agent.ID)
		fmt.Fprintf(stdin, `{"tool":"run","input":{"command":": %s; while :; do echo xxxxxxxxxxxxxxxxxxxxxxxx; done >/proc/$PPID/fd/1"}}`+"\n", mark)
		if n, err := io.CopyN(io.Discard, stdout, 1<<20); err != nil {
			t.Fatalf("only %d bytes came: %v", n, err)
		}
		began := time.Now()
		stdout.Close()
		stdin.Close()
		_ = cmd.Wait() // it was cut off
		if took := time.Since(began); took > 15*time.Second {
			t.Errorf("the call went on for %s", took)
		}
		look := "sleep 1; grep -la '[f]" + mark[1:] + "' /proc/[0-9]*/cmdline 2>/dev/null | wc -l"
		for until := time.Now().Add(20 * time.Second); strings.TrimSpace(do("run", in{"command": look})) != "0"; {
			if time.Now().After(until) {
				t.Fatal("the command goes on in the sandbox")
			}
		}
	})

	t.Run("a session", func(t *testing.T) {
		m := newMeter(t)
		var mu sync.Mutex
		var got []string
		m.proxy = map[string]http.Handler{"worklode.test": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			mu.Lock()
			defer mu.Unlock()
			got = append(got, fmt.Sprintf("%s %s %s %s", r.Method, r.URL.Path, r.Header.Get("Authorization"), b))
			if strings.HasSuffix(r.URL.Path, "/end") {
				http.Error(w, "no", http.StatusNotFound)
			}
		})}
		_, _, do := begin(t, m)
		do("session", in{"report": in{"agent": "claude-code"}})
		want(t, do("session", in{"report": in{}, "over": true}), "ERROR", "404")
		mu.Lock()
		defer mu.Unlock()
		path := "POST /api/v1/tasks/WL-7/agent-session"
		if len(got) != 2 || got[0] != path+" Bearer "+testToken+` {"agent": "claude-code"}` || !strings.HasPrefix(got[1], path+"/end ") {
			t.Errorf("the server was told %q", got)
		}
	})
}

func TestProcessTools(t *testing.T) {
	bin := newBin(t)
	id := int64(0)
	testTools(t, func(t *testing.T, m *fakeMeter) toolbox {
		t.Helper()
		l, err := NewProcess(ProcessConfig{Dir: t.TempDir(), Path: []string{bin}, Sockets: m.sockets, Logs: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		return l
	}, func() int64 { id++; return id })
}

func TestDockerTools(t *testing.T) {
	testImage(t)
	testTools(t, func(t *testing.T, m *fakeMeter) toolbox {
		t.Helper()
		return newDocker(t, m, Limits{})
	}, nextID)
}

// The image must have what Docker.Tools starts.
func TestToolsAreInTheImage(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", ".worklode", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "docker/worker/"+toolsScript) || !strings.Contains(string(b), " "+scripts) {
		t.Errorf("the Dockerfile does not copy %s to %s", toolsScript, scripts)
	}
}
