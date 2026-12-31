package run

import (
	"regexp"
	"strings"
)

// Nothing here can parse JavaScript or TypeScript, so the rules do not try to
// tell their code from comments and texts. They look at the whole file, and
// what they find counts wherever it stands. No name can be split over two
// lines, and one that is not written as it is counts by itself.
var (
	jsStarts = patterns(`\bchild_process\b|\bworker_threads\b|\bexec(Sync|File|FileSync|a)\b|\bspawn(Sync)?\b|\b(Deno|Bun)\b`)
	jsEnv    = patterns(`\bprocess\b|\bglobalThis\b|\bglobal\b`)
	jsLoads  = patterns(
		`\beval\b|\bFunction\b|\b(createR|r)equire\b|\bimportScripts\b|\bWebAssembly\b|\b(Shared)?Worker\b|\bserviceWorker\b|\bimport(Actual|Mock)\b`,
		// The ways to the maker of functions, or to a name nobody wrote down.
		`\bconstructor\b|\b__proto__\b|\bReflect\b|\bgetPrototypeOf\b|\bgetOwnProperty\w+\b`,
		// A page that takes in a script.
		`\b(inner|outer)HTML\b|\bdangerouslySetInnerHTML\b|\binsertAdjacentHTML\b|\bdocument\s*\.\s*write|\bsrcdoc\b|\bcreateContextualFragment\b|\brunScripts\b`,
		`(?i)<script\b|["'`+"`"+`]script["'`+"`"+`]`, `\bset(Timeout|Interval)\s*\(\s*["'`+"`"+`]`,
		// Names that are not written as they are.
		`\bfromCharCode\b|\bfromCodePoint\b|\batob\b|\bunescape\b|\\u00[2-7][0-9a-fA-F]|\\x[2-7][0-9a-fA-F]|\\u\{0*[2-7][0-9a-fA-F]\}|\\\r?\n`,
	)
	// reJSImport is an import, of a file or a package when it is written down.
	reJSImport = regexp.MustCompile(`\b(?:from|import)` + jsGap + `(?:"([^"\\\n]*)"|'([^'\\\n]*)')|\bimport` + jsGap + `\(` + jsGap + `(?:"([^"\\\n]*)"|'([^'\\\n]*)')` + jsGap + `[,)]`)
	// reJSLate is an import that runs, and import.meta, which knows the
	// environment and other files.
	reJSLate = regexp.MustCompile(`\bimport` + jsGap + `[(.]`)
	// reJSWord is a word before a bracket that does not make it an index.
	reJSWord = regexp.MustCompile(`(?:^|[^\w$.])(?:const|let|var|return|of|in|case|typeof|await|yield|new|default|extends|else|readonly|as|is|keyof)$`)
	// reJSIndex is an index that is written down, or one that never is a name:
	// a difference is a number, and nothing in the language begins with &.
	reJSIndex = regexp.MustCompile(`^\[\s*(?:(?:\d*|"[^"\\\n]*"|'[^'\\\n]*'|[\w$.\s+-]*-[\w$.\s+-]*)\s*\]|&)`)
)

// jsGap is what may stand between two words.
const jsGap = `(?:\s|/\*(?:[^*]|\*+[^*/])*\*+/|//[^\n]*\n)*`

// jsReach counts what a JavaScript or TypeScript file does beyond its own
// process.
func (p Policy) jsReach(src string) map[reach]int {
	out := map[reach]int{}
	for _, set := range []struct {
		does string
		res  []*regexp.Regexp
	}{{doesStart, jsStarts}, {doesEnv, jsEnv}, {doesLoad, jsLoads}, {doesDocker, namesDocker}, {doesSocket, opensSocket}} {
		for _, re := range set.res {
			for _, m := range re.FindAllString(src, -1) {
				out[reach{set.does, m}]++
			}
		}
	}
	written := 0
	for _, m := range reJSImport.FindAllStringSubmatch(src, -1) {
		if m[3]+m[4] != "" {
			written++
		}
		name := m[1] + m[2] + m[3] + m[4]
		if strings.Contains(strings.TrimPrefix(name, "node:"), ":") || strings.HasPrefix(name, "//") {
			out[reach{doesLoad, "import " + name}]++
			continue
		}
		if !strings.HasPrefix(name, "./") && !strings.HasPrefix(name, "../") && !strings.HasPrefix(name, "@/") && !matchAny(p.Harmless, "npm:"+name) {
			out[reach{doesImport, name}]++
		}
	}
	if late := len(reJSLate.FindAllString(src, -1)); late > written {
		out[reach{doesLoad, "import of something that is only known when it runs"}] += late - written
	}
	for i := range len(src) {
		if src[i] == '[' && jsIndexed(src[:i]) && !reJSIndex.MatchString(src[i:min(i+200, len(src))]) {
			to := strings.IndexAny(src[i:], "]\n")
			if to < 0 {
				to = len(src) - i - 1
			}
			out[reach{doesLoad, "something by a name that is only known when it runs, " + src[i:i+to+1]}]++
		}
	}
	for _, h := range hosts(src) {
		out[reach{doesHost, h}]++
	}
	return out
}

// jsIndexed is whether a bracket after this takes something out of a value.
func jsIndexed(before string) bool {
	s := strings.TrimRight(before, " \t\r\n")
	if s == "" {
		return false
	}
	if strings.Contains(before[len(s):], "\n") && strings.Contains(s[strings.LastIndexByte(s, '\n')+1:], "//") {
		return true // after a comment, what stands before it is not clear
	}
	switch c := s[len(s)-1]; {
	case strings.HasSuffix(s, "*/"), strings.HasSuffix(s, "?."), strings.IndexByte(")]}\"'`", c) >= 0:
		return true
	case c == '_', c == '$', c >= '0' && c <= '9', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= 0x80:
		return !reJSWord.MatchString(s[max(0, len(s)-20):])
	case c == '!':
		return len(s) > 1 && !strings.ContainsRune(" \t\n(&|!=,", rune(s[len(s)-2]))
	}
	return false
}
