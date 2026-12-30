package mdrender

import (
	"slices"
	"strings"

	"github.com/yuin/goldmark"
	gast "github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
)

// markParser reads a body as the cockpit does, without linking anything.
var markParser = goldmark.New(
	goldmark.WithExtensions(extension.GFM, CalloutFence, Limits),
	goldmark.WithParserOptions(parser.WithAttribute()),
).Parser()

// TermMarks returns the term marks of a Markdown body in order (WL-REQ-1640).
// Markdown decides what is code, a link or an escape, as it does for the marks
// the cockpit links. Marks the cockpit cannot link count too: those in link
// text, in a caption or in raw HTML.
func TermMarks(body string) []designdoc.TermMark {
	if !strings.Contains(body, "[[") {
		return nil
	}
	source := []byte(body)
	pc := parser.NewContext()
	doc := markParser.Parse(text.NewReader(source), parser.WithContext(pc))
	if _, ok := Work(pc); !ok {
		return nil // the cockpit shows the body as plain text
	}
	var out []designdoc.TermMark
	add := func(start, stop int) {
		for _, m := range designdoc.FindTermMarks(body[start:stop]) {
			m.Start, m.TextStart, m.TextEnd, m.End = start+m.Start, start+m.TextStart, start+m.TextEnd, start+m.End
			out = append(out, m)
		}
	}
	for _, line := range textLines(doc, true) {
		add(line[0].Segment.Start, line[len(line)-1].Segment.Stop)
	}
	_ = gast.Walk(doc, func(n gast.Node, entering bool) (gast.WalkStatus, error) {
		if h, ok := n.(*gast.HTMLBlock); ok && entering {
			for _, l := range h.Lines().Sliced(0, h.Lines().Len()) {
				add(l.Start, l.Stop)
			}
			if h.HasClosure() {
				add(h.ClosureLine.Start, h.ClosureLine.Stop)
			}
		}
		return gast.WalkContinue, nil
	})
	slices.SortFunc(out, func(a, b designdoc.TermMark) int { return a.Start - b.Start })
	return out
}

// textLines returns the text nodes of each stretch of doc that can hold a
// mark: one line, without code. A link, an image and raw HTML end a stretch.
// With all, raw HTML and a bare URL are part of the stretch around them, and
// the text of a link or an image is a stretch of its own.
func textLines(doc gast.Node, all bool) [][]*gast.Text {
	var lines [][]*gast.Text
	var line []*gast.Text
	flush := func() {
		if len(line) > 0 {
			lines = append(lines, line)
			line = nil
		}
	}
	_ = gast.Walk(doc, func(n gast.Node, entering bool) (gast.WalkStatus, error) {
		if n.Type() == gast.TypeBlock {
			flush()
			return gast.WalkContinue, nil
		}
		switch n.Kind() {
		case gast.KindCodeSpan:
			flush()
			return gast.WalkSkipChildren, nil
		case gast.KindLink, gast.KindImage:
			flush()
			if !all {
				return gast.WalkSkipChildren, nil
			}
		case gast.KindAutoLink, gast.KindRawHTML:
			if !all {
				flush()
			}
			return gast.WalkSkipChildren, nil
		}
		if t, ok := n.(*gast.Text); ok && entering {
			line = append(line, t)
			if t.SoftLineBreak() || t.HardLineBreak() {
				flush()
			}
		}
		return gast.WalkContinue, nil
	})
	flush()
	return lines
}

// linkTermMarks replaces each term mark in doc with its shown text, styles
// kept, linked to the term's page in the home project (WL-REQ-1640). Without a
// home there is no page to name, and a mark stays text.
func linkTermMarks(doc *gast.Document, source []byte, home string) {
	if home == "" {
		return
	}
	for _, line := range textLines(doc, false) {
		start := line[0].Segment.Start
		for _, m := range designdoc.FindTermMarks(string(source[start:line[len(line)-1].Segment.Stop])) {
			m.Start, m.TextStart, m.TextEnd, m.End = start+m.Start, start+m.TextStart, start+m.TextEnd, start+m.End
			line = linkTermMark(line, m, source, home)
		}
	}
}

// linkTermMark links the mark m, whose offsets are in source, on a line of
// text nodes, and returns the nodes after it: marks come in order, so each
// node is read once. A mark with markup in its term names no term, and stays
// as it is.
func linkTermMark(line []*gast.Text, m designdoc.TermMark, source []byte, home string) []*gast.Text {
	// take removes the text before the source offset at from line, splitting
	// the node that holds it.
	take := func(at int) []*gast.Text {
		i := 0
		for i < len(line) && line[i].Segment.Stop <= at {
			i++
		}
		taken := line[:i:i]
		line = line[i:]
		if len(line) > 0 && line[0].Segment.Start < at {
			t := line[0]
			head := gast.NewTextSegment(t.Segment.WithStop(at))
			t.Parent().InsertBefore(t.Parent(), t, head)
			t.Segment = t.Segment.WithStart(at)
			taken = append(taken, head)
		}
		return taken
	}
	take(m.Start)
	before, shown, after := take(m.TextStart), take(m.TextEnd), take(m.End)
	plain, end := before, m.TextStart // the part that can hold no markup
	if !strings.Contains(string(source[m.Start:m.TextStart]), "|") {
		plain, end = slices.Concat(before, shown), m.TextEnd
	}
	at := m.Start
	for _, t := range plain {
		if t.Segment.Start == at {
			at = t.Segment.Stop
		}
	}
	if at != end || len(before) == 0 || len(after) == 0 {
		return line
	}
	if linkBetween(before[len(before)-1], after[0], "/projects/"+home+"/term/"+designdoc.TermSlug(m.Term)) {
		// Emptied, not removed: the last one may carry the line's break.
		for _, t := range slices.Concat(before, after) {
			t.Segment = t.Segment.WithStart(t.Segment.Stop)
		}
	}
	return line
}

// linkBetween links what lies between open and a later node shut of the same
// block to href: in one link, or in several where emphasis starts or ends
// around only one of the two. It reports whether there was anything to link.
func linkBetween(open, shut gast.Node, href string) bool {
	// The emphasis around shut but not around open. Climbing from both in step
	// reads no more than starts or ends between them.
	aroundShut, aroundOpen := map[gast.Node]bool{}, map[gast.Node]bool{}
	for a, b := open.Parent(), shut.Parent(); !aroundShut[a]; {
		aroundOpen[a] = true
		if aroundOpen[b] {
			break
		}
		aroundShut[b] = true
		if p := a.Parent(); p != nil {
			a = p
		}
		if p := b.Parent(); p != nil {
			b = p
		}
	}
	linked := false
	var link *gast.Link
	parent, n := open.Parent(), open.NextSibling()
	for n != shut {
		switch {
		case n == nil:
			n, parent, link = parent.NextSibling(), parent.Parent(), nil
		case aroundShut[n]:
			parent, n, link = n, n.FirstChild(), nil
		default:
			if link == nil {
				link = gast.NewLink()
				link.Destination = []byte(href)
				parent.InsertBefore(parent, n, link)
				linked = true
			}
			next := n.NextSibling()
			link.AppendChild(link, n)
			n = next
		}
	}
	return linked
}
