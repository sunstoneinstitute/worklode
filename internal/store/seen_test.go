package store

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// These tests change a text between its reader's read and their act, and want
// the act refused with nothing written (WL-REQ-1925, WL-REQ-124).

// wantChanged fails unless err refuses the act because what changed.
func wantChanged(t *testing.T, name string, err error, what string) {
	t.Helper()
	var ce *ChangedError
	if !errors.As(err, &ce) || ce.What != what {
		t.Errorf("%s: %v, want it refused because %s changed", name, err, what)
	}
}

func ruleAt(t *testing.T, s *Store, n int64) string {
	t.Helper()
	r, err := s.GetRule(t.Context(), "P1", n)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%s v%d", r.Status, r.Version)
}

func TestAcceptRuleAsRead(t *testing.T) {
	t.Parallel()
	for _, substantive := range []bool{false, true} {
		s, _, _ := draftedSpecs(t)
		read := func() model.AcceptRuleInput {
			r, err := s.GetRule(t.Context(), "P1", 1)
			if err != nil {
				t.Fatal(err)
			}
			return model.AcceptRuleInput{Substantive: substantive, Version: r.Version, SHA256: RuleTextSHA256(string(r.Heading), string(r.Body))}
		}
		old := read()
		draftRule(t, s, 1, "Draft 1, rewritten.")
		if now := read(); now.Version != old.Version || now.SHA256 == old.SHA256 {
			t.Fatalf("the draft was not rewritten in place: %+v, was %+v", now, old)
		}
		_, err := s.AcceptRule(t.Context(), "P1", 1, old, "stig")
		wantChanged(t, "a draft rewritten in place", err, "P1-REQ-1")
		if err != nil && !strings.Contains(err.Error(), "nothing was accepted, because someone changed P1-REQ-1 after you read it") {
			t.Errorf("the refusal reads %q", err)
		}
		_, err = s.AcceptRule(t.Context(), "P1", 1, model.AcceptRuleInput{Version: old.Version - 1}, "stig")
		wantChanged(t, "an older version", err, "P1-REQ-1")
		if got := ruleAt(t, s, 1); got != "draft v2" {
			t.Errorf("after the refusals rule 1 is %s, want draft v2", got)
		}
		var events int
		if err := s.db.QueryRow(`SELECT count(*) FROM events WHERE type = 'rule.accepted'`).Scan(&events); err != nil || events != 0 {
			t.Errorf("%d rule.accepted events (%v), want none", events, err)
		}
		if got := testutil.ToFloat64(s.metrics.ruleOps.WithLabelValues("accept", "conflict")); got != 2 {
			t.Errorf("accept conflict = %v, want 2", got)
		}
		if _, err := s.AcceptRule(t.Context(), "P1", 1, read(), "stig"); err != nil {
			t.Errorf("accept of the text read again: %v", err)
		}
		if got := ruleAt(t, s, 1); got != "accepted v2" {
			t.Errorf("rule 1 is %s, want accepted v2", got)
		}
	}
}

