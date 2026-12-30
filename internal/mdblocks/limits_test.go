package mdblocks_test

import (
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
	"github.com/sunstoneinstitute/worklode/internal/mdrender"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestOverLimitBody: a body past mdrender.Limits is one source block that a
// save keeps as written (WL-REQ-1867), and its parse stays cheap.
func TestOverLimitBody(t *testing.T) {
	images := strings.Repeat("![a](", 4000)
	for name, md := range map[string]string{
		"lists":                    strings.Repeat("- ", 1000) + "a\n",
		"numbered lists":           strings.Repeat("1. ", 1000) + "a\n",
		"lists by indentation":     nestedLists(200),
		"quotes":                   strings.Repeat("> ", 1000) + "a\n",
		"callouts":                 strings.Repeat("::: {.callout-note}\n", 200) + "a\n",
		"mixed containers":         strings.Repeat("> - 1. ::: {.callout-note}\n", 200),
		"after other blocks":       "# h\n\ntext\n\n" + strings.Repeat("- ", 1000) + "a\n\n* b\n",
		"images":                   images + "\n",
		"images in a quote":        "> " + images + "\n",
		"images in a list":         "* " + images + "\n",
		"images in a callout":      "::: {.callout-note}\n" + images + "\n:::\n",
		"images in a cell":         "|a|\n|-:|\n|" + images + "|\n",
		"images, brackets, tables": images + strings.Repeat("[", 4000) + "\n\n" + strings.Repeat("|a|\n|-:|\n\n", 100) + "b\n",
		"links and emphasis":       strings.Repeat("*a_ [b](", 4000) + "\n",
		"emphasis":                 strings.Repeat("*a ", 6000) + strings.Repeat("b_ ", 6000) + "\n",
		"comments":                 "a " + strings.Repeat("<!-- ", 4000) + "\n",
		"wide table":               strings.Repeat("|a", 2000) + "\n" + strings.Repeat("|-", 2000) + "\n" + strings.Repeat("b\n", 2000),
		"link definitions":         numbered(6000, "[r%d]: /u\n"),
	} {
		t.Run(name, func(t *testing.T) {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			blocks, err := mdblocks.Parse([]byte(md))
			saved := mdblocks.Normalize([]byte(md))
			runtime.ReadMemStats(&after)
			if err != nil || len(blocks) != 1 || blocks[0].Type != "source" {
				t.Fatalf("read as %d blocks, %v, want one source block", len(blocks), err)
			}
			var p struct{ Markdown string }
			if err := json.Unmarshal(blocks[0].Props, &p); err != nil || p.Markdown+"\n" != md {
				t.Errorf("the source block does not hold the body: %v", err)
			}
			if string(saved) != md {
				t.Error("a save changes the body")
			}
			if got := after.TotalAlloc - before.TotalAlloc; got > 64<<20 {
				t.Errorf("%d bytes allocated", got)
			}
		})
	}
}

// nestedLists is a list n deep, one item to a line.
func nestedLists(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "%s- a\n", strings.Repeat("  ", i))
	}
	return b.String()
}

// TestNestingUnderTheLimit: containers nested up to the limit stay blocks.
func TestNestingUnderTheLimit(t *testing.T) {
	md := nestedLists(model.MaxBlockNesting)
	blocks, err := mdblocks.Parse([]byte(md))
	if err != nil || len(blocks) != 1 || blocks[0].Type != "bulletListItem" {
		t.Fatalf("%+v, %v", blocks, err)
	}
	if err := blocks[0].Validate(); err != nil {
		t.Error(err)
	}
	if saved, err := mdblocks.Write(blocks); err != nil || string(saved) != md {
		t.Errorf("saved %q, %v", saved, err)
	}
	if html := string(mdrender.Body(mdrender.ProjectKeys{}, md)); strings.Count(html, "<li>") != model.MaxBlockNesting {
		t.Errorf("rendered %s", html)
	}
}
