package mdblocks

import (
	"bytes"
	"fmt"
	"regexp"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	gparser "github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/util"
	xhtml "golang.org/x/net/html"

	"github.com/sunstoneinstitute/worklode/internal/mdrender"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// Parse returns md's top-level blocks. Each block's Range is the byte span of
// its node, including list markers and fence lines, without the final newline.
//
// Saving the blocks keeps what md means (WL-REQ-1867): a block, or a list with
// all its items, that would render differently once saved is a `source` block.
func Parse(md []byte, opts ...Option) ([]model.EditorBlock, error) {
	blocks, _, err := guard(md, opts...)
	return blocks, err
}

const (
	// maxGuarded is the longest body guard renders. The cockpit shows a longer
	// one as plain text, so a save keeps it as written.
	maxGuarded = 512 << 10
	// maxRepair bounds the bytes guard renders, over all the parts it tries, to
	// find the blocks a save would change. A body that needs more is source as a
	// whole.
	maxRepair = 4 << 20
)

// part is what a save keeps or loses together: a block, or a list's items.
type part struct {
	blocks []model.EditorBlock
	r      model.ByteRange
}

// guard is Parse, and the saved form of the blocks it returns. It runs on every
// read of a body as blocks, so its cost is bounded: repair has a budget of
// rendered bytes, 32 times the body's length and at most maxRepair. A body that
// is over mdrender.Limits is source as a whole.
func guard(md []byte, opts ...Option) (blocks []model.EditorBlock, saved []byte, err error) {
	stored := md
	md = md[:textEnd(md)] // source leaves out blank lines at the end
	asSource := func() ([]model.EditorBlock, []byte, error) {
		blocks := []model.EditorBlock{source(md, model.ByteRange{End: len(md)})}
		saved, err := Write(blocks)
		return blocks, saved, err
	}
	parsed, err := parse(md, opts...)
	if err != nil {
		return asSource()
	}
	// A body in its stored form, the usual one, needs no rendering.
	w := newWriter(configOf(opts).attrs(), parsed)
	w.exact = true
	if saved, err = w.write(parsed); err != nil || bytes.Equal(saved, stored) {
		return parsed, saved, err
	}
	left := min(maxRepair, 64<<10+32*len(md)) // the budget
	// Once indented, a list is as long as the square of its depth.
	if len(parsed) > 0 && (max(len(md), len(saved)) > maxGuarded || len(saved) > left) {
		return asSource()
	}
	body := gparser.NewContext()
	want := meaning(md, body)
	if _, ok := mdrender.Work(body); !ok {
		return asSource()
	}
	keeps := func() bool {
		pc := gparser.NewContext()
		is := meaning(saved, pc)
		_, ok := mdrender.Work(pc)
		return ok && is == want
	}
	if keeps() {
		return parsed, saved, nil
	}
	if len(parsed) == 0 { // goldmark has a node for none of md
		return asSource()
	}

	read := func(md []byte) (string, bool) {
		pc := partContext{gparser.NewContext(), body}
		is := meaning(md, pc)
		work, ok := mdrender.Work(pc)
		left -= work / 8 // a byte of work is cheaper than one rendered
		return is, ok
	}
	same := func(p part) bool {
		if left < 0 {
			return true // to stop repair
		}
		in := md[p.r.Start:p.r.End]
		out, err := w.write(p.blocks)
		left -= len(in) + len(out) + 512 // for the set-up, most of a short part's cost
		if err != nil {
			return false
		}
		was, _ := read(in)
		is, ok := read(out)
		return ok && is == was
	}
	if fixed := repair(md, parts(md, parsed), same); left >= 0 {
		blocks = join(fixed).blocks
		fix := newWriter(w.attrs, blocks)
		fix.exact = true
		if saved, err = fix.write(blocks); err == nil && keeps() {
			return blocks, saved, nil
		}
	}
	return asSource()
}

// parts groups blocks: the items of a list are one part.
func parts(md []byte, blocks []model.EditorBlock) []part {
	var out []part
	for i, b := range blocks {
		if i > 0 && isItem(blocks[i-1]) && isItem(b) {
			p := &out[len(out)-1]
			p.blocks = append(p.blocks, b)
			p.r.End = max(p.r.End, b.Range.End)
			continue
		}
		out = append(out, part{[]model.EditorBlock{b}, model.ByteRange{Start: lineStart(md, b.Range.Start), End: b.Range.End}})
	}
	return out
}

// join is ps, which follow each other, as one part.
func join(ps []part) part {
	p := ps[0]
	p.blocks = nil
	for _, q := range ps {
		p.blocks = append(p.blocks, q.blocks...)
		p.r.End = max(p.r.End, q.r.End)
	}
	return p
}

// repair returns ps with each part that a save changes as source. It halves ps
// until a half is the same, so it renders few parts when few change.
func repair(md []byte, ps []part, same func(part) bool) []part {
	all := join(ps)
	if same(all) {
		return ps
	}
	asSource := func(p part) part {
		return part{[]model.EditorBlock{source(md, p.r)}, p.r}
	}
	if len(ps) == 1 {
		return []part{asSource(all)}
	}
	out, rest := repair(md, ps[:len(ps)/2:len(ps)/2], same), repair(md, ps[len(ps)/2:], same)
	// The blank line a save writes between two parts can change either. Joining
	// ever more at a time keeps a long run of such parts cheap.
	for joined := 0; len(rest) > 0 && !same(join([]part{out[len(out)-1], rest[0]})); {
		n := min(1+joined/8, len(rest))
		out[len(out)-1] = asSource(join(append(out[len(out)-1:], rest[:n]...)))
		rest, joined = rest[n:], joined+n
	}
	return append(out, rest...)
}

// partContext reads the links of a part by the definitions of the whole body.
type partContext struct {
	gparser.Context
	body gparser.Context
}

func (c partContext) Reference(label string) (gparser.Reference, bool) {
	return c.body.Reference(label)
}

// toHTML reads a body as the cockpit does. It leaves out what only decorates
// the page: syntax colours, diagrams and the links on task refs.
var toHTML = goldmark.New(
	goldmark.WithExtensions(extension.GFM, mdrender.Emoji, mdrender.Callout, mdrender.CalloutFence, mdrender.Limits),
	goldmark.WithRendererOptions(html.WithUnsafe(), renderer.WithNodeRenderers(util.Prioritized(allText{}, 1))))

// allText renders the text of a tight list as that of a loose one, since the
// writer makes every list tight, and a link reference definition, which a page
// does not show, as its text.
type allText struct{}

func (allText) RegisterFuncs(r renderer.NodeRendererFuncRegisterer) {
	p := func(w util.BufWriter, _ []byte, _ ast.Node, entering bool) (ast.WalkStatus, error) {
		tag := "</p>"
		if entering {
			tag = "<p>"
		}
		_, _ = w.WriteString(tag)
		return ast.WalkContinue, nil
	}
	r.Register(ast.KindTextBlock, p)
	r.Register(ast.KindParagraph, p)
	r.Register(ast.KindLinkReferenceDefinition, func(w util.BufWriter, _ []byte, n ast.Node, entering bool) (ast.WalkStatus, error) {
		if d := n.(*ast.LinkReferenceDefinition); entering {
			_, _ = fmt.Fprintf(w, "<p>\x05%s\x05%s\x05%s</p>", util.EscapeHTML(d.Label), util.EscapeHTML(d.Destination), util.EscapeHTML(d.Title))
		}
		return ast.WalkContinue, nil
	})
}

// blockTags are the elements beside which HTML ignores a space.
var blockTags = map[string]bool{"p": true, "ul": true, "ol": true, "li": true, "blockquote": true, "aside": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "hr": true, "br": true, "pre": true, "div": true,
	"table": true, "thead": true, "tbody": true, "tr": true, "th": true, "td": true}

var spaces = regexp.MustCompile(`\s+`)

// meaning is md's HTML in a form that is equal for two bodies that read the
// same. It ignores the whitespace HTML ignores, how styles and links nest,
// and the braces around a code language, which the writer drops on purpose.
// Bytes below a space, which no body text needs, keep tags apart from text
// that looks like one.
func meaning(md []byte, pc gparser.Context) string {
	const block, inline, style, mark = "\x01", "\x02", "\x03", "\x04"
	md = md[:textEnd(md)]
	var page bytes.Buffer
	_ = toHTML.Convert(md, &page, gparser.WithContext(pc)) // a bytes.Buffer takes every write
	var out []byte
	open := map[string]int{"em": 0, "strong": 0, "del": 0}
	shown, pre := "", false // the styles of the last text, and whether <pre> is open
	for z := xhtml.NewTokenizer(&page); z.Next() != xhtml.ErrorToken; {
		t := z.Token()
		_, styled := open[t.Data]
		end := t.Type == xhtml.EndTagToken
		switch {
		case t.Type == xhtml.TextToken:
			if !pre {
				t.Data = spaces.ReplaceAllString(t.Data, " ")
				if len(out) == 0 || bytes.HasSuffix(out, []byte(block)) {
					t.Data = strings.TrimPrefix(t.Data, " ")
				}
			}
			now := ""
			for _, s := range []string{"em", "strong", "del"} {
				if open[s] > 0 {
					now += s[:1]
				}
			}
			if now != shown && strings.TrimSpace(t.Data) != "" {
				text := strings.TrimLeft(t.Data, " ") // no one sees where on a space a style starts
				out = append(out, t.Data[:len(t.Data)-len(text)]+style+now+style...)
				t.Data = text
				shown = now
			}
			out = append(out, t.Data...)
		case styled && end:
			open[t.Data]--
		case styled:
			open[t.Data]++
		case blockTags[t.Data]:
			if t.Data == "pre" {
				pre = !end
			}
			if !end {
				t.Type = xhtml.StartTagToken // <br/> is <br>
			}
			out = bytes.TrimRight(out, " \t\r\n")
			out = append(out, block+t.String()+block...)
		default:
			if pre && end {
				out = bytes.TrimRight(out, " \t\r\n")
			}
			if pre && t.Data == "code" && len(t.Attr) == 1 {
				t.Attr[0].Val = codeLang(strings.TrimPrefix(t.Attr[0].Val, "language-"))
			}
			out = append(out, inline+t.String()+inline...)
		}
	}
	out = bytes.TrimRight(out, " \t\r\n")
	for _, m := range mdrender.TermMarks(string(md)) {
		out = append(out, mark+m.Term+mark+m.Text...)
	}
	return string(out)
}
