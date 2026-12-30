package mdblocks

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/yuin/goldmark/util"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// Normalize is Write(Parse(md)), the stored form of a body (WL-REQ-1867).
// It returns md unchanged when md's blocks cannot be written.
func Normalize(md []byte) []byte {
	_, out, err := guard(md)
	if err != nil {
		return md
	}
	return out
}

// Write returns the stored spelling of blocks (WL-REQ-1871): each paragraph
// and list item on one line except at a hard line break, a blank line between blocks except between list
// items, children indented to their list item's text. Run text is literal:
// where it would read as markup, it is written with backslash escapes
// (escape.go).
func Write(blocks []model.EditorBlock) ([]byte, error) {
	for _, b := range blocks {
		if err := b.Validate(); err != nil {
			return nil, err
		}
	}
	var w strings.Builder
	writeBlocks(&w, blocks, "")
	if w.Len() == 0 {
		return nil, nil
	}
	w.WriteByte('\n')
	return []byte(w.String()), nil
}

func isItem(b model.EditorBlock) bool {
	return b.Type == "bulletListItem" || b.Type == "numberedListItem" || b.Type == "checkListItem"
}

// writeBlocks writes blocks with every line after the first prefixed by
// indent. The first line's indentation is the caller's.
func writeBlocks(w *strings.Builder, blocks []model.EditorBlock, indent string) {
	number := 0
	for i, b := range blocks {
		if i > 0 {
			w.WriteString(sep(blocks[i-1], b, indent))
			w.WriteString(indent)
		}
		if b.Type == "numberedListItem" {
			var p struct{ Start int }
			_ = json.Unmarshal(b.Props, &p)
			switch {
			case p.Start != 0:
				number = p.Start
			case i == 0 || blocks[i-1].Type != "numberedListItem":
				number = 1
			default:
				number++
			}
		}
		writeBlock(w, b, indent, number)
	}
}

func sep(prev, next model.EditorBlock, indent string) string {
	if isItem(prev) && isItem(next) {
		return "\n"
	}
	// Goldmark ends every open list at a blank line after an empty item, so
	// inside a list the next block follows that item directly. Indented code
	// would then be the empty item's own.
	if indent != "" && endsEmpty(prev) && !indentedCode(next) {
		return "\n"
	}
	return "\n\n"
}

// endsEmpty reports whether b's last line is a list marker alone.
func endsEmpty(b model.EditorBlock) bool {
	if !isItem(b) {
		return false
	}
	if n := len(b.Children); n > 0 {
		return endsEmpty(b.Children[n-1])
	}
	return b.Type != "checkListItem" && strings.TrimSpace(writeText(b.Content, "- ")) == ""
}

func indentedCode(b model.EditorBlock) bool {
	var p struct{ Markdown string }
	_ = json.Unmarshal(b.Props, &p)
	return b.Type == "source" && strings.HasPrefix(p.Markdown, " ")
}

