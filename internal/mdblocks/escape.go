package mdblocks

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	gparser "github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/util"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// Text in a block is literal (WL-REQ-1871): a `*` or `<b>` typed in the
// visual editor is those characters. The writer spells a block's text as it
// is, parses that back, and escapes the text only when it reads differently,
// so text that needs no escape is never given one.

// writeText is runs as the text of a block that stands at l.
func (w *writer) writeText(runs []model.InlineContent, l line) string {
	if len(runs) == 0 {
		return ""
	}
	indent := strings.Repeat(" ", len(l.lead))
	switch l.lead {
	case "> ":
		indent = l.lead
	case "- [ ] ":
		indent = "  "
	}
	anchor := "" // the one that the text ends with
	if l.lead == "# " && w.attrs {
		runs = spaceAnchor(runs)
		anchor, _ = typedAnchor(runs, glyphs(runs))
	}
	l.open = true
	typ := map[string]string{"": "paragraph", "# ": "heading", "- ": "bulletListItem", "- [ ] ": "checkListItem", "> ": "quote"}[l.lead]
	read := func(w *writer, md string) (content []model.InlineContent, anchor, ok bool) {
		blocks := w.parse(md)
		if len(blocks) == 0 && l.lead == "" {
			return nil, false, true
		}
		if len(blocks) != 1 || blocks[0].Type != typ || len(blocks[0].Children) > 0 {
			return nil, false, false
		}
		var p struct{ Anchor string }
		if _ = json.Unmarshal(blocks[0].Props, &p); p.Anchor != "" {
			return append(blocks[0].Content, model.InlineContent{Type: "text", Text: " {#" + p.Anchor + "}"}), true, true
		}
		return blocks[0].Content, false, true
	}
	return w.pick(runs, l, func(text string) ([]model.InlineContent, bool) {
		md := l.lead + breaks(text, indent)
		if text == "" {
			md = strings.TrimRight(md, " ")
		}
		// Normalize reads a body without its subject. An anchor must stay one, and
		// the text before it the same, for whoever reads it.
		if l.lead == "# " && !w.attrs && strings.HasSuffix(text, "}") && lastAnchor.MatchString(text) {
			with := &writer{attrs: true, labels: w.labels}
			// Symbols may be letters here (alike), and pick compares them.
			if got, anchor, ok := read(with, md); !ok || !anchor || !likeText(glyphs(runsAsLetters(got, false)), glyphs(runsAsLetters(tidy(runs), false))) {
				return nil, false
			}
		}
		content, isAnchor, ok := read(w, md)
		return content, ok && isAnchor == (anchor != "")
	})
}

// writeCell is runs as the text of a table cell, where no block can start.
func (w *writer) writeCell(runs []model.InlineContent) string {
	if len(runs) == 0 {
		return ""
	}
	return w.pick(runs, line{cell: true}, func(text string) ([]model.InlineContent, bool) {
		if strings.Trim(text, " \t") == "" {
			return nil, true
		}
		blocks := w.parse("| " + text + " |\n|---|")
		if len(blocks) != 1 || blocks[0].TableContent == nil {
			return nil, false
		}
		rows := blocks[0].TableContent.Rows
		return rows[0].Cells[0].Content, len(rows) == 1 && len(rows[0].Cells) == 1
	})
}

