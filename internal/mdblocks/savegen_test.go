package mdblocks_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark-emoji/definition"
	"github.com/yuin/goldmark/extension"
	gparser "github.com/yuin/goldmark/parser"
	mdhtml "github.com/yuin/goldmark/renderer/html"
	xhtml "golang.org/x/net/html"

	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
	"github.com/sunstoneinstitute/worklode/internal/mdrender"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestSaveAnyBlocks saves random blocks and checks that what a page of the
// stored Markdown shows is what the blocks show. The check reads rendered HTML
// and the blocks themselves, and shares no code with Save or the writer. No
// block here holds what Markdown cannot, so a refusal is a gap in the writer.
//
// SAVEGEN_N and SAVEGEN_SEED run more or other trees than the short run.
// SAVEGEN_OUT names a file for what is stored and its page, a JSON object a
// line, and SAVEGEN_PLAIN keeps to text that people type, so that other readers of Markdown can be held to the same page.
func TestSaveAnyBlocks(t *testing.T) {
	t.Parallel()
	n, seed := 400, uint64(1)
	if v, err := strconv.Atoi(os.Getenv("SAVEGEN_N")); err == nil {
		n = v
	}
	if v, err := strconv.ParseUint(os.Getenv("SAVEGEN_SEED"), 10, 64); err == nil {
		seed = v
	}
	var out *json.Encoder
	if name := os.Getenv("SAVEGEN_OUT"); name != "" {
		f, err := os.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		out = json.NewEncoder(f)
	}
	g := &gen{r: rand.New(rand.NewPCG(seed, 2)), words: corpusTexts(t), plain: os.Getenv("SAVEGEN_PLAIN") != ""}
	refused, wrong := map[string]int{}, 0
	shown := map[string]int{}
	start := time.Now()
	for i := range n {
		subject := []string{"doc", "rule", "task"}[i%3]
		g.task = subject == "task"
		blocks := g.blocks(0, 1+g.r.IntN(5))
		md, err := mdblocks.Save(subject, blocks)
		var no *model.BlockRefusal
		if errors.As(err, &no) {
			key := no.Reason + " " + no.BlockType
			if refused[key]++; shown[key] < 6 {
				shown[key]++
				small := shrink(blocks, func(b []model.EditorBlock) bool {
					_, err := mdblocks.Save(subject, b)
					return err != nil
				})
				js, _ := json.Marshal(small)
				raw, _ := mdblocks.Write(small)
				t.Logf("refused (%s) %s:\n %s\n wrote %q", subject, key, brief(js), raw)
			}
			continue
		} else if err != nil {
			t.Fatal(err)
		}
		if again := mdblocks.Normalize(md); !bytes.Equal(again, md) {
			t.Errorf("%q normalises to %q", md, again)
		}
		if out != nil {
			_ = out.Encode(map[string]string{"subject": subject, "markdown": string(md), "page": page(md, subject).String()})
		}
		if want, got := noHides(blocksShow(blocks, subject)), noHides(pageShows(md, subject)); want != got {
			if wrong++; wrong < 8 {
				small := shrink(blocks, func(b []model.EditorBlock) bool {
					md, err := mdblocks.Save(subject, b)
					return err == nil && noHides(blocksShow(b, subject)) != noHides(pageShows(md, subject))
				})
				md, _ := mdblocks.Save(subject, small)
				js, _ := json.Marshal(small)
				t.Errorf("(%s) stored %q\n from %s\n want %s\n  got %s", subject, md, brief(js), blocksShow(small, subject), pageShows(md, subject))
			}
		}
	}
	total := 0
	for _, c := range refused {
		total += c
	}
	t.Logf("%d trees in %s, %d read differently, %d refused %v", n, time.Since(start).Round(time.Millisecond), wrong, total, refused)
	if total > 0 {
		t.Errorf("%d of %d refused", total, n)
	}
}

func brief(js []byte) string {
	return strings.NewReplacer(`,"range":{"start":0,"end":0}`, "", `,"offset":0`, "", `"type":`, "").Replace(string(js))
}

