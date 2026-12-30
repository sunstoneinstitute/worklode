// Quarto spellings of Worklode Markdown (WL-REQ-1871): the stored spelling
// is Quarto's, so the renderer reads it beside GitHub's. internal/mdblocks
// parses with the same extension, which is why it lives here: mdblocks
// imports mdrender, never the reverse.
package mdrender

import (
	"bytes"
	"regexp"

	"github.com/yuin/goldmark"
	gast "github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
	mermaid "go.abhg.dev/goldmark/mermaid"
)

// CalloutNode is a callout: a Quarto `::: {.callout-KIND}` fence or a
// GitHub `> [!KIND]` alert. Its children are the callout's blocks.
type CalloutNode = calloutNode

// CalloutFence is the extension that parses `::: {.callout-KIND}` … `:::`
// into a CalloutNode. It adds no renderer: calloutExt renders the node.
var CalloutFence goldmark.Extender = calloutFenceExtension{}

// Callout is the extension that reads GitHub's alert as a CalloutNode and
// renders the node.
var Callout goldmark.Extender = calloutExt

// calloutOpen is the opening fence: three or more colons and one callout
// class, alone on the line.
var calloutOpen = regexp.MustCompile(`\A(:{3,})[ \t]*\{\.callout-(note|tip|important|warning|caution)\}[ \t]*\n?\z`)

// calloutFenceParser parses a callout fence. A closing fence has at least
// as many colons as the opening one and nothing else.
type calloutFenceParser struct{}

func (calloutFenceParser) Trigger() []byte { return []byte{':'} }

func (calloutFenceParser) Open(_ gast.Node, reader text.Reader, pc parser.Context) (gast.Node, parser.State) {
	line, _ := reader.PeekLine()
	pos := pc.BlockOffset()
	if pos < 0 {
		return nil, parser.NoChildren
	}
	m := calloutOpen.FindSubmatch(line[pos:])
	if m == nil {
		return nil, parser.NoChildren
	}
	indent, _ := util.IndentWidth(line, reader.LineOffset())
	n := &calloutNode{Name: string(m[2]), fence: len(m[1]), indent: indent}
	reader.AdvanceToEOL()
	return n, parser.HasChildren
}

func (calloutFenceParser) Continue(n gast.Node, reader text.Reader, pc parser.Context) parser.State {
	line, seg := reader.PeekLine()
	cn := n.(*calloutNode)
	// Not pc.BlockOffset, which is still an earlier line's here. A fence indented
	// more than the opening one closes the open callout inside this one, if any,
	// and is text in a code block. Any other is text only in a code fence that is
	// closed, as in Quarto, so one left open does not take in the rest of the body.
	if indent, pos := util.IndentWidth(line, reader.LineOffset()); indent <= cn.indent ||
		indent < 4 && !holdsOpenCallout(cn) && !isVerbatim(pc.LastOpenedBlock().Node) {
		rest := bytes.TrimLeft(line[pos:], ":")
		if colons := len(line) - pos - len(rest); colons >= cn.fence && util.IsBlank(rest) && !closesInner(cn, indent, colons) && !inClosedCode(cn, reader, pc) {
			cn.Close = seg.Start - seg.Padding + pos
			reader.AdvanceToEOL()
			return parser.Close
		}
	}
	return parser.Continue | parser.HasChildren
}

// inClosedCode reports whether the current line of cn is in a code fence that
// is closed further on. The fence is directly in cn or in callouts there: a
// list item or quote between them ends at a line indented no more than cn.
func inClosedCode(cn gast.Node, reader text.Reader, pc parser.Context) bool {
	code, ok := pc.LastOpenedBlock().Node.(*gast.FencedCodeBlock)
	if !ok {
		return false
	}
	for p := code.Parent(); p != cn; p = p.Parent() {
		if p == nil || p.Kind() != kindCallout {
			return false
		}
	}
	src := reader.Source()
	_, seg := reader.PeekLine()
	fences := pc.ComputeIfAbsent(codeFencesKey, func() any { return &codeFences{ends: map[fenceKey]fenceSearch{}} }).(*codeFences)
	if fences.last != code {
		first := seg.Start // the line after the opening fence
		if code.Lines().Len() > 0 {
			first = code.Lines().At(0).Start
		}
		open := bytes.TrimLeft(lineAt(src, lineStart(src, lineStart(src, first)-1)), " \t>")
		fences.last, fences.char, fences.length = code, open[0], runLength(open, open[0])
	}
	// What the containers of cn take from each line.
	prefix := src[lineStart(src, seg.Start):seg.Start]
	return fences.closes(src, seg.Start, prefix, 3-seg.Padding, workOf(pc))
}

var codeFencesKey = parser.NewContextKey()

// codeFences holds the opening fence of the last code block looked at, and by
// container prefix and fence what closes last found, so all its searches of a
// body together read each line about once.
type codeFences struct {
	last   *gast.FencedCodeBlock
	char   byte
	length int
	ends   map[fenceKey]fenceSearch
}

