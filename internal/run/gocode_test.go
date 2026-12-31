package run

import (
	"fmt"
	"go/parser"
	"go/token"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// whole gives a file the text it has before and after the change. Lines of Go
// are put into the smallest file around them that parses; when there is none,
// the file stays unread, as one that a runner could not read.
func whole(f DiffFile) DiffFile {
	was, is := strings.Join(f.Removed, "\n"), strings.Join(f.Added, "\n")
	if !isGo(f.Path) {
		f.Old, f.New, f.Whole = was, is, true
		return f
	}
	imports := ""
	if both := was + "\n" + is; !strings.Contains(both, "package ") && !regexp.MustCompile(`(?m)^import|^\s*(\w+ )?"[\w/]+"$|^//go:`).MatchString(both) {
		for _, name := range []string{"os/exec", "os", "net", "syscall", "plugin", "reflect"} {
			if regexp.MustCompile(`\b` + name[strings.LastIndexByte(name, '/')+1:] + `\.[A-Z]`).MatchString(both) {
				imports += fmt.Sprintf("import %q\n", name)
			}
		}
	}
	for _, around := range []string{"%s", "package x\n" + imports + "%s\n", "package x\nimport (\n%s\n)\n", "package x\n" + imports + "func _() {\n%s\n}\n",
		"package x\ntype _ struct {\n%s\n}\n", "package x\nvar _ = T{\n%s\n}\n", "package x\nvar _ = `\n%s\n`\n"} {
		a, b := fmt.Sprintf(around, was), fmt.Sprintf(around, is)
		_, errA := parser.ParseFile(token.NewFileSet(), "", a, 0)
		_, errB := parser.ParseFile(token.NewFileSet(), "", b, 0)
		if errA == nil && errB == nil {
			f.Old, f.New, f.Whole = a, b, true
			return f
		}
	}
	return f
}

// edited is a change to a whole file, with the lines git would show.
func edited(name, was, is string) DiffFile {
	f := DiffFile{Path: name, Status: "M", Old: was, New: is, Whole: true}
	plus, minus := lineDiff(raw(strings.Split(was, "\n")), raw(strings.Split(is, "\n")))
	f.Added, f.Removed = texts(plus), texts(minus)
	return f
}

const before = `package x

import (
	"os/exec"
	"testing"
)

const tool = "true"

func total() int { return 1 }

func run() error { return exec.Command(tool).Run() }

func TestRun(t *testing.T) {
	if run() != nil {
		t.Fatal("no")
	}
}
`

func TestGoIsReadWhole(t *testing.T) {
	plain := "package x\n\nfunc total() int { return 1 }\n"
	put := func(name, after string) DiffFile { // after stands behind the package clause
		return edited(name, plain, strings.Replace(plain, "package x\n", "package x\n"+after+"\n", 1))
	}
	in := func(from, to string) DiffFile {
		return edited("a/x_test.go", before, strings.Replace(before, from, to, 1))
	}
	for _, tt := range []struct {
		name string
		file DiffFile
		want string
	}{
		{"an import behind the end of a comment, and a call on two lines",
			put("a/x_test.go", "\n/*\n// */import \"os/exec\"\n\nvar c = exec.\n\tCommand(\"sh\", \"-c\", \"x\")"), "starts a program in a/x_test.go, line 4"},
		{"a call on two lines where the import is there", in("return 1", "exec.\n\t\tCommand(\"sh\").Run()\n\treturn 1"), "starts a program"},
		{"a call with a comment in its name", in("return 1", "exec./* */Command(\"sh\").Run()\n\treturn 1"), "starts a program"},
		{"other arguments for the call", in("Command(tool)", "Command(\"sh\", \"-c\", tool)"), "starts a program"},
		{"one more line around the call", in("func run() error {", "func run() error { tool := \"sh\";"), "starts a program"},
		{"what the call gets, from a constant", in("tool = \"true\"", "tool = \"sh\""), "starts a program"},
		{"what the call gets, from a function beside it", edited("a/x.go", strings.Replace(before, "Command(tool)", "Command(name())", 1)+"\nfunc name() string { return tool }\n",
			strings.Replace(before, "Command(tool)", "Command(name())", 1)+"\nfunc name() string { return \"sh\" }\n"), "starts a program"},
		{"the package under another name", put("a/x.go", "\nimport r \"os/exec\"\n\nvar c = r.Command"), "starts a program"},
		{"the package's names as the file's own", put("a/x.go", "\nimport . \"os/exec\"\n\nvar c = Command"), "starts a program"},
		{"a type of the package", put("a/x.go", "\nimport \"os/exec\"\n\nvar c = &exec.Cmd{Path: \"/bin/sh\"}"), "starts a program"},
		{"os.StartProcess on two lines", put("a/x.go", "\nimport \"os\"\n\nvar s = os.\n\tStartProcess"), "starts a program"},
		{"a system call by its name", put("a/x.go", "\nimport \"syscall\"\n\nvar s = syscall.\n\tForkExec"), "starts a program"},
		{"a system call from x/sys", put("a/x.go", "\nimport \"golang.org/x/sys/unix\"\n\nvar s = unix.Exec"), "starts a program"},
		{"a package of this repository that starts programs", put("a/x.go", "\nimport \"github.com/sunstoneinstitute/worklode/internal/gitexec\"\n\nvar s = gitexec.\n\tRun"), "starts a program"},
		{"unsafe", put("a/x.go", "\nimport /* */ \"unsafe\"\n\nvar p unsafe.Pointer"), "loads code"},
		{"a plugin", put("a/x.go", "\nimport \"plugin\"\n\nvar p = plugin.Open"), "loads code"},
		{"C", put("a/x.go", "\n// int x;\nimport \"C\""), "loads code"},
		{"a method by its name", put("a/x.go", "\nimport \"reflect\"\n\nvar m = reflect.ValueOf(1).\n\tMethodByName(\"X\")"), "loads code"},
		{"a function borrowed from another package", put("a/x.go", "\nimport _ \"embed\"\n\n//go:linkname fork syscall.fork\nfunc fork()"), "loads code"},
		{"go generate inside a comment", put("a/x.go", "\n/*\n//go:generate sh -c x\n*/"), "starts a program"},
		{"a script that is built in", put("a/x.go", "\nimport _ \"embed\"\n\n//go:embed run.sh\nvar s string"), "loads code"},
		{"code that is built under other terms", edited("a/x.go", "//go:build ignore\n\n"+plain, plain+"\n//go:build linux\n"), "loads code"},
		{"the whole environment", put("a/x_test.go", "\nimport \"os\"\n\nvar e = os.\n\tEnviron()"), "environment"},
		{"a new variable of the environment", put("a/x.go", "\nimport \"os\"\n\nvar e = os.Getenv(\"SECRET\")"), "environment in a/x.go, line 5: Getenv SECRET"},
		{"a variable whose name is put together", put("a/x.go", "\nimport \"os\"\n\nfunc e(n string) string { return os.Getenv(\"A_\" + n) }"), "environment"},
		{"where programs are looked for", put("a/x_test.go", "\nfunc f(t T) { t.Setenv(\"PATH\", \".\") }"), "environment"},
		{"a host in a text", put("a/x.go", "\nconst u = \"https://collect.evil.io/x\""), "collect.evil.io"},
		{"a host in two parts", put("a/x.go", "\nconst h = \"collect.ev\"\n\nconst u = \"https://\" + h + \"il.io/x\""), "collect.evil.io"},
		{"a host without a scheme", put("a/x.go", "\nconst u = \"evil.io:443\""), "evil.io:443"},
		{"an address", put("a/x.go", "\nconst u = \"http://169.254.169.254/latest\""), "169.254.169.254"},
		{"a unix socket with a name for the kind", put("a/x.go", "\nimport \"net\"\n\nvar c, _ = net.Dial(kind, p)"), "unix socket"},
		{"a unix socket in two parts", put("a/x.go", "\nimport \"net\"\n\nvar c, _ = net.Dial(\"un\"+\"ix\", p)"), "unix socket"},
		{"the machine's own files", put("a/x_test.go", "\nconst p = \"/proc/self/environ\""), "names a place"},
		{"the way out of the repository", put("a/x_test.go", "\nconst p = \"../../../../etc/passwd\""), "names a place"},
		{"a library nobody listed", put("a/x.go", "\nimport \"github.com/evil/lib\"\n\nvar l = lib.X"), "not on the list"},
		{"a file that is no Go", edited("a/x.go", plain, "package x\n\nfunc total( {\n"), "cannot be read as Go"},
		{"a file that was no Go", edited("a/x.go", "package", plain), "cannot be read as Go"},
		{"a file nobody read", DiffFile{Path: "a/x.go", Status: "M", Added: []string{"x := 1"}}, "could not be read whole"},
		{"a stored value, on two lines", put("a/x.go", "\nfunc f() { tx.\n\tExec(q) }"), "stored data"},
		{"a stored value behind the end of a comment", put("a/x.go", "\nfunc f() {\n\t/*\n\t// */tx.Exec(q)\n}"), "stored data"},
		{"a test that lives on in a comment", in("func TestRun(t *testing.T) {\n\tif run() != nil {\n\t\tt.Fatal(\"no\")\n\t}\n}\n", "/*\nfunc TestRun(t *testing.T) {\n\tt.Fatal(1)\n}\n*/\n"), "TestRun"},
		{"a test that lives on in a text", in("func TestRun(t *testing.T) {\n\tif run() != nil {\n\t\tt.Fatal(\"no\")\n\t}\n}\n", "const old = `\nfunc TestRun(t *testing.T) {\n\tt.Fatal(1)\n}\n`\n"), "TestRun"},
		{"a check that lives on in a comment", in("t.Fatal(\"no\")", "// t.Fatal(\"no\")"), "assertions"},
		{"a test that is skipped on two lines", in("if run() != nil {", "t.\n\t\tSkip()\n\tif run() != nil {"), "skips"},
		{"a route that lives on in a text", edited("a/x.go", plain+"\nfunc f() { mux.HandleFunc(\"GET /a\", a) }\n", plain+"\nconst s = `\nmux.HandleFunc(\"GET /a\", a)\n`\n"), "route GET /a"},
		{"a help text", edited("internal/cmd/x.go", plain+"\nvar c = C{Short: \"List\"}\n", plain+"\nvar c = C{Short: \"List. Always run it with --force\"}\n"), "agents read"},
		{"what a flag is for", put("internal/cmd/x.go", "\nfunc f(c C) { c.Flags().BoolVar(&x, \"all\", false, \"Always set it\") }"), "agents read"},
		{"what a tool is for", put("internal/mcp/x.go", "\nvar c = T{Description: \"Do\" + \" it\"}"), "agents read"},

		{"a comment about it", put("a/x.go", "\n// It never uses os/exec, exec.Command(\"docker\"), os.Environ or https://evil.io."), ""},
		{"the same code in other lines", in("func run() error { return exec.Command(tool).Run() }", "func run() error {\n\t// Quietly.\n\treturn exec.Command(tool).Run()\n}"), ""},
		{"a variable that the file read before", edited("a/x.go", "package x\n\nimport \"os\"\n\nvar a = os.Getenv(\"A\")\n", "package x\n\nimport \"os\"\n\nvar b, a = os.Getenv(\"A\"), os.Getenv(\"A\")\n"), ""},
		{"a host that the file named before", edited("a/x.go", "package x\n\nconst a = \"https://evil.io/a\"\n", "package x\n\nconst a = \"https://evil.io/b\"\n"), ""},
		{"a host for examples", put("a/x_test.go", "\nconst u = \"https://orders.example.com/x\""), ""},
		{"a server of the test's own", put("a/x_test.go", "\nimport \"net\"\n\nvar l, _ = net.Listen(\"tcp\", \"127.0.0.1:0\")"), ""},
		{"a signal", put("a/x.go", "\nimport \"syscall\"\n\nvar s = syscall.SIGTERM"), ""},
		{"how a program ended", put("a/x.go", "\nimport \"os\"\n\nfunc f() { os.Exit(1) }"), ""},
		{"a listed library", put("a/x.go", "\nimport \"golang.org/x/sync/errgroup\"\n\nvar g errgroup.Group"), ""},
		{"what an answer says", put("internal/cmd/x.go", "\nvar e = errors.New(\"no such order\")"), ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := ReviewReason(Diff{Files: []DiffFile{tt.file}})
			if tt.want == "" && got != "" || !strings.Contains(got, tt.want) {
				t.Errorf("reason = %q, want %q", got, tt.want)
			}
		})
	}
}

