package mdblocks

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"unicode"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// Text in a block is literal (WL-REQ-1871): a `*` or `<b>` typed in the
// visual editor is those characters. The writer spells a block's text as it
// is, parses that back, and escapes the text only when it reads differently,
// so text that needs no escape is never given one.

// writeText is runs as the text of a block that opens with lead ("" for a
// paragraph).
func writeText(runs []model.InlineContent, lead string) string {
	indent := strings.Repeat(" ", len(lead))
	if lead == "> " {
		indent = lead
	}
	write := func(s spelling) string { return writeInline(runs, s, false, true, false) }
	return write(pick(runs, func(s spelling) bool { return readsAs(lead+breaks(write(s), indent), runs, lead) }))
}

// spelling is how writeInline spells runs: with backslash escapes, and with a
// link's styles opened outside its brackets where the runs beside it share them.
type spelling struct{ esc, around bool }

// pick returns the first spelling that reads back as runs, by reads, or with
// escapes alone when none does.
func pick(runs []model.InlineContent, reads func(spelling) bool) spelling {
	around := slices.ContainsFunc(runs, func(r model.InlineContent) bool { return r.Type == "link" && len(shared(r)) > 0 })
	switch {
	case reads(spelling{}):
		return spelling{}
	case around && reads(spelling{around: true}):
		return spelling{around: true}
	case around && !reads(spelling{esc: true}) && reads(spelling{esc: true, around: true}):
		return spelling{esc: true, around: true}
	}
	return spelling{esc: true}
}

// writeCell is runs as the text of a table cell, where no block can start.
func writeCell(runs []model.InlineContent) string {
	want := append([]model.InlineContent{{Type: "text", Text: "x "}}, runs...)
	return writeInline(runs, pick(runs, func(s spelling) bool {
		return readsAs("x "+strings.ReplaceAll(writeInline(runs, s, false, false, false), "\n", " "), want, "")
	}), true, false, false)
}

func writeCaption(caption string) string {
	blocks, err := parse([]byte("![" + caption + "](u)"))
	if err == nil && len(blocks) == 1 && blocks[0].Type == "image" {
		var p struct{ Caption string }
		if json.Unmarshal(blocks[0].Props, &p) == nil && p.Caption == caption {
			return caption
		}
	}
	return escapeText(caption, false, markBrackets([]model.InlineContent{{Type: "text", Text: caption}}, true)[0])
}

var leadType = map[string]string{"": "paragraph", "# ": "heading", "- ": "bulletListItem", "- [ ] ": "checkListItem", "> ": "quote"}

// readsAs reports whether md is one block of lead's type whose text is runs.
func readsAs(md string, runs []model.InlineContent, lead string) bool {
	blocks, err := parse([]byte(md))
	if err != nil {
		return false
	}
	if len(blocks) == 0 {
		return len(flatten(runs)) == 0
	}
	return len(blocks) == 1 && blocks[0].Type == leadType[lead] && len(blocks[0].Children) == 0 &&
		slices.Equal(flatten(blocks[0].Content), flatten(runs))
}

type styledRune struct {
	r                          rune
	bold, italic, strike, code bool
	href                       string
}

// flatten is runs one character at a time, without whitespace, which Markdown
// trims and which never decides what is markup. A link that is only its own
// URL counts as text: a typed URL becomes that link.
func flatten(runs []model.InlineContent) []styledRune {
	var out []styledRune
	for _, r := range runs {
		if r.Type == "link" {
			sub := flatten(r.Content)
			var text strings.Builder
			for _, c := range sub {
				text.WriteRune(c.r)
			}
			t := text.String()
			if r.Href != t && r.Href != "mailto:"+t && r.Href != "http://"+t {
				for i := range sub {
					sub[i].href = r.Href
				}
			}
			out = append(out, sub...)
			continue
		}
		for _, c := range r.Text {
			if !unicode.IsSpace(c) {
				out = append(out, styledRune{r: c, bold: r.Styles["bold"], italic: r.Styles["italic"], strike: r.Styles["strike"], code: r.Styles["code"]})
			}
		}
	}
	return out
}

// mergeText joins adjacent text runs of the same styles, so escapeText sees
// the characters on both sides of each one, and drops the empty ones.
func mergeText(runs []model.InlineContent) []model.InlineContent {
	var out []model.InlineContent
	for i := 0; i < len(runs); {
		r, text := runs[i], strings.Builder{}
		for ; i < len(runs) && r.Type == "text" && runs[i].Type == "text" && maps.Equal(runs[i].Styles, r.Styles); i++ {
			text.WriteString(runs[i].Text)
		}
		if r.Type == "text" {
			r.Text = text.String()
		} else {
			i++
		}
		if r.Type != "text" || r.Text != "" {
			out = append(out, r)
		}
	}
	return out
}

