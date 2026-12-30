package designdoc

import (
	"sort"
	"strings"
)

// PlanningOutcome is where one spec section sits (WL-REQ-187).
type PlanningOutcome string

const (
	Planned   PlanningOutcome = "planned"
	PlanDraft PlanningOutcome = "plan-draft"
	Deferred  PlanningOutcome = "deferred"
	Unplanned PlanningOutcome = "unplanned"
)

// CoveringPlan is one plan covering a section.
type CoveringPlan struct {
	Ref    string // "WL-PLAN-163"
	Status string // "accepted" | "superseded" | "executed" | "draft"
}

// claim is one plan's covers edge onto one spec section, resolved once at
// index build time so Section need not re-walk the plans' edges per query.
type claim struct {
	plan   string // the plan's ref
	status string
}

// deferral is one plan's explicit handoff of a section to a named owner
// (WL-RULE-202), resolved once at index build time the same way claim is.
type deferral struct {
	plan   string // the plan's ref
	status string
	owner  string // the document the section is handed to
}

// discharges reports whether status is in WL-REQ-187's discharging set:
// accepted, superseded or executed. A superseded or executed plan is done
// (accepted, then executed) and discharges what it covered exactly as an
// accepted plan does.
func discharges(status string) bool {
	return status == "accepted" || status == "superseded" || status == "executed"
}

// sectionKey identifies a spec section by its spec's ref and bare anchor.
type sectionKey struct {
	spec, anchor string
}

// PlanIndex is the plan corpus indexed for WL-REQ-186 coverage queries: every
// plan's coverage claim against every section it names, keyed for lookup by
// section.
type PlanIndex struct {
	claims map[sectionKey][]claim
	defers map[sectionKey][]deferral

	// unresolved names every `covers` target that is no spec in the corpus,
	// "<plan> covers <target>" (WL-756). Such a claim is filed under a key no
	// section ever queries, so the sections it names read as unplanned; a
	// caller surfaces this as a stated gap rather than letting it pass as
	// data.
	unresolved []string
}

// UnresolvedTargets is every `covers` target that named no spec in the
// corpus, deduplicated, in corpus order.
func (ix *PlanIndex) UnresolvedTargets() []string { return ix.unresolved }

// NewPlanIndex indexes docs for Section queries: every plan's covers and
// defers edges, keyed by the section they name. A spec contributes only its
// ref, which is what makes a covers target known.
func NewPlanIndex(docs []CorpusDoc) *PlanIndex {
	ix := &PlanIndex{
		claims: make(map[sectionKey][]claim),
		defers: make(map[sectionKey][]deferral),
	}
	knownSpecs := make(map[string]bool, len(docs))
	for _, d := range docs {
		if d.Kind != "plan" {
			knownSpecs[d.Ref] = true
		}
	}
	for _, d := range docs {
		if d.Kind != "plan" {
			continue
		}
		for _, e := range d.Edges {
			// An edge with no anchor names no section a coverage query can
			// use: a whole-document covers, a covers of a rule no spec
			// arranges, or NO-SPEC (WL-REQ-186, WL-REQ-205).
			if e.TargetAnchor == "" || e.Target == "NO-SPEC" {
				continue
			}
			key := sectionKey{spec: e.Target, anchor: e.TargetAnchor}
			switch e.Rel {
			case "defers":
				ix.defers[key] = append(ix.defers[key], deferral{plan: d.Ref, status: d.Status, owner: e.Owner})
			case "covers":
				if !knownSpecs[e.Target] {
					ix.unresolved = appendUnique(ix.unresolved, d.Ref+" covers "+e.Target)
				}
				ix.claims[key] = append(ix.claims[key], claim{plan: d.Ref, status: d.Status})
			}
		}
	}
	return ix
}

// Section returns the WL-REQ-187 outcome for one spec section,
// addressed by its spec's ref and its bare anchor, e.g. "WL-SPEC-78", "sec-2.1".
// It also returns every plan covering the section, at any status, since a
// caller needs to tell an accepted plan that may still need executing from a
// superseded one that is done and from a draft one awaiting acceptance —
// deduplicated, in the order the corpus lists the plans.
//
// A covers edge means the plan builds the whole rule, so one accepted or
// superseded plan plans the section, but only once no draft plan also
// covers it: until then it is PlanDraft. With no covering plan, a deferral
// makes it Deferred.
//
// The third return is the deferred-to owner: non-empty only when the outcome
// is Deferred, in which case it is every distinct owner an accepted-or-
// superseded plan's `defers` names for this section, sorted and comma-joined
// — the same join spelling the store's NeedsPlanning uses.
func (ix *PlanIndex) Section(spec, anchor string) (PlanningOutcome, []CoveringPlan, string) {
	key := sectionKey{spec: spec, anchor: anchor}

	var discharged, draft bool
	var covering []CoveringPlan
	seen := map[string]bool{} // a plan claiming one section twice reports once
	for _, c := range ix.claims[key] {
		if !seen[c.plan] {
			seen[c.plan] = true
			covering = append(covering, CoveringPlan{Ref: c.plan, Status: c.status})
		}
		discharged = discharged || discharges(c.status)
		draft = draft || c.status == "draft"
	}

	switch {
	case draft:
		return PlanDraft, covering, ""
	case discharged:
		return Planned, covering, ""
	}
	if owner := ix.deferredOwner(key); owner != "" {
		return Deferred, covering, owner
	}
	return Unplanned, covering, ""
}

// deferredOwner returns the comma-joined, sorted, deduplicated set of owners
// an accepted-or-superseded plan's `defers` names for key (WL-RULE-202) — the
// same "not draft" eligibility rule Section applies to a covers claim
// (discharges), not a separate rule invented for defers. "" when no such
// plan defers this section.
func (ix *PlanIndex) deferredOwner(key sectionKey) string {
	seen := map[string]bool{}
	var owners []string
	for _, d := range ix.defers[key] {
		if !discharges(d.status) || seen[d.owner] {
			continue
		}
		seen[d.owner] = true
		owners = append(owners, d.owner)
	}
	sort.Strings(owners)
	return strings.Join(owners, ",")
}
