package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// arrangeRule runs ArrangeRule through RecordDocEvent, the way the API does.
func arrangeRule(t *testing.T, s *Store, docID int64, in model.ArrangeRuleInput) (string, error) {
	t.Helper()
	var anchor string
	_, _, err := s.RecordDocEvent(t.Context(), "arrange", "cli",
		fmt.Sprintf("rule-arrange-%d", docEventSeq.Add(1)), "doc.rule_arranged", nil,
		func(tx *sql.Tx, eventID int64) error {
			var err error
			anchor, err = ArrangeRule(tx, s.Now(), docID, in, "stig", eventID)
			return err
		})
	return anchor, err
}

// unarrangeRule runs UnarrangeRule through RecordDocEvent.
func unarrangeRule(t *testing.T, s *Store, docID int64, rule string) error {
	t.Helper()
	_, _, err := s.RecordDocEvent(t.Context(), "unarrange", "cli",
		fmt.Sprintf("rule-unarrange-%d", docEventSeq.Add(1)), "doc.rule_unarranged", nil,
		func(tx *sql.Tx, eventID int64) error {
			return UnarrangeRule(tx, s.Now(), docID, rule, "stig", eventID)
		})
	return err
}

func docBody(t *testing.T, s *Store, id int64) string {
	t.Helper()
	d, err := s.GetDoc(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return plain(string(d.Body))
}

func ruleCount(t *testing.T, s *Store) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM rules`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestArrangeRuleAcrossSpecs: one rule arranged in two specs shows the same
// text in both; unarranging it from one leaves the other intact, and
// unarranging it from both leaves a standalone rule (WL-REQ-1297). A
// draft spec is written in place; an accepted one through its candidate
// revision, landing on accept.
func TestArrangeRuleAcrossSpecs(t *testing.T) {
	s := openDocStore(t)
	ctx := context.Background()
	a := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "a", Body: ruleDocV1, CreatedBy: "stig"})
	b := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "b", CreatedBy: "stig",
		Body: "---\nstatus: draft\n---\n# B\n\n## 1. Own {#sec-1}\n\nX.\n"})
	if _, _, err := acceptDoc(t, s, a.ID, "stig"); err != nil {
		t.Fatal(err)
	}

	// Draft spec B, appended at the end: P1-REQ-3 lands at sec-2.
	anchor, err := arrangeRule(t, s, b.ID, model.ArrangeRuleInput{Rule: "P1-REQ-3"})
	if err != nil {
		t.Fatal(err)
	}
	if anchor != "sec-2" {
		t.Errorf("default anchor = %s, want sec-2", anchor)
	}
	if body := docBody(t, s, b.ID); !strings.Contains(body, "## 2. Two {#sec-2}\n\nC.\n") {
		t.Errorf("spec B does not render the shared rule:\n%s", body)
	}
	assertArrangement(t, arrangementOf(t, s, b.ID), []arranged{
		{0, 2, 4, 1, "sec-1", "draft"},
		{1, 2, 3, 1, "sec-2", "accepted"},
	})
	if n := ruleCount(t, s); n != 4 {
		t.Errorf("arranging minted a rule: %d rules, want 4", n)
	}
	r, err := s.GetRule(ctx, "P1", 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.ArrangedIn) != 2 || r.Version != 1 {
		t.Errorf("shared rule = v%d arranged in %+v", r.Version, r.ArrangedIn)
	}
	if _, err := arrangeRule(t, s, b.ID, model.ArrangeRuleInput{Rule: "P1-REQ-3"}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("arranging twice: %v, want ErrInvalidInput", err)
	}

	// Under a section of a draft: the first child number.
	if anchor, err = arrangeRule(t, s, b.ID, model.ArrangeRuleInput{Rule: "P1-REQ-2", Under: "sec-1"}); err != nil || anchor != "sec-1.1" {
		t.Fatalf("under: anchor %s, err %v", anchor, err)
	}
	if body := docBody(t, s, b.ID); !strings.Contains(body, "## 1. Own {#sec-1}\n\nX.\n\n### 1.1 Sub {#sec-1.1}\n\nB.\n\n## 2. Two") {
		t.Errorf("under: body\n%s", body)
	}

	// Accepted spec A, after P1-REQ-1 and its subtree, in the candidate
	// only: it takes sec-2 and the old sec-2 renumbers to sec-3 (WL-REQ-165).
	if anchor, err = arrangeRule(t, s, a.ID, model.ArrangeRuleInput{Rule: "P1-REQ-4", After: "P1-REQ-1"}); err != nil || anchor != "sec-2" {
		t.Fatalf("after on accepted: anchor %s, err %v", anchor, err)
	}
	if len(arrangementOf(t, s, a.ID)) != 3 {
		t.Errorf("accepted spec's arrangement moved before the revision landed")
	}
	rev, err := s.GetDocRevision(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rev.Body, "B.\n\n## 2. Own {#sec-2}\n\nX.\n## 3. Two") {
		t.Errorf("candidate body:\n%s", rev.Body)
	}
	if _, err := acceptRevision(t, s, a.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	assertArrangement(t, arrangementOf(t, s, a.ID), []arranged{
		{0, 2, 1, 1, "sec-1", "accepted"},
		{1, 3, 2, 1, "sec-1.1", "accepted"},
		{2, 2, 4, 1, "sec-2", "accepted"},
		{3, 2, 3, 1, "sec-3", "accepted"},
	})
	if n := ruleCount(t, s); n != 4 {
		t.Errorf("landing the revision minted a rule: %d rules, want 4", n)
	}

	// Unarranging from draft B leaves A intact.
	if err := unarrangeRule(t, s, b.ID, "P1-REQ-3"); err != nil {
		t.Fatal(err)
	}
	if body := docBody(t, s, b.ID); strings.Contains(body, "Two") {
		t.Errorf("spec B still renders the unarranged rule:\n%s", body)
	}
	if body := docBody(t, s, a.ID); !strings.Contains(body, "## 3. Two {#sec-3}\n\nC.\n") {
		t.Errorf("spec A lost the rule:\n%s", body)
	}
	if err := unarrangeRule(t, s, b.ID, "P1-REQ-3"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unarranging twice: %v, want ErrNotFound", err)
	}

	// Unarranging from accepted A lands with the revision, is substantive
	// (one review task), and leaves a standalone accepted rule.
	if err := unarrangeRule(t, s, a.ID, "P1-REQ-3"); err != nil {
		t.Fatal(err)
	}
	if _, err := acceptRevision(t, s, a.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	var reviews int
	if err := s.db.QueryRowContext(ctx,
		`SELECT count(*) FROM tasks WHERE kind = 'review' AND about_doc = $1`, a.ID).Scan(&reviews); err != nil {
		t.Fatal(err)
	}
	if reviews != 1 {
		t.Errorf("review tasks after unarranging from an accepted spec = %d, want 1", reviews)
	}
	if body := docBody(t, s, a.ID); strings.Contains(body, "Two") {
		t.Errorf("spec A still renders the unarranged rule:\n%s", body)
	}
	r, err = s.GetRule(ctx, "P1", 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.ArrangedIn) != 0 || r.Status != "accepted" || r.Body != "\nC.\n" {
		t.Errorf("standalone rule = %s %q arranged in %+v", r.Status, r.Body, r.ArrangedIn)
	}
}

// TestUnarrangeRuleRefusesArrangedChildren: a rule with anchored sections
// under it is refused, since its children would fall under another rule.
func TestUnarrangeRuleRefusesArrangedChildren(t *testing.T) {
	s := openDocStore(t)
	d := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "a", Body: ruleDocV1, CreatedBy: "stig"})
	if err := unarrangeRule(t, s, d.ID, "P1-REQ-1"); !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), "P1-REQ-2") {
		t.Errorf("unarrange with children: %v, want ErrInvalidInput naming P1-REQ-2", err)
	}
	plan := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "plan", Slug: "p", CreatedBy: "stig",
		Body: "---\nstatus: draft\n---\n# Plan\n"})
	if _, err := arrangeRule(t, s, plan.ID, model.ArrangeRuleInput{Rule: "P1-REQ-1"}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("arrange in a plan: %v, want ErrInvalidInput", err)
	}
}

// editableBody is spec id's text in the editable form `lode doc show
// --editable` prints (WL-REQ-1299).
func editableBody(t *testing.T, s *Store, id int64) string {
	t.Helper()
	secs, err := s.ListDocSections(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	refs := map[string]string{}
	for _, sec := range secs {
		if sec.Rule != "" {
			refs[sec.Anchor] = sec.Rule
		}
	}
	return designdoc.Editable(docBody(t, s, id), refs)
}

func rawDocBody(t *testing.T, s *Store, id int64) string {
	t.Helper()
	var body string
	if err := s.db.QueryRow(`SELECT body FROM docs WHERE id = $1`, id).Scan(&body); err != nil {
		t.Fatal(err)
	}
	return body
}

// TestEditableFormWritesRules: the editable form fed back unchanged changes
// no rule; a rule= heading copied from another spec arranges the shared rule
// and text changed under it is a rule edit; an unmarked new heading mints a
// rule; a rule left out is unarranged, not withdrawn. On an accepted spec the
// same write goes through the candidate revision (WL-REQ-1299).
func TestEditableFormWritesRules(t *testing.T) {
	s := openDocStore(t)
	ctx := context.Background()
	a := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "a", Body: ruleDocV1, CreatedBy: "stig"})
	b := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "b", CreatedBy: "stig",
		Body: "---\nstatus: draft\n---\n# B\n\n## 1. Own {#sec-1}\n\nX.\n"})
	wantA := []arranged{
		{0, 2, 1, 1, "sec-1", "draft"},
		{1, 3, 2, 1, "sec-1.1", "draft"},
		{2, 2, 3, 1, "sec-2", "draft"},
	}

	edA := editableBody(t, s, a.ID)
	if !strings.Contains(edA, "## 2. Two {#sec-2 rule=P1-REQ-3}\n") {
		t.Fatalf("editable form lacks rule refs:\n%s", edA)
	}
	if strings.Contains(docBody(t, s, a.ID), "rule=") {
		t.Fatal("normal show carries rule=")
	}
	if d, err := updateDocBody(t, s, a.ID, edA); err != nil {
		t.Fatal(err)
	} else if d.Version != a.Version {
		t.Errorf("round trip moved the version to %d", d.Version)
	}
	assertArrangement(t, arrangementOf(t, s, a.ID), wantA)
	if n := ruleCount(t, s); n != 4 {
		t.Fatalf("round trip minted a rule: %d rules", n)
	}
	if strings.Contains(rawDocBody(t, s, a.ID), "rule=") {
		t.Fatalf("stored body carries rule=:\n%s", rawDocBody(t, s, a.ID))
	}

	// B takes A's sec-2 heading, edits its text, drops its own rule and
	// adds an unmarked new one.
	edB := editableBody(t, s, b.ID)
	edB = strings.Replace(edB, "## 1. Own {#sec-1 rule=P1-REQ-4}\n\nX.\n",
		"## 1. Two {#sec-1 rule=P1-REQ-3}\n\nC edited.\n\n## 2. New {#sec-2}\n\nN.\n", 1)
	if _, err := updateDocBody(t, s, b.ID, edB); err != nil {
		t.Fatal(err)
	}
	assertArrangement(t, arrangementOf(t, s, b.ID), []arranged{
		{0, 2, 3, 1, "sec-1", "draft"},
		{1, 2, 5, 1, "sec-2", "draft"},
	})
	if r, err := s.GetRule(ctx, "P1", 3); err != nil || strings.TrimSpace(string(r.Body)) != "C edited." || r.Version != 1 {
		t.Fatalf("shared rule = %+v, %v", r, err)
	}
	if r, err := s.GetRule(ctx, "P1", 4); err != nil || len(r.ArrangedIn) != 0 || r.Status != "draft" {
		t.Fatalf("dropped rule = %+v, %v; want a standalone draft", r, err)
	}
	if body := docBody(t, s, a.ID); !strings.Contains(body, "## 2. Two {#sec-2}\n\nC edited.\n") {
		t.Errorf("spec A does not show the shared rule's edit:\n%s", body)
	}
	if _, err := updateDocBody(t, s, b.ID, "# B\n\n## 1. X {#sec-1 rule=P1-REQ-1}\n\nA.\n\n## 2. Y {#sec-2 rule=P1-REQ-1}\n\nA.\n"); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("one rule at two headings: %v, want ErrInvalidInput", err)
	}

	// Accepted A: the write lands through the candidate revision. Its sec-1
	// text changes and its sec-2 is left out.
	if _, _, err := acceptDoc(t, s, a.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	if err := reviseDoc(t, s, a.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	edA = editableBody(t, s, a.ID)
	edA = strings.Replace(edA, "\nA.\n", "\nA revised.\n", 1)
	edA = edA[:strings.Index(edA, "## 2. Two")]
	if err := updateRevision(t, s, a.ID, edA); err != nil {
		t.Fatal(err)
	}
	if _, err := acceptRevision(t, s, a.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	assertArrangement(t, arrangementOf(t, s, a.ID), []arranged{
		{0, 2, 1, 2, "sec-1", "accepted"},
		{1, 3, 2, 1, "sec-1.1", "accepted"},
	})
	if r, err := s.GetRule(ctx, "P1", 3); err != nil || len(r.ArrangedIn) != 1 || r.Status == "superseded" {
		t.Fatalf("rule left out of A = %+v, %v; want it still arranged in B", r, err)
	}
	if strings.Contains(rawDocBody(t, s, a.ID), "rule=") {
		t.Fatalf("landed body carries rule=:\n%s", rawDocBody(t, s, a.ID))
	}
}

// TestEditableFormRefusesWithdrawnRule: a rule= heading naming a withdrawn
// rule is refused with its successors named, on a draft edit and on a
// candidate revision; naming the successor is accepted. A spec that already
// arranges the withdrawn rule round-trips it unchanged (WL-REQ-1299).
func TestEditableFormRefusesWithdrawnRule(t *testing.T) {
	s := openDocStore(t)
	a := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "a", Body: ruleDocV1, CreatedBy: "stig"})
	b := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "b", CreatedBy: "stig",
		Body: "---\nstatus: draft\n---\n# B\n\n## 1. Own {#sec-1}\n\nX.\n"})
	mustSupersede(t, s, entry("P1-REQ-3", "P1-REQ-2"))

	_, err := updateDocBody(t, s, b.ID, "# B\n\n## 1. Two {#sec-1 rule=P1-REQ-3}\n\nC.\n")
	if !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), "P1-REQ-2") {
		t.Fatalf("withdrawn rule arranged: %v, want ErrInvalidInput naming P1-REQ-2", err)
	}
	if _, err := updateDocBody(t, s, b.ID, "# B\n\n## 1. Sub {#sec-1 rule=P1-REQ-2}\n\nB.\n"); err != nil {
		t.Fatalf("successor refused: %v", err)
	}
	if _, err := updateDocBody(t, s, a.ID, editableBody(t, s, a.ID)); err != nil {
		t.Fatalf("round trip of a spec arranging the withdrawn rule: %v", err)
	}
	if _, err := updateDocBody(t, s, a.ID, strings.Replace(editableBody(t, s, a.ID), "\nC.\n", "\nC edited.\n", 1)); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("withdrawn rule's text edited: %v, want ErrInvalidInput", err)
	}

	if _, _, err := acceptDoc(t, s, b.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	if err := reviseDoc(t, s, b.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	if err := updateRevision(t, s, b.ID, "# B\n\n## 1. Two {#sec-1 rule=P1-REQ-3}\n\nC.\n"); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("withdrawn rule in a revision: %v, want ErrInvalidInput", err)
	}
}

