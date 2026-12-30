package mdblocks

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/yuin/goldmark/ast"
	east "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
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
//
// It writes any blocks. What Markdown cannot hold, such as text under a
// paragraph, is not in what it writes: a person's blocks go through Save.
func Write(blocks []model.EditorBlock) ([]byte, error) {
	return newWriter(false, blocks).write(blocks)
}

// writer writes the blocks of one body.
type writer struct {
	strings.Builder
	attrs  bool              // the body's headings have attributes (Subject)
	tried  *int              // the length of all spellings tried
	exact  bool              // a URL that is not a link stays plain text
	labels map[string]string // the link and footnote definitions in its source blocks, by label
}

func newWriter(attrs bool, body []model.EditorBlock) *writer {
	w := &writer{attrs: attrs, tried: new(int), labels: map[string]string{}}
	w.define(body)
	return w
}

// define adds the definitions in bs to w's labels: text that names one would
// read as its link.
func (w *writer) define(bs []model.EditorBlock) {
	for _, b := range bs {
		w.define(b.Children)
		if b.Type != "source" {
			continue
		}
		md := sourceOf(b)
		if !strings.Contains(md, "]:") {
			continue
		}
		doc := parser.Parse(text.NewReader([]byte(md)))
		_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
			switch n := n.(type) {
			case *ast.LinkReferenceDefinition:
				if entering {
					w.labels[label(string(n.Label))] = "[" + string(n.Label) + "]: x"
				}
			case *east.Footnote:
				w.labels[label("^"+string(n.Ref))] = "[^" + string(n.Ref) + "]: x"
			}
			return ast.WalkContinue, nil
		})
	}
}

func (w *writer) write(blocks []model.EditorBlock) ([]byte, error) {
	for _, b := range blocks {
		if err := b.Validate(); err != nil {
			return nil, err
		}
	}
	w.Reset()
	w.writeBlocks(blocks, "", where{})
	if w.Len() == 0 {
		return nil, nil
	}
	w.WriteByte('\n')
	return []byte(w.String()), nil
}

func sourceOf(b model.EditorBlock) string {
	var p struct{ Markdown string }
	_ = json.Unmarshal(b.Props, &p)
	return p.Markdown
}

func isItem(b model.EditorBlock) bool {
	return b.Type == "bulletListItem" || b.Type == "numberedListItem" || b.Type == "checkListItem"
}

// writeBlocks writes blocks with every line after the first prefixed by
// indent. The first line's indentation is the caller's. in says what they are
// in, and what the first one follows.
func (w *writer) writeBlocks(blocks []model.EditorBlock, indent string, in where) {
	var prev *model.EditorBlock
	var list numbers
	gap := false // a block that Markdown has no text for is before this one
	for i := range blocks {
		b := &blocks[i]
		if !isVisible(*b) {
			gap = true
			continue
		}
		restarts := list.next(*b, gap)
		if prev != nil {
			in.under = isParagraph(*prev)
			w.WriteString(w.sep(*prev, *b, indent, restarts))
			w.WriteString(indent)
		}
		w.writeBlock(*b, indent, list, in)
		prev, gap = b, false
	}
}

// numbers is where the numbered list that is open stands.
type numbers struct {
	open bool
	item bool   // the last block is an item of it, and not source
	last int    // its last number
	mark string // what follows it, "." or ")"
}

// next takes in the next block that has text. The editor numbers an item one
// up from the item above it, and by its start after any other block, even one
// that Markdown has no text for. Where the open list would count on to another
// number, the item starts a list with the other mark, and next is true.
func (l *numbers) next(b model.EditorBlock, gap bool) bool {
	if b.Type == "source" {
		m := numberedSource.FindStringSubmatch(sourceOf(b))
		if m == nil {
			*l = numbers{}
			return false
		}
		n, _ := strconv.Atoi(m[1])
		if l.open && l.mark == m[2] {
			n = l.last + 1
		}
		*l = numbers{open: true, last: n, mark: m[2]}
		return false
	}
	if b.Type != "numberedListItem" {
		*l = numbers{}
		return false
	}
	start := startOf(b)
	switch {
	case !l.open:
		*l = numbers{last: start, mark: "."}
	case l.item && !gap || start == l.last+1:
		l.last++
	default:
		l.last, l.mark = start, map[string]string{".": ")", ")": "."}[l.mark]
		l.open, l.item = true, true
		return true
	}
	l.open, l.item = true, true
	return false
}

// numberedSource matches the source of a numbered item.
var numberedSource = regexp.MustCompile(`\A(\d{1,9})([.)])(?:[ \t\r\n]|\z)`)

