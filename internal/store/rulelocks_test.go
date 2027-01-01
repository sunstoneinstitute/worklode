package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestAcceptsDoNotDeadlock: two people who accept or edit what holds the same
// rules at once take turns. Both writes land, or the second is told that what it
// read has changed. Every pair here deadlocked when a document's write locked
// the document before its rules and a rule's write locked the rule before its
// documents.
//
// holdFirst stops the first write at its rule. holdSecond then stops the second
// between its document and that rule. The first goes on to the document the
// second holds, if the second got that far, and the second to the rule.
func TestAcceptsDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const (
		rule1     = `SELECT 1 FROM rules WHERE number = 1 FOR NO KEY UPDATE`
		rule2     = `SELECT 1 FROM rules WHERE number = 2 FOR NO KEY UPDATE`
		rule5     = `SELECT 1 FROM rules WHERE number = 5 FOR NO KEY UPDATE`
		revision  = `SELECT 1 FROM doc_revisions FOR UPDATE`
		termEdges = `SELECT pg_advisory_xact_lock(hashtext('worklode-term-edges'))`
	)
	type act = func(*testing.T, *Store) error

	acceptRule1 := func(t *testing.T, s *Store) error {
		_, err := s.AcceptRule(t.Context(), "P1", 1, model.AcceptRuleInput{}, "stig")
		return err
	}
	// revise opens a revision of spec id with new in the place of old.
	revise := func(t *testing.T, s *Store, id int64, old, new string) {
		if err := reviseDoc(t, s, id, "stig"); err != nil {
			t.Fatal(err)
		}
		if err := updateRevision(t, s, id, strings.Replace(editableBody(t, s, id), old, new, 1)); err != nil {
			t.Fatal(err)
		}
	}
	land := func(id int64) act {
		return func(t *testing.T, s *Store) error {
			_, err := acceptRevision(t, s, id, "stig")
			return err
		}
	}
	// landAsRead is land for a caller who names the version they read.
	landAsRead := func(id int64) act {
		return func(t *testing.T, s *Store) error {
			return s.Tx(t.Context(), func(tx *sql.Tx) error {
				if err := CheckRevisionSeen(t.Context(), tx, id, model.AcceptDocInput{Version: 1}); err != nil {
					return err
				}
				_, err := AcceptRevision(tx, s.Now(), id, "stig", testEvent(t, tx))
				return err
			})
		}
	}
	// a and b are draftedSpecs' accepted specs. A newer draft of each of their
	// rules exists.
	for _, tc := range []struct {
		name                  string
		holdFirst, holdSecond string
		acts                  func(t *testing.T, s *Store, a, b int64) (first, second act)
	}{
		{"a rule and a revision of its spec", rule1, revision, func(t *testing.T, s *Store, a, b int64) (first, second act) {
			revise(t, s, a, "", "")
			return acceptRule1, landAsRead(a)
		}},
		{"drafts of a spec and a revision of one that shares them", rule1, revision, func(t *testing.T, s *Store, a, b int64) (first, second act) {
			drafts, _ := docDrafts(t, s, a)
			revise(t, s, b, "\nX.\n", "\nX, reworded.\n")
			return func(t *testing.T, s *Store) error {
				_, err := s.AcceptDocRules(t.Context(), a, asRead(drafts, "P1-REQ-1", "P1-REQ-2"), "stig")
				return err
			}, landAsRead(b)
		}},
		{"a draft spec and a revision of one with the same rule", rule1, revision, func(t *testing.T, s *Store, a, b int64) (first, second act) {
			c := specArranging(t, s, "c", "P1-REQ-1")
			if _, err := updateDocBody(t, s, c, strings.Replace(docBody(t, s, c), "\nA.\n", "\nA, reworded.\n", 1)); err != nil {
				t.Fatal(err)
			}
			in := docAsRead(t, s, c)
			revise(t, s, a, "", "")
			return func(t *testing.T, s *Store) error { return acceptDocAsRead(t, s, c, in) }, landAsRead(a)
		}},
		{"revisions of two specs that each reword a shared rule", rule1, rule2, func(t *testing.T, s *Store, a, b int64) (first, second act) {
			drafts, _ := docDrafts(t, s, a)
			if _, err := s.AcceptDocRules(t.Context(), a, asRead(drafts, "P1-REQ-1", "P1-REQ-2"), "stig"); err != nil {
				t.Fatal(err)
			}
			revise(t, s, a, "\nDraft 1.\n", "\nDraft 1, reworded.\n")
			revise(t, s, b, "\nDraft 2.\n", "\nDraft 2, reworded.\n")
			return land(a), land(b)
		}},
		{"a rule and the text of a draft spec", rule1, rule5, func(t *testing.T, s *Store, a, b int64) (first, second act) {
			c := specArranging(t, s, "c", "P1-REQ-1") // after its own rule 5
			body := strings.NewReplacer("\nX.\n", "\nX, reworded.\n", "\nA.\n", "\nA, reworded.\n").Replace(docBody(t, s, c))
			return acceptRule1, func(t *testing.T, s *Store) error {
				_, err := updateDocBody(t, s, c, body)
				return err
			}
		}},
		// The text of spec b names rule 3, which b does not arrange yet and c does.
		// c takes rule 3 first and then rule 4, which is b's own.
		{"a revision that names a rule and a spec that arranges one of its own", revision, `SELECT 1`, func(t *testing.T, s *Store, a, b int64) (first, second act) {
			c := specArranging(t, s, "c", "P1-REQ-3")
			revise(t, s, b, "\nB.\n", "\nB.\n\n## 9. Two {#sec-9 rule=P1-REQ-3}\n\nC.\n")
			return land(b), func(t *testing.T, s *Store) error {
				_, err := arrangeRule(t, s, c, model.ArrangeRuleInput{Rule: "P1-REQ-4"})
				return err
			}
		}},
		{"a patch that names a rule and a spec that arranges one of its own", `LOCK TABLE doc_versions IN SHARE MODE`, `SELECT 1`, func(t *testing.T, s *Store, a, b int64) (first, second act) {
			c := specArranging(t, s, "c", "P1-REQ-3")
			body := strings.TrimRight(editableBody(t, s, b), "\n") + "\n\n## 4. Two {#sec-4 rule=P1-REQ-3}\n\nC.\n"
			return func(t *testing.T, s *Store) error {
					_, _, err := patchDoc(t, s, DocPatchInput{ID: b, Body: body, Note: "Adds a rule.", ActorID: "stig"})
					return err
				}, func(t *testing.T, s *Store) error {
					_, err := arrangeRule(t, s, c, model.ArrangeRuleInput{Rule: "P1-REQ-4"})
					return err
				}
		}},
		// The revision takes the terms for its own rule, and then the draft it
		// arranges. The edit of that draft takes them the other way round.
		{"a revision and the text of a rule it adds", termEdges, `SELECT 1`, func(t *testing.T, s *Store, a, b int64) (first, second act) {
			if _, err := s.AddRule(t.Context(), model.AddRuleInput{Project: "p1", Heading: "New", Body: "N."}, "stig"); err != nil {
				t.Fatal(err)
			}
			revise(t, s, b, "\nX.\n", "\nX, a [[Term]].\n")
			if _, err := arrangeRule(t, s, b, model.ArrangeRuleInput{Rule: "P1-REQ-5"}); err != nil {
				t.Fatal(err)
			}
			return land(b), func(t *testing.T, s *Store) error {
				return editRule(t, s, "P1", 5, model.EditRuleInput{Heading: "New", Body: "N, a [[Term]]."}, "stig")
			}
		}},
		// Withdrawing rules 1 and 2 marks plan x stale, then y; rules 3 and 4 the
		// other way round. Rule 4 is a definition, which waits for the terms.
		{"two withdrawals and the plans that cover the rules", `SELECT 1 FROM docs WHERE slug = 'x' FOR UPDATE`, termEdges, func(t *testing.T, s *Store, a, b int64) (first, second act) {
			for _, p := range [][2]string{{"x", "P1-SPEC-1#sec-1, P1-SPEC-2#sec-1"}, {"y", "P1-SPEC-1#sec-1.1, P1-SPEC-1#sec-2"}} {
				plan := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "plan", Slug: p[0], CreatedBy: "stig",
					Body: strings.Replace(governedPlanBody, "P1-SPEC-1#sec-1, P1-SPEC-1#sec-1.1", p[1], 1)})
				if _, _, err := acceptDoc(t, s, plan.ID, "stig"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.db.Exec(`UPDATE rules SET kind = 'definition' WHERE number = 4`); err != nil {
				t.Fatal(err)
			}
			withdraw := func(rules ...string) act {
				return func(t *testing.T, s *Store) error {
					_, err := supersede(t, s, false, entry(rules[0]), entry(rules[1]))
					return err
				}
			}
			return withdraw("P1-REQ-1", "P1-REQ-2"), withdraw("P1-REQ-3", "P1-REQ-4")
		}},
		{"specs moved to the accepted rules and a revision of one", rule1, revision, func(t *testing.T, s *Store, a, b int64) (first, second act) {
			if err := acceptRule1(t, s); err != nil {
				t.Fatal(err)
			}
			dropBehind(t, s, a, b)
			revise(t, s, b, "\nX.\n", "\nX, reworded.\n")
			return func(t *testing.T, s *Store) error {
				moved, err := s.SyncDocs(t.Context(), "p1", "stig", true)
				if err == nil && len(moved.Specs) != 2 {
					err = fmt.Errorf("moved %+v, want both specs", moved.Specs)
				}
				return err
			}, land(b)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, a, b := draftedSpecs(t)
			first, second := tc.acts(t, s, a, b)
			hold := func(query string) *sql.Tx {
				tx, err := s.db.BeginTx(t.Context(), nil)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { tx.Rollback() })
				if _, err := tx.Exec(query); err != nil {
					t.Fatal(err)
				}
				return tx
			}
			start := func(do act) (*error, chan struct{}) {
				err, done := new(error), make(chan struct{})
				go func() {
					defer close(done)
					*err = do(t, s)
				}()
				return err, done
			}

			holdsFirst := hold(tc.holdFirst)
			firstErr, firstDone := start(first)
			waitForBlockedBackends(t, s, 1)
			holdsSecond := hold(tc.holdSecond)
			secondErr, secondDone := start(second)
			waitForBlockedBackends(t, s, 2)
			holdsFirst.Rollback()
			waitForWaiter(t, s, firstDone)
			holdsSecond.Rollback()

			<-firstDone
			<-secondDone
			if *firstErr != nil {
				t.Errorf("first write: %v", *firstErr)
			}
			if err := *secondErr; err != nil && !errors.As(err, new(*ChangedError)) {
				t.Errorf("second write: %v", err)
			}
		})
	}
}

