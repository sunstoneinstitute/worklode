package mdblocks_test

import (
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
)

// TestSaveOfWhatAReaderSeesOtherwise: a page shows a code span over two lines, an
// entity, a link to a file and an item's number other than an editor does
// (Reading, mdrender.ReadingBlocks). A save keeps the bytes of each. It only
// writes its blank lines, a table's rule and the number after a source item, as
// it always did, and a second save changes nothing.
func TestSaveOfWhatAReaderSeesOtherwise(t *testing.T) {
	for body, want := range map[string]string{
		"Run `lode task\nclaim` now.\n":                                              "",
		"1. One.\n\n2. Two `a\n   b` c.\n\n3. Three.\n":                              "",
		"1. One.\n2. Two `a\n   b` c.\n3. Three.\n":                                  "1. One.\n\n2. Two `a\n   b` c.\n\n3. Three.\n",
		"1. One.\n   1. Two `a\n      b`.\n   2. Three.\n2. Four.\n":                 "1. One.\n\n   1. Two `a\n      b`.\n\n   2. Three.\n2. Four.\n",
		"7. Seven `a\n   b`.\n8. Eight.\n":                                           "7. Seven `a\n   b`.\n\n8. Eight.\n",
		"1. One.\n1. Two `a\n   b`.\n1. Three.\n":                                    "1. One.\n\n1. Two `a\n   b`.\n\n3. Three.\n",
		"- [ ] One `a\n  b`.\n- [x] Two.\n":                                          "- [ ] One `a\n  b`.\n\n- [x] Two.\n",
		"> One `a\n> b`.\n":                                                          "",
		"::: {.callout-note}\nOne `a\nb`.\n:::\n":                                    "",
		"Use &lt;ref&gt;, \\&lt;, `&lt;` and a&nbsp;&mdash;&#33; b &nosuch; c.\n":    "",
		"| a &amp; b |\n|---|\n| &lt;x&gt; |\n":                                      "",
		"See [a](../plans/a.md), [`b.md`](b.md#sec-1) and [c](/docs/c.md).\n":        "",
		"1. One.\n\n2. Two <kbd>x</kbd>.\n\n3. Three.\n\n- [x] Four <kbd>y</kbd>.\n": "",
	} {
		if want == "" {
			want = body
		}
		for _, subject := range []string{"doc", "rule", "task"} {
			saved := []byte(body)
			for save := 1; save <= 3; save++ {
				blocks, err := mdblocks.Parse(saved, mdblocks.Subject(subject))
				if err != nil {
					t.Fatal(err)
				}
				if saved, err = mdblocks.Write(blocks); err != nil || string(saved) != want {
					t.Errorf("%q in a %s: save %d gave %q, %v, want %q", body, subject, save, saved, err, want)
					break
				}
			}
		}
	}
}

// TestReadingCodeOverLines: a reader gets an item whose code span runs over two
// lines as an item like the others, each run at its bytes. An editor gets its
// source, since a save would move the span to one line.
func TestReadingCodeOverLines(t *testing.T) {
	body := "1. One.\n2. Two `a\n   b` c.\n"
	edit, err := mdblocks.Parse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if edit[1].Type != "source" {
		t.Errorf("to edit, the item is a %s block, want source", edit[1].Type)
	}
	read, err := mdblocks.Parse([]byte(body), mdblocks.Reading())
	if err != nil {
		t.Fatal(err)
	}
	if len(read) != 2 || read[1].Type != "numberedListItem" {
		t.Fatalf("to read, the blocks are %+v", read)
	}
	var text, code string
	for _, r := range read[1].Content {
		text += r.Text
		if r.Styles["code"] {
			code += r.Text
		}
		if got := body[r.Offset : r.Offset+len(r.Text)]; got != r.Text && got != "a\n" {
			t.Errorf("run %q is at %q", r.Text, got)
		}
	}
	if text != "Two a b c." || code != "a b" {
		t.Errorf("the item reads %q with %q as code", text, code)
	}
}
