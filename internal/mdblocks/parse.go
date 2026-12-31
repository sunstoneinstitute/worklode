// Package mdblocks converts Markdown to the body editor's blocks
// (WL-REQ-1867). A construct in Worklode Markdown (WL-REQ-1871) becomes its
// block; any other construct becomes a `source` block holding its bytes.
package mdblocks

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/yuin/goldmark"
	emast "github.com/yuin/goldmark-emoji/ast"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	east "github.com/yuin/goldmark/extension/ast"
	gparser "github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"

	"github.com/sunstoneinstitute/worklode/internal/mdrender"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// Definition lists and footnotes are parsed only so they become `source`
// blocks. The footnote transformer is left out: it drops unreferenced
// definitions. mdrender.CalloutFence reads Quarto's callout fence.
func newParser(opts ...gparser.Option) gparser.Parser {
	md := goldmark.New(
		goldmark.WithExtensions(
			extension.Table, extension.Strikethrough, extension.Linkify, extension.TaskList,
			extension.DefinitionList, mdrender.Emoji, mdrender.CalloutFence,
		),
		goldmark.WithParserOptions(append(opts,
			gparser.WithBlockParsers(util.Prioritized(footnoteInPlace{extension.NewFootnoteBlockParser()}, 999)),
			gparser.WithInlineParsers(util.Prioritized(footnoteRef{}, 101)),
		)...),
	)
	p := md.Parser()
	// Last, so they reach the extensions' parsers.
	mdrender.Bounded.Extend(md)
	p.AddOptions(fixPositions{})
	return p
}

// fixPositions wraps every block parser in a positioned.
type fixPositions struct{}

func (fixPositions) SetParserOption(c *gparser.Config) {
	for i, v := range c.BlockParsers {
		c.BlockParsers[i].Value = positioned{v.Value.(gparser.BlockParser)}
	}
}

// fenceClose is the attribute that holds an offset on a code fence's closing line.
const fenceClose = "close"

// positioned makes the nodes its block parser opens start at their first byte.
// Goldmark puts a node at the line's start plus the block offset, and that
// offset also counts the spaces it pads the line with after a tab that a list
// marker or quote used in part. The node then starts up to three bytes late,
// which can be on the next line or past the end.
type positioned struct{ gparser.BlockParser }

func (p positioned) Open(parent ast.Node, reader text.Reader, pc gparser.Context) (ast.Node, gparser.State) {
	_, seg := reader.PeekLine()
	n, state := p.BlockParser.Open(parent, reader, pc)
	if n != nil {
		// Goldmark adds the offset after Open, and sets it again before it next reads it.
		pc.SetBlockOffset(pc.BlockOffset() - seg.Padding)
	}
	return n, state
}

// Continue records where a code fence closes, which goldmark does not: the
// line after a fence that its list item or quote ended may look like its end.
func (p positioned) Continue(n ast.Node, reader text.Reader, pc gparser.Context) gparser.State {
	_, seg := reader.PeekLine()
	state := p.BlockParser.Continue(n, reader, pc)
	if _, ok := n.(*ast.FencedCodeBlock); ok && state == gparser.Close {
		n.SetAttributeString(fenceClose, seg.Start)
	}
	return state
}

// SetOption passes on WithAttribute to the parsers that take it.
func (p positioned) SetOption(name gparser.OptionName, value any) {
	if so, ok := p.BlockParser.(gparser.SetOptioner); ok {
		so.SetOption(name, value)
	}
}

// footnoteInPlace leaves a footnote definition where it is written. Goldmark's
// parser moves each one to a list at the first one's place, and loses a
// definition nested in another.
type footnoteInPlace struct{ gparser.BlockParser }

func (p footnoteInPlace) Close(n ast.Node, _ text.Reader, pc gparser.Context) {
	defined := pc.ComputeIfAbsent(footnotes, func() any { return map[string]bool{} }).(map[string]bool)
	defined[string(n.(*east.Footnote).Ref)] = true
}

