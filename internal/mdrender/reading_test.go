package mdrender_test

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
	"github.com/sunstoneinstitute/worklode/internal/mdrender"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// toRead is body as a page gets it.
func toRead(t *testing.T, keys mdrender.ProjectKeys, body string) []model.EditorBlock {
	t.Helper()
	blocks, err := mdblocks.Parse([]byte(body), mdblocks.Subject("doc"), mdblocks.Reading())
	if err != nil {
		t.Fatal(err)
	}
	var c *mdrender.Cache
	return c.ReadingBlocks(keys, body, blocks, true)
}

// shownNumbers is the number each item of blocks' numbered lists shows, as the
// app counts: a block goes on from the item above it, or starts at its `start`.
// Nested lists are in parentheses.
func shownNumbers(t *testing.T, blocks []model.EditorBlock) string {
	t.Helper()
	var out []string
	number := 0
	for _, b := range blocks {
		var p struct {
			Start int    `json:"start"`
			HTML  string `json:"html"`
		}
		if b.Props != nil {
			if err := json.Unmarshal(b.Props, &p); err != nil {
				t.Fatal(err)
			}
		}
		switch b.Type {
		case "numberedListItem":
			if number++; number == 1 && p.Start != 0 {
				number = p.Start
			}
			out = append(out, string(rune('0'+number)))
		case "source":
			number = 0
			for _, m := range regexp.MustCompile(`<ol(?: start="(\d+)")?>`).FindAllStringSubmatch(p.HTML, -1) {
				if m[1] == "" {
					m[1] = "1"
				}
				out = append(out, "<"+m[1]+">")
			}
		default:
			number = 0
		}
		if nested := shownNumbers(t, b.Children); nested != "" {
			out = append(out, "("+nested+")")
		}
	}
	return strings.Join(out, " ")
}

// TestReadingNumbers: each item of a numbered list shows its own number, also
// one that is drawn as HTML because of what it holds (<n> here).
func TestReadingNumbers(t *testing.T) {
	for body, want := range map[string]string{
		"1. a\n2. b `c\n   d`\n3. e\n":                         "1 2 3",
		"1. a\n2. <kbd>b</kbd>\n3. c\n":                        "1 <2> 3",
		"1. a\n1. <kbd>b</kbd>\n1. <kbd>c</kbd>\n1. d\n":       "1 <2> <3> 4",
		"7. <kbd>a</kbd>\n8. <kbd>b</kbd>\n9. c\n":             "<7> <8> 9",
		"7. a\n8. <kbd>b</kbd>\n":                              "7 <8>",
		"1. a\n\n   4. b\n   5. <kbd>c</kbd>\n   6. d\n2. e\n": "1 (4 <5> 6) 2",
		"1. <kbd>a</kbd>\n\n   3. b\n   4. c\n2. d\n":          "<1> <3> 2",
		"1. <kbd>a</kbd>\n\ntext\n\n1. <kbd>b</kbd>\n2. c\n":   "<1> <1> 2",
		"- x\n  1. a\n  2. <kbd>b</kbd>\n  3. c\n":             "(1 <2> 3)",
	} {
		if got := shownNumbers(t, toRead(t, keys, body)); got != want {
			t.Errorf("%q shows the numbers %s, want %s", body, got, want)
		}
	}
}

// textOf is the text of blocks' runs. Each run but the characters in resolved
// has to be at its own bytes.
func textOf(t *testing.T, body, resolved string, blocks []model.EditorBlock) string {
	t.Helper()
	var out strings.Builder
	var runs func([]model.InlineContent)
	runs = func(rs []model.InlineContent) {
		for _, r := range rs {
			if r.Text != "" && !strings.HasPrefix(body[r.Offset:], r.Text) && !strings.Contains(resolved, r.Text) {
				t.Errorf("%q: run %q is at %q", body, r.Text, body[r.Offset:])
			}
			out.WriteString(r.Text)
			runs(r.Content)
		}
	}
	for _, b := range blocks {
		runs(b.Content)
		if b.TableContent != nil {
			for _, row := range b.TableContent.Rows {
				for _, cell := range row.Cells {
					runs(cell.Content)
				}
			}
		}
		out.WriteString(textOf(t, body, resolved, b.Children))
	}
	return out.String()
}

