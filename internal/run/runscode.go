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
		`\bgitexec\.\w+\(`,
		// git runs whatever its settings name.
		`\bcore\.(sshCommand|hooksPath|fsmonitor|pager|editor)\b`, `\bGIT_(SSH|EXTERNAL_DIFF|PAGER|EDITOR|CONFIG|ASKPASS|PROXY)\w*`,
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
		// JavaScript, and a page that asks for a script.
		`(^|[^.\w])eval\(`, `\bnew Function\(`, `\bimport\(\s*[^"'\s]`, `\bimport\(\s*["'](https?:|data:|blob:|//)`, `\bcreateRequire\b|\brequire\(\s*[^"'\s)]`,
		`\bvm\.(run\w+|Script|compileFunction)\b|\bprocess\.(dlopen|binding)\b`, `\bimportScripts\(|\bserviceWorker\.register\(`,
		`(?i)<script\b|createElement\(\s*["']script["']|\bjavascript:|\son(load|error|click|begin)\s*=\s*["']`,
		// What a program loads before it begins.
		`\b(LD_PRELOAD|LD_LIBRARY_PATH|LD_AUDIT|DYLD_\w+|NODE_OPTIONS|BASH_ENV|PYTHONSTARTUP|PYTHONPATH)\b`,
	)
	// loadsGo are the signs of it in Go inside another file, such as a page.
	loadsGo = patterns(`\bplugin\.Open\b|^\s*(import\s+)?(\w+\s+)?"(plugin|C|unsafe)"|^\s*//go:|^\s*(//\s*)?#cgo\b`)
	// loadsPython are more of them, words that mean nothing much elsewhere.
	loadsPython = patterns(`(^|[^.\w])(exec|compile|__import__)\(`, `\b(importlib|ctypes|cffi|runpy|marshal|pickle)\b`)
	// hidesLetters are letters that are not written as they are, where a page, a
	// style sheet or data can do that.
	hidesLetters = patterns(`(?i)&#(x0*[2-7][0-9a-f]|0*(3[2-9]|[4-9][0-9]|1[01][0-9]|12[0-6]))\b`, `\\u00[2-7][0-9a-fA-F]|\\0{0,4}[4-7][0-9a-fA-F]\s`)
	// textStarts are the signs in a text of a program that something else will
	// start one because of it: git, or the database's server.
	textStarts = patterns(
		`(?i)\b(sshCommand|hooksPath|fsmonitor|askpass|gitproxy|textconv)\b|\bcore\.(pager|editor)\b|\b(credential\.\S*helper|(diff|merge|filter|difftool|mergetool)\.\S+\.(command|driver|textconv|clean|smudge|process|cmd))\b|\balias\.\w+=!|\bext::`,
		`^"(--(exec|extcmd|upload-pack|receive-pack|open-files-in-pager)(=|"$)|(foreach|bisect|filter-branch)"$)`,
		`\bGIT_(SSH|EXTERNAL_DIFF|PAGER|EDITOR|SEQUENCE_EDITOR|CONFIG|ASKPASS|PROXY|EXEC_PATH|TEMPLATE_DIR)\w*`,
		`(?i)\b(from|to)\s+program\s+['$]`,
	)
	// namesPath are places outside a repository.
	namesPath = patterns("^\"(/(etc|proc|sys|root|home|usr|bin|sbin|opt|run|var|dev|Users)(/|\"$)|~/)", `\.\./(etc|proc|sys|root|home|var|run)/`, `/proc/|/etc/(passwd|shadow|hosts|environment)\b`,
		`(^|["/~])\.(ssh|aws|netrc|npmrc|docker|kube|gnupg|bashrc|bash_profile|profile|zshrc)\b|\.git/(hooks|config)\b`)
	// namesEnv are the variables that other programs and the CI host live by.
	namesEnv = patterns(`^"(PATH|HOME|SHELL|EDITOR|PAGER|BROWSER|GOFLAGS|GOPROXY|GOTOOLCHAIN|GOENV|GOPATH|GOROOT|(SSH|GITHUB|GH|ACTIONS|RUNNER|AWS|GOOGLE|ANTHROPIC|OPENAI|CLAUDE)_\w+)"$`, `\$\{?(GITHUB|ACTIONS|RUNNER|AWS)_\w+`)
	// namesHost is a URL and its host, and quotesHost a text that is nothing
	// but a host. Many names of files end like a country, so only the usual
	// endings count there.
	namesHost  = patterns("(?i)\\b(?:https?|wss?|s?ftp|ssh|git|tcp|udp|postgres(?:ql)?|redis|amqp|nats|smtp|ldap)s?:\\\\?/\\\\?/(?:[^\\s/@\"'`<>]*@)?(\\[[0-9a-f:]+\\]|[a-z0-9_%-][a-z0-9._%-]*)(:\\d+)?")
	quotesHost = patterns("(?i)[\"'`](?:\\\\?/\\\\?/)?((?:[a-z0-9-]+\\.)+(?:com|org|net|io|dev|app|ai|cloud|co|eu|uk|de|no|info|xyz|me|site|online|tech|internal|local|cluster|svc|ru|cn|sh|gg|to|cc|ws|link|page|run))(:\\d+)?(?:[/?#][^\"'`\\s]*)?[\"'`]", `\b((?:\d{1,3}\.){3}\d{1,3})(:\d+)?\b`)
	// leadsNowhere are hosts that are kept for examples, stand for this very
	// machine on a port that the system picks, or are the name of a format.
	leadsNowhere = patterns(`^(.+\.)?example(\.(com|org|net|edu))?(:\d+)?$`, `\.(test|invalid)(:\d+)?$`, `^[a-z](:\d+)?$`, `^(localhost|127\.0\.0\.1|\[::1\]|0\.0\.0\.0)(:0)?$`,
		`^(www\.)?(w3\.org|schemas\.microsoft\.com|json-schema\.org|purl\.org|xmlns\.com|schema\.org)$`)
)

