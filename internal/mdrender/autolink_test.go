package mdrender

import (
	"strings"
	"testing"
	"time"
)

// TestDocRefAutolink covers WL-301: the three reference spellings link to
// the root shortcut /<ref>, a bare number read as a spec on the home
// project's sequence (WL-723), and the fragment rides the href.
func TestDocRefAutolink(t *testing.T) {
	const body = "See WL-SPEC-42#sec-10 and spec 042 §10 plus 025 §14.3.\nADR 048 too, and Spec 25."
	got := string(Body(NewProjectKeys([]string{"WL"}).For("WL"), body))
	for _, want := range []string{
		`<a class="ref-link" href="/WL-SPEC-42#sec-10" rel="nofollow">WL-SPEC-42#sec-10</a>`,
		`<a class="ref-link" href="/WL-SPEC-42#sec-10" rel="nofollow">spec 042 §10</a>`,
		`<a class="ref-link" href="/WL-SPEC-25#sec-14.3" rel="nofollow">025 §14.3</a>`,
		`<a class="ref-link" href="/WL-SPEC-48" rel="nofollow">ADR 048</a>`,
		`<a class="ref-link" href="/WL-SPEC-25" rel="nofollow">Spec 25</a>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in:\n%s", want, got)
		}
	}
	// Without a home project a bare number names no sequence: it stays text.
	if got := string(Body(ProjectKeys{}, body)); strings.Count(got, "<a ") != 1 {
		t.Errorf("want only the shorthand linked without a home:\n%s", got)
	}
}

// TestRuleRefAutolink covers S20: a rule ref links to the resolving
// redirect /rules/<ref>.
func TestRuleRefAutolink(t *testing.T) {
	got := string(Body(ProjectKeys{}, "see WL-RULE-12, WL-US-14 and WL-REQ-13."))
	for _, want := range []string{
		`<a class="ref-link" href="/rules/WL-RULE-12" rel="nofollow">WL-RULE-12</a>`,
		`<a class="ref-link" href="/rules/WL-REQ-13" rel="nofollow">WL-REQ-13</a>`,
		`<a class="ref-link" href="/rules/WL-US-14" rel="nofollow">WL-US-14</a>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in:\n%s", want, got)
		}
	}
}

