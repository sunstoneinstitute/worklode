package mdblocks_test

import (
	"bytes"
	"math/rand"
	"regexp"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
	"github.com/sunstoneinstitute/worklode/internal/mdrender"
)

// sameLayout is what a save may change in the cockpit's HTML: whitespace,
// loose lists, how styles nest and the break between two bullet lists.
var sameLayout = regexp.MustCompile(`\s+|</?(?:p|em|strong|del)>`)

func cockpit(md []byte) string {
	h := sameLayout.ReplaceAllString(string(mdrender.Body(mdrender.ProjectKeys{}, string(md))), "")
	return strings.ReplaceAll(h, "</ul><ul>", "")
}

// TestSaveKeepsMeaning: each body is saved in a form that means the same and
// that a second save keeps (WL-REQ-1867). types are its top-level blocks.
func TestSaveKeepsMeaning(t *testing.T) {
	for _, c := range []struct{ name, md, want, types string }{
		{"nested item under text", "- x\n  - - a\n", "- x\n\n  -\n    - a\n", "bulletListItem"},
		{"code item under text", "- x\n  -     code\n", "- x\n\n  -\n        code\n", "bulletListItem"},
		{"code after a wide marker", "*   x\n\n        code\n          more\n", "- x\n\n      code\n        more\n", "bulletListItem"},
		{"code after a wide number", "1.  x\n\n        code\n        more\n", "1. x\n\n       code\n       more\n", "numberedListItem"},
		{"code in the tenth item", strings.Repeat("1. a\n", 9) + "1. x\n\n       code\n         more\n",
			"1. a\n2. a\n3. a\n4. a\n5. a\n6. a\n7. a\n8. a\n9. a\n10. x\n\n        code\n          more\n", strings.Repeat("numberedListItem ", 10)},
		{"code indented with tabs", "- x\n\n\t\tcode\n\t\t\tmore\n", "", "source"},
		{"code indented with a tab and spaces", "1. x\n\n\t   code\n\t     more\n", "", "source"},
		{"indented closing fence", "::: {.callout-note}\nx\n  :::\ny\n", "::: {.callout-note}\nx\n:::\n\ny\n", "callout paragraph"},
		{"indented last line", "::: {.callout-note}\n- x\n  y\n:::\nz\n", "::: {.callout-note}\n- x y\n:::\n\nz\n", "callout paragraph"},
		{"aligned table", "|a|b|\n|:--|--:|\n|1|2|\n", "", "source"},
		{"aligned table beside others", "# h\n\n|a|\n|:-:|\n\n* x\n", "# h\n\n|a|\n|:-:|\n\n- x\n", "heading source bulletListItem"},
		{"aligned table in a list", "* x\n\n  |a|\n  |:-:|\n* y\n\nz\n", "* x\n\n  |a|\n  |:-:|\n* y\n\nz\n", "source paragraph"},
		{"backslash and pipe in a cell's code", "| a |\n|---|\n| `x\\\\|y` |\n", "", "table"},
		{"pipe in a cell's code", "| a |\n|---|\n| `x\\|y` |\n", "", "table"},
		{"text after a block in a tight item", "- x\n  # h\n  :tada:\n  b\n", "- x\n\n  # h\n\n  🎉 b\n", "bulletListItem"},
		{"alert", "> [!NOTE]\n> text\n", "", "source"},
		{"list from 0", "0. a\n1. b\n", "", "source"},
		{"list after a list", "1. a\n2. b\n\n1) c\n", "", "source"},
		{"bold around a link", "**[a](b) c** d\n", "", "source"},
		{"bold link", "**[a](b)**\n", "[**a**](b)\n", "paragraph"},
		{"styles nested the other way", "~~**a**~~\n", "**~~a~~**\n", "paragraph"},
		{"reference link", "* [a][r]\n\n|b|\n|-:|\n| [c][r] |\n\n[r]: /u\n", "- [a](/u)\n\n|b|\n|-:|\n| [c][r] |\n\n[r]: /u\n", "bulletListItem source source"},
		// After a blank line the cockpit reads the definition as a link's and hides it.
		{"footnote right after text", "a\nb\n[^1]: f\n\n* c\n", "a\nb\n[^1]: f\n\n- c\n", "source bulletListItem"},
		{"no part keeps its meaning", "> <pre>\n  -\n**b**\n      -\n", "", "source"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.want == "" {
				c.want = c.md
			}
			blocks, err := mdblocks.Parse([]byte(c.md))
			if err != nil {
				t.Fatal(err)
			}
			var types []string
			for _, b := range blocks {
				types = append(types, b.Type)
			}
			if got := strings.Join(types, " "); got != strings.TrimSpace(c.types) {
				t.Errorf("blocks are %q, want %q", got, c.types)
			}
			saved := mdblocks.Normalize([]byte(c.md))
			if string(saved) != c.want {
				t.Errorf("saved %q, want %q", saved, c.want)
			}
			if wrote, _ := mdblocks.Write(blocks); !bytes.Equal(wrote, saved) {
				t.Errorf("the blocks are written %q, the body is saved %q", wrote, saved)
			}
			if again := mdblocks.Normalize(saved); !bytes.Equal(again, saved) {
				t.Errorf("second save %q, want %q", again, saved)
			}
			if was, is := cockpit([]byte(c.md)), cockpit(saved); was != is {
				t.Errorf("rendered\n%s\nand once saved\n%s", was, is)
			}
		})
	}
}

// TestSaveKeepsMeaningOfAnyBody saves bodies put together at random and reads
// each before and after as the cockpit does.
func TestSaveKeepsMeaningOfAnyBody(t *testing.T) {
	t.Parallel()
	lines := []string{"", "- a", "-", "- - a", "-     code", "*   x", "1. a", "1) b", "10. c", "- [ ] t", "# h", "> q", "> [!NOTE]",
		"```", "    code", "      more", "\tcode", "\t\tcode", "|a|b|", "|:--|--:|", "|---|---|", "| `x\\\\|y` | z |", "::: {.callout-note}", ":::",
		"<pre>", "<b>x</b>", "---", "===", "text", "[l](u)", "[r]", "[r]: /u", "a  ", "*e", "`c", "**b [k](u) x**", "&amp;", ":tada:"}
	indents := []string{"", "", "", "  ", "   ", "    ", "\t", "> ", "      "}
	rng := rand.New(rand.NewSource(1))
	for range 2000 {
		var md []byte
		for range 2 + rng.Intn(5) {
			md = append(md, indents[rng.Intn(len(indents))]+lines[rng.Intn(len(lines))]+"\n"...)
		}
		saved := mdblocks.Normalize(md)
		if was, is := cockpit(md), cockpit(saved); was != is {
			t.Errorf("%q: saved %q\n was %s\n  is %s", md, saved, was, is)
		}
		if again := mdblocks.Normalize(saved); !bytes.Equal(again, saved) {
			t.Errorf("%q: second save %q, want %q", md, again, saved)
		}
	}
}

func BenchmarkNormalize(b *testing.B) {
	stored := mdblocks.Normalize([]byte(strings.Repeat("# h\n\nSome *text* with a [link](u) and `code`.\n\n- a\n  - b\n\n| a | b |\n|---|---|\n| 1 | 2 |\n\n", 80)))
	for name, md := range map[string][]byte{
		"stored":  stored,
		"new":     bytes.ReplaceAll(stored, []byte("- a"), []byte("* a")),
		"aligned": bytes.Replace(stored, []byte("|---|"), []byte("|--:|"), 1),
	} {
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(md)))
			for range b.N {
				mdblocks.Normalize(md)
			}
		})
	}
}
