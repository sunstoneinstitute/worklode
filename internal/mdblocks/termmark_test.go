package mdblocks_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// terms is the terms and shown texts md marks.
func terms(md string) []string {
	var out []string
	for _, m := range designdoc.TermMarks(md) {
		out = append(out, m.Term+"|"+m.Text)
	}
	return out
}

// TestTermMarksRoundTrip: a save leaves a term mark a mark and literal
// brackets literal (WL-REQ-1640), through the server's normalisation and
// through the body editor, which keeps neither run offsets nor the split of
// equally styled text.
func TestTermMarksRoundTrip(t *testing.T) {
	// Beside each case, text that makes the writer escape the whole block.
	for _, beside := range []string{"", ` \*x\*`} {
		for _, md := range []string{
			// Marks whose shown text or term is styled or escaped.
			"a [[Task|**tasks**]] b",
			"a [[Task|*open* tasks]] b",
			"a [[Task|open **bold *nested*** tasks]] b",
			"a [[Task|~~tasks~~]] b",
			"a [[**Task**]] b",
			"a **[[Task]]** b",
			"a **b [[Task**|tasks]] c",
			"a [[Task]]**(b)** c",
			`a [[Task|\*tasks\*]] b`,
			`a [[Task|\<tasks>]] b`,
			"a [[Task]] and [[Plan|*plans*]] b",
			"[the [[Task|**tasks**]] page](http://x)",
			// Literal brackets.
			`a \[\[x]] b`,
			`a \[[x]] b`,
			`a [\[x]] b`,
			`a [[x\]\] b`,
			`a [[x]\] b`,
			`a \[\[x\]\] b`,
			`a \[\[Task|tasks]] b`,
			`a \[\[Task|**tasks**]] b`,
			`a \[\[\*x\*]] b`,
			`a \[\[x]] and [[Task|*tasks*]] b`,
			`[the \[\[x\]\] page](http://x)`,
			"a `[[x]]` b",
			// Not a mark, so its brackets are ordinary text.
			"a [x] b",
		} {
			md += beside
			cell := strings.ReplaceAll(md, "|", `\|`)
			for _, body := range []string{md, "- " + md, "> " + md, "## " + md, "| " + cell + " |\n|---|\n| " + cell + " |"} {
				body += "\n"
				blocks, err := mdblocks.Parse([]byte(body))
				if err != nil {
					t.Fatal(err)
				}
				edited, err := mdblocks.Write(strip(blocks))
				if err != nil {
					t.Fatal(err)
				}
				normal := string(mdblocks.Normalize([]byte(body)))
				if string(edited) != normal {
					t.Errorf("%q: the editor saves %q, normalisation %q", body, edited, normal)
				}
				if got, want := terms(normal), terms(body); !slices.Equal(got, want) {
					t.Errorf("%q stored as %q: marks %q, want %q", body, normal, got, want)
				}
				if again := string(mdblocks.Normalize([]byte(normal))); again != normal {
					t.Errorf("%q normalises to %q", normal, again)
				}
			}
		}
	}
}

// TestTypedTermMark: brackets typed in the editor make a mark, and a
// backslash typed before them keeps them literal, as it reads there.
func TestTypedTermMark(t *testing.T) {
	for typed, want := range map[string]string{
		"[[Task|tasks]]":     "[[Task|tasks]]",
		"[[Task]] *x*":       `[[Task]] \*x\*`,
		`\[[Task]]`:          `\[[Task]]`,
		`\[\[Task]] *x*`:     `\[\[Task]] \*x\*`,
		`\\[[Task]] *x*`:     `\\\[[Task]] \*x\*`,
		`\[x\]`:              `\\\[x\\\]`,
		`\[[Task]](/x)`:      `\\\[\[Task\]\](/x)`,
		`[[a\b]] *x*`:        `\[\[a\b\]\] \*x\*`,
		`[[*Task*]]`:         `[[\*Task\*]]`,
		`\[\[*Task*\]\] *x*`: `\[\[\*Task\*\]\] \*x\*`,
	} {
		md, err := mdblocks.Write([]model.EditorBlock{{Type: "paragraph", Content: []model.InlineContent{{Type: "text", Text: typed}}}})
		if err != nil {
			t.Fatal(err)
		}
		if string(md) != want+"\n" {
			t.Errorf("%q stored as %q, want %q", typed, md, want)
		}
		back, _ := mdblocks.Parse(md)
		got := ""
		for _, r := range back[0].Content {
			got += r.Text
		}
		if got != typed {
			t.Errorf("%q came back as %q", md, got)
		}
	}
}