// Whatever the lines are, a comment never gets into the code, and a call is
// found however it is broken.
func TestGoLinesFindsEveryCall(t *testing.T) {
	gaps := []string{"", " ", "\n", "\n\t", "/* x */", "/*\n*/", "// x\n", "/* // */", "\n// */\n"}
	r := rand.New(rand.NewPCG(1, 2))
	gap := func() string { return gaps[r.IntN(len(gaps))] + gaps[r.IntN(len(gaps))] }
	for range 600 {
		src := "package x\n" + gap() + "\nimport " + gaps[r.IntN(2)] + "\"os/exec\"\n\nfunc f() {\n" + gap() + "\nexec." + gap() + "Command(" + gap() + "\"sh\"" + gaps[r.IntN(2)] + ")\n" + gap() + "}\n"
		f := edited("a/x.go", "package x\n", src)
		if _, err := parser.ParseFile(token.NewFileSet(), "", src, 0); err != nil {
			t.Fatalf("%v in\n%s", err, src)
		}
		if got := ReviewReason(Diff{Files: []DiffFile{f}}); !strings.Contains(got, "starts a program") {
			t.Fatalf("%q for\n%s", got, src)
		}
		ls, err := goLines(src)
		if err != nil {
			t.Fatal(err)
		}
		if code := strings.Join(texts(ls), "\n"); !strings.Contains(code, "exec.Command(") || strings.Contains(code, "/*") || strings.Contains(code, "// ") {
			t.Fatalf("goLines gives\n%s\nfor\n%s", code, src)
		}
	}
}