// footnotes holds the labels of the body's footnotes.
var footnotes = gparser.NewContextKey()

// footnoteRef reads `[^label]` as a reference to a footnote of the body.
// Goldmark's own parser goes through every definition for each reference.
type footnoteRef struct{}

func (footnoteRef) Trigger() []byte { return []byte{'!', '['} }

func (footnoteRef) Parse(parent ast.Node, block text.Reader, pc gparser.Context) ast.Node {
	line, seg := block.PeekLine()
	label := 2 // after `[^`, or after `![^`, which is text and a reference
	if line[0] == '!' {
		label = 3
	}
	if len(line) < label || line[label-1] != '^' {
		return nil
	}
	end := util.FindClosure(line[label:], '[', ']', false, false) //nolint:staticcheck // as goldmark's parser reads it
	defined, _ := pc.Get(footnotes).(map[string]bool)
	if end < 0 || !defined[string(line[label:label+end])] {
		return nil
	}
	block.Advance(label + end + 1)
	if line[0] == '!' {
		parent.AppendChild(parent, ast.NewTextSegment(seg.WithStop(seg.Start+1)))
	}
	return east.NewFootnoteLink(1)
}

var (
	parser = newParser()
	// attrParser reads `## Title {#id}` heading attributes (WL-REQ-1871).
	attrParser = newParser(gparser.WithAttribute())
)

// Option configures Parse.
type Option func(*config)

type config struct{ subject string }

// Subject names the body's subject: "doc", "rule" or "task". Heading
// attributes are read in document and rule bodies only; elsewhere, and when
// no subject is given, `{#id}` stays heading text.
func Subject(s string) Option { return func(c *config) { c.subject = s } }

// errTooDeep is parse's error for a body with more lists or quotes in each other
// than mdrender.Bounded reads.
var errTooDeep = errors.New("mdblocks: blocks nested too deep")

// parse returns md's top-level blocks, before Parse checks what a save keeps.
func parse(md []byte, opts ...Option) ([]model.EditorBlock, error) {
	var c config
	for _, o := range opts {
		o(&c)
	}
	p := parser
	if c.subject == "doc" || c.subject == "rule" {
		p = attrParser
	}
	pc := gparser.NewContext()
	doc := p.Parse(text.NewReader(md), gparser.WithContext(pc))
	if mdrender.TooDeep(pc) {
		return nil, errTooDeep
	}
	return blocks(md, doc.FirstChild()), nil
}

// blocks converts n and its following siblings. A list contributes its items.
func blocks(src []byte, n ast.Node) []model.EditorBlock {
	var out []model.EditorBlock
	inItem := n != nil && within(n, ast.KindListItem)
	for ; n != nil; n = n.NextSibling() {
		l, ok := n.(*ast.List)
		if !ok {
			b := block(src, n)
			if inItem {
				b = dedent(src, b)
			}
			out = append(out, b)
			continue
		}
		var items []model.EditorBlock
		for i, it := 0, l.FirstChild(); it != nil; i, it = i+1, it.NextSibling() {
			b := dedent(src, listItem(src, l, it, i))
			// The writer counts from 1 after a source item, so this item says its
			// number.
			if i > 0 && b.Type == "numberedListItem" && items[i-1].Type == "source" {
				b.Props = startProp(l.Start + i)
			}
			items = append(items, b)
		}
		if !inItem && tabIndented(src, items, false) {
			r := span(src, l)
			r.Start = lineStart(src, r.Start)
			items = []model.EditorBlock{source(src, r)}
		}
		out = append(out, items...)
	}
	return joinOverlaps(src, out, inItem)
}

