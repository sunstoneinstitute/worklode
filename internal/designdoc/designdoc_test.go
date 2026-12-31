package designdoc

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// TestRoundTripCorpus is the byte-for-byte guarantee, checked against a
// corpus on disk. A parser that normalises anything — line endings, trailing
// whitespace, heading spacing — fails here.
//
// The corpus is the `lode doc import` fixture rather than a live docs/ tree:
// the backbone owns design documents now (WL-REQ-164), so this repo holds no
// document corpus of its own to check against.
func TestRoundTripCorpus(t *testing.T) {
	var files []string
	for _, dir := range []string{
		"../cmd/testdata/import-corpus/specs",
		"../cmd/testdata/import-corpus/plans",
	} {
		matches, err := filepath.Glob(filepath.Join(dir, "*.md"))
		if err != nil {
			t.Fatalf("glob %s: %v", dir, err)
		}
		files = append(files, matches...)
	}
	if len(files) == 0 {
		t.Fatal("no documents found; corpus test would pass vacuously")
	}

	withSections := 0
	for _, path := range files {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		t.Run(filepath.Base(path), func(t *testing.T) {
			doc, err := Parse(src)
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if got := doc.Bytes(); !bytes.Equal(got, src) {
				t.Errorf("round-trip differs (%d bytes in, %d out)", len(src), len(got))
			}
			if len(doc.Sections) > 0 {
				withSections++
			}
		})
	}
	// Without this the round-trip passes vacuously: a scanner that finds no
	// headings puts the whole file in Preamble and emits it back unchanged.
	// The check is corpus-wide, not per file — a plan legitimately carries no
	// section at all (WL-REQ-172).
	if withSections == 0 {
		t.Error("no sections parsed anywhere; round-trip proves nothing")
	}
}

// TestRoundTripPreservesQuirks covers what the corpus cannot: every file in
// docs/ is LF-only with a trailing newline, so a parser that normalises line
// endings or appends a final newline passes the corpus test regardless.
func TestRoundTripPreservesQuirks(t *testing.T) {
	for name, src := range map[string]string{
		"crlf":            "# Title\r\n\r\n## 1. First {#sec-1}\r\n\r\nBody.\r\n",
		"mixed endings":   "# Title\n\n## 1. First {#sec-1}\r\n\r\nBody.\n",
		"no trailing nl":  "# Title\n\n## 1. First {#sec-1}\n\nBody.",
		"tabs after hash": "# Title\n\n##\t1.\tFirst {#sec-1}\n\nBody.\n",
		"trailing space":  "# Title\n\n## 1. First {#sec-1}   \n\nBody.\n",
		"crlf no anchor":  "## Unnumbered\r\n\r\nBody.\r\n",
		"no headings":     "Just prose, no headings at all.\n",
		"empty":           "",
	} {
		t.Run(name, func(t *testing.T) {
			doc, err := Parse([]byte(src))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if got := string(doc.Bytes()); got != src {
				t.Errorf("round-trip:\n got %q\nwant %q", got, src)
			}
		})
	}
}

// TestHeadingsInsideFencesAreNotSections matters because specs quote shell
// and markdown, and a "# comment" line in a code block is not a section.
func TestHeadingsInsideFencesAreNotSections(t *testing.T) {
	src := "# Title\n\n" +
		"## 1. Real {#sec-1}\n\n" +
		"```sh\n## not a section\n```\n\n" +
		"~~~markdown\n### also not a section {#sec-fake}\n~~~\n\n" +
		"## 2. Also real {#sec-2}\n\nEnd.\n"
	doc, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	var anchors []string
	for _, s := range doc.Sections {
		anchors = append(anchors, s.Anchor)
	}
	if len(anchors) != 2 || anchors[0] != "sec-1" || anchors[1] != "sec-2" {
		t.Errorf("anchors = %v, want [sec-1 sec-2]", anchors)
	}
	if got := string(doc.Bytes()); got != src {
		t.Errorf("round-trip differs")
	}
}