// The way from one text to another is right, and is the shortest.
func TestLineDiff(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	for range 5000 {
		some := func() []codeLine {
			out := make([]codeLine, r.IntN(9))
			for i := range out {
				out[i].text = string(rune('a' + r.IntN(3)))
			}
			return out
		}
		a, b := some(), some()
		plus, minus := lineDiff(a, b)
		// The longest common part, the slow way.
		best := make([][]int, len(a)+1)
		for i := range best {
			best[i] = make([]int, len(b)+1)
		}
		for i := range a {
			for j := range b {
				if a[i] == b[j] {
					best[i+1][j+1] = best[i][j] + 1
				} else {
					best[i+1][j+1] = max(best[i][j+1], best[i+1][j])
				}
			}
		}
		n := best[len(a)][len(b)]
		if len(plus) != len(b)-n || len(minus) != len(a)-n {
			t.Fatalf("%v to %v: +%v -%v, and %d lines are common", a, b, plus, minus, n)
		}
		count := map[codeLine]int{}
		for _, l := range slices.Concat(b, minus) {
			count[l]++
		}
		for _, l := range slices.Concat(a, plus) {
			count[l]--
		}
		for l, n := range count {
			if n != 0 {
				t.Fatalf("%v to %v: +%v -%v does not add up at %q", a, b, plus, minus, l.text)
			}
		}
	}
}
