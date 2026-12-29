package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func ruleID(t *testing.T, s *Store, key string, number int64) int64 {
	t.Helper()
	var id int64
	if err := s.Tx(context.Background(), func(tx *sql.Tx) error {
		var err error
		id, err = RuleIDByRef(tx, key, number)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

// TestLinkRules: a manual edge appears on both rules' details, a repeat
// is ErrEdgeExists, a self edge and an unknown type are ErrInvalidInput,
// unlinking an absent edge is ErrNotFound (S12).
func TestLinkRules(t *testing.T) {
	s := openDocStore(t)
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	a, b := ruleID(t, s, "P1", 1), ruleID(t, s, "P1", 3)
	ctx := context.Background()
	link := func(from, to int64, typ string) error {
		return s.Tx(ctx, func(tx *sql.Tx) error { return LinkRules(tx, from, to, typ, txEventID(t, tx)) })
	}
	if err := link(a, b, "refines"); err != nil {
		t.Fatal(err)
	}
	if err := link(a, b, "refines"); !errors.Is(err, ErrEdgeExists) {
		t.Errorf("repeat link: got %v, want ErrEdgeExists", err)
	}
	if err := link(a, a, "refines"); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("self link: got %v, want ErrInvalidInput", err)
	}
	if err := link(a, b, "bogus"); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("unknown type: got %v, want ErrInvalidInput", err)
	}
	from, err := s.GetRule(ctx, "P1", 1)
	if err != nil {
		t.Fatal(err)
	}
	to, err := s.GetRule(ctx, "P1", 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(from.Edges) != 1 || from.Edges[0].Type != "refines" || from.Edges[0].To != "P1-REQ-3" || from.Edges[0].Source != "manual" || from.Edges[0].ToHeading != "Two" {
		t.Errorf("from side: %+v", from.Edges)
	}
	if len(to.Edges) != 1 || to.Edges[0].From != "P1-REQ-1" || to.Edges[0].FromHeading != "One" {
		t.Errorf("to side: %+v", to.Edges)
	}
	if err := s.Tx(ctx, func(tx *sql.Tx) error { return UnlinkRules(tx, a, b, "refines", txEventID(t, tx)) }); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *sql.Tx) error { return UnlinkRules(tx, a, b, "refines", txEventID(t, tx)) }); !errors.Is(err, ErrNotFound) {
		t.Errorf("unlink absent: got %v, want ErrNotFound", err)
	}
}

// TestDocRuleEdges: one read gives every rule of a document the edges
// GetRule gives it, an edge to a rule of another document included.
func TestDocRuleEdges(t *testing.T) {
	s := openDocStore(t)
	d := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "u", Body: "---\nstatus: draft\n---\n# U\n\n## 1. Uno {#sec-1}\n\nX.\n", CreatedBy: "stig"})
	a, b, c := ruleID(t, s, "P1", 1), ruleID(t, s, "P1", 3), ruleID(t, s, "P1", 4)
	ctx := context.Background()
	for _, l := range []struct {
		from, to int64
		typ      string
	}{{a, b, "refines"}, {b, c, "specDependsOn"}, {c, a, "references"}} {
		if err := s.Tx(ctx, func(tx *sql.Tx) error { return LinkRules(tx, l.from, l.to, l.typ, txEventID(t, tx)) }); err != nil {
			t.Fatalf("link %s: %v", l.typ, err)
		}
	}
	got, err := s.DocRuleEdges(ctx, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	sorted := func(es []model.RuleEdge) []model.RuleEdge {
		es = slices.Clone(es)
		slices.SortFunc(es, func(x, y model.RuleEdge) int {
			return strings.Compare(x.Type+x.From+x.To, y.Type+y.From+y.To)
		})
		return es
	}
	for _, n := range []int64{1, 2, 3} {
		r, err := s.GetRule(ctx, "P1", n)
		if err != nil {
			t.Fatal(err)
		}
		if want, have := sorted(r.Edges), sorted(got[r.Ref]); !reflect.DeepEqual(want, have) && len(want)+len(have) > 0 {
			t.Errorf("%s: DocRuleEdges = %+v, GetRule = %+v", r.Ref, have, want)
		}
	}
	if len(got["P1-REQ-1"]) != 2 || len(got["P1-REQ-3"]) != 2 {
		t.Errorf("edges = %+v; want two on each linked rule", got)
	}
}