// startOf is the number of an item that opens a list, as the editor shows it.
func startOf(b model.EditorBlock) int {
	var p struct{ Start *int }
	if _ = json.Unmarshal(b.Props, &p); p.Start == nil || *p.Start <= 0 {
		return 1
	}
	return *p.Start
}

// visible is bs without the blocks Markdown has no text for: empty paragraphs
// and blank source.
func (w *writer) visible(bs []model.EditorBlock) []model.EditorBlock {
	return slices.DeleteFunc(slices.Clone(bs), func(b model.EditorBlock) bool { return !isVisible(b) })
}

func isVisible(b model.EditorBlock) bool {
	return (b.Type != "paragraph" || len(glyphs(b.Content)) > 0) && (b.Type != "source" || strings.TrimSpace(sourceOf(b)) != "")
}

// isParagraph reports whether b is stored as a paragraph, or ends in one: a
// line that opens with a colon after it would define it.
func isParagraph(b model.EditorBlock) bool {
	if b.Type != "source" {
		return b.Type == "paragraph" || b.Type == "image"
	}
	md := []byte(sourceOf(b))
	last := parser.Parse(text.NewReader(md)).LastChild()
	return last != nil && (last.Kind() == ast.KindParagraph || last.Kind() == east.KindDefinitionList)
}

func (w *writer) sep(prev, next model.EditorBlock, indent string, restarts bool) string {
	if isItem(prev) && isItem(next) && !restarts {
		return "\n"
	}
	// Goldmark ends every open list at a blank line after an empty item, so
	// inside a list the next block follows that item directly. Indented code
	// would then be the empty item's own.
	if indent != "" && w.endsEmpty(prev) && !indentedCode(next) {
		return "\n"
	}
	return "\n\n"
}

// endsEmpty reports whether b's last line is a list marker alone.
func (w *writer) endsEmpty(b model.EditorBlock) bool {
	if !isItem(b) {
		return false
	}
	if kids := w.visible(b.Children); len(kids) > 0 {
		return w.endsEmpty(kids[len(kids)-1])
	}
	return b.Type != "checkListItem" && strings.Trim(w.writeText(b.Content, line{lead: "- "}), " \t") == ""
}

func indentedCode(b model.EditorBlock) bool {
	return b.Type == "source" && strings.HasPrefix(sourceOf(b), " ")
}

