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
// text nodes. It returns the line with the nodes it split. A mark with markup
// in its term names no term, and stays as it is.
func linkTermMark(line []*gast.Text, m designdoc.TermMark, source []byte, home string) []*gast.Text {
	for _, at := range []int{m.Start, m.TextStart, m.TextEnd, m.End} {
		line = splitText(line, at)
	}
	plain := m.TextStart // the end of the part that can hold no markup
	if !strings.Contains(string(source[m.Start:m.TextStart]), "|") {
		plain = m.End
	}
	var brackets []*gast.Text // the text before and after the shown text
	var open, shut *gast.Text // those of them beside it
	at := m.Start
	for _, t := range line {
		s := t.Segment
		if s.Start == at && s.Stop <= plain {
			at = s.Stop
		}
		switch {
		case s.Start >= m.Start && s.Stop <= m.TextStart:
			open = t
		case s.Start >= m.TextEnd && s.Stop <= m.End:
			if shut == nil {
				shut = t
			}
		default:
			continue
		}
		brackets = append(brackets, t)
	}
	if at != plain || open == nil || shut == nil {
		return line
	}
	if linkBetween(open, shut, "/projects/"+home+"/term/"+designdoc.TermSlug(m.Term)) {
		// Emptied, not removed: the last one may carry the line's break.
		for _, t := range brackets {
			t.Segment = t.Segment.WithStart(t.Segment.Stop)
		}
	}
	return line
}

// splitText splits the node of line that holds the source offset at inside it.
func splitText(line []*gast.Text, at int) []*gast.Text {
	for i, t := range line {
		if t.Segment.Start < at && at < t.Segment.Stop {
			head := gast.NewTextSegment(t.Segment.WithStop(at))
			t.Parent().InsertBefore(t.Parent(), t, head)
			t.Segment = t.Segment.WithStart(at)
			return slices.Insert(line, i, head)
		}
	}
	return line
}

// linkBetween links what lies between open and a later node shut of the same
// block to href: in one link, or in several where emphasis starts or ends
// around only one of the two. It reports whether there was anything to link.
func linkBetween(open, shut gast.Node, href string) bool {
	holdsShut := func(n gast.Node) bool {
		for p := shut.Parent(); p != nil; p = p.Parent() {
			if p == n {
				return true
			}
		}
		return false
	}
	linked := false
	var link *gast.Link
	parent, n := open.Parent(), open.NextSibling()
	for n != shut {
		switch {
		case n == nil:
			n, parent, link = parent.NextSibling(), parent.Parent(), nil
		case holdsShut(n):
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