// runsCode finds a change that starts a program, opens a unix socket, reaches
// for Docker, loads code at run time, reads the environment, or names a new
// host or a place outside the repository, in tests too.
//
// A Go file is read whole, before and after. JavaScript and TypeScript are read
// whole too, but only as words. Of a page, a style sheet or data it reads the
// added lines, and a program in any other language goes to a person.
//
// So it cannot see:
//   - a name that the program puts together while it runs, such as a host out
//     of a list of letters;
//   - other arguments for a function of the same package that starts something
//     with them, when that function stands in another file;
//   - what a library that is on the list does with what it is given.
func (p Policy) runsCode(fs []changed) string {
	for _, f := range fs {
		var r reach
		where := f.Path
		switch {
		case document(f.Path), f.Status == "D":
			continue
		case f.is != nil:
			r = f.does
			where = fmt.Sprintf("%s, line %d", f.Path, f.line)
		case p.generated(f, fs):
		case isScript(f.Path) && f.Whole:
			r = more(p.jsReach(f.Old), p.jsReach(f.New))
		default:
			r = lineReach(f)
		}
		if r.does != "" {
			return fmt.Sprintf("It %s in %s: %s.", r.does, where, cut(oneLine(r.what), 100))
		}
	}
	return ""
}

// kindUnknown finds a program in a language that the rules above cannot read.
func (p Policy) kindUnknown(fs []changed) string {
	for _, f := range fs {
		if document(f.Path) || picture(f.Path) || matchAny(p.Records, f.Path) || p.generated(f, fs) || len(f.Added) == 0 {
			continue
		}
		switch strings.ToLower(path.Ext(f.Path)) {
		case ".go", ".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx", ".mts", ".cts":
		case ".css", ".scss", ".html", ".svg", ".json", ".yaml", ".yml", ".toml", ".xml", ".csv", ".tmpl", ".golden", ".ttl", ".snap": // no program
		case ".templ":
			code := strings.TrimSuffix(f.Path, ".templ") + "_templ.go"
			if !slices.ContainsFunc(fs, func(g changed) bool { return g.Path == code && g.is != nil }) {
				return fmt.Sprintf("It changes %s without %s, the code that is made from it and that the rules can read.", f.Path, path.Base(code))
			}
		default:
			return fmt.Sprintf("It changes %s, and the rules cannot tell what a file of this kind does.", f.Path)
		}
	}
	return ""
}

// more returns the gravest thing that a file does more often than before.
func more(was, is map[reach]int) reach {
	var first reach
	for r, n := range is {
		if n > was[r] && (was[r] == 0 || r.does != doesHost && r.does != doesImport) && (first.does == "" || r.compare(0, first, 0) < 0) {
			first = r
		}
	}
	return first
}

// lineReach looks at the added lines of a file that is no Go or JavaScript, or
// that could not be read whole. A comment counts as code.
func lineReach(f changed) reach {
	named := map[string]bool{}
	for _, l := range f.minus {
		for _, h := range hosts(l.text) {
			named[h] = true
		}
	}
	for _, l := range f.plus {
		for _, set := range []struct {
			does string
			res  []*regexp.Regexp
		}{{doesStart, startsProgram}, {doesLoad, loadsCode}, {doesLoad, loadsGo}, {doesLoad, hidesLetters}, {doesDocker, namesDocker}, {doesSocket, opensSocket}} {
			if anyMatch(set.res, l.text) {
				return reach{set.does, l.text}
			}
		}
		if isPython(f.Path) && anyMatch(loadsPython, l.text) {
			return reach{doesLoad, l.text}
		}
		for _, h := range hosts(l.text) {
			if !named[h] {
				return reach{doesHost, h}
			}
		}
	}
	return reach{}
}

// textReach finds the signs in one text of a program.
func textReach(s string) []reach {
	var out []reach
	quoted := `"` + s + `"` // some patterns look for a whole text by its quotes
	for _, set := range []struct {
		does string
		res  []*regexp.Regexp
	}{{doesStart, textStarts}, {doesDocker, namesDocker}, {doesSocket, opensSocket}, {doesLoad, loadsCode}, {doesPath, namesPath}, {doesEnv, namesEnv}} {
		for _, re := range set.res {
			for _, m := range re.FindAllString(quoted, -1) {
				out = append(out, reach{set.does, strings.Trim(m, "\"' ")})
			}
		}
	}
	for _, h := range hosts(quoted) {
		out = append(out, reach{doesHost, h})
	}
	return out
}

// hosts are the hosts a piece of a file names, but for those that lead nowhere.
func hosts(s string) []string {
	var out []string
	for _, res := range [][]*regexp.Regexp{namesHost, quotesHost} {
		for _, re := range res {
			for _, m := range re.FindAllStringSubmatch(s, -1) {
				if h := strings.ToLower(m[1] + m[2]); !anyMatch(leadsNowhere, h) && !slices.Contains(out, h) {
					out = append(out, h)
				}
			}
		}
	}
	return out
}

// isPython is whether a file may hold Python: a program without an ending may.
func isPython(name string) bool {
	switch strings.ToLower(path.Ext(name)) {
	case ".py", ".pyi", ".pyw", ".ipynb", "":
		return true
	}
	return false
}
