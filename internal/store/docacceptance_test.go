package store

import (
	"errors"
	"fmt"
	"strconv"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestSavepoint: a refusal undoes what the function wrote and leaves the rest of
// the transaction usable. Any other error is the transaction's.
func TestSavepoint(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	tx := mustBegin(t, s)
	defer tx.Rollback()
	add := func(id string, err error) func() error {
		return func() error {
			if _, xerr := tx.Exec(`INSERT INTO actors (id, kind, display_name) VALUES ($1, 'human', $1)`, id); xerr != nil {
				return xerr
			}
			return err
		}
	}
	if refused, err := Savepoint(tx, add("kept", nil)); refused != nil || err != nil {
		t.Errorf("success = %v, %v", refused, err)
	}
	why := fmt.Errorf("too deep: %w", ErrInvalidInput)
	if refused, err := Savepoint(tx, add("undone", why)); !errors.Is(refused, why) || err != nil {
		t.Errorf("refusal = %v, %v, want it refused", refused, err)
	}
	for id, want := range map[string]bool{"kept": true, "undone": false} {
		if err := checkActorExists(tx, id); (err == nil) != want {
			t.Errorf("actor %s: %v, want it there %t", id, err, want)
		}
	}
	if refused, err := Savepoint(tx, add("kept", nil)); refused != nil || err == nil {
		t.Errorf("a database error = %v, %v, want it to fail the transaction", refused, err)
	}
}

// TestDraftSettledBy: only an approved review of a draft's current version, with
// the gate of WL-REQ-1658 met, settles the draft.
func TestDraftSettledBy(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	doc := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "plan", Number: 3, Slug: "p", Body: "# P\n\nText.\n", CreatedBy: "stig"})
	a := Approval{EntityKind: "doc", EntityID: DocEntityID(doc.ID), SubjectRevision: strconv.Itoa(doc.Version), State: "approved", ReviewKind: "review"}
	settles := func(name string, change func(*Approval), want bool) {
		t.Helper()
		got := a
		change(&got)
		tx := mustBegin(t, s)
		defer tx.Rollback()
		d, err := DraftSettledBy(t.Context(), tx, &got)
		if err != nil || (d != nil) != want {
			t.Errorf("%s: %+v, %v, want settled %t", name, d, err, want)
		}
	}
	settles("approved", func(*Approval) {}, true)
	settles("rejected", func(a *Approval) { a.State = "rejected" }, false)
	settles("changes requested", func(a *Approval) { a.State = "changes_requested" }, false)
	settles("an impact review", func(a *Approval) { a.ReviewKind = "impact" }, false)
	settles("another version", func(a *Approval) { a.SubjectRevision = "7" }, false)
	settles("a task", func(a *Approval) { a.EntityKind, a.EntityID = "task", "P1-1" }, false)

	id := openDocApproval(t, s, doc.ID, doc.Version)
	settles("with an approval open", func(*Approval) {}, false)
	approveApproval(t, s, id)
	assignDocReviewers(t, s, doc.ID, []string{"ada"})
	settles("with a reviewer who has not approved", func(*Approval) {}, false)
	assignDocReviewers(t, s, doc.ID, nil)
	if _, _, err := acceptDoc(t, s, doc.ID, "stig"); err == nil {
		t.Fatal("a plan without tasks was accepted")
	}
	tx := mustBegin(t, s)
	if _, err := tx.Exec(`UPDATE docs SET status = 'accepted' WHERE id = $1`, doc.ID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	settles("an accepted document", func(*Approval) {}, false)
}

// TestDecidedAcceptance reads back what the newest decision did, and nil for an
// approval whose decision had nothing to accept.
func TestDecidedAcceptance(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	for id, payload := range map[string]string{
		"1": `{"approval_id": 1, "acceptance": {"accepted": false, "reason": "too deep"}}`,
		"2": `{"approval_id": 2}`,
	} {
		if _, _, err := s.RecordEvent(t.Context(), "cli", "decided-"+id, "approval.decided", []byte(payload), nil); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.DecidedAcceptance(t.Context(), 1)
	if err != nil || got == nil || *got != (model.DocAcceptance{Reason: "too deep"}) {
		t.Errorf("approval 1 = %+v, %v", got, err)
	}
	for _, id := range []int64{2, 3} {
		if got, err := s.DecidedAcceptance(t.Context(), id); got != nil || err != nil {
			t.Errorf("approval %d = %+v, %v, want nil", id, got, err)
		}
	}
}
