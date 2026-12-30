package designdoc_test

import (
	"reflect"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
)

// plan builds one plan with its outgoing edges.
func plan(ref, status string, edges ...designdoc.EdgeMeta) designdoc.CorpusDoc {
	return designdoc.CorpusDoc{Ref: ref, Kind: "plan", Status: status, Title: ref, Edges: edges}
}

// covers, defers and requires build one edge from a "WL-SPEC-1#sec-1" target.
func covers(target string) designdoc.EdgeMeta   { return edge("covers", target) }
func requires(target string) designdoc.EdgeMeta { return edge("requires", target) }
func defers(target, owner string) designdoc.EdgeMeta {
	e := edge("defers", target)
	e.Owner = owner
	return e
}

func edge(rel, target string) designdoc.EdgeMeta {
	base, anchor := designdoc.SplitFragment(target)
	return designdoc.EdgeMeta{Rel: rel, Target: base, TargetAnchor: anchor}
}

// checkSection asserts one Section() call over an index of WL-SPEC-1 and the
// given plans: outcome, the covering-plan list (nil compares equal to an empty
// want slice), and the deferred-to owner.
func checkSection(t *testing.T, plans []designdoc.CorpusDoc,
	wantOutcome designdoc.PlanningOutcome, want []designdoc.CoveringPlan, wantOwner string) {
	t.Helper()
	docs := append([]designdoc.CorpusDoc{{Ref: "WL-SPEC-1", Kind: "spec", Status: "accepted"}}, plans...)
	outcome, covering, owner := designdoc.NewPlanIndex(docs).Section("WL-SPEC-1", "sec-1")
	if outcome != wantOutcome {
		t.Errorf("outcome = %q, want %q", outcome, wantOutcome)
	}
	if !(len(covering) == 0 && len(want) == 0) && !reflect.DeepEqual(covering, want) {
		t.Errorf("covering = %+v, want %+v", covering, want)
	}
	if owner != wantOwner {
		t.Errorf("owner = %q, want %q", owner, wantOwner)
	}
}

func TestSectionFull_DirectClaim(t *testing.T) {
	checkSection(t, []designdoc.CorpusDoc{plan("WL-PLAN-1", "accepted", covers("WL-SPEC-1#sec-1"))},
		designdoc.Planned, []designdoc.CoveringPlan{{Ref: "WL-PLAN-1", Status: "accepted"}}, "")
}

// A superseded plan discharges exactly like an accepted one (WL-REQ-186,
// amended: "not draft" is the discharging set, not "accepted" alone).
func TestSectionSuperseded_DischargesFull(t *testing.T) {
	checkSection(t, []designdoc.CorpusDoc{plan("WL-PLAN-1", "superseded", covers("WL-SPEC-1#sec-1"))},
		designdoc.Planned, []designdoc.CoveringPlan{{Ref: "WL-PLAN-1", Status: "superseded"}}, "")
}

// A executed plan discharges like a superseded one.
func TestSectionSpent_DischargesFull(t *testing.T) {
	checkSection(t, []designdoc.CorpusDoc{plan("WL-PLAN-1", "executed", covers("WL-SPEC-1#sec-1"))},
		designdoc.Planned, []designdoc.CoveringPlan{{Ref: "WL-PLAN-1", Status: "executed"}}, "")
}

func TestSectionUnplanned_EmptyCorpus(t *testing.T) {
	checkSection(t, nil, designdoc.Unplanned, nil, "")
}

// covers: NO-SPEC contributes to nothing and is never a gap (WL-REQ-198): an
// unrelated section stays unplanned in a corpus that has one.
func TestSectionUnplanned_NoSpecPlanContributesNothing(t *testing.T) {
	checkSection(t, []designdoc.CorpusDoc{plan("WL-PLAN-1", "accepted", covers("NO-SPEC"))},
		designdoc.Unplanned, nil, "")
}

