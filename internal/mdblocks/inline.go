package mdblocks

import (
	"bytes"
	"maps"
	"strings"

	emast "github.com/yuin/goldmark-emoji/ast"
	"github.com/yuin/goldmark/ast"
	east "github.com/yuin/goldmark/extension/ast"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// inline converts n's inline children to runs (WL-REQ-1871). A run's Offset
// is the byte offset of its first character in src, and each later character
// of a text run sits at Offset plus the byte length of the characters before
// it. An emoji shortcode is its own one-character run, at the shortcode's
// colon, so the runs around it keep that mapping. A link's Offset is its
// first text run's. A hard line break is "\n" and a soft one is " ", both at
// the newline byte (WL-1423). A table cell's <br> is a hard break at the tag.
func inline(src []byte, n ast.Node) []model.InlineContent {
	c := inlineConv{src: src, end: max(n.Pos(), 0)}
	if n.Kind() == ast.KindHeading {
		c.head = true
		if d := n.OwnerDocument(); d != nil {
			_, c.attrs = d.AttributeString(withAttrs)
		}
	}
	if n.Type() == ast.TypeBlock && n.Lines().Len() > 0 {
		c.end = n.Lines().At(0).Start
	}
	c.walk(n, nil)
	return c.runs()
}

type inlineConv struct {
	src   []byte
	out   []model.InlineContent
	head  bool // the text is a heading's
	attrs bool // and the heading can have attributes
	end   int  // source offset just past the last run, for finding a shortcode
	// The last run's text, once a second piece is merged into it, and whether
	// that run is the source's bytes (isSource).
	last    strings.Builder
	literal bool
	// Offsets of the backslashes before a bracket, still in out: runs drops them.
	brackets map[int]bool
}

// runs is c.out without its bracket escapes, except those that keep the text
// from being a term mark (markBrackets).
func (c *inlineConv) runs() []model.InlineContent {
	if len(c.brackets) == 0 {
		return c.out
	}
	keep := markBrackets(c.out, false)
	var out []model.InlineContent
	for i, r := range c.out {
		from := 0
		add := func(to int) {
			if to > from {
				part := r
				part.Text, part.Offset = r.Text[from:to], r.Offset+from
				out = append(out, part)
			}
		}
		if r.Type == "link" {
			out = append(out, r)
			continue
		}
		for j := range len(r.Text) {
			if r.Text[j] == '\\' && c.brackets[r.Offset+j] && !keep[i][j] {
				add(j)
				from = j + 1
			}
		}
		add(len(r.Text))
	}
	return out
}

func (c *inlineConv) walk(n ast.Node, styles map[string]bool) {
	for k := n.FirstChild(); k != nil; k = k.NextSibling() {
		switch k := k.(type) {
		case *ast.Text:
			c.source(string(k.Segment.Value(c.src)), k.Segment.Start, styles)
			switch {
			case k.HardLineBreak():
				c.text("\n", lineEnd(c.src, k.Segment.Stop), styles, false)
			case k.SoftLineBreak():
				c.text(" ", lineEnd(c.src, k.Segment.Stop), styles, false)
			}
		case *ast.Emphasis:
			if k.Level == 2 {
				c.walk(k, with(styles, "bold"))
			} else {
				c.walk(k, with(styles, "italic"))
			}
		case *east.Strikethrough:
			c.walk(k, with(styles, "strike"))
		case *ast.RawHTML:
			// Only a table cell's <br> gets here (inProfile): a hard break at the tag.
			seg := k.Segments.At(0)
			c.text("\n", seg.Start, styles, false)
			c.end = seg.Stop
		case *ast.CodeSpan:
			c.walk(k, with(styles, "code"))
		case *ast.Link:
			c.link(string(k.Destination), k.Pos(), func(sub *inlineConv) { sub.walk(k, styles) })
		case *ast.AutoLink:
			label := k.Label(c.src)
			at, href := k.Pos(), string(k.URL(c.src))
			if k.AutoLinkType == ast.AutoLinkEmail && !strings.HasPrefix(strings.ToLower(href), "mailto:") {
				href = "mailto:" + href // without it, the target is a page
			}
			if k.AutoLinkType == ast.AutoLinkURL || k.AutoLinkType == ast.AutoLinkEmail {
				at = c.end + bytes.Index(c.src[c.end:], label)
			}
			c.link(href, at, func(sub *inlineConv) { sub.text(string(label), at, styles, false) })
		case *emast.Emoji:
			// The node has no position: the shortcode is the first one after the previous run.
			at := c.end + bytes.Index(c.src[c.end:], []byte(":"+string(k.ShortName)+":"))
			c.text(string(k.Value.Unicode), at, styles, true)
			c.end = at + len(k.ShortName) + 2
		default:
			c.walk(k, styles)
		}
	}
}

// source appends t, the source text at at, without its backslash escapes. The
// run after a dropped backslash starts at the escaped character, so offsets
// still map. A code span has no escapes.
//
// An entity the writer spelled is its character, in a run of its own like an
// emoji. Any other is text.
func (c *inlineConv) source(t string, at int, styles map[string]bool) {
	from := 0
	char := func(i int, m, r string) int { // m at t[i] is r
		c.text(t[from:i], at+from, styles, false)
		c.text(r, at+i, styles, true)
		c.end = at + i + len(m)
		from = i + len(m)
		return from - 1
	}
	// What a backslash keeps from being read may go on in the next text node.
	rest := t + string(c.src[min(at+len(t), len(c.src)):min(at+len(t)+100, len(c.src))])
	rest, _, _ = strings.Cut(rest, "\n")
	for i := 0; i+1 < len(t) && !styles["code"]; i++ {
		if m := ownEntity.FindString(t[i:min(len(t), i+maxEntity)]); m != "" {
			if r, ok := ownRune(m); ok && (r != '{' || c.attrs) {
				i = char(i, m, string(r))
				continue
			}
		}
		if t[i] != '\\' {
			continue
		}
		if !escapable(t[i+1]) {
			if !isReader(t[i+1]) {
				continue
			}
			if i+1 < len(rest) && readFromText(rest, i+1, c.head) {
				i++ // both stay
				continue
			}
		}
		if t[i+1] == '[' || t[i+1] == ']' {
			if c.brackets == nil {
				c.brackets = map[int]bool{}
			}
			c.brackets[at+i] = true
		} else {
			c.text(t[from:i], at+from, styles, false)
			from = i + 1
		}
		i++
		// After a backslash that is text, an entity would look like one that a
		// backslash keeps from being read.
		if t[i] == '\\' {
			if m := entity.FindString(t[i+1:]); m != "" && !ownEntity.MatchString(m) && entityText(m) != "" {
				i = char(i+1, m, entityText(m))
			}
		}
	}
	c.text(t[from:], at+from, styles, false)
}

// text appends a run, merging it into the previous one when both are plain
// text with the same styles and contiguous in src.
func (c *inlineConv) text(t string, at int, styles map[string]bool, emoji bool) {
	if t == "" {
		return
	}
	c.end = at + len(t)
	if l := len(c.out) - 1; !emoji && l >= 0 && c.literal {
		p := &c.out[l]
		if p.Type == "text" && p.Offset+len(p.Text) == at && maps.Equal(p.Styles, styles) {
			if c.last.Len() == 0 {
				c.last.WriteString(p.Text)
			}
			c.last.WriteString(t)
			p.Text = c.last.String()
			c.literal = c.isSource(t, at)
			return
		}
	}
	c.last.Reset()
	c.literal = c.isSource(t, at)
	c.out = append(c.out, model.InlineContent{Type: "text", Text: t, Styles: styles, Offset: at})
}

// isSource reports whether t is the source's bytes at at, where a soft break's
// space stands for a newline. An emoji is not.
func (c *inlineConv) isSource(t string, at int) bool {
	if at+len(t) > len(c.src) {
		return false
	}
	for i := range len(t) {
		if s := c.src[at+i]; s != t[i] && (s != '\n' || t[i] != ' ') {
			return false
		}
	}
	return true
}

func (c *inlineConv) link(href string, pos int, fill func(*inlineConv)) {
	sub := inlineConv{src: c.src, head: c.head, attrs: c.attrs, end: c.end}
	fill(&sub)
	l := model.InlineContent{Type: "link", Href: href, Content: sub.runs(), Offset: pos}
	if len(l.Content) > 0 {
		l.Offset = l.Content[0].Offset
	}
	c.out = append(c.out, l)
	c.end = sub.end
}

func with(styles map[string]bool, s string) map[string]bool {
	m := maps.Clone(styles)
	if m == nil {
		m = map[string]bool{}
	}
	m[s] = true
	return m
}
