package run

import (
	"fmt"
	"hash/fnv"
	"regexp"
	"slices"
	"strings"
)

// VerdictKind says whose fault a failed check is.
type VerdictKind string

const (
	// VerdictInfrastructure is trouble with the runner, the network, a
	// registry, the disk or the database. The job is repeated after a pause.
	VerdictInfrastructure VerdictKind = "infrastructure"
	// VerdictFlaky is a check that passes and fails on the same commit.
	VerdictFlaky VerdictKind = "flaky"
	// VerdictShared is a failure that is not this change's own, because others
	// or the default branch have it too. No agent is started for it.
	VerdictShared VerdictKind = "shared"
	// VerdictReal is the change's own fault. An agent repairs it.
	VerdictReal VerdictKind = "real"
	// VerdictUndecided needs one repeat on the same commit to tell.
	VerdictUndecided VerdictKind = "undecided"
)

// Verdict is what Classify says about one failed check.
type Verdict struct {
	Kind VerdictKind
	// Signature is the same for the same failure, whatever the time, the
	// machine or the change. It is empty when the check only reports that
	// another job failed.
	Signature string
	Reason    string // one line for a person
	// Own is whether the log names a failure in files the change touches.
	Own bool
}

// Seen is what is known about a failure beyond its own log and the change.
type Seen struct {
	OnMain    bool // the default branch fails with the same signature
	Elsewhere bool // another change failed with the same signature
	// PassesElsewhere is whether the same check passed on another change while
	// it kept failing on this one.
	PassesElsewhere bool
	// Repeated is whether this failure was repeated already for this change,
	// on this commit or an earlier one.
	Repeated bool
	// New is whether the earlier runs on this commit failed for another reason.
	New bool
}

// Repeats after which a failure that stays with one change stops being
// excused.
const (
	maxInfraRepeats  = 3 // after 1, 5 and 15 minutes
	maxFlakyRepeats  = 3
	maxSharedRepeats = 2
)

// maxAggregateLog is longer than any job log that only sums up the others.
const maxAggregateLog = 100_000

// Classify says whether a failed check is the change's fault. It returns the
// zero Verdict for a check that has not failed.
//
// A wrong "flaky" or "undecided" costs one check run: the repeat fails again
// and is then real. A wrong "real" costs an agent, and may end in a harmful
// change. So a first failure is real only when the log names a file the change
// touches, and after the repeat every doubt means real.
//
// In order, the first that holds:
//
//	it only reports another job          undecided, then real, without a signature
//	the default branch has it too        shared
//	infrastructure, others have it       shared
//	infrastructure, third repeat failed
//	  while others pass the same check   real
//	infrastructure                       infrastructure
//	it passed before on this commit      flaky, up to three times
//	the spec gate refused the change     real
//	the log names a touched file         real
//	another change has it too            shared, until its second repeat fails
//	                                     while others pass the same check
//	it failed again on the repeat        real
//	anything else                        undecided
func Classify(check Check, change Diff, seen Seen) Verdict {
	if !failed(check) {
		return Verdict{}
	}
	if aggregates(check.Log) {
		v := Verdict{Kind: VerdictUndecided, Reason: oneLine(check.Name + " only reports that another job failed")}
		if check.Attempt > 1 && !seen.New {
			v.Kind = VerdictReal
		}
		return v
	}
	r := read(check)
	v := Verdict{Signature: r.signature}
	repeated := seen.Repeated || check.Attempt > 1 && !seen.New
	say := func(k VerdictKind, format string, args ...any) Verdict {
		v.Kind, v.Reason = k, oneLine(fmt.Sprintf(format, args...))
		return v
	}

	if r.infra != "" {
		switch {
		case seen.OnMain || seen.Elsewhere:
			return say(VerdictShared, "%s, and other changes have it too", r.infra)
		case check.Attempt > maxInfraRepeats && seen.PassesElsewhere:
			return say(VerdictReal, "%s after %d runs, while %s passes for other changes", r.infra, check.Attempt, check.Name)
		}
		return say(VerdictInfrastructure, "%s", r.infra)
	}

	v.Own = slices.ContainsFunc(r.failures, func(f failure) bool { return f.kind == failGate || f.ownedBy(change) })
	switch {
	case seen.OnMain:
		return say(VerdictShared, "the default branch fails the same way: %s", r.what)
	case check.PassedBefore && check.Attempt <= maxFlakyRepeats:
		return say(VerdictFlaky, "it passed before on this same commit: %s", r.what)
	case v.Own && r.failures[0].kind == failGate:
		return say(VerdictReal, "the spec gate refused the change: %s", r.what)
	case v.Own:
		return say(VerdictReal, "it fails in files this change touches: %s", r.what)
	case seen.Elsewhere && (check.Attempt <= maxSharedRepeats || !seen.PassesElsewhere):
		return say(VerdictShared, "another change fails the same way: %s", r.what)
	case repeated:
		return say(VerdictReal, "it failed again on the same commit: %s", r.what)
	}
	return say(VerdictUndecided, "one repeat will tell: %s", r.what)
}