// TestAcceptRevisionKeepsRuleText: a candidate's copy of a rule goes stale
// when the rule is edited after it was arranged. Accepting the candidate
// places the rule at its current text and writes no version (WL-REQ-1300,
// WL-1479). A draft rule is rewritten in place (WL-REQ-1298), so its version
// does not move; the prod case was also accepted before the spec.
func TestAcceptRevisionKeepsRuleText(t *testing.T) {
	for _, acceptRule := range []bool{false, true} {
		t.Run(fmt.Sprintf("acceptRule=%v", acceptRule), func(t *testing.T) {
			s := openDocStore(t)
			ctx := context.Background()
			a := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "a", Body: ruleDocV1, CreatedBy: "stig"})
			if _, _, err := acceptDoc(t, s, a.ID, "stig"); err != nil {
				t.Fatal(err)
			}
			r, err := s.AddRule(ctx, model.AddRuleInput{Project: "p1", Heading: "Four", Body: "subject link\n"}, "stig")
			if err != nil {
				t.Fatal(err)
			}
			ref := fmt.Sprintf("P1-REQ-%d", r.Number)
			if _, err := arrangeRule(t, s, a.ID, model.ArrangeRuleInput{Rule: ref}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.EditRule(ctx, "P1", r.Number, model.EditRuleInput{Heading: "Four", Body: "target link\n"}, "stig"); err != nil {
				t.Fatal(err)
			}
			if acceptRule {
				if _, err := s.AcceptRule(ctx, "P1", r.Number, model.AcceptRuleInput{}, "stig"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := acceptRevision(t, s, a.ID, "stig"); err != nil {
				t.Fatal(err)
			}
			got, err := s.GetRule(ctx, "P1", r.Number)
			if err != nil {
				t.Fatal(err)
			}
			if got.Version != 1 || !strings.Contains(string(got.Body), "target link") {
				t.Errorf("rule after accept = v%d %q, want v1 with the edited text", got.Version, got.Body)
			}
			if body := docBody(t, s, a.ID); !strings.Contains(body, "target link") {
				t.Errorf("spec does not render the rule's current text:\n%s", body)
			}
		})
	}
}

// TestAcceptRevisionRuleEdits: text edited in the candidate is a rule edit
// (WL-REQ-1661, WL-REQ-1680) and lands when the rule is unchanged since the
// candidate copied it. When the rule changed too, accepting is refused,
// naming the rule, and the rule keeps its own text.
func TestAcceptRevisionRuleEdits(t *testing.T) {
	s := openDocStore(t)
	ctx := context.Background()
	a := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "a", Body: ruleDocV1, CreatedBy: "stig"})
	if _, _, err := acceptDoc(t, s, a.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	reviseWith := func(from, to string) {
		t.Helper()
		if err := reviseDoc(t, s, a.ID, "stig"); err != nil {
			t.Fatal(err)
		}
		rev, err := s.GetDocRevision(ctx, a.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(rev.Body, from) {
			t.Fatalf("candidate lacks %q:\n%s", from, rev.Body)
		}
		if err := updateRevision(t, s, a.ID, strings.Replace(rev.Body, from, to, 1)); err != nil {
			t.Fatal(err)
		}
	}

	// Unchanged rule: the candidate's edit lands as the next version.
	reviseWith("\nC.\n", "\nC2.\n")
	if _, err := acceptRevision(t, s, a.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	if r, err := s.GetRule(ctx, "P1", 3); err != nil || r.Version != 2 || !strings.Contains(string(r.Body), "C2.") {
		t.Fatalf("candidate edit did not land: %+v %v", r, err)
	}

	// Changed rule: refused, naming it.
	reviseWith("\nC2.\n", "\nC3.\n")
	if _, err := s.EditRule(ctx, "P1", 3, model.EditRuleInput{Heading: "Two", Body: "C4.\n"}, "stig"); err != nil {
		t.Fatal(err)
	}
	_, err := acceptRevision(t, s, a.ID, "stig")
	if !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), "P1-REQ-3") {
		t.Fatalf("accepting over a changed rule: %v, want ErrInvalidInput naming P1-REQ-3", err)
	}
	if r, err := s.GetRule(ctx, "P1", 3); err != nil || r.Version != 3 || !strings.Contains(string(r.Body), "C4.") {
		t.Errorf("rule after refused accept = %+v %v, want v3 C4.", r, err)
	}
}

