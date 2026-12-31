package mdblocks

import (
	"bytes"
	"maps"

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
	c := inlineConv{src: src}
	c.walk(n, nil)
	return c.runs()
}

type inlineConv struct {
	src []byte
	out []model.InlineContent
	end int // source offset just past the last run, for finding a shortcode
	// tail is the text of out's last run while more may join it: a run can take
	// in one piece for each line or escape of a long paragraph. emoji says its
	// text is not the source's bytes. runs and the next run put it in out.
	tail  []byte
	emoji bool
	// Offsets of the backslashes before a bracket, still in out: runs drops them.
	brackets map[int]bool
}

// runs is c.out without its bracket escapes, except those that keep the text
// from being a term mark (markBrackets).
func (c *inlineConv) runs() []model.InlineContent {
	c.flush()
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
			at := k.Pos()
			if k.AutoLinkType == ast.AutoLinkURL || k.AutoLinkType == ast.AutoLinkEmail {
				at = c.end + bytes.Index(c.src[c.end:], label)
			}
			c.link(string(k.URL(c.src)), at, func(sub *inlineConv) { sub.text(string(label), at, styles, false) })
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
func (c *inlineConv) source(t string, at int, styles map[string]bool) {
	from := 0
	for i := 0; i+1 < len(t) && !styles["code"]; i++ {
		if t[i] != '\\' || !escapable(t[i+1]) {
			continue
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
	if len(c.tail) > 0 && !emoji && !c.emoji {
		p := &c.out[len(c.out)-1]
		if p.Offset+len(c.tail) == at && maps.Equal(p.Styles, styles) {
			c.tail = append(c.tail, t...)
			c.emoji = !c.inSource(t, at)
			return
		}
	}
	c.flush()
	c.out = append(c.out, model.InlineContent{Type: "text", Styles: styles, Offset: at})
	c.tail = append(c.tail, t...)
	c.emoji = !c.inSource(t, at)
}

// flush puts the last run's text in out.
func (c *inlineConv) flush() {
	if len(c.tail) > 0 {
		c.out[len(c.out)-1].Text = string(c.tail)
		c.tail = c.tail[:0]
	}
}

// inSource reports whether t is the source's bytes at at, where a soft break's
// space stands for a newline. An emoji's text is not.
func (c *inlineConv) inSource(t string, at int) bool {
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
	sub := inlineConv{src: c.src, end: c.end}
	fill(&sub)
	l := model.InlineContent{Type: "link", Href: href, Content: sub.runs(), Offset: pos}
	if len(l.Content) > 0 {
		l.Offset = l.Content[0].Offset
	}
	c.flush()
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