func writeBlock(w *strings.Builder, b model.EditorBlock, indent string, number int) {
	switch b.Type {
	case "paragraph":
		w.WriteString(breaks(writeText(b.Content, ""), indent))
	case "heading":
		var p struct {
			Level  int
			Anchor string
		}
		_ = json.Unmarshal(b.Props, &p)
		line := strings.Repeat("#", max(p.Level, 1))
		if t := writeText(b.Content, "# "); t != "" {
			line += " " + t
		}
		if p.Anchor != "" {
			line += " {#" + p.Anchor + "}"
		}
		w.WriteString(line)
	case "bulletListItem", "numberedListItem", "checkListItem":
		marker := "- "
		if b.Type == "numberedListItem" {
			marker = strconv.Itoa(number) + ". "
		}
		lead := "- "
		if b.Type == "checkListItem" {
			lead = "- [ ] "
		}
		text := writeText(b.Content, lead)
		if b.Type == "checkListItem" {
			var p struct{ Checked bool }
			_ = json.Unmarshal(b.Props, &p)
			box := "[ ] "
			if p.Checked {
				box = "[x] "
			}
			text = box + text
		}
		w.WriteString(breaks(strings.TrimRight(marker+text, " "), indent+strings.Repeat(" ", len(marker))))
		if len(b.Children) > 0 {
			child := indent + strings.Repeat(" ", len(marker))
			var kids strings.Builder
			writeBlocks(&kids, b.Children, child)
			switch {
			case text != "" && notUnderText.MatchString(kids.String()):
				w.WriteString("\n\n" + child)
			case text != "":
				w.WriteString(sep(b, b.Children[0], "") + child)
			// A blank line after a bare marker ends the item, so the first
			// child opens on the marker's line, or on the next one when it
			// starts with a space, or with a dash after a "- " marker: "- ---"
			// is a thematic break.
			case strings.IndexAny(kids.String(), " \t") == 0,
				marker == "- " && strings.HasPrefix(kids.String(), "-"):
				w.WriteString("\n" + child)
			default:
				w.WriteString(" ")
			}
			w.WriteString(kids.String())
		}
	case "codeBlock":
		var p struct{ Language string }
		_ = json.Unmarshal(b.Props, &p)
		var body strings.Builder
		for _, r := range b.Content {
			body.WriteString(r.Text)
		}
		code := body.String()
		fence := strings.Repeat("`", max(3, longestRun(code, '`')+1))
		lang := p.Language
		if lang == "mermaid" {
			lang = "{mermaid}"
		}
		w.WriteString(fence + lang + "\n")
		for _, line := range strings.SplitAfter(code, "\n") {
			if line == "" {
				continue
			}
			if line != "\n" {
				w.WriteString(indent)
			}
			w.WriteString(line)
		}
		if code != "" && !strings.HasSuffix(code, "\n") {
			w.WriteByte('\n')
		}
		w.WriteString(indent + fence)
	case "quote":
		w.WriteString(breaks(strings.TrimRight("> "+writeText(b.Content, "> "), " "), indent+"> "))
	case "callout":
		var p struct{ Kind string }
		_ = json.Unmarshal(b.Props, &p)
		w.WriteString("::: {.callout-" + p.Kind + "}\n")
		if len(b.Children) > 0 {
			w.WriteString(indent)
			writeBlocks(w, b.Children, indent)
			w.WriteString("\n")
		}
		w.WriteString(indent + ":::")
	case "image":
		var p struct{ Caption, URL string }
		_ = json.Unmarshal(b.Props, &p)
		w.WriteString("![" + writeCaption(p.Caption) + "](" + dest(p.URL) + ")")
	case "table":
		writeTable(w, b.TableContent, indent)
	case "source":
		var p struct{ Markdown string }
		_ = json.Unmarshal(b.Props, &p)
		for i, line := range strings.Split(p.Markdown, "\n") {
			if i > 0 {
				w.WriteByte('\n')
				if line != "" {
					w.WriteString(indent)
				}
			}
			w.WriteString(line)
		}
	}
}

// notUnderText matches an item that needs a blank line between it and text
// above: a bare "-" underlines the text as a heading, and any other empty item
// or a number but 1 continues it.
var notUnderText = regexp.MustCompile(`\A(?:(?:-|\d+\.)(?:\n|\z)|(?:[2-9]|\d{2,})\. )`)

func writeTable(w *strings.Builder, tc *model.TableContent, indent string) {
	if tc == nil {
		return
	}
	for i, row := range tc.Rows {
		if i > 0 {
			w.WriteString("\n" + indent)
		}
		cells := make([]string, len(row.Cells))
		for j, c := range row.Cells {
			cells[j] = writeCell(c.Content)
		}
		w.WriteString(strings.ReplaceAll("| "+strings.Join(cells, " | ")+" |", "  |", " |"))
		if i == 0 {
			w.WriteString("\n" + indent + strings.Repeat("|---", len(row.Cells)) + "|")
		}
	}
}

var styleOrder = []string{"bold", "italic", "strike"}

var delim = map[string]string{"bold": "**", "italic": "*", "strike": "~~"}

// breaks writes each hard line break in line as a backslash before the
// newline (WL-1423), the next line prefixed by indent. A break at the end has
// no line to break before and is dropped.
func breaks(line, indent string) string {
	line = strings.TrimRight(line, "\n")
	lines := strings.Split(line, "\n")
	for i := range lines[1:] {
		lines[i+1] = strings.TrimLeft(lines[i+1], " \t") // Markdown drops it
	}
	return strings.Join(lines, "\\\n"+indent)
}

