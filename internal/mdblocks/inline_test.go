package mdblocks_test

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/renderer/html"

	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
	"github.com/sunstoneinstitute/worklode/internal/mdrender"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

func TestInlineOffsets(t *testing.T) {
	md := []byte("a **b** [c](u)\n")
	blocks, _ := mdblocks.Parse(md)
	runs := blocks[0].Content
	// "a " at 0, "b" at 4 (after "a **"), " " at 7, link text "c" at 9 (after "a **b** [")
	if len(runs) != 4 || runs[3].Type != "link" {
		t.Fatalf("runs = %+v, want text, text, text, link", runs)
	}
	for i, want := range []int{0, 4, 7, 9} {
		if runs[i].Offset != want {
			t.Errorf("run %d offset %d, want %d", i, runs[i].Offset, want)
		}
	}
	if runs[3].Content[0].Offset != 9 {
		t.Errorf("link text offset %d, want 9", runs[3].Content[0].Offset)
	}
}

// TestInlineRuns checks the runs each inline construct of WL-REQ-1871 becomes.
func TestInlineRuns(t *testing.T) {
	cases := []struct{ md, want string }{
		{"*i* _j_\n", `[{"type":"text","text":"i","styles":{"italic":true},"offset":1},{"type":"text","text":" ","offset":3},{"type":"text","text":"j","styles":{"italic":true},"offset":5}]`},
		{"**b**\n", `[{"type":"text","text":"b","styles":{"bold":true},"offset":2}]`},
		{"***bi***\n", `[{"type":"text","text":"bi","styles":{"bold":true,"italic":true},"offset":3}]`},
		{"~~s~~\n", `[{"type":"text","text":"s","styles":{"strike":true},"offset":2}]`},
		{"`c`\n", `[{"type":"text","text":"c","styles":{"code":true},"offset":1}]`},
		{"[**t**](http://x)\n", `[{"type":"link","href":"http://x","content":[{"type":"text","text":"t","styles":{"bold":true},"offset":3}],"offset":3}]`},
		{"<http://x>\n", `[{"type":"link","href":"http://x","content":[{"type":"text","text":"http://x","offset":1}],"offset":1}]`},
		{"see http://x.io now\n", `[{"type":"text","text":"see ","offset":0},{"type":"link","href":"http://x.io","content":[{"type":"text","text":"http://x.io","offset":4}],"offset":4},{"type":"text","text":" now","offset":15}]`},
		{"a :tada: b\n", `[{"type":"text","text":"a ","offset":0},{"type":"text","text":"🎉","offset":2},{"type":"text","text":" b","offset":8}]`},
		{"a\nb\n", `[{"type":"text","text":"a b","offset":0}]`},
		{"a  \nb\n", `[{"type":"text","text":"a","offset":0},{"type":"text","text":"\nb","offset":3}]`},
		{"a \\<b> c\n", `[{"type":"text","text":"a ","offset":0},{"type":"text","text":"\u003cb\u003e c","offset":3}]`},
		{"a\\\nb\n", `[{"type":"text","text":"a","offset":0},{"type":"text","text":"\nb","offset":2}]`},
	}
	for _, c := range cases {
		blocks, err := mdblocks.Parse([]byte(c.md))
		if err != nil {
			t.Fatal(err)
		}
		got, _ := json.Marshal(blocks[0].Content)
		if string(got) != c.want {
			t.Errorf("%q:\n got %s\nwant %s", c.md, got, c.want)
		}
	}
}