// Signature names a check's failure the way Verdict.Signature does. It is
// empty for a check that did not fail or only reports another job.
func Signature(check Check) string {
	if !failed(check) || aggregates(check.Log) {
		return ""
	}
	return read(check).signature
}

// Excerpt returns the lines of a failed job's log that say what went wrong,
// for a repair agent's prompt: the end of a log is mostly the output of tests
// that passed. It returns at most limit bytes.
func Excerpt(log string, limit int) (text string) {
	defer func() {
		if recover() != nil {
			text = cut(strings.ToValidUTF8(log[max(0, len(log)-limit):], "?"), limit)
		}
	}()
	return excerpt(log, limit)
}

func excerpt(log string, limit int) string {
	var b strings.Builder
	for _, f := range readFailures(log) {
		head := strings.TrimSpace(f.name + " " + f.pkg)
		if f.kind == failCode {
			head = f.files[0]
		}
		if head != "" {
			b.WriteString(head + ":\n")
		}
		for _, l := range f.lines {
			b.WriteString("  " + l + "\n")
		}
		if b.Len() >= limit {
			break
		}
	}
	return cut(b.String(), limit)
}

// failed is whether a check has a conclusion and it is a bad one.
func failed(c Check) bool { return c.Conclusion != "" && !passed(c) }

func passed(c Check) bool {
	switch c.Conclusion {
	case "success", "neutral", "skipped":
		return true
	}
	return false
}

// aggregates is whether a log belongs to a job that only sums up the others:
// the failed step lists job results and nothing else went wrong in it.
func aggregates(log string) bool {
	if len(log) > maxAggregateLog {
		return false
	}
	results, bad := 0, false
	for _, l := range stepLines(log) {
		if m := reJobResult.FindStringSubmatch(l); m != nil {
			results++
			bad = bad || m[1] == "failure" || m[1] == "cancelled"
		} else if reErrorWord.MatchString(l) {
			return false
		}
	}
	return bad && results > 1
}

// reading is one check's failure in short.
type reading struct {
	failures  []failure
	infra     string // why it is the infrastructure's fault, empty when it is not
	what      string // the failure in one line
	signature string
}

// read is readCheck, whatever is in the log. The same log comes back after every
// restart, so a mistake in the reader would stop the runner for good.
func read(c Check) (r reading) {
	defer func() {
		if recover() != nil {
			r = reading{what: "its log cannot be read", signature: "unreadable log " + c.Name}
		}
	}()
	return readCheck(c)
}

