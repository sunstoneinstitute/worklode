package store

import (
	"database/sql"
	"errors"
	"fmt"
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

// docAsRead is what a page that shows document id sends back.
func docAsRead(t *testing.T, s *Store, id int64) model.AcceptDocInput {
	t.Helper()
	d, err := s.GetDoc(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return model.AcceptDocInput{Version: d.Version, SHA256: TextSHA256(string(d.Body))}
}

func acceptDocAsRead(t *testing.T, s *Store, id int64, in model.AcceptDocInput) error {
	t.Helper()
	return s.Tx(t.Context(), func(tx *sql.Tx) error {
		if err := CheckDocSeen(tx, id, in); err != nil {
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

// TestAcceptSpecLeavesDraftsItDoesNotShow: a rule the spec shows at its
// accepted version keeps the newer draft that is not in the spec's text, when
// the spec is accepted and when its revision lands.
func TestAcceptSpecLeavesDraftsItDoesNotShow(t *testing.T) {
	t.Parallel()
	s, a, _ := draftedSpecs(t)
	other := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "c", CreatedBy: "stig",
		Body: "---\nstatus: draft\n---\n# C\n\n## 1. Its own {#sec-1}\n\nY.\n"})
	if _, err := arrangeRule(t, s, other.ID, model.ArrangeRuleInput{Rule: "P1-REQ-1"}); err != nil {
		t.Fatal(err)
	}
	d, err := s.GetDoc(t.Context(), other.ID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(d.Body), "Draft 1.") {
		t.Fatalf("the draft spec shows rule 1's newer draft:\n%s", d.Body)
	}
	if err := acceptDocAsRead(t, s, other.ID, docAsRead(t, s, other.ID)); err != nil {
		t.Fatal(err)
	}
	if got := ruleAt(t, s, 1); got != "draft v2" {
		t.Errorf("after the draft spec was accepted rule 1 is %s, want draft v2", got)
	}
	if err := reviseDoc(t, s, a, "stig"); err != nil {
		t.Fatal(err)
	}
	if _, err := acceptRevision(t, s, a, "stig"); err != nil {
		t.Fatal(err)
	}
	for _, n := range []int64{2, 3} {
		if got := ruleAt(t, s, n); got != "draft v2" {
			t.Errorf("after the revision landed rule %d is %s, want draft v2", n, got)
		}
	}
	if d, err := s.GetDoc(t.Context(), a); err != nil || strings.Contains(string(d.Body), "Draft 3.") {
		t.Errorf("the landed spec shows a draft nobody accepted: %v\n%s", err, d.Body)
	}
}

func TestLandRevisionAsRead(t *testing.T) {
	t.Parallel()
	s, a, _ := draftedSpecs(t)
	if err := reviseDoc(t, s, a, "stig"); err != nil {
		t.Fatal(err)
	}
	read := func() model.AcceptDocInput {
		t.Helper()
		rev, err := s.GetDocRevision(t.Context(), a)
		if err != nil {
			t.Fatal(err)
		}
		text, err := s.RevisionText(t.Context(), rev)
		if err != nil {
			t.Fatal(err)
		}
		return model.AcceptDocInput{Version: docVersions(t, s, a)[0], SHA256: TextSHA256(text)}
	}
	check := func(in model.AcceptDocInput) error {
		return s.Tx(t.Context(), func(tx *sql.Tx) error { return CheckRevisionSeen(t.Context(), tx, a, in) })
	}
	old := read()
	if err := check(old); err != nil {
		t.Errorf("the revision as read: %v", err)
	}
	rev, err := s.GetDocRevision(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	if err := updateRevision(t, s, a, strings.Replace(rev.Body, "Intro.", "Another intro.", 1)); err != nil {
		t.Fatal(err)
	}
	wantChanged(t, "a revision edited since", check(old), "P1-SPEC-1")
	old = read()
	if _, err := s.AcceptRule(t.Context(), "P1", 1, model.AcceptRuleInput{}, "stig"); err != nil {
		t.Fatal(err)
	}
	wantChanged(t, "a spec that moved on beneath its revision", check(old), "P1-SPEC-1")
	if err := check(read()); err != nil {
		t.Errorf("the revision as read again: %v", err)
	}
	if _, err := discardRevision(t, s, a, "stig"); err != nil {
		t.Fatal(err)
	}
	wantChanged(t, "a discarded revision", check(old), "P1-SPEC-1")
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