// TestConflictsWithOncePerPair: conflictsWith is symmetric and stored once
// per pair, so linking the reverse is ErrEdgeExists and unlinking either
// direction removes the one row (WL-REQ-1288).
func TestConflictsWithOncePerPair(t *testing.T) {
	s := openDocStore(t)
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	a, b := ruleID(t, s, "P1", 1), ruleID(t, s, "P1", 3)
	ctx := context.Background()
	tx := func(f func(tx *sql.Tx) error) error { return s.Tx(ctx, f) }
	if err := tx(func(tx *sql.Tx) error { return LinkRules(tx, a, b, "conflictsWith", txEventID(t, tx)) }); err != nil {
		t.Fatal(err)
	}
	if err := tx(func(tx *sql.Tx) error { return LinkRules(tx, b, a, "conflictsWith", txEventID(t, tx)) }); !errors.Is(err, ErrEdgeExists) {
		t.Fatalf("link B->A after A->B: got %v, want ErrEdgeExists", err)
	}
	if err := tx(func(tx *sql.Tx) error { return UnlinkRules(tx, b, a, "conflictsWith", txEventID(t, tx)) }); err != nil {
		t.Fatalf("unlink B->A: %v", err)
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM rule_edges WHERE type = 'conflictsWith'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("conflictsWith rows after unlink = %d, want 0", n)
	}
}

// TestLinkRulesLineage: LinkRules accepts wasDerivedFrom as an ordinary
// manual edge, listed on the rule detail like any other, and refuses
// supersedes, naming lode rule supersede as its one writer (S22, R4).
func TestLinkRulesLineage(t *testing.T) {
	s := openDocStore(t)
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	a, b := ruleID(t, s, "P1", 1), ruleID(t, s, "P1", 3)
	ctx := context.Background()
	link := func(from, to int64, typ string) error {
		return s.Tx(ctx, func(tx *sql.Tx) error { return LinkRules(tx, from, to, typ, txEventID(t, tx)) })
	}
	if err := link(b, a, "wasDerivedFrom"); err != nil {
		t.Fatal(err)
	}
	from, err := s.GetRule(ctx, "P1", 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(from.Edges) != 1 || from.Edges[0].Type != "wasDerivedFrom" || from.Edges[0].To != "P1-REQ-1" || from.Edges[0].Source != "manual" {
		t.Errorf("wasDerivedFrom edge: %+v", from.Edges)
	}
	err = link(a, b, "supersedes")
	if !errors.Is(err, ErrInvalidInput) {
		t.Errorf("supersedes via link: got %v, want ErrInvalidInput", err)
	}
	if err == nil || !strings.Contains(err.Error(), "lode rule supersede") {
		t.Errorf("supersedes via link: error %v does not name lode rule supersede", err)
	}
	if err := link(a, b, "supersededBy"); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("supersededBy via link: got %v, want ErrInvalidInput (an inverse is never stored)", err)
	}
}

// TestLinkRulesAmends: amends is a manual edge from the amending rule to the
// amended one, listed on both details and removed by UnlinkRules
// (WL-REQ-165). amendedBy is an inverse and is never stored.
func TestLinkRulesAmends(t *testing.T) {
	s := openDocStore(t)
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	a, b := ruleID(t, s, "P1", 3), ruleID(t, s, "P1", 1)
	ctx := context.Background()
	if err := s.Tx(ctx, func(tx *sql.Tx) error { return LinkRules(tx, a, b, "amends", txEventID(t, tx)) }); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *sql.Tx) error { return LinkRules(tx, b, a, "amendedBy", txEventID(t, tx)) }); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("amendedBy via link: got %v, want ErrInvalidInput", err)
	}
	amended, err := s.GetRule(ctx, "P1", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(amended.Edges) != 1 || amended.Edges[0].Type != "amends" || amended.Edges[0].From != "P1-REQ-3" || amended.Edges[0].Source != "manual" {
		t.Errorf("amended side: %+v", amended.Edges)
	}
	if err := s.Tx(ctx, func(tx *sql.Tx) error { return UnlinkRules(tx, a, b, "amends", txEventID(t, tx)) }); err != nil {
		t.Fatal(err)
	}
	if amended, err = s.GetRule(ctx, "P1", 1); err != nil {
		t.Fatal(err)
	}
	if len(amended.Edges) != 0 {
		t.Errorf("after unlink: %+v", amended.Edges)
	}
}