func readCheck(c Check) reading {
	switch c.Conclusion {
	case "cancelled", "timed_out", "startup_failure", "stale":
		what := map[string]string{
			"cancelled": "the job was cancelled", "timed_out": "the job ran out of time",
			"startup_failure": "the job did not start", "stale": "GitHub gave the job up",
		}[c.Conclusion]
		return reading{infra: what, what: what, signature: c.Conclusion + " " + c.Name}
	}
	r := reading{failures: readFailures(c.Log)}
	if len(r.failures) == 0 {
		r.what = "there is no log"
		r.signature = "no log " + c.Name
		return r
	}
	if t := infraTrouble(r.failures); t != nil {
		r.infra, r.what = t.what, t.what
		r.signature = "infrastructure: " + t.what
		if t.host != "" {
			r.infra += " (" + t.host + ")"
			r.signature += " " + t.host
		}
		return r
	}
	r.what = r.failures[0].summary()
	if n := len(r.failures); n > 1 {
		r.what += fmt.Sprintf(" (and %d more)", n-1)
	}
	r.signature = sign(r.failures)
	return r
}

func (f failure) summary() string {
	first := f.first()
	switch {
	case f.kind == failOther && len(f.lines) > 0:
		return f.lines[len(f.lines)-1]
	case f.kind == failCode:
		return f.files[0] + ": " + first
	case f.name != "":
		return f.name + ": " + first
	case f.pkg != "":
		return f.pkg + ": " + first
	}
	return first
}

// ownedBy is whether the failure is plainly the change's own: it names a file
// the change touches, or the code does not compile without something the
// change removed, or with a dependency it moved.
func (f failure) ownedBy(d Diff) bool {
	if f.touches(d) {
		return true
	}
	if f.kind != failCode {
		return false
	}
	missing := reIdent.FindAllString(f.first(), 30)
	for _, file := range d.Files {
		if dependencyFile(file.Path) {
			return true
		}
		for _, l := range file.Removed {
			if m := reDeclares.FindStringSubmatch(l); m != nil && slices.Contains(missing, m[1]) {
				return true
			}
		}
	}
	return false
}

var (
	reIdent    = regexp.MustCompile(`[A-Za-z_]\w{2,}`)
	reDeclares = regexp.MustCompile(`^\s*(?:export\s+)?(?:default\s+)?(?:async\s+)?(?:func(?:\s*\([^)]*\))?|type|var|const|let|function|class|interface|enum|def|fn|pub fn)\s+([A-Za-z_]\w*)`)
)

// trouble is one way the infrastructure fails.
type trouble struct {
	what string
	re   *regexp.Regexp
	// host is what it could not reach, filled when it matches.
	host string
	// alone is whether one failing test that reports it is enough. The rest
	// need it from every failing test, and from more than two of them: tests
	// cause such errors on purpose, and so does a change that breaks a server.
	alone bool
}

const networkFailed = "the network failed"

var troubles = []trouble{
	{what: "the runner was shut down", re: regexp.MustCompile(`(?i)runner has received a shutdown signal|lost communication with the server|hosted runner encountered an error|runner (is|went) offline`), alone: true},
	{what: "the job was cancelled", re: regexp.MustCompile(`(?i)the operation was cancell?ed`)},
	{what: "the disk is full", re: regexp.MustCompile(`(?i)no space left on device|ENOSPC|disk quota exceeded`), alone: true},
	{what: "the machine ran out of memory", re: regexp.MustCompile(`(?i)signal: killed|cannot allocate memory|out of memory|oomkilled|exit code:? 137\b|too many open files`), alone: true},
	{what: "docker is not running", re: regexp.MustCompile(`(?i)cannot connect to the docker daemon|error during connect.*docker`), alone: true},
	{what: "the database refused connections", re: regexp.MustCompile(`(?i)(postgres|database|\bdb\b|sql|:\d?543\d\b).*connection refused|connection refused.*(postgres|database|:\d?543\d\b)|the database system is (starting up|shutting down|in recovery)|too many clients already|remaining connection slots|terminating connection due to administrator|could not connect to server`), alone: true},
	{what: "a service container did not start", re: regexp.MustCompile(`(?i)failed to (start|initialize) (service )?container|service container \S+ failed|container \S+ is unhealthy|did not answer a \w+ query`)},
	{what: "a registry refused or limited the request", re: regexp.MustCompile(`(?i)toomanyrequests|429 too many requests|(pull|api) rate limit|ERR_PNPM_(FETCH_[45]\d\d|META_FETCH_FAIL)|npm (ERR!|error) code (E[45]\d\d|ECONN\w+|ETIMEDOUT|EAI_AGAIN)|failed to resolve source metadata|error pulling image|received unexpected http status: 5\d\d`)},
	{what: "a name could not be resolved", re: regexp.MustCompile(`(?i)could not resolve host|temporary failure in name resolution|no such host|EAI_AGAIN|getaddrinfo|server misbehaving`)},
	{what: networkFailed, re: regexp.MustCompile(`(?i)dial tcp|i/o timeout|TLS handshake timeout|connection (timed out|reset by peer|refused)|ECONNRESET|ECONNREFUSED|ETIMEDOUT|network is unreachable|client\.timeout exceeded|unable to access '|remote end hung up|early EOF|RPC failed|requested url returned error: 5\d\d|50[234] (bad gateway|service unavailable|gateway time-?out)`)},
	{what: "the checkout lacks a commit", re: regexp.MustCompile(`(?i)fatal: (invalid symmetric difference|bad object|bad revision|invalid revision range|reference is not a tree|couldn't find remote ref|could not read from remote repository)`)},
	{what: "a tool is missing on the runner", re: regexp.MustCompile(`(?i)\S+: (command )?not found$|executable file not found in \$PATH|unable to locate executable file`)},
	{what: "an action could not be fetched", re: regexp.MustCompile(`(?i)unable to (resolve|download) action|failed to download action|an action could not be found`)},
}

