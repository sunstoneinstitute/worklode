package run

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// PRInput is what a pull request's text is made from. Task and TaskTitle come
// from Worklode. Title, Body and Note are the agent's own words, and are
// treated as untrusted text.
type PRInput struct {
	Task      string // the task's ref, WL-1851
	TaskTitle string
	Title     string
	Body      string
	Note      string // what a person needs to know; empty when there is nothing
	Run       int64  // the unattended run it comes from; 0 when there is none
}

const (
	maxTitle  = 100 // characters, without the task's ref
	maxBody   = 20_000
	maxNote   = 2_000
	maxSpecs  = 5
	cutMarker = "\n\n(The rest was cut.)"
)

// PRText returns the title and body of a change's pull request, in the form of
// this repository's commits: a subject that ends with the task's ref, prose,
// and a last paragraph of trailers. The trailers are written here. From the
// agent's text only a well-formed Spec: line gets there, because the spec gate
// asks the change's author for it (WL-REQ-7). Every other trailer, a mention of
// a person, a keyword that closes an issue and hidden text are taken out.
//
// The last line names the run. CI reads it to tell a change that no person has
// read yet, so it is never cut, and an agent's own line of that name is one of
// the trailers that are taken out.
func PRText(in PRInput) (title, body string) {
	task := reTaskRef.FindString(in.Task)
	title = prTitle(in.Title, task)
	if title == "" {
		title = prTitle(in.TaskTitle, task)
	}
	if title == "" {
		title = "Work on the task"
	}
	if task != "" {
		title += " (" + task + ")"
	}

	prose, specs := splitSpecs(in.Body)
	var parts []string
	if t := safeText(prose, maxBody); t != "" {
		parts = append(parts, t)
	} else if t := safeText(in.TaskTitle, maxTitle); t != "" {
		parts = append(parts, "For the task: "+t)
	}
	if n := safeText(in.Note, maxNote); n != "" {
		parts = append(parts, "The agent's note for the reviewer:\n\n"+quoteBlock(n))
	}
	trailers := slices.Clone(specs)
	if task != "" {
		trailers = append(trailers, "Worklode-Task: "+task)
	}
	if in.Run != 0 {
		trailers = append(trailers, fmt.Sprintf("Worklode-Run: %d", in.Run))
	}
	if len(trailers) > 0 {
		parts = append(parts, strings.Join(trailers, "\n"))
	}
	return title, strings.Join(parts, "\n\n")
}

// CommitText returns an agent's commit message with nothing in it that acts,
// cleaned like the text of a pull request. It ends with a paragraph of the
// agent's own well-formed Spec: lines and of trailers. Cleaning it twice
// changes nothing.
func CommitText(msg string, trailers []string) string {
	prose, specs := splitSpecs(msg)
	short := cut(prose, maxBody)
	var out []string
	for _, l := range strings.Split(short, "\n") {
		if l = strings.TrimRight(inert(l), " \t"); !acts(l) {
			out = append(out, l)
		}
	}
	text := strings.TrimSpace(reBlanks.ReplaceAllString(strings.Join(out, "\n"), "\n\n"))
	switch {
	case text == "":
		text = "Work in progress"
	case len(short) < len(prose):
		text += cutMarker
	}
	if last := append(specs, trailers...); len(last) > 0 {
		text += "\n\n" + strings.Join(last, "\n")
	}
	return text + "\n"
}

