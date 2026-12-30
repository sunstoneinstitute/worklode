package mdblocks_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

func run(text string, styles ...string) model.InlineContent {
	r := model.InlineContent{Type: "text", Text: text}
	for _, s := range styles {
		if r.Styles == nil {
			r.Styles = map[string]bool{}
		}
		r.Styles[s] = true
	}
	return r
}

func linkTo(href string, content ...model.InlineContent) model.InlineContent {
	return model.InlineContent{Type: "link", Href: href, Content: content}
}

func block(typ, props string, content ...model.InlineContent) model.EditorBlock {
	b := model.EditorBlock{Type: typ, Content: content}
	if props != "" {
		b.Props = json.RawMessage(props)
	}
	return b
}

func under(b model.EditorBlock, children ...model.EditorBlock) model.EditorBlock {
	b.Children = children
	return b
}

// TestSaveSpelling: the Markdown a person's blocks are stored as.
func TestSaveSpelling(t *testing.T) {
	para := func(content ...model.InlineContent) []model.EditorBlock {
		return []model.EditorBlock{block("paragraph", "", content...)}
	}
	for _, tc := range []struct {
		name   string
		blocks []model.EditorBlock
		want   string
	}{
		// The rows of WL-1826.
		{"bold ends in a break", para(run("x\n", "bold"), run("b")), "**x**\\\nb\n"},
		{"code ends in a break", para(run("x\n", "code"), run("b")), "`x`\\\nb\n"},
		{"link ends in a break", para(linkTo("u", run("x\n")), run("b")), "[x](u)\\\nb\n"},
		{"bold ends in a space", para(run("b ", "bold"), run("s")), "**b** s\n"},
		{"bold ends in a bracket", para(run("(b)", "bold"), run("s")), "**(b)**&#0115;\n"},
		{"bold code by a letter", para(run("Task", "bold", "code"), run("s")), "**`Task`**&#0115;\n"},

		{"bold opens in a space", para(run("a"), run(" b", "bold")), "a **b**\n"},
		{"code across a break", para(run("a\nb", "code")), "`a`\\\n`b`\n"},
		{"spaces in code", para(run(" a ", "code")), "`  a  `\n"},
		{"adjacent links", para(linkTo("u", run("a")), linkTo("v", run("b"))), "[a](u)[b](v)\n"},
		{"callout's own line", []model.EditorBlock{under(block("callout", `{"kind":"tip"}`, run("a")), block("paragraph", "", run("b")))}, "::: {.callout-tip}\na\n\nb\n:::\n"},
		{"callout's empty own line", []model.EditorBlock{under(block("callout", `{"kind":"tip"}`), block("paragraph", "", run("b")))}, "::: {.callout-tip}\n\nb\n:::\n"},
		{"an item's empty own line", []model.EditorBlock{under(block("bulletListItem", ""), block("paragraph", "", run("b")))}, "-\n  b\n"},
		{"empty callout", []model.EditorBlock{block("callout", `{"kind":"tip"}`)}, "::: {.callout-tip}\n:::\n"},
		{"code ends in a blank line", []model.EditorBlock{block("codeBlock", `{"language":"go"}`, run("a\n"))}, "```go\na\n\n```\n"},
		{"empty code", []model.EditorBlock{block("codeBlock", `{"language":""}`)}, "```\n```\n"},
		{"empty paragraphs go", []model.EditorBlock{block("paragraph", ""), block("paragraph", "", run("a")), block("paragraph", "", run(" "))}, "a\n"},
		{"nothing", nil, ""},

		{"letters on both sides", para(run("un", "bold"), run("do", "italic")), "**un***do*\n"},
		{"styles that cross", para(run("a", "bold"), run("b", "bold", "strike"), run("c", "strike")), "**a~~b~~**~~c~~\n"},
		{"spaces between styles", para(run("a ", "bold"), run("b", "bold", "strike"), run(" c", "strike")), "**a** ~~**b** c~~\n"},
		{"a backslash and a space end bold", para(run(`a\ `, "bold"), run("b")), "**a\\\\** b\n"},
		{"a backslash before a break", para(run("a\\\nb")), "a&#092;\\\nb\n"},
		{"a tilde before strike", para(run("~"), run("a", "strike")), "&#0126;~~a~~\n"},
		{"a block's mark after a break in a link", para(linkTo("u", run("a\n- b"))), "[a\\\n\\- b](u)\n"},
		{"a colon after a break", para(run("a\n: b")), "a\\\n&#058; b\n"},
		{"a bracket in a link with no address", para(linkTo("", run("[a"))), "[\\[a]()\n"},

		// Readers of Markdown disagree on symbols beside a delimiter, on marks in
		// styled text and on where a URL ends.
		{"an emoji in bold between spaces", para(run("a "), run("🎉", "bold"), run(" b")), "a **🎉** b\n"},
		{"an emoji in bold by a letter", para(run("a"), run("🎉", "bold"), run(" b")), "&#097;**🎉** b\n"},
		{"bold by an emoji", para(run("🎉"), run("(b)", "bold"), run("🎉")), "&#0127881;**(b)**&#0127881;\n"},
		{"a symbol in bold inside a word", para(run("a"), run("⚠", "bold"), run("b")), "&#097;**⚠**&#098;\n"},
		{"italic after bold", para(run("un", "bold"), run("⚠", "italic")), "**u&#0110;***&#09888;*\n"},
		{"marks that could pair", para(run("a* b*c")), "a\\* b\\*c\n"},
		{"a mark in styled text", para(run("a_", "strike"), run(" b")), "~~a\\_~~ b\n"},
		{"a mark between spaces in styled text", para(run("2 * 3", "bold")), "**2 \\* 3**\n"},
		{"a URL before a style", para(run("http://a.co/b"), run("c", "bold")), "<http://a.co/b>**c**\n"},
		{"a shortcode in what is not a URL here", para(run("\\~http://a.co/:x:")), "\\\\\\~<http://a.co/:x>:\n"},
		{"a no-break space after a backslash", para(run("\\\u00a0")), "\\\\&#0160;\n"},
		{"no-break spaces at the ends", para(run("\u00a0a\u00a0")), "&#0160;a&#0160;\n"},

		// An item is numbered by the block right above it.
		{"numbered lists with an empty paragraph between", []model.EditorBlock{block("numberedListItem", "", run("a")), block("paragraph", ""), block("numberedListItem", "", run("b")), block("numberedListItem", "", run("c"))}, "1. a\n\n1) b\n2) c\n"},
		{"numbered lists that count on over an empty paragraph", []model.EditorBlock{block("numberedListItem", "", run("a")), block("paragraph", ""), block("numberedListItem", `{"start":2}`, run("b"))}, "1. a\n2. b\n"},
		{"three numbered lists", []model.EditorBlock{block("numberedListItem", "", run("a")), block("paragraph", ""), block("numberedListItem", `{"start":5}`, run("b")), block("paragraph", ""), block("numberedListItem", "", run("c"))}, "1. a\n\n5) b\n\n1. c\n"},
		{"a numbered list split by a paragraph", []model.EditorBlock{block("numberedListItem", "", run("a")), block("paragraph", "", run("p")), block("numberedListItem", "", run("b"))}, "1. a\n\np\n\n1. b\n"},

		{"a URL", para(run("see http://a.co/x_y_z, now")), "see <http://a.co/x_y_z>, now\n"},
		{"a URL in bold by a letter", para(run("a"), run("http://a.co", "bold")), "a[**http://a.co**](http://a.co)\n"},
		{"a URL and a link", para(run("http://a.co/"), linkTo("u", run("b"))), "<http://a.co/>[b](u)\n"},
		{"a URL with a shortcode in it", para(run("http://a.co/b:key:c :key:")), "<http://a.co/b:key:c> 🔑\n"},
		{"an address made with code", para(run("a"), run("@b.co", "code")), "&#097;`@b.co`\n"},
		{"an address made with two stretches of code", para(run("a", "bold"), run("1", "bold", "code"), run("@b.co", "code")), "**&#097;`1`**`@b.co`\n"},
		{"an entity after a backslash", para(run(`\&copy;`)), "\\&copy;\n"},
		{"a blank line in an item's code", []model.EditorBlock{under(block("bulletListItem", "", run("a")), block("codeBlock", `{"language":""}`, run("b\n  \nc")))}, "- a\n\n  ```\n  b\n    \n  c\n  ```\n"},
		{"an item with a wide space only", []model.EditorBlock{under(block("bulletListItem", "", run("a")), block("bulletListItem", "", run("\u3000")), block("paragraph", "", run("b")))}, "- a\n  - &#012288;\n\n  b\n"},
		{"text that opens with a box in an item", []model.EditorBlock{under(block("bulletListItem", "", run("a")), block("paragraph", "", run("[x] b")))}, "- a\n\n  \\[x\\] b\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := mdblocks.Save("task", tc.blocks)
			if err != nil || string(got) != tc.want {
				t.Fatalf("got %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}

// TestSaveRefusals: what Markdown cannot hold is refused by name and place.
func TestSaveRefusals(t *testing.T) {
	para := block("paragraph", "", run("some text"))
	table := func(headerRows, headerCols int, props string) model.EditorBlock {
		b := model.EditorBlock{Type: "table"}
		row := model.TableRow{Cells: []model.TableCell{{Type: "tableCell", Props: json.RawMessage(props), Content: []model.InlineContent{run("x")}}}}
		b.TableContent = &model.TableContent{Type: "tableContent", HeaderRows: &headerRows, HeaderCols: &headerCols, Rows: []model.TableRow{row, row}}
		return b
	}
	source := func(md string) model.EditorBlock {
		js, _ := json.Marshal(map[string]string{"markdown": md})
		return block("source", string(js))
	}
	deep := para
	for range model.MaxBlockNesting + 1 {
		deep = under(block("callout", ""), deep)
	}
	for _, tc := range []struct {
		name   string
		reason string
		path   []int
		blocks []model.EditorBlock
	}{
		{"Tab on a paragraph (WL-1835)", "nested", []int{0, 0}, []model.EditorBlock{under(para, para)}},
		{"under a heading", "nested", []int{1, 0}, []model.EditorBlock{para, under(block("heading", `{"level":2}`, run("h")), para)}},
		{"under a quote in an item", "nested", []int{0, 0, 0}, []model.EditorBlock{under(block("bulletListItem", "", run("i")), under(block("quote", "", run("q")), para))}},
		{"unknown type", "unknown_block", []int{0}, []model.EditorBlock{block("video", "")}},
		{"too deep", "too_deep", nil, []model.EditorBlock{deep}},
		{"underline", "style", []int{0}, []model.EditorBlock{block("paragraph", "", run("u", "underline"))}},
		{"colour of a block", "format", []int{0}, []model.EditorBlock{block("paragraph", `{"textColor":"red"}`, run("u"))}},
		{"alignment", "format", []int{0}, []model.EditorBlock{block("paragraph", `{"textAlignment":"center"}`, run("u"))}},
		{"merged cells", "table", []int{0}, []model.EditorBlock{table(1, 0, `{"colspan":2}`)}},
		{"two header rows", "table", []int{0}, []model.EditorBlock{table(2, 0, `{}`)}},
		{"header column", "table", []int{0}, []model.EditorBlock{table(1, 1, `{}`)}},
		{"break in a heading", "heading_break", []int{0}, []model.EditorBlock{block("heading", `{"level":1}`, run("a\nb"))}},
		{"anchor in a task", "anchor", []int{0}, []model.EditorBlock{block("heading", `{"level":1,"anchor":"x"}`, run("a"))}},
		{"language", "code_language", []int{0}, []model.EditorBlock{block("codeBlock", "{\"language\":\"a`b\"}", run("a"))}},
		{"NUL", "character", []int{0}, []model.EditorBlock{block("paragraph", "", run("a\x00b"))}},
		{"open fence in source", "source", []int{1}, []model.EditorBlock{para, source("```\nx"), para}},
		{"open comment in source", "source", []int{1}, []model.EditorBlock{para, source("<!-- x"), para}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			md, err := mdblocks.Save("task", tc.blocks)
			var refused *model.BlockRefusal
			if !errors.As(err, &refused) {
				t.Fatalf("got %q, %v, want a refusal", md, err)
			}
			if md != nil || refused.Reason != tc.reason || tc.path != nil && !slices.Equal(refused.Path, tc.path) || refused.Message == "" {
				t.Errorf("got %+v, %q", refused, md)
			}
			if !slices.Contains(model.RefusalReasons, refused.Reason) {
				t.Errorf("reason %q is not one of RefusalReasons", refused.Reason)
			}
			if len([]rune(refused.Excerpt)) > 41 {
				t.Errorf("long excerpt %q", refused.Excerpt)
			}
		})
	}
}

// TestSaveHeadings: an anchor stays one, and what is not one stays text.
func TestSaveHeadings(t *testing.T) {
	for _, tc := range []struct {
		anchor, text, want string
	}{
		{"a", "b", "## b {#a}\n"}, {"a", "b #", "## b \\# {#a}\n"}, {"a", "b{#c}", "## b{#c} {#a}\n"}, {"a", "b  ", "## b {#a}\n"}, {"a", "", "## {#a}\n"},
		{"", "b {#c}", "## b {#c}\n"}, {"", "b{#c}", "## b {#c}\n"}, {"", `b \{#c}`, "## b \\{#c}\n"}, {"", "b {c}", "## b {c}\n"}, {"a", "b * 🎉", "## b * 🎉 {#a}\n"}, {"", "b {c=d}", "## b &#0123;c=d}\n"},
	} {
		props, _ := json.Marshal(map[string]any{"level": 2, "anchor": tc.anchor})
		got, err := mdblocks.Save("doc", []model.EditorBlock{block("heading", string(props), run(tc.text))})
		if err != nil || string(got) != tc.want {
			t.Errorf("%q %q: got %q, %v, want %q", tc.anchor, tc.text, got, err, tc.want)
		}
	}
}

// TestSaveOneHeaderRow: the editor counts a header column in a table that is a
// header row alone.
func TestSaveOneHeaderRow(t *testing.T) {
	one := 1
	for cells, want := range map[int]string{1: "| |\n|---|\n", 2: "| | |\n|---|---|\n"} {
		table := model.EditorBlock{Type: "table", TableContent: &model.TableContent{Type: "tableContent", HeaderRows: &one, HeaderCols: &one,
			Rows: []model.TableRow{{Cells: make([]model.TableCell, cells)}}}}
		if got, err := mdblocks.Save("rule", []model.EditorBlock{table}); err != nil || string(got) != want {
			t.Errorf("%d cells: got %q, %v, want %q", cells, got, err, want)
		}
	}
}

// TestSaveTrimsLines: spaces and tabs at the ends of a line are not text, in
// any block and however many they are.
func TestSaveTrimsLines(t *testing.T) {
	for typ, want := range map[string]string{
		"paragraph": "x y\\\nz\n", "quote": "> x y\\\n> z\n", "callout": "::: {.callout-note}\nx y\\\nz\n:::\n",
		"bulletListItem": "- x y\\\n  z\n", "numberedListItem": "1. x y\\\n   z\n", "checkListItem": "- [ ] x y\\\n  z\n",
	} {
		for _, space := range []string{" ", "    ", "\t", " \t \t "} {
			got, err := mdblocks.Save("rule", []model.EditorBlock{block(typ, "", run(space), run(space+"x y"+space+"\n"+space+"z"+space))})
			if err != nil || string(got) != want {
				t.Errorf("%s, %q: got %q, %v, want %q", typ, space, got, err, want)
			}
		}
	}
	// Indented text, as pasted, after another block.
	pasted := []model.EditorBlock{block("paragraph", "", run("a")), block("paragraph", "", run("    if x {\n        y")), block("paragraph", "", run("    }"))}
	if got, err := mdblocks.Save("task", pasted); err != nil || string(got) != "a\n\nif x {\\\ny\n\n}\n" {
		t.Errorf("pasted: got %q, %v", got, err)
	}
	if got, err := mdblocks.Save("rule", []model.EditorBlock{block("heading", `{"level":2}`, run("\t    x  "))}); err != nil || string(got) != "## x\n" {
		t.Errorf("heading: got %q, %v", got, err)
	}
}

// TestSaveFootnote: a footnote's note makes source of the text with its mark,
// so neither reads the same without the other. That is no reason to refuse.
func TestSaveFootnote(t *testing.T) {
	const md = "A note.[^1]\n\nMore.\n\n[^1]: The note.\n"
	blocks, err := mdblocks.Parse([]byte(md), mdblocks.Subject("rule"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := mdblocks.Save("rule", blocks); err != nil || string(got) != md {
		t.Errorf("opened: got %q, %v", got, err)
	}
	blocks[1].Content = []model.InlineContent{run("Less.")}
	if got, err := mdblocks.Save("rule", blocks); err != nil || string(got) != strings.Replace(md, "More", "Less", 1) {
		t.Errorf("edited: got %q, %v", got, err)
	}
}

// TestSaveItemAfterSource: a numbered item kept as source keeps its place when an
// item above goes, and the items after it keep the numbers the editor shows.
func TestSaveItemAfterSource(t *testing.T) {
	blocks, err := mdblocks.Parse([]byte("1. a\n2. b\n3. x `c\n   d` f\n4. g\n5. h\n"), mdblocks.Subject("rule"))
	if err != nil || blocks[2].Type != "source" {
		t.Fatalf("%+v, %v", blocks, err)
	}
	const want = "1. b\n\n3. x `c\n   d` f\n\n4) g\n5) h\n"
	if got, err := mdblocks.Save("rule", blocks[1:]); err != nil || string(got) != want {
		t.Errorf("got %q, %v, want %q", got, err, want)
	}
}

// TestSaveUnderSourceItem: what stands under an item whose own line is source is
// kept with it as one source block, in a callout and in another item too.
func TestSaveUnderSourceItem(t *testing.T) {
	item := under(block("numberedListItem", ""), block("source", `{"markdown":"a <id> b"}`), block("bulletListItem", "", run(":::")))
	for _, b := range []model.EditorBlock{item, under(block("callout", `{"kind":"note"}`), item), under(block("bulletListItem", ""), item)} {
		// The empty paragraph makes the item after it start a list with ")".
		if _, err := mdblocks.Save("task", []model.EditorBlock{b, block("paragraph", ""), item}); err != nil {
			t.Error(err)
		}
	}
}

// TestSaveStoredBodies: a stored body that is opened and saved is stored as it
// was, and is never refused.
func TestSaveStoredBodies(t *testing.T) {
	t.Parallel()
	files, _ := filepath.Glob("testdata/corpus/*.md")
	for i, f := range files {
		if i%8 != 0 && os.Getenv("SAVEGEN_N") == "" {
			continue // all of them take long
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		stored := mdblocks.Normalize(src)
		blocks, err := mdblocks.Parse(stored, mdblocks.Subject("doc"))
		if err != nil {
			t.Fatal(err)
		}
		if got, err := mdblocks.Save("doc", blocks); err != nil || !bytes.Equal(got, stored) {
			t.Errorf("%s: %v", filepath.Base(f), err)
			var refused *model.BlockRefusal
			if errors.As(err, &refused) {
				t.Logf("%+v", refused)
			} else {
				t.Log(diffLine(string(got), string(stored)))
			}
		}
	}
}

func diffLine(a, b string) string {
	as, bs := strings.Split(a, "\n"), strings.Split(b, "\n")
	for i := range min(len(as), len(bs)) {
		if as[i] != bs[i] {
			return as[i] + "\n" + bs[i]
		}
	}
	return "one is longer"
}