// TestLinkRulesSpecDependsOn: specDependsOn is a manual edge from the
// dependent rule to the one it depends on. needs is refused, naming it, and a
// legacy needs row still unlinks (WL-REQ-1901). Every inferred inverse is
// refused, naming the declared term (WL-REQ-1288).
func TestLinkRulesSpecDependsOn(t *testing.T) {
	s := openDocStore(t)
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	a, b := ruleID(t, s, "P1", 3), ruleID(t, s, "P1", 1)
	ctx := context.Background()
	link := func(from, to int64, typ string) error {
		return s.Tx(ctx, func(tx *sql.Tx) error { return LinkRules(tx, from, to, typ, txEventID(t, tx)) })
	}
	if err := link(a, b, "specDependsOn"); err != nil {
		t.Fatal(err)
	}
	if err := link(b, a, "needs"); !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), "specDependsOn") {
		t.Errorf("needs via link: %v, want ErrInvalidInput naming specDependsOn", err)
	}
	needed, err := s.GetRule(ctx, "P1", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(needed.Edges) != 1 || needed.Edges[0].Type != "specDependsOn" || needed.Edges[0].From != "P1-REQ-3" {
		t.Errorf("needed side: %+v", needed.Edges)
	}
	for inverse, declared := range map[string]string{
		"neededBy": "specDependsOn", "specDependencyOf": "specDependsOn", "refinedBy": "refines", "referencedBy": "references",
		"supersededBy": "supersedes", "amendedBy": "amends",
	} {
		err := link(b, a, inverse)
		if !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), "write "+declared+" ") {
			t.Errorf("%s via link: %v, want ErrInvalidInput naming %s", inverse, err, declared)
		}
	}
	unlink := func(typ string) error {
		return s.Tx(ctx, func(tx *sql.Tx) error { return UnlinkRules(tx, a, b, typ, txEventID(t, tx)) })
	}
	makeLegacyNeeds(t, s)
	if err := unlink("needs"); err != nil {
		t.Errorf("unlink a needs row: %v", err)
	}
	if err := unlink("needs"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second unlink: %v, want ErrNotFound", err)
	}
}

// TestUnlinkRulesRefactor: UnlinkRules refuses to remove a refactor edge,
// beside the existing refusal for a derived one (S22, R4).
func TestUnlinkRulesRefactor(t *testing.T) {
	s := openDocStore(t)
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	a, b := ruleID(t, s, "P1", 1), ruleID(t, s, "P1", 3)
	ctx := context.Background()
	if err := s.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO rule_edges (from_rule, to_rule, type, source) VALUES ($1, $2, 'supersedes', 'refactor')`, a, b)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *sql.Tx) error { return UnlinkRules(tx, a, b, "supersedes", txEventID(t, tx)) }); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("unlink refactor: got %v, want ErrInvalidInput", err)
	}
}

// TestUnlinkRulesDerived: UnlinkRules refuses a derived edge with
// ErrInvalidInput rather than reporting ErrNotFound or deleting it.
func TestUnlinkRulesDerived(t *testing.T) {
	s := openDocStore(t)
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	a, b := ruleID(t, s, "P1", 1), ruleID(t, s, "P1", 3)
	ctx := context.Background()
	if err := s.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO inline_refs (from_kind, from_id, field, from_version, to_kind, to_id, lines, source)
			VALUES ('rule', $1::bigint::text, 'body', 1, 'rule', $2::bigint::text, '{1}', 'derived')`, a, b)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *sql.Tx) error { return UnlinkRules(tx, a, b, "references", txEventID(t, tx)) }); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("unlink derived: got %v, want ErrInvalidInput", err)
	}
}

