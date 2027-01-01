package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestUndeleteDocMovesToAcceptedRuleVersions: a deleted spec does not follow the
// rules it arranges, so restoring it moves it to the versions accepted
// meanwhile, an accepted one as its next version (WL-REQ-1298).
func TestUndeleteDocMovesToAcceptedRuleVersions(t *testing.T) {
	t.Parallel()
	s, a, b := draftedSpecs(t)
	draft := specArranging(t, s, "c", "P1-REQ-1")
	before := map[int64]*model.Doc{}
	for _, id := range []int64{a, b, draft} {
		d, err := s.GetDoc(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		before[id] = d
	}
	for _, id := range []int64{b, draft} {
		if err := deleteDoc(t, s, id, "stig", "noise"); err != nil {
			t.Fatal(err)
		}
	}
	// Rule 1 has a newer draft again when they are restored. Rule 2 has only one.
	if _, err := s.AcceptRule(t.Context(), "P1", 1, model.AcceptRuleInput{}, "stig"); err != nil {
		t.Fatal(err)
	}
	draftRule(t, s, 1, "Later.")
	for _, id := range []int64{b, draft} {
		if err := undeleteDoc(t, s, id); err != nil {
			t.Fatal(err)
		}
	}

	for id, bump := range map[int64]int{a: 1, b: 1, draft: 0} {
		d, err := s.GetDoc(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if body := string(d.Body); !strings.Contains(body, "\nDraft 1.\n") || strings.Contains(body, "Later.") || strings.Contains(body, "Draft 2.") {
			t.Errorf("%s must show the accepted texts:\n%s", d.Slug, body)
		}
		if d.Version != before[id].Version+bump {
			t.Errorf("%s is version %d, want %d", d.Slug, d.Version, before[id].Version+bump)
		}
	}
	old, err := s.GetDocVersion(t.Context(), b, before[b].Version)
	if err != nil {
		t.Fatal(err)
	}
	if string(old.Body) != string(before[b].Body) {
		t.Errorf("the version before shows\n%s\nwant\n%s", old.Body, before[b].Body)
	}
	// Nothing to move, no new version.
	for _, step := range []func() error{
		func() error { return deleteDoc(t, s, b, "stig", "noise") },
		func() error { return undeleteDoc(t, s, b) },
	} {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}
	if d, err := s.GetDoc(t.Context(), b); err != nil || d.Version != before[b].Version+1 {
		t.Errorf("restored again: version %d, %v; want %d", d.Version, err, before[b].Version+1)
	}
}

// TestUndeleteDocMovesToAcceptedTextOfWithdrawnRule: a rule accepted and then
// withdrawn while a spec was deleted is shown there as in the specs that stayed.
func TestUndeleteDocMovesToAcceptedTextOfWithdrawnRule(t *testing.T) {
	t.Parallel()
	s, a, b := draftedSpecs(t)
	if err := deleteDoc(t, s, b, "stig", "noise"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcceptRule(t.Context(), "P1", 1, model.AcceptRuleInput{}, "stig"); err != nil {
		t.Fatal(err)
	}
	if _, err := supersede(t, s, false, entry("P1-REQ-1"), entry("P1-REQ-2")); err != nil {
		t.Fatal(err)
	}
	if err := undeleteDoc(t, s, b); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{a, b} {
		// Rule 2 was withdrawn with its draft still open.
		if body := docBody(t, s, id); !strings.Contains(body, "\nDraft 1.\n") || !strings.Contains(body, "\nB.\n") {
			t.Errorf("doc %d must show the accepted texts:\n%s", id, body)
		}
	}
}

// TestArrangeRefusesWithdrawnRule: a spec does not start to arrange a withdrawn
// rule, whether the spec is a draft or takes it into its revision.
func TestArrangeRefusesWithdrawnRule(t *testing.T) {
	t.Parallel()
	s, _, b := draftedSpecs(t)
	draft := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "c", CreatedBy: "stig", Body: "# C\n\n## 1. Own {#sec-1}\n\nX.\n"}).ID
	if _, err := supersede(t, s, false, entry("P1-REQ-3")); err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, id := range []int64{draft, b} {
		_, err := arrangeRule(t, s, id, model.ArrangeRuleInput{Rule: "P1-REQ-3"})
		if !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("arrange in doc %d: %v, want ErrInvalidInput", id, err)
		}
		texts = append(texts, err.Error())
	}
	if texts[0] != texts[1] {
		t.Errorf("the draft spec says %q, the accepted one %q", texts[0], texts[1])
	}
}