// waitForWaiter waits until done is closed, or a backend waits for one that is
// itself waiting.
func waitForWaiter(t *testing.T, s *Store, done chan struct{}) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); {
		select {
		case <-done:
			return
		case <-time.After(10 * time.Millisecond):
		}
		var chained bool
		if err := s.db.QueryRow(
			`WITH waiting AS (SELECT pid, pg_blocking_pids(pid) AS blockers FROM pg_stat_activity
			                   WHERE datname = current_database() AND wait_event_type = 'Lock')
			 SELECT EXISTS (SELECT 1 FROM waiting w JOIN waiting b ON b.pid = ANY(w.blockers))`).Scan(&chained); err != nil {
			t.Fatalf("poll pg_stat_activity: %v", err)
		}
		if chained {
			return
		}
	}
	t.Fatal("the first write neither ended nor met the second within 10s")
}

// specArranging is a draft spec of stig's that arranges rule.
func specArranging(t *testing.T, s *Store, slug, rule string) int64 {
	t.Helper()
	id := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: slug, CreatedBy: "stig",
		Body: "---\nstatus: draft\n---\n# " + slug + "\n\n## 1. Own {#sec-1}\n\nX.\n"}).ID
	if _, err := arrangeRule(t, s, id, model.ArrangeRuleInput{Rule: rule}); err != nil {
		t.Fatal(err)
	}
	return id
}
