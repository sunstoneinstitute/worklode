package run

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
)

// A task's own checks run where they can do no harm. Once its change is on the
// default branch, everybody's checks run its code, with the rights of the
// machine they run on, and the tests as much as the rest. So a change that
// reaches outside its own process goes to a person, wherever it does so.
var (
	// startsProgram are the signs that a line starts another program.
	startsProgram = patterns(
		// Go.
		`"os/exec"`, `\bexec\.(Command|CommandContext|Cmd)\b`, `\bos\.StartProcess\b`,
		`\b(syscall|unix)\.(Exec|ForkExec|StartProcess|Syscall\w*|RawSyscall\w*|Ptrace\w*|Mount|Chroot|Setns|Unshare)\b`,
		// git runs whatever its settings name.
		`\bgitexec\.\w+\(`, `\bcore\.(sshCommand|hooksPath|fsmonitor|pager|editor)\b`, `\bGIT_(SSH|EXTERNAL_DIFF|PAGER|EDITOR|CONFIG|ASKPASS|PROXY)\w*`,
		// JavaScript.
		`\bchild_process\b`, `\b(execSync|execFile|execFileSync|spawnSync|execa)\(`, `\b(Deno|Bun)\.(run|Command|spawn|\$)`,
		// Python, Ruby, PHP, Java, Rust, C.
		`\bsubprocess\b`, `\bos\.(system|popen|exec[lv]p?e?|spawn\w*|posix_spawn\w*|fork)\b`, `\bpty\.spawn\b`,
		`\b(popen|proc_open|shell_exec|passthru|execvp?e?|posix_spawnp?)\(`, `\bProcessBuilder\b|\bgetRuntime\(\)`, `\bprocess::Command\b`,
		// The database's server.
		`(?i)\b(from|to)\s+program\s+['$]`,
	)
	// opensSocket are the signs of a unix socket, the way to a service that
	// takes everybody on its machine for a friend.
	opensSocket = patterns(
		"[\"'`]unix(gram|packet)?[\"'`]", `\b(Dial|Listen|Resolve)Unix\w*\b|\bUnix(Addr|Conn|Listener)\b`, `\bAF_UNIX\b`, `\bunix://`, `\bsocketPath\b`,
	)
	// namesDocker are the signs of Docker: who may ask it for a container owns
	// the machine.
	namesDocker = patterns(
		`(?i)\b(docker|containerd|podman|crio|buildkitd)\.sock\b`, `\bDOCKER_\w+|\bCONTAINER_HOST\b`, "[\"'`](docker|podman|nerdctl|kubectl)[\"'`]",
		`\b(docker|podman) (run|exec|build|create|start|cp|load|compose|buildx)\b`, `\btestcontainers\b|\bdocker/docker/client\b`,
	)
	// loadsCode are the signs that a line makes code out of data, or gets it
	// from outside while the program runs.
	loadsCode = patterns(
		// Go.
		`\bplugin\.Open\b|^\s*(\w+\s+)?"plugin"`, `^\s*(import\s+)?"C"`, `^\s*(import\s+)?(\w+\s+)?"unsafe"`, `\b(syscall|unix)\.(Mmap|Mprotect)\b`,
		// JavaScript, and a page that asks for a script.
		`(^|[^.\w])eval\(`, `\bnew Function\(`, `\bimport\(\s*[^"'\s]`, `\bimport\(\s*["'](https?:|data:|blob:|//)`, `\bcreateRequire\b|\brequire\(\s*[^"'\s)]`,
		`\bvm\.(run\w+|Script|compileFunction)\b|\bprocess\.(dlopen|binding)\b`, `\bimportScripts\(|\bserviceWorker\.register\(`,
		`(?i)<script\b[^>]*\bsrc\b|createElement\(\s*["']script["']`,
		// What a program loads before it begins.
		`\b(LD_PRELOAD|LD_LIBRARY_PATH|LD_AUDIT|DYLD_\w+|NODE_OPTIONS|BASH_ENV|PYTHONSTARTUP|PYTHONPATH)\b`,
	)
	// loadsPython are more of them, words that mean nothing much elsewhere.
	loadsPython = patterns(`(^|[^.\w])(exec|compile|__import__)\(`, `\b(importlib|ctypes|cffi|runpy|marshal|pickle)\b`)
	// Go takes orders in comments.
	reGenerate  = regexp.MustCompile(`^\s*//go:generate\b`)
	reDirective = regexp.MustCompile(`^\s*//go:(linkname|cgo_\w+)\b|^\s*(//\s*)?#cgo\b`)
)

