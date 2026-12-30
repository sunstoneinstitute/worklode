package run

import (
	"path"
	"regexp"
	"slices"
	"strings"
)

// This file reads the log of a failed job. A log is mostly noise: a package
// that fails prints the output of its passing tests too, and that output is
// full of refused connections and timeouts the tests caused on purpose. So
// readFailures finds the lines that say what failed, and Classify looks at
// those lines only. A word that means trouble somewhere else in the log means
// nothing.

// failure is one thing a log says went wrong.
type failure struct {
	kind failureKind
	name string // the failing test, empty for the other kinds
	pkg  string // the Go package it is in, when the log says
	// files are the files it names, as the log writes them.
	files []string
	// lines are what the log says about it, the message first. A named test
	// may have none.
	lines []string
}

// first is the failure's message, empty when the log gives none.
func (f failure) first() string {
	if len(f.lines) == 0 {
		return ""
	}
	return f.lines[0]
}

type failureKind string

const (
	failTest  failureKind = "test"  // a named test failed, or a test program died
	failCode  failureKind = "code"  // a compiler, vet or a linter points at a line
	failGate  failureKind = "gate"  // the spec gate refused the change
	failOther failureKind = "other" // nothing above; the last lines of the step
)

const (
	maxLogBytes      = 1 << 20 // the end of a longer log is enough
	maxFailures      = 200
	maxFailureLines  = 40
	lastLinesOfAStep = 15
)

var (
	reStamp = regexp.MustCompile(`^\x{FEFF}?\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?Z ?`)
	reANSI  = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)
	reBuild = regexp.MustCompile(`^(#\d+ )?(\d+\.\d{3} )?`)
	// reAppLog is a line a program under test logged. "ERROR:" with a colon is
	// how docker and others say what stopped them.
	reAppLog = regexp.MustCompile(`^(\d{4}/\d\d/\d\d \d\d:\d\d:\d\d |\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d|(TRACE|DEBUG|INFO|WARN|WARNING)[ :\[]|ERROR[ \[]|(time|level|ts)=|\{")`)
	// reRetry is trouble something already recovered from, or is about to.
	reRetry = regexp.MustCompile(`(?i)\b(will retry|retrying|retry in|attempt \d+ (of|/) ?\d+|\d+ retries left)\b`)

	reGoFail    = regexp.MustCompile(`^(\s*)--- FAIL: (\S+)`)
	reGoMark    = regexp.MustCompile(`^\s*(--- |=== )`)
	reGoLog     = regexp.MustCompile(`^\s*[\w.-]+\.go:\d+: `)
	reGoPackage = regexp.MustCompile(`^(ok  |FAIL|\?   |---)\t(\S+)(?:\t(.*))?$`)
	reGoPanic   = regexp.MustCompile(`^(panic: |fatal error: |SIG[A-Z]+: )`)
	reGoRunning = regexp.MustCompile(`^\t(Test\w*(?:/\S+)?) \(`)
	reGoFrame   = regexp.MustCompile(`^\t(/\S+\.go):\d+`)
	reOtherTest = []*regexp.Regexp{
		regexp.MustCompile(`^\s*FAIL\s+(\S+\.(?:test|spec)\.\w+(?: > .+)?)$`),              // vitest, jest
		regexp.MustCompile(`^FAILED (\S+\.py\S*)`),                                         // pytest
		regexp.MustCompile(`^(?:FAIL|ERROR): (\w+ \([\w.]+\))`),                            // unittest
		regexp.MustCompile(`^test (\S+) \.\.\. FAILED`),                                    // cargo
		regexp.MustCompile(`^not ok \d+ (?:- )?(.+)$`),                                     // TAP
		regexp.MustCompile(`^\s+\d+\) (?:\[\S+\] › )?(\S+\.(?:test|spec)\.\w+:\d+.*)$`),    // playwright
		regexp.MustCompile(`^\s*✖ (.+ \(\d+(?:\.\d+)?ms\))$`),                              // node --test
		regexp.MustCompile(`^\s*● (.+ › .+)$`),                                             // jest
		regexp.MustCompile(`^\S+ > (\S+) FAILED$`),                                         // gradle
		regexp.MustCompile(`^(?:\[ERROR\] )?Tests run: \d+, Failures: [1-9]\d*.*\s(\S+)$`), // maven
	}

	reCode = regexp.MustCompile(`^(?:vet: |[Ee]rror: )?((?:[\w@~+.-]*/)*[\w@+.-]+\.(?:go|templ|tsx?|jsx?|mjs|cjs|vue|py|rs|java|kt|swift|cc?|cpp|hh?|hpp|cs|rb|php|s?css|sql|sh|ya?ml|json|toml|proto|md|ttl))(?::\d+(?::\d+)?:?|\(\d+,\d+\):)\s+(.*)$`)
	// reSetup is Go's word that a package did not get as far as running.
	reSetup = regexp.MustCompile(`^\[(build|setup) failed\]`)

	reGate = regexp.MustCompile(`^gate: (.*)$`)

	// rePath finds the files a line of text names.
	rePath = regexp.MustCompile(`(?:[\w@+.-]+/)*[\w@+-][\w@+.-]*\.[A-Za-z]\w{0,9}\b`)

	// reJobResult is a line of a job that only sums up the others.
	reJobResult = regexp.MustCompile(`^[\w. /-]+: "?(success|skipped|failure|cancelled)"?$`)
)

