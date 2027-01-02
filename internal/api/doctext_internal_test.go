package api

import (
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/mdrender"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// readText is body as the document page shows it, without a store: a nil
// mdcache is the shape a test-built *server carries.
func readText(t *testing.T, body string, parts docTextParts) model.DocText {
	t.Helper()
	text, err := (&server{log: slog.Default()}).docText(t.Context(), body, parts)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func headingText(sec model.DocTextSection) string {
	var b strings.Builder
	for _, r := range sec.Heading {
		b.WriteString(r.Text)
		for _, in := range r.Content {
			b.WriteString(in.Text)
		}
	}
	return b.String()
}

// checkOffsets fails unless every text run's offset is where that text is in
// body, which is what a comment on the page anchors to.
func checkOffsets(t *testing.T, body string, text model.DocText) {
	t.Helper()
	var runs func([]model.InlineContent)
	runs = func(content []model.InlineContent) {
		for _, r := range content {
			if r.Text != "" && !strings.HasPrefix(body[r.Offset:], r.Text) {
				t.Errorf("run %q is not at its offset %d", r.Text, r.Offset)
			}
			runs(r.Content)
		}
	}
	var walk func([]model.EditorBlock)
	walk = func(blocks []model.EditorBlock) {
		for _, b := range blocks {
			runs(b.Content)
			walk(b.Children)
		}
	}
	walk(text.Preamble)
	for _, sec := range text.Sections {
		runs(sec.Heading)
		walk(sec.Blocks)
	}
}

// TestDocTextCutsAtHeadings: the text divides at its headings, a heading leaves
// out the ref of the rule it shows, a top heading that repeats the title is
// dropped, and offsets still count into the stored text.
func TestDocTextCutsAtHeadings(t *testing.T) {
	t.Parallel()
	body := "# Documents\n\nOpening — words.\n\n## 3. *Anchors* (WL-REQ-7) {#sec-3}\n\n**prose** goes on\n\n- one\n- two\n\n### 3.1 Empty {#sec-3.1}\n\n## 4. Last {#sec-4}\n\nEnd.\n"
	text := readText(t, body, docTextParts{
		title: "Documents",
		rules: map[string]model.DocTextRule{"sec-3": {Ref: "WL-REQ-7"}},
	})
	if len(text.Preamble) != 1 || len(text.Sections) != 3 {
		t.Fatalf("text = %s", jsonOf(t, text))
	}
	first := text.Sections[0]
	if first.Anchor != "sec-3" || first.Level != 2 || headingText(first) != "3. Anchors" || first.Rule == nil || len(first.Blocks) != 3 {
		t.Errorf("section 3 = %s", jsonOf(t, first))
	}
	if sub := text.Sections[1]; sub.Level != 3 || len(sub.Blocks) != 0 {
		t.Errorf("section 3.1 = %s", jsonOf(t, sub))
	}
	checkOffsets(t, body, text)
	// A title the document does not repeat stays, and so does the source's.
	if other := readText(t, body, docTextParts{title: "Another"}); len(other.Preamble) != 2 {
		t.Errorf("a heading that is not the title was dropped")
	}
	if source := readText(t, body, docTextParts{}); len(source.Preamble) != 2 || headingText(source.Sections[0]) != "3. Anchors (WL-REQ-7)" {
		t.Errorf("the source text was changed: %s", jsonOf(t, source))
	}
}

// TestDocTextWithoutHeadingBlocks: a body the editor reads as one piece still
// divides at its headings, with its offsets in place.
func TestDocTextWithoutHeadingBlocks(t *testing.T) {
	t.Parallel()
	body := "Opening.\n\n## 1. One {#sec-1}\n\nSee [a note][n].\n\n## 2. Two {#sec-2}\n\nText after.\n\n[n]: https://example.org\n"
	text := readText(t, body, docTextParts{})
	if len(text.Sections) != 2 || headingText(text.Sections[1]) != "2. Two" || !strings.Contains(jsonOf(t, text.Sections[1].Blocks), "Text after.") {
		t.Fatalf("text = %s", jsonOf(t, text))
	}
	checkOffsets(t, body, text)
}

// TestDocTextIsSanitised: markup in a body reaches the page only through the
// server's sanitiser.
func TestDocTextIsSanitised(t *testing.T) {
	t.Parallel()
	text := readText(t, "## 3. Anchors {#sec-3}\n\n<script>alert(1)</script>\n\n<b onclick=\"x()\">bold</b>\n", docTextParts{})
	var check func([]model.EditorBlock)
	check = func(blocks []model.EditorBlock) {
		for _, b := range blocks {
			var p struct {
				HTML string `json:"html"`
			}
			_ = json.Unmarshal(b.Props, &p)
			if strings.Contains(p.HTML, "<script") || strings.Contains(p.HTML, "onclick") {
				t.Errorf("unsafe markup reached the page: %s", p.HTML)
			}
			check(b.Children)
		}
	}
	check(text.Sections[0].Blocks)
}

// TestDocTextLinksArrangedRulesInPage covers WL-REQ-1633: a ref to a rule the
// spec arranges links to its section on the same page, any other rule ref to
// the /rules/ redirect.
func TestDocTextLinksArrangedRulesInPage(t *testing.T) {
	t.Parallel()
	keys := mdrender.ProjectKeys{}.InPage(arrangedAnchors([]model.DocSection{{Anchor: "sec-4", Rule: "WL-REQ-1305"}}))
	got := jsonOf(t, readText(t, "## 4. Routes {#sec-4}\n\nSee WL-REQ-1305 and WL-REQ-334.\n", docTextParts{keys: keys}))
	for _, want := range []string{`"href":"#sec-4"`, `"href":"/rules/WL-REQ-334"`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in:\n%s", want, got)
		}
	}
}
