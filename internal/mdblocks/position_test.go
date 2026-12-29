package mdblocks_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/util"

	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
	"github.com/sunstoneinstitute/worklode/internal/mdrender"
)

// TestSaveListAndCallout: each body parses, and is saved once in a form a
// second save keeps.
func TestSaveListAndCallout(t *testing.T) {
	for md, want := range map[string]string{
		"-\n\t#":                      "- #\n",
		"-\n\t#\n- b\n":               "- #\n- b\n",
		"-\t  |":                      "-\t  |\n",
		"-\n\t\t|\nx\n":               "-\n\t\t|\n\nx\n",
		":::{.callout-note}\n  \n\n":  "::: {.callout-note}\n:::\n",
		":::{.callout-note}\n-\n\t#":  "::: {.callout-note}\n- #\n:::\n",
		"-\n\t::: {.callout-note}\n#": "- ::: {.callout-note}\n  :::\n\n#\n",
		"-\n\t::: {.callout-note}\n\tx\n\t:::\nz\n":    "- ::: {.callout-note}\n  x\n  :::\n\nz\n",
		"::: {.callout-note}\n    code\n:::\n":         "",
		"::: {.callout-note}\n    code\n:::\n:::\n":    "::: {.callout-note}\n    code\n:::\n\n:::\n",
		"::: {.callout-note}\n::: {.callout-tip}\nx\n": "::: {.callout-note}\n::: {.callout-tip}\nx\n:::\n:::\n",
		// A bare "-" under text would underline it.
		"- a\n\n  -\n": "",
		// Only a filled item numbered 1, or a bullet, may follow text directly.
		"- m\n\n  2. b\n":  "",
		"- m\n\n  1.\n":    "",
		"- m\n\n  10. b\n": "",
		"- m\n  1. b\n":    "",
		// An item that holds only a link, code or a check box is not empty.
		"- see:\n  - [a](x.md)\n  - [b](y.md)\n\n  Then do this.\n- next\n": "",
		"- see:\n  - `a`\n\n  x\n":                          "",
		"- see:\n  - [ ]\n\n  x\n":                          "",
		"- a\n\n  ::: {.callout-note}\n  -\n  :::\n\n  x\n": "",
		// A blank line after the empty item would end the outer list.
		"-\n  -\n  x\n":            "",
		"-\n  -\n\n      x\n":      "",
		"1. -\n   # h\n2. b\n":     "",
		"- ![a](b) c\n  <pre>\n\n": "- ![a](b) c\n  <pre>\n",
		"- <pre>\n\n\nx\n":         "- <pre>\n\nx\n",
		// The second fence is not in the quote or the item.
		">   ```\n```\n":             ">   ```\n\n```\n```\n",
		"- <b>x</b>\n\n  ```\n```\n": "- <b>x</b>\n\n  ```\n\n```\n```\n",
		"#\r0\n0\n":                  "# 0\n\n0\n",
	} {
		if want == "" {
			want = md
		}
		got := mdblocks.Normalize([]byte(md))
		if string(got) != want {
			t.Errorf("%q: saved %q, want %q", md, got, want)
		}
		if again := mdblocks.Normalize(got); !bytes.Equal(again, got) {
			t.Errorf("%q: second save %q, want %q", md, again, got)
		}
	}
}

// calloutHTML renders a callout as a bare <aside>.
type calloutHTML struct{}

func (calloutHTML) RegisterFuncs(r renderer.NodeRendererFuncRegisterer) {
	r.Register((&mdrender.CalloutNode{}).Kind(), func(w util.BufWriter, _ []byte, _ ast.Node, entering bool) (ast.WalkStatus, error) {
		tag := "</aside>"
		if entering {
			tag = "<aside>"
		}
		_, _ = w.WriteString(tag)
		return ast.WalkContinue, nil
	})
}

// TestListAndCalloutCombinations puts every pair of lines under each opening
// line. No body may panic, and a save is stable and renders the same.
func TestListAndCalloutCombinations(t *testing.T) {
	md2html := goldmark.New(
		goldmark.WithExtensions(extension.GFM, mdrender.Emoji, mdrender.CalloutFence),
		goldmark.WithRendererOptions(html.WithUnsafe(), renderer.WithNodeRenderers(util.Prioritized(calloutHTML{}, 1))))
	render := func(md []byte) string {
		var b bytes.Buffer
		if err := md2html.Convert(md, &b); err != nil {
			t.Fatal(err)
		}
		// Two lists with nothing between them are saved as one.
		return strings.ReplaceAll(layout.ReplaceAllString(b.String(), ""), "</ul><ul>", "")
	}
	openers := []string{"-", "-\t", "- a", "- - ", "1.", "> -", "::: {.callout-note}", "x"}
	lines := []string{"", "  "}
	for _, indent := range []string{"", "  ", "\t"} {
		for _, s := range []string{"#", "# h", "|", "- y", "-", "- [l](u)", "2. z", "```", ":::", "::: {.callout-note}", "> q", "![a](b) c"} {
			lines = append(lines, indent+s)
		}
	}
	// Saved in a form that renders otherwise, so these are only parsed.
	parseOnly := []string{"<pre>", "\t<pre>", "|---|", "\t|---|", "===", "\t==="}

	check := func(md string, compare bool) {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("%q: %v", md, r)
			}
		}()
		saved := mdblocks.Normalize([]byte(md))
		again := mdblocks.Normalize(saved)
		if !compare {
			return
		}
		if !bytes.Equal(again, saved) {
			t.Errorf("%q: second save %q, want %q", md, again, saved)
		}
		if was, is := render([]byte(md)), render(saved); was != is {
			t.Errorf("%q: saved %q\n was %q\n  is %q", md, saved, was, is)
		}
	}
	for _, o := range openers {
		for _, a := range lines {
			for _, b := range lines {
				check(o+"\n"+a+"\n"+b, true)
			}
			for _, b := range parseOnly {
				check(o+"\n"+a+"\n"+b, false)
				check(o+"\n"+b+"\n"+a, false)
			}
		}
	}
}