func TestParseLinksParentsAndChildren(t *testing.T) {
	src := "# Title\n\n" +
		"## 1. One {#sec-1}\n\na\n\n" +
		"### 1.1 One-one {#sec-1.1}\n\nb\n\n" +
		"#### 1.1.1 Deep {#sec-1.1.1}\n\nc\n\n" +
		"### 1.2 One-two {#sec-1.2}\n\nd\n\n" +
		"## 2. Two {#sec-2}\n\ne\n"
	doc, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(doc.Sections) != 5 {
		t.Fatalf("got %d sections, want 5", len(doc.Sections))
	}
	one, oneOne, deep, oneTwo, two := doc.Sections[0], doc.Sections[1], doc.Sections[2], doc.Sections[3], doc.Sections[4]

	for _, tc := range []struct {
		sec  *Section
		want *Section
	}{
		{one, nil}, {oneOne, one}, {deep, oneOne}, {oneTwo, one}, {two, nil},
	} {
		if tc.sec.Parent != tc.want {
			t.Errorf("%s: Parent = %v, want %v", tc.sec.Anchor, anchorOf(tc.sec.Parent), anchorOf(tc.want))
		}
	}
	if len(one.Children) != 2 || one.Children[0] != oneOne || one.Children[1] != oneTwo {
		t.Errorf("sec-1 children = %v, want [sec-1.1 sec-1.2]", anchorsOf(one.Children))
	}
	if len(oneOne.Children) != 1 || oneOne.Children[0] != deep {
		t.Errorf("sec-1.1 children = %v, want [sec-1.1.1]", anchorsOf(oneOne.Children))
	}
	if len(two.Children) != 0 {
		t.Errorf("sec-2 children = %v, want none", anchorsOf(two.Children))
	}
	for i, s := range doc.Sections {
		if s.Index != i {
			t.Errorf("Sections[%d].Index = %d", i, s.Index)
		}
	}
}

// TestParseLinksSkippedLevel covers a document that jumps ## straight to
// ####; the deeper heading still nests under the nearest shallower one.
func TestParseLinksSkippedLevel(t *testing.T) {
	src := "## 1. One {#sec-1}\n\na\n\n#### Deep {#sec-deep}\n\nb\n"
	doc, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if doc.Sections[1].Parent != doc.Sections[0] {
		t.Errorf("Parent = %v, want sec-1", anchorOf(doc.Sections[1].Parent))
	}
}

func anchorOf(s *Section) string {
	if s == nil {
		return "<nil>"
	}
	return s.Anchor
}

func anchorsOf(secs []*Section) []string {
	out := make([]string, 0, len(secs))
	for _, s := range secs {
		out = append(out, s.Anchor)
	}
	return out
}

func TestParseExtractsSectionFields(t *testing.T) {
	src := "# Spec 999 — Title\n\n## 1. First {#sec-1}\n\nBody text.\n"
	doc, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(doc.Sections) != 1 {
		t.Fatalf("got %d sections, want 1", len(doc.Sections))
	}
	s := doc.Sections[0]
	if s.Level != 2 || s.Number != "1" || s.Title != "First" || s.Anchor != "sec-1" {
		t.Errorf("got level=%d number=%q title=%q anchor=%q", s.Level, s.Number, s.Title, s.Anchor)
	}
	if want := "\nBody text.\n"; s.Body != want {
		t.Errorf("Body = %q, want %q", s.Body, want)
	}
	if want := "# Spec 999 — Title\n\n"; doc.Preamble != want {
		t.Errorf("Preamble = %q, want %q", doc.Preamble, want)
	}
}

func TestBytesReproducesInput(t *testing.T) {
	src := "# Spec 999 — Title\n\n## 1. First {#sec-1}\n\nBody text.\n"
	doc, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if got := string(doc.Bytes()); got != src {
		t.Errorf("Bytes() = %q, want %q", got, src)
	}
}

// TestSubtreeCutsSectionWithDescendants covers what `lode show --section`
// asks for (WL-REQ-192): a section is always its whole subtree, ending at the
// next heading of the same or shallower level.
func TestSubtreeCutsSectionWithDescendants(t *testing.T) {
	src := "---\nstatus: accepted\n---\n" +
		"# Title\n\nIntro.\n\n" +
		"## 1. One {#sec-1}\n\na\n\n" +
		"### 1.1 One-one {#sec-1.1}\n\nb\n\n" +
		"##### Anchorless aside\n\nc\n\n" +
		"## 2. Two {#sec-2}\n\nd\n"
	doc, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	for _, tc := range []struct {
		anchor string
		want   string
	}{
		{"sec-1", "## 1. One {#sec-1}\n\na\n\n### 1.1 One-one {#sec-1.1}\n\nb\n\n##### Anchorless aside\n\nc\n\n"},
		{"sec-1.1", "### 1.1 One-one {#sec-1.1}\n\nb\n\n##### Anchorless aside\n\nc\n\n"},
		{"sec-2", "## 2. Two {#sec-2}\n\nd\n"},
	} {
		got, ok := doc.Subtree(tc.anchor)
		if !ok {
			t.Fatalf("Subtree(%q): not found", tc.anchor)
		}
		if got != tc.want {
			t.Errorf("Subtree(%q) = %q, want %q", tc.anchor, got, tc.want)
		}
	}
	if _, ok := doc.Subtree("sec-9"); ok {
		t.Error("Subtree(sec-9) reported found; there is no such section")
	}
}