// TestDerivedReferences: a rule naming another rule by ref or by
// document section gets a derived references edge; the set is replaced on
// the next version; a manual references edge survives the rewrite; refs to
// itself, to a whole document, or to nothing yield no edge (S26).
func TestDerivedReferences(t *testing.T) {
	s := openDocStore(t)
	// P1-REQ-1..3 from ruleDocV1 (sec-1, sec-1.1, sec-2), doc P1-SPEC-1.
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	body := "---\nstatus: draft\n---\n# U\n\n## 1. Uno {#sec-1}\n\nSee P1-REQ-1, P1-SPEC-1#sec-2, P1-SPEC-1 (whole), P1-REQ-999, P1-REQ-4 (itself), P1-SPEC-99#sec-1 (no such doc), and P1-SPEC-1#sec-9 (no such rule at that anchor).\n"
	u := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "u", Body: body, CreatedBy: "stig"})
	ctx := context.Background()
	got, err := s.GetRule(ctx, "P1", 4)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"P1-REQ-1": true, "P1-REQ-3": true}
	if len(got.Edges) != 2 {
		t.Fatalf("edges: %+v", got.Edges)
	}
	for _, e := range got.Edges {
		if e.Type != "references" || e.Source != "derived" || e.From != "P1-REQ-4" || !want[e.To] {
			t.Errorf("unexpected edge %+v", e)
		}
	}

	// A manual references edge to P1-REQ-2, then a rewrite that drops P1-REQ-1
	// and cites P1-REQ-2 itself: the derived write now collides with the
	// manual row on (from, to, type), so ON CONFLICT DO NOTHING must fire and
	// leave the manual row's source alone rather than erroring the write.
	self, two := ruleID(t, s, "P1", 4), ruleID(t, s, "P1", 2)
	if err := s.Tx(ctx, func(tx *sql.Tx) error { return LinkRules(tx, self, two, "references", txEventID(t, tx)) }); err != nil {
		t.Fatal(err)
	}
	if _, err := updateDocBody(t, s, u.ID, "---\nstatus: draft\n---\n# U\n\n## 1. Uno {#sec-1}\n\nSee P1-SPEC-1#sec-2 and P1-REQ-2.\n"); err != nil {
		t.Fatal(err)
	}
	got, err = s.GetRule(ctx, "P1", 4)
	if err != nil {
		t.Fatal(err)
	}
	sources := map[string]string{}
	for _, e := range got.Edges {
		sources[e.To] = e.Source
	}
	if len(sources) != 2 || sources["P1-REQ-3"] != "derived" || sources["P1-REQ-2"] != "manual" {
		t.Errorf("after rewrite: %+v", got.Edges)
	}
}

// TestDerivedReferencesSameDocument: a section citing another section of
// its own document derives the edge too. deriveInlineRefs must run only
// after every doc_rules row for the write is in place, or the anchor it
// resolves through is empty (forward ref) or not yet rewritten (backward
// ref) and the edge is silently dropped (S26).
func TestDerivedReferencesSameDocument(t *testing.T) {
	s := openDocStore(t)
	// sec-1 cites sec-2 (forward) and sec-2 cites sec-1 (backward), both
	// within doc P1-SPEC-1 itself.
	body := "---\nstatus: draft\n---\n# T\n\n## 1. One {#sec-1}\n\nSee P1-SPEC-1#sec-2.\n\n## 2. Two {#sec-2}\n\nSee P1-SPEC-1#sec-1.\n"
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: body, CreatedBy: "stig"})
	ctx := context.Background()
	// Each rule sits at both ends of the pair: its own outgoing reference,
	// and the other rule's incoming one (ruleEdgesSQL matches either
	// side), so each side lists both edges.
	one, err := s.GetRule(ctx, "P1", 1)
	if err != nil {
		t.Fatal(err)
	}
	hasEdge := func(edges []model.RuleEdge, from, to string) bool {
		for _, e := range edges {
			if e.Type == "references" && e.Source == "derived" && e.From == from && e.To == to {
				return true
			}
		}
		return false
	}
	if len(one.Edges) != 2 || !hasEdge(one.Edges, "P1-REQ-1", "P1-REQ-2") {
		t.Errorf("sec-1 edges: %+v", one.Edges)
	}
	two, err := s.GetRule(ctx, "P1", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(two.Edges) != 2 || !hasEdge(two.Edges, "P1-REQ-2", "P1-REQ-1") {
		t.Errorf("sec-2 edges: %+v", two.Edges)
	}
}

