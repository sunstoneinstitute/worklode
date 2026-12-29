package mdblocks

import (
	"bytes"
	"regexp"
	"slices"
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

// guard is Parse, and the saved form of the blocks it returns.
func guard(md []byte, opts ...Option) (blocks []model.EditorBlock, saved []byte, err error) {
	parsed, err := parse(md, opts...)
	if err != nil {
		return nil, nil, err
	}
	pc := gparser.NewContext()
	var want string
	keeps := func(bs []model.EditorBlock) bool {
		blocks = bs
		saved, err = Write(bs)
		return err == nil && meaning(saved, withRefs(pc)) == want
	}
	// A body in its stored form, the usual one, needs no rendering.
	if saved, err = Write(parsed); err != nil || bytes.Equal(saved, md) {
		return parsed, saved, err
	}
	if want = meaning(md, pc); keeps(parsed) {
		return blocks, saved, nil
	}

	sourced := func(bs []model.EditorBlock, r model.ByteRange) []model.EditorBlock {
		part, err := Write(bs)
		if err == nil && meaning(part, withRefs(pc)) == meaning(md[r.Start:r.End], withRefs(pc)) {
			return bs
		}
		return []model.EditorBlock{source(md, r)}
	}
	// Check each block or list alone, then together with the one before it:
	// the blank line written between them can change either.
	var out []model.EditorBlock
	last := 0 // where the previous one starts in out
	for i, j := 0, 0; i < len(parsed); i = j {
		for j = i + 1; isItem(parsed[i]) && j < len(parsed) && isItem(parsed[j]); j++ {
		}
		r := model.ByteRange{Start: lineStart(md, parsed[i].Range.Start), End: parsed[j-1].Range.End}
		next := sourced(parsed[i:j], r)
		if len(out) > 0 {
			r.Start = lineStart(md, out[last].Range.Start)
			both := slices.Concat(out[last:], next)
			if joined := sourced(both, r); len(joined) < len(both) {
				out, next = out[:last], joined
			}
		}
		last = len(out)
		out = append(out, next...)
	}
	if !keeps(out) {
		blocks = []model.EditorBlock{source(md, model.ByteRange{End: len(md)})}
		saved, err = Write(blocks)
	}
	return blocks, saved, err
}

// withRefs is a parse context that knows the link reference definitions from
// found, so a part of a body reads as it does in the whole.
func withRefs(from gparser.Context) gparser.Context {
	pc := gparser.NewContext()
	for _, r := range from.References() {
		pc.AddReference(r)
	}
	return pc
}

// toHTML reads a body as the cockpit does. It leaves out what only decorates
// the page: syntax colours, diagrams and the links on task refs.
var toHTML = goldmark.New(
	goldmark.WithExtensions(extension.GFM, mdrender.Emoji, mdrender.Callout, mdrender.CalloutFence),
	goldmark.WithRendererOptions(html.WithUnsafe(), renderer.WithNodeRenderers(util.Prioritized(looseText{}, 1))))

// looseText renders the text of a tight list as that of a loose one: the
// writer makes every list tight.
type looseText struct{}

func (looseText) RegisterFuncs(r renderer.NodeRendererFuncRegisterer) {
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
}

// blockTags are the elements beside which HTML ignores a space.
var blockTags = map[string]bool{"p": true, "ul": true, "ol": true, "li": true, "blockquote": true, "aside": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "hr": true, "br": true, "pre": true, "div": true,
	"table": true, "thead": true, "tbody": true, "tr": true, "th": true, "td": true}

var (
	spaces    = regexp.MustCompile(`\s+`)
	langBrace = strings.NewReplacer("{.", "", "{", "", "}", "")
)

// meaning is md's HTML in a form that is equal for two bodies that read the
// same. It ignores the whitespace HTML ignores, how styles and links nest,
// and what the writer changes on purpose: the braces around a code language
// and the break between two bullet lists. Bytes below a space, which no body
// text needs, keep tags apart from text that looks like one.
func meaning(md []byte, pc gparser.Context) string {
	const block, inline, style, mark = "\x01", "\x02", "\x03", "\x04"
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
				out = append(out, style+now+style...)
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
			if t.String() == "<ul>" && bytes.HasSuffix(out, []byte("</ul>"+block)) {
				out = out[:len(out)-len(block+"</ul>"+block)]
				continue
			}
			out = append(out, block+t.String()+block...)
		default:
			if pre && end {
				out = bytes.TrimRight(out, " \t\r\n")
			}
			if pre && t.Data == "code" && len(t.Attr) == 1 {
				t.Attr[0].Val = langBrace.Replace(t.Attr[0].Val)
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
