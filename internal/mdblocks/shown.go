package mdblocks

import (
	"encoding/json"
	"html"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/yuin/goldmark-emoji/definition"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// shown is what a block shows a reader, in the one form in which a block a
// person edited equals the block its stored Markdown reads as. It is made from
// blocks alone and knows nothing of how the writer spells them.
//
// These differences are not text, or WL-REQ-1871 reads them from the text
// itself, so they are gone here: an empty paragraph; spaces and tabs at the
// ends of a block's text and beside a line break; line breaks at its end; a
// style on whitespace at the edge of a styled stretch; an entity or an emoji
// shortcode in place of its character; a heading's `{#id}` in place of its
// anchor. An empty list item's first paragraph is its own text in Markdown.
type shown struct {
	kind string
	prop string // the type's own property, such as a heading's level
	num  int    // a numbered item's number, as displayed
	text []glyph
	rows [][][]glyph
	kids []shown
	at   *place
	read bool // from the Markdown of a source block
}

// place is where a block is in the blocks a person edited.
type place struct {
	block *model.EditorBlock
	path  []int
}

// glyph is one character as shown.
type glyph struct {
	r                          rune
	bold, italic, strike, code bool
	href                       string
	self                       bool // the link is only its own URL
	link                       int  // which link of the text it is in, 0 for none; not compared
}

// like reports whether a person who typed g finds it unchanged in back. A URL
// typed as text comes back as a link to itself.
func (g glyph) like(back glyph) bool {
	if g.href == "" && back.self {
		back.href = ""
	}
	g.link, back.link, g.self, back.self = 0, 0, false, false
	return g == back
}

func likeText(a, b []glyph) bool { return slices.EqualFunc(a, b, glyph.like) }

// show is blocks as shown. With attrs, a heading's `{#id}` is its anchor. from,
// when set, is the path of the blocks' parent, and each block keeps its place.
func show(blocks []model.EditorBlock, attrs bool, from []int) []shown {
	var out []shown
	num := 0
	gap := true // no numbered item is right above, not even an empty paragraph is between
	for i := range blocks {
		b := &blocks[i]
		s := shown{kind: b.Type}
		if from != nil {
			s.at = &place{b, append(slices.Clip(from), i)}
		}
		if b.Type != "codeBlock" {
			s.text = glyphs(b.Content)
		}
		s.kids = show(b.Children, attrs, pathOf(s.at))
		own := shown{kind: "paragraph", text: s.text, at: s.at}
		var p struct {
			Level                                          int
			Anchor, Language, Kind, Caption, URL, Markdown string
			Checked                                        bool
			Start                                          *int
		}
		_ = json.Unmarshal(b.Props, &p)
		switch b.Type {
		case "paragraph":
			if len(s.text) == 0 && len(s.kids) == 0 {
				gap = true
				continue
			}
		case "heading":
			if from != nil && attrs && p.Anchor == "" {
				p.Anchor, s.text = typedAnchor(b.Content, s.text)
			}
			s.prop = strings.Repeat("#", max(p.Level, 1)) + p.Anchor
		case "bulletListItem", "numberedListItem":
			if len(s.text) == 0 && len(s.kids) > 0 && s.kids[0].kind == "paragraph" && len(s.kids[0].kids) == 0 {
				s.text, s.kids = s.kids[0].text, s.kids[1:]
			}
		case "checkListItem":
			s.prop = map[bool]string{true: "x", false: " "}[p.Checked]
		case "codeBlock":
			s.prop = codeLang(strings.TrimSpace(p.Language))
			for _, r := range b.Content {
				for _, c := range r.Text {
					s.text = append(s.text, glyph{r: c})
				}
			}
		case "callout":
			if s.prop = p.Kind; p.Kind == "" {
				s.prop = "note"
			}
			if len(s.text) > 0 {
				s.kids = append([]shown{own}, s.kids...)
			} else if len(s.kids) > 0 && s.kids[0].kind == "paragraph" {
				s.prop += ", own line empty"
			}
			s.text = nil
		case "image":
			s.prop = hrefShown(p.URL)
			s.text = linkGlyphs(p.Caption)
		case "table":
			s.rows = showRows(b.TableContent)
		case "source":
			if s.prop = strings.TrimRight(p.Markdown, " \t\r\n"); s.prop == "" {
				gap = true
				continue
			}
		}
		if b.Type == "numberedListItem" {
			switch {
			case !gap:
				num++
			case p.Start != nil && *p.Start > 0:
				num = *p.Start
			default:
				num = 1
			}
			s.num = num
		}
		gap = b.Type != "numberedListItem"
		out = append(out, s)
	}
	return out
}

// typedAnchor is the anchor at the end of a heading's text, and the text before it.
func typedAnchor(runs []model.InlineContent, text []glyph) (string, []glyph) {
	n := len(runs)
	for n > 0 && runs[n-1].Type == "text" && sameStyles(runs[n-1].Styles, nil) {
		n--
	}
	tail := strings.TrimRight(plainText(runs[n:]), " \t")
	m := lastAnchor.FindStringSubmatch(tail)
	if m == nil || strings.HasSuffix(tail[:len(tail)-len(m[0])], `\`) {
		return "", text
	}
	return m[1], trim(text[:len(text)-len(m[0])])
}

func pathOf(p *place) []int {
	if p == nil {
		return nil
	}
	return p.path
}

// showRows is a table's cells, short rows filled up with empty ones.
func showRows(tc *model.TableContent) [][][]glyph {
	if tc == nil {
		return nil
	}
	width := 0
	for _, r := range tc.Rows {
		width = max(width, len(r.Cells))
	}
	rows := make([][][]glyph, len(tc.Rows))
	for i, r := range tc.Rows {
		rows[i] = make([][]glyph, width)
		for j, c := range r.Cells {
			rows[i][j] = glyphs(c.Content)
		}
	}
	return rows
}

// glyphs is the text of runs as shown.
func glyphs(runs []model.InlineContent) []glyph {
	var out []glyph
	links := 0
	var add func(runs []model.InlineContent, href string, link int, url bool)
	add = func(runs []model.InlineContent, href string, link int, url bool) {
		for i := 0; i < len(runs); {
			r := runs[i]
			i++
			if r.Type == "link" {
				links++
				from := len(out)
				target := hrefShown(r.Href)
				if target == "" {
					target = "\x00" // it is a link still
				}
				add(r.Content, target, links, isURL(r))
				if len(out) == from {
					continue // no one sees a link with no text
				}
				t := hrefShown(textOf(out[from:]))
				if h := out[from].href; h == t || h == "mailto:"+t || h == "http://"+t {
					for j := range out[from:] {
						out[from+j].self = true
					}
				}
				continue
			}
			g := glyph{bold: r.Styles["bold"], italic: r.Styles["italic"], strike: r.Styles["strike"], code: r.Styles["code"], href: href, link: link}
			var joined strings.Builder
			joined.WriteString(r.Text)
			for ; i < len(runs) && runs[i].Type != "link" && sameStyles(runs[i].Styles, r.Styles); i++ {
				joined.WriteString(runs[i].Text)
			}
			text := joined.String()
			if !g.code {
				text = readMarks(text, true, link > 0 && !url)
			}
			for _, c := range text {
				g.r = c
				if out = append(out, g); c == '\n' {
					out[len(out)-1].code = false // a line break ends a code span
				}
			}
		}
	}
	add(runs, "", 0, false)
	return settle(trim(out))
}

func sameStyles(a, b map[string]bool) bool {
	for _, s := range []string{"bold", "italic", "strike", "code"} {
		if a[s] != b[s] {
			return false
		}
	}
	return true
}

func textOf(gs []glyph) string {
	var b strings.Builder
	for _, g := range gs {
		b.WriteRune(g.r)
	}
	return b.String()
}

// hrefShown is a link target with the characters that no URL holds as they are
// in their percent-encoded form, which every reader takes for the same target.
func hrefShown(u string) string { return hrefChars.Replace(u) }

var hrefChars = strings.NewReplacer("<", "%3C", ">", "%3E", "|", "%7C", `\`, "%5C", "\n", "%0A", "\r", "%0D", "\t", "%09")

var entity = regexp.MustCompile(`\A&(?:#[0-9]{1,7}|#[xX][0-9a-fA-F]{1,6}|[a-zA-Z][a-zA-Z0-9]*);`)

var emojis = definition.Github()

// urlText matches a URL as goldmark's linkify extension does.
var urlText = regexp.MustCompile(`(?:^|[\s*_~(])((?:(?:https?|ftp)://|www\.)[-a-zA-Z0-9@:%._+~#=]{1,256}\.[a-z]+(?::\d+)?(?:[/#?][-a-zA-Z0-9@:%_+.~#$!?&/=();,'">^{}\[\]` + "`" + `]*)?)`)

// readEmoji is t with its emoji shortcodes as emoji.
func readEmoji(t string, link bool) string { return readMarks(t, false, link) }

// readMarks is t with its emoji shortcodes and, with entities, its entities as
// their characters. A URL holds no shortcode, but for one in a link's text or a
// caption, which is not itself a link.
func readMarks(t string, entities, link bool) string {
	if !strings.ContainsAny(t, "&:") {
		return t
	}
	var b strings.Builder
	var urls [][]int
	if !link {
		urls = urlText.FindAllStringIndex(t, -1)
	}
	for i := 0; i < len(t); i++ {
		for len(urls) > 0 && i >= urls[0][1] {
			urls = urls[1:]
		}
		c := t[i]
		if c == ':' && len(urls) > 0 && i >= urls[0][0] {
			c = 0 // a URL's own
		}
		if i > 0 && t[i-1] == '\\' {
			c = 0 // the backslash keeps it from being read
		}
		switch c {
		case '&':
			if m := entity.FindString(t[i:]); entities && entityText(m) != "" {
				b.WriteString(entityText(m))
				i += len(m) - 1
				continue
			}
		case ':':
			if n := strings.IndexByte(t[i+1:], ':'); n > 0 && n < 64 {
				if e, ok := emojis.Get(t[i+1 : i+1+n]); ok {
					b.WriteString(string(e.Unicode))
					i += n + 1
					continue
				}
			}
		}
		b.WriteByte(t[i])
	}
	return b.String()
}

// entityText is the text of an entity, or "" when it is not one.
func entityText(m string) string {
	if t := html.UnescapeString(m); m != "" && t != "" && t != m && (t == ";" || !strings.HasSuffix(t, ";")) {
		return t
	}
	return ""
}

func isBlank(g glyph) bool { return !g.code && (g.r == ' ' || g.r == '\t') }

// trim drops the spaces and tabs at the ends of a text and beside its line
// breaks, and the line breaks at its end.
func trim(gs []glyph) []glyph {
	out := gs[:0:0]
	for i, g := range gs {
		if isBlank(g) {
			if len(out) == 0 || out[len(out)-1].r == '\n' {
				continue
			}
			j := i
			for j < len(gs) && isBlank(gs[j]) {
				j++
			}
			if j == len(gs) || gs[j].r == '\n' {
				continue
			}
		}
		out = append(out, g)
	}
	for len(out) > 0 && out[len(out)-1].r == '\n' {
		out = out[:len(out)-1]
	}
	return out
}

// linkGlyphs is the glyphs of plain text in a link or a caption.
func linkGlyphs(t string) []glyph {
	var out []glyph
	for _, c := range readMarks(t, true, true) {
		out = append(out, glyph{r: c})
	}
	return trim(out)
}

// settle takes from whitespace what cannot be seen on it: bold and italic, a
// link from a line break at the link's edge, and strike unless it runs from the
// character before, over all the whitespace, to the one after, with no link's
// edge between.
func settle(gs []glyph) []glyph {
	for i, j := 0, 0; i < len(gs); i = j {
		for j = i + 1; j < len(gs) && gs[j].link == gs[i].link; j++ {
		}
		if gs[i].link == 0 {
			continue
		}
		for k := i; k < j && gs[k].r == '\n'; k++ {
			gs[k].href, gs[k].link, gs[k].self = "", 0, false
		}
		for k := j - 1; k >= i && gs[k].r == '\n'; k-- {
			gs[k].href, gs[k].link, gs[k].self = "", 0, false
		}
	}
	link := func(i int) int { // a URL that is a link to itself is as good as none
		if gs[i].self {
			return 0
		}
		return gs[i].link
	}
	space := func(g glyph) bool { return !g.code && unicode.IsSpace(g.r) }
	for i, j := 0, 0; i < len(gs); i = j {
		j = i + 1
		if !space(gs[i]) {
			continue
		}
		strike := gs[i].strike
		for ; j < len(gs) && space(gs[j]) && link(j) == link(i); j++ {
			strike = strike && gs[j].strike
		}
		strike = strike && i > 0 && j < len(gs) && link(i-1) == link(i) && link(j) == link(i) && gs[i-1].strike && gs[j].strike
		for k := i; k < j; k++ {
			gs[k].bold, gs[k].italic, gs[k].strike = false, false, strike && gs[k].r != '\n'
		}
	}
	return gs
}