// joinOverlaps returns sibling blocks in source order, with blocks whose
// ranges overlap joined as one source block, so no byte is saved twice.
// Goldmark takes a table out of the text around it, so a definition or an
// underlined heading whose text is above a table spans that table.
func joinOverlaps(src []byte, bs []model.EditorBlock, inItem bool) []model.EditorBlock {
	slices.SortStableFunc(bs, func(a, b model.EditorBlock) int { return cmp.Compare(a.Range.Start, b.Range.Start) })
	var out []model.EditorBlock
	for _, b := range bs {
		if len(out) == 0 || b.Range.Start >= out[len(out)-1].Range.End {
			out = append(out, b)
			continue
		}
		r := out[len(out)-1].Range
		r.End = max(r.End, b.Range.End)
		if inItem {
			b = dedent(src, source(src, r))
		} else {
			r.Start = lineStart(src, r.Start)
			b = source(src, r)
		}
		out[len(out)-1] = b
	}
	return out
}

// dedent moves a source block's later lines left by the column its first line
// starts at, so the writer can put the whole block at any indentation.
func dedent(src []byte, b model.EditorBlock) model.EditorBlock {
	col := b.Range.Start - lineStart(src, b.Range.Start)
	if b.Type != "source" || col == 0 {
		return b
	}
	lines := strings.Split(string(src[b.Range.Start:b.Range.End]), "\n")
	for i, l := range lines[1:] {
		lines[i+1] = l[min(col, len(l)-len(strings.TrimLeft(l, " "))):]
	}
	b.Props = sourceProps(strings.Join(lines, "\n"))
	return b
}

// tabIndented reports whether a source block in bs that dedent or the writer
// moves has a tab in a line's indentation: the tab's width changes with its
// column, and goldmark misplaces an item after one. The list around such a
// block is source as a whole. A top-level item at column 0 does not move.
func tabIndented(src []byte, bs []model.EditorBlock, nested bool) bool {
	return slices.ContainsFunc(bs, func(b model.EditorBlock) bool {
		from := lineStart(src, b.Range.Start)
		return b.Type == "source" && (nested || from < b.Range.Start) && tabIndent.Match(src[from:b.Range.End]) ||
			tabIndented(src, b.Children, true)
	})
}

// tabIndent matches a line with a tab in its indentation or after its list markers.
var tabIndent = regexp.MustCompile(`(?m)^(?: |[-*+]|\d+[.)])*\t`)

func block(src []byte, n ast.Node) model.EditorBlock {
	r := span(src, n)
	switch n := n.(type) {
	case *ast.Paragraph, *ast.TextBlock:
		if !inProfile(src, n, false) {
			break
		}
		if img, ok := soleImage(n); ok {
			return image(src, img, r)
		}
		return model.EditorBlock{Type: "paragraph", Range: r, Content: inline(src, n)}
	case *ast.Heading:
		if !isATX(n) || !inProfile(src, n, false) {
			break
		}
		// An `{#id}` attribute is the only one Worklode Markdown lists.
		id, _ := n.AttributeString("id")
		anchor, _ := id.([]byte)
		if len(n.Attributes()) > 1 || (len(n.Attributes()) == 1 && anchor == nil) {
			break
		}
		return model.EditorBlock{Type: "heading", Range: r, Content: inline(src, n), Props: props(struct {
			Level  int    `json:"level"`
			Anchor string `json:"anchor,omitempty"`
		}{n.Level, string(anchor)})}
	case *mdrender.CalloutNode:
		return model.EditorBlock{Type: "callout", Range: r, Children: blocks(src, n.FirstChild()), Props: props(struct {
			Kind string `json:"kind"`
		}{n.Name})}
	case *ast.FencedCodeBlock:
		// A code block holds a language only.
		if n.Info != nil && !bytes.Equal(bytes.TrimSpace(n.Info.Segment.Value(src)), n.Language(src)) {
			break
		}
		b := model.EditorBlock{Type: "codeBlock", Range: r}
		if lang := codeLang(string(n.Language(src))); lang != "" {
			b.Props = props(struct {
				Language string `json:"language"`
			}{lang})
		}
		for i := 0; i < n.Lines().Len(); i++ {
			s := n.Lines().At(i)
			b.Content = append(b.Content, model.InlineContent{Type: "text", Text: string(s.Value(src)), Offset: s.Start})
		}
		return b
	case *ast.Blockquote:
		// A quote block holds inline content only, so a quote of anything but
		// one paragraph is source.
		p, ok := n.FirstChild().(*ast.Paragraph)
		if !ok || p.NextSibling() != nil || !inProfile(src, p, false) {
			break
		}
		return model.EditorBlock{Type: "quote", Range: r, Content: inline(src, p)}
	case *east.Table:
		return table(src, n, r)
	}
	return source(src, r)
}