// shrink returns the smallest blocks found that are still bad.
func shrink(blocks []model.EditorBlock, bad func([]model.EditorBlock) bool) []model.EditorBlock {
	for again := true; again; {
		again = false
		for _, next := range smaller(blocks) {
			if bad(next) {
				blocks, again = next, true
				break
			}
		}
	}
	return blocks
}

func smaller(bs []model.EditorBlock) [][]model.EditorBlock {
	var out [][]model.EditorBlock
	for i, b := range bs {
		out = append(out, slices.Delete(slices.Clone(bs), i, i+1))
		with := func(nb model.EditorBlock) {
			c := slices.Clone(bs)
			c[i] = nb
			out = append(out, c)
		}
		if len(b.Children) > 0 {
			out = append(out, slices.Concat(bs[:i:i], b.Children, bs[i+1:]))
			for _, k := range smaller(b.Children) {
				nb := b
				nb.Children = k
				with(nb)
			}
		}
		for _, c := range smallerRuns(b.Content) {
			nb := b
			nb.Content = c
			with(nb)
		}
		if tc := b.TableContent; tc != nil {
			for r := range tc.Rows {
				if len(tc.Rows) > 1 {
					ntc := *tc
					ntc.Rows = slices.Delete(slices.Clone(tc.Rows), r, r+1)
					nb := b
					nb.TableContent = &ntc
					with(nb)
				}
				for c := range tc.Rows[r].Cells {
					for _, runs := range smallerRuns(tc.Rows[r].Cells[c].Content) {
						ntc := *tc
						ntc.Rows = slices.Clone(tc.Rows)
						ntc.Rows[r].Cells = slices.Clone(tc.Rows[r].Cells)
						ntc.Rows[r].Cells[c].Content = runs
						nb := b
						nb.TableContent = &ntc
						with(nb)
					}
				}
			}
		}
	}
	return out
}

func smallerRuns(rs []model.InlineContent) [][]model.InlineContent {
	var out [][]model.InlineContent
	for i, r := range rs {
		out = append(out, slices.Delete(slices.Clone(rs), i, i+1))
		with := func(nr model.InlineContent) {
			c := slices.Clone(rs)
			c[i] = nr
			out = append(out, c)
		}
		for _, c := range smallerRuns(r.Content) {
			if len(c) > 0 {
				nr := r
				nr.Content = c
				with(nr)
			}
		}
		if len(r.Styles) > 0 {
			nr := r
			nr.Styles = nil
			with(nr)
		}
		cs := []rune(r.Text)
		for _, size := range []int{len(cs) / 2, len(cs) / 4, 1} {
			for at := 0; size > 0 && at+size <= len(cs) && len(cs) > 1; at += size {
				nr := r
				nr.Text = string(cs[:at]) + string(cs[at+size:])
				with(nr)
			}
		}
	}
	return out
}

func corpusTexts(t *testing.T) []string {
	var out []string
	files, _ := filepath.Glob("testdata/corpus/*.md")
	for _, f := range files[:60] {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range strings.Split(string(src), "\n") {
			if l != "" && !strings.Contains(l, "&") {
				out = append(out, l)
			}
		}
	}
	return out
}

// gen makes random blocks, as an editor may hold them.
type gen struct {
	r     *rand.Rand
	words []string
	task  bool
	plain bool
}

func pickOf[T any](g *gen, xs ...T) T { return xs[g.r.IntN(len(xs))] }

func (g *gen) chance(p float64) bool { return g.r.Float64() < p }