// TestDerivedReferencesSkipPlanArrangement: a section ref naming a plan's
// anchor derives no edge. The plan's doc_rules rows borrow the spec's
// rules, and resolving through them would point the reference at a rule
// the text never named (final review M5, increment 3).
func TestDerivedReferencesSkipPlanArrangement(t *testing.T) {
	s := openDocStore(t)
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	// P1-PLAN-1 arranges P1-REQ-1 at sec-1, borrowed from the spec.
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "plan", Slug: "pl", Body: governedPlanBody, CreatedBy: "stig"})
	body := "---\nstatus: draft\n---\n# U\n\n## 1. Uno {#sec-1}\n\nSee P1-PLAN-1#sec-1.\n"
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "u", Body: body, CreatedBy: "stig"})
	got, err := s.GetRule(context.Background(), "P1", 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Edges) != 0 {
		t.Errorf("edges through a plan's borrowed arrangement: %+v", got.Edges)
	}
}

// TestLinkRulesBuildDependsOn: a buildDependsOn edge links and unlinks, one
// that closes a cycle is ErrCycle, its inverse is refused, and it stays
// outside the context closure (WL-REQ-1901).
func TestLinkRulesBuildDependsOn(t *testing.T) {
	s := openDocStore(t)
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	a, b, c := ruleID(t, s, "P1", 1), ruleID(t, s, "P1", 3), ruleID(t, s, "P1", 2)
	ctx := context.Background()
	link := func(from, to int64, typ string) error {
		return s.Tx(ctx, func(tx *sql.Tx) error { return LinkRules(tx, from, to, typ, txEventID(t, tx)) })
	}
	for _, l := range [][2]int64{{a, b}, {b, c}} {
		if err := link(l[0], l[1], "buildDependsOn"); err != nil {
			t.Fatal(err)
		}
	}
	for _, l := range [][2]int64{{b, a}, {c, a}} {
		if err := link(l[0], l[1], "buildDependsOn"); !errors.Is(err, ErrCycle) {
			t.Errorf("cycle %v: got %v, want ErrCycle", l, err)
		}
	}
	if err := link(c, a, "buildDependedOnBy"); !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), "write buildDependsOn") {
		t.Errorf("inverse: got %v", err)
	}
	cl, err := s.RuleClosure(ctx, "P1", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(cl.Members) != 1 {
		t.Errorf("closure members = %+v, want the rule alone", cl.Members)
	}
	if err := s.Tx(ctx, func(tx *sql.Tx) error { return UnlinkRules(tx, a, b, "buildDependsOn", txEventID(t, tx)) }); err != nil {
		t.Fatal(err)
	}
	r, err := s.GetRule(ctx, "P1", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Edges) != 0 {
		t.Errorf("edges after unlink: %+v", r.Edges)
	}
}