// TestEntityRefAutolink: a milestone or deliverable ref links to the root
// shortcut, which redirects to its page.
func TestEntityRefAutolink(t *testing.T) {
	got := string(Body(ProjectKeys{}, "see WL-MILE-2 and WL-DEL-4."))
	for _, want := range []string{
		`<a class="ref-link" href="/WL-MILE-2" rel="nofollow">WL-MILE-2</a>`,
		`<a class="ref-link" href="/WL-DEL-4" rel="nofollow">WL-DEL-4</a>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in:\n%s", want, got)
		}
	}
}

// TestDocRefAutolinkLeavesCodeAndLinks pins the skip contexts.
// TestRuleRefAutolinkInPage covers WL-REQ-1633: on a spec page, a ref to a
// rule the spec arranges links to its section in the same page; any other
// rule ref keeps the redirect.
// TestTermMarkLink: a term mark renders as its shown text, linked to the
// term's page in the home project (WL-REQ-1640).
func TestTermMarkLink(t *testing.T) {
	home := NewProjectKeys([]string{"WL"}).For("WL")
	link := func(slug, text string) string {
		return `href="/projects/WL/term/` + slug + `" rel="nofollow">` + text + `</a>`
	}
	for _, tc := range []struct {
		name string
		keys ProjectKeys
		in   string
		want string
	}{
		{"plain", home, "A [[Task]].", link("task", "Task") + "."},
		{"shown text", home, "Many [[Task|tasks]] run", link("task", "tasks") + " run"},
		{"slug", home, "[[Edge Agent|agents]]", link("edge-agent", "agents")},
		{"beside a ref", home, "[[Task]] WL-REQ-2", link("task", "Task") + " <a "},
		{"table cell", home, "| a |\n|---|\n| [[Task\\|tasks]] |", link("task", "tasks")},
		{"code span", home, "`[[Task]]`", "<code>[[Task]]</code>"},
		{"fence", home, "```\n[[Task]]\n```", "[[Task]]"},
		{"styled shown text", home, "A [[Task|**tasks**]].", link("task", "<strong>tasks</strong>") + "."},
		{"partly styled", home, "[[Task|open *bold ~~x~~* tasks]]", link("task", "open <em>bold <del>x</del></em> tasks")},
		{"in emphasis", home, "**a [[Task|*tasks*]] b**", "<strong>a <a " + link("task", "<em>tasks</em>") + " b</strong>"},
		{"emphasis that ends in the mark", home, "**a [[Task|tasks** x]] b", "<strong>a <a " + link("task", "tasks") + "</strong><a " + link("task", " x") + " b"},
		{"emphasis that starts in the mark", home, "[[Task|x **tasks]] b** c", link("task", "x ") + "<strong><a " + link("task", "tasks") + " b</strong> c"},
		{"two marks and a ref", home, "[[Task|*t*]], [[Plan|*p*]] WL-REQ-2\nb", link("plan", "<em>p</em>") + " <a class=\"ref-link\" href=\"/rules/WL-REQ-2\" rel=\"nofollow\">WL-REQ-2</a>\nb"},
		{"break after a mark", home, "[[Task|*t*]]\nb", link("task", "<em>t</em>") + "\nb"},
		{"styled in a table cell", home, "| a |\n|---|\n| [[Task\\|*open* tasks]] |", link("task", "<em>open</em> tasks")},
		{"ref in the shown text", home, "[[Task|*WL-REQ-2*]]", link("task", "<em>WL-REQ-2</em>")},
		{"emoji in the shown text", home, "[[Task|:tada: tasks]]", link("task", "🎉 tasks")},
		{"escaped term", home, `[[done\_state]]`, link("done-state", "done_state")},
		{"styled term", home, "[[**Task**]]", "[[<strong>Task</strong>]]"},
		{"code in the shown text", home, "[[Task|`tasks`]]", "[[Task|<code>tasks</code>]]"},
		{"no shown text but markup", home, "[[Task|**]]**", "[[Task|<strong>]]</strong>"},
		{"escaped mark", home, `\[[Task|*tasks*]]`, "[[Task|<em>tasks</em>]]"},
		{"in link text", home, "[a [[Task|*t*]]](/x)", ">a [[Task|<em>t</em>]]</a>"},
		{"before an escaped parenthesis", home, `[[Task]]\(x) b`, link("task", "Task") + "(x) b"},
		{"before a parenthesis that makes no link", home, "[[Task]](x b", link("task", "Task") + "(x b"},
		{"as link text", home, "[[Task]](/x)", ">[Task]</a>"},
		{"between escaped backticks", home, "\\`[[Task]]\\`", link("task", "Task") + "`"},
		{"backticks in the term", home, "[[a\\`b\\`c]]", link("a-b-c", "a`b`c")},
		{"no home project", ProjectKeys{}, "[[Task|tasks]]", "[[Task|tasks]]"},
	} {
		for _, got := range []string{string(Body(tc.keys, tc.in)), string(DocBody(tc.keys, tc.in))} {
			if !strings.Contains(got, tc.want) || (tc.want[0] == 'h' && strings.Contains(got, "[[")) {
				t.Errorf("%s: %q rendered %q, want it to hold %q", tc.name, tc.in, got, tc.want)
			}
		}
	}
}

// TestTermMarksOnALongLine: linking takes time in proportion to the line.
// Reading the whole line for each mark takes far longer than the limit.
func TestTermMarksOnALongLine(t *testing.T) {
	const marks = 40000 // more than DocBody's output cap lets through
	var out strings.Builder
	start := time.Now()
	if err := mdDoc.Convert([]byte(strings.Repeat("[[a]] ", marks)), &out, withProjectKeys(ProjectKeys{}.For("WL"))); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(out.String(), `/term/a"`); n != marks {
		t.Errorf("%d links, want %d", n, marks)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("%d marks took %v", marks, d)
	}
}