// stepLines returns the lines of the step that failed, without the runner's
// own decoration. A log that has none of it comes back whole.
func stepLines(log string) []string {
	if len(log) > maxLogBytes {
		log = log[len(log)-maxLogBytes:]
	}
	raw := strings.Split(log, "\n")
	for i, l := range raw {
		raw[i] = reStamp.ReplaceAllString(strings.TrimSuffix(l, "\r"), "")
	}
	raw = failedStep(raw)

	lines := make([]string, 0, len(raw))
	inHeader := false
	for _, l := range raw {
		// The runner prints the step's script before running it, in colour.
		if strings.HasPrefix(l, "\x1b[36;1m") {
			continue
		}
		l = reANSI.ReplaceAllString(l, "")
		switch {
		case strings.HasPrefix(l, "##[group]Run "):
			inHeader = true
			continue
		case strings.HasPrefix(l, "##[endgroup]"):
			inHeader = false
			continue
		case strings.HasPrefix(l, "##[group]"), strings.HasPrefix(l, "##[warning]"),
			strings.HasPrefix(l, "[command]"), inHeader:
			continue
		}
		l = strings.TrimPrefix(l, "##[error]")
		if m := reBuild.FindString(l); m != "" {
			l = l[len(m):]
		}
		lines = append(lines, strings.ToValidUTF8(l, "?"))
	}
	return lines
}

// failedStep cuts a job's log down to the first step that ended in an error.
func failedStep(raw []string) []string {
	first := slices.IndexFunc(raw, func(l string) bool { return strings.HasPrefix(l, "##[error]") })
	if first < 0 {
		return raw
	}
	start := 0
	for i := first; i >= 0; i-- {
		if strings.HasPrefix(raw[i], "##[group]Run ") {
			start = i
			break
		}
	}
	end := len(raw)
	for i := first; i < len(raw); i++ {
		if strings.HasPrefix(raw[i], "##[error]Process completed with exit code") {
			end = i
			break
		}
		if strings.HasPrefix(raw[i], "Post job cleanup.") || i > first && strings.HasPrefix(raw[i], "##[group]Run ") {
			end = i
			break
		}
	}
	return raw[start:end]
}

// readFailures returns what a log says went wrong. It falls back to the last
// lines of the failed step, and returns nothing only for a log without text.
func readFailures(log string) []failure {
	lines := stepLines(log)
	fs := goTestFailures(lines)
	fs = append(fs, otherTestFailures(lines)...)
	fs = append(fs, codeFailures(lines)...)
	fs = append(fs, gateFailures(lines)...)
	if len(fs) == 0 {
		fs = lastLines(lines)
	}
	if len(fs) > maxFailures {
		fs = fs[:maxFailures]
	}
	return fs
}

