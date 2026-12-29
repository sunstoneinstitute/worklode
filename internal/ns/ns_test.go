package ns_test

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/ns"
)

// conceptsInScheme reads ns/concept.ttl and returns the local names declared
// in one scheme, in file order. It re-derives with a regexp what
// scripts/nsgen.py derives with a parser, so a bug in the parser — or a
// gen.go that was never regenerated — shows up as a disagreement between two
// independent readings of the same Turtle. `go test` alone therefore catches
// the drift that scripts/nsgen.py --check catches in CI.
func conceptsInScheme(t *testing.T, scheme string) []string {
	t.Helper()
	ttl, err := os.ReadFile(filepath.Join("..", "..", "ns", "concept.ttl"))
	if err != nil {
		t.Fatalf("read ns/concept.ttl: %v", err)
	}
	re := regexp.MustCompile(`wlc:(\w+) a skos:Concept ; skos:inScheme wlc:` + scheme + `\b`)
	var out []string
	for _, m := range re.FindAllStringSubmatch(string(ttl), -1) {
		out = append(out, m[1])
	}
	if len(out) == 0 {
		t.Fatalf("no wlc:%s concepts found in ns/concept.ttl", scheme)
	}
	return out
}

// TestTaskKindsMatchTurtle pins the generated slice to wlc:TaskKind, and to
// the alphabetical order internal/api's error message depends on.
func TestTaskKindsMatchTurtle(t *testing.T) {
	want := conceptsInScheme(t, "TaskKind")
	slices.Sort(want)
	if !slices.Equal(ns.TaskKinds, want) {
		t.Errorf("ns.TaskKinds = %v, want %v — run ./scripts/nsgen.py", ns.TaskKinds, want)
	}
}

// TestDesignDocStatusesMatchTurtle pins the generated slice to
// wlc:DesignDocStatus. Both internal/api and internal/store now gate document
// writes on it, so a wrong list here is a validation bug, not a cosmetic one.
// The order is checked separately: it is wlc:DesignDocStatusOrder's lifecycle
// order, not alphabetical, and sorting would mean the generator dropped the
// ordered collection.
func TestDesignDocStatusesMatchTurtle(t *testing.T) {
	want := conceptsInScheme(t, "DesignDocStatus")
	got := slices.Clone(ns.DesignDocStatuses)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("ns.DesignDocStatuses = %v, want the %v of ns/concept.ttl — run ./scripts/nsgen.py",
			ns.DesignDocStatuses, want)
	}
	if lifecycle := []string{"draft", "accepted", "stale", "superseded", "withdrawn", "executed"}; !slices.Equal(ns.DesignDocStatuses, lifecycle) {
		t.Errorf("ns.DesignDocStatuses = %v, want %v (wlc:DesignDocStatusOrder's order)",
			ns.DesignDocStatuses, lifecycle)
	}
}

// TestOrList renders the closed-set phrasing the 422 bodies use, including
// the two short cases that are easy to get wrong.
func TestOrList(t *testing.T) {
	for _, tc := range []struct {
		in   []string
		want string
	}{
		{nil, ""},
		{[]string{"a"}, "a"},
		{[]string{"a", "b"}, "a or b"},
		{[]string{"a", "b", "c"}, "a, b, or c"},
	} {
		if got := ns.OrList(tc.in); got != tc.want {
			t.Errorf("OrList(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// TestSet turns an enum into the lookup map the validation gates use.
func TestSet(t *testing.T) {
	got := ns.Set([]string{"a", "b"})
	if !got["a"] || !got["b"] || got["c"] || len(got) != 2 {
		t.Errorf("Set([a b]) = %v", got)
	}
}

// TestEdgeTermsMatchTurtle re-derives every `wl:storedAs` literal from
// ns/ontology.ttl with a regexp, independently of scripts/nsgen.py's parser.
func TestEdgeTermsMatchTurtle(t *testing.T) {
	ttl, err := os.ReadFile(filepath.Join("..", "..", "ns", "ontology.ttl"))
	if err != nil {
		t.Fatalf("read ns/ontology.ttl: %v", err)
	}
	var want []string
	for _, m := range regexp.MustCompile(`"((?:doc|rule|task)_edges\.\w+|task_governed_by\.\w+|inline_refs\.\w+)"`).FindAllStringSubmatch(string(ttl), -1) {
		want = append(want, m[1])
	}
	var got []string
	for _, e := range ns.EdgeTerms {
		got = append(got, e.Table+"."+e.Type)
	}
	slices.Sort(want)
	slices.Sort(got)
	if len(want) == 0 || !slices.Equal(got, want) {
		t.Errorf("ns.EdgeTerms = %v, want %v — run ./scripts/nsgen.py", got, want)
	}
}

// TestDeclaredEdges pins the stored types per table: declared terms only,
// never their inferred inverses.
func TestDeclaredEdges(t *testing.T) {
	if got, want := ns.DeclaredEdges("task_edges"), []string{"buildDependsOn", "childOf", "dependsOn", "deployDependsOn", "duplicateOf", "followUpTo", "specDependsOn"}; !slices.Equal(got, want) {
		t.Errorf("DeclaredEdges(task_edges) = %v, want %v", got, want)
	}
	doc := ns.DeclaredEdges("doc_edges")
	if !slices.Contains(doc, "blockedBy") || slices.Contains(doc, "blocks") {
		t.Errorf("DeclaredEdges(doc_edges) = %v, want blockedBy and not blocks", doc)
	}
	rule := ns.DeclaredEdges("rule_edges")
	if !slices.Contains(rule, "supersedes") || slices.Contains(rule, "supersededBy") {
		t.Errorf("DeclaredEdges(rule_edges) = %v, want supersedes and not supersededBy", rule)
	}
	for _, typ := range []string{"buildDependsOn", "deployDependsOn", "specDependsOn"} {
		if !slices.Contains(rule, typ) {
			t.Errorf("DeclaredEdges(rule_edges) = %v, want %s", rule, typ)
		}
	}
}

// TestProperty resolves a stored edge type to its declared property, and an
// unknown type or a type of another table to "".
func TestProperty(t *testing.T) {
	cases := []struct{ table, typ, want string }{
		{"task_governed_by", "governedBy", "https://worklode.io/ns/ontology#governedBy"},
		{"task_edges", "childOf", "http://purl.org/dc/terms/isPartOf"},
		{"task_edges", "governedBy", ""},
		{"task_governed_by", "nope", ""},
	}
	for _, c := range cases {
		if got := ns.Property(c.table, c.typ); got != c.want {
			t.Errorf("Property(%q, %q) = %q, want %q", c.table, c.typ, got, c.want)
		}
	}
}