var (
	reTaskRef = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[0-9]+$`)
	reSpec    = regexp.MustCompile(`^Spec: ((?:[A-Z][A-Z0-9]*-[A-Z]+-[0-9]+)(?: (?:amended|fix|refactor|perf|copy|tests|build|config))?|none (?:refactor|perf|copy|tests|build|config))$`)
	rePRParen = regexp.MustCompile(`\s*\(#\d+\)\s*$`)
	// reTrailer is a line git, GitHub, Worklode or the spec gate would act on.
	reTrailer = regexp.MustCompile(`(?i)^(worklode[-_ ]?\w*|spec|rule|requirement|governed\s+by|claude[-_ ]?\w*|(?:[a-z]+-)+by|cc|change-id|main-sha|skip-checks?|x-[\w-]+)\s*[:=]`)
	// reAttribution is the line tools add about themselves.
	reAttribution = regexp.MustCompile(`(?i)generated with|co-?authored`)
	reMerge       = regexp.MustCompile(`(?i)^merge (branch|pull request|remote-tracking)\b`)
	reMention     = regexp.MustCompile(`(^|[^A-Za-z0-9])@+([A-Za-z0-9])`)
	reEntity      = regexp.MustCompile(`&(#[0-9]+|#[xX][0-9a-fA-F]+|commat|num);?`)
	reCloses      = regexp.MustCompile(`(?i)\b(close[sd]?|fix(?:e[sd])?|resolve[sd]?)(:?\s+)((?:[\w.-]+/[\w.-]+)?#\d+|https?://\S+/(?:issues|pull)/\d+)`)
	reSkipCI      = regexp.MustCompile(`(?i)\[\s*(skip[ -]ci|ci[ -]skip|no[ -]ci|skip[ -]actions|actions[ -]skip)\s*\]|\*\*\*no_ci\*\*\*`)
	reHidden      = regexp.MustCompile(`(?s)<!--.*?(-->|$)`)
	reTag         = regexp.MustCompile(`<([A-Za-z/!?])`)
	reImage       = regexp.MustCompile(`!\[([^\]\n]*)\]\([^)\n]*\)`)
	reBlanks      = regexp.MustCompile(`\n{3,}`)
)

func prTitle(s, task string) string {
	s = clean(s)
	s = strings.TrimSpace(reSpace.ReplaceAllString(s, " "))
	s = strings.TrimLeft(s, "#*->` ")
	s = rePRParen.ReplaceAllString(s, "")
	if task != "" {
		s = strings.TrimPrefix(s, task+": ")
		s = strings.TrimSpace(strings.ReplaceAll(s, "("+task+")", ""))
	}
	s = strings.TrimRight(s, ". ")
	s = strings.TrimSpace(inert(s))
	for reTrailer.MatchString(s) {
		s = strings.TrimSpace(s[len(reTrailer.FindString(s)):])
	}
	if acts(s) {
		return ""
	}
	if utf8.RuneCountInString(s) > maxTitle {
		r := []rune(s)[:maxTitle]
		s = string(r)
		if i := strings.LastIndexByte(s, ' '); i > maxTitle/2 {
			s = s[:i]
		}
	}
	return s
}

// splitSpecs takes the well-formed Spec: lines out of the agent's text.
func splitSpecs(s string) (prose string, specs []string) {
	var rest []string
	for _, l := range strings.Split(clean(s), "\n") {
		if t := strings.TrimSpace(l); reSpec.MatchString(t) {
			if !slices.Contains(specs, t) && len(specs) < maxSpecs {
				specs = append(specs, t)
			}
			continue
		}
		rest = append(rest, l)
	}
	return strings.Join(rest, "\n"), specs
}

// safeText is the agent's prose with nothing in it that acts.
func safeText(s string, limit int) string {
	s = reHidden.ReplaceAllString(clean(s), "")
	short := cut(s, limit)
	wasCut := len(short) < len(s)
	var out []string
	fence := ""
	for _, l := range strings.Split(short, "\n") {
		l = inert(l)
		f := fenceOf(l)
		opens := fence == "" && f != "" && strings.HasPrefix(l, f)
		if fence == "" && !opens {
			l = withoutHTML(l)
		}
		l = strings.TrimRight(l, " \t")
		if acts(l) {
			continue // code too: Worklode reads trailers without looking for fences
		}
		switch {
		case opens:
			fence = f
		case fence != "" && strings.HasPrefix(f, fence) && strings.TrimSpace(l) == f:
			fence = ""
		}
		out = append(out, l)
	}
	if fence != "" {
		out = append(out, fence)
	}
	s = strings.TrimSpace(reBlanks.ReplaceAllString(strings.Join(out, "\n"), "\n\n"))
	if wasCut && s != "" {
		s += cutMarker
	}
	return s
}

// acts is whether a line on its own does something: a trailer, a line that
// tools add about themselves, or the subject of a merge, from which Worklode
// reads the task that landed.
func acts(l string) bool {
	l = strings.TrimSpace(l)
	return reTrailer.MatchString(l) || reAttribution.MatchString(l) || reMerge.MatchString(l)
}

// inert takes out what GitHub acts on inside a line, code or not: a mention, a
// keyword that closes an issue, and the words that skip the checks.
func inert(l string) string {
	l = reEntity.ReplaceAllString(l, "")
	l = reMention.ReplaceAllString(l, "$1$2")
	l = reCloses.ReplaceAllString(l, "$1 issue $3")
	return reSkipCI.ReplaceAllString(l, "($1)")
}

// withoutHTML breaks the tags of a line outside its code spans, and drops
// images, which GitHub would fetch.
func withoutHTML(l string) string {
	parts := strings.Split(l, "`")
	if len(parts)%2 == 0 {
		// An odd backtick opens nothing. Taking them out keeps the pairs right.
		parts = []string{strings.Join(parts, "'")}
	}
	for i := 0; i < len(parts); i += 2 {
		parts[i] = reImage.ReplaceAllString(parts[i], "$1")
		parts[i] = reTag.ReplaceAllString(parts[i], "< $1")
	}
	return strings.Join(parts, "`")
}

// fenceOf returns the run of ` or ~ that opens or closes a code block.
func fenceOf(l string) string {
	t := strings.TrimLeft(l, " ")
	if len(l)-len(t) > 3 {
		return ""
	}
	for _, c := range []string{"`", "~"} {
		n := len(t) - len(strings.TrimLeft(t, c))
		if n >= 3 && !strings.Contains(t[n:], "`") {
			return t[:n]
		}
	}
	return ""
}

// clean makes text valid, and takes out control and invisible characters.
func clean(s string) string {
	s = strings.ReplaceAll(strings.ToValidUTF8(s, ""), "\r\n", "\n")
	s = strings.NewReplacer("\r", "\n", "\u2028", "\n", "\u2029", "\n", "\u0085", "\n", "\uff20", "@").Replace(s)
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return r
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, s)
}

func quoteBlock(s string) string {
	return "> " + strings.ReplaceAll(s, "\n", "\n> ")
}