// TestInlineSourceMap maps every character of every run back to the source:
// offset + byte length of the run's preceding characters is the character's
// position. An emoji run's one character maps to the shortcode's colon, and
// a soft line break's space to the newline.
func TestInlineSourceMap(t *testing.T) {
	md := []byte("# A *b* `c`\n\n" +
		"Some **bold _nested_** and ~~gone~~ text with [a **link**](http://x) and :tada: end\n" +
		"second line `code` <http://y>  \nhard break\n\n" +
		"- item *one* :rocket:\n- [x] done :tada: **two**\n\n" +
		"> quoted [x](y) `z`\n\n" +
		"| h *1* | h2 |\n|---|---|\n| **c** | :tada:x |\n")
	blocks, err := mdblocks.Parse(md)
	if err != nil {
		t.Fatal(err)
	}
	var runs []model.InlineContent
	var collect func(rs []model.InlineContent)
	collect = func(rs []model.InlineContent) {
		for _, r := range rs {
			if r.Type == "link" {
				collect(r.Content)
				continue
			}
			runs = append(runs, r)
		}
	}
	for _, b := range blocks {
		if b.Type == "source" {
			t.Fatalf("unexpected source block %s", md[b.Range.Start:b.Range.End])
		}
		collect(b.Content)
		if b.TableContent != nil {
			for _, row := range b.TableContent.Rows {
				for _, c := range row.Cells {
					collect(c.Content)
				}
			}
		}
	}
	emoji, last := 0, 0
	for _, r := range runs {
		if r.Text == "🎉" || r.Text == "🚀" {
			emoji++
			if md[r.Offset] != ':' || r.Offset <= last {
				t.Errorf("emoji %q at %d, after %d: source %q", r.Text, r.Offset, last, md[r.Offset:])
			}
			last = r.Offset
			continue
		}
		for i := range len(r.Text) {
			if md[r.Offset+i] != r.Text[i] && (md[r.Offset+i] != '\n' || r.Text[i] != ' ') {
				t.Errorf("run %q at %d: byte %d is %q in source", r.Text, r.Offset, i, md[r.Offset+i])
				break
			}
		}
	}
	if emoji != 4 {
		t.Errorf("found %d emoji runs, want 4", emoji)
	}
	if !strings.Contains(string(md), "  \nhard") {
		t.Fatal("fixture lost its hard break")
	}
	hard := false
	for _, r := range runs {
		hard = hard || strings.HasPrefix(r.Text, "\nhard")
	}
	if !hard {
		t.Error("no run starts with the hard break")
	}
}

// TestSaveKeepsUnwritableInline: a block with inline content the editor has no
// run for is a source block, so a save returns it as it was (WL-REQ-1867).
func TestSaveKeepsUnwritableInline(t *testing.T) {
	for _, md := range []string{
		"see ![a](b) here\n",
		"- [ ] ![a](b)\n",
		"> ![a](b)\n",
		"# ![a](b)\n",
		"| h |\n|---|\n| ![a](b) |\n",
		"[![a](b)](c)\n",
		"![a](b \"title\")\n",
		"![a *i*](b)\n",
		"![a [x](y)](b)\n",
		"[a](b \"title\")\n",
		"[a](b>c)\n",
		"[*<http://b.co>*](c)\n",
	} {
		blocks, err := mdblocks.Parse([]byte(md))
		if err != nil {
			t.Fatal(err)
		}
		if len(blocks) != 1 || blocks[0].Type != "source" {
			t.Errorf("%q: blocks = %+v, want one source block", md, blocks)
		}
		if got := string(mdblocks.Normalize([]byte(md))); got != md {
			t.Errorf("%q: saved %q", md, got)
		}
	}
}

// TestLinkToItsOwnText: a link whose text is its target is an autolink only
// when the target is a URL or an address; `<a.md>` is not a link.
func TestLinkToItsOwnText(t *testing.T) {
	for md, want := range map[string]string{
		"[docs/a.md](docs/a.md)\n":       "[docs/a.md](docs/a.md)\n",
		"[b](b)\n":                       "[b](b)\n",
		"[x](mailto:x)\n":                "[x](mailto:x)\n",
		"[http://b.co](http://b.co)\n":   "<http://b.co>\n",
		"[a@b.co](mailto:a@b.co)\n":      "<a@b.co>\n",
		"| h |\n|---|\n| [a](x\\|y) |\n": "| h |\n|---|\n| [a](x\\|y) |\n",
	} {
		blocks, _ := mdblocks.Parse([]byte(md))
		if blocks[0].Type == "source" {
			t.Errorf("%q is a source block", md)
		}
		if got := string(mdblocks.Normalize([]byte(md))); got != want {
			t.Errorf("%q: saved %q, want %q", md, got, want)
		}
	}
}