// A draft plan does not discharge: the section is plan-draft, and the plan
// appears in the covering list (WL-REQ-187).
func TestSectionPlanDraft_OnlyDraftCovers(t *testing.T) {
	checkSection(t, []designdoc.CorpusDoc{plan("WL-PLAN-1", "draft", covers("WL-SPEC-1#sec-1"))},
		designdoc.PlanDraft, []designdoc.CoveringPlan{{Ref: "WL-PLAN-1", Status: "draft"}}, "")
}

// A section covered by more than one plan is planned only once every
// covering plan is accepted (WL-REQ-187).
func TestSectionPlanDraft_AcceptedBesideDraft(t *testing.T) {
	checkSection(t, []designdoc.CorpusDoc{
		plan("WL-PLAN-1", "accepted", covers("WL-SPEC-1#sec-1")),
		plan("WL-PLAN-2", "draft", covers("WL-SPEC-1#sec-1")),
	}, designdoc.PlanDraft, []designdoc.CoveringPlan{
		{Ref: "WL-PLAN-1", Status: "accepted"},
		{Ref: "WL-PLAN-2", Status: "draft"},
	}, "")
}

// Overlap is legal: two accepted plans on one section plan it.
func TestSectionOverlapIsLegal(t *testing.T) {
	checkSection(t, []designdoc.CorpusDoc{
		plan("WL-PLAN-1", "accepted", covers("WL-SPEC-1#sec-1")),
		plan("WL-PLAN-2", "superseded", covers("WL-SPEC-1#sec-1")),
	}, designdoc.Planned, []designdoc.CoveringPlan{
		{Ref: "WL-PLAN-1", Status: "accepted"},
		{Ref: "WL-PLAN-2", Status: "superseded"},
	}, "")
}

// A whole-document covers (no #sec-N fragment) contributes to nothing: the
// section it would have named stays unplanned.
func TestSectionWholeDocumentCoversContributesNothing(t *testing.T) {
	checkSection(t, []designdoc.CorpusDoc{plan("WL-PLAN-1", "accepted", covers("WL-SPEC-1"))},
		designdoc.Unplanned, nil, "")
}

// A plan claiming the same section twice reports once in the covering list.
func TestSectionDuplicateClaimDeduplicates(t *testing.T) {
	checkSection(t, []designdoc.CorpusDoc{
		plan("WL-PLAN-1", "accepted", covers("WL-SPEC-1#sec-1"), covers("WL-SPEC-1#sec-1")),
	}, designdoc.Planned, []designdoc.CoveringPlan{{Ref: "WL-PLAN-1", Status: "accepted"}}, "")
}

// NewPlanIndex ignores non-plan documents entirely, even one carrying a
// covers edge: only Kind == "plan" is walked for claims.
func TestNewPlanIndexIgnoresNonPlanDocs(t *testing.T) {
	checkSection(t, []designdoc.CorpusDoc{
		{Ref: "WL-SPEC-2", Kind: "spec", Status: "accepted", Edges: []designdoc.EdgeMeta{covers("WL-SPEC-1#sec-1")}},
	}, designdoc.Unplanned, nil, "")
}

// The covering list keeps the corpus's order, which the backbone lists by
// number. Sorting the refs as text would put WL-PLAN-10 before WL-PLAN-9.
func TestSectionCoveringInCorpusOrder(t *testing.T) {
	checkSection(t, []designdoc.CorpusDoc{
		plan("WL-PLAN-9", "accepted", covers("WL-SPEC-1#sec-1")),
		plan("WL-PLAN-10", "accepted", covers("WL-SPEC-1#sec-1")),
	}, designdoc.Planned, []designdoc.CoveringPlan{
		{Ref: "WL-PLAN-9", Status: "accepted"},
		{Ref: "WL-PLAN-10", Status: "accepted"},
	}, "")
}