// codeLang is the language a code fence names: go for `go`, `{go}` and `{.go}`.
func codeLang(word string) string {
	if in, ok := strings.CutPrefix(word, "{"); ok && strings.HasSuffix(in, "}") {
		return strings.TrimPrefix(strings.TrimSuffix(in, "}"), ".")
	}
	return word
}

func image(src []byte, img *ast.Image, r model.ByteRange) model.EditorBlock {
	return model.EditorBlock{Type: "image", Range: r, Props: props(struct {
		Caption string `json:"caption"`
		URL     string `json:"url"`
	}{plainText(inline(src, img)), string(img.Destination)})}
}

func listItem(src []byte, l *ast.List, it ast.Node, index int) model.EditorBlock {
	r := span(src, it)
	b := model.EditorBlock{Type: "bulletListItem", Range: r}
	if l.IsOrdered() {
		b.Type = "numberedListItem"
		if index == 0 && l.Start != 1 {
			b.Props = startProp(l.Start)
		}
	}
	rest := it.FirstChild()
	if rest != nil && (rest.Kind() == ast.KindTextBlock || rest.Kind() == ast.KindParagraph) {
		if !inProfile(src, rest, false) {
			return source(src, r)
		}
		if cb, ok := rest.FirstChild().(*east.TaskCheckBox); ok {
			b.Type = "checkListItem"
			b.Props = props(struct {
				Checked bool `json:"checked"`
			}{cb.IsChecked})
		}
		// An image is a block, so an item that opens with one has no text.
		if img, ok := soleImage(rest); ok {
			b.Children = append(b.Children, image(src, img, span(src, rest)))
		} else {
			b.Content = inline(src, rest)
		}
		rest = rest.NextSibling()
	}
	b.Children = append(b.Children, blocks(src, rest)...)
	return b
}

// table is t as a table block. It is source when a row holds text after the
// header's last column: the table parser drops that text, so a block of its
// cells would lose it on a save.
func table(src []byte, t *east.Table, r model.ByteRange) model.EditorBlock {
	one := 1
	tc := &model.TableContent{Type: "tableContent", ColumnWidths: make([]*int, len(t.Alignments)), HeaderRows: &one}
	for row := t.FirstChild(); row != nil; row = row.NextSibling() {
		var tr model.TableRow
		for cell := row.FirstChild(); cell != nil; cell = cell.NextSibling() {
			if !inProfile(src, cell, true) {
				return source(src, r)
			}
			tr.Cells = append(tr.Cells, model.TableCell{Content: inline(src, cell)})
		}
		if l := row.LastChild().Lines(); l.Len() > 0 {
			end := l.At(0).Stop
			if len(bytes.Trim(src[end:lineEnd(src, end)], "| \t\r")) > 0 {
				return source(src, r)
			}
		}
		tc.Rows = append(tc.Rows, tr)
	}
	return model.EditorBlock{Type: "table", Range: r, TableContent: tc}
}

// source is r as a source block. It leaves out blank lines at the end, which an
// unclosed <pre> or fence in a list takes in: the writer adds one there itself,
// so they would grow on each save.
func source(src []byte, r model.ByteRange) model.EditorBlock {
	r.End = r.Start + textEnd(src[r.Start:r.End])
	return model.EditorBlock{Type: "source", Range: r, Props: sourceProps(string(src[r.Start:r.End]))}
}