// bits are texts that mean something to Markdown, or nearly.
var bits = []string{
	"a", "b", "word", "two words", "(b)", "s", " ", " ", " ", "  ", "\u00a0", "\t", "\u3000", "é", "漢字", "ß", "🎉", "⚠️", "👩‍💻", "e\u0301", "\u200d", "“q”", "—",
	"*", "**", "***", "_", "__", "~", "~~", "`", "``", "```", "[", "]", "(", ")", "![", "](", "[x]", "[ ]", "[ ] ", "[x](y)", "[a]: /u", "[^1]", "[^1]: n", "<", ">", "<b>", "</b>", "<!--", "-->", "<div>", "<br>",
	"<a@b.co>", "<http://x.io>", "http://x.io/a_b", "https://x.io/(a)", "www.x.io", "a@b.co", "ftp://x.io", "//", "://", "@",
	"\\", "\\\\", "\\*", "\\{", "\\&", "\\@", "\\:", "\\a", "|", "\\|", "||", "|---|", "---|---", "a|b", ":--", ":-:|", "#", "# ", "## x", "#tag", " #", "-", "- ", "- x", "+ ", "* x", "1. ", "1)", "1. x", "12", "-5", "---", "***", "===", "=", "> ", ">q",
	":", ": ", ":::", "::: ", "::: {.callout-note}", ":x:", "10:30:45", "{", "}", "{}", "{#id}", "{.c}", "{a=1}", "{id}", " {#id}", "$x$", "$", "%", "^", "\"", "'", "!", "!!", "?", ".", "...", ",", ";", "&", "&&", "AT&T", "&#", "&x",
	"[[Task]]", "[[a|b]]", "[[", "]]", "WL-12", "C:\\dir\\_x", "a*b*c", "a_b_c", "2 * 3", "x<y", "x>y", "=>", "``` go", "~~~", "    code", "\tcode",
}

// plainBits are texts that people type, and what readers of Markdown take
// differently beside a delimiter.
var plainBits = []string{
	"a", "b", "word", "two words", "un", "(b)", "s", " ", " ", " ", " ", "é", "漢字", "🎉", "⚠️", "⚠", "→", "€", "+", "✓", "👩‍💻", "“q”", "—", "…", "\u00a0",
	"*", "**", "_", "~", "`", "[", "]", "(", ")", "http://x.io/a_b", "https://x.io", "www.x.io", "a@b.co", "$5", "%", "\"", "'", "!", "?", ".", ",", ":", ";", "&", "AT&T", "/", "-", "=", "#1",
	"snake_case_name", "2 * 3", "x < y", "=>", "C:\\dir", "10:30", "[[Task]]", "WL-12",
}

func (g *gen) text() string {
	if g.plain {
		return strings.TrimSpace(pickOf(g, plainBits...)) + pickOf(g, "", "", " ") + pickOf(g, plainBits...)
	}
	if g.chance(0.12) {
		l := g.words[g.r.IntN(len(g.words))]
		if g.chance(0.5) { // a piece of it
			c := []rune(l)
			i := g.r.IntN(len(c))
			l = string(c[i:min(len(c), i+1+g.r.IntN(30))])
		}
		return l
	}
	var b strings.Builder
	for range 1 + g.r.IntN(4) {
		b.WriteString(bits[g.r.IntN(len(bits))])
	}
	return b.String()
}

func (g *gen) styles(p float64) map[string]bool {
	s := map[string]bool{}
	for _, k := range []string{"bold", "italic", "strike"} {
		if g.chance(p) {
			s[k] = true
		}
	}
	if g.chance(p / 2) {
		s["code"] = true
	}
	return s
}

func (g *gen) runs(breaks bool) []model.InlineContent {
	var out []model.InlineContent
	if g.chance(0.05) {
		return nil
	}
	p := pickOf(g, 0, 0, 0.3, 0.6)
	text := func() string {
		s := g.text()
		if breaks && g.chance(0.12) {
			s = pickOf(g, "\n"+s, s+"\n", s+"\n"+g.text(), "\n", s+"\n\n"+g.text())
		}
		return s
	}
	for range 1 + g.r.IntN(5) {
		if g.chance(0.12) {
			l := model.InlineContent{Type: "link", Href: pickOf(g, "http://x.io", "/a/b", "a.md", "u(v)", "a b", "x_y*z", "a|b", "a<b>c", "#sec-1", "http://x.io/?a=1&b=2", "mailto:a@b.co", "a\\b", "a\\", "é", "a\"b", "<x", "")}
			for range 1 + g.r.IntN(3) {
				l.Content = append(l.Content, model.InlineContent{Type: "text", Text: text(), Styles: g.styles(p)})
			}
			out = append(out, l)
			continue
		}
		out = append(out, model.InlineContent{Type: "text", Text: text(), Styles: g.styles(p)})
	}
	return out
}

