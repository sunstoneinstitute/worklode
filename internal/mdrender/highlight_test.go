package mdrender_test

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/sunstoneinstitute/worklode/internal/mdrender"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// render is a task body rendered through the full pipeline, sanitiser included.
func render(t *testing.T, body string) string {
	t.Helper()
	return string(mdrender.Body(mdrender.NewProjectKeys(nil), body))
}

// TestHighlightsEveryRequiredLanguage pins the language list the cockpit
// promises. A fence in any of these must come out coloured: at least one
// Chroma token class, surviving the sanitiser. Losing a lexer to a Chroma
// upgrade is otherwise silent — the block still renders, just grey.
func TestHighlightsEveryRequiredLanguage(t *testing.T) {
	for _, tc := range []struct{ lang, src string }{
		{"sql", "SELECT id FROM task WHERE state = 'ready';"},
		{"turtle", "@prefix wl: <https://example/> .\nwl:a wl:b \"c\" ."},
		{"python", "def f(x: int) -> str:\n    return f\"{x}\"  # note"},
		{"go", "func f() string { return \"x\" } // note"},
		{"rust", "fn f() -> String { String::from(\"x\") } // note"},
		{"terraform", "resource \"aws_s3_bucket\" \"b\" {\n  bucket = \"x\"\n}"},
		{"swift", "func f() -> String { return \"x\" } // note"},
		{"json", "{\"a\": 1, \"b\": [true, null]}"},
		{"yaml", "a: 1\nb:\n  - c  # note"},
		{"toml", "[table]\na = 1 # note"},
		{"tex", "\\section{Title} % note"},
		{"bibtex", "@article{k, title = {T}, year = 2026}"},
		{"xml", "<root a=\"1\"><child/></root>"},
		{"hujson", "{\n  // line\n  /* block */\n  \"a\": 1,\n}"},
	} {
		t.Run(tc.lang, func(t *testing.T) {
			out := render(t, "```"+tc.lang+"\n"+tc.src+"\n```")
			if !strings.Contains(out, `<pre class="hl-chroma">`) {
				t.Fatalf("%s: not highlighted, got %s", tc.lang, out)
			}
			if !strings.Contains(out, `<span class="hl-`) {
				t.Fatalf("%s: no token classes survived the sanitiser, got %s", tc.lang, out)
			}
		})
	}
}

// TestHujsonLexesBothCommentForms is why hujson is aliased to JavaScript and
// not to Chroma's JSON lexer: that one has no block-comment rule and takes
// "/* x */" apart into one error token per character.
func TestHujsonLexesBothCommentForms(t *testing.T) {
	out := render(t, "```hujson\n{\n  // line\n  /* block */\n  \"a\": 1,\n}\n```")
	if strings.Contains(out, `class="hl-err"`) {
		t.Errorf("hujson produced error tokens, so the alias is not lexing it:\n%s", out)
	}
	if n := strings.Count(out, `class="hl-c`); n < 2 {
		t.Errorf("want both comment forms tokenised as comments, got %d comment tokens:\n%s", n, out)
	}
}

// TestMermaidFenceIsNotHighlighted guards the one fence the highlighter must
// keep its hands off: mermaid.js finds its diagrams by pre.mermaid, and a
// highlighted block would be pre.hl-chroma full of spans instead.
func TestMermaidFenceIsNotHighlighted(t *testing.T) {
	out := render(t, "```mermaid\ngraph TD;\nA-->B;\n```")
	if !strings.Contains(out, `<pre class="mermaid">`) {
		t.Fatalf("mermaid fence no longer renders as pre.mermaid: %s", out)
	}
}

// TestUnknownLanguageFallsBackToPlain: a fence naming a language Chroma has no
// lexer for, or naming none at all, must render as an ordinary code block
// rather than being guessed at.
func TestUnknownLanguageFallsBackToPlain(t *testing.T) {
	for _, body := range []string{
		"```zzznotalanguage\nplain text\n```",
		"```\nplain text\n```",
	} {
		out := render(t, body)
		if strings.Contains(out, "hl-") {
			t.Errorf("%q was highlighted anyway: %s", body, out)
		}
	}
}

// TestSanitiserKeepsOnlyHighlightClasses: the class attribute stays closed to
// everything the highlighter does not emit. A body that writes its own class
// must still lose it, or the reopening in buildPolicy has become a general
// styling hook.
func TestSanitiserKeepsOnlyHighlightClasses(t *testing.T) {
	out := render(t, `<span class="evil">x</span> <span class="hl-notatoken">y</span> <p class="hl-k">z</p>`)
	for _, unwanted := range []string{"evil", "hl-notatoken"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("sanitiser kept class %q: %s", unwanted, out)
		}
	}
	// p is not one of the three elements the highlight rule names.
	if strings.Contains(out, `<p class="hl-k">`) {
		t.Errorf("sanitiser kept a highlight class on p: %s", out)
	}
}

// coloured is code with each token that has a colour as class<text>.
func coloured(t *testing.T, c *mdrender.Cache, language, code string) string {
	t.Helper()
	props, err := json.Marshal(map[string]string{"language": language})
	if err != nil {
		t.Fatal(err)
	}
	blocks := []model.EditorBlock{{Type: "quote", Children: []model.EditorBlock{{Type: "codeBlock", Props: props, Content: []model.InlineContent{{Type: "text", Text: code}}}}}}
	got := c.Coloured(blocks)
	if blocks[0].Children[0].Colours != nil {
		t.Error("the blocks given are changed")
	}
	units := utf16.Encode([]rune(code))
	var b strings.Builder
	at := 0
	for _, token := range got[0].Children[0].Colours {
		b.WriteString(string(utf16.Decode(units[at:token.Start])))
		b.WriteString(token.Class + "<" + string(utf16.Decode(units[token.Start:token.End])) + ">")
		at = token.End
	}
	b.WriteString(string(utf16.Decode(units[at:])))
	return b.String()
}

// TestColouredBlocks: a code block gets a colour for each token by its
// language, placed as the editor counts text, and none when the language is
// missing or unknown: never a guess.
func TestColouredBlocks(t *testing.T) {
	c := mdrender.NewCache(prometheus.NewRegistry())
	for _, tc := range []struct{ language, code, want string }{
		{"go", "return \"𝄞ø\", 12 // 𝄞 note\n", "k<return> s<\"𝄞ø\">, mi<12> c1<// 𝄞 note>\n"},
		{"diff", "-a\n+b\n c\n", "gd<-a\n>gi<+b\n> c\n"},
		{"sql", "SELECT 1\r\nFROM t", "k<SELECT> mi<1>\r\nk<FROM> t"},
		{"", "return 12", "return 12"},
		{"text", "return 12", "return 12"},
		{"klingon", "return 12", "return 12"},
		{"mermaid", "flowchart LR", "flowchart LR"},
		{"go", "", ""},
		// A very long block costs the page too much: it stays plain
		{"go", strings.Repeat("return 12\n", 5000), strings.Repeat("return 12\n", 5000)},
	} {
		for range 2 { // the second one is from the cache
			if got := coloured(t, c, tc.language, tc.code); got != tc.want {
				t.Errorf("%s: %.200q, want %.200q", tc.language, got, tc.want)
			}
		}
	}
	var none *mdrender.Cache
	if got := coloured(t, none, "go", "return"); got != "k<return>" {
		t.Errorf("without a cache: %q", got)
	}
}