// textEnd is the end of md's last line that is not blank.
func textEnd(md []byte) int {
	return lineEnd(md, len(bytes.TrimRight(md, " \t\r\n")))
}

func sourceProps(md string) json.RawMessage {
	return props(struct {
		Markdown string `json:"markdown"`
	}{md})
}

func startProp(n int) json.RawMessage {
	return props(struct {
		Start int `json:"start"`
	}{n})
}

func props(v any) json.RawMessage {
	b, _ := json.Marshal(v) // props are flat structs of strings, ints and bools
	return b
}

// inProfile reports whether a save keeps all of n's inline content
// (WL-REQ-1867): every node is one inline converts and the writer can spell
// (WL-REQ-1871). A node of any other kind, such as raw HTML, a footnote
// reference, an image among text or a link with no text but hard breaks (the
// editor drops it), makes n's block source.
func inProfile(src []byte, n ast.Node, cell bool) bool {
	ok := true
	_ = ast.Walk(n, func(c ast.Node, _ bool) (ast.WalkStatus, error) {
		switch c := c.(type) {
		case *ast.Text, *ast.Emphasis, *east.Strikethrough, *emast.Emoji, *east.TaskCheckBox:
		case *ast.AutoLink:
			ok = !within(c, ast.KindLink) // a link run holds text only
		case *ast.Link:
			ok = hasText(src, c) && storable(c.Destination, c.Title)
		case *ast.Image:
			ok = isImageBlock(n, c)
		case *ast.RawHTML:
			ok = cell && isBr(src, c) // a hard break
		case *ast.CodeSpan:
			first, last := c.FirstChild(), c.LastChild()
			if first != nil && bytes.ContainsAny(src[first.(*ast.Text).Segment.Start:last.(*ast.Text).Segment.Stop], "\n") {
				ok = false // a code span over more than one line
			}
		default:
			ok = c == n
		}
		if !ok {
			return ast.WalkStop, nil
		}
		return ast.WalkContinue, nil
	})
	return ok
}

// hasText reports whether l's text is more than hard line breaks.
func hasText(src []byte, l *ast.Link) bool {
	c := inlineConv{src: src, end: l.Pos()}
	c.walk(l, nil)
	c.flush()
	return strings.Trim(plainText(c.out), "\n") != ""
}

// within reports whether n has an ancestor of the given kind.
func within(n ast.Node, kind ast.NodeKind) bool {
	for p := n.Parent(); p != nil; p = p.Parent() {
		if p.Kind() == kind {
			return true
		}
	}
	return false
}

// storable reports whether the writer can spell a link or image to d: it writes no
// title, and d must read back as itself.
func storable(d, title []byte) bool {
	md := []byte("[x](" + dest(string(d)) + ")")
	l, ok := parser.Parse(text.NewReader(md)).FirstChild().FirstChild().(*ast.Link)
	return ok && len(title) == 0 && bytes.Equal(l.Destination, d)
}

// isImageBlock reports whether img, in paragraph p, becomes an image block:
// it is all of p, p is not a quote's text, and the block's plain caption and
// URL hold everything img has.
func isImageBlock(p ast.Node, img *ast.Image) bool {
	sole, ok := soleImage(p)
	if !ok || sole != img || p.Kind() != ast.KindParagraph && p.Kind() != ast.KindTextBlock || p.Parent().Kind() == ast.KindBlockquote {
		return false
	}
	for c := img.FirstChild(); c != nil; c = c.NextSibling() {
		if t, ok := c.(*ast.Text); ok && t.HardLineBreak() || !ok && c.Kind() != emast.KindEmoji {
			return false
		}
	}
	return storable(img.Destination, img.Title)
}