var (
	// reCompares is a test that talks about an error instead of having it.
	reCompares = regexp.MustCompile(`(?i)\b(want(ed)?|got|expect(ed|s)?|should|actual|missing|unexpected|not equal|to (equal|contain|be))\b|!=|==`)
	reHost     = regexp.MustCompile(`(?i)(?:https?://|lookup |host:? |to |tcp )"?((?:[a-z0-9-]+\.)+[a-z]{2,})\b`)
	// reErrorWord is a line that reports a failure in its own words. npm says a
	// few more after the cause.
	reErrorWord = regexp.MustCompile(`(?i)\b(error|failed|failure|fatal|exception|mismatch|stale)\b`)
	reNpmTail   = regexp.MustCompile(`(?i)^npm (error|ERR!)|command failed`)
	reLocal     = regexp.MustCompile(`(?i)\b(127\.0\.0\.1|localhost|\[::1\]|0\.0\.0\.0)\b`)
)

// infraTrouble returns the trouble every one of the failures comes from, or
// nil when one of them has another cause.
func infraTrouble(fs []failure) *trouble {
	var found *trouble
	tests, needMore := 0, false
	for _, f := range fs {
		t := f.trouble()
		if t == nil {
			return nil
		}
		if f.kind == failTest {
			tests++
			needMore = needMore || !t.alone
		}
		if found == nil {
			found = t
		}
	}
	if needMore && tests < 3 {
		return nil
	}
	return found
}

// trouble finds the infrastructure's fault in the lines that say what failed.
func (f failure) trouble() *trouble {
	if f.kind == failGate {
		return nil
	}
	lines := f.lines
	if f.kind == failTest && f.name != "" && len(lines) > 0 {
		// Only the message counts. The lines below it are data.
		lines = lines[:1]
	}
	// The last line says it best: what came before may have been recovered from.
	for _, l := range slices.Backward(lines) {
		if f.kind == failTest && reCompares.MatchString(l) {
			continue
		}
		if t := troubleIn(l); t != nil {
			return t
		}
		if f.kind == failOther && reErrorWord.MatchString(l) && !reNpmTail.MatchString(l) {
			return nil // the step ended on an error of another kind
		}
	}
	return nil
}

func troubleIn(l string) *trouble {
	for _, t := range troubles {
		if !t.re.MatchString(l) {
			continue
		}
		if reLocal.MatchString(l) && t.what == networkFailed {
			continue // a server the job itself started is not the network
		}
		if m := reHost.FindStringSubmatch(l); m != nil {
			t.host = strings.ToLower(m[1])
		}
		return &t
	}
	return nil
}