// A covers target is reported when it names a section of something that is no
// spec in the corpus: a missing spec, a plan, or an unresolved reference. An
// edge that names no section claims nothing, so it is never reported.
func TestUnresolvedTargets(t *testing.T) {
	ix := designdoc.NewPlanIndex([]designdoc.CorpusDoc{
		{Ref: "WL-SPEC-1", Kind: "spec", Status: "accepted"},
		plan("WL-PLAN-9", "accepted",
			covers("WL-SPEC-1#sec-1"),
			covers("WL-SPEC-404#sec-1"), covers("WL-SPEC-404#sec-2"),
			covers("NO-SPEC"),
			designdoc.EdgeMeta{Rel: "covers"}, // a rule no spec arranges
		),
		plan("WL-PLAN-10", "accepted", covers("WL-ADR-36#sec-2"), covers("WL-PLAN-9#sec-1")),
	})
	want := []string{
		"WL-PLAN-9 covers WL-SPEC-404",
		"WL-PLAN-10 covers WL-ADR-36",
		"WL-PLAN-10 covers WL-PLAN-9",
	}
	if got := ix.UnresolvedTargets(); !reflect.DeepEqual(got, want) {
		t.Errorf("UnresolvedTargets() = %q, want %q", got, want)
	}
}

// A plan may defer a section it does not cover at all — `covers` and
// `defers` are independent edges (WL-RULE-202) — and an accepted
// plan's deferral alone reports the section deferred, with its owner, and no
// covering plan (a defers claim is not a covers claim, so it never appears in
// the covering list).
func TestSectionDeferred_NoCoveringPlan(t *testing.T) {
	checkSection(t, []designdoc.CorpusDoc{plan("WL-PLAN-1", "accepted", defers("WL-SPEC-1#sec-1", "WL-SPEC-6"))},
		designdoc.Deferred, nil, "WL-SPEC-6")
}

// A superseded plan's deferral still discharges the "not draft" eligibility
// test (WL-REQ-186's "not `draft`" discharging set applies to defers exactly as
// it does to covers), the same as TestSectionSuperseded_DischargesFull.
func TestSectionDeferred_SupersededPlanStillDefers(t *testing.T) {
	checkSection(t, []designdoc.CorpusDoc{plan("WL-PLAN-1", "superseded", defers("WL-SPEC-1#sec-1", "WL-SPEC-6"))},
		designdoc.Deferred, nil, "WL-SPEC-6")
}

// A draft plan's deferral binds nothing (WL-REQ-186's "a draft plan has not yet
// undertaken work" applies to defers too, per WL-290's brief: the same
// eligibility rule as covers, not a separate one for defers), so the section
// stays unplanned.
func TestSectionUnplanned_DraftDefersDoesNotDefer(t *testing.T) {
	checkSection(t, []designdoc.CorpusDoc{plan("WL-PLAN-1", "draft", defers("WL-SPEC-1#sec-1", "WL-SPEC-6"))},
		designdoc.Unplanned, nil, "")
}

// Two plans deferring the same section to two different owners report both,
// sorted and comma-joined — the same join spelling
// internal/store/docs.go's NeedsPlanning uses for `string_agg`.
func TestSectionDeferred_MultipleOwnersSortedAndJoined(t *testing.T) {
	checkSection(t, []designdoc.CorpusDoc{
		plan("WL-PLAN-1", "accepted", defers("WL-SPEC-1#sec-1", "WL-SPEC-6")),
		plan("WL-PLAN-2", "accepted", defers("WL-SPEC-1#sec-1", "WL-SPEC-5")),
	}, designdoc.Deferred, nil, "WL-SPEC-5,WL-SPEC-6")
}

// The same owner named by two plans reports once, the same dedup
// NeedsPlanning's `DISTINCT` gives the store-side answer.
func TestSectionDeferred_DuplicateOwnerDeduplicates(t *testing.T) {
	checkSection(t, []designdoc.CorpusDoc{
		plan("WL-PLAN-1", "accepted", defers("WL-SPEC-1#sec-1", "WL-SPEC-6")),
		plan("WL-PLAN-2", "superseded", defers("WL-SPEC-1#sec-1", "WL-SPEC-6")),
	}, designdoc.Deferred, nil, "WL-SPEC-6")
}