// TestNumberAfterSourceItem: the item after a source item keeps its number.
func TestNumberAfterSourceItem(t *testing.T) {
	for md, want := range map[string]string{
		"1. a\n2. ![x](y) b\n3. c\n4. d\n": "1. a\n\n2. ![x](y) b\n\n3. c\n4. d\n",
		// The writer would make these two lists, or start at 1.
		"1) a\n2) ![x](y) b\n3) c\n4) d\n": "1) a\n2) ![x](y) b\n3) c\n4) d\n",
		"0. a\n1. <b>t</b>\n2. b\n":        "0. a\n\n1. <b>t</b>\n\n2. b\n",
	} {
		got := mdblocks.Normalize([]byte(md))
		if string(got) != want {
			t.Errorf("%q: saved %q, want %q", md, got, want)
		}
		if again := mdblocks.Normalize(got); !bytes.Equal(again, got) {
			t.Errorf("%q: second save %q, want %q", md, again, got)
		}
	}
}

// TestNestedSourceIndent: a source block in a list moves as a whole when a
// save changes the list's indentation, and a tab-indented list around one is
// a source block itself.
func TestNestedSourceIndent(t *testing.T) {
	for _, c := range []struct{ md, want, typ, child string }{
		{"- a\n    - see ![x](y)\n        - child\n", "- a\n\n  - see ![x](y)\n      - child\n", "bulletListItem", "source"},
		{"- a\n\n    see ![x](y)\n    ![z](w)\n", "- a\n\n  see ![x](y)\n  ![z](w)\n", "bulletListItem", "source"},
		{"- a\n    - see <b>k</b>\n\n        ```\n        x\n          y\n        ```\n", "- a\n\n  - see <b>k</b>\n\n      ```\n      x\n        y\n      ```\n", "bulletListItem", "source"},
		{"   - see ![x](y)\n       - child\n", "- see ![x](y)\n    - child\n", "source", ""},
		{"- a\n\t- see ![x](y)\n", "- a\n\t- see ![x](y)\n", "source", ""},
		{"   - a\n   - b\n\t- see ![x](y)\n\t\t- c\n", "   - a\n   - b\n\t- see ![x](y)\n\t\t- c\n", "source", ""},
		{" -\tsee <b>x</b>\n\n    para\n", "", "source", ""},
		{" -\tsee ![x](y)\n    - c\n", "", "source", ""},
		{"- a\n\n\t| h |\n\t|---|\n\t| <b>x</b> |\n", "", "source", ""},
		{"- a\n\n  [^1]: n\n      more\n\nx[^1]\n", "", "bulletListItem", "source"},
		// The range of a tab-indented heading or fence ends on its own last line.
		{"- see ![x](y)\n\n\t# h\n- b\n", "- see ![x](y)\n\n\t# h\n\n- b\n", "source", ""},
		{"- see ![x](y)\n\n\t```\n\tx\n\t```\n- b\n", "- see ![x](y)\n\n\t```\n\tx\n\t```\n\n- b\n", "source", ""},
		{"1. step\n\n   ![shot](s.png)\n2. step\n", "1. step\n\n   ![shot](s.png)\n2. step\n", "numberedListItem", "image"},
	} {
		blocks, err := mdblocks.Parse([]byte(c.md))
		if err != nil {
			t.Fatal(err)
		}
		child := ""
		if k := blocks[0].Children; len(k) > 0 {
			child = k[0].Type
		}
		if blocks[0].Type != c.typ || child != c.child {
			t.Errorf("%q: block %s with child %q, want %s with %q", c.md, blocks[0].Type, child, c.typ, c.child)
		}
		got := mdblocks.Normalize([]byte(c.md))
		if c.want == "" {
			c.want = c.md
		}
		if string(got) != c.want {
			t.Errorf("%q: saved %q, want %q", c.md, got, c.want)
		}
		if again := mdblocks.Normalize(got); !bytes.Equal(again, got) {
			t.Errorf("%q: second save %q, want %q", c.md, again, got)
		}
	}
}