// escapable reports whether a backslash before c is an escape the editor
// hides. An escaped `&`, `:`, `@` or `{` stays visible: entities, emoji
// shortcodes, addresses and heading anchors are read from the text itself.
// So does a literal term mark's bracket (markBrackets).
func escapable(c byte) bool {
	return c > ' ' && c < 0x7f && !isWord(c) && strings.IndexByte("&:@{", c) < 0
}

func isWord(c byte) bool {
	return c >= '0' && c <= '9' || c|0x20 >= 'a' && c|0x20 <= 'z' || c >= 0x80
}

// markBrackets returns, for each run, the byte offsets in its text of the
// brackets of term marks (WL-REQ-1640) and of the backslash before each. Like
// an emoji shortcode, a mark is read from the text itself, so `[[Task]]` in a
// block is a mark and `\[[Task]]` is literal: the backslash stays visible. A
// mark may cross styles, but not a link or a code span. With balanced, for
// text between a link's brackets, the bare brackets of a literal mark are left
// out, so they are escaped too: an unbalanced one would end the link.
func markBrackets(runs []model.InlineContent, balanced bool) []map[int]bool {
	type pos struct{ run, at int }
	var text strings.Builder
	var from []pos // for each byte of text, where it is in runs
	add := func(s string, run int) {
		for i := range len(s) {
			from = append(from, pos{run, i})
		}
		text.WriteString(s)
	}
	for i, r := range runs {
		switch {
		case r.Type == "link" || r.Styles["code"]:
			add("\n", -1) // no mark holds a newline
			continue
		case i > 0 && !maps.Equal(runs[i-1].Styles, r.Styles):
			add("*", -1) // the delimiter written here
		}
		add(r.Text, i)
	}
	out := make([]map[int]bool, len(runs))
	keep := func(p pos) {
		if out[p.run] == nil {
			out[p.run] = map[int]bool{}
		}
		out[p.run][p.at] = true
	}
	t := text.String()
	for _, m := range designdoc.TermMarkBrackets(t) {
		escaped := func(b int) bool { return b > 0 && t[b-1] == '\\' }
		literal := slices.ContainsFunc(m[:], escaped)
		for _, b := range m {
			if escaped(b) {
				keep(from[b-1])
			} else if balanced && literal {
				continue
			}
			keep(from[b])
		}
	}
	return out
}

// escapeText backslash-escapes the characters of t that can be markup where
// they stand. lineStart says t opens a line of its block. The bytes in keep
// (markBrackets) are written as they are.
func escapeText(t string, lineStart bool, keep map[int]bool) string {
	at := func(i int) byte { // 0 past either end
		if i < 0 || i >= len(t) {
			return 0
		}
		return t[i]
	}
	space := func(c byte) bool { return c == ' ' || c == '\t' || c == '\n' }
	var b strings.Builder
	digits := 0 // length of the digits opening this line, -1 after anything else
	if !lineStart {
		digits = -1
	}
	for i := 0; i < len(t); i++ {
		c, prev, next := t[i], at(i-1), at(i+1)
		first := digits == 0
		esc := false
		switch c {
		case '\\':
			esc = next == 0 || next == '\n' || escapable(next)
		case '`':
			esc = true
		case '[', ']':
			esc = true
		case '(':
			esc = prev == ']' && keep[i-1] // else the term mark is a link's text
		case '<':
			esc = isWord(next) || next == '/' || next == '!' || next == '?'
		case '*', '~':
			esc = first || !space(prev) || !space(next)
		case '_':
			esc = first || !(space(prev) && space(next)) && !(isWord(prev) && isWord(next))
		case '+', '-', '=', '>':
			esc = first
		case '#':
			esc = first || next == 0
		case '!':
			esc = next == 0
		case '.', ')':
			esc = digits > 0 && (next == 0 || space(next))
		}
		if esc && !keep[i] {
			b.WriteByte('\\')
		}
		b.WriteByte(c)
		switch {
		case c == '\n' && lineStart:
			digits = 0
		case digits >= 0 && c >= '0' && c <= '9':
			digits++
		case digits == 0 && (c == ' ' || c == '\t'):
		default:
			digits = -1
		}
	}
	return b.String()
}
