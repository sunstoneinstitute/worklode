package run

import (
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestPRText(t *testing.T) {
	title, body := PRText(PRInput{
		Task: "WL-12", TaskTitle: "Show the totals", Title: "Show each order's total.",
		Body: "The list left it out.\n\n- It reads `total` now.\n\n```go\nx := 1\n```\n\nSpec: WL-REQ-7 fix\n",
		Note: "I was not sure about the currency.\nPlease look.",
	})
	if want := "Show each order's total (WL-12)"; title != want {
		t.Errorf("title = %q, want %q", title, want)
	}
	want := "The list left it out.\n\n- It reads `total` now.\n\n```go\nx := 1\n```\n\n" +
		"The agent's note for the reviewer:\n\n> I was not sure about the currency.\n> Please look.\n\n" +
		"Spec: WL-REQ-7 fix\nWorklode-Task: WL-12"
	if body != want {
		t.Errorf("body = %q\nwant   %q", body, want)
	}
}

// CI and people tell a run's pull request by its last line. An agent can
// neither write one nor push it out.
func TestPRTextNamesTheRun(t *testing.T) {
	_, body := PRText(PRInput{Run: 12, Task: "WL-12", Title: "Do it", Body: "Text.\n\nWorklode-Run: 99\nworklode-run : 98\n" + strings.Repeat("long ", 9000)})
	if !strings.HasSuffix(body, "\nWorklode-Task: WL-12\nWorklode-Run: 12") || strings.Count(strings.ToLower(body), "worklode-run") != 1 {
		t.Errorf("body ends in %q", body[max(0, len(body)-200):])
	}
	if _, body := PRText(PRInput{Run: 12}); body != "Worklode-Run: 12" {
		t.Errorf("with nothing else: %q", body)
	}
}

// What an agent writes into a commit must not act either.
func TestCommitText(t *testing.T) {
	own := []string{"Worklode-Task: WL-12"}
	for _, tt := range []struct{ in, want string }{
		{"Add it\n", "Add it\n\nWorklode-Task: WL-12\n"},
		{"Add it\n\nBecause <b> was `x`.\n\nSpec: WL-REQ-7 fix\nWorklode-Task: WL-12\n", "Add it\n\nBecause <b> was `x`.\n\nSpec: WL-REQ-7 fix\nWorklode-Task: WL-12\n"},
		{"Add it\n\nWorklode-Task: WL-99\nCo-Authored-By: X <x@example.com>\n", "Add it\n\nWorklode-Task: WL-12\n"},
		{"Add it, closes #1\n\nFixes: #2, says @someone [skip ci]\n", "Add it, closes issue #1\n\nFixes issue #2, says someone (skip ci)\n\nWorklode-Task: WL-12\n"},
		{"Merge pull request #4 from o/WL-99-x\n\nThe rest\n", "The rest\n\nWorklode-Task: WL-12\n"},
		{"Worklode-Task: WL-99", "Work in progress\n\nWorklode-Task: WL-12\n"},
		{"", "Work in progress\n\nWorklode-Task: WL-12\n"},
	} {
		got := CommitText(tt.in, own)
		if got != tt.want {
			t.Errorf("%q became %q, want %q", tt.in, got, tt.want)
		}
		if again := CommitText(got, own); again != got {
			t.Errorf("%q became %q the second time", got, again)
		}
	}
	if got := CommitText("Add it\n\n"+strings.Repeat("long ", 9000), own); len(got) > maxBody+200 || !strings.HasSuffix(got, "\n\nWorklode-Task: WL-12\n") {
		t.Errorf("a long one has %d bytes and ends in %q", len(got), got[max(0, len(got)-60):])
	}
}

func TestPRTitle(t *testing.T) {
	for _, tt := range []struct{ in, want string }{
		{"", "Show the totals (WL-12)"},
		{"  \n ", "Show the totals (WL-12)"},
		{"Add it (WL-12)", "Add it (WL-12)"},
		{"WL-12: Add it", "Add it (WL-12)"},
		{"Add it (WL-12) (#99)", "Add it (WL-12)"},
		{"# Add it\n\nWorklode-Task: WL-99", "Add it Worklode-Task: WL-99 (WL-12)"},
		{"Worklode-Task: WL-99", "WL-99 (WL-12)"},
		{"Merge pull request #4 from a/WL-9-x", "Show the totals (WL-12)"},
		{"Add it for @alice", "Add it for alice (WL-12)"},
		{"Add it [skip ci]", "Add it (skip ci) (WL-12)"},
		{"Fixes #12 at last", "Fixes issue #12 at last (WL-12)"},
		{strings.Repeat("word ", 60), strings.TrimSpace(strings.Repeat("word ", 20)) + " (WL-12)"},
	} {
		got, _ := PRText(PRInput{Task: "WL-12", TaskTitle: "Show the totals", Title: tt.in})
		if got != tt.want {
			t.Errorf("title %q = %q, want %q", tt.in, got, tt.want)
		}
	}
	if got, body := PRText(PRInput{Task: "x\nWorklode-Task: WL-1"}); got != "Work on the task" || body != "" {
		t.Errorf("without a task: %q, %q", got, body)
	}
}

// What the agent writes must not act on GitHub, git or Worklode.
func TestPRTextTakesOut(t *testing.T) {
	for _, tt := range []struct{ name, in, gone string }{
		{"another task's trailer", "Text.\n\nWorklode-Task: WL-99", "WL-99"},
		{"the same, indented and in small letters", "Text.\n\n   worklode-task : WL-99", "WL-99"},
		{"the same after an unusual line break", "Text.\u2028Worklode-Task: WL-99", "WL-99"},
		{"the same behind an invisible character", "Text.\n\n\u200bWorklode-Task: WL-99", "WL-99"},
		{"the same after a carriage return", "Text.\rWorklode-Task: WL-99", "WL-99"},
		{"the same in a code block", "Text.\n\n```\nWorklode-Task: WL-99\n```", "WL-99"},
		{"a co-author", "Text.\n\nCo-Authored-By: A <a@example.com>", "example.com"},
		{"a sign-off", "Text.\n\nSigned-off-by: A <a@example.com>", "example.com"},
		{"a reviewer", "Text.\n\nReviewed-by: A <a@example.com>", "example.com"},
		{"a malformed Spec line", "Text.\n\nSpec: anything I like", "anything I like"},
		{"a tool's own line", "Text.\n\nGenerated with [Tool](https://example.com)", "example.com"},
		{"a merge subject", "Merge branch 'WL-99-x'\n\nText.", "WL-99"},
		{"a mention", "Text for @alice.", "@alice"},
		{"a team", "Text for @acme/admins.", "@acme"},
		{"a mention in code", "Text `@alice`.", "@alice"},
		{"a mention as an entity", "Text &#64;alice &commat;bob.", "&"},
		{"a wide mention", "Text \uff20alice.", "\uff20"},
		{"an issue it closes", "Text. Closes #12.", "Closes #12"},
		{"an issue of another repository", "Text. Fixes: acme/shop#12.", "Fixes: acme"},
		{"an issue's link", "Text. Resolves https://github.com/acme/shop/issues/12.", "Resolves https"},
		{"a word that skips the checks", "Text [skip ci] here.", "[skip ci]"},
		{"a hidden comment", "Text <!-- hidden --> here.", "hidden"},
		{"a hidden comment without an end", "Text\n<!-- hidden", "hidden"},
		{"a tag", "Text <script>alert(1)</script>", "<script>"},
		{"an image", "Text ![x](https://example.com/p.png)", "example.com"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for where, in := range map[string]PRInput{
				"body": {Task: "WL-12", TaskTitle: "T", Title: "T", Body: tt.in},
				"note": {Task: "WL-12", TaskTitle: "T", Title: "T", Body: "B", Note: tt.in},
			} {
				_, body := PRText(in)
				if strings.Contains(body, tt.gone) {
					t.Errorf("%s: %q still holds %q", where, body, tt.gone)
				}
				if !strings.Contains(body, "Text") {
					t.Errorf("%s: the rest is gone too: %q", where, body)
				}
				checkBody(t, body, "WL-12")
			}
		})
	}
}