// pick writes runs in the first spelling that reads back as them.
func (w *writer) pick(runs []model.InlineContent, l line, read func(string) ([]model.InlineContent, bool)) string {
	runs = tidy(runs)
	want := glyphs(runs)
	must := l.item && checkbox.MatchString(plainLines(runs))
	colon := l.callout && colonFence.MatchString(plainLines(runs)) || l.under && defLine.MatchString(plainLines(runs))
	marks, allMarks := looseMarks(runs)
	url := urlAtMark(runs)
	fallback, tried := "", map[string]bool{}
	for _, s := range spellings(runs, l, w.attrs, *w.tried > maxTried) {
		if colon && !s.colon || (must || marks || allMarks) && !s.esc || allMarks && !s.letter || url && !s.url && !s.auto {
			continue
		}
		text := edgeSpaces(writeInline(runs, s, l))
		if s.esc && fallback == "" {
			fallback = text // what no spelling can hold is refused later
		}
		if tried[text] {
			continue
		}
		tried[text] = true
		*w.tried += len(text)
		if got, ok := read(text); ok && likeText(want, glyphs(got)) && w.alike(runs, text, read) && (links(got) <= links(runs) || !w.exact && w.settled(text, got, l)) {
			return text
		}
	}
	return fallback
}

// edgeSpaces is text with a no-break or other wide space at either end as a
// numeric entity: some readers of Markdown trim them.
func edgeSpaces(text string) string {
	wide := func(r rune) bool { return r >= 0xa0 && (unicode.IsSpace(r) || r == 0xfeff) }
	if r, n := utf8.DecodeRuneInString(text); wide(r) {
		text = numeric(r) + text[n:]
	}
	if r, n := utf8.DecodeLastRuneInString(text); wide(r) {
		text = notEscaped(text[:len(text)-n]) + numeric(r)
	}
	return text
}

// looseMarks reports whether runs have delimiters in their text that readers of
// Markdown disagree on: esc when they could pair with each other or with those
// of a style, all when they stand between spaces in a styled run.
func looseMarks(runs []model.InlineContent) (esc, all bool) {
	n, styled := [3]int{}, false // of * _ ~
	var count func(rs []model.InlineContent)
	count = func(rs []model.InlineContent) {
		for _, r := range rs {
			count(r.Content)
			on := r.Styles["bold"] || r.Styles["italic"] || r.Styles["strike"]
			styled = styled || on
			if r.Type != "text" || r.Styles["code"] {
				continue
			}
			for _, m := range markRun.FindAllStringIndex(r.Text, -1) {
				at := func(i int) byte {
					if i < 0 || i >= len(r.Text) {
						return 0
					}
					return r.Text[i]
				}
				c, before, after := r.Text[m[0]], at(m[0]-1), at(m[1])
				switch {
				case blankByte(before) && blankByte(after):
					all = all || on
				case c != '_' || !isWord(before) || !isWord(after):
					n[strings.IndexByte("*_~", c)]++
				}
			}
		}
	}
	count(runs)
	return slices.Max(n[:]) > 1 || styled && n != [3]int{}, all
}

// urlAtMark reports whether a URL in plain text ends where a style or a link
// begins or ends, with more text right after it. Pandoc would take that in.
func urlAtMark(runs []model.InlineContent) bool {
	for i, r := range runs {
		if urlAtMark(r.Content) {
			return true
		}
		if i+1 == len(runs) || r.Styles["code"] || !urlEnd.MatchString(linkedText(runs[i:i+1])) {
			continue
		}
		if next := linkedText(runs[i+1 : i+2]); next != "" && !blankByte(next[0]) {
			return true
		}
	}
	return false
}

var urlEnd = regexp.MustCompile(`(?:://|www\.)\S+\z`)

var markRun = regexp.MustCompile(`\*+|_+|~+`)

func blankByte(c byte) bool { return c == ' ' || c == '\t' || c == '\n' }

// alike reports whether text reads as runs for the readers too that take a
// symbol beside a delimiter for a letter (CommonMark before 0.31, and those of
// JavaScript for an emoji).
func (w *writer) alike(runs []model.InlineContent, text string, read func(string) ([]model.InlineContent, bool)) bool {
	if !symbolBeside.MatchString(text) {
		return true
	}
	for _, high := range []bool{false, true} {
		t := asLetters(text, high)
		if t == text || high && t == asLetters(text, false) {
			continue
		}
		*w.tried += len(t)
		if got, ok := read(t); !ok || !likeText(glyphs(runsAsLetters(runs, high)), glyphs(runsAsLetters(got, high))) {
			return false
		}
	}
	return true
}

