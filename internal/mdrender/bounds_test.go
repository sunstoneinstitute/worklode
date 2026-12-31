package mdrender_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
	"github.com/sunstoneinstitute/worklode/internal/mdrender"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// readLimit is far more than a body of hostileSize takes, about a second, and
// far less than one that is read again and again.
const (
	hostileSize = 400 << 10
	readLimit   = 30 * time.Second
)

// readBody is body as the blocks a page shows, or a failure past readLimit.
func readBody(t *testing.T, body string) []model.EditorBlock {
	t.Helper()
	type result struct {
		blocks []model.EditorBlock
		err    error
	}
	done := make(chan result, 1)
	go func() {
		blocks, err := mdblocks.Parse([]byte(body), mdblocks.Subject("task"))
		var c *mdrender.Cache
		done <- result{c.ReadingBlocks(keys, body, blocks, false), err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatal(r.err)
		}
		return r.blocks
	case <-time.After(readLimit):
		t.Fatalf("a body of %d bytes takes more than %v", len(body), readLimit)
	}
	return nil
}

// TestReadingAHostileBody: a body made to be read over and over, at some step
// from Markdown to the page, takes about as long as any other of its length.
func TestReadingAHostileBody(t *testing.T) {
	for name, part := range map[string]string{
		"elements nobody closes":       "<div>\n\n",
		"elements around text":         "<div>\n\nx\n\n",
		"links nobody closes":          "[x](",
		"addresses nobody closes":      "[x](<",
		"images nobody closes":         "![x](",
		"emphasis nobody closes":       "*a_ ",
		"code nobody closes":           "\\``",
		"comments nobody closes":       "a <!-- ",
		"marks in one word":            "_a",
		"quotes in quotes":             "> ",
		"callouts in callouts":         "::: {.callout-note}\n\n",
		"brackets":                     "[",
		"one paragraph of short lines": "a\n",
		"one line of emoji":            ":a",
		"one line of references":       "WL-1 WL-REQ-2 ",
		"one line of term marks":       "[[a|b]] WL-1 ",
		"link definitions":             "[a]: /b\n",
	} {
		t.Run(name, func(t *testing.T) { readBody(t, strings.Repeat(part, hostileSize/len(part))) })
	}
	t.Run("a wide table of empty rows", func(t *testing.T) {
		n := hostileSize / 8
		readBody(t, strings.Repeat("|a", n)+"\n"+strings.Repeat("|-", n)+"\n"+strings.Repeat("|\n", 2*n))
	})
	t.Run("many footnotes", func(t *testing.T) {
		var b strings.Builder
		for i := 0; b.Len() < hostileSize; i++ {
			fmt.Fprintf(&b, "[^%d]: a\n\n[^999999]\n\n", i)
		}
		readBody(t, b.String())
	})
}

// TestBoundsKeepTheText: what is too costly to read as Markdown is shown as it
// is written, and the blocks around it are read as ever.
func TestBoundsKeepTheText(t *testing.T) {
	row := strings.Repeat("|a", 20000) + "\n" + strings.Repeat("|-", 20000) + "\n" + strings.Repeat("|\n", 9999) + "|"
	for name, text := range map[string]string{
		"a paragraph": strings.Repeat("[x](", 8000),
		"a table":     row,
		"a heading":   "# " + strings.Repeat("*a_ ", 8000) + "b",
	} {
		blocks := readBody(t, "See **WL-1**.\n\n"+text+"\n\n- WL-2\n")
		if len(blocks) != 3 || blocks[0].Type != "paragraph" || blocks[1].Type != "source" || blocks[2].Type != "bulletListItem" {
			t.Errorf("%s: %d blocks, want a paragraph, a source block and an item", name, len(blocks))
			continue
		}
		var p struct{ Markdown, HTML string }
		if err := json.Unmarshal(blocks[1].Props, &p); err != nil {
			t.Fatal(err)
		}
		if p.Markdown != text || !strings.Contains(p.HTML, text[2:200]) {
			t.Errorf("%s: %.80q shown as %.80q", name, p.Markdown, p.HTML)
		}
		if got := refLinks(blocks); len(got) != 2 {
			t.Errorf("%s: links around it %q, want WL-1 and WL-2", name, got)
		}
	}
}

// TestBoundsLeaveLongTextAlone: text far longer than people write is still
// read as Markdown.
func TestBoundsLeaveLongTextAlone(t *testing.T) {
	sentence := "Some *words* with a [link](/x), `code_here`, **bold text** and a_long_name in them. "
	table := "| name | what | who |\n|---|---|---|\n" + strings.Repeat("| [a](/x) | `code` *b* | WL-1 |\n", 1500) + "| short |\n"
	for name, tc := range map[string]struct{ body, want string }{
		"a paragraph": {strings.Repeat(sentence, 400), "paragraph"},
		"a table":     {table, "table"},
		"a list":      {"- a\n" + strings.Repeat(" ", 2) + "- b\n", "bulletListItem"},
	} {
		blocks, err := mdblocks.Parse([]byte(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		if len(blocks) != 1 || blocks[0].Type != tc.want {
			t.Errorf("%s of %d bytes: %d blocks, the first a %s", name, len(tc.body), len(blocks), blocks[0].Type)
		}
	}
	var list strings.Builder
	for i := range 20 {
		list.WriteString(strings.Repeat("  ", i) + "- a\n")
	}
	if html := string(mdrender.Body(keys, list.String())); strings.Count(html, "<li>") != 20 {
		t.Errorf("a list 20 deep has %d items", strings.Count(html, "<li>"))
	}
}

// TestTableOfEmptyRowsIsCheap: a table's rows are filled up to its header's
// width, so few bytes can stand for more cells than fit in memory.
func TestTableOfEmptyRowsIsCheap(t *testing.T) {
	body := strings.Repeat("|a", 6000) + "\n" + strings.Repeat("|-", 6000) + "\n" + strings.Repeat("|\n", 12000)
	if html := mdrender.Body(keys, body); strings.Contains(string(html), "<td") {
		t.Errorf("a table of 6000 columns and 12000 rows came out as %d bytes", len(html))
	}
}
