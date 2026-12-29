package mdrender

import (
	"slices"
	"strings"

	gast "github.com/yuin/goldmark/ast"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
)

// linkTermMarks replaces each term mark in doc with its shown text, styles
// kept, linked to the term's page in the home project (WL-REQ-1640). Without a
// home there is no page to name, and a mark stays text.
func linkTermMarks(doc *gast.Document, source []byte, home string) {
	if home == "" {
		return
	}
	// A mark sits on one line, and holds no link, image, code or raw HTML.
	var lines [][]*gast.Text
	var line []*gast.Text
	flush := func() {
		if len(line) > 0 {
			lines = append(lines, line)
			line = nil
		}
	}
	_ = gast.Walk(doc, func(n gast.Node, entering bool) (gast.WalkStatus, error) {
		if !entering {
			return gast.WalkContinue, nil
		}
		if n.Type() == gast.TypeBlock {
			flush()
		}
		switch n.Kind() {
		case gast.KindLink, gast.KindAutoLink, gast.KindImage, gast.KindCodeSpan, gast.KindRawHTML:
			flush()
			return gast.WalkSkipChildren, nil
		}
		if t, ok := n.(*gast.Text); ok {
			line = append(line, t)
			if t.SoftLineBreak() || t.HardLineBreak() {
				flush()
			}
		}
		return gast.WalkContinue, nil
	})
	flush()
	for _, line := range lines {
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
