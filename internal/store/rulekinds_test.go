package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/ns"
)

// setRuleKind sets rule number n of project P1 to kind.
func setRuleKind(t *testing.T, s *Store, n int64, kind string) {
	t.Helper()
	id := ruleID(t, s, "P1", n)
	if err := s.Tx(context.Background(), func(tx *sql.Tx) error {
		return SetRuleMeta(tx, id, model.RuleMetaInput{Kind: &kind}, txEventID(t, tx))
	}); err != nil {
		t.Fatalf("set rule %d kind %s: %v", n, kind, err)
	}
}

// TestRuleKindSetsRefInfix: a rule is minted a requirement and prints as
// WL-REQ-<n>; set to userstory it prints as WL-US-<n>, set to another kind as
// WL-RULE-<n>, and an unknown kind is refused (WL-REQ-1642).
func TestRuleKindSetsRefInfix(t *testing.T) {
	s := openDocStore(t)
	ctx := context.Background()
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	c, err := s.GetRule(ctx, "P1", 1)
	if err != nil {
		t.Fatal(err)
	}
	if c.Kind != "requirement" || c.Ref != "P1-REQ-1" {
		t.Errorf("minted rule = %s %s, want requirement P1-REQ-1", c.Kind, c.Ref)
	}
	setRuleKind(t, s, 1, "invariant")
	if c, _ = s.GetRule(ctx, "P1", 1); c.Kind != "invariant" || c.Ref != "P1-RULE-1" {
		t.Errorf("after set = %s %s, want invariant P1-RULE-1", c.Kind, c.Ref)
	}
	setRuleKind(t, s, 3, "userstory")
	if c, _ = s.GetRule(ctx, "P1", 3); c.Kind != "userstory" || c.Ref != "P1-US-3" {
		t.Errorf("after set = %s %s, want userstory P1-US-3", c.Kind, c.Ref)
	}
	list, err := s.ListRules(ctx, RuleFilter{Project: "p1"})
	if err != nil {
		t.Fatal(err)
	}
	if list[0].Ref != "P1-RULE-1" || list[1].Ref != "P1-REQ-2" || list[2].Ref != "P1-US-3" {
		t.Errorf("list refs = %s %s %s, want P1-RULE-1 P1-REQ-2 P1-US-3", list[0].Ref, list[1].Ref, list[2].Ref)
	}
	for _, bad := range []string{"obligation", "capability"} {
		err := s.Tx(ctx, func(tx *sql.Tx) error {
			return SetRuleMeta(tx, ruleID(t, s, "P1", 1), model.RuleMetaInput{Kind: &bad}, txEventID(t, tx))
		})
		if !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), "userstory") {
			t.Errorf("kind %s: %v, want ErrInvalidInput listing the kinds", bad, err)
		}
	}
}

// TestRuleRefSQLMatchesFormat: a ref built in a query is the one
// designdoc.FormatRuleRef prints, for every kind the table holds.
func TestRuleRefSQLMatchesFormat(t *testing.T) {
	s := openDocStore(t)
	for _, kind := range ns.Schemes["RuleKind"] {
		var got string
		if err := s.db.QueryRow(`SELECT `+ruleRefSQL("p", "r")+`
			FROM (VALUES ('WL')) p (key), (VALUES ($1::text, 7)) r (kind, number)`, kind).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if want := designdoc.FormatRuleRef("WL", 7, kind); got != want {
			t.Errorf("%s: %s, want %s", kind, got, want)
		}
	}
}

// TestCoversStoresOnlyRequirements: a section or whole-document covers entry
// resolves to the requirements in its scope and skips invariants and
// informative rules; a section holding none stores no edge; a direct ref to
// an invariant is refused, naming its kind (WL-REQ-203).
func TestCoversStoresOnlyRequirements(t *testing.T) {
	s := openDocStore(t)
	// ruleDocV1: sec-1 is rule 1, sec-1.1 rule 2, sec-2 rule 3.
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	setRuleKind(t, s, 2, "invariant")
	setRuleKind(t, s, 3, "informative")

	section := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "plan", Slug: "section", CreatedBy: "stig",
		Body: coversPlanBody("P1-SPEC-1#sec-1")})
	if got := coveredRuleNumbers(t, s, section.ID); !slices.Equal(got, []int64{1}) {
		t.Errorf("mixed section covers %v, want [1]", got)
	}
	whole := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "plan", Slug: "whole", CreatedBy: "stig",
		Body: coversPlanBody("P1-SPEC-1")})
	if got := coveredRuleNumbers(t, s, whole.ID); !slices.Equal(got, []int64{1}) {
		t.Errorf("whole document covers %v, want [1]", got)
	}
	info := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "plan", Slug: "info", CreatedBy: "stig",
		Body: coversPlanBody("P1-SPEC-1#sec-2")})
	if got, ext := coveredRuleNumbers(t, s, info.ID), externalCovers(t, s, info.ID); len(got) != 0 || len(ext) != 0 {
		t.Errorf("informative section covers %v, external %v; want neither", got, ext)
	}
	_, err := createDoc(t, s, DocInput{Project: "p1", Kind: "plan", Slug: "direct", CreatedBy: "stig",
		Body: coversPlanBody("P1-REQ-2")})
	if !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), "invariant") {
		t.Errorf("direct ref to an invariant: %v, want ErrInvalidInput naming invariant", err)
	}
	setRuleKind(t, s, 3, "userstory")
	_, err = createDoc(t, s, DocInput{Project: "p1", Kind: "plan", Slug: "direct-us", CreatedBy: "stig",
		Body: coversPlanBody("P1-US-3")})
	if !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), "P1-US-3 is a user story rule") {
		t.Errorf("direct ref to a user story: %v, want ErrInvalidInput naming it a user story", err)
	}
}