// TestReadingEntities: an entity reads as its character, and what only looks
// like one stays.
func TestReadingEntities(t *testing.T) {
	for body, want := range map[string]string{
		"Use &lt;ref&gt; &amp; more\n":        "Use <ref> & more",
		"&lt;ref&gt;\n":                       "<ref>",
		"a&nbsp;&mdash; b &#33;&#x21;\n":      "a\u00a0— b !!",
		"**&lt;b&gt;** [&lt;c&gt;](/x)\n":     "<b> <c>",
		"`&lt;` stays\n":                      "&lt; stays",
		"\\&lt; stays\n":                      "&lt; stays",
		"&nosuch; AT&T; a & b;\n":             "&nosuch; AT&T; a & b;",
		"## On &lt;ref&gt; {#sec-1}\n":        "On <ref>",
		"| a |\n|---|\n| &lt;x&gt; |\n":       "a<x>",
		"[[A &amp; B]] and WL-1 &amp; WL-2\n": "[[A &amp; B]] and WL-1 & WL-2",
	} {
		if got := textOf(t, body, "<>&—!\u00a0", toRead(t, keys, body)); got != want {
			t.Errorf("%q reads %q, want %q", body, got, want)
		}
	}
	if got := toRead(t, keys, "![a &amp; b](/blob/x)\n"); !strings.Contains(string(got[0].Props), `"a \u0026 b"`) {
		t.Errorf("the caption is %s", got[0].Props)
	}
}

// TestReadingFileLinks: a link to a Markdown file goes to the document it
// names, or is text that names the file. Blocks and HTML agree.
func TestReadingFileLinks(t *testing.T) {
	known := keys.Files(map[string]string{"a-plan": "/projects/p/plan/3"})
	for link, want := range map[string]string{
		"[the plan](../plans/a-plan.md)":       `<a href="/projects/p/plan/3">the plan</a>`,
		"[the plan](a-plan.md#sec-2)":          `<a href="/projects/p/plan/3#sec-2">the plan</a>`,
		"[the plan](/docs/plans/a-plan.md)":    `<a href="/projects/p/plan/3">the plan</a>`,
		"[the notes](notes.md)":                `the notes (notes.md)`,
		"[the notes](/docs/notes.md#part)":     `the notes (/docs/notes.md#part)`,
		"[`docs/notes.md`](../docs/notes.md)":  `docs/notes.md`,
		"[the code](internal/a.go)":            `the code (internal/a.go)`,
		"[a page](/docs)":                      `<a href="/docs">a page</a>`,
		"[part](#sec-1)":                       `<a href="#sec-1">part</a>`,
		"[web](https://example.org/a-plan.md)": `<a href="https://example.org/a-plan.md">web</a>`,
		"[bad](javascript:x)":                  `bad`,
	} {
		body := "See " + link + " now.\n"
		want = "See " + want + " now."

		html := string(mdrender.DocBody(known, body))
		html = regexp.MustCompile(` rel="[^"]*"|</?(?:p|code)>`).ReplaceAllString(html, "")
		if got := strings.TrimSpace(html); got != want {
			t.Errorf("%s: the HTML is %s, want %s", link, got, want)
		}
		var b strings.Builder
		blocks := toRead(t, known, body)
		for _, r := range blocks[0].Content {
			if r.Type == "link" {
				b.WriteString(`<a href="` + r.Href + `">` + r.Content[0].Text + `</a>`)
			} else {
				b.WriteString(r.Text)
			}
		}
		if b.String() != want {
			t.Errorf("%s: the blocks are %s, want %s", link, b.String(), want)
		}
		// The note stands at the bytes that name the file, one later for its bracket
		for _, r := range blocks[0].Content {
			if strings.HasPrefix(r.Text, " (") && body[r.Offset+2:r.Offset+len(r.Text)] != r.Text[2:] {
				t.Errorf("%s: %q is at %q", link, r.Text, body[r.Offset:])
			}
		}
	}
}

func TestFileNames(t *testing.T) {
	got := strings.Join(mdrender.FileNames("See [b](../x/b.md#sec-1), `c.md`, [b](b.md), a.mdx and [d](/d-1.md).\n"), " ")
	if got != "b c d-1" {
		t.Errorf("names = %q", got)
	}
}