// isBr reports whether h is a <br>, <br/> or <br /> tag.
func isBr(src []byte, h *ast.RawHTML) bool {
	if h.Segments.Len() != 1 {
		return false
	}
	seg := h.Segments.At(0)
	switch string(seg.Value(src)) {
	case "<br>", "<br/>", "<br />":
		return true
	}
	return false
}

// soleImage returns p's image when it is p's only content.
func soleImage(p ast.Node) (*ast.Image, bool) {
	img, ok := p.FirstChild().(*ast.Image)
	return img, ok && img.NextSibling() == nil
}

func plainText(runs []model.InlineContent) string {
	var b strings.Builder
	for _, r := range runs {
		b.WriteString(r.Text)
	}
	return b.String()
}

// span is n's byte range: from its first byte to the end of the line holding
// its last byte.
func span(src []byte, n ast.Node) model.ByteRange {
	start := first(n)
	if _, ok := n.(*ast.CodeBlock); ok {
		// Indented code keeps its indentation, but not its list item's.
		start = max(lineStart(src, start), start-4)
	}
	return model.ByteRange{Start: start, End: lineEnd(src, last(src, n))}
}

// first is the lowest offset n or a descendant starts at. A definition list's
// node starts at its first definition, after its term, and a table's at the
// paragraph text above its header row.
func first(n ast.Node) int {
	if t, ok := n.(*east.Table); ok {
		return first(t.FirstChild())
	}
	m := n.Pos()
	if n.Type() == ast.TypeBlock && n.Lines().Len() > 0 {
		m = minPos(m, n.Lines().At(0).Start)
	}
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		if c.Type() == ast.TypeBlock {
			m = minPos(m, first(c))
		}
	}
	return m
}

func minPos(a, b int) int {
	if a < 0 || (b >= 0 && b < a) {
		return b
	}
	return a
}

// last is an offset on the last line of n: its last segment, a descendant's,
// or the line after it that closes a fence, underlines a setext heading or
// delimits a table's header row.
// A closed callout fence ends on its closing line. It is -1 for a cell the
// table parser adds to a short row, which has no source.
func last(src []byte, n ast.Node) int {
	if c, ok := n.(*mdrender.CalloutNode); ok && c.Close > 0 {
		return c.Close
	}
	m := n.Pos()
	if n.Type() == ast.TypeBlock {
		if l := n.Lines(); l.Len() > 0 {
			s := l.At(l.Len() - 1)
			m = max(m, s.Start, s.Stop-1)
		}
	}
	if t, ok := n.(*ast.Text); ok {
		m = max(m, t.Segment.Stop-1)
	}
	if c, ok := n.AttributeString(fenceClose); ok && n.Kind() == ast.KindFencedCodeBlock {
		return c.(int)
	}
	if h, ok := n.(*ast.HTMLBlock); ok && h.HasClosure() {
		m = max(m, h.ClosureLine.Start)
	}
	if t, ok := n.PreviousSibling().(*east.Table); ok && n.Kind() == ast.KindHeading && first(n) < first(t) {
		m = last(src, t) // a table taken out of a heading's text is above its underline
	}
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		m = max(m, last(src, c))
	}
	if m < 0 {
		return m
	}
	switch n := n.(type) {
	case *ast.Heading:
		if isATX(n) {
			return m
		}
	case *east.Table:
		if n.ChildCount() > 1 { // no body row: the delimiter row is last
			return m
		}
	default:
		return m
	}
	if next := lineEnd(src, m) + 1; next < len(src) {
		return next
	}
	return m
}

// isATX reports whether h is a `#` heading, not an underlined one, which
// starts at its text.
func isATX(h *ast.Heading) bool {
	return h.Lines().Len() == 0 || h.Pos() < h.Lines().At(0).Start
}

func lineStart(src []byte, i int) int {
	return bytes.LastIndexByte(src[:i], '\n') + 1
}

func lineEnd(src []byte, i int) int {
	if j := bytes.IndexByte(src[i:], '\n'); j >= 0 {
		return i + j
	}
	return len(src)
}
