package mdrender

import (
	"html/template"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yuin/goldmark"
	gast "github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
)

// TestOverLimitIsPlainText: a body past Limits is shown whole, as plain text,
// and marks no term, since the page links none.
func TestOverLimitIsPlainText(t *testing.T) {
	for name, md := range map[string]string{
		"nesting": "[[Task]]\n\n" + strings.Repeat("- ", 1000) + "a\n",
		"images":  "[[Task]]\n\n" + strings.Repeat("![a](", 4000) + "<b>\n",
	} {
		plain := template.HTML(template.HTMLEscapeString(md))
		for kind, f := range map[string]flavour{"task": taskFlavour, "doc": docFlavour} {
			if got, outcome := render(f, ProjectKeys{}, md); got != plain || outcome != outcomeFallback {
				t.Errorf("%s, %s: outcome %s, want the body as text", name, kind, outcome)
			}
		}
		if marks := TermMarks(md); marks != nil {
			t.Errorf("%s: marks %+v", name, marks)
		}
	}
}

// TestLimitsAreFarAboveBodies: no body in the corpus fixture takes a hundredth
// of the work Limits allows, and long bodies of ordinary text are rendered.
func TestLimitsAreFarAboveBodies(t *testing.T) {
	files, _ := filepath.Glob("../mdblocks/testdata/corpus/*.md")
	if len(files) == 0 {
		t.Fatal("corpus fixture missing")
	}
	work := func(md []byte) int {
		pc := parser.NewContext()
		mdDoc.Parser().Parse(text.NewReader(md), parser.WithContext(pc))
		n, _ := Work(pc)
		return n
	}
	for _, f := range files {
		md, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if n := work(md); n > maxWork/100 {
			t.Errorf("%s takes %d of %d", f, n, maxWork)
		}
	}
	paragraph := strings.Repeat("Some *text*, a [link](http://x) (`code`), snake_case and <b>html</b> [x]. ", 60)
	for name, md := range map[string]string{
		"long paragraphs": strings.Repeat(paragraph+"\n\n", 80),
		"a log":           strings.Repeat("2026-01-02T03:04:05Z [INFO] some_module: request <a@b.example> took *3* ms\n", 850),
		"a table":         "|a|b|c|\n|-|-|-|\n" + strings.Repeat("|a|`b`|[c](d)|\n", 20000),
	} {
		if n := work([]byte(md)); n > maxWork/2 {
			t.Errorf("%s: %d bytes take %d of %d", name, len(md), n, maxWork)
		}
	}
}

// TestLongCodeLanguage: a language no lexer can have is not looked up, and its
// code is shown uncoloured.
func TestLongCodeLanguage(t *testing.T) {
	src := []byte("```" + strings.Repeat("x", maxLanguage+1) + "\ncode\n```\n\n```go\nfunc\n```\n")
	var langs []string
	_ = gast.Walk(md.Parser().Parse(text.NewReader(src)), func(n gast.Node, entering bool) (gast.WalkStatus, error) {
		if cb, ok := n.(*gast.FencedCodeBlock); ok && entering {
			langs = append(langs, string(cb.Language(src)))
		}
		return gast.WalkContinue, nil
	})
	if got := strings.Join(langs, ","); got != ",go" {
		t.Errorf("languages %q, want none and go", got)
	}
	if html := string(Body(ProjectKeys{}, string(src))); !strings.Contains(html, "<pre><code>code\n</code></pre>") {
		t.Errorf("rendered %s", html)
	}
}

// TestLimitsKeepOptions: the wrapped parsers still get the parser's options.
func TestLimitsKeepOptions(t *testing.T) {
	p := goldmark.New(goldmark.WithExtensions(Limits), goldmark.WithParserOptions(parser.WithAttribute())).Parser()
	h := p.Parse(text.NewReader([]byte("# a {#sec-1}\n"))).FirstChild()
	if id, _ := h.AttributeString("id"); string(id.([]byte)) != "sec-1" {
		t.Errorf("id %v", id)
	}
}
