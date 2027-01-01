package store

import (
	"database/sql"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// wantSettled asserts the settled open reviews are exactly ids.
func wantSettled(t *testing.T, s *Store, when string, ids ...string) {
	t.Helper()
	got, err := s.SettledReviewTasks(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(ids)
	slices.Sort(got)
	if !slices.Equal(got, ids) {
		t.Errorf("%s: settled = %v, want %v", when, got, ids)
	}
}

func requestApproval(t *testing.T, s *Store, docID int64, version int) {
	t.Helper()
	if err := s.Tx(t.Context(), func(tx *sql.Tx) error {
		return RequestDocApproval(tx, s.Now(), docID, version)
	}); err != nil {
		t.Fatal(err)
	}
}

func decideLane(t *testing.T, s *Store, docID int64, lane, decision string) {
	t.Helper()
	if err := s.Tx(t.Context(), func(tx *sql.Tx) error {
		a, err := OpenApprovalForLane(tx, "doc", DocEntityID(docID), lane)
		if err != nil {
			return err
		}
		_, err = DecideApproval(tx, DecideInput{ApprovalID: a.ID, Decision: decision, ActorID: lane, Note: "why", Now: s.Now()})
		return err
	}); err != nil {
		t.Fatalf("%s by %s on doc %d: %v", decision, lane, docID, err)
	}
}

func docReviewTask(t *testing.T, s *Store, docID, rule int64, version int) string {
	t.Helper()
	return createTask(t, s, s.Now(), TaskInput{ProjectID: "p1", Kind: "review", Priority: "medium",
		Title: "Review", CreatedBy: "stig", AboutDoc: docID, AboutRule: rule, AboutRuleVersion: version}).ID
}

// TestSettledDocReview: a changes_requested decision settles nothing, an
// approval on the current version does, and so does an accept with no
// approvals. A re-review of a document that is already accepted waits for its
// own approval (WL-REQ-1929).
func TestSettledDocReview(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	approved := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "a", Body: ruleDocV1, CreatedBy: "stig"})
	assignDocReviewers(t, s, approved.ID, []string{"ada"})
	task := docReviewTask(t, s, approved.ID, 0, 0)
	createTask(t, s, s.Now(), TaskInput{ProjectID: "p1", Kind: "review", Priority: "medium", Title: "About nothing", CreatedBy: "stig"})
	requestApproval(t, s, approved.ID, 1)
	wantSettled(t, s, "awaiting")
	decideLane(t, s, approved.ID, "ada", "request_changes")
	wantSettled(t, s, "changes requested")
	decideLane(t, s, approved.ID, "ada", "approve")
	wantSettled(t, s, "approved", task)

	plain := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "plan", Slug: "b", Body: "---\nstatus: draft\n---\n# Plan\n", CreatedBy: "stig"})
	if _, err := s.db.Exec(`UPDATE docs SET status = 'accepted' WHERE id = $1`, plain.ID); err != nil {
		t.Fatal(err)
	}
	rereview := docReviewTask(t, s, plain.ID, 0, 0)
	wantSettled(t, s, "already accepted when the review was minted", task)
	assignDocReviewers(t, s, plain.ID, []string{"ada"})
	requestApproval(t, s, plain.ID, 1)
	wantSettled(t, s, "re-review awaiting", task)
	decideLane(t, s, plain.ID, "ada", "approve")
	wantSettled(t, s, "re-review approved", task, rereview)

	accepted := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "c", Body: specBody, CreatedBy: "stig"})
	third := docReviewTask(t, s, accepted.ID, 0, 0)
	if _, _, err := acceptDoc(t, s, accepted.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	wantSettled(t, s, "accepted", task, rereview, third)

	rejected := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "d", Body: specBody, CreatedBy: "stig"})
	assignDocReviewers(t, s, rejected.ID, []string{"ada", "stig"})
	fourth := docReviewTask(t, s, rejected.ID, 0, 0)
	requestApproval(t, s, rejected.ID, 1)
	decideLane(t, s, rejected.ID, "ada", "reject")
	wantSettled(t, s, "rejected while stig is awaited", task, rereview, third, fourth)
	// A review minted after the rejection asks for a newer decision.
	createTask(t, s, s.Now().Add(time.Minute), TaskInput{ProjectID: "p1", Kind: "review", Priority: "medium",
		Title: "Later", CreatedBy: "stig", AboutDoc: rejected.ID})
	wantSettled(t, s, "rejected before the task was minted", task, rereview, third, fourth)
	if err := s.Tx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE docs SET version = version + 1 WHERE id = $1`, rejected.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	wantSettled(t, s, "rejection of an older version", task, rereview, third)
}

// TestSettledRuleReview: the review an accepted rule version mints settles
// when the approval the accept requested is approved or rejected, whatever the accepting
// actor's own lane says, and a review about a rule and a document waits for
// both (WL-REQ-1929).
func TestSettledRuleReview(t *testing.T) {
	t.Parallel()
	for _, decision := range []string{"approve", "reject"} {
		t.Run(decision, func(t *testing.T) {
			t.Parallel()
			testSettledRuleReview(t, decision)
		})
	}
}

func testSettledRuleReview(t *testing.T, decision string) {
	s := openDocStore(t)
	spec := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "stig"})
	if _, _, err := acceptDoc(t, s, spec.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	// Only a rule arranged in several specs mints a review (WL-REQ-1679).
	acceptSpecArranging(t, s, "P1-REQ-1")
	assignDocReviewers(t, s, spec.ID, []string{"ada", "stig"})
	setRuleOwner(t, s, "P1", 1, "stig")
	if err := editRule(t, s, "P1", 1, model.EditRuleInput{Heading: "One", Body: "A narrowed."}, "stig"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AcceptRule(t.Context(), "P1", 1, model.AcceptRuleInput{Substantive: true}, "stig"); err != nil {
		t.Fatal(err)
	}
	var task string
	if err := s.db.QueryRow(`SELECT id FROM tasks WHERE kind = 'review'`).Scan(&task); err != nil {
		t.Fatal(err)
	}
	wantSettled(t, s, "awaiting ada")
	decideLane(t, s, spec.ID, "ada", "request_changes")
	wantSettled(t, s, "changes requested")

	other := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "o", Body: specBody, CreatedBy: "stig"})
	if _, err := s.db.Exec(`UPDATE tasks SET about_doc = $1 WHERE id = $2`, other.ID, task); err != nil {
		t.Fatal(err)
	}
	decideLane(t, s, spec.ID, "ada", decision)
	wantSettled(t, s, "one subject of two settled")
	if _, _, err := acceptDoc(t, s, other.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	wantSettled(t, s, "both settled", task)
}

// TestSettledChangeReview: a reviewer's task over a change settles when the
// change's review closes (WL-REQ-1929).
func TestSettledChangeReview(t *testing.T) {
	t.Parallel()
	s := reviewFixture(t)
	task := createTask(t, s, taskTestNow, defaultTaskInput())
	if err := setTaskReviewers(t, s, task.ID, []string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(t.Context(), task.ID, "stig", "host:/wt", 0); err != nil {
		t.Fatal(err)
	}
	r, err := openChangeReview(t, s, model.OpenReviewInput{Task: task.ID, BaseRef: changeSHA}, "stig")
	if err != nil {
		t.Fatal(err)
	}
	wantSettled(t, s, "review open")
	var ids []string
	out, _, err := s.ListEdges(t.Context(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range out {
		ids = append(ids, e.ToTask)
	}
	if len(ids) != 2 {
		t.Fatalf("review tasks = %v, want 2", ids)
	}
	if _, _, err := s.RecordEvent(t.Context(), "cli", nextExt(t), "review.close", nil, func(tx *sql.Tx, eventID int64) error {
		return CloseReview(tx, taskTestNow, r.ID, "merged", eventID)
	}); err != nil {
		t.Fatal(err)
	}
	wantSettled(t, s, "review closed", ids...)
}

// TestCompleteSettledReview: completing closes the lease and logs the causing
// event, and an unsettled task is refused.
func TestCompleteSettledReview(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	doc := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "a", Body: ruleDocV1, CreatedBy: "stig"})
	task := docReviewTask(t, s, doc.ID, 0, 0)
	if _, err := s.Claim(t.Context(), task, "stig", "host:/wt", 0); err != nil {
		t.Fatal(err)
	}
	complete := func() error {
		_, _, err := s.RecordEvent(t.Context(), "watcher", nextExt(t), "task.completed", nil, func(tx *sql.Tx, eventID int64) error {
			return CompleteSettledReview(tx, s.Now(), task, 77, eventID)
		})
		return err
	}
	if err := complete(); !errors.Is(err, ErrBadTransition) {
		t.Errorf("completing an unsettled review: %v, want ErrBadTransition", err)
	}
	if _, _, err := acceptDoc(t, s, doc.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	if err := complete(); err != nil {
		t.Fatal(err)
	}
	if got := changeTaskState(t, s, task); got != "completed" {
		t.Errorf("state = %s, want completed", got)
	}
	if _, err := s.ActiveLease(t.Context(), task); !errors.Is(err, ErrNotFound) {
		t.Errorf("lease after completion: %v, want ErrNotFound", err)
	}
	var notes int
	if err := s.db.QueryRow(`SELECT count(*) FROM state_log WHERE entity_kind = 'task' AND entity_id = $1
		AND change->>'field' = 'message' AND change->>'new' LIKE '%event 77.'`, task).Scan(&notes); err != nil {
		t.Fatal(err)
	}
	if notes != 1 {
		t.Errorf("messages naming event 77 = %d, want 1", notes)
	}
	wantSettled(t, s, "completed")
}