// TestCalloutFenceAfterIndent: a callout whose last line is indented still
// ends at its fence, and one in a list item does not end the one around it.
func TestCalloutFenceAfterIndent(t *testing.T) {
	for _, md := range []string{
		"::: {.callout-tip}\n- c\n    d ![x](y)\n\n- a\n:::\n",
		"::: {.callout-tip}\n- see ![x](y)\n\n   z\n:::\n\nafter\n",
		"::: {.callout-tip}\n- a\n\n  ::: {.callout-note}\n  b\n  :::\n:::\n\nafter\n",
	} {
		if got := string(mdblocks.Normalize([]byte(md))); got != md {
			t.Errorf("%q: saved %q", md, got)
		}
	}
}

// TestCalloutFenceInCode: a `:::` line in a code block or <pre> is that block's
// text, on a second save too.
func TestCalloutFenceInCode(t *testing.T) {
	const open, end = "::: {.callout-note}\n", ":::\n\nafter\n"
	for body, want := range map[string]string{
		"```\n:::\n```\n":                                "",
		"```go\na\n:::\n\n::::\nb\n```\n":                "",
		"````\n:::\n```\n````\n":                         "",
		"~~~\n:::\n~~~\n":                                "```\n:::\n```\n",
		"```\n  :::\n```\n":                              "",
		"- a\n\n  ```\n  :::\n  ```\n- b\n":              "",
		"- a\n\n  ~~~\n  :::\n  ~~~\n- b\n":              "- a\n\n  ```\n  :::\n  ```\n- b\n",
		"1. a\n\n   ```\n   :::\n   ```\n2. b\n":         "",
		"- a\n\n  <pre>\n  :::\n  </pre>\n- b\n":         "",
		"- <b>x</b>\n\n  ```\n  :::\n  ```\n":            "",
		"-   a\n\n    ```\n    :::\n    ```\n":           "- a\n\n  ```\n  :::\n  ```\n",
		"<!--\n  :::\n-->\n":                             "",
		"  ```\n  x\n  :::\n\n    y\n  ```\n\n![a](b)\n": "```\nx\n:::\n\n  y\n```\n\n![a](b)\n",
	} {
		if want == "" {
			want = body
		}
		got := mdblocks.Normalize([]byte(open + body + end))
		if string(got) != open+want+end {
			t.Errorf("%q: saved %q", body, got)
		}
		if again := mdblocks.Normalize(got); !bytes.Equal(again, got) {
			t.Errorf("%q: second save %q", body, again)
		}
	}

	// A code block typed in the editor.
	code := model.EditorBlock{Type: "codeBlock", Content: []model.InlineContent{{Type: "text", Text: ":::\nx"}}}
	md, err := mdblocks.Write([]model.EditorBlock{{Type: "callout", Props: json.RawMessage(`{"kind":"note"}`), Children: []model.EditorBlock{code}}})
	if err != nil {
		t.Fatal(err)
	}
	back, _ := mdblocks.Parse(md)
	if len(back) != 1 || len(back[0].Children) != 1 || back[0].Children[0].Type != "codeBlock" || len(back[0].Children[0].Content) != 2 {
		t.Errorf("code block stored as %q, came back as %+v", md, back)
	}
}

// layout is what a save may change in the rendered HTML: whitespace, and the
// <p> tags that tell a loose list from a tight one.
var layout = regexp.MustCompile(`\s+|</?p>`)

