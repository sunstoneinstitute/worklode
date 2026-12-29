package mdblocks_test

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/mdblocks"
)

// TestSaveOverlappingNodes: goldmark puts a table or a footnote definition
// among another node's lines. A save keeps each once, however often it is done.
func TestSaveOverlappingNodes(t *testing.T) {
	for md, want := range map[string]string{
		// A table between a definition and its term.
		"0\n0\n:-\n: ":                                 "0\n0\n:-\n: \n",
		"t\n|a|\n|-|\n|b|\n: d\n":                      "",
		"t\n|a|\n|-|\n: d\n: e\n\nafter\n":             "",
		"- t\n  |a|\n  |-|\n  : d\n- b\n":              "",
		"- x\n\n  t\n  |a|\n  |-|\n  : d\n":            "",
		"> t\n> |a|\n> |-|\n> : d\n":                   "",
		"::: {.callout-note}\nt\n|a|\n|-|\n: d\n:::\n": "",
		"[^1]: t\n    |a|\n    |-|\n    : d\n":         "",
		// A table between a heading's text and its underline.
		"t\n|a|\n|-|\n---\n":                 "",
		"t\n|a|\n|-|\n|b|\n===\n\nafter\n":   "",
		"- t\n  |a|\n  |-|\n  ---\n- b\n":    "",
		"t\n|a|\n|-|\n\n# h\n":               "t\n\n| a |\n|---|\n\n# h\n",
		"t\n\n|a|\n|-|\n\nh\n---\n\nafter\n": "t\n\n| a |\n|---|\n\nh\n---\n\nafter\n",
		// Footnote definitions in and after other blocks.
		"[^1]: a\n    [^2]: b\n":                                  "",
		"> [^1]: a\n\nb[^1]\n\n[^2]: c\n":                         "",
		"- a\n\n  [^1]: b\n- c\n\n[^2]: d\n":                      "",
		"[^1]: a\n\n- b\n\n  [^2]: c\n- d\n":                      "",
		"::: {.callout-note}\n[^1]: a\n:::\n\nb[^2]\n\n[^2]: c\n": "",
	} {
		if want == "" {
			want = md
		}
		got := []byte(md)
		for save := 1; save <= 3; save++ {
			if got = mdblocks.Normalize(got); string(got) != want {
				t.Errorf("%q: save %d gave %q, want %q", md, save, got, want)
				break
			}
		}
	}
}

// TestSaveKeepsEachWordOnce puts every three lines after a line of text in each
// container. Each word is there once and in order after the first save and the
// third, and the body has stopped growing.
func TestSaveKeepsEachWordOnce(t *testing.T) {
	word := regexp.MustCompile(`w\d`)
	lines := []string{"%s", "", "|%s|", "|-|", ": %s", "[^%s]: x", "    [^%s]: x", "---", "> %s", "- %s"}
	for _, c := range []struct{ open, indent, end string }{
		{"", "", ""}, {"- ", "  ", ""}, {"1. ", "   ", ""}, {"> ", "> ", ""}, {"t\n: ", "  ", ""},
		{"[^1]: ", "    ", ""}, {"::: {.callout-note}\n", "", "\n:::"}, {"- ::: {.callout-note}\n  ", "  ", "\n  :::"},
	} {
		for i := range len(lines) * len(lines) * len(lines) {
			md := c.open + "w0"
			for n, k := 1, i; n <= 3; n, k = n+1, k/len(lines) {
				md += "\n" + c.indent + strings.ReplaceAll(lines[k%len(lines)], "%s", fmt.Sprintf("w%d", n))
			}
			md += c.end + "\n"
			first := mdblocks.Normalize([]byte(md))
			second := mdblocks.Normalize(first)
			third := mdblocks.Normalize(second)
			want := word.FindAllString(md, -1)
			if !slices.Equal(word.FindAllString(string(first), -1), want) || !slices.Equal(word.FindAllString(string(third), -1), want) || len(third) > len(second) {
				t.Errorf("%q: saved %q, then %q, then %q", md, first, second, third)
			}
		}
	}
}
