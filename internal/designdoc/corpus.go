package designdoc

import "strings"

// SectionMeta is one anchored section, as the todo walk reads it.
// Anchorless headings are skipped entirely — they have nothing to key a
// backbone row on.
type SectionMeta struct {
	Anchor   string // "sec-4.1a", never empty — anchorless headings are skipped
	Heading  string
	Depth    int // 2..6
	Position int // 0-based document order over the anchored sections
	// Kind is the section's rule kind (WL-REQ-165); "" when unknown,
	// which reads as a requirement.
	Kind string
}

// EdgeMeta is one edge the todo walk reads: a plan's covers, defers and
// requires, or a spec's requires.
type EdgeMeta struct {
	SrcAnchor    string // "" = document-level
	Rel          string // covers | defers | requires
	Target       string // the target's ref ("WL-SPEC-77"); an unresolved reference keeps its text, "NO-SPEC" included
	TargetAnchor string // "sec-2" when the edge names a section, else ""
	Owner        string // defers only: the document the section is handed to
}

// CorpusDoc is one design document as the todo walk reads it.
type CorpusDoc struct {
	Ref           string // "WL-SPEC-77", the identity every edge names it by
	Kind          string // "spec" | "plan"
	Status, Title string
	Sections      []SectionMeta // empty for plans (WL-REQ-172)
	Edges         []EdgeMeta
}

// Title is the document's H1 title — the preamble's first "# …" line, hash
// and whitespace stripped. Reported false when the preamble carries none.
func Title(d *Document) (string, bool) {
	for line := range strings.SplitSeq(d.Preamble, "\n") {
		trimmed := strings.TrimRight(line, "\r")
		if strings.HasPrefix(trimmed, "# ") {
			return strings.TrimSpace(strings.TrimPrefix(trimmed, "#")), true
		}
	}
	return "", false
}