var (
	checkbox   = regexp.MustCompile(`\A\[[ xX]\]`)             // it is one in any block of a list item
	colonFence = regexp.MustCompile(`(?m)^[ \t]*:{3,}[ \t]*$`) // it ends a callout
	defLine    = regexp.MustCompile(`\A[ \t]*:[ \t]`)          // of the paragraph above it
)

// plainLines is the text of runs, with a mark where a run is not plain text.
func plainLines(runs []model.InlineContent) string {
	var b strings.Builder
	for _, r := range runs {
		if r.Type == "link" || r.Styles["code"] {
			b.WriteByte('`')
		} else {
			b.WriteString(r.Text)
		}
	}
	return b.String()
}

// parse is the blocks of md, a block's text on its own, read with the link and
// footnote definitions of the body whose labels are in it.
func (w *writer) parse(md string) []model.EditorBlock {
	n := len(md)
	for _, m := range bracketed.FindAllStringSubmatch(md, -1) {
		if def, ok := w.labels[label(m[1])]; ok && len(m[1]) < 1000 {
			md += "\n\n" + def
		}
	}
	opts := []Option{}
	if w.attrs {
		opts = append(opts, Subject("doc"))
	}
	blocks, err := parse([]byte(md), opts...)
	if err != nil {
		return nil
	}
	for i, b := range blocks {
		if b.Range.Start >= n {
			return blocks[:i]
		}
	}
	return blocks
}

// bracketed matches what may be the label of a definition.
var bracketed = regexp.MustCompile(`\[([^\[\]]+)\]`)

func label(s string) string { return util.ToLinkReference([]byte(s)) }

// links counts the links in runs.
func links(runs []model.InlineContent) int {
	n := 0
	for _, r := range runs {
		if r.Type == "link" {
			n++
		}
	}
	return n
}

// settled reports whether text, which reads as got with a link for a URL in it,
// is stored so that it still reads the same: storing it spells out the link.
func (w *writer) settled(text string, got []model.InlineContent, l line) bool {
	b := model.EditorBlock{Type: "paragraph", Content: got}
	switch {
	case l.cell:
		b = model.EditorBlock{Type: "table", TableContent: &model.TableContent{Rows: []model.TableRow{{Cells: []model.TableCell{{Content: got}}}}}}
		text = "| " + text + " |\n|---|"
	case l.lead == "# ":
		b.Type = "heading"
		text = l.lead + text
	default:
		text = breaks(text, "")
	}
	md := &writer{attrs: w.attrs, tried: w.tried, exact: true, labels: w.labels}
	md.writeBlock(b, "", numbers{}, where{})
	return meaning([]byte(text), gparser.NewContext()) == meaning([]byte(md.String()), gparser.NewContext())
}