// writeInline writes runs on one line, except a hard line break, which stays
// "\n" outside a code span and a table cell, where it is "<br>". Emphasis delimiters nest: a style
// that runs on longer is opened first, so it closes last. In a table cell an unescaped
// pipe is escaped: the table parser drops the backslash inside a code span.
// lineStart says runs open a line, and inLink that they are a link's text.
func writeInline(runs []model.InlineContent, s spelling, cell, lineStart, inLink bool) string {
	runs = mergeText(runs)
	var b strings.Builder
	var open []string
	keep := make([]map[int]bool, len(runs))
	if s.esc {
		keep = markBrackets(runs, inLink)
	}
	closeTo := func(styles map[string]bool) {
		for len(open) > 0 && !keepAll(open, styles) {
			b.WriteString(delim[open[len(open)-1]])
			open = open[:len(open)-1]
		}
	}
	// around is the styles of link i that open or stay open outside it. A
	// delimiter between a link and a word would not read as one.
	around := func(i int) map[string]bool {
		styles := map[string]bool{}
		if !s.around {
			return styles
		}
		for style := range shared(runs[i]) {
			next := i+1 < len(runs) && shared(runs[i+1])[style]
			if slices.Contains(open, style) {
				styles[style] = next || i+1 == len(runs) || runs[i+1].Type == "link" || !isWord(runs[i+1].Text[0])
			} else {
				styles[style] = next && (b.Len() == 0 || !isWord(b.String()[b.Len()-1]))
			}
		}
		return styles
	}
	for i, r := range runs {
		styles := r.Styles
		if r.Type == "link" {
			styles = around(i)
		}
		closeTo(styles)
		var add []string
		for _, s := range styleOrder {
			if styles[s] && !slices.Contains(open, s) {
				add = append(add, s)
			}
		}
		slices.SortStableFunc(add, func(x, y string) int { return lasts(runs[i:], y) - lasts(runs[i:], x) })
		for _, s := range add {
			b.WriteString(delim[s])
			open = append(open, s)
		}
		if r.Type == "link" {
			b.WriteString(writeLink(r, open, s, cell))
			continue
		}
		text := r.Text
		if r.Styles["code"] {
			text = strings.ReplaceAll(text, "\n", " ")
		}
		if s.esc && !r.Styles["code"] {
			text = escapeText(text, lineStart && i == 0, keep[i])
		}
		switch {
		case cell && r.Styles["code"]:
			text = strings.ReplaceAll(text, "|", `\|`) // a backslash before it is the code's own
		case cell:
			text = strings.ReplaceAll(escapePipes(text), "\n", "<br>")
		}
		if r.Styles["code"] {
			text = codeSpan(text)
		}
		b.WriteString(text)
	}
	closeTo(nil)
	return b.String()
}

// escapePipes escapes each pipe an odd run of backslashes does not already.
func escapePipes(t string) string {
	var b strings.Builder
	slashes := 0
	for i := 0; i < len(t); i++ {
		if t[i] == '|' && slashes%2 == 0 {
			b.WriteByte('\\')
		}
		if t[i] == '\\' {
			slashes++
		} else {
			slashes = 0
		}
		b.WriteByte(t[i])
	}
	return b.String()
}

func keepAll(open []string, keep map[string]bool) bool {
	for _, s := range open {
		if !keep[s] {
			return false
		}
	}
	return true
}

// shared is the styles of all r's text, but not code, which goes inside a link.
func shared(r model.InlineContent) map[string]bool {
	if r.Type != "link" {
		return r.Styles
	}
	styles := map[string]bool{}
	for _, s := range styleOrder {
		styles[s] = len(r.Content) > 0
		for _, c := range r.Content {
			styles[s] = styles[s] && c.Styles[s]
		}
		if !styles[s] {
			delete(styles, s)
		}
	}
	return styles
}

// lasts counts the leading runs carrying style s.
func lasts(runs []model.InlineContent, s string) int {
	n := 0
	for _, r := range runs {
		if !shared(r)[s] {
			break
		}
		n++
	}
	return n
}

// writeLink writes l in a line where the styles in open are open.
func writeLink(l model.InlineContent, open []string, s spelling, cell bool) string {
	content := slices.Clone(l.Content)
	for i, r := range content {
		content[i].Styles = maps.Clone(r.Styles)
		for _, style := range open {
			delete(content[i].Styles, style)
		}
	}
	text := writeInline(content, spelling{esc: s.esc}, cell, false, true)
	if len(content) == 1 && len(content[0].Styles) == 0 {
		// Only a URL with a scheme or an email address is an autolink: <a.md> is not.
		t := content[0].Text
		if t == l.Href && util.FindURLIndex([]byte(t)) == len(t) ||
			(t == l.Href || "mailto:"+t == l.Href) && util.FindEmailIndex([]byte(t)) == len(t) {
			return "<" + t + ">"
		}
	}
	href := dest(l.Href)
	if cell {
		href = escapePipes(href)
	}
	return "[" + text + "](" + href + ")"
}

func dest(u string) string {
	if strings.ContainsAny(u, " ()<>") {
		return "<" + u + ">"
	}
	return u
}

func codeSpan(t string) string {
	fence := strings.Repeat("`", longestRun(t, '`')+1)
	if strings.HasPrefix(t, "`") || strings.HasSuffix(t, "`") ||
		(strings.HasPrefix(t, " ") && strings.HasSuffix(t, " ") && strings.Trim(t, " ") != "") {
		t = " " + t + " "
	}
	return fence + t + fence
}

func longestRun(s string, c byte) int {
	best, n := 0, 0
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			n++
			best = max(best, n)
		} else {
			n = 0
		}
	}
	return best
}
