package designdoc

import (
	"regexp"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/mdfence"
)

// TermMark is one marked term (WL-REQ-1640): `[[<term>]]`, or
// `[[<term>|<shown text>]]` when the text uses another form of the word.
type TermMark struct {
	Term string // a definition's heading, without escapes, matched ignoring case
	Text string // the shown text; the term itself when the mark gives none
	// Byte offsets of the whole mark and of its shown text, in the text
	// FindTermMarks read.
	Start, End, TextStart, TextEnd int
}

// What a mark holds between its brackets: a term, then termMarkShown. The pipe
// may carry the backslash a table cell needs. The shown text never ends in a
// backslash, which would escape the closing bracket.
const (
	termMarkTerm  = `[ \t]*([^\[\]|\\\s](?:[^\[\]|\\\n]*[^\[\]|\\\s])?)`
	termMarkShown = `[ \t]*(?:\\?\|[ \t]*([^\[\]|\\\s]|[^\[\]|\s][^\[\]|\n]*[^\[\]|\\\s])[ \t]*)?`

	// A term in Markdown may spell its characters with a backslash
	// (WL-REQ-1871): `[[\*b]]` marks `*b`. An escaped bracket, pipe or
	// backslash makes no mark, nor does an escape a block's text keeps
	// (mdblocks' escapable).
	termEscape       = `\\[!-%'-/;-?^_\x60}~]`
	termMarkMarkdown = `[ \t]*((?:` + termEscape + `|[^\[\]|\\\s])(?:(?:` + termEscape + `|[^\[\]|\\\n])*(?:` + termEscape + `|[^\[\]|\\\s]))?)`
)

var (
	termMarkRE = regexp.MustCompile(`\[\[` + termMarkMarkdown + termMarkShown + `\]\]`)
	// A mark in a block's text, where its brackets may be escaped.
	bracketsRE = regexp.MustCompile(`\[\\?\[` + termMarkTerm + termMarkShown + `\\?\]\\?\]`)
)

// TermMarks returns the marks of a Markdown body in order, leaving out those
// in code spans and fenced blocks.
func TermMarks(body string) []TermMark {
	if !strings.Contains(body, "[[") {
		return nil
	}
	var out []TermMark
	var para []string
	flush := func() {
		text := strings.Join(para, "\n")
		para = para[:0]
		code := mdfence.CodeSpans(text)
	marks:
		for _, m := range FindTermMarks(text) {
			for _, sp := range code {
				if m.Start < sp[1] && m.End > sp[0] {
					continue marks
				}
			}
			out = append(out, m)
		}
	}
	var fence mdfence.Tracker
	for _, line := range strings.Split(body, "\n") {
		if fence.Fence(line) || strings.TrimSpace(line) == "" {
			flush()
			continue
		}
		para = append(para, line)
	}
	flush()
	return out
}

// FindTermMarks returns every mark in text, code or not. An escaped mark
// (`\[[`) and one that is the text of a Markdown link (`[[x]](url)`) are
// none.
func FindTermMarks(text string) []TermMark {
	var out []TermMark
	for _, m := range termMarkRE.FindAllStringSubmatchIndex(text, -1) {
		if (m[0] > 0 && text[m[0]-1] == '\\') || strings.HasPrefix(text[m[1]:], "(") {
			continue
		}
		t := TermMark{Term: strings.ReplaceAll(text[m[2]:m[3]], `\`, ""), Start: m[0], End: m[1], TextStart: m[2], TextEnd: m[3]}
		t.Text = t.Term
		if m[4] >= 0 {
			t.TextStart, t.TextEnd = m[4], m[5]
			t.Text = text[m[4]:m[5]]
		}
		out = append(out, t)
	}
	return out
}

// TermMarkBrackets returns the byte offsets of the four brackets of each mark
// in a block's text, and of each run of text that would be one were its brackets not
// escaped.
func TermMarkBrackets(text string) [][4]int {
	var out [][4]int
	for _, m := range bracketsRE.FindAllStringIndex(text, -1) {
		if strings.HasPrefix(text[m[1]:], "(") {
			continue
		}
		b := [4]int{m[0], m[0] + 1, m[1] - 2, m[1] - 1}
		if text[b[1]] == '\\' {
			b[1]++
		}
		if text[b[2]] == '\\' {
			b[2]--
		}
		out = append(out, b)
	}
	return out
}