// goTestFailures reads the output of go test, with or without -v.
func goTestFailures(lines []string) []failure {
	var fs []failure
	var pending []string // with -v, a test's log lines come before its FAIL line
	firstOfPackage := 0
	for i := 0; i < len(lines) && len(fs) < maxFailures; i++ {
		l := lines[i]
		if m := reGoFail.FindStringSubmatch(l); m != nil {
			f := failure{kind: failTest, name: m[2], lines: pending}
			pending = nil
			for j := i + 1; j < len(lines) && len(f.lines) < maxFailureLines; j++ {
				next := lines[j]
				if reGoMark.MatchString(next) || !indented(next) && !reGoLog.MatchString(next) {
					break
				}
				f.lines = append(f.lines, strings.TrimSpace(next))
				i = j
			}
			f.files = filesIn(f.lines)
			fs = append(fs, f)
			continue
		}
		if reGoPanic.MatchString(l) {
			died := goPanic(lines[i:])
			if n := len(fs); n > firstOfPackage && len(fs[n-1].lines) == 0 {
				fs[n-1].lines, fs[n-1].files = died.lines, died.files
			} else {
				fs = append(fs, died)
			}
			// The rest of the package's output is the stack.
			for i+1 < len(lines) && !reGoPackage.MatchString(lines[i+1]) {
				i++
			}
			continue
		}
		if m := reGoPackage.FindStringSubmatch(l); m != nil {
			for k := firstOfPackage; k < len(fs); k++ {
				fs[k].pkg = m[2]
			}
			if m[1] == "FAIL" && len(fs) == firstOfPackage && !reSetup.MatchString(m[3]) {
				// It failed without naming a test: TestMain, os.Exit, a killed
				// process, or a log cut off above.
				f := failure{kind: failTest, pkg: m[2], lines: []string{"it failed without saying why"}}
				if last := lastLines(lines[:i]); len(last) > 0 {
					f.lines = last[0].lines
				}
				fs = append(fs, f)
			}
			firstOfPackage = len(fs)
			pending = nil
			continue
		}
		switch {
		case strings.HasPrefix(l, "=== RUN") || strings.HasPrefix(l, "--- "):
			pending = nil
		case indented(l) && reGoLog.MatchString(l) && len(pending) < maxFailureLines:
			pending = append(pending, strings.TrimSpace(l))
		}
	}
	return withoutParents(fs)
}

// goPanic reads a Go program's last words. lines starts at the panic.
func goPanic(lines []string) failure {
	f := failure{kind: failTest, lines: []string{strings.TrimSpace(lines[0])}}
	for _, l := range lines[1:min(len(lines), 200)] {
		if reGoPackage.MatchString(l) {
			break
		}
		if m := reGoRunning.FindStringSubmatch(l); m != nil && f.name == "" {
			f.name = m[1]
		}
		if m := reGoFrame.FindStringSubmatch(l); m != nil && len(f.files) < maxFailureLines &&
			!strings.Contains(m[1], "/pkg/mod/") && !strings.Contains(m[1], "/go/src/") {
			f.files = append(f.files, m[1])
		}
	}
	return f
}

// withoutParents drops a test that failed only because a subtest did.
func withoutParents(fs []failure) []failure {
	return slices.DeleteFunc(fs, func(p failure) bool {
		return len(p.lines) == 0 && p.name != "" && slices.ContainsFunc(fs, func(c failure) bool {
			return strings.HasPrefix(c.name, p.name+"/")
		})
	})
}

// otherTestFailures reads the summaries of the other test programs.
func otherTestFailures(lines []string) []failure {
	var fs []failure
	seen := map[string]bool{}
	for i, l := range lines {
		for _, re := range reOtherTest {
			m := re.FindStringSubmatch(l)
			if m == nil || seen[m[1]] || len(fs) >= maxFailures {
				continue
			}
			seen[m[1]] = true
			f := failure{kind: failTest, name: strings.TrimSpace(m[1]), lines: []string{strings.TrimSpace(l)}}
			for _, next := range lines[i+1 : min(len(lines), i+8)] {
				if next = strings.TrimSpace(next); next != "" {
					f.lines = append(f.lines, next)
				}
			}
			f.files = filesIn(f.lines)
			fs = append(fs, f)
		}
	}
	return fs
}