func TestRuleRefAutolinkInPage(t *testing.T) {
	keys := ProjectKeys{}.InPage(map[string]string{"WL-REQ-13": "sec-4"})
	got := string(DocBody(keys, "see WL-REQ-13 and WL-RULE-12."))
	for _, want := range []string{
		`<a class="ref-link" href="#sec-4" rel="nofollow">WL-REQ-13</a>`,
		`<a class="ref-link" href="/rules/WL-RULE-12" rel="nofollow">WL-RULE-12</a>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in:\n%s", want, got)
		}
	}
	if keys.fingerprint == (ProjectKeys{}).fingerprint {
		t.Error("in-page anchors must change the cache fingerprint")
	}
}

// TestRuleRefAutolinkInOwnHeading: the ref in the heading of the section that
// arranges it links to the rule, since an in-page link would point at itself.
func TestRuleRefAutolinkInOwnHeading(t *testing.T) {
	keys := ProjectKeys{}.InPage(map[string]string{"WL-REQ-13": "sec-4", "WL-REQ-14": "sec-5"})
	got := string(DocBody(keys, "## WL-REQ-13: Title, see WL-REQ-14 {#sec-4}\n\nWL-REQ-13 again."))
	for _, want := range []string{
		`<a class="ref-link" href="/rules/WL-REQ-13" rel="nofollow">WL-REQ-13</a>: Title`,
		`<a class="ref-link" href="#sec-5" rel="nofollow">WL-REQ-14</a>`,
		`<a class="ref-link" href="#sec-4" rel="nofollow">WL-REQ-13</a> again`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in:\n%s", want, got)
		}
	}
}

func TestDocRefAutolinkLeavesCodeAndLinks(t *testing.T) {
	got := string(Body(NewProjectKeys([]string{"WL"}).For("WL"), "Keep `WL-SPEC-9` and [text](/docs/3) with spec 5 §1 inside: [spec 7 §2](/x).\n\n```\nspec 042 §10\n```"))
	if strings.Contains(got, "/WL-SPEC-9") {
		t.Errorf("linkified inside a code span:\n%s", got)
	}
	if strings.Contains(got, "/WL-SPEC-42") {
		t.Errorf("linkified inside a code fence:\n%s", got)
	}
	if strings.Contains(got, `href="/WL-SPEC-7`) {
		t.Errorf("linkified inside an existing link's text:\n%s", got)
	}
	if !strings.Contains(got, `/WL-SPEC-5#sec-1`) {
		t.Errorf("plain-text ref before the link was not linkified:\n%s", got)
	}
}

// liveKeys is the project-key set the task-id tests render under: two real
// keys, and deliberately none of the acronyms below.
var liveKeys = NewProjectKeys([]string{"WL", "COW"})