func (w *writer) writeBlock(b model.EditorBlock, indent string, list numbers, in where) {
	switch b.Type {
	case "paragraph":
		w.WriteString(breaks(w.writeText(b.Content, line{where: in}), indent))
	case "heading":
		var p struct {
			Level  int
			Anchor string
		}
		_ = json.Unmarshal(b.Props, &p)
		head := strings.Repeat("#", max(p.Level, 1))
		text := b.Content
		if p.Anchor != "" {
			text = splitCode(text, false)
			trimLines(text)
			text = append(text, model.InlineContent{Type: "text", Text: " {#" + p.Anchor + "}"})
		}
		if t := w.writeText(text, line{lead: "# ", where: in}); t != "" {
			head += " " + t
		}
		w.WriteString(head)
	case "bulletListItem", "numberedListItem", "checkListItem":
		// A paragraph in an item with no text is the item's text.
		if i := slices.IndexFunc(b.Children, isVisible); b.Type != "checkListItem" && len(glyphs(b.Content)) == 0 && i >= 0 && b.Children[i].Type == "paragraph" && len(w.visible(b.Children[i].Children)) == 0 {
			b.Content, b.Children = b.Children[i].Content, b.Children[i+1:]
		}
		marker := "- "
		if b.Type == "numberedListItem" {
			marker = strconv.Itoa(list.last) + list.mark + " "
		}
		lead := "- "
		if b.Type == "checkListItem" {
			lead = "- [ ] "
		}
		text := w.writeText(b.Content, line{lead: lead, where: where{callout: in.callout}})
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
		if len(w.visible(b.Children)) > 0 {
			child := indent + strings.Repeat(" ", len(marker))
			kids := &writer{attrs: w.attrs, tried: w.tried, exact: w.exact, labels: w.labels}
			kids.writeBlocks(b.Children, child, where{item: true, callout: in.callout, under: len(b.Content) > 0 || b.Type == "checkListItem"})
			switch {
			case text != "" && notUnderText.MatchString(kids.String()):
				w.WriteString("\n\n" + child)
			case text != "":
				w.WriteString(w.sep(b, w.visible(b.Children)[0], "", false) + child)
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
		code := plainText(b.Content)
		fence := strings.Repeat("`", max(3, longestRun(code, '`')+1))
		lang := p.Language
		if lang == "mermaid" {
			lang = "{mermaid}"
		}
		w.WriteString(fence + lang + "\n")
		// The last line's newline is the fence's, but code of blank lines alone
		// is written as it is: "" is no line.
		if strings.Trim(code, "\n") != "" {
			code += "\n"
		}
		for _, line := range strings.SplitAfter(code, "\n") {
			if line != "\n" && line != "" {
				w.WriteString(indent)
			}
			w.WriteString(line)
		}
		w.WriteString(indent + fence)
	case "quote":
		w.WriteString(breaks(strings.TrimRight("> "+w.writeText(b.Content, line{lead: "> "}), " "), indent+"> "))
	case "callout":
		var p struct{ Kind string }
		_ = json.Unmarshal(b.Props, &p)
		if p.Kind == "" {
			p.Kind = "note" // the editor's default
		}
		w.WriteString("::: {.callout-" + p.Kind + "}\n")
		// The callout's own line is its first paragraph, or a blank line when it is
		// empty and a paragraph follows.
		kids := b.Children
		if len(glyphs(b.Content)) > 0 {
			kids = append([]model.EditorBlock{{Type: "paragraph", Content: b.Content}}, kids...)
		}
		if visible := w.visible(kids); len(visible) > 0 {
			if len(glyphs(b.Content)) == 0 && visible[0].Type == "paragraph" {
				w.WriteString("\n") // the empty own line
			}
			w.WriteString(indent)
			w.writeBlocks(kids, indent, where{callout: true})
			w.WriteString("\n")
		}
		w.WriteString(indent + ":::")
	case "image":
		var p struct{ Caption, URL string }
		_ = json.Unmarshal(b.Props, &p)
		w.WriteString("![" + writeCaption(p.Caption) + "](" + dest(p.URL, false) + ")")
	case "table":
		w.writeTable(b.TableContent, indent)
	case "source":
		for i, line := range strings.Split(sourceOf(b), "\n") {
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

func (w *writer) writeTable(tc *model.TableContent, indent string) {
	if tc == nil {
		return
	}
	for i, row := range tc.Rows {
		if i > 0 {
			w.WriteString("\n" + indent)
		}
		cells := make([]string, len(row.Cells))
		for j, c := range row.Cells {
			cells[j] = w.writeCell(c.Content)
		}
		w.WriteString(strings.ReplaceAll("| "+strings.Join(cells, " | ")+" |", "  |", " |"))
		if i == 0 {
			w.WriteString("\n" + indent + strings.Repeat("|---", len(row.Cells)) + "|")
		}
	}
}

var styleOrder = []string{"bold", "italic", "strike"}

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

// writeLink writes l in a line where the styles in open are open.
func writeLink(r model.InlineContent, open []string, s spelling, l line) string {
	content := slices.Clone(r.Content)
	for i, c := range content {
		content[i].Styles = maps.Clone(c.Styles)
		for _, style := range open {
			delete(content[i].Styles, style)
		}
	}
	content = bareSpaces(content, false)
	s.around = false
	text := writeInline(content, s, line{cell: l.cell, link: true})
	if len(content) == 1 && len(content[0].Styles) == 0 {
		// Only a URL with a scheme or an email address is an autolink: <a.md> is not.
		t := content[0].Text
		if t == r.Href && util.FindURLIndex([]byte(t)) == len(t) ||
			(t == r.Href || "mailto:"+t == r.Href) && util.FindEmailIndex([]byte(t)) == len(t) {
			return "<" + t + ">"
		}
	}
	return "[" + text + "](" + dest(r.Href, l.cell) + ")"
}

// dest is u as a link's destination. A character that would end it, or end a
// table cell, is percent-encoded, which names the same target.
func dest(u string, cell bool) string {
	u = destChars.Replace(u)
	if n := len(u) - len(strings.TrimRight(u, `\`)); n%2 == 1 {
		u = u[:len(u)-1] + "%5C" // it would escape the bracket
	}
	if cell && escapePipes(u) != u {
		u = strings.ReplaceAll(u, "|", "%7C")
	}
	if strings.ContainsAny(u, " ()\t") {
		return "<" + u + ">"
	}
	return u
}

func codeSpan(t string) string {
	fence := strings.Repeat("`", longestRun(t, '`')+1)
	if strings.HasPrefix(t, "`") || strings.HasSuffix(t, "`") ||
		(strings.HasPrefix(t, " ") && strings.HasSuffix(t, " ") && strings.Trim(t, " \t") != "") {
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

// destChars are what a destination between <> cannot hold.
var destChars = strings.NewReplacer("<", "%3C", ">", "%3E", "\n", "%0A", "\r", "%0D")