// TestSubtreeIsByteIdenticalToSource is the property that lets `lode show
// --section` print raw source: concatenating every section's subtree at the
// top level, after the preamble, reproduces the body exactly.
func TestSubtreeIsByteIdenticalToSource(t *testing.T) {
	src := "# Title\r\n\r\nIntro.\r\n\r\n" +
		"## 1. One {#sec-1}   \r\n\r\na\r\n\r\n" +
		"### 1.1 One-one {#sec-1.1}\r\n\r\nb\r\n\r\n" +
		"## 2. Two {#sec-2}\r\n\r\nd"
	doc, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	got := doc.Preamble
	for _, anchor := range []string{"sec-1", "sec-2"} {
		sub, ok := doc.Subtree(anchor)
		if !ok {
			t.Fatalf("Subtree(%q): not found", anchor)
		}
		got += sub
	}
	if got != src {
		t.Errorf("preamble + subtrees = %q, want %q", got, src)
	}
}

// TestRulesReassemble checks that every section is one rule: Preamble plus
// each section's HeadingAndBody in order rebuilds the source byte for byte, so
// an arrangement of rules loses nothing a document had. The corpus is
// testdata/reassemble: one real spec body (WL-SPEC-85) and a fixture for
// fences, tables, nesting and a missing final newline.
func TestRulesReassemble(t *testing.T) {
	files, err := filepath.Glob("testdata/reassemble/*.md")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("no files matched testdata/reassemble/*.md")
	}
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		d, err := Parse(src)
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		var b bytes.Buffer
		b.WriteString(d.Frontmatter.source())
		b.WriteString(d.Preamble)
		for _, sec := range d.Sections {
			b.WriteString(sec.HeadingAndBody())
		}
		if !bytes.Equal(b.Bytes(), src) {
			t.Errorf("%s: %d sections do not reassemble to the source", f, len(d.Sections))
		}
	}
}

func TestParseRuleRef(t *testing.T) {
	cases := []struct {
		in  string
		key string
		n   int64
		ok  bool
	}{
		{"WL-RULE-12", "WL", 12, true},
		{"P1-RULE-3", "P1", 3, true},
		{"WL-REQ-12", "WL", 12, true},
		{"WL-US-12", "WL", 12, true},
		{"WL-SPEC-12", "", 0, false},
		{"WL-USX-12", "", 0, false},
		{"wl-rule-12", "", 0, false},
		{"WL-RULE-", "", 0, false},
		{"WL-RULE-12#sec-1", "", 0, false},
	}
	for _, c := range cases {
		got, ok := ParseRuleRef(c.in)
		if ok != c.ok || got.Key != c.key || got.Number != c.n {
			t.Errorf("ParseRuleRef(%q) = %+v, %v; want {%s %d}, %v", c.in, got, ok, c.key, c.n, c.ok)
		}
	}
}

func TestSectionByAnchorEditRerendersHeading(t *testing.T) {
	src := []byte("---\nstatus: draft\n---\n\n# T\n\nIntro.\n\n## 1. One {#sec-1}\n\nA.\n\n### 1.1 Sub {#sec-1.1}\n\nB.\n\n## 2. Two {#sec-2}\n\nC.\n")
	d, err := Parse(src)
	if err != nil {
		t.Fatal(err)
	}
	if d.SectionByAnchor("sec-9") != nil {
		t.Error("unknown anchor should return nil")
	}
	sec := d.SectionByAnchor("sec-1.1")
	if sec == nil || sec.Title != "Sub" {
		t.Fatalf("sec-1.1 = %+v", sec)
	}
	sec.Title = "Subsection"
	sec.Body = "\nB changed.\n\n"
	want := "---\nstatus: draft\n---\n\n# T\n\nIntro.\n\n## 1. One {#sec-1}\n\nA.\n\n### 1.1 Subsection {#sec-1.1}\n\nB changed.\n\n## 2. Two {#sec-2}\n\nC.\n"
	if got := string(d.Bytes()); got != want {
		t.Errorf("Bytes after edit:\n%s\nwant:\n%s", got, want)
	}
}

