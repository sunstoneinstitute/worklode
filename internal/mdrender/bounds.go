package mdrender

import (
	"bytes"

	"github.com/yuin/goldmark"
	gast "github.com/yuin/goldmark/ast"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// Bounded keeps the time and memory goldmark takes in line with a body's
// length. A body may be 1 MiB, and goldmark takes minutes over one of nothing
// but "[x](" or "*a_ ", which it reads again from each link or mark that nothing
// closes. It also goes through every open quote and callout for each line, and
// it fills each row of a table up to the header's width, so 30 KiB of a wide
// header over empty rows takes more memory than a server has. With Bounded a
// paragraph, table or heading that would cost that much is plain text, and
// what would open more than maxDepth deep is text. No body a person writes comes
// near either.
//
// It wraps every block parser, so it has to be the last extension.
var Bounded goldmark.Extender = boundedExtension{}

// maxDepth is how many blocks may be open around another. A list counts twice,
// for itself and its item.
const maxDepth = 64

// What the paragraphs of one parse may cost together: baseCost, and costPerByte
// for each byte of the body. A cost of 1 is about one byte that goldmark reads
// more than once.
const (
	baseCost    = 1 << 26
	costPerByte = 1 << 10
	// pairCost is what it costs to compare two emphasis marks.
	pairCost = 5
	// cellCost is what a table's cell that is not in the source costs.
	cellCost = 1 << 12
)

// textCost is about what goldmark reads more than once to find the links,
// emphasis, code and HTML in the text of lines.
func textCost(src []byte, lines ...text.Segment) int {
	cost, size, marks, scans := 0, 0, 0, 0
	for _, line := range lines {
		b := line.Value(src)
		size += len(b)
		// Where, reading back from the end of the line, the last of these was:
		// a link's address runs to a space, or in <> to a >, and each mark in a
		// word starts another search for an email address to the word's end.
		space, angle, word := len(b), len(b), len(b)
		inWord := 0 // marks in this word
		for i := len(b) - 1; i >= 0; i-- {
			next, prev := byte(0), byte(0)
			if i+1 < len(b) {
				next = b[i+1]
			}
			if i > 0 {
				prev = b[i-1]
			}
			c := b[i]
			if !isEmailByte(c) {
				cost += inWord * (word - i)
				word, inWord = i, 0
			}
			switch c {
			case ' ', '\t', '\n', '\r':
				space = i
			case '>':
				if prev != '\\' {
					angle = i
				}
			case '(':
				if prev == ']' {
					cost += space - i
				}
			case '<':
				if next == '!' || next == '?' {
					scans++ // for the end of a comment
				}
				if t := bytes.TrimRight(b[max(0, i-8):i], " \t"); len(t) == 0 || t[len(t)-1] == '(' {
					cost += angle - i
				}
			case '`':
				inWord++
				if prev == '\\' {
					scans++ // for the end of a code span that is one tick shorter
				}
			case '*', '_', '~':
				inWord++
				if c != prev {
					marks++
				}
			}
		}
		cost += inWord * word
	}
	return cost + marks*marks*pairCost + scans*size
}

// isEmailByte reports whether c may stand before the @ of an email address.
func isEmailByte(c byte) bool {
	return c >= '0' && c <= '9' || c|0x20 >= 'a' && c|0x20 <= 'z' || bytes.IndexByte([]byte(".!#$%&'*+/=?^_`{|}~-"), c) >= 0
}

// costLeft holds what the paragraphs still to come may cost, and costOfLines
// what boundLines last took from it for text.
var costLeft, costOfLines = parser.NewContextKey(), parser.NewContextKey()

// afford takes cost from what is left, and reports whether there was enough.
func afford(pc parser.Context, src []byte, cost int) bool {
	left, ok := pc.Get(costLeft).(int)
	if !ok {
		left = baseCost + costPerByte*len(src)
	}
	ok = cost <= left
	if ok {
		left -= cost
	}
	pc.Set(costLeft, left)
	return ok
}

// plainNode is a paragraph or heading left as plain text. Goldmark reads no
// markup in a raw node.
type plainNode struct{ gast.BaseBlock }

var kindPlain = gast.NewNodeKind("PlainText")

func (n *plainNode) Kind() gast.NodeKind { return kindPlain }
func (n *plainNode) IsRaw() bool         { return true }

func (n *plainNode) Dump(source []byte, level int) { gast.DumpHelper(n, source, level, nil, nil) }

func makePlain(n gast.Node) {
	p := &plainNode{}
	p.SetPos(n.Pos())
	p.SetLines(n.Lines())
	p.SetBlankPreviousLines(n.HasBlankPreviousLines())
	n.Parent().ReplaceChild(n.Parent(), n, p)
}

func renderPlain(w util.BufWriter, source []byte, n gast.Node, entering bool) (gast.WalkStatus, error) {
	if entering {
		_, _ = w.WriteString("<p>")
		for i := range n.Lines().Len() {
			line := n.Lines().At(i)
			_, _ = w.Write(util.EscapeHTML(line.Value(source)))
		}
	} else {
		_, _ = w.WriteString("</p>\n")
	}
	return gast.WalkContinue, nil
}

// boundLines is a paragraph transformer that runs before the ones that take
// link definitions and tables out of a paragraph. A table's cell is read on
// its own, so here each line has a cost of its own. To that comes what the
// transformers themselves do: goldmark moves the lines that are left once for
// each link definition, and adds the cells a table's rows lack.
type boundLines struct{}

func (boundLines) Transform(n *gast.Paragraph, reader text.Reader, pc parser.Context) {
	src, lines := reader.Source(), n.Lines()
	cells, moves, pipes, columns := 0, 0, 0, 0
	for i := range lines.Len() {
		line := lines.At(i)
		cells += textCost(src, line)
		b := line.Value(src)
		p := bytes.Count(b, []byte("|"))
		pipes += p
		if len(bytes.Trim(b, "|:- \t\r\n")) == 0 { // may be the line under a table's header
			columns = max(columns, p+1)
		}
		if i == 0 && bytes.HasPrefix(bytes.TrimLeft(b, " "), []byte("[")) {
			moves = lines.Len() * lines.Len()
		}
	}
	cells += cellCost * max(0, columns*lines.Len()-pipes)
	if !afford(pc, src, moves) || !afford(pc, src, cells) {
		makePlain(n)
		return
	}
	pc.Set(costOfLines, cells)
}

// boundText is a paragraph transformer that runs last: what is left is no
// table, and is read as one text.
type boundText struct{}

func (boundText) Transform(n *gast.Paragraph, reader text.Reader, pc parser.Context) {
	afford(pc, reader.Source(), -pc.Get(costOfLines).(int))
	boundNode(n, reader, pc)
}

func boundNode(n gast.Node, reader text.Reader, pc parser.Context) {
	src := reader.Source()
	if n.Parent() != nil && !afford(pc, src, textCost(src, n.Lines().Sliced(0, n.Lines().Len())...)) {
		makePlain(n)
	}
}

// boundedBlocks wraps every block parser in a boundedParser.
type boundedBlocks struct{}

func (boundedBlocks) SetParserOption(c *parser.Config) {
	for i, v := range c.BlockParsers {
		c.BlockParsers[i].Value = boundedParser{v.Value.(parser.BlockParser)}
	}
}

type boundedParser struct{ parser.BlockParser }

func (p boundedParser) Open(parent gast.Node, reader text.Reader, pc parser.Context) (gast.Node, parser.State) {
	if p.BlockParser == parser.NewParagraphParser() || !tooDeep(parent) {
		return p.BlockParser.Open(parent, reader, pc)
	}
	pc.Set(depthReached, true)
	return nil, parser.NoChildren
}

// depthReached says a parse met something maxDepth deep.
var depthReached = parser.NewContextKey()

// TooDeep reports whether the parse with pc met blocks deeper than Bounded
// reads, so that the tree it made lacks some.
func TooDeep(pc parser.Context) bool { return pc.Get(depthReached) != nil }

// tooDeep reports whether only text may open in parent. A list holds nothing
// but its items.
func tooDeep(parent gast.Node) bool {
	switch parent.Kind() {
	case gast.KindList, extast.KindDefinitionList:
		return false
	}
	depth := 0
	for ; parent != nil && depth <= maxDepth; parent = parent.Parent() {
		depth++
	}
	return depth > maxDepth
}

// Close bounds a heading and a definition's terms, which no paragraph
// transformer sees.
func (p boundedParser) Close(n gast.Node, reader text.Reader, pc parser.Context) {
	p.BlockParser.Close(n, reader, pc)
	switch n.Kind() {
	case gast.KindHeading:
		boundNode(n, reader, pc)
	case extast.KindDefinitionDescription:
		for t := n.PreviousSibling(); t != nil && t.Kind() == extast.KindDefinitionTerm; {
			term := t
			t = t.PreviousSibling()
			boundNode(term, reader, pc)
		}
	}
}

// SetOption passes on WithAttribute to the parsers that take it.
func (p boundedParser) SetOption(name parser.OptionName, value any) {
	if so, ok := p.BlockParser.(parser.SetOptioner); ok {
		so.SetOption(name, value)
	}
}

type boundedExtension struct{}

func (boundedExtension) Extend(m goldmark.Markdown) {
	m.Parser().AddOptions(
		boundedBlocks{},
		parser.WithParagraphTransformers(util.Prioritized(boundLines{}, 0), util.Prioritized(boundText{}, 1000)),
	)
	m.Renderer().AddOptions(renderer.WithNodeRenderers(util.Prioritized(plainRenderer{}, 100)))
}

type plainRenderer struct{}

func (plainRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(kindPlain, renderPlain)
}
