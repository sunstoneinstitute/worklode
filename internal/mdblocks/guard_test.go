package mdblocks_test

import (
	"bytes"
	"fmt"
	"math/rand"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
	"github.com/sunstoneinstitute/worklode/internal/mdrender"
)

// sameLayout is what a save may change in the cockpit's HTML: whitespace,
// loose lists, code colours, how styles nest and the break between two bullet lists.
var sameLayout = regexp.MustCompile(`\s+|</?(?:p|em|strong|del)>|</?span[^>]*>|class="hl-chroma"`)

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
		{"footnotes right after text", "a\n[^1]: f\n[^2]: g\n[^3]: h\n\n* c\n", "a\n[^1]: f\n[^2]: g\n[^3]: h\n\n- c\n", "source bulletListItem"},
		{"link defined twice", "- a\n\n  [r]: /u\n\n  [r]: /v\n", "", "bulletListItem"},
		{"code fence with more than a language", "```go title=x\nc\n```\n\n* a\n", "```go title=x\nc\n```\n\n- a\n", "source bulletListItem"},
		{"code fence with a space after the language", "```go  \nc\n```\n", "```go\nc\n```\n", "codeBlock"},
		{"brace in a code language", "```c{1,3}\nx\n```\n", "", "codeBlock"},
		{"braces around a code language", "```{.go}\nx\n```\n", "```go\nx\n```\n", "codeBlock"},
		{"two braces around a code language", "```{{go}}\nx\n```\n", "", "source"},
		{"open comment and blank lines at the end", "* a\n\n<!-- b\n\n", "- a\n\n<!-- b\n", "bulletListItem source"},
		{"blank", "\n\n", "", ""},
		{"no part keeps its meaning", "> <pre>\n  -\n**b**\n      -\n", "", "source"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.want == "" && c.types != "" {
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

// TestSaveKeepsFootnotes: a page does not show these definitions, so only the
// saved text tells whether each is still there, once and in its place.
func TestSaveKeepsFootnotes(t *testing.T) {
	word := regexp.MustCompile(`\w+`)
	for _, md := range []string{
		"- x[^1]\n\n  [^1]: one\n\n- y[^2]\n\n  [^2]: two\n",
		"# h\n\n* x[^1]\n\n  [^1]: one\n\n* y[^2]\n\n  [^2]: two\n\nz\n",
		"- a\n  - x[^1]\n\n    [^1]: one\n\n  - y[^2]\n\n    [^2]: two\n",
		"- a\n\n  [^1]: one\n- c\n\n[^2]: two\n",
		"[^1]: one\n\n> q\n>\n> [^2]: two\n",
		"::: {.callout-note}\n[^1]: one\n:::\n\nb[^2]\n\n[^2]: two\n",
	} {
		saved := mdblocks.Normalize([]byte(md))
		if want, got := word.FindAllString(md, -1), word.FindAllString(string(saved), -1); !slices.Equal(got, want) {
			t.Errorf("%q: saved %q", md, saved)
		}
		if again := mdblocks.Normalize(saved); !bytes.Equal(again, saved) {
			t.Errorf("%q: second save %q, want %q", md, again, saved)
		}
	}
}

// TestSaveKeepsMeaningOfAnyBody saves bodies put together at random and reads
// each before and after as the cockpit does.
func TestSaveKeepsMeaningOfAnyBody(t *testing.T) {
	t.Parallel()
	lines := []string{"", "- a", "-", "- - a", "-     code", "*   x", "1. a", "1) b", "10. c", "- [ ] t", "# h", "> q", "> [!NOTE]",
		"```", "    code", "      more", "\tcode", "\t\tcode", "|a|b|", "|:--|--:|", "|---|---|", "| `x\\\\|y` | z |", "::: {.callout-note}", ":::",
		"<pre>", "<b>x</b>", "<!-- c", "```go x", "[^1]: f", "x[^2]", "[^2]: g", "---", "===", "text", "[l](u)", "[r]", "[r]: /u", "a  ", "*e", "`c", "**b [k](u) x**", "&amp;", ":tada:"}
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

// TestLongBodiesStayCheap: a body eight times as long takes about eight times
// the work, however its definitions and the blocks a save would change lie.
// The work is counted in bytes allocated, which do not depend on the machine.
func TestLongBodiesStayCheap(t *testing.T) {
	work := func(md string) uint64 {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		mdblocks.Normalize([]byte(md))
		runtime.ReadMemStats(&after)
		return after.TotalAlloc - before.TotalAlloc
	}
	for name, body := range map[string]func(n int) string{
		"footnotes on consecutive lines": func(n int) string { return "a\n" + numbered(n, "[^%d]: x\n") },
		"text and footnotes in turn":     func(n int) string { return numbered(n, "a\n[^%d]: x\n") },
		"definitions and one bad block":  func(n int) string { return numbered(n, "para\n\n[r%d]: /u\n\n") + "|a|\n|-:|\n" },
		"many bad blocks":                func(n int) string { return numbered(n, "|a%d|\n|-:|\n\n") },
	} {
		if short, long := work(body(250)), work(body(2000)); long > 20*short {
			t.Errorf("%s: %d bytes allocated for 250, %d for 2000, want about 8 times as many", name, short, long)
		} else {
			t.Logf("%s: %.1f times the work", name, float64(long)/float64(short))
		}
	}
	// Kept as written: longer than the cockpit renders, and many times longer once indented.
	for _, md := range []string{"* a\n\n```\n" + strings.Repeat("code\n", 110_000) + "```\n", strings.Repeat("- ", 1000) + "a\n"} {
		if saved := mdblocks.Normalize([]byte(md)); string(saved) != md {
			t.Errorf("a body of %d bytes is changed by a save", len(md))
		}
	}
}

// TestBlankLinesAtTheEndDoNotCount: they do not make a body too long to check.
func TestBlankLinesAtTheEndDoNotCount(t *testing.T) {
	if saved := mdblocks.Normalize([]byte("* a\n" + strings.Repeat("\n", 600<<10))); string(saved) != "- a\n" {
		t.Errorf("saved %q", saved)
	}
}

// numbered is format n times, given 0 to n-1.
func numbered(n int, format string) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, format, i)
	}
	return b.String()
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