// TestTaskRefAutolink covers WL-305: a bare task id whose key is a live
// project key links to the task's page.
func TestTaskRefAutolink(t *testing.T) {
	got := string(Body(liveKeys, "Follows WL-129, blocked by COW-7 and WL-1."))
	for _, want := range []string{
		`<a class="ref-link" href="/tasks/WL-129" rel="nofollow">WL-129</a>`,
		`<a class="ref-link" href="/tasks/COW-7" rel="nofollow">COW-7</a>`,
		`<a class="ref-link" href="/tasks/WL-1" rel="nofollow">WL-1</a>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in:\n%s", want, got)
		}
	}
}

// TestTaskRefAutolinkRejectsAcronyms is the reason the key set exists: every
// token here has a task id's exact shape and none of them is one.
func TestTaskRefAutolinkRejectsAcronyms(t *testing.T) {
	body := "Encoded UTF-8, hashed SHA-256, dated ISO-8601, over HTTP-2 with AES-256 and RFC-7519."
	got := string(Body(liveKeys, body))
	if strings.Contains(got, "/tasks/") {
		t.Errorf("an acronym was linked as a task id:\n%s", got)
	}
	// A key-shaped token that is not a live key stays text too, which is what
	// separates this from a hand-maintained denylist.
	if got := string(Body(liveKeys, "See ZZQ-42 and MOO-1.")); strings.Contains(got, "/tasks/") {
		t.Errorf("an unknown project key was linked:\n%s", got)
	}
	// And with no key set at all — a caller whose store read failed — nothing
	// links.
	if got := string(Body(ProjectKeys{}, "Follows WL-129.")); strings.Contains(got, "/tasks/") {
		t.Errorf("linked with an empty key set:\n%s", got)
	}
}

// TestTaskRefAutolinkSkipContexts pins the same skip contexts the document
// refs use, plus the two hyphen cases: a branch name is one identifier, and a
// document shorthand must stay a document link.
func TestTaskRefAutolinkSkipContexts(t *testing.T) {
	got := string(Body(liveKeys, "Keep `WL-11` and [COW-12](/x), branch WL-13-fix-the-thing, doc WL-SPEC-14.\n\n```\nWL-15\n```\n\nBut WL-16 links."))
	for _, unwanted := range []string{
		"/tasks/WL-11",  // code span
		"/tasks/COW-12", // existing link's text
		"/tasks/WL-13",  // branch name
		"/tasks/WL-15",  // code fence
		"/tasks/SPEC-14",
	} {
		if strings.Contains(got, unwanted) {
			t.Errorf("linked %s, which is in a skip context:\n%s", unwanted, got)
		}
	}
	if !strings.Contains(got, `<a class="ref-link" href="/tasks/WL-16" rel="nofollow">WL-16</a>`) {
		t.Errorf("plain-text task id was not linked:\n%s", got)
	}
	// The document shorthand still wins its own span.
	if !strings.Contains(got, `href="/WL-SPEC-14"`) {
		t.Errorf("document shorthand lost its link:\n%s", got)
	}
}

// TestProjectKeysFingerprintIsOrderIndependent: the fingerprint is the cache
// key's share of the key set, so it must not change when ListProjects returns
// the same projects in another order — that would evict the whole render
// cache for nothing.
func TestProjectKeysFingerprintIsOrderIndependent(t *testing.T) {
	a := NewProjectKeys([]string{"WL", "COW", "WL"})
	b := NewProjectKeys([]string{"COW", "WL"})
	if a.fingerprint != b.fingerprint {
		t.Errorf("fingerprints differ for the same set: %q vs %q", a.fingerprint, b.fingerprint)
	}
	if c := NewProjectKeys([]string{"WL"}); c.fingerprint == a.fingerprint {
		t.Error("a different key set produced the same fingerprint")
	}
	if got := (ProjectKeys{}).fingerprint; got != "" {
		t.Errorf("empty set fingerprint = %q, want the zero value's", got)
	}
	if NewProjectKeys(nil).fingerprint != "" || NewProjectKeys([]string{""}).fingerprint != "" {
		t.Error("an empty key set must fingerprint like the zero value")
	}
}

// TestRuleFragmentAutolink: <doc>#rule-<n> links like a doc ref with a section
// fragment (WL-REQ-1653).
func TestRuleFragmentAutolink(t *testing.T) {
	got := string(Body(ProjectKeys{}, "see WL-SPEC-42#rule-1809, then WL-SPEC-42#rule-7."))
	for _, want := range []string{
		`<a class="ref-link" href="/WL-SPEC-42#rule-1809" rel="nofollow">WL-SPEC-42#rule-1809</a>`,
		`<a class="ref-link" href="/WL-SPEC-42#rule-7" rel="nofollow">WL-SPEC-42#rule-7</a>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in:\n%s", want, got)
		}
	}
}

// TestRuleAnchorSpan: a heading that carries an arranged rule gets an empty
// span with the id rule-<n> before it, beside its sec- id (WL-REQ-1809).
func TestRuleAnchorSpan(t *testing.T) {
	keys := ProjectKeys{}.InPage(map[string]string{"WL-REQ-13": "sec-4"})
	got := string(DocBody(keys, "## Title {#sec-4}\n\nbody\n\n## Other {#sec-5}\n\nbody"))
	if want := `<span id="rule-13"></span>` + "\n" + `<h2 id="sec-4">`; !strings.Contains(got, want) {
		t.Errorf("missing %q in:\n%s", want, got)
	}
	if strings.Count(got, "<span id=") != 1 {
		t.Errorf("want one rule anchor, got:\n%s", got)
	}
	if got := string(Body(keys, "## Title {#sec-4}")); strings.Contains(got, "<span") {
		t.Errorf("a task body must carry no anchors:\n%s", got)
	}
}