// TestWriteKeepsAcceptedTextOfWithdrawnRule: a rule withdrawn while it had a
// newer draft stays at the version that was accepted when a spec that still
// arranges it lands a revision (WL-REQ-1298).
func TestWriteKeepsAcceptedTextOfWithdrawnRule(t *testing.T) {
	t.Parallel()
	s, a, _ := draftedSpecs(t)
	if _, err := supersede(t, s, false, entry("P1-REQ-3")); err != nil {
		t.Fatal(err)
	}
	if err := reviseDoc(t, s, a, "stig"); err != nil {
		t.Fatal(err)
	}
	if err := updateRevision(t, s, a, strings.Replace(editableBody(t, s, a), "Intro.", "Reworded.", 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := acceptRevision(t, s, a, "stig"); err != nil {
		t.Fatal(err)
	}
	if body := docBody(t, s, a); !strings.Contains(body, "Reworded.") || !strings.Contains(body, "\nC.\n") || strings.Contains(body, "Draft 3.") {
		t.Errorf("the spec must keep the accepted text:\n%s", body)
	}
}

// TestArrangeWhileRuleIsAccepted: a spec that starts to arrange a rule while
// someone accepts it shows the accepted version, whichever write is first
// (WL-REQ-1298).
func TestArrangeWhileRuleIsAccepted(t *testing.T) {
	t.Parallel()
	const own = "# C\n\n## 1. Own {#sec-1}\n\nX.\n"
	arrange := func(s *Store, tx *sql.Tx, id, event int64) error {
		_, err := ArrangeRule(tx, s.Now(), id, model.ArrangeRuleInput{Rule: "P1-REQ-1"}, "stig", event)
		return err
	}
	for _, tc := range []struct {
		name        string
		acceptFirst bool
		write       func(s *Store, tx *sql.Tx, id, event int64) error
	}{
		{"arranged first", false, arrange},
		{"accepted first", true, arrange},
		{"named in the text first", false, func(s *Store, tx *sql.Tx, id, event int64) error {
			_, err := UpdateDocBody(tx, s.Now(), id, own+"\n## 2. One {#sec-2 rule=P1-REQ-1}\n\nA.\n", 0, event)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, _, _ := draftedSpecs(t)
			c := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "c", CreatedBy: "stig", Body: "---\nstatus: draft\n---\n" + own}).ID
			write := func(tx *sql.Tx) error { return tc.write(s, tx, c, testEvent(t, tx)) }
			accept := func(tx *sql.Tx) error {
				id := ruleID(t, s, "P1", 1)
				if err := lockDocsThenRules(tx, 0, id); err != nil {
					return err
				}
				rd, err := readRuleDraft(tx, id)
				if err != nil {
					return err
				}
				if err := acceptRuleDraft(tx, rd, testEvent(t, tx)); err != nil {
					return err
				}
				_, err = moveSpecsToAcceptedRules(tx, []int64{id}, 0, "edit")
				return err
			}
			first, second := write, accept
			if tc.acceptFirst {
				first, second = accept, write
			}

			tx, err := s.db.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if err := first(tx); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- s.Tx(context.Background(), second) }()
			waitForBlockedBackends(t, s, 1)
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if body := docBody(t, s, c); !strings.Contains(body, "\nDraft 1.\n") {
				t.Errorf("the spec must show the accepted text:\n%s", body)
			}
			if r, err := s.GetRule(t.Context(), "P1", 1); err != nil || r.Status != "accepted" || r.Version != 2 {
				t.Errorf("rule = %+v, %v; want it accepted at v2", r, err)
			}
		})
	}
}