// docAsRead is what a page that shows document id sends back: the hash of a
// plan's text, or of a spec's with the newest drafts of its rules in place.
func docAsRead(t *testing.T, s *Store, id int64) model.AcceptDocInput {
	t.Helper()
	d, err := s.GetDoc(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	text := string(d.Body)
	if d.Kind == "spec" {
		drafts, with := docDrafts(t, s, id)
		if len(drafts) == 0 && with != text {
			t.Errorf("document %d has no newer drafts, and reads\n%s\nor with them\n%s", id, text, with)
		}
		text = with
	}
	return model.AcceptDocInput{Version: d.Version, SHA256: TextSHA256(text)}
}

func acceptDocAsRead(t *testing.T, s *Store, id int64, in model.AcceptDocInput) error {
	t.Helper()
	return s.Tx(t.Context(), func(tx *sql.Tx) error {
		if err := CheckDocSeen(t.Context(), tx, id, in); err != nil {
			return err
		}
		_, _, err := AcceptDoc(tx, s.Now(), id, "stig", testEvent(t, tx))
		return err
	})
}

func testEvent(t *testing.T, tx *sql.Tx) (id int64) {
	t.Helper()
	if err := tx.QueryRow(`INSERT INTO events (source, external_id, type, payload, received_at)
		VALUES ('cli', $1, 'test', '{}', now()) RETURNING id`, fmt.Sprintf("seen-%d", docEventSeq.Add(1))).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func planOfOneTask(intro string) string {
	return "# P\n\n" + intro + "\n\n## Tasks\n\n### Task 1 — Do it\n\n```yaml\nkind: feature\n```\n\nDo it.\n"
}

func TestAcceptDocAsRead(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	spec := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	plan := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "plan", Slug: "p", Body: planOfOneTask("First."), CreatedBy: "stig"})

	old := docAsRead(t, s, plan.ID)
	if _, err := updateDocBody(t, s, plan.ID, planOfOneTask("Second.")); err != nil {
		t.Fatal(err)
	}
	wantChanged(t, "a plan edited since", acceptDocAsRead(t, s, plan.ID, old), "P1-PLAN-1")
	wantChanged(t, "the same by its version alone", acceptDocAsRead(t, s, plan.ID, model.AcceptDocInput{Version: old.Version}), "P1-PLAN-1")

	// A rule of a draft spec is rewritten in place: the spec keeps its version.
	old = docAsRead(t, s, spec.ID)
	draftRule(t, s, 3, "C, rewritten.")
	if now := docAsRead(t, s, spec.ID); now.Version != old.Version || now.SHA256 == old.SHA256 {
		t.Fatalf("the spec reads %+v, was %+v; want another text at the same version", now, old)
	}
	wantChanged(t, "a spec whose rule changed", acceptDocAsRead(t, s, spec.ID, old), "P1-SPEC-1")
	for _, id := range []int64{spec.ID, plan.ID} {
		if got := docStatus(t, s, id); got != "draft" {
			t.Errorf("after the refusals document %d is %s, want draft", id, got)
		}
		if err := acceptDocAsRead(t, s, id, docAsRead(t, s, id)); err != nil {
			t.Errorf("accept of document %d as read again: %v", id, err)
		}
	}
	if got := ruleAt(t, s, 3); got != "accepted v1" {
		t.Errorf("rule 3 is %s, want accepted v1 with its spec", got)
	}
	if err := acceptDocAsRead(t, s, 9999, old); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing document: %v, want ErrNotFound", err)
	}
}

// TestAcceptDocWaitsForARuleEdit: an edit of a rule that is under way when the
// spec is accepted counts as a change, once it is in.
func TestAcceptDocWaitsForARuleEdit(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	spec := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	read := docAsRead(t, s, spec.ID)
	edit := mustBegin(t, s)
	if _, err := edit.Exec(`UPDATE rules SET updated_at = now() WHERE number = 3`); err != nil {
		t.Fatal(err)
	}
	if _, err := edit.Exec(`UPDATE rule_versions SET body = 'Late.' WHERE rule_id = (SELECT id FROM rules WHERE number = 3)`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- acceptDocAsRead(t, s, spec.ID, read) }()
	waitForLock(t, s)
	if err := edit.Commit(); err != nil {
		t.Fatal(err)
	}
	wantChanged(t, "a rule edit under way", <-done, "P1-SPEC-1")
	if got := docStatus(t, s, spec.ID); got != "draft" {
		t.Errorf("the spec is %s, want draft", got)
	}
}