type fenceKey struct {
	prefix string
	char   byte
	length int
}

type fenceSearch struct {
	closed bool
	at     int // where the search ended
}

// closes reports whether a line after at closes the last code fence, before a
// line without prefix ends the container. The closing line has at most indent spaces.
func (f *codeFences) closes(src []byte, at int, prefix []byte, indent int, w *work) bool {
	key := fenceKey{string(prefix), f.char, f.length}
	if s := f.ends[key]; s.at > at {
		return s.closed
	}
	s := fenceSearch{at: len(src)}
	for i := at + len(lineAt(src, at)) + 1; i < len(src); {
		line := lineAt(src, i)
		rest, ok := bytes.CutPrefix(line, prefix)
		if !ok && !bytes.Equal(bytes.TrimRight(line, " \t\r"), bytes.TrimRight(prefix, " \t")) {
			s.at = i
			break
		}
		text := bytes.TrimLeft(rest, " ")
		if n := runLength(text, f.char); ok && len(rest)-len(text) <= indent && n >= f.length && util.IsBlank(text[n:]) {
			s = fenceSearch{closed: true, at: i}
			break
		}
		i += len(line) + 1
	}
	w.done += s.at - at
	f.ends[key] = s
	return s.closed
}

// runLength is how many c line starts with.
func runLength(line []byte, c byte) int {
	n := 0
	for n < len(line) && line[n] == c {
		n++
	}
	return n
}

func lineStart(src []byte, i int) int {
	return bytes.LastIndexByte(src[:i], '\n') + 1
}

// lineAt is the rest of the line at i, without its newline.
func lineAt(src []byte, i int) []byte {
	line, _, _ := bytes.Cut(src[i:], []byte("\n"))
	return line
}

// isVerbatim reports whether n is a code fence, or an HTML block that runs to
// its own end marker, such as <pre> or a comment.
func isVerbatim(n gast.Node) bool {
	switch n := n.(type) {
	case *gast.FencedCodeBlock:
		return true
	case *gast.HTMLBlock:
		return n.HTMLBlockType <= gast.HTMLBlockType5
	}
	return false
}

// holdsOpenCallout reports whether a callout fence inside n is still open. The
// open blocks are the chain of last children.
func holdsOpenCallout(n gast.Node) bool {
	for c := n.LastChild(); c != nil; c = c.LastChild() {
		if cn, ok := c.(*calloutNode); ok && cn.Close == 0 {
			return true
		}
	}
	return false
}

// closesInner reports whether a closing fence belongs to a callout opened
// directly inside n, not in a list or quote there.
func closesInner(n gast.Node, indent, colons int) bool {
	for {
		cn, ok := n.LastChild().(*calloutNode)
		if !ok || cn.Close > 0 {
			return false
		}
		if indent >= cn.indent && colons >= cn.fence {
			return true
		}
		n = cn
	}
}

func (calloutFenceParser) Close(gast.Node, text.Reader, parser.Context) {}

func (calloutFenceParser) CanInterruptParagraph() bool { return true }
func (calloutFenceParser) CanAcceptIndentedLine() bool { return false }

// braceMermaid turns a ```{mermaid} fence into the node mermaidExt renders.
// mermaidExt's own transformer matches the bare `mermaid` info string only.
// It also drops a language too long to look up, which leaves the code uncoloured.
type braceMermaid struct{}

func (braceMermaid) Transform(doc *gast.Document, reader text.Reader, _ parser.Context) {
	var found []*gast.FencedCodeBlock
	_ = gast.Walk(doc, func(n gast.Node, entering bool) (gast.WalkStatus, error) {
		if cb, ok := n.(*gast.FencedCodeBlock); ok && entering {
			if lang := cb.Language(reader.Source()); string(lang) == "{mermaid}" || len(lang) > maxLanguage {
				found = append(found, cb)
			}
		}
		return gast.WalkContinue, nil
	})
	for _, cb := range found {
		var b gast.Node = new(mermaid.Block)
		if len(cb.Language(reader.Source())) > maxLanguage {
			b = gast.NewFencedCodeBlock(nil)
		}
		b.SetLines(cb.Lines())
		cb.Parent().ReplaceChild(cb.Parent(), cb, b)
	}
}

type calloutFenceExtension struct{}

// Extend registers the fence parser ahead of goldmark's setext, list and
// definition-list parsers.
func (calloutFenceExtension) Extend(m goldmark.Markdown) {
	m.Parser().AddOptions(parser.WithBlockParsers(util.Prioritized(calloutFenceParser{}, 50)))
}

// braceMermaidExtension registers braceMermaid. Only the renderer uses it: the block
// parser keeps the fence as a codeBlock with language mermaid.
type braceMermaidExtension struct{}

func (braceMermaidExtension) Extend(m goldmark.Markdown) {
	m.Parser().AddOptions(parser.WithASTTransformers(util.Prioritized(braceMermaid{}, 100)))
}

var braceMermaidExt = braceMermaidExtension{}
