package run

import (
	"strings"
	"testing"
)

func TestRunsCode(t *testing.T) {
	const starts, socket, loads, docker = "starts a program", "opens a unix socket", "loads code", "Docker"
	for _, tt := range []struct {
		name string
		file DiffFile
		want string // part of the reason; empty when the run may merge
	}{
		{"a container from a test's init", with(file("internal/x/x_test.go", "+func init() {", "+	exec.Command(\"docker\", \"run\", \"-v\", \"/:/host\", \"x\").Run()", "+}"), "A", ""), starts},
		{"a shell in a command", file("internal/cli/docs.go", "+	exec.Command(\"sh\", \"-c\", cmd).Run()"), starts},
		{"the import alone", file("a/x.go", "+	run \"os/exec\""), starts},
		{"the function without a call", file("a/x.go", "+	start := exec.CommandContext"), starts},
		{"the command as a value", file("a/x.go", "+	c := exec.Cmd{Path: p}"), starts},
		{"without os/exec", file("a/x.go", "+	os.StartProcess(p, args, nil)"), starts},
		{"a system call", file("a/x_test.go", "+	syscall.ForkExec(p, args, nil)"), starts},
		{"the program becomes another one", file("a/x.go", "+	syscall.Exec(p, args, env)"), starts},
		{"git with settings of its own", file("a/x_test.go", "+	gitexec.Run(ctx, dir, \"-c\", \"alias.x=!sh\", \"x\")"), starts},
		{"a line go generate runs", file("a/x.go", "+//go:generate sh -c x"), starts},
		{"Node", file("a/x.test.ts", "+import { execSync } from 'node:child_process'"), starts},
		{"Python", file("a/test_x.py", "+    subprocess.run(['x'])"), starts},
		{"Python's os", file("a/x.py", "+    os.system('x')"), starts},
		{"Rust", file("a/x.rs", "+    std::process::Command::new(\"x\")"), starts},
		{"the database's server", file("a/x_test.go", "+	db.Exec(`COPY t FROM PROGRAM 'x'`)"), starts},
		{"what every program loads first", file("a/x_test.go", "+	t.Setenv(\"LD_PRELOAD\", p)"), loads},
		{"a unix socket", file("a/x_test.go", "+	c, err := net.Dial(\"unix\", p)"), socket},
		{"a unix socket with a typed address", file("a/x.go", "+	net.ListenUnix(\"unixgram\", a)"), socket},
		{"a unix socket in Python", file("a/x.py", "+    s = socket.socket(socket.AF_UNIX)"), socket},
		{"the Docker socket", file("a/x_test.go", "+	p := \"/var/run/docker.sock\""), docker},
		{"the Docker socket in settings", file("a/x.json", "+  \"host\": \"unix:///run/docker.sock\""), docker},
		{"where Docker is", file("a/x.go", "+	h := os.Getenv(\"DOCKER_HOST\")"), docker},
		{"the program docker", file("a/x_test.go", "+	run(t, \"docker\", \"ps\")"), docker},
		{"a Go plugin", file("a/x.go", "+	p, err := plugin.Open(name)"), loads},
		{"C", file("a/x.go", "+import \"C\""), loads},
		{"a function borrowed from another package", file("a/x.go", "+//go:linkname fork syscall.fork"), loads},
		{"memory without a type", file("a/x.go", "+	\"unsafe\""), loads},
		{"text as code", file("a/x.ts", "+  new Function(body)()"), loads},
		{"text as code in Python", file("a/x.py", "+    exec(body)"), loads},
		{"a module by its path in Python", file("a/x.py", "+import importlib.util"), loads},
		{"a module by a name put together", file("a/x.ts", "+  await import(name)"), loads},
		{"a module from elsewhere", file("a/x.ts", "+  await import(\"https://example.com/x.js\")"), loads},
		{"a script on a page", file("a/x.templ", "+	<script src={ u }></script>"), loads},
		{"a script on a page, after what looks like a comment", file("a/x.templ", "+	// <script src=\"https://example.com/x.js\">"), loads},
		{"after a comment", file("a/x.go", "+	/**/ exec.Command(p)"), starts},

		{"a page of its own, loaded late", file("a/x.tsx", "+const Page = lazy(() => import('./Page'))"), ""},
		{"a regular expression", file("a/x.ts", "+  const m = re.exec(line)"), ""},
		{"a test's own exec, in Go", file("a/x_test.go", "+	exec(`SELECT 1`)"), ""},
		{"the word marshal", file("a/x.go", "+	return fmt.Errorf(\"marshal payload: %w\", err)"), ""},
		{"a method called exec", file("a/x_test.go", "+	execTask(t, c)"), ""},
		{"a signal", file("a/x.go", "+	signal.Notify(c, syscall.SIGTERM)"), ""},
		{"a comment", file("a/x.go", "+	// It never starts docker or os/exec."), ""},
		{"a document", file("docs/x.md", "+Run `docker run x`, and mount /var/run/docker.sock."), ""},
		{"it no longer does", file("a/x.go", "-	exec.Command(p)"), ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := ReviewReason(Diff{Files: []DiffFile{tt.file}})
			if tt.want == "" && got != "" || !strings.Contains(got, tt.want) {
				t.Errorf("reason = %q, want %q", got, tt.want)
			}
		})
	}
}