// TestSaveKeepsRendering puts each inline shape in each block and compares the
// rendered HTML before and after a save (WL-REQ-1867). A callout fence renders as text.
func TestSaveKeepsRendering(t *testing.T) {
	md2html := goldmark.New(
		goldmark.WithExtensions(extension.GFM, extension.Footnote, extension.DefinitionList, mdrender.Emoji),
		goldmark.WithRendererOptions(html.WithUnsafe()))
	render := func(md []byte) string {
		var b bytes.Buffer
		if err := md2html.Convert(md, &b); err != nil {
			t.Fatal(err)
		}
		return layout.ReplaceAllString(b.String(), "")
	}
	shapes := []string{
		"![a](b)", `![a](b "t")`, "![](b)", "![a\\]b](c)", "![a *i* `c`](b)", "![a [x](y)](b)", "![a ![x](y)](b)", "![a <http://x>](b)",
		"[![a](b)](c)", "[x ![a](b) y](c)", "**![a](b)**",
		"[a](b)", `[a](b "t")`, "[a](<b c>)", "[a](<b\\>c>)", "[a](b>c)", "[a](b\\)c)", "[a](b(c)d)", "[a](b\\|c)", "[a](b&amp;c)", "[a](<b\tc>)", "[a]()", "[](b)",
		"[b](b)", "[docs/b.md](docs/b.md)", "[x](mailto:x)", "[a@b.co](mailto:a@b.co)", "[http://b.co](http://b.co)", "[`x`](b)",
		"<http://b.co>", "http://b.co/x", "www.b.co", "a@b.co", "<a@b.co>", "[<http://b.co>](c)", "[*<http://b.co>*](c)",
		"[a][r]", "[a][t]", "[r]", "[p][]", "![a][r]", "![a][t]", "![r]", "<b>x</b> [a][t]",
		"x[^1] ![a](b)", "<b>x</b> [a](b)", "x <!-- c --> [a](b)", "&copy; :tada: `x` [a](b)",
	}
	ten := strings.Repeat("1. x\n", 9) // the next item's marker is saved as "10. "
	containers := []string{
		"%s", "see %s here", "# %s", "# see %s here", "- %s", "- see %s here\n  - %s", "1. x\n2. see %s\n3. y",
		"- [ ] %s", "- [x] see %s", "- x\n\n  see %s\n- y", "> %s", "> see %s here", "T\n: %s", "%s\n===",
		"| a | b |\n|---|---|\n| %s | see %s here |", "| %s | b |\n|---|---|\n| c | d |", "- x\n\n  | a |\n  |---|\n  | %s |",
		"::: {.callout-note}\n%s\n:::", "::: {.callout-note}\n- see %s\n:::",
		"- x\n    - see %s\n        - y\n- z", "- x\n    - y\n\n        see %s\n        %s\n\n        - z",
		"- x\n\n    | a |\n    |---|\n    | %s |", "- x\n\n    see %s\n    y",
		"- x\n\t- see %s\n\t\t- y\n- z", "1. x\n\n\tsee %s\n\t%s",
		ten + "1. see %s\n   - y", ten + "1. y\n\n   see %s\n   %s", ten + "1. y\n   - see %s\n     - z",
	}
	const refs = "\n\n[r]: http://r\n[p]: http://p|q\n[t]: http://t \"tt\"\n\n[^1]: n\n"
	for _, shape := range shapes {
		for _, container := range containers {
			md := []byte(strings.ReplaceAll(container, "%s", shape) + refs)
			saved := mdblocks.Normalize(md)
			if was, is := render(md), render(saved); was != is {
				t.Errorf("%q: saved %q\n was %q\n  is %q", md, saved, was, is)
			}
			if again := mdblocks.Normalize(saved); !bytes.Equal(again, saved) {
				t.Errorf("%q: second save %q, want %q", md, again, saved)
			}
		}
	}
}