// TestFormatRuleRef: a ref's infix follows the rule's kind (WL-REQ-1642).
func TestFormatRuleRef(t *testing.T) {
	want := map[string]string{
		"requirement": "WL-REQ-7", "catalogue": "WL-REQ-7",
		"invariant": "WL-RULE-7", "definition": "WL-RULE-7", "principle": "WL-RULE-7",
		"userstory": "WL-US-7",
	}
	if len(RuleKinds) != len(want) {
		t.Errorf("RuleKinds = %v, want the %d kinds this test names", RuleKinds, len(want))
	}
	for _, kind := range RuleKinds {
		if got := FormatRuleRef("WL", 7, kind); got != want[kind] {
			t.Errorf("FormatRuleRef(%s) = %q, want %q", kind, got, want[kind])
		}
	}
}

// TestFindRuleRefsAlias: WL-REQ-12, WL-RULE-12 and WL-US-12 in prose are one
// rule, and the spellings dedupe to one ref.
func TestFindRuleRefsAlias(t *testing.T) {
	cs := FindRuleRefs("One text cites WL-REQ-12, another WL-RULE-12, a third WL-US-12, and P1-US-3.")
	want := []RuleRef{{Key: "WL", Number: 12}, {Key: "P1", Number: 3}}
	if !reflect.DeepEqual(cs, want) {
		t.Errorf("FindRuleRefs = %+v, want %+v", cs, want)
	}
}

// TestFindRefs: FindRuleRefs and FindSectionRefs dedupe and skip
// non-matching ref forms (a lowercased rule ref, an unanchored document
// ref) (S26).
func TestFindRefs(t *testing.T) {
	text := "See WL-RULE-12 and WL-RULE-12 again, then P1-SPEC-4#sec-2.1 and WL-ADR-7 (no anchor) and wl-rule-3."
	cs := FindRuleRefs(text)
	if len(cs) != 1 || cs[0].Key != "WL" || cs[0].Number != 12 {
		t.Errorf("rule refs: %+v", cs)
	}
	ss := FindSectionRefs(text)
	if len(ss) != 1 || ss[0].Shorthand.Key != "P1" || ss[0].Shorthand.Number != 4 || ss[0].Anchor != "sec-2.1" {
		t.Errorf("section refs: %+v", ss)
	}
}

// TestRuleAttribute covers the editable form's heading attribute (WL-SPEC-77
// §19.5): parsed into Section.Rule, emitted only when set, and removed by
// StripRuleRefs without touching the rest of the heading line.
func TestRuleAttribute(t *testing.T) {
	src := "# T\n\n## 3 Leases {#sec-3 rule=WL-RULE-12}\n\nText.\n\n## 4. Other {#sec-4}\n"
	doc, err := Parse([]byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if got := doc.Sections[0]; got.Anchor != "sec-3" || got.Rule != "WL-RULE-12" || got.Title != "Leases" {
		t.Fatalf("section 0 = anchor %q rule %q title %q", got.Anchor, got.Rule, got.Title)
	}
	if doc.Sections[1].Rule != "" {
		t.Fatalf("section 1 rule = %q, want none", doc.Sections[1].Rule)
	}
	if got := string(doc.Bytes()); got != src {
		t.Fatalf("round trip:\n%s", got)
	}
	want := "# T\n\n## 3 Leases {#sec-3}\n\nText.\n\n## 4. Other {#sec-4}\n"
	if got := StripRuleRefs(src); got != want {
		t.Fatalf("StripRuleRefs:\n%s", got)
	}
	if got, w := Editable(want, map[string]string{"sec-4": "WL-REQ-4"}), "# T\n\n## 3 Leases {#sec-3}\n\nText.\n\n## 4. Other {#sec-4 rule=WL-REQ-4}\n"; got != w {
		t.Fatalf("Editable:\n%s", got)
	}
}
