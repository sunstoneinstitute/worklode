// The consolidated view (WL-84): render a document with every in-force
// amendment folded into the section it acts on, so a reader sees a spec's
// current state without chasing the reference chain turn by turn. It backs
// both `lode show --inline` and the cockpit's document page (WL-716), which
// is why it lives here rather than in internal/cmd.
//
// A section's rule folds in the rules that amend it (WL-REQ-165),
// attributed to the amending rule (**[amending WL-RULE-12 (WL-REQ-134)]:**<br>)
// so borrowed text is never mistakable for the document's own, and
// transitively, depth-capped so a mutually-amending defect cannot hang. An
// accepted or superseded amending rule is in force, a draft one is pending
// and listed but never folded, and a withdrawn one is left out. A rule that was
// accepted before its newest draft stays in force as it was accepted
// (WL-REQ-1298). Inlined
// headings are flattened to bold lines so borrowed text cannot reshape the
// outline of the document it lands in.

package designdoc

import (
	"cmp"
	"fmt"
	"regexp"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// inlineMaxDepth caps transitive expansion; a chain this deep is a corpus
// defect, not a rendering requirement.
const inlineMaxDepth = 8

// RuleSource is where an Inliner reads rules: the store, or the API client.
type RuleSource struct {
	// Rule reads a rule at its newest version.
	Rule func(ref string) (*model.RuleDetail, error)
	// Version reads it as it stood at one version.
	Version func(ref string, version int) (*model.Rule, error)
}

// Inliner folds a document's rule amendments into its body. Rules are
// memoized — the same amending rule can act on many sections.
type Inliner struct {
	source RuleSource
	rules  map[string]*model.Rule
}

func NewInliner(source RuleSource) *Inliner {
	return &Inliner{source: source, rules: map[string]*model.Rule{}}
}

// rule is the rule as a fold reads it. While its newest version is a draft, the
// last accepted version is the one in force, and it is that.
func (in *Inliner) rule(ref string) (*model.Rule, error) {
	if r, ok := in.rules[ref]; ok {
		return r, nil
	}
	newest, err := in.source.Rule(ref)
	if err != nil {
		return nil, err
	}
	r := &newest.Rule
	if n := newest.LastAcceptedVersion; r.Status == "draft" && n > 0 {
		if r, err = in.source.Version(ref, n); err != nil {
			return nil, err
		}
		r.Status = "accepted"
	}
	in.rules[ref] = r
	return r, nil
}

// amendersOf is the rules with an amends edge onto r, in edge order.
func amendersOf(r *model.Rule) []string {
	var out []string
	for _, e := range r.Edges {
		if e.Type == "amends" && e.To == r.Ref {
			out = append(out, e.From)
		}
	}
	return out
}

// ruleCite names an amending rule and where it is arranged:
// "WL-RULE-12 (WL-REQ-134)".
func ruleCite(r *model.Rule) string {
	if len(r.ArrangedIn) == 0 {
		return r.Ref
	}
	return fmt.Sprintf("%s (%s#%s)", r.Ref, r.ArrangedIn[0].DocRef, r.ArrangedIn[0].Anchor)
}

// Fold is one in-force amendment of a rule, as it is folded into the section
// arranging that rule. Body has its headings flattened to bold lines, and is ""
// for an amending rule that is a heading alone. Nested is what amends the
// amending rule in turn.
type Fold struct {
	Rule    *model.Rule
	Heading string
	Body    string
	Nested  []Fold
}

// Folds is what the consolidated view adds to one section: the amendments in
// force, and the rules whose amendment is not in force yet.
type Folds struct {
	Amendments []Fold
	Pending    []*model.Rule
}

// RuleAmendments renders the in-force amendments of r as inlined blocks and
// the pending ones as references, transitively.
func (in *Inliner) RuleAmendments(r *model.Rule) (blocks, pending []string, err error) {
	folds, err := in.ruleFolds(r.Ref, amendersOf(r), map[string]bool{}, 0)
	if err != nil {
		return nil, nil, err
	}
	blocks, pending = folds.markdown()
	return blocks, pending, nil
}

// SectionFolds is what the rules amending the section at anchor of d fold into
// it: nothing for a section no rule amends.
func (in *Inliner) SectionFolds(d *model.DocDetail, anchor string) (Folds, error) {
	var rule string
	var amenders []string
	for _, a := range d.Amendments {
		if a.Anchor == anchor {
			rule = a.Rule
			amenders = append(amenders, a.By)
		}
	}
	if len(amenders) == 0 {
		return Folds{}, nil
	}
	return in.ruleFolds(rule, amenders, map[string]bool{}, 0)
}

// ruleFolds is the amendments by amenders of the rule root. seen keys are
// rule refs, so a mutually-amending pair stops instead of looping.
func (in *Inliner) ruleFolds(root string, amenders []string, seen map[string]bool, depth int) (Folds, error) {
	var out Folds
	if depth >= inlineMaxDepth {
		return out, nil
	}
	seen[root] = true
	for _, ref := range amenders {
		if seen[ref] {
			continue
		}
		a, err := in.rule(ref)
		if err != nil {
			return Folds{}, fmt.Errorf("fetch %s: %w", ref, err)
		}
		switch {
		case a.Status == "withdrawn":
			continue
		case !effectiveStatus(a.Status):
			out.Pending = append(out.Pending, a)
			continue
		}
		nested, err := in.ruleFolds(a.Ref, amendersOf(a), seen, depth+1)
		if err != nil {
			return Folds{}, err
		}
		out.Pending = append(out.Pending, nested.Pending...)
		out.Amendments = append(out.Amendments, Fold{
			Rule: a, Heading: string(a.Heading),
			Body:   strings.TrimSpace(flattenHeadings(string(a.Body))),
			Nested: nested.Amendments,
		})
	}
	return out, nil
}

// markdown renders f as the inlined blocks and pending references of the
// Markdown view.
func (f Folds) markdown() (blocks, pending []string) {
	for _, a := range f.Amendments {
		blocks = append(blocks, a.markdown())
	}
	for _, r := range f.Pending {
		pending = append(pending, "amendment by "+ruleCite(r))
	}
	return blocks, pending
}

func (f Fold) markdown() string {
	parts := []string{"**" + f.Heading + "**"}
	if f.Body != "" {
		parts = append(parts, f.Body)
	}
	for _, n := range f.Nested {
		parts = append(parts, n.markdown())
	}
	return fmt.Sprintf("**[amending %s]:**<br>\n\n%s", ruleCite(f.Rule), strings.Join(parts, "\n\n"))
}

// effectiveStatus is when an amendment takes effect: once the amending rule
// is accepted (a later supersession does not un-say what it changed).
func effectiveStatus(status string) bool {
	return status == "accepted" || status == "superseded"
}

var headingLine = regexp.MustCompile(`(?m)^#+[ \t]+(.*?)(?:[ \t]*\{#[^}]*\})?[ \t]*$`)

// flattenHeadings turns an inlined subtree's headings into bold lines, so
// the borrowed text cannot reshape the outline it lands in (WL-REQ-192).
func flattenHeadings(text string) string {
	return headingLine.ReplaceAllString(text, "**$1**")
}

// Consolidate renders the whole consolidated view: preamble and every
// section with its amendments folded in. section, when non-empty, narrows
// the output to that section's subtree — each nested section still carries
// its own folds.
func (in *Inliner) Consolidate(d *model.DocDetail, section string) (string, error) {
	parsed, err := Parse([]byte(d.Body))
	if err != nil {
		return "", fmt.Errorf("parse %s: %w", cmp.Or(d.Ref, d.Slug), err)
	}

	var b strings.Builder

	if section == "" {
		fmt.Fprintf(&b, "<!-- Consolidated view of %s: effective amendments and supersessions folded in (lode show --inline). Not a source document. -->\n\n", cmp.Or(d.Ref, d.Slug))
		if p := strings.TrimSpace(parsed.Preamble); p != "" {
			b.WriteString(p + "\n\n")
		}
	}

	inSubtree := section == ""
	var subtreeLevel int
	for _, sec := range parsed.Sections {
		if section != "" {
			if sec.Anchor == section {
				inSubtree = true
				subtreeLevel = sec.Level
			} else if inSubtree && sec.Level <= subtreeLevel {
				inSubtree = false
			}
			if !inSubtree {
				continue
			}
		}
		folds, err := in.SectionFolds(d, sec.Anchor)
		if err != nil {
			return "", err
		}
		blocks, pending := folds.markdown()
		// Heading plus the section's own body only — Source() would carry
		// the whole subtree and duplicate every nested section this loop
		// visits on its own.
		b.WriteString(strings.TrimRight(sec.HeadingAndBody(), "\n"))
		b.WriteString("\n")
		for _, p := range pending {
			fmt.Fprintf(&b, "\n> Pending %s (not yet effective)\n", p)
		}
		for _, block := range blocks {
			b.WriteString("\n" + block + "\n")
		}
		b.WriteString("\n")
	}
	return b.String(), nil
}

// PendingMarker is the line a rendered spec shows under a rule whose newer
// draft version it does not show yet (WL-REQ-1298).
func PendingMarker(rule string, version int) string {
	return fmt.Sprintf("> **pending** — draft version %d of %s awaits `lode rule accept %s` (WL-REQ-1298).", version, rule, rule)
}