// TestCatalogueIsCoveredLikeARequirement: a catalogue prints with the REQ
// infix and a plan covers it; a definition or principle prints with RULE and
// is refused as a direct covers target (WL-REQ-165).
func TestCatalogueIsCoveredLikeARequirement(t *testing.T) {
	s := openDocStore(t)
	ctx := context.Background()
	// ruleDocV1: sec-1 is rule 1, sec-1.1 rule 2, sec-2 rule 3.
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	setRuleKind(t, s, 1, "catalogue")
	setRuleKind(t, s, 2, "definition")
	setRuleKind(t, s, 3, "principle")
	for n, want := range map[int64]string{1: "P1-REQ-1", 2: "P1-RULE-2", 3: "P1-RULE-3"} {
		if c, err := s.GetRule(ctx, "P1", n); err != nil || c.Ref != want {
			t.Errorf("rule %d ref = %q (%v), want %s", n, c.Ref, err, want)
		}
	}
	whole := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "plan", Slug: "whole", CreatedBy: "stig",
		Body: coversPlanBody("P1-SPEC-1")})
	if got := coveredRuleNumbers(t, s, whole.ID); !slices.Equal(got, []int64{1}) {
		t.Errorf("whole document covers %v, want [1]", got)
	}
	direct := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "plan", Slug: "direct", CreatedBy: "stig",
		Body: coversPlanBody("P1-RULE-1")})
	if got := coveredRuleNumbers(t, s, direct.ID); !slices.Equal(got, []int64{1}) {
		t.Errorf("direct catalogue covers %v, want [1]", got)
	}
	for _, ref := range []string{"P1-RULE-2", "P1-RULE-3"} {
		_, err := createDoc(t, s, DocInput{Project: "p1", Kind: "plan", Slug: "d" + ref[len(ref)-1:], CreatedBy: "stig",
			Body: coversPlanBody(ref)})
		if !errors.Is(err, ErrInvalidInput) {
			t.Errorf("direct ref to %s: %v, want ErrInvalidInput", ref, err)
		}
	}
}

// TestNeedsPlanningReportsOnlyRequirements: a section whose rule is not a
// requirement is never a planning gap (WL-REQ-187).
func TestNeedsPlanningReportsOnlyRequirements(t *testing.T) {
	s := openDocStore(t)
	mustAcceptedSpec(t, s, "025-x") // sec-1, sec-2, sec-2.1: rules 1 to 3
	setRuleKind(t, s, 2, "invariant")
	setRuleKind(t, s, 3, "informative")
	_, gaps := needsPlanningSlugs(t, s, "p1")
	if len(gaps) != 1 || gaps[0].Sections != 1 || !slices.Equal(gapAnchors(gaps[0]), []string{"sec-1(unplanned)"}) {
		t.Errorf("gaps = %+v, want only sec-1 of one requirement", gaps)
	}
}

// TestAcceptedInvariantGovernsEveryTask: a task's governing rules are its
// links plus its project's accepted invariants, derived on read and never
// stored (WL-REQ-165). A draft invariant governs nothing.
func TestAcceptedInvariantGovernsEveryTask(t *testing.T) {
	s := openDocStore(t)
	mustAcceptedSpec(t, s, "025-x")                                                                               // accepted rules 1 to 3
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "draft", Body: ruleDocV1, CreatedBy: "stig"}) // draft rules 4 to 6
	setRuleKind(t, s, 2, "invariant")
	setRuleKind(t, s, 5, "invariant")
	task := createTask(t, s, time.Now(), TaskInput{ProjectID: "p1", Title: "a task", Body: "b", Priority: "medium", Kind: "bug", CreatedBy: "stig"})

	list, err := s.GovernedBy(t.Context(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Rule != "P1-RULE-2" || list[0].Source != "invariant" {
		t.Errorf("GovernedBy = %+v, want the accepted invariant P1-RULE-2 only", list)
	}
	if got := governingNumbers(t, s, task.ID); len(got) != 0 {
		t.Errorf("stored links = %v, want none: invariant governance is derived", got)
	}
}