// TestRuleSpecDependsOnMigration: the down refuses while a specDependsOn rule
// edge exists, and otherwise restores the check without it.
func TestRuleSpecDependsOnMigration(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	files, err := filepath.Glob(filepath.Join(MigrationsDirForTests(), "*rule-spec-depends-on.down.sql"))
	if err != nil || len(files) != 1 {
		t.Fatalf("down migration: %v, %v", files, err)
	}
	down, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	a, b := ruleID(t, s, "P1", 1), ruleID(t, s, "P1", 3)
	const insert = `INSERT INTO rule_edges (from_rule, to_rule, type, source) VALUES ($1, $2, 'specDependsOn', 'manual')`
	if _, err := conn.ExecContext(ctx, insert, a, b); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, string(down)); err == nil || !strings.Contains(err.Error(), "specDependsOn rule edges exist") {
		t.Fatalf("down with a row: %v, want it refused", err)
	}
	if _, err := conn.ExecContext(ctx, `ROLLBACK; DELETE FROM rule_edges`); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("down without rows: %v", err)
	}
	if _, err := conn.ExecContext(ctx, insert, a, b); err == nil {
		t.Error("rule_edges accepts specDependsOn after down")
	}
}

// TestLinkRulesDeployDependsOn: a deployDependsOn edge links, stays outside the
// context closure, and is ErrCycle when it closes a loop, alone or with
// buildDependsOn edges. Its inverse is never stored (WL-REQ-1901).
func TestLinkRulesDeployDependsOn(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	a, b, c := ruleID(t, s, "P1", 1), ruleID(t, s, "P1", 3), ruleID(t, s, "P1", 2)
	link := func(from, to int64, typ string) error {
		return s.Tx(t.Context(), func(tx *sql.Tx) error { return LinkRules(tx, from, to, typ, txEventID(t, tx)) })
	}
	if err := link(a, b, "deployDependsOn"); err != nil {
		t.Fatal(err)
	}
	if err := link(b, c, "buildDependsOn"); err != nil {
		t.Fatal(err)
	}
	for _, typ := range []string{"buildDependsOn", "deployDependsOn"} {
		for _, from := range []int64{b, c} {
			if err := link(from, a, typ); !errors.Is(err, ErrCycle) {
				t.Errorf("%d %s %d: got %v, want ErrCycle", from, typ, a, err)
			}
		}
	}
	if err := link(c, a, "deployDependencyOf"); !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), "write deployDependsOn") {
		t.Errorf("inverse: got %v", err)
	}
	cl, err := s.RuleClosure(t.Context(), "P1", 1)
	if err != nil || len(cl.Members) != 1 {
		t.Errorf("closure = %+v, %v, want the rule alone", cl.Members, err)
	}
}

// TestDeployDependsOnMigration: the down refuses while a task edge or a rule
// edge of the kind exists, and otherwise restores both checks.
func TestDeployDependsOnMigration(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	in := TaskInput{ProjectID: "p1", Title: "t", Body: "b", Priority: "medium", Kind: "chore", CreatedBy: "stig"}
	from, to := createTask(t, s, taskTestNow, in), createTask(t, s, taskTestNow, in)
	files, err := filepath.Glob(filepath.Join(MigrationsDirForTests(), "*deploy-depends-on.down.sql"))
	if err != nil || len(files) != 1 {
		t.Fatalf("down migration: %v, %v", files, err)
	}
	down, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	conn, err := s.db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	inserts := map[string]string{
		"task_edges": fmt.Sprintf(`INSERT INTO task_edges (from_task, to_task, type, created_at) VALUES ('%s', '%s', 'deployDependsOn', now())`, from.ID, to.ID),
		"rule_edges": fmt.Sprintf(`INSERT INTO rule_edges (from_rule, to_rule, type, source) VALUES (%d, %d, 'deployDependsOn', 'manual')`, ruleID(t, s, "P1", 1), ruleID(t, s, "P1", 3)),
	}
	for table, insert := range inserts {
		if _, err := conn.ExecContext(ctx, insert); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.ExecContext(ctx, string(down)); err == nil || !strings.Contains(err.Error(), "deployDependsOn edges exist") {
			t.Fatalf("down with a %s row: %v, want it refused", table, err)
		}
		if _, err := conn.ExecContext(ctx, `ROLLBACK; DELETE FROM `+table); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := conn.ExecContext(ctx, string(down)); err != nil {
		t.Fatalf("down without rows: %v", err)
	}
	for table, insert := range inserts {
		if _, err := conn.ExecContext(ctx, insert); err == nil {
			t.Errorf("%s accepts deployDependsOn after down", table)
		}
	}
}