// sign makes one signature out of what failed: the names, then what the first
// one says. The names alone are not enough, because a test that guards a rule
// of the repository fails for every change that breaks the rule, each in its
// own way.
func sign(fs []failure) string {
	f := firstByName(fs)
	switch f.kind {
	case failTest:
		var names []string
		for _, g := range fs {
			if g.kind == failTest {
				n := g.name
				if n == "" {
					n = shortPackage(g.pkg)
				}
				names = append(names, normalise(n))
			}
		}
		slices.Sort(names)
		names = slices.Compact(names)
		more := ""
		if len(names) > 3 {
			more = fmt.Sprintf(" +%d", len(names)-3)
			names = names[:3]
		}
		s := cut("test "+strings.Join(names, ", ")+more, 200)
		if f.name == "" && !reGoPanic.MatchString(f.first()) {
			return s // the lines are only what stood above
		}
		return s + " " + digest(f.lines)
	case failCode:
		return cut("code "+normalise(f.files[0])+": "+normalise(f.first()), 250)
	case failGate:
		return cut("gate "+normalise(f.first()), 200) + " " + digest(f.lines)
	}
	last := f.lines[max(0, len(f.lines)-3):]
	return cut("other "+normalise(last[len(last)-1]), 200) + " " + digest(last)
}

// firstByName picks the failure a signature uses, among those of the first
// one's kind. Packages finish in any order, so the first in the log is not the
// same one each time.
func firstByName(fs []failure) failure {
	first := fs[0]
	key := func(f failure) string { return strings.Join(append([]string{f.name, f.pkg}, f.files...), " ") }
	for _, f := range fs {
		if f.kind == fs[0].kind && key(f) < key(first) {
			first = f
		}
	}
	return first
}

func shortPackage(pkg string) string {
	parts := strings.Split(pkg, "/")
	return strings.Join(parts[max(0, len(parts)-2):], "/")
}

// digest folds a few lines into eight characters.
func digest(lines []string) string {
	h := fnv.New32a()
	for _, l := range lines[:min(len(lines), 4)] {
		_, _ = h.Write([]byte(cut(normalise(l), 120)))
		_, _ = h.Write([]byte{'\n'})
	}
	return fmt.Sprintf("%08x", h.Sum32())
}

var (
	reTempPath = regexp.MustCompile(`(?:/[\w.@+~-]+)*/(?:_temp|_work|tmp|temp|T|folders)/[^\s"':,)]*`)
	reHex      = regexp.MustCompile(`\b(?:0x)?[0-9a-fA-F]{6,}\b`)
	reUUID     = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	reDate     = regexp.MustCompile(`\b\d{4}[-/]\d\d[-/]\d\d(?:[T ]\d\d:\d\d(?::\d\d(?:\.\d+)?)?(?:Z|[+-]\d\d:?\d\d)?)?`)
	// A number is what stands on its own. TS2882 and E0432 are names.
	reNumber = regexp.MustCompile(`\b\d[\d.,:]*`)
	reTime   = regexp.MustCompile(`\b\d+(?:\.\d+)?(?:ns|µs|us|ms|s|m|h)(?:\d+(?:\.\d+)?(?:ms|s|m))*\b`)
)

// normalise takes out of a line what changes from run to run: temporary paths,
// hashes, durations, times, ports and line numbers.
func normalise(l string) string {
	l = reTempPath.ReplaceAllString(l, "<tmp>")
	l = reUUID.ReplaceAllString(l, "<id>")
	l = reDate.ReplaceAllString(l, "N")
	l = reHex.ReplaceAllStringFunc(l, func(s string) string {
		if strings.ContainsAny(s, "0123456789") {
			return "<id>"
		}
		return s
	})
	l = reTime.ReplaceAllString(l, "N")
	l = reNumber.ReplaceAllString(l, "N")
	return strings.TrimSpace(reSpace.ReplaceAllString(l, " "))
}
