package mdrender_test

import (
	"encoding/json"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
	"github.com/sunstoneinstitute/worklode/internal/mdrender"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

var (
	refAnchor = regexp.MustCompile(`<a[^>]* href="([^"]*)"[^>]*>([^<]*)</a>`)
	keys      = mdrender.NewProjectKeys([]string{"WL", "COW"}).For("WL").InPage(map[string]string{"WL-REQ-7": "sec-2"})
)

// refLinks collects "text -> href" of every reference link in blocks.
func refLinks(blocks []model.EditorBlock) []string {
	var out []string
	runs := func(rs []model.InlineContent) {
		for _, r := range rs {
			if r.Type == "link" && len(r.Content) == 1 && !strings.HasPrefix(r.Href, "http") {
				out = append(out, r.Content[0].Text+" -> "+r.Href)
			}
		}
	}
	for _, b := range blocks {
		runs(b.Content)
		if b.TableContent != nil {
			for _, row := range b.TableContent.Rows {
				for _, c := range row.Cells {
					runs(c.Content)
				}
			}
		}
		out = append(out, refLinks(b.Children)...)
	}
	return out
}

// TestReadingBlocksLinkWhatHTMLLinks: a page over blocks links the same
// references as the same body's HTML.
func TestReadingBlocksLinkWhatHTMLLinks(t *testing.T) {
	for name, body := range map[string]string{
		"every spelling":     "See WL-SPEC-74#sec-3, WL-REQ-12, WL-RULE-3 and WL-MILE-2, then WL-129 and COW-7.\n",
		"keyword and number": "spec 042 §10, ADR 048 and 25 §3.1.\n",
		"not a project":      "UTF-8 and SHA-256 stay text.\n",
		"in the page":        "WL-REQ-7 is here and WL-REQ-8 is not.\n",
		"own heading":        "## WL-REQ-7 title {#sec-2}\n\nWL-REQ-7\n",
		"twice on a line":    "WL-1, WL-1.\nWL-2\n",
		"bold":               "**WL-1** and *WL-REQ-2*\n",
		"code and links":     "`WL-1` and [WL-2](/x) but WL-3\n",
		"code block":         "```\nWL-1\n```\n",
		"branch name":        "WL-129-fix-the-thing\n",
		"list and table":     "- WL-1\n  - WL-2\n\n| a | WL-3 |\n|---|---|\n| WL-REQ-4 | b |\n",
		"callout":            "::: {.callout-note}\nWL-1\n:::\n",
		"quote":              "> WL-1 says so\n",
		"unicode before":     "é WL-1 ü\n",
	} {
		blocks, err := mdblocks.Parse([]byte(body), mdblocks.Subject("doc"))
		if err != nil {
			t.Fatal(err)
		}
		var want []string
		for _, m := range refAnchor.FindAllStringSubmatch(string(mdrender.DocBody(keys, body)), -1) {
			want = append(want, m[2]+" -> "+m[1])
		}
		var c *mdrender.Cache
		if got := refLinks(c.ReadingBlocks(keys, body, blocks, true)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: blocks link %q, HTML links %q", name, got, want)
		}
	}
}

// TestReadingBlocksKeepText: linking keeps the text, each run's byte offset
// into the Markdown, and a term mark whole.
func TestReadingBlocksKeepText(t *testing.T) {
	body := "é [[Task|WL-1 tasks]] then WL-2 end\n"
	blocks, err := mdblocks.Parse([]byte(body), mdblocks.Subject("doc"))
	if err != nil {
		t.Fatal(err)
	}
	before, _ := json.Marshal(blocks)
	var c *mdrender.Cache
	got := c.ReadingBlocks(keys, body, blocks, true)
	if after, _ := json.Marshal(blocks); string(after) != string(before) {
		t.Errorf("the blocks passed in changed: %s", after)
	}
	runs := got[0].Content
	if len(runs) != 3 || runs[1].Type != "link" || runs[1].Href != "/tasks/WL-2" {
		t.Fatalf("runs = %+v, want text, a link to WL-2 and text", runs)
	}
	if runs[0].Text != "é [[Task|WL-1 tasks]] then " || runs[2].Text != " end" {
		t.Errorf("text around the link = %q and %q", runs[0].Text, runs[2].Text)
	}
	for _, r := range runs {
		text := r.Text
		if r.Type == "link" {
			text = r.Content[0].Text
		}
		if body[r.Offset:r.Offset+len(text)] != text {
			t.Errorf("offset %d of %q points at %q", r.Offset, text, body[r.Offset:])
		}
	}
}

// TestReadingBlocksRenderSource: a source block carries its Markdown and the
// sanitised HTML of it, an element spread over several blocks is one block,
// and one that shows nothing is left out.
func TestReadingBlocksRenderSource(t *testing.T) {
	for name, tc := range map[string]struct {
		body  string
		types []string
		html  []string // held by the first source block
	}{
		"one block": {"<details><summary>More</summary>WL-1<script>alert(1)</script></details>\n", []string{"source"}, []string{"<summary>More</summary>"}},
		"around paragraphs": {"before\n\n<details><summary>Why?</summary>\n\nSee **WL-1**.\n\n- a\n\n</details>\n\nafter\n",
			[]string{"paragraph", "source", "paragraph"}, []string{"<summary>Why?</summary>", `href="/tasks/WL-1"`, "<li>a</li>", "</details>"}},
		"nested":       {"<details>\n\n<div>\n\nx\n\n</div>\n\n</details>\n\nafter\n", []string{"source", "paragraph"}, []string{"<div>", "<p>x</p>"}},
		"never closed": {"<details>\n\nx\n", []string{"source", "paragraph"}, []string{"<details>"}},
		"a comment":    {"a\n\n<!-- note -->\n\nb\n", []string{"paragraph", "paragraph"}, nil},
	} {
		blocks, err := mdblocks.Parse([]byte(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		var c *mdrender.Cache
		var types []string
		var p struct{ Markdown, HTML string }
		for _, b := range c.ReadingBlocks(keys, tc.body, blocks, false) {
			types = append(types, b.Type)
			if b.Type == "source" && p.HTML == "" {
				if err := json.Unmarshal(b.Props, &p); err != nil {
					t.Fatal(err)
				}
			}
		}
		if !reflect.DeepEqual(types, tc.types) {
			t.Errorf("%s: blocks %q, want %q", name, types, tc.types)
		}
		if strings.Contains(p.HTML, "<script") || tc.html != nil && !strings.HasPrefix(p.Markdown, "<details>") {
			t.Errorf("%s: props = %+v", name, p)
		}
		for _, want := range tc.html {
			if !strings.Contains(p.HTML, want) {
				t.Errorf("%s: HTML %q lacks %q", name, p.HTML, want)
			}
		}
	}
}

// TestElementsNobodyCloses: a body that opens elements and closes none is read
// once, not once more for each of them.
func TestElementsNobodyCloses(t *testing.T) {
	body := strings.Repeat("<div>\n\n", 20000)
	blocks, err := mdblocks.Parse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	var c *mdrender.Cache
	done := make(chan []model.EditorBlock, 1)
	go func() { done <- c.ReadingBlocks(keys, body, blocks, false) }()
	select {
	case got := <-done:
		if len(got) != len(blocks) {
			t.Errorf("%d blocks, want the %d that nothing joins", len(got), len(blocks))
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("a body of %d bytes takes more than 20 seconds", len(body))
	}
}
