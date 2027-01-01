package mdrender

import (
	"bytes"

	"github.com/yuin/goldmark"
	gast "github.com/yuin/goldmark/ast"
	east "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

const (
	// maxNesting is how many quotes, list items and callouts a block may be in.
	maxNesting = model.MaxBlockNesting
	// maxWork bounds, in bytes read and nodes visited, what a parse looks ahead
	// and back for.
	maxWork = 32 << 20
	// maxLanguage is the longest name of a code language that is looked up. The
	// longest one Chroma has is under half of it.
	maxLanguage = 64
	// cellWork is the work a table cell counts as, for the memory it takes.
	cellWork = 128
)

// Limits bounds the time and memory a parse takes. It goes last in a list of
// extensions, since it wraps the parsers the others add. A parse that reaches
// a limit stops, and Work reports it: the caller then takes the body as plain
// text.
var Limits goldmark.Extender = limitsExtension{}

type limitsExtension struct{}

func (limitsExtension) Extend(m goldmark.Markdown) { m.Parser().AddOptions(limitsExtension{}) }

func (limitsExtension) SetParserOption(c *parser.Config) {
	for i, v := range c.BlockParsers {
		c.BlockParsers[i].Value = limitedBlock{v.Value.(parser.BlockParser)}
	}
	for i, v := range c.InlineParsers {
		c.InlineParsers[i].Value = limitedInline{v.Value.(parser.InlineParser)}
	}
	for i, v := range c.ParagraphTransformers {
		c.ParagraphTransformers[i].Value = limitedParagraph{v.Value.(parser.ParagraphTransformer)}
	}
}

// Work returns the work the parse with pc did, and whether it kept to the limits.
func Work(pc parser.Context) (work int, ok bool) {
	w := workOf(pc)
	return w.done, !w.over()
}

var workKey = parser.NewContextKey()

// work is what one parse has done.
type work struct {
	done      int
	footnotes int
	pipes     int             // escaped pipes in tables
	paragraph *gast.Paragraph // the last one looked at

	// The inline parse of one block.
	block  gast.Node
	at     int   // where the last mark is
	marks  int   // the marks so far, which a later one may look back over
	labels []int // where the open brackets are
}

func workOf(pc parser.Context) *work {
	return pc.ComputeIfAbsent(workKey, func() any { return &work{} }).(*work)
}

func (w *work) over() bool { return w.done > maxWork }

type limitedBlock struct{ parser.BlockParser }

// Open opens no block once the parse is over a limit, which ends the parse.
func (p limitedBlock) Open(parent gast.Node, reader text.Reader, pc parser.Context) (gast.Node, parser.State) {
	w := workOf(pc)
	if w.over() {
		return nil, parser.NoChildren
	}
	n, state := p.BlockParser.Open(parent, reader, pc)
	if n == nil || state&parser.HasChildren == 0 {
		return n, state
	}
	if n.Kind() == east.KindFootnote {
		w.footnotes++
	}
	depth := 0
	for ; parent != nil; parent = parent.Parent() {
		if parent.Kind() != gast.KindList && parent.Type() != gast.TypeDocument {
			depth++
		}
	}
	if n.Kind() != gast.KindList && depth >= maxNesting {
		w.done = maxWork + 1
	}
	return n, state
}

func (p limitedBlock) Continue(n gast.Node, reader text.Reader, pc parser.Context) parser.State {
	if workOf(pc).over() {
		return parser.Close
	}
	return p.BlockParser.Continue(n, reader, pc)
}

// SetOption passes on an option to the parsers that take it.
func (p limitedBlock) SetOption(name parser.OptionName, value any) {
	if so, ok := p.BlockParser.(parser.SetOptioner); ok {
		so.SetOption(name, value)
	}
}

type limitedInline struct{ parser.InlineParser }

func (p limitedInline) Parse(parent gast.Node, block text.Reader, pc parser.Context) gast.Node {
	w := workOf(pc)
	if line, seg := block.PeekLine(); !w.over() && (parent != w.block || seg.Start != w.at) { // else counted for another parser
		w.mark(parent, block, line, seg.Start)
	}
	if w.over() {
		return nil
	}
	return p.InlineParser.Parse(parent, block, pc)
}

func (p limitedInline) CloseBlock(parent gast.Node, block text.Reader, pc parser.Context) {
	if c, ok := p.InlineParser.(parser.CloseBlocker); ok {
		c.CloseBlock(parent, block, pc)
	}
}

// mark adds the most work that parsing what may be a mark at the start of line,
// at byte at, can take: what it reads ahead, or the marks it looks back over.
func (w *work) mark(parent gast.Node, block text.Reader, line []byte, at int) {
	if parent != w.block {
		w.block, w.marks, w.labels = parent, 0, w.labels[:0]
	}
	w.at = at
	next := byte(0)
	if len(line) > 1 {
		next = line[1]
	}
	rest := parent.Lines().At(parent.Lines().Len()-1).Stop - at
	// upTo is how far ahead i is in line, or all of the block when it is not there.
	upTo := func(i int) int {
		if i < 0 {
			return rest
		}
		return i
	}
	switch line[0] {
	case '*', '_', '~':
		w.done += w.marks + upTo(bytes.IndexAny(line, " \t\n"))
	default: // a bare URL or address may start here, and is one word
		w.done += upTo(bytes.IndexAny(line[1:], " \t\n"))
		return
	case '!', '[':
		if line[0] == '!' && next != '[' {
			return
		}
		w.labels = append(w.labels, at)
		w.done += w.footnotes
	case ']':
		n, _ := block.Position()
		w.done += w.marks + parent.Lines().Len() - n
		if l := len(w.labels) - 1; l >= 0 {
			w.done += at - w.labels[l]
			w.labels = w.labels[:l]
		}
		if next == '(' {
			i := bytes.IndexAny(line[2:], "()< \t\n")
			if i >= 0 && line[2+i] != ')' { // a title may follow
				i = -1
			}
			w.done += upTo(i)
		}
	case '`':
		w.done += upTo(codeEnd(line))
	case '<':
		end := ">"
		switch {
		case bytes.HasPrefix(line, []byte("<!--")):
			end = "-->"
		case bytes.HasPrefix(line, []byte("<![")):
			end = "]]>"
		case next == '?':
			end = "?>"
		}
		w.done += upTo(bytes.Index(line, []byte(end)))
	}
	w.marks++
}

// codeEnd is where the code span at the start of line ends, or -1.
func codeEnd(line []byte) int {
	n := runLength(line, '`')
	for i := n; i < len(line); i++ {
		if m := runLength(line[i:], '`'); m == n {
			return i
		} else if m > 0 {
			i += m
		}
	}
	return -1
}

type limitedParagraph struct{ parser.ParagraphTransformer }

func (p limitedParagraph) Transform(n *gast.Paragraph, reader text.Reader, pc parser.Context) {
	w := workOf(pc)
	if n != w.paragraph && !w.over() { // else counted for another transformer
		w.paragraph = n
		w.lines(n.Lines(), reader.Source())
	}
	if !w.over() {
		p.ParagraphTransformer.Transform(n, reader, pc)
	}
}

// lines adds the work of finding link definitions and tables in lines: a
// definition moves the lines after it, and each row of a table has a cell for
// every column.
func (w *work) lines(lines *text.Segments, src []byte) {
	columns := 0
	for i := range lines.Len() {
		s := lines.At(i)
		line := s.Value(src)
		if bytes.HasPrefix(bytes.TrimLeft(line, " \t"), []byte("[")) {
			w.done += lines.Len()
		}
		if columns == 0 && len(bytes.Trim(line, "|-: \t\r\n")) == 0 {
			columns = bytes.Count(bytes.Trim(line, "| \t\r\n"), []byte("|")) + 1
		}
		if columns > 0 {
			w.done += columns * cellWork
			w.pipes += bytes.Count(line, []byte(`\|`))
			w.done += w.pipes
		}
		if w.over() {
			return
		}
	}
}
