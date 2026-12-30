package mdblocks_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
	"github.com/sunstoneinstitute/worklode/internal/mdrender"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// terms is the terms and shown texts md marks.
func terms(md string) []string {
	var out []string
	for _, m := range mdrender.TermMarks(md) {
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
			// Marks whose term holds a character that can be markup.
			"a [[*b]] b",
			"a [[b*|*x*]] b",
			"a [[a`b]] b",
			`a [[done\_state]] b`,
			`a [[\*b\*|x]] b`,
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
			// The same in link text and an image caption, where they must balance.
			`[the \[[Task\]]](http://z)`,
			`[the \[[Task]](http://z)`,
			`[the \[[Task]]](http://z)`,
			`[\\[[Task]](http://z)`,
			`[\\[[Task]]](http://z)`,
			// No shown text, so no mark.
			"a [[Task|]] b",
			`a [[Task|x\]] b`,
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
		`\[[Task]](/x)`:      `\[[Task]](/x)`,
		`[[Task]](/x)`:       `[[Task]]\(/x)`,
		`[[Task]](x`:         `[[Task]](x`,
		`[[\*b]] *x*`:        `\[\[\\\*b\]\] \*x\*`,
		`[[a\b]] *x*`:        `\[\[a\b\]\] \*x\*`,
		`[[Task|]] *x*`:      `\[\[Task|\]\] \*x\*`,
		`[[Task|x\]] *x*`:    `[[Task|x\]] \*x\*`,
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

// TestLiteralMarkInLinkText: a literal mark in link text or an image caption
// is written with its bare brackets as entities, since an unbalanced one ends
// the link and the editor shows the backslash of an escaped one. A real mark
// there stays a mark.
func TestLiteralMarkInLinkText(t *testing.T) {
	for text, want := range map[string]string{
		`the \[[Task]]`:            `the \[&#091;Task&#093;&#093;`,
		`\[[Task]]`:                `\[&#091;Task&#093;&#093;`,
		`[[Task]\]`:                `&#091;&#091;Task&#093;\]`,
		`\[[Task|a]] [[Task]] *x*`: `\[&#091;Task|a&#093;&#093; [[Task]] \*x\*`,
	} {
		for _, b := range []model.EditorBlock{
			{Type: "paragraph", Content: []model.InlineContent{{Type: "link", Href: "http://z", Content: []model.InlineContent{{Type: "text", Text: text}}}}},
			{Type: "image", Props: mustJSON(t, map[string]string{"caption": text, "url": "http://z"})},
		} {
			md, err := mdblocks.Write([]model.EditorBlock{b})
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.TrimPrefix(string(md), "!"); got != "["+want+"](http://z)\n" {
				t.Errorf("%s %q stored as %q, want %q in it", b.Type, text, md, want)
			}
			back, _ := mdblocks.Parse(md)
			if back[0].Type != b.Type || b.Type == "paragraph" && (len(back[0].Content) != 1 || back[0].Content[0].Type != "link") {
				t.Errorf("%q came back as %+v", md, back)
			}
			if again := string(mdblocks.Normalize(md)); again != string(md) {
				t.Errorf("%q normalises to %q", md, again)
			}
		}
	}
	// From Markdown: a body that parses as a link keeps it.
	for md, want := range map[string]string{
		`[\\[[Task]]](http://z)`:     `[\\[[Task]]](http://z)`,
		`[the \[[Task\]]](http://z)`: `[the \[[Task\]]](http://z)`,
	} {
		if got := string(mdblocks.Normalize([]byte(md + "\n"))); got != want+"\n" {
			t.Errorf("%q stored as %q, want %q", md, got, want)
		}
	}
	for _, md := range []string{`[the \[[Task]](http://z)`, `[\\[[Task]](http://z)`} {
		if got := string(mdblocks.Normalize([]byte(md + "\n"))); links(t, got) != 1 || links(t, md) != 1 {
			t.Errorf("%q stored as %q, want one link in both", md, got)
		}
	}
}

// TestTermMarkSurvivesSave: these bodies hold one mark, before a save and
// after it (WL-1790).
func TestTermMarkSurvivesSave(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{`a [[Task]]\(x b`, "Task|Task"},
		{`a [[Task]]\(x) b`, "Task|Task"},
		{`a [[Task|tasks]]\(x) \*b\*`, "Task|tasks"},
		{"a \\`[[Task]]\\` b", "Task|Task"},
		{"a [[a\\`b\\`c]] b", "a`b`c|a`b`c"},
		{"a [[a``b`c]] \\*b\\*", "a``b`c|a``b`c"},
	} {
		if got := terms(tc.body); !slices.Equal(got, []string{tc.want}) {
			t.Errorf("%q marks %q, want %q", tc.body, got, tc.want)
		}
		saved := string(mdblocks.Normalize([]byte(tc.body + "\n")))
		if got := terms(saved); !slices.Equal(got, []string{tc.want}) {
			t.Errorf("%q stored as %q, which marks %q, want %q", tc.body, saved, got, tc.want)
		}
	}
}

// TestTermMarkCombinations: two saves keep every term and mark no new one,
// for every three pieces of markup in each kind of block. Not covered:
// `_`, a line break or an emoji shortcode inside a mark, which a save respells.
func TestTermMarkCombinations(t *testing.T) {
	t.Parallel()
	pieces := []string{"[[T]]", "[[T|x]]", "[[a``b`c]]", "[[", "]]", "]", `\`, "`", "(", "(x)", "**", "|", " ", "x"}
	marked := func(md string) []string {
		var out []string
		for _, m := range mdrender.TermMarks(md) {
			out = append(out, m.Term)
		}
		return out
	}
	for _, a := range pieces {
		for _, b := range pieces {
			for _, c := range pieces {
				s := "a " + a + b + c
				for _, body := range []string{
					s + "\n",
					s + " \\*x\\*\n", // makes the writer escape the block
					"- " + s + "\n- ` " + s + "\n",
					"| " + s + " | ` |\n|---|---|\n| " + s + " | ` |\n",
					"[" + s + "](http://z)\n",
				} {
					saved := string(mdblocks.Normalize([]byte(body)))
					again := string(mdblocks.Normalize([]byte(saved)))
					want := marked(body)
					if !slices.Equal(marked(saved), want) || !slices.Equal(marked(again), want) {
						t.Errorf("%q stored as %q, then %q: marks %q and %q, want %q", body, saved, again, marked(saved), marked(again), want)
					}
				}
			}
		}
	}
}

func links(t *testing.T, md string) int {
	blocks, err := mdblocks.Parse([]byte(md))
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, r := range blocks[0].Content {
		if r.Type == "link" {
			n++
		}
	}
	return n
}

func mustJSON(t *testing.T, v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
