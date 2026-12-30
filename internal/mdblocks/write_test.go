package mdblocks_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

func TestNormalize(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"paragraph joins lines", "Hello\nworld\n", "Hello world\n"},
		{"blocks", "# T\n\npara\n", "# T\n\npara\n"},
		{"list is tight", "* a\n\n* b\n\npara\n", "- a\n- b\n\npara\n"},
		{"numbered", "1. a\n1. b\n", "1. a\n2. b\n"},
		{"numbered start", "3. a\n4. b\n", "3. a\n4. b\n"},
		{"check", "- [ ] a\n- [x] b\n", "- [ ] a\n- [x] b\n"},
		{"nested", "- a\n    - b\n- c\n", "- a\n  - b\n- c\n"},
		{"nested under numbered", "1. a\n   - b\n", "1. a\n   - b\n"},
		{"item with code", "- a\n\n  ```\n  x\n\n  y\n  ```\n", "- a\n\n  ```\n  x\n\n  y\n  ```\n"},
		{"emphasis", "_i_ and __b__ and ~~s~~ and `c`\n", "*i* and **b** and ~~s~~ and `c`\n"},
		{"nested emphasis", "**bold _nested_ text** ***bi*** *a **b***\n", "**bold *nested* text** ***bi*** *a **b***\n"},
		{"needed escapes kept", "\\*a\\* b &amp; c\n", "\\*a\\* b &amp; c\n"},
		{"needless escape dropped", "a \\* b\n", "a * b\n"},
		{"code span with backtick", "`` a`b ``\n", "``a`b``\n"},
		{"link", "[a **b**](http://x) <http://y> http://z.io\n", "[a **b**](http://x) <http://y> <http://z.io>\n"},
		{"link with no text", "[](http://x)\n", "[](http://x)\n"},
		{"link of a hard break", "A [\\\n](y) b\n", "A [\\\n](y) b\n"},
		{"link of a break in a table", "| a |\n|---|\n| **[<br>](y)** |\n", "| a |\n|---|\n| **[<br>](y)** |\n"},
		{"code in styles and links", "**`a`** *`b`* ~~`c`~~ [`d`](u) **[*`e` f*](u)**\n", "**`a`** *`b`* ~~`c`~~ [`d`](u) [***`e` f***](u)\n"},
		{"emoji", "a :tada: b\n", "a 🎉 b\n"},
		{"fence", "~~~\na\n```\n~~~\n", "````\na\n```\n````\n"},
		{"mermaid", "```{mermaid}\ngraph TD\n```\n", "```{mermaid}\ngraph TD\n```\n"},
		{"quote", "> q\nr\n", "> q r\n"},
		{"image", "![A](u)\n", "![A](u)\n"},
		{"table", "|a|b|\n|-|-|\n|1|2|\n", "| a | b |\n|---|---|\n| 1 | 2 |\n"},
		{"callout", "::: {.callout-note}\nSee\n*this*.\n:::\n", "::: {.callout-note}\nSee *this*.\n:::\n"},
		{"term marks", "A [[Task]] and [[Edge Agent|agents]].\n", "A [[Task]] and [[Edge Agent|agents]].\n"},
		{"term marks beside an escape", "\\*a\\* [[done_state|states]] [x]\n", "\\*a\\* [[done_state|states]] \\[x\\]\n"},
		{"term mark in a table", "| a \\*b\\* |\n|---|\n| \\*c\\* [[Task\\|tasks]] |\n", "| a \\*b\\* |\n|---|\n| \\*c\\* [[Task\\|tasks]] |\n"},
		{"double brackets as link text", "\\[[a]](u)\n", "\\[[a]](u)\n"},
		{"source", "<div>\nhi\n</div>\n\nx\n", "<div>\nhi\n</div>\n\nx\n"},
		{"hard break, two spaces", "a  \nb\n", "a\\\nb\n"},
		{"hard break, backslash", "a\\\nb\n", "a\\\nb\n"},
		{"hard break in a list item", "- a  \n  *b*\n", "- a\\\n  *b*\n"},
		{"hard break in a quote", "> a\\\n> b\n", "> a\\\n> b\n"},
		{"empty", "", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := string(mdblocks.Normalize([]byte(c.in))); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestWriteAnchorAndErrors(t *testing.T) {
	blocks, _ := mdblocks.Parse([]byte("## Title {#purpose}\n"), mdblocks.Subject("doc"))
	got, err := mdblocks.Write(blocks)
	if err != nil || string(got) != "## Title {#purpose}\n" {
		t.Errorf("got %q, %v", got, err)
	}
	if _, err := mdblocks.Write([]model.EditorBlock{{Type: "video"}}); err == nil {
		t.Error("unknown block type: want an error")
	}
}

func corpus(t *testing.T) []string {
	files, _ := filepath.Glob("testdata/corpus/*.md")
	if len(files) == 0 {
		t.Fatal("corpus fixture missing")
	}
	return files
}

// TestCorpusRoundTrip is WL-REQ-1867's check: normalising a normalised body
// changes nothing.
func TestCorpusRoundTrip(t *testing.T) {
	t.Parallel()
	for _, f := range corpus(t) {
		src, _ := os.ReadFile(f)
		once := mdblocks.Normalize(src)
		twice := mdblocks.Normalize(once)
		if !bytes.Equal(once, twice) {
			t.Errorf("%s: second round trip differs:\n%s", f, lineDiff(string(once), string(twice)))
		}
	}
}

// TestCorpusSameBlocks checks normalising keeps a body's blocks. Ids, ranges
// and run offsets shift with the rewrite, so they are ignored. So are the
// run boundaries the writer removes: adjacent runs with the same styles are
// merged.
func TestCorpusSameBlocks(t *testing.T) {
	t.Parallel()
	sources := 0
	for _, f := range corpus(t) {
		src, _ := os.ReadFile(f)
		a, _ := mdblocks.Parse(src)
		b, _ := mdblocks.Parse(mdblocks.Normalize(src))
		ja, jb := comparable(a), comparable(b)
		if ja != jb {
			t.Errorf("%s: blocks differ:\n%s", f, lineDiff(ja, jb))
		}
		if hasSource(a) {
			sources++
		}
	}
	t.Logf("%d corpus bodies hold a source block", sources)
}

func hasSource(blocks []model.EditorBlock) bool {
	for _, b := range blocks {
		if b.Type == "source" || hasSource(b.Children) {
			return true
		}
	}
	return false
}

func comparable(blocks []model.EditorBlock) string {
	b, _ := json.MarshalIndent(strip(blocks), "", " ")
	return string(b)
}

func strip(blocks []model.EditorBlock) []model.EditorBlock {
	out := make([]model.EditorBlock, len(blocks))
	for i, b := range blocks {
		b.ID, b.Range = "", model.ByteRange{}
		if b.Type != "codeBlock" {
			b.Content = runs(b.Content)
		} else {
			b.Content = append([]model.InlineContent(nil), b.Content...)
			for j := range b.Content {
				b.Content[j].Offset = 0
			}
		}
		if b.TableContent != nil {
			tc := *b.TableContent
			tc.Rows = nil
			for _, r := range b.TableContent.Rows {
				var nr model.TableRow
				for _, c := range r.Cells {
					c.Content = runs(c.Content)
					nr.Cells = append(nr.Cells, c)
				}
				tc.Rows = append(tc.Rows, nr)
			}
			b.TableContent = &tc
		}
		b.Children = strip(b.Children)
		out[i] = b
	}
	return out
}

func runs(rs []model.InlineContent) []model.InlineContent {
	var out []model.InlineContent
	for _, r := range rs {
		r.Offset = 0
		r.Content = runs(r.Content)
		if l := len(out) - 1; l >= 0 && r.Type == "text" && out[l].Type == "text" && reflect.DeepEqual(out[l].Styles, r.Styles) {
			out[l].Text += r.Text
			continue
		}
		out = append(out, r)
	}
	return out
}

// lineDiff names the first line that differs.
func lineDiff(a, b string) string {
	la, lb := strings.Split(a, "\n"), strings.Split(b, "\n")
	for i := range max(len(la), len(lb)) {
		var x, y string
		if i < len(la) {
			x = la[i]
		}
		if i < len(lb) {
			y = lb[i]
		}
		if x != y {
			return "line " + itoa(i+1) + ":\n- " + x + "\n+ " + y
		}
	}
	return ""
}

func itoa(i int) string { b, _ := json.Marshal(i); return string(b) }

// TestTableCellBreaks checks a hard break in a table cell is written as <br>
// and read back as one (WL-REQ-1871): the cell's runs survive a round trip,
// a break next to emphasis too, and a break in a code span stays a space.
func TestTableCellBreaks(t *testing.T) {
	cases := []struct{ name, md, want string }{
		{"breaks", "| a |\n|---|\n| feature<br>bug<br>chore |\n", ""},
		{"self-closing forms", "| a |\n|---|\n| x<br/>y<br />z |\n", "| a |\n|---|\n| x<br>y<br>z |\n"},
		{"next to emphasis", "| a |\n|---|\n| **b**<br>*i* |\n", ""},
		{"in a code span", "| a |\n|---|\n| `x y` |\n", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.want == "" {
				c.want = c.md
			}
			blocks, err := mdblocks.Parse([]byte(c.md))
			if err != nil {
				t.Fatal(err)
			}
			if blocks[0].Type != "table" {
				t.Fatalf("block is %s, want table", blocks[0].Type)
			}
			if got, _ := mdblocks.Write(blocks); string(got) != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}

	blocks, _ := mdblocks.Parse([]byte("| a |\n|---|\n| feature<br>bug |\n"))
	cell := blocks[0].TableContent.Rows[1].Cells[0].Content
	// The break joins the run before it, as a paragraph's hard break does.
	if len(cell) != 2 || cell[0].Text != "feature\n" || cell[1].Text != "bug" {
		t.Fatalf("cell runs = %+v, want \"feature\\n\", bug", cell)
	}
	// The run after <br> starts at "bug".
	if want := len("| a |\n|---|\n| feature<br>"); cell[1].Offset != want {
		t.Errorf("offset after <br> = %d, want %d", cell[1].Offset, want)
	}

	// A break written by the editor, with code on the next line, stays a space in the code.
	out, _ := mdblocks.Write([]model.EditorBlock{{Type: "table", TableContent: &model.TableContent{Type: "tableContent", Rows: []model.TableRow{
		{Cells: []model.TableCell{{Content: []model.InlineContent{{Type: "text", Text: "h"}}}}},
		{Cells: []model.TableCell{{Content: []model.InlineContent{{Type: "text", Text: "a\nb"}, {Type: "text", Text: "c\nd", Styles: map[string]bool{"code": true}}}}}},
	}}}})
	if want := "| h |\n|---|\n| a<br>b`c d` |\n"; string(out) != want {
		t.Errorf("got %q, want %q", out, want)
	}
}

// TestTableCellOtherHTML keeps other raw HTML in a cell a source block.
func TestTableCellOtherHTML(t *testing.T) {
	for _, md := range []string{"| a |\n|---|\n| <b>x</b> |\n", "| a |\n|---|\n| x<br class=\"y\">z |\n", "a<br>b\n"} {
		blocks, _ := mdblocks.Parse([]byte(md))
		if blocks[0].Type != "source" {
			t.Errorf("%q: block is %s, want source", md, blocks[0].Type)
		}
	}
}

// TestTypedMarkdownStaysText: text that spells markup, as typed in the visual
// editor, is stored escaped and comes back as the same text, never as markup
// or a source block (WL-REQ-1871).
func TestTypedMarkdownStaysText(t *testing.T) {
	for typed, want := range map[string]string{
		`item's "<ref> <state> <title>":`: `item's "\<ref> \<state> \<title>":`,
		"<b>x</b> <br/>":                  `\<b>x\</b> \<br/>`,
		"<div>":                           `\<div>`,
		"<!-- c --> <?p?>":                `\<!-- c --> \<?p?>`,
		"a < b <3":                        "a < b <3",
		"run `lode` and `x`":              "run \\`lode\\` and \\`x\\`",
		"a *b* **c** ~~d~~":               `a \*b\* \*\*c\*\* \~\~d\~\~`,
		"_a_ snake_case_name":             `\_a\_ snake_case_name`,
		"5*3 = 15, 2 * 4, a_b, [x], `":    "5*3 = 15, 2 * 4, a_b, [x], `",
		"[a](http://b) ![c](d)":           `\[a\](http://b) !\[c\](d)`,
		`C:\*x`:                           `C:\\\*x`,
		`a\`:                              `a\`,
	} {
		run := []model.InlineContent{{Type: "text", Text: typed}}
		cell := model.TableCell{Content: run}
		for _, b := range []model.EditorBlock{
			{Type: "paragraph", Content: run},
			{Type: "heading", Props: []byte(`{"level":2}`), Content: run},
			{Type: "bulletListItem", Content: run},
			{Type: "quote", Content: run},
			{Type: "table", TableContent: &model.TableContent{Type: "tableContent", Rows: []model.TableRow{{Cells: []model.TableCell{cell}}}}},
		} {
			md, err := mdblocks.Write([]model.EditorBlock{b})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(md), want) {
				t.Errorf("%s %q stored as %q, want %q in it", b.Type, typed, md, want)
			}
			back, err := mdblocks.Parse(md)
			if err != nil {
				t.Fatal(err)
			}
			runs := back[0].Content
			if tc := back[0].TableContent; tc != nil {
				runs = tc.Rows[0].Cells[0].Content
			}
			got := ""
			for _, r := range runs {
				got += r.Text
			}
			if back[0].Type != b.Type || got != typed {
				t.Errorf("%q came back as %s %q", md, back[0].Type, got)
			}
			if again := mdblocks.Normalize(md); string(again) != string(md) {
				t.Errorf("%q normalises to %q", md, again)
			}
		}
	}
	code := []model.EditorBlock{{Type: "paragraph", Content: []model.InlineContent{{Type: "text", Text: "<b>", Styles: map[string]bool{"code": true}}}}}
	if md, _ := mdblocks.Write(code); string(md) != "`<b>`\n" {
		t.Errorf("code span stored as %q", md)
	}
}

// TestTypedBlockMarkersStayText: a paragraph whose text starts like another
// block stays a paragraph, after a hard line break too.
func TestTypedBlockMarkersStayText(t *testing.T) {
	for _, text := range []string{"# a", "- a", "+ a", "* a", "1. a", "12) a", "> a", "---", "***", "```", "~~~", "===", "[ ] a",
		"a\n- b", "a\n# b", "a\n1. b", "a\n---", "-5 degrees", "1.5 m", "#tag"} {
		for _, typ := range []string{"paragraph", "bulletListItem", "quote"} {
			md, err := mdblocks.Write([]model.EditorBlock{{Type: typ, Content: []model.InlineContent{{Type: "text", Text: text}}}})
			if err != nil {
				t.Fatal(err)
			}
			back, _ := mdblocks.Parse(md)
			got := ""
			for _, r := range back[0].Content {
				got += r.Text
			}
			if len(back) != 1 || back[0].Type != typ || len(back[0].Children) != 0 || got != text {
				t.Errorf("%s %q stored as %q, came back as %+v", typ, text, md, back)
			}
			if again := mdblocks.Normalize(md); string(again) != string(md) {
				t.Errorf("%q normalises to %q", md, again)
			}
		}
	}
}

// TestLiteralTextBesideMarkup: only text is escaped, not styles, code or links.
func TestLiteralTextBesideMarkup(t *testing.T) {
	md, err := mdblocks.Write([]model.EditorBlock{
		{Type: "paragraph", Content: []model.InlineContent{
			{Type: "text", Text: "*a* "},
			{Type: "text", Text: "b*", Styles: map[string]bool{"bold": true}},
			{Type: "text", Text: " "},
			{Type: "text", Text: "*c*", Styles: map[string]bool{"code": true}},
			{Type: "text", Text: " !"},
			{Type: "link", Href: "http://x", Content: []model.InlineContent{{Type: "text", Text: "d]"}}},
		}},
		{Type: "image", Props: []byte(`{"caption":"a]*b*","url":"/blob/x"}`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "\\*a\\* **b\\*** `*c*` \\![d\\]](http://x)\n\n![a\\]\\*b\\*](/blob/x)\n"
	if string(md) != want {
		t.Errorf("got  %q\nwant %q", md, want)
	}
	if again := mdblocks.Normalize(md); string(again) != want {
		t.Errorf("normalises to %q", again)
	}
}

// TestTableRowShapes checks a save keeps every table's structure and text: a
// row shorter than the header, an empty one, and one with text past the last
// column, which the table parser drops, so its table is a source block
// (WL-REQ-1867, WL-REQ-1871).
func TestTableRowShapes(t *testing.T) {
	const h = "| a | b |\n|---|---|\n"
	cases := []struct{ name, md, want, typ string }{
		{"short row", h + "| y |\n", h + "| y | |\n", "table"},
		{"short row, no final newline", h + "| y", h + "| y | |\n", "table"},
		{"empty row", h + "|\n| 1 | 2 |\n", h + "| | |\n| 1 | 2 |\n", "table"},
		{"empty cells past the header", h + "| 1 | 2 | |\n", h + "| 1 | 2 |\n", "table"},
		{"text past the header", h + "| 1 | 2 | 3 |\n", "", "source"},
		{"text past an empty cell", h + "| 1 | | 3\n", "", "source"},
		{"unescaped pipe in a code span", h + "| 1 | `x|y` |\n", "", "source"},
		{"paragraph above, short row", "t\n" + h + "| y |\n", "t\n\n" + h + "| y | |\n", "paragraph"},
		{"paragraph above, text past the header", "t\n" + h + "| 1 | 2 | 3 |\n", "t\n\n" + h + "| 1 | 2 | 3 |\n", "paragraph"},
		{"short row in a list", "- x\n\n  | a | b |\n  |---|---|\n  | y |\n- z\n", "- x\n\n  | a | b |\n  |---|---|\n  | y | |\n- z\n", "bulletListItem"},
		{"text past the header in a list", "- x\n\n  | a | b |\n  |---|---|\n  | 1 | 2 | 3 |\n- z\n", "", "bulletListItem"},
		{"list item opening with a table", "- x\n  - | a | b |\n    |---|---|\n    | y |\n", "- x\n  - | a | b |\n    |---|---|\n    | y | |\n", "bulletListItem"},
		{"nested items opening with a table", "- - | a | b |\n    |---|---|\n    | y |\n", "-\n  - | a | b |\n    |---|---|\n    | y | |\n", "bulletListItem"},
		{"list item opening with a thematic break", "-\n  ---\n", "", "bulletListItem"},
		{"list item opening with indented code", "-     code\n      more\n", "-\n      code\n      more\n", "bulletListItem"},
		{"indented code in a list item", "- x\n\n      code\n        more\n", "", "bulletListItem"},
		{"short row in a quote", "> | a | b |\n> |---|---|\n> | y |\n", "", "source"},
		{"text past the header in a quote", "> | a | b |\n> |---|---|\n> | 1 | 2 | 3 |\n", "", "source"},
		{"header only in a quote", "> | a | b |\n> |---|---|\n", "", "source"},
		{"header only, source", "| <b> |\n|---|\n", "", "source"},
		{"short row in a callout", "::: {.callout-note}\n" + h + "| y |\n:::\n", "::: {.callout-note}\n" + h + "| y | |\n:::\n", "callout"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.want == "" {
				c.want = c.md
			}
			blocks, err := mdblocks.Parse([]byte(c.md))
			if err != nil {
				t.Fatal(err)
			}
			if blocks[0].Type != c.typ {
				t.Errorf("block is %s, want %s", blocks[0].Type, c.typ)
			}
			saved := mdblocks.Normalize([]byte(c.md))
			if string(saved) != c.want {
				t.Errorf("saved %q, want %q", saved, c.want)
			}
			back, _ := mdblocks.Parse(saved)
			if a, b := comparable(blocks), comparable(back); a != b {
				t.Errorf("blocks differ after a save:\n%s", lineDiff(a, b))
			}
			if again := mdblocks.Normalize(saved); !bytes.Equal(again, saved) {
				t.Errorf("second save %q, want %q", again, saved)
			}
		})
	}
}

// TestListItemFirstBlock checks an item with no text keeps its first block, an
// image or a nested list, on a save from the editor and from Markdown
// (WL-REQ-1867).
func TestListItemFirstBlock(t *testing.T) {
	image := model.EditorBlock{Type: "image", Props: json.RawMessage(`{"caption":"cap","url":"u.png"}`)}
	for typ, want := range map[string]string{"bulletListItem": "- ![cap](u.png)\n", "numberedListItem": "1. ![cap](u.png)\n"} {
		md, err := mdblocks.Write([]model.EditorBlock{{Type: typ, Children: []model.EditorBlock{image}}})
		if err != nil || string(md) != want {
			t.Errorf("%s: wrote %q, %v, want %q", typ, md, err, want)
		}
	}
	for _, c := range []struct{ md, want string }{
		{"- ![cap](u.png)\n", ""},
		{"1. ![cap](u.png)\n2. b\n", ""},
		{"- ![cap](u.png)\n\n  text\n", ""},
		{"- x\n  - ![cap](u.png)\n", ""},
		{"1. - a\n", ""},
		{"- 1. - a\n", ""},
		{"- x\n  1. - a\n", ""},
		{"- x\n  1. ---\n", ""},
		{"- - a\n", "-\n  - a\n"},
	} {
		if c.want == "" {
			c.want = c.md
		}
		saved := mdblocks.Normalize([]byte(c.md))
		if string(saved) != c.want {
			t.Errorf("%q: saved %q, want %q", c.md, saved, c.want)
		}
		if again := mdblocks.Normalize(saved); !bytes.Equal(again, saved) {
			t.Errorf("%q: second save %q, want %q", c.md, again, saved)
		}
		a, _ := mdblocks.Parse([]byte(c.md))
		b, _ := mdblocks.Parse(saved)
		if ja, jb := comparable(a), comparable(b); ja != jb {
			t.Errorf("%q: blocks differ after a save:\n%s", c.md, lineDiff(ja, jb))
		}
	}
	item, _ := mdblocks.Parse([]byte("- ![cap](u.png)\n"))
	if k := item[0].Children; len(k) != 1 || k[0].Type != "image" || string(k[0].Props) != string(image.Props) {
		t.Errorf("item = %+v, want an image child", item[0])
	}
}