// waitForLock returns once some connection of s's database waits for a lock.
func waitForLock(t *testing.T, s *Store) {
	t.Helper()
	for range 500 {
		var waits bool
		if err := s.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock')`).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		if waits {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("nothing waited for a lock")
}

// specOnAcceptedRule is a draft spec of draftedSpecs' store that shows rule 1 at
// its accepted version, beside the rule's newer draft.
func specOnAcceptedRule(t *testing.T, s *Store) int64 {
	t.Helper()
	id := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "c", CreatedBy: "stig",
		Body: "---\nstatus: draft\n---\n# C\n\n## 1. Its own {#sec-1}\n\nY.\n"}).ID
	if _, err := arrangeRule(t, s, id, model.ArrangeRuleInput{Rule: "P1-REQ-1"}); err != nil {
		t.Fatal(err)
	}
	return id
}

// wantTextInForce asks that accepted spec id reads as its reader saw it, with
// the newer drafts of its rules, and keeps no draft (WL-REQ-1298).
func wantTextInForce(t *testing.T, s *Store, id int64, seen model.AcceptDocInput) {
	t.Helper()
	d, err := s.GetDoc(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if !sameSHA(seen.SHA256, string(d.Body)) {
		t.Errorf("accepted document %d does not read as it did to who accepted it:\n%s", id, d.Body)
	}
	if drafts, _ := docDrafts(t, s, id); len(drafts) != 0 {
		t.Errorf("accepted document %d still has the drafts %+v", id, drafts)
	}
	var stale int
	if err := s.db.QueryRow(
		`SELECT count(*) FROM doc_sections ds JOIN doc_rules dr ON dr.doc_id = ds.doc_id AND dr.position = ds.position
		   JOIN docs d ON d.id = ds.doc_id
		  WHERE d.id = $1 AND dr.rule_version > 1 AND ds.last_revised_in < d.version`, id).Scan(&stale); err != nil {
		t.Fatal(err)
	}
	if stale != 0 {
		t.Errorf("%d sections of document %d got a new text and keep their old revision", stale, id)
	}
}

// TestAcceptDraftSpecWithNewerDraft: accepting a spec accepts every draft rule
// it arranges, also one newer than the version it shows (WL-REQ-1296), so its
// reader answers for that draft as well.
func TestAcceptDraftSpecWithNewerDraft(t *testing.T) {
	t.Parallel()
	s, _, _ := draftedSpecs(t)
	id := specOnAcceptedRule(t, s)
	d, err := s.GetDoc(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	drafts, text := docDrafts(t, s, id)
	if len(drafts) != 1 || drafts[0].Rule != "P1-REQ-1" || strings.Contains(string(d.Body), "Draft 1.") || !strings.Contains(text, "Draft 1.") {
		t.Fatalf("drafts %+v; the spec reads\n%s\nand with its drafts\n%s", drafts, d.Body, text)
	}
	wantChanged(t, "the text without the newer draft", acceptDocAsRead(t, s, id,
		model.AcceptDocInput{Version: d.Version, SHA256: TextSHA256(string(d.Body))}), "P1-SPEC-3")
	old := docAsRead(t, s, id)
	draftRule(t, s, 1, "Draft 1, rewritten.")
	wantChanged(t, "a newer draft rewritten in place", acceptDocAsRead(t, s, id, old), "P1-SPEC-3")
	if got := ruleAt(t, s, 1); got != "draft v2" {
		t.Errorf("after the refusals rule 1 is %s, want draft v2", got)
	}
	seen := docAsRead(t, s, id)
	if err := acceptDocAsRead(t, s, id, seen); err != nil {
		t.Fatal(err)
	}
	wantTextInForce(t, s, id, seen)
	if got := docStatus(t, s, id) + ", " + ruleAt(t, s, 1); got != "accepted, accepted v2" {
		t.Errorf("the spec and rule 1 are %s; want both accepted, the rule at v2", got)
	}
	if got := ruleAt(t, s, 2); got != "draft v2" {
		t.Errorf("rule 2, which the spec does not arrange, is %s, want draft v2", got)
	}
}

// TestAcceptDocWaitsForANewDraft: an accepted rule gets no draft between the
// check and the accept that would take the draft along.
func TestAcceptDocWaitsForANewDraft(t *testing.T) {
	t.Parallel()
	s, _, _ := draftedSpecs(t)
	id := specOnAcceptedRule(t, s)
	if _, err := s.AcceptRule(t.Context(), "P1", 1, model.AcceptRuleInput{}, "stig"); err != nil {
		t.Fatal(err)
	}
	read := docAsRead(t, s, id)
	edit := mustBegin(t, s)
	var rule int64
	if err := edit.QueryRow(`SELECT id FROM rules WHERE number = 1`).Scan(&rule); err != nil {
		t.Fatal(err)
	}
	if _, err := bumpRuleVersion(edit, rule, "One", "Late.", "edit", testEvent(t, edit)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- acceptDocAsRead(t, s, id, read) }()
	waitForLock(t, s)
	if err := edit.Commit(); err != nil {
		t.Fatal(err)
	}
	wantChanged(t, "a new draft under way", <-done, "P1-SPEC-3")
	if got := docStatus(t, s, id) + ", " + ruleAt(t, s, 1); got != "draft, draft v3" {
		t.Errorf("the spec and rule 1 are %s; want both still drafts", got)
	}
}

func TestLandRevisionAsRead(t *testing.T) {
	t.Parallel()
	s, a, _ := draftedSpecs(t)
	if err := reviseDoc(t, s, a, "stig"); err != nil {
		t.Fatal(err)
	}
	read := func(drafts ...string) model.AcceptDocInput {
		t.Helper()
		rules, text, err := s.RevisionDrafts(t.Context(), a)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(rules, drafts) {
			t.Errorf("landing accepts the newer drafts of %v, want %v", rules, drafts)
		}
		for _, ref := range drafts {
			if want := "Draft " + strings.TrimPrefix(ref, "P1-REQ-"); !strings.Contains(text, want) {
				t.Errorf("%q is not in the text that lands:\n%s", want, text)
			}
		}
		if shown, err := s.RevisionText(t.Context(), a); err != nil || strings.Contains(shown, "Draft") {
			t.Errorf("the revision shows a draft (%v):\n%s", err, shown)
		}
		return model.AcceptDocInput{Version: docVersions(t, s, a)[0], SHA256: TextSHA256(text)}
	}
	land := func(in model.AcceptDocInput) error {
		return s.Tx(t.Context(), func(tx *sql.Tx) error {
			if err := CheckRevisionSeen(t.Context(), tx, a, in); err != nil {
				return err
			}
			_, err := AcceptRevision(tx, s.Now(), a, "stig", testEvent(t, tx))
			return err
		})
	}
	update := func(body string) {
		t.Helper()
		if err := updateRevision(t, s, a, body); err != nil {
			t.Fatal(err)
		}
	}
	old := read("P1-REQ-1", "P1-REQ-2", "P1-REQ-3")
	draftRule(t, s, 3, "Draft 3, rewritten.")
	wantChanged(t, "a newer draft rewritten in place", land(old), "P1-SPEC-1")

	old = read("P1-REQ-1", "P1-REQ-2", "P1-REQ-3")
	update("# T\n\nAnother intro.\n\n## 1. One {#sec-1}\n\nA.\n\n### 1.1 Sub {#sec-1.1}\n\nB.\n\n## 2. Two {#sec-2}\n\nC.\n")
	wantChanged(t, "a revision edited since", land(old), "P1-SPEC-1")

	// Sections that moved, and one that names a rule the spec did not arrange yet
	draftRule(t, s, 4, "Draft 4.")
	update("# T\n\nIntro.\n\n## 1. Two {#sec-1}\n\nC.\n\n## 2. One {#sec-2}\n\nA.\n\n### 2.1 Sub {#sec-2.1}\n\nB.\n\n## 3. Own {#sec-3 rule=P1-REQ-4}\n\nX.\n")
	old = read("P1-REQ-3", "P1-REQ-1", "P1-REQ-2", "P1-REQ-4")

	if _, err := s.AcceptRule(t.Context(), "P1", 1, model.AcceptRuleInput{}, "stig"); err != nil {
		t.Fatal(err)
	}
	wantChanged(t, "a spec that moved on beneath its revision", land(old), "P1-SPEC-1")
	draftRule(t, s, 1, "Draft 1 again.")
	for n, want := range map[int64]string{1: "draft v3", 2: "draft v2", 3: "draft v2", 4: "draft v2"} {
		if got := ruleAt(t, s, n); got != want {
			t.Errorf("after the refusals rule %d is %s, want %s", n, got, want)
		}
	}
	if _, err := s.AcceptRule(t.Context(), "P1", 1, model.AcceptRuleInput{}, "stig"); err != nil {
		t.Fatal(err)
	}
	old = func() model.AcceptDocInput {
		rules, text, err := s.RevisionDrafts(t.Context(), a)
		if err != nil || slices.Contains(rules, "P1-REQ-1") {
			t.Errorf("rule 1 has no newer draft, but landing accepts one: %v, %v", rules, err)
		}
		return model.AcceptDocInput{Version: docVersions(t, s, a)[0], SHA256: TextSHA256(text)}
	}()
	if err := land(old); err != nil {
		t.Fatalf("land the revision as read: %v", err)
	}
	wantTextInForce(t, s, a, old)
	for n, want := range map[int64]string{1: "accepted v3", 2: "accepted v2", 3: "accepted v2", 4: "accepted v2"} {
		if got := ruleAt(t, s, n); got != want {
			t.Errorf("rule %d is %s, want %s", n, got, want)
		}
	}
	wantChanged(t, "a revision that has landed", land(old), "P1-SPEC-1")
}

func TestDecideApprovalAsShown(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	spec := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	text := func() string { return docAsRead(t, s, spec.ID).SHA256 }
	now := s.Now()
	var pr, doc int64
	if err := s.Tx(t.Context(), func(tx *sql.Tx) error {
		pr = openApprovalOf(t, tx, now, "pr", "acme/site#7", "aaa111")
		doc = openApprovalOf(t, tx, now, "doc", DocEntityID(spec.ID), "1")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	decide := func(in DecideInput) error {
		return s.Tx(t.Context(), func(tx *sql.Tx) error {
			in.ActorID, in.HumanSession, in.Note, in.Now = "ada", true, "read it", now
			_, err := DecideApproval(tx, in)
			return err
		})
	}
	state := func(id int64) string {
		a, err := s.GetApproval(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return a.State + "@" + a.SubjectRevision
	}

	if err := s.Tx(t.Context(), func(tx *sql.Tx) error {
		_, _, err := DesignateRevision(tx, now, "pr", "acme/site#7", "bbb222")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	read := text()
	draftRule(t, s, 3, "C, rewritten.")
	for _, verdict := range []string{"approve", "request_changes", "reject"} {
		wantChanged(t, verdict+" a pull request with new commits", decide(DecideInput{ApprovalID: pr, Decision: verdict, Revision: "aaa111"}), "acme/site#7")
		wantChanged(t, verdict+" a spec whose rule changed", decide(DecideInput{ApprovalID: doc, Decision: verdict, Revision: "1", TextSHA256: read}), "P1-SPEC-1")
	}
	if state(pr) != "awaiting@bbb222" || state(doc) != "awaiting@1" {
		t.Errorf("after the refusals: %s and %s, want both awaiting", state(pr), state(doc))
	}
	if err := decide(DecideInput{ApprovalID: pr, Decision: "approve", Revision: "bbb222"}); err != nil {
		t.Errorf("approve the commit shown: %v", err)
	}
	if err := decide(DecideInput{ApprovalID: doc, Decision: "approve", Revision: "1", TextSHA256: text()}); err != nil {
		t.Errorf("approve the text shown: %v", err)
	}
	if err := decide(DecideInput{ApprovalID: pr, Decision: "approve", Revision: "aaa111"}); !errors.Is(err, ErrApprovalResolved) {
		t.Errorf("a second decision: %v, want ErrApprovalResolved", err)
	}
}

// TestNewCommitWaitsForADecision: a pull request's new commit that arrives while
// its approval is being decided leaves the decision on the commit it was about.
func TestNewCommitWaitsForADecision(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	now := s.Now()
	var id int64
	if err := s.Tx(t.Context(), func(tx *sql.Tx) error {
		id = openApprovalOf(t, tx, now, "pr", "acme/site#7", "aaa111")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	deciding := mustBegin(t, s)
	if _, err := DecideApproval(deciding, DecideInput{ApprovalID: id, Decision: "approve", ActorID: "ada", HumanSession: true, Revision: "aaa111", Now: now}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- s.Tx(t.Context(), func(tx *sql.Tx) error {
			_, _, err := DesignateRevision(tx, now, "pr", "acme/site#7", "bbb222")
			return err
		})
	}()
	waitForLock(t, s)
	if err := deciding.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	rows, err := s.db.Query(`SELECT state || '@' || subject_revision FROM approvals ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := scanColumn[string](rows, "approvals")
	if err != nil || strings.Join(got, " ") != "approved@aaa111 awaiting@bbb222" {
		t.Errorf("approvals = %v (%v), want the decision on the old commit and a new row for the new one", got, err)
	}
}

func TestRecordDecisionAsRead(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	task := decisionTask(t, s)
	poseOn(t, s, task.ID, "q1", "yes_no")
	read := func() string {
		d, err := s.GetDecision(t.Context(), task.ID, "q1")
		if err != nil {
			t.Fatal(err)
		}
		return DecisionSHA256(*d)
	}
	answer := func(sha string) error {
		_, err := s.RecordDecision(t.Context(), task.ID, "q1", "stig", model.AnswerDecisionInput{DecisionAnswer: answerFor("yes_no"), SHA256: sha})
		return err
	}
	old := read()
	group := "elsewhere"
	if _, err := s.EditDecision(t.Context(), task.ID, "q1", "stig", model.DecisionInput{Group: &group}); err != nil {
		t.Fatal(err)
	}
	if read() != old {
		t.Error("moving a question to another group changed what it asks")
	}
	if _, err := s.EditDecision(t.Context(), task.ID, "q1", "stig", model.DecisionInput{Question: "The opposite?"}); err != nil {
		t.Fatal(err)
	}
	wantChanged(t, "a question reworded since", answer(old), "the question")
	if d, err := s.GetDecision(t.Context(), task.ID, "q1"); err != nil || d.Answer != nil {
		t.Errorf("after the refusal the question has the answer %+v (%v)", d.Answer, err)
	}
	if err := answer(read()); err != nil {
		t.Errorf("answer to the question read again: %v", err)
	}
}

// openApprovalOf asks for a decision on one revision of an entity.
func openApprovalOf(t *testing.T, tx *sql.Tx, now time.Time, kind, id, revision string) int64 {
	t.Helper()
	mustInsertAwaiting(t, tx, now, kind, id, revision, nil, nil)
	return mustOpenApproval(t, tx, kind, id).ID
}

// TestDecisionKnowsTheOneBefore: two people hold the role an approval asks for,
// and one decides from what they read before the other did. That decision is
// refused, also when the other one is only being recorded as it comes in, and
// the same person's own is recorded once (WL-REQ-1925).
func TestDecisionKnowsTheOneBefore(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	if err := s.CreateActor(t.Context(), "ada", "human", "Ada", false); err != nil {
		t.Fatal(err)
	}
	del, err := createDeliverable(s, DeliverableInput{ProjectID: "horndb", Name: "the report"})
	if err != nil {
		t.Fatal(err)
	}
	var signOff, impact int64
	if err := s.Tx(t.Context(), func(tx *sql.Tx) error {
		signOff = openApprovalID(t, tx, "deliverable", del.ID, "rev1", "lane")
		impact = impactFixture(t, tx, "acme/up#16", "acme/dep#16", "ada")
		mustNote(t, tx, impact)
		// stig approved the dependent too, so either may answer
		_, err := InsertAwaitingApproval(tx, taskTestNow, "pr", "acme/dep#16", "dep-a", "second", nil, nil, nil)
		if err != nil {
			return err
		}
		a, err := OpenApprovalForLane(tx, "pr", "acme/dep#16", "second")
		if err != nil {
			return err
		}
		stig := "stig"
		return ResolveApproval(tx, a.ID, "approved", &stig, taskTestNow)
	}); err != nil {
		t.Fatal(err)
	}
	row := func(id int64) *Approval {
		t.Helper()
		a, err := s.GetApproval(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	in := func(id int64, who, decision, note, seen string) DecideInput {
		return DecideInput{ApprovalID: id, Decision: decision, ActorID: who, Note: note, DecisionSHA256: seen, HumanSession: true, Now: taskTestNow}
	}
	decide := func(in DecideInput) error {
		return s.Tx(t.Context(), func(tx *sql.Tx) error {
			_, err := DecideApproval(tx, in)
			return err
		})
	}

	for name, tc := range map[string]struct {
		id              int64
		what, why, mine string
	}{
		"a deliverable's sign-off": {signOff, del.ID,
			"Ada asked for changes to the report after you read it: “cite the source”", "you already asked for changes to the report: “cite the source”"},
		"an impact review": {impact, "acme/dep#16",
			"Ada said after you read it that the approval of acme/dep#16 no longer holds: “cite the source”", "you already said that the approval of acme/dep#16 no longer holds: “cite the source”"},
	} {
		read := row(tc.id).DecisionSHA256
		if read == "" {
			t.Fatalf("%s that is open does not say what stands on it", name)
		}
		tx := mustBegin(t, s)
		first := in(tc.id, "ada", "request_changes", "cite the source", read)
		first.EventID = decidedEvent(t, tx)
		if _, err := DecideApproval(tx, first); err != nil {
			t.Fatal(err)
		}
		answered := make(chan error, 1)
		go func() { answered <- decide(in(tc.id, "stig", "approve", "", read)) }()
		waitForLock(t, s)
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		refused := func(what string, err error, why string) {
			t.Helper()
			var changed *ChangedError
			if !errors.As(err, &changed) || *changed != (ChangedError{Act: "recorded", What: tc.what, Why: why}) {
				t.Errorf("%s: %s: %#v, want a ChangedError on %s because %s", name, what, err, tc.what, why)
			}
			if a := row(tc.id); a.State != "changes_requested" || *a.ResolvingActor != "ada" || *a.DecisionNote != "cite the source" {
				t.Fatalf("%s: %s left %+v", name, what, a)
			}
		}
		refused("another person's approval", <-answered, tc.why)
		refused("their own approval", decide(in(tc.id, "ada", "approve", "", read)), tc.mine)
		var again *AlreadyDecidedError
		if err := decide(in(tc.id, "ada", "request_changes", " cite the source\n", read)); !errors.As(err, &again) || again.Approval.State != "changes_requested" {
			t.Errorf("%s: the same decision again: %v, want an AlreadyDecidedError", name, err)
		}
	}

	// Both at once: one is recorded, and the other hears of it.
	for round := range 20 {
		if _, err := s.db.Exec(`UPDATE approvals SET state = 'awaiting', resolving_actor = NULL, resolved_at = NULL, decision_note = NULL WHERE id = $1`, signOff); err != nil {
			t.Fatal(err)
		}
		read := row(signOff).DecisionSHA256
		ada, stig := make(chan error, 1), make(chan error, 1)
		go func() { ada <- decide(in(signOff, "ada", "request_changes", "cite", read)) }()
		go func() { stig <- decide(in(signOff, "stig", "approve", "", read)) }()
		adaErr, stigErr := <-ada, <-stig
		a := row(signOff)
		won, lost, state := adaErr, stigErr, "changes_requested"
		if *a.ResolvingActor == "stig" {
			won, lost, state = stigErr, adaErr, "approved"
		}
		if won != nil || !errors.As(lost, new(*ChangedError)) || a.State != state {
			t.Fatalf("round %d: %+v after ada's %v and stig's %v", round, a, adaErr, stigErr)
		}
	}
}

// TestReviewOpenedAgainIsAnotherQuestion: on a pull request, which no flow
// governs, an impact answer opens the approval again too. The approver's own
// decision sent again waits for that answer when it is just being recorded, and
// is refused (WL-REQ-1925).
func TestReviewOpenedAgainIsAnotherQuestion(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	if err := s.CreateActor(t.Context(), "ada", "human", "Ada", false); err != nil {
		t.Fatal(err)
	}
	review := func() *Approval {
		t.Helper()
		rows, err := s.ListApprovalsForEntityCtx(t.Context(), "pr", "acme/dep#17")
		if err != nil {
			t.Fatal(err)
		}
		return &rows[slices.IndexFunc(rows, func(a Approval) bool { return a.ReviewKind == "review" })]
	}
	never := ReviewDecisionSHA256(&Approval{State: "awaiting"}, 0)
	approve := func(seen string) error {
		return s.Tx(t.Context(), func(tx *sql.Tx) error {
			_, err := DecideApproval(tx, DecideInput{ApprovalID: review().ID, Decision: "approve", ActorID: "ada", DecisionSHA256: seen, HumanSession: true, Now: taskTestNow})
			return err
		})
	}
	var impact int64
	if err := s.Tx(t.Context(), func(tx *sql.Tx) error {
		impact = impactFixture(t, tx, "acme/up#17", "acme/dep#17", "ada")
		mustNote(t, tx, impact)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := approve(never); !errors.As(err, new(*AlreadyDecidedError)) {
		t.Fatalf("the approval sent again: %v, want an AlreadyDecidedError", err)
	}

	// The answer is recorded while the approval comes in once more.
	answered, sent := make(chan struct{}), make(chan error, 1)
	go func() {
		<-answered
		sent <- approve(never)
	}()
	payload, err := EventPayload(map[string]any{"approval_id": impact, "decision": "request_changes", "actor": "ada", "note": "One table moved.", "review_kind": "impact"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RecordEvent(t.Context(), "web", "answer-17", "approval.decided", payload, func(tx *sql.Tx, eventID int64) error {
		if _, err := DecideApproval(tx, DecideInput{ApprovalID: impact, Decision: "request_changes", ActorID: "ada", Note: "One table moved.", Now: taskTestNow, EventID: eventID}); err != nil {
			return err
		}
		close(answered)
		waitForLock(t, s)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := ChangedError{Act: "recorded", What: "acme/dep#17",
		Why: "you already said that the approval of acme/dep#17 no longer holds, so it is asked for again: “One table moved.”"}
	for _, err := range []error{<-sent, approve(never)} {
		var changed *ChangedError
		if !errors.As(err, &changed) || *changed != want {
			t.Errorf("the approval from before = %#v, want %#v", err, want)
		}
	}
	a := review()
	if a.State != "awaiting" || a.DecisionSHA256 == never {
		t.Fatalf("the review that was opened again = %+v", a)
	}
	if err := approve(a.DecisionSHA256); err != nil {
		t.Errorf("the approval given again: %v", err)
	}
}