// runsCode finds a change that starts a program, opens a unix socket, reaches
// for Docker or loads code at run time, in tests too.
//
// It reads added lines and nothing around them. So it cannot see a call to the
// program's own function that does one of these, other arguments for a call
// that is there already, or a name that is put together. It also says nothing
// about the files a test writes or the hosts it talks to.
func (p Policy) runsCode(d Diff) string {
	for _, f := range d.Files {
		if document(f.Path) || p.generated(f, d) {
			continue
		}
		for _, l := range f.Added {
			comment := isComment(f.Path, l)
			does := ""
			switch {
			case reGenerate.MatchString(l), !comment && anyMatch(startsProgram, l):
				does = "starts a program"
			case reDirective.MatchString(l), !comment && (anyMatch(loadsCode, l) || isPython(f.Path) && anyMatch(loadsPython, l)):
				does = "loads code when it runs, or goes around the language's own limits,"
			case comment:
			case anyMatch(namesDocker, l):
				does = "reaches for Docker"
			case anyMatch(opensSocket, l):
				does = "opens a unix socket"
			}
			if does != "" {
				return fmt.Sprintf("It %s in %s.", does, f.Path)
			}
		}
	}
	return ""
}

// isPython is whether a file may hold Python: a program without an ending may.
func isPython(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".py", ".pyi", ".pyw", ".ipynb", "":
		return true
	}
	return false
}

var (
	// reLeading is a comment that ends on its line, with code perhaps after it.
	reLeading = regexp.MustCompile(`^\s*(/\*.*?\*/|<!--.*?-->)`)
	// reTextEnds are the signs that a line may stand in a text, and that code
	// or a tag begins in it.
	reTextEnds = regexp.MustCompile("[{<`]|\"\"\"|'''")
	// Some languages go on with code after these.
	reNewline = regexp.MustCompile("[\r\u2028\u2029]")
)

// isComment is whether a line is nothing but a comment, as far as the line alone
// can show it. One in the middle of a longer comment does not, and neither does
// one that may stand in a text and end it; those count as code.
func isComment(name, l string) bool {
	slashes, hash, dashes, tags := false, false, false, false
	switch strings.ToLower(path.Ext(name)) {
	case ".go":
		slashes, dashes = true, true // SQL stands in it, over many lines
	case ".templ":
		slashes, dashes, tags = true, true, true
	case ".ts", ".tsx", ".js", ".jsx", ".mjs", ".cjs", ".css", ".scss", ".rs", ".java", ".kt", ".swift", ".cs", ".proto":
		slashes = true
	case ".vue", ".svelte":
		slashes, tags = true, true
	case ".html", ".xml", ".svg":
		tags = true
	case ".py", ".rb", ".yaml", ".yml", ".toml", ".tf":
		hash = true
	case ".sql", ".lua":
		dashes = true
	}
	if reNewline.MatchString(strings.TrimRight(l, "\r")) || reTextEnds.MatchString(strings.ReplaceAll(l, "<!--", "")) {
		return false
	}
	for {
		m := reLeading.FindString(l)
		if m == "" || strings.Contains(m, "/*") && !slashes || strings.Contains(m, "<!--") && !tags {
			break
		}
		l = l[len(m):]
		if strings.TrimSpace(l) == "" {
			return true
		}
	}
	l = strings.TrimSpace(l)
	return slashes && (strings.HasPrefix(l, "//") || strings.HasPrefix(l, "/*") && !strings.Contains(l, "*/")) ||
		hash && strings.HasPrefix(l, "#") || dashes && strings.HasPrefix(l, "--") || tags && strings.HasPrefix(l, "<!--") && !strings.Contains(l, "-->")
}

// codeLines leaves the comments out.
func codeLines(name string, lines []string) []string {
	return slices.DeleteFunc(slices.Clone(lines), func(l string) bool { return isComment(name, l) })
}