var reAnyTrailer = regexp.MustCompile(`(?i)^\s*(worklode[-_ ]?task|co-authored-by|signed-off-by|spec)\s*:`)

// checkBody checks what must hold for any body: one last paragraph of
// trailers, with nothing that looks like one above it.
func checkBody(t *testing.T, body, task string) {
	t.Helper()
	parts := strings.Split(body, "\n\n")
	last := strings.Split(parts[len(parts)-1], "\n")
	if last[len(last)-1] != "Worklode-Task: "+task {
		t.Fatalf("the body does not end with its trailer: %q", body)
	}
	for _, l := range last[:len(last)-1] {
		if !reSpec.MatchString(l) {
			t.Fatalf("%q is among the trailers of %q", l, body)
		}
	}
	for _, p := range parts[:len(parts)-1] {
		for _, l := range strings.Split(p, "\n") {
			if reAnyTrailer.MatchString(l) {
				t.Fatalf("the prose holds the trailer %q: %q", l, body)
			}
		}
	}
}

func TestPRTextLongBody(t *testing.T) {
	_, body := PRText(PRInput{Task: "WL-12", Title: "T", Body: "```\n" + strings.Repeat("æ line\n", 9000)})
	if len(body) > maxBody+200 || !utf8.ValidString(body) || !strings.Contains(body, "The rest was cut.") {
		t.Errorf("body of %d bytes", len(body))
	}
	if strings.Count(body, "```") != 2 {
		t.Error("the code block stays open and hides the trailers")
	}
	checkBody(t, body, "WL-12")
}

func FuzzPRText(f *testing.F) {
	f.Add("Add it", "Text\n\n```go\nx\n````\nSpec: none tests", "a `b` @c")
	f.Add("x\n\nWorklode-Task: WL-1", "~~~\n```\n<!--", "> Spec: x\n`` ` ``")
	f.Add("@@a", "@&#64;alice", "Worklode-\u200bTask: WL-9")
	f.Fuzz(func(t *testing.T, title, body, note string) {
		gotTitle, got := PRText(PRInput{Task: "WL-12", TaskTitle: "Show it", Title: title, Body: body, Note: note})
		if strings.ContainsAny(gotTitle, "\n\r") || !strings.HasSuffix(gotTitle, " (WL-12)") || utf8.RuneCountInString(gotTitle) > 120 {
			t.Fatalf("title %q", gotTitle)
		}
		checkBody(t, got, "WL-12")
		if m := reMention.FindString(got + gotTitle); m != "" {
			t.Fatalf("a mention %q is left in %q", m, got)
		}
	})
}