// codeFailures reads compilers, vet and linters: a place in a file, then what
// is wrong there.
func codeFailures(lines []string) []failure {
	var fs []failure
	seen := map[string]bool{}
	for _, l := range lines {
		m := reCode.FindStringSubmatch(l)
		if m == nil || len(fs) >= maxFailures {
			continue
		}
		msg := strings.TrimLeft(m[2], "- ")
		low := strings.ToLower(msg)
		if msg == "" || low == "too many errors" || strings.HasPrefix(low, "warning") ||
			strings.HasPrefix(low, "note:") || strings.HasPrefix(low, "info") || seen[m[1]+msg] {
			continue
		}
		seen[m[1]+msg] = true
		fs = append(fs, failure{kind: failCode, files: []string{m[1]}, lines: []string{msg}})
	}
	return fs
}

// gateFailures reads the spec gate's refusal. A gate that failed to run git is
// not a refusal.
func gateFailures(lines []string) []failure {
	for i, l := range lines {
		m := reGate.FindStringSubmatch(l)
		if m == nil || strings.HasPrefix(m[1], "git ") {
			continue
		}
		f := failure{kind: failGate, lines: []string{m[1]}}
		for _, next := range lines[i+1:] {
			if !indented(next) || len(f.lines) >= maxFailureLines {
				break
			}
			f.lines = append(f.lines, strings.TrimSpace(next))
		}
		return []failure{f}
	}
	return nil
}

// lastLines is the end of a step whose output has no shape this file knows.
func lastLines(lines []string) []failure {
	f := failure{kind: failOther}
	for i := len(lines) - 1; i >= 0 && len(f.lines) < lastLinesOfAStep; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" || reAppLog.MatchString(l) || reRetry.MatchString(l) || closing(l) {
			continue
		}
		f.lines = append(f.lines, l)
	}
	if len(f.lines) == 0 {
		return nil
	}
	slices.Reverse(f.lines)
	f.files = filesIn(f.lines)
	return []failure{f}
}

// closing is whether a line only repeats that the command above it failed.
func closing(l string) bool {
	return strings.HasPrefix(l, "make: ***") || strings.HasPrefix(l, "make[") || l == "FAIL" ||
		strings.HasPrefix(l, "Process completed with exit code") ||
		strings.Contains(l, "ELIFECYCLE") || strings.HasPrefix(l, "exit status ") ||
		strings.Trim(l, "-=_*") == ""
}

func indented(l string) bool {
	return strings.HasPrefix(l, "\t") || strings.HasPrefix(l, "  ")
}

func filesIn(lines []string) []string {
	var files []string
	for _, l := range lines {
		for _, f := range rePath.FindAllString(l, 20) {
			if !slices.Contains(files, f) && len(files) < maxFailureLines {
				files = append(files, f)
			}
		}
	}
	return files
}

// touches reports whether the failure names a file of the change. A log
// writes a path from wherever the tool ran, so either path may be the longer
// one. A bare name counts only next to the package it is in.
func (f failure) touches(d Diff) bool {
	for _, named := range f.files {
		named = path.Clean(strings.TrimPrefix(named, "./"))
		bare := !strings.Contains(named, "/")
		if bare && f.pkg != "" {
			named = strings.TrimSuffix(f.pkg, "_test") + "/" + named
			bare = false
		}
		for _, file := range d.Files {
			for _, changed := range []string{file.Path, file.OldPath} {
				switch {
				case changed == "":
				case changed == named:
					return true
				case bare:
				case strings.HasSuffix(changed, "/"+named):
					return true
				case strings.HasSuffix(named, "/"+changed) && (strings.Contains(changed, "/") || inRootPackage(named)):
					return true
				}
			}
		}
	}
	return false
}

// inRootPackage is whether a file named by its import path sits at the root of
// a module like github.com/owner/repo.
func inRootPackage(named string) bool { return strings.Count(named, "/") <= 3 }