// TestAcceptRevisionRestoredRuleText: a candidate section restored to the
// rule's current text is not an edit of a moved rule, so the revision lands
// and the rule keeps its version (WL-1730, WL-1479, WL-REQ-1300).
func TestAcceptRevisionRestoredRuleText(t *testing.T) {
	s := openDocStore(t)
	ctx := context.Background()
	a := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "a", Body: ruleDocV1, CreatedBy: "stig"})
	if _, _, err := acceptDoc(t, s, a.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	if err := reviseDoc(t, s, a.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	rev, err := s.GetDocRevision(ctx, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.EditRule(ctx, "P1", 3, model.EditRuleInput{Heading: "Two", Body: "C2.\n"}, "stig"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcceptRule(ctx, "P1", 3, model.AcceptRuleInput{}, "stig"); err != nil {
		t.Fatal(err)
	}
	if err := updateRevision(t, s, a.ID, strings.Replace(rev.Body, "\nC.\n", "\nC2.\n", 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := acceptRevision(t, s, a.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	r, err := s.GetRule(ctx, "P1", 3)
	if err != nil || r.Version != 2 || !strings.Contains(string(r.Body), "C2.") {
		t.Fatalf("rule after accept = %+v %v, want v2 C2.", r, err)
	}
	if body := docBody(t, s, a.ID); !strings.Contains(body, "C2.") {
		t.Errorf("spec does not render the rule's current text:\n%s", body)
	}
}