func writeCaption(caption string) string {
	want := linkGlyphs(caption)
	caption = readEmoji(caption, true) // a page has no text for a shortcode in an image
	for _, s := range []spelling{{}, {esc: true}, {esc: true, url: true}, {esc: true, letter: true}} {
		text := writeInline([]model.InlineContent{{Type: "text", Text: caption}}, s, line{link: true})
		blocks, err := parse([]byte("![" + text + "](u)"))
		if err != nil || len(blocks) != 1 || blocks[0].Type != "image" {
			continue
		}
		var p struct{ Caption string }
		if json.Unmarshal(blocks[0].Props, &p) == nil && likeText(want, linkGlyphs(p.Caption)) {
			return text
		}
	}
	return writeInline([]model.InlineContent{{Type: "text", Text: caption}}, spelling{esc: true}, line{link: true})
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
// hides wherever c stands.
func escapable(c byte) bool {
	return c > ' ' && c < 0x7f && !isWord(c) && !isReader(c)
}

// isReader reports whether c opens or holds together something that is read
// from the text itself: an entity, an emoji shortcode, an address or a
// heading's anchor.
func isReader(c byte) bool { return strings.IndexByte("&:@{", c) >= 0 }

// readFromText reports whether such a thing is read at t[i], were there no
// backslash before it. The backslash then stays visible, since the text without
// it is that thing. So does a literal term mark's bracket (markBrackets). head
// says t ends a heading.
func readFromText(t string, i int, head bool) bool {
	rest := t[i:]
	switch t[i] {
	case '&':
		return entityText(entity.FindString(rest)) != ""
	case ':':
		n := strings.IndexByte(rest[1:], ':')
		if n <= 0 || n >= 64 {
			return false
		}
		_, ok := emojis.Get(rest[1 : 1+n])
		return ok
	case '@':
		return i > 1 && isWord(t[i-2]) && t[i-2] < 0x80 && len(rest) > 1 && isWord(rest[1]) && rest[1] < 0x80
	case '{':
		return head && lastBraces.MatchString(rest)
	}
	return false
}

// lastAnchor matches a heading's anchor in its Markdown.
var lastAnchor = regexp.MustCompile(`\{#([A-Za-z][\w.:-]*)\}\z`)

// beforeAnchor matches the # that a heading's anchor follows, which would close it.
var beforeAnchor = regexp.MustCompile(`\A#+[ \t]+\{#[A-Za-z][\w.:-]*\}\z`)

// spaceAnchor puts one space before the anchor at the end of a heading's text,
// where one is stored.
func spaceAnchor(runs []model.InlineContent) []model.InlineContent {
	if len(runs) == 0 {
		return runs
	}
	r := runs[len(runs)-1]
	t := strings.TrimRight(r.Text, " \t")
	at := lastAnchor.FindStringIndex(t)
	if r.Type != "text" || !sameStyles(r.Styles, nil) || at == nil || strings.HasSuffix(t[:at[0]], `\`) {
		return runs
	}
	r.Text = strings.TrimRight(t[:at[0]], " \t") + " " + t[at[0]:]
	return append(slices.Clone(runs[:len(runs)-1]), r)
}

// lastBraces matches what may be a heading's attributes.
var lastBraces = regexp.MustCompile(`\A\{[^{}]*\}\s*\z`)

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
// they stand. lineStart says t opens a line of its block, and breaks that each
// line after a line break in it is one too. The bytes in keep (markBrackets)
// are written as they are. strict escapes a delimiter wherever it stands, and
// spells a backslash before a line break as an entity: goldmark takes `\\\` at a
// line's end for no break. The other bytes in marks are brackets that a
// backslash would show.
func escapeText(t string, lineStart, breaks, head, strict bool, keep, marks map[int]bool) string {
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
			esc = next == 0 || next == '\n' || escapable(next) || isReader(next) && !readFromText(t, i+1, head)
		case '`':
			esc = true
		case '[', ']':
			esc = true
		case '(':
			esc = prev == ']' && keep[i-1] // else the term mark is a link's text
		case '<':
			esc = isWord(next) || next == '/' || next == '!' || next == '?'
		case '*', '~':
			esc = strict || first || !space(prev) || !space(next)
		case '_':
			esc = strict || first || !(space(prev) && space(next)) && !(isWord(prev) && isWord(next))
		case '+', '-', '=', '>', '|':
			esc = first
		case '#':
			esc = first || next == 0 || head && beforeAnchor.MatchString(t[i:])
		case '!':
			esc = next == 0
		case '.', ')':
			esc = digits > 0 && (next == 0 || space(next))
		}
		if c == '\\' && next == '\n' && breaks && strict {
			b.WriteString(numeric(rune(c)))
			digits = -1
			continue
		}
		if marks[i] && !keep[i] {
			b.WriteString(numeric(rune(c)))
			digits = -1
			continue
		}
		if esc && !keep[i] {
			b.WriteByte('\\')
		}
		b.WriteByte(c)
		switch {
		case c == '\n' && breaks:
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
