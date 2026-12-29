package designdoc

import (
	"regexp"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/mdfence"
)

// TermMark is one marked term (WL-REQ-1640): `[[<term>]]`, or
// `[[<term>|<shown text>]]` when the text uses another form of the word.
type TermMark struct {
	Term string // a definition's heading, matched ignoring case
	Text string // the shown text; the term itself when the mark gives none
	// Byte offsets of the whole mark and of its shown text, in the text
	// FindTermMarks read.
	Start, End, TextStart, TextEnd int
}

// The pipe may carry the backslash a table cell needs.
var termMarkRE = regexp.MustCompile(`\[\[[ \t]*([^\[\]|\\\s](?:[^\[\]|\\\n]*[^\[\]|\\\s])?)[ \t]*(?:\\?\|[ \t]*([^\[\]|\s](?:[^\[\]|\n]*[^\[\]|\s])?)[ \t]*)?\]\]`)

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
		t := TermMark{Term: text[m[2]:m[3]], Start: m[0], End: m[1], TextStart: m[2], TextEnd: m[3]}
		if m[4] >= 0 {
			t.TextStart, t.TextEnd = m[4], m[5]
		}
		t.Text = text[t.TextStart:t.TextEnd]
		out = append(out, t)
	}
	return out
}
