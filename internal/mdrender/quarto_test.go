package mdrender

import (
	"runtime"
	"strings"
	"testing"
)

// TestCalloutFenceMatchesAlert checks Quarto's callout fence and GitHub's
// alert render the same markup (WL-REQ-1871).
func TestCalloutFenceMatchesAlert(t *testing.T) {
	fence := Body(ProjectKeys{}, "::: {.callout-note}\nMind the gap.\n:::\n")
	alert := Body(ProjectKeys{}, "> [!NOTE]\n> Mind the gap.\n")
	if fence != alert {
		t.Fatalf("fence:\n%s\nalert:\n%s", fence, alert)
	}
	if !strings.Contains(string(fence), `<aside class="callout callout-note">`) {
		t.Fatalf("no callout markup: %s", fence)
	}
	if doc := DocBody(ProjectKeys{}, "::: {.callout-note}\nMind the gap.\n:::\n"); doc != fence {
		t.Fatalf("doc flavour: %s", doc)
	}
}

func TestCalloutFenceNested(t *testing.T) {
	out := renderTaskRaw(t, "::: {.callout-tip}\n- a\n- b\n\nAfter.\n:::\n\nOutside.\n")
	want := "<aside class=\"callout callout-tip\">\n<p class=\"callout-title\">Tip</p>\n<ul>\n<li>a</li>\n<li>b</li>\n</ul>\n<p>After.</p>\n</aside>\n<p>Outside.</p>\n"
	if out != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
}

func TestBraceMermaid(t *testing.T) {
	out := renderTaskRaw(t, "```{mermaid}\ngraph TD;\nA-->B;\n```")
	if !strings.Contains(out, `<pre class="mermaid">`) {
		t.Fatalf("```{mermaid} did not render as pre.mermaid: %s", out)
	}
}

func TestCalloutFenceNestedFences(t *testing.T) {
	out := renderTaskRaw(t, ":::: {.callout-note}\n::: {.callout-tip}\nIn.\n:::\nOut.\n::::\n")
	want := "<aside class=\"callout callout-note\">\n<p class=\"callout-title\">Note</p>\n<aside class=\"callout callout-tip\">\n<p class=\"callout-title\">Tip</p>\n<p>In.</p>\n</aside>\n<p>Out.</p>\n</aside>\n"
	if out != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
}

// TestCalloutFenceShortLine: a line shorter than the indentation of the one
// before it does not stop the parse.
func TestCalloutFenceShortLine(t *testing.T) {
	for _, md := range []string{
		"::: {.callout-tip}\n  \n\n:::\n",
		"::: {.callout-tip}\n- c\n    d ![x](y)\n\n- a\n:::\n",
	} {
		if got := string(Body(ProjectKeys{}, md)); !strings.Contains(got, "callout-tip") {
			t.Errorf("%q rendered as %q", md, got)
		}
	}
}

// TestCalloutFenceIndentedClose: a fence, indented or not, closes the innermost
// open callout.
func TestCalloutFenceIndentedClose(t *testing.T) {
	for _, md := range []string{
		"::: {.callout-tip}\n  a\n  :::\n\nafter\n",
		"::: {.callout-tip}\na\n  :::\n\nafter\n",
		"::: {.callout-tip}\n<div>x</div>\n  :::\n\nafter\n",
		"::: {.callout-tip}\n- a\n\n  ::: {.callout-note}\n  b\n  :::\n:::\n\nafter\n",
		"::: {.callout-tip}\n::: {.callout-note}\nb\n:::\n:::\n\nafter\n",
		":::: {.callout-tip}\n::: {.callout-note}\nb\n:::\n::::\n\nafter\n",
	} {
		if got := renderTaskRaw(t, md); !strings.HasSuffix(got, "</aside>\n<p>after</p>\n") {
			t.Errorf("%q rendered as %q", md, got)
		}
	}
}

// TestCalloutFenceInOpenCode: a `:::` line is the text of a code fence that is
// closed further on, and otherwise closes the callout, as in Quarto.
func TestCalloutFenceInOpenCode(t *testing.T) {
	const open, end = "::: {.callout-tip}\n", ":::\n\nafter\n"
	for _, tc := range []struct{ name, md, code string }{
		{"closed", open + "```\n:::\n```\n" + end, ":::\n"},
		{"tildes", open + "~~~\n:::\n```\n~~~  \n" + end, ":::\n```\n"},
		{"longer end", open + "```\n:::\n`````\n" + end, ":::\n"},
		{"indented", "  " + open + "  ```\n  :::\n   ```\n  " + end, ":::\n"},
		{"in two callouts", ":::: {.callout-note}\n" + open + "```\n::::\n:::\n```\n:::\n:" + end, "::::\n:::\n"},
		{"in a list", "- " + open + "  ```\n  :::\n\n  ```\n  " + end, ":::\n\n"},
		{"in a quote", "> " + open + "> ```\n> :::\n>\n> ```\n> " + end, ":::\n\n"},
		{"not closed", open + "```\na\n" + end, "a\n"},
		{"not closed, code after it", open + "```\na\n" + end + "\n```go\nb\n```go\n", "a\n"},
		{"indented too far to close", open + "```\na\n:::\n\nafter\n\n    ```\n", "a\n"},
		{"list ends first", "- " + open + "  ```\n  a\n  :::\n\nafter\n\n  ```\n", "a\n"},
		{"code in a list in the callout", open + "- ```\n  a\n" + end, "a\n"},
	} {
		got := renderTaskRaw(t, tc.md)
		_, rest, _ := strings.Cut(got, "<code>")
		code, _, _ := strings.Cut(rest, "</code>")
		inside, _, _ := strings.Cut(got, "<p>after</p>")
		if code != tc.code || !strings.Contains(got, "<p>after</p>") || strings.Count(inside, "<aside") != strings.Count(inside, "</aside>") {
			t.Errorf("%s: %q rendered as %q", tc.name, tc.md, got)
		}
	}
}

// TestLongCodeFenceInCallout: looking for the end of a long code fence takes
// work in proportion to the body, counted in bytes allocated.
func TestLongCodeFenceInCallout(t *testing.T) {
	body := func(n int) string {
		fence := strings.Repeat("`", 8*n)
		return "::: {.callout-tip}\n" + fence + "\n" + strings.Repeat(":::\n", n) + fence + "\n:::\n\nafter\n"
	}
	work := func(n int) uint64 {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		got := string(DocBody(ProjectKeys{}, body(n)))
		runtime.ReadMemStats(&after)
		if strings.Count(got, ":::\n") != n || !strings.HasSuffix(got, "</aside>\n<p>after</p>\n") {
			t.Errorf("%d lines: the code is not whole", n)
		}
		return after.TotalAlloc - before.TotalAlloc
	}
	if short, long := work(400), work(3200); long > 20*short {
		t.Errorf("%d bytes allocated for 400 lines, %d for 3200, want about 8 times as many", short, long)
	}
}
