// This is the package's hand-written half — gen.go carries the enums and the
// package doc. What lives here is the two shapes every caller of an enum
// needs, so that deriving a gate from a generated list stays shorter than
// re-typing the list.

package ns

import (
	"slices"
	"strings"
)

// Set turns a generated enum into the lookup map a validation gate wants.
func Set(values []string) map[string]bool {
	m := make(map[string]bool, len(values))
	for _, v := range values {
		m[v] = true
	}
	return m
}

// OrList renders an enum the way this codebase's 422 bodies name a closed set
// — "draft, accepted, or superseded" — so a generated message reads like the
// hand-written ones it replaces.
func OrList(values []string) string {
	switch len(values) {
	case 0:
		return ""
	case 1:
		return values[0]
	case 2:
		return values[0] + " or " + values[1]
	default:
		return strings.Join(values[:len(values)-1], ", ") + ", or " + values[len(values)-1]
	}
}

// EdgeTerm is one stored edge type and the terms it projects as (WL-REQ-1288).
type EdgeTerm struct {
	Table     string // doc_edges, rule_edges, task_edges or inline_refs
	Type      string // the stored type value
	Property  string // full IRI of the declared property
	Inverse   string // full IRI of the inferred inverse, "" when none
	Symmetric bool
	Range     string // full IRI of the declared rdfs:range, "" when none
}

// TargetsRule reports whether the edge's declared range is a rule (wl:Rule,
// or wl:Section, which wl:Rule subclasses).
func (e EdgeTerm) TargetsRule() bool {
	return e.Range == ontologyNS+"Rule" || e.Range == ontologyNS+"Section"
}

// DeclaredEdges returns the stored types of one edge table, sorted.
func DeclaredEdges(table string) []string {
	var out []string
	for _, e := range EdgeTerms {
		if e.Table == table {
			out = append(out, e.Type)
		}
	}
	slices.Sort(out)
	return out
}

// BlockingEdges are the task_edges types that hold a claim of from_task until
// to_task satisfies them (WL-REQ-1901), and dependsOn for the rows stored
// before the kinds, until those are migrated (WL-REQ-1907).
var BlockingEdges = []string{"dependsOn", "specDependsOn", "buildDependsOn"}

// DependencyEdges are the task_edges types that make from_task wait for
// to_task: BlockingEdges, and deployDependsOn, which holds only the merge. A
// reader that asks whether a task is blocked matches BlockingEdges instead.
var DependencyEdges = append(slices.Clone(BlockingEdges), "deployDependsOn")

// IsDependency reports whether typ is one of DependencyEdges.
func IsDependency(typ string) bool {
	return slices.Contains(DependencyEdges, typ)
}

// Property is the declared property IRI of the stored edge type typ in
// table, "" when the table stores no such type.
func Property(table, typ string) string {
	e, _ := Edge(table, typ)
	return e.Property
}

// Edge is the registry entry of the stored edge type typ in table.
func Edge(table, typ string) (EdgeTerm, bool) {
	for _, e := range EdgeTerms {
		if e.Table == table && e.Type == typ {
			return e, true
		}
	}
	return EdgeTerm{}, false
}

// ontologyNS is the wl: namespace of ns/ontology.ttl.
const ontologyNS = "https://worklode.io/ns/ontology#"

// ConceptNS is the wlc: namespace of ns/concept.ttl.
const ConceptNS = "https://worklode.io/ns/concept/"

// IsConceptIRI reports whether iri names a scheme or a concept of
// ns/concept.ttl: wlc: followed by a scheme's or a member's local name.
func IsConceptIRI(iri string) bool {
	local, ok := strings.CutPrefix(iri, ConceptNS)
	if !ok || local == "" {
		return false
	}
	for scheme, members := range Schemes {
		if scheme == local || slices.Contains(members, local) {
			return true
		}
	}
	return false
}