func propsOf(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

func (g *gen) blocks(depth, n int) []model.EditorBlock {
	var out []model.EditorBlock
	for range n {
		out = append(out, g.block(depth))
	}
	return out
}

func (g *gen) block(depth int) model.EditorBlock {
	kids := func() []model.EditorBlock {
		if depth > 4 || !g.chance(0.45) {
			return nil
		}
		return g.blocks(depth+1, 1+g.r.IntN(3))
	}
	typ := pickOf(g, "paragraph", "paragraph", "paragraph", "heading", "bulletListItem", "bulletListItem", "numberedListItem", "numberedListItem",
		"checkListItem", "codeBlock", "quote", "callout", "image", "table", "source")
	b := model.EditorBlock{ID: "x", Type: typ}
	switch typ {
	case "paragraph", "quote":
		if !g.chance(0.1) {
			b.Content = g.runs(true)
		}
		b.Props = propsOf(map[string]string{"textColor": "default", "textAlignment": "left"})
	case "heading":
		b.Content = g.runs(false)
		p := map[string]any{"level": 1 + g.r.IntN(6)}
		if !g.task && g.chance(0.3) {
			p["anchor"] = "sec-1.2"
		}
		b.Props = propsOf(p)
	case "bulletListItem":
		b.Content, b.Children = g.runs(true), kids()
	case "numberedListItem":
		b.Content, b.Children = g.runs(true), kids()
		if g.chance(0.2) {
			b.Props = propsOf(map[string]int{"start": pickOf(g, 0, 1, 2, 9, 10, 1999)})
		}
	case "checkListItem":
		b.Content, b.Children = g.runs(true), kids()
		b.Props = propsOf(map[string]bool{"checked": g.chance(0.5)})
	case "callout":
		b.Children = kids()
		if g.chance(0.7) {
			b.Content = g.runs(true)
		}
		b.Props = propsOf(map[string]string{"kind": pickOf(g, "note", "warning", "tip", "important", "caution")})
	case "codeBlock":
		var code strings.Builder
		for range g.r.IntN(5) {
			code.WriteString(pickOf(g, "", " ", "  ", "\t", "x", "```", "````", "~~~", ":::", "- a", "  y  ", "\ttab", "é", "    four", "<b>", "&amp;", "\\", "# h", "1. "))
			code.WriteString(pickOf(g, "", "\n", "\n", "\n\n"))
		}
		if code.Len() > 0 {
			b.Content = []model.InlineContent{{Type: "text", Text: code.String()}}
		}
		b.Props = propsOf(map[string]string{"language": pickOf(g, "", "go", "text", "mermaid", "c++", "c#", "objective-c", "a&b", "x_y")})
	case "image":
		b.Props = propsOf(map[string]any{"caption": strings.ReplaceAll(g.text(), "\n", " "), "url": pickOf(g, "/blob/x", "http://x.io/a b.png", "a(b", "x>y", ""), "name": "f.png", "showPreview": true})
	case "table":
		tc := &model.TableContent{Type: "tableContent"}
		w := 1 + g.r.IntN(3)
		for range 1 + g.r.IntN(3) {
			var row model.TableRow
			for range w {
				c := model.TableCell{Type: "tableCell", Props: propsOf(map[string]any{"colspan": 1, "rowspan": 1, "textColor": "default"})}
				if g.chance(0.8) {
					c.Content = g.runs(true)
				}
				row.Cells = append(row.Cells, c)
			}
			tc.Rows = append(tc.Rows, row)
		}
		b.TableContent = tc
	case "source":
		b.Props = propsOf(map[string]string{"markdown": pickOf(g, "<div>\nx\n</div>", "<!-- c -->", "a <id> b", "a[^n]\n\n[^n]: note", "[q]: /u", "***", "", "3. x `c\n   d` f", "7) x `c\n   d` f", "a <b>c</b>\nd", "|a|b|\n|:-|-|\n|1|2|3|")})
	}
	return b
}

// The page: what rendered HTML shows, one line per stretch of text, each
// character after the styles it is in.

func page(md []byte, subject string) *bytes.Buffer {
	opts := []gparser.Option{}
	if subject != "task" {
		opts = append(opts, gparser.WithAttribute())
	}
	r := goldmark.New(
		goldmark.WithExtensions(extension.GFM, mdrender.Emoji, mdrender.Callout, mdrender.CalloutFence),
		goldmark.WithParserOptions(opts...),
		goldmark.WithRendererOptions(mdhtml.WithUnsafe()))
	var out bytes.Buffer
	if err := r.Convert(md, &out); err != nil {
		out.WriteString(err.Error())
	}
	return &out
}

func pageShows(md []byte, subject string) string {
	var l lines
	pre, link := false, 0
	list := []int{} // the next number of each open list, -1 for bullets
	for z := xhtml.NewTokenizer(page(md, subject)); z.Next() != xhtml.ErrorToken; {
		tok := z.Token()
		end := tok.Type == xhtml.EndTagToken
		attr := func(k string) string {
			for _, a := range tok.Attr {
				if a.Key == k {
					return a.Val
				}
			}
			return ""
		}
		tag := tok.Data
		if tok.Type == xhtml.TextToken {
			tag = ""
		}
		switch tag {
		case "strong":
			l.set(&l.bold, !end)
		case "em":
			l.set(&l.italic, !end)
		case "del":
			l.set(&l.strike, !end)
		case "code":
			if pre {
				if !end {
					l.add("lang:" + strings.TrimPrefix(attr("class"), "language-") + "\n")
				}
				break
			}
			l.set(&l.code, !end)
		case "a":
			if end {
				l.link(link)
				break
			}
			l.href, link = "@"+sameURL(attr("href")), len(l.line)
		case "br":
			l.r('\n')
		case "ol":
			if end {
				list = list[:len(list)-1]
				break
			}
			from, err := strconv.Atoi(attr("start"))
			if err != nil {
				from = 1
			}
			list = append(list, from)
		case "ul":
			if list = append(list, -1); end {
				list = list[:len(list)-2]
			}
		case "li":
			l.flush()
			if end {
				l.depth--
				break
			}
			mark := "- "
			if n := list[len(list)-1]; n >= 0 {
				mark = fmt.Sprintf("%d. ", n)
				list[len(list)-1]++
			}
			l.head(mark)
			l.depth++
		case "input":
			box := "[ ]"
			if slices.ContainsFunc(tok.Attr, func(a xhtml.Attribute) bool { return a.Key == "checked" }) {
				box = "[x]"
			}
			l.head(box)
		case "img":
			l.head("image " + sameURL(attr("src")) + ": " + attr("alt"))
		case "p", "div":
			l.flush()
		case "pre":
			if pre = !end; end {
				l.verbatim()
				break
			}
			l.flush()
		case "h1", "h2", "h3", "h4", "h5", "h6", "tr", "td", "th", "table", "blockquote", "aside":
			l.flush()
			if end {
				l.depth--
				break
			}
			id, class := attr("id"), attr("class")
			if class != "" {
				class = " " + class
			}
			if id != "" {
				id = "#" + id
			}
			l.head(strings.Replace(tok.Data, "th", "td", 1) + class + id)
			l.depth++
		default:
			if tok.Type == xhtml.TextToken {
				for _, r := range tok.Data {
					if r == '\n' && !pre {
						r = ' '
					}
					l.r(r)
				}
			}
		}
	}
	l.flush()
	return l.out.String()
}

// lines collects text by line, with the styles of each character.
type lines struct {
	linked                     bool // in a link with a text of its own
	out                        strings.Builder
	line                       []char
	depth                      int
	bold, italic, strike, code int
	href                       string
}

type char struct {
	r     rune
	style string
}

func (l *lines) set(n *int, on bool) {
	if on {
		*n++
	} else {
		*n--
	}
}

func (l *lines) r(r rune) {
	s := ""
	if !unicode.IsSpace(r) || l.code > 0 {
		for name, n := range map[string]int{"b": l.bold, "i": l.italic, "s": l.strike, "c": l.code} {
			if n > 0 {
				s += name
			}
		}
		c := []rune(s)
		slices.Sort(c)
		s = string(c)
		s += l.href
	}
	l.line = append(l.line, char{r, s})
}

func (l *lines) add(s string) {
	for _, r := range s {
		l.line = append(l.line, char{r, ""})
	}
}

func (l *lines) head(s string) {
	l.flush()
	fmt.Fprintf(&l.out, "%s%s\n", strings.Repeat("  ", l.depth), s)
}

// flush ends a line of text: the spaces at its ends and beside a break go.
func (l *lines) flush() {
	blank := func(c char) bool {
		return (c.r == ' ' || c.r == '\t') && !strings.HasPrefix(c.style, "c") && c.style == ""
	}
	var parts [][]char
	part := []char{}
	for _, c := range append(l.line, char{r: '\n'}) {
		if c.r != '\n' {
			part = append(part, c)
			continue
		}
		for len(part) > 0 && blank(part[0]) {
			part = part[1:]
		}
		for len(part) > 0 && blank(part[len(part)-1]) {
			part = part[:len(part)-1]
		}
		parts = append(parts, part)
		part = []char{}
	}
	for len(parts) > 0 && len(parts[len(parts)-1]) == 0 {
		parts = parts[:len(parts)-1]
	}
	l.line = nil
	if len(parts) == 0 {
		return
	}
	l.out.WriteString(strings.Repeat("  ", l.depth))
	for i, p := range parts {
		if i > 0 {
			l.out.WriteString("⏎")
		}
		style := ""
		for _, c := range p {
			if c.style != style {
				l.out.WriteString("‹" + c.style + "›")
				style = c.style
			}
			l.out.WriteRune(c.r)
		}
	}
	l.out.WriteByte('\n')
}

func (l *lines) verbatim() {
	var b strings.Builder
	for _, c := range l.line {
		if c.r != 0 {
			b.WriteRune(c.r)
		}
	}
	l.line = nil
	// In a list, a page drops the spaces of a blank line of code.
	code := strings.Split(b.String(), "\n")
	for i := range code {
		if strings.TrimSpace(code[i]) == "" {
			code[i] = ""
		}
	}
	fmt.Fprintf(&l.out, "%s%q\n", strings.Repeat("  ", l.depth), strings.Join(code, "\n"))
}

// blocksShow is what blocks show, in the same form as pageShows.
func blocksShow(blocks []model.EditorBlock, subject string) string {
	var l lines
	l.blocks(blocks, subject)
	l.flush()
	return l.out.String()
}

func (l *lines) blocks(blocks []model.EditorBlock, subject string) {
	number, after := 0, "" // the type of the block above
	for _, b := range blocks {
		var p struct {
			Level                                          int
			Anchor, Language, Kind, Caption, URL, Markdown string
			Checked                                        bool
			Start                                          int
		}
		_ = json.Unmarshal(b.Props, &p)
		l.flush()
		switch b.Type {
		case "paragraph":
			l.runs(b.Content)
		case "heading":
			id := ""
			if p.Anchor != "" {
				id = "#" + p.Anchor
			}
			content := b.Content
			if m := lastID.FindStringSubmatch(tail(content)); m != nil && !strings.HasSuffix(strings.TrimSuffix(tail(content), strings.TrimLeft(m[0], " \t")), `\`) && subject != "task" && id == "" {
				// Typed, it is the heading's anchor, and no text.
				id, content = "#"+m[1], cut(content, len(m[0]))
			}
			l.head(fmt.Sprintf("h%d%s", p.Level, id))
			l.depth++
			l.runs(content)
			l.flush()
			l.depth--
		case "bulletListItem", "numberedListItem", "checkListItem":
			mark := "- "
			if b.Type == "numberedListItem" {
				// The editor numbers it by the block right above, even an empty one.
				if number++; after != b.Type {
					number = max(p.Start, 1)
				}
				mark = fmt.Sprintf("%d. ", number)
			}
			l.head(mark)
			l.depth++
			if b.Type == "checkListItem" {
				l.head(map[bool]string{true: "[x]", false: "[ ]"}[p.Checked])
			}
			l.runs(b.Content)
			l.flush()
			l.blocks(b.Children, subject)
			l.flush()
			l.depth--
		case "quote":
			l.head("blockquote")
			l.depth++
			l.runs(b.Content)
			l.flush()
			l.depth--
		case "callout":
			l.head("aside callout callout-" + p.Kind)
			l.depth++
			l.add(strings.ToUpper(p.Kind[:1]) + p.Kind[1:])
			l.flush()
			l.runs(b.Content)
			l.flush()
			l.blocks(b.Children, subject)
			l.flush()
			l.depth--
		case "codeBlock":
			if p.Language == "mermaid" {
				p.Language = "{mermaid}"
			}
			l.add("lang:" + p.Language + "\n")
			code := plain(b.Content)
			if strings.Trim(code, "\n") != "" {
				code += "\n" // the page's code ends its last line
			}
			l.add(code)
			l.verbatim()
		case "image":
			l.head("image " + sameURL(p.URL) + ": " + fromText(p.Caption, true))
		case "table":
			l.head("table")
			l.depth++
			for _, r := range b.TableContent.Rows {
				l.head("tr")
				l.depth++
				for _, c := range r.Cells {
					l.head("td")
					l.depth++
					l.runs(c.Content)
					l.flush()
					l.depth--
				}
				l.depth--
			}
			l.depth--
		case "source":
			page := pageShows(mdblocks.Normalize([]byte(p.Markdown)), subject)
			for _, line := range strings.Split(strings.TrimSuffix(page, "\n"), "\n") {
				if line != "" {
					l.out.WriteString(strings.Repeat("  ", l.depth) + line + "\n")
				}
			}
		}
		l.flush()
		after = b.Type
	}
}

// lastID matches an anchor typed at a heading's end.
var lastID = regexp.MustCompile(`\s*\{#([A-Za-z][\w.:-]*)\}\s*$`)

func plain(runs []model.InlineContent) string {
	var b strings.Builder
	for _, r := range runs {
		b.WriteString(r.Text)
		b.WriteString(plain(r.Content))
	}
	return b.String()
}

// tail is the text of runs after the last style or link.
func tail(runs []model.InlineContent) string {
	i := len(runs)
	for i > 0 && runs[i-1].Type == "text" && sameStyles(runs[i-1].Styles, nil) {
		i--
	}
	t := plain(runs[i:])
	if i > 0 {
		t = "x" + t
	}
	return t
}

// cut is runs without their last n bytes of text.
func cut(runs []model.InlineContent, n int) []model.InlineContent {
	runs = slices.Clone(runs)
	for i := len(runs) - 1; i >= 0 && n > 0; i-- {
		k := min(n, len(runs[i].Text))
		runs[i].Text, n = runs[i].Text[:len(runs[i].Text)-k], n-k
	}
	return runs
}

func (l *lines) runs(runs []model.InlineContent) {
	for i := 0; i < len(runs); i++ {
		r := runs[i]
		if r.Type == "link" {
			from := len(l.line)
			l.href = "@" + sameURL(r.Href)
			t := plain(r.Content)
			l.linked = r.Href != t && r.Href != "http://"+t && r.Href != "mailto:"+t
			l.runs(r.Content)
			l.linked = false
			l.link(from)
			continue
		}
		l.bold, l.italic, l.strike, l.code = one(r.Styles["bold"]), one(r.Styles["italic"]), one(r.Styles["strike"]), one(r.Styles["code"])
		text := r.Text
		for i+1 < len(runs) && runs[i+1].Type == "text" && sameStyles(runs[i+1].Styles, r.Styles) {
			i++
			text += runs[i].Text
		}
		if l.code == 0 {
			text = fromText(text, l.linked)
		}
		for _, c := range text {
			if c == '\n' {
				l.line = append(l.line, char{r: c})
				continue
			}
			l.r(c)
		}
		l.bold, l.italic, l.strike, l.code = 0, 0, 0, 0
	}
}

// link ends the link whose text began at from. One that is only its own URL is
// what a page makes of the URL as text.
func (l *lines) link(from int) {
	var text strings.Builder
	for _, c := range l.line[from:] {
		text.WriteRune(c.r)
	}
	t := sameURL(strings.TrimSpace(text.String()))
	if h := strings.TrimPrefix(l.href, "@"); h == t || h == "http://"+t || h == "mailto:"+t {
		for i := range l.line[from:] {
			c := &l.line[from+i]
			c.style = strings.TrimSuffix(c.style, l.href)
		}
	}
	l.href = ""
}

func one(on bool) int {
	if on {
		return 1
	}
	return 0
}

func sameStyles(a, b map[string]bool) bool {
	for _, s := range []string{"bold", "italic", "strike", "code"} {
		if a[s] != b[s] {
			return false
		}
	}
	return true
}

// sameURL is u with nothing percent-encoded.
func sameURL(u string) string {
	if d, err := url.PathUnescape(u); err == nil {
		return d
	}
	return u
}

var entities = regexp.MustCompile(`^&(?:#\d{1,7}|#[xX][0-9a-fA-F]{1,6}|\w+);`)
var host = regexp.MustCompile(`^[-\w@:%.+~#=]+\.[a-z]+(?::\d+)?`)
var shortcodes = regexp.MustCompile(`^:[^:\s]+:`)
var hides = regexp.MustCompile(`\\+([&:@{\[\]])`)

// fromText is typed text as a page shows it: with its entities and emoji, and
// without a backslash that keeps a character from being read as one.
func fromText(t string, linked bool) string {
	var b strings.Builder
	link := 0 // the end of the URL that i is in, where a page reads no emoji
	for i := 0; i < len(t); i++ {
		if i == 0 || strings.ContainsRune(" \n\t\v\f\r*_~(", rune(t[i-1])) {
			for _, start := range []string{"http://", "https://", "ftp://", "www."} {
				if after, ok := strings.CutPrefix(t[i:], start); ok && !linked {
					n := len(host.FindString(after))
					if n > 0 && n < len(after) && strings.ContainsRune("/?#", rune(after[n])) {
						n = strings.IndexFunc(after+" ", func(r rune) bool {
							return r <= ' ' || r > '~' || strings.ContainsRune(`*<\|`, r) || r == '$' && start == "www."
						})
					}
					link = max(link, i+len(start)*min(n, 1)+n)
				}
			}
		}
		if i == 0 || t[i-1] != '\\' {
			if m := entities.FindString(t[i:]); m != "" {
				if c := html.UnescapeString(m); !strings.HasSuffix(c, ";") || c == ";" {
					b.WriteString(c)
					i += len(m) - 1
					continue
				}
			}
			if m := shortcodes.FindString(t[i:]); m != "" && i >= link {
				if e, ok := emojis.Get(m[1 : len(m)-1]); ok {
					b.WriteString(string(e.Unicode))
					i += len(m) - 1
					continue
				}
			}
		}
		b.WriteByte(t[i])
	}
	return b.String()
}

// noHides is a page's or blocks' text without the backslashes that a page hides
// and the editor shows, and without the number of a list item kept as source,
// which the editor shows as it is stored.
func noHides(t string) string {
	return sourceItem.ReplaceAllString(hides.ReplaceAllString(t, "$1"), "$1")
}

var sourceItem = regexp.MustCompile(`\d+\.( \n *x ‹c›c d‹› f)`)

var emojis = definition.Github()
