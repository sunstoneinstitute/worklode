package run

import (
	"bytes"
	"regexp"
	"strconv"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer/html"
	xhtml "golang.org/x/net/html"
)

var (
	// comments renders what people write on a pull request the way GitHub does,
	// where a new line is a new line and tags pass.
	comments = goldmark.New(goldmark.WithExtensions(extension.GFM, extension.Footnote),
		goldmark.WithRendererOptions(html.WithUnsafe(), html.WithHardWraps()))
	// reShown are the tags that GitHub shows as text and does not act on.
	reShown = regexp.MustCompile(`(?i)<(/?(?:title|textarea|style|xmp|iframe|noembed|noframes|script|plaintext)[\s/>])`)
	reLines = regexp.MustCompile(`\n+`)
)

const (
	unreadable = "(This comment could not be read.)"
	aPicture   = "(a picture)"
)

// visible returns what a person reads on the page where somebody wrote md. It
// goes by the page and not by the source, since there are many ways to hide
// text in the source: comments, unused links and footnotes, and all that stands
// inside a tag. Of what the page looks like only quotes, lists, code, headings
// and struck text stay.
func visible(md string) (text string) {
	defer func() {
		if recover() != nil {
			text = unreadable
		}
	}()
	var page bytes.Buffer
	if err := comments.Convert([]byte(md), &page); err != nil {
		return unreadable
	}
	root, err := xhtml.ParseWithOptions(strings.NewReader(reShown.ReplaceAllString(page.String(), "&lt;$1")), xhtml.ParseOptionEnableScripting(false))
	if err != nil {
		return unreadable
	}
	return shownIn(root)
}

// shown is the text of a part of a page.
type shown struct {
	text []byte
	gap  int // how many new lines come before what follows
}

func shownIn(n *xhtml.Node) string {
	var s shown
	s.children(n)
	return string(bytes.TrimRight(s.text, " \n"))
}

func (s *shown) children(n *xhtml.Node) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		s.add(c)
	}
}

// inline adds text to the line.
func (s *shown) inline(t string) {
	if n := len(s.text); s.gap > 0 || n == 0 || s.text[n-1] == '\n' || s.text[n-1] == ' ' {
		t = strings.TrimLeft(t, " ")
	}
	if t == "" {
		return
	}
	s.breaks()
	s.text = append(s.text, t...)
}

// block adds text that has its own lines, with gap new lines around it.
func (s *shown) block(gap int, t string) {
	s.gap = max(s.gap, gap)
	if t != "" {
		s.breaks()
		s.text = append(s.text, t...)
		s.gap = gap
	}
}

func (s *shown) breaks() {
	if len(s.text) > 0 && s.gap > 0 {
		s.text = append(bytes.TrimRight(s.text, " "), strings.Repeat("\n", s.gap)...)
	}
	s.gap = 0
}

func (s *shown) add(n *xhtml.Node) {
	switch n.Type {
	case xhtml.TextNode:
		s.inline(reSpace.ReplaceAllString(n.Data, " "))
		return
	case xhtml.ElementNode:
	default:
		return // a comment or a declaration
	}
	switch n.Data {
	case "br":
		s.breaks()
		s.text = append(bytes.TrimRight(s.text, " "), '\n')
	case "img":
		s.inline(aPicture)
	case "input":
		if attribute(n, "type") == "checkbox" {
			box := "[ ] "
			for _, a := range n.Attr {
				if a.Key == "checked" {
					box = "[x] "
				}
			}
			s.inline(box)
		}
	case "code", "tt", "kbd", "samp":
		if t := shownIn(n); t != "" {
			s.inline("`" + t + "`")
		}
	case "del", "s", "strike":
		if t := shownIn(n); t != "" {
			s.inline("~~" + t + "~~")
		}
	case "pre":
		s.block(2, codeIn(n))
	case "blockquote":
		if t := shownIn(n); t != "" {
			s.block(2, "> "+strings.ReplaceAll(t, "\n", "\n> "))
		}
	case "h1", "h2", "h3", "h4", "h5", "h6":
		if t := shownIn(n); t != "" {
			s.block(2, strings.Repeat("#", int(n.Data[1]-'0'))+" "+t)
		}
	case "ul", "ol":
		gap := 2
		if n.Parent != nil && n.Parent.Data == "li" {
			gap = 1
		}
		s.block(gap, listIn(n))
	case "tr":
		var cells []string
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == xhtml.ElementNode {
				cells = append(cells, reLines.ReplaceAllString(shownIn(c), " "))
			}
		}
		s.block(1, strings.Join(cells, " | "))
	case "p", "table", "div", "details", "section", "article", "header", "footer", "dl", "hr":
		s.block(2, shownIn(n))
	case "li", "summary", "thead", "tbody", "tfoot", "caption", "dt", "dd":
		s.block(1, shownIn(n))
	default:
		s.children(n)
	}
}

// listIn returns the items of a list, each behind its number or a dash.
func listIn(n *xhtml.Node) string {
	var s shown
	number, err := strconv.Atoi(attribute(n, "start"))
	if err != nil {
		number = 1
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != xhtml.ElementNode || c.Data != "li" {
			s.add(c)
			continue
		}
		mark := "- "
		if n.Data == "ol" {
			mark = strconv.Itoa(number) + ". "
			number++
		}
		s.block(1, mark+strings.ReplaceAll(shownIn(c), "\n", "\n"+strings.Repeat(" ", len(mark))))
	}
	return string(bytes.TrimRight(s.text, " \n"))
}

// codeIn returns a block of code with its lines as they are. Of what its author
// calls it only the name that makes it a suggestion stays.
func codeIn(n *xhtml.Node) string {
	var b strings.Builder
	kind := ""
	var walk func(*xhtml.Node)
	walk = func(n *xhtml.Node) {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == xhtml.TextNode {
				b.WriteString(c.Data)
			}
			if c.Type == xhtml.ElementNode {
				kind = attribute(c, "class")
				walk(c)
			}
		}
	}
	walk(n)
	switch kind = strings.TrimPrefix(kind, "language-"); kind {
	case "mermaid", "geojson", "topojson", "stl":
		return aPicture // GitHub draws it, and shows none of its comments
	case "suggestion":
	default:
		kind = ""
	}
	mark := "```"
	for strings.Contains(b.String(), mark) {
		mark += "`"
	}
	return mark + kind + "\n" + strings.TrimSuffix(b.String(), "\n") + "\n" + mark
}

func attribute(n *xhtml.Node, name string) string {
	for _, a := range n.Attr {
		if a.Key == name {
			return a.Val
		}
	}
	return ""
}
