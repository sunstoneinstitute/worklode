package store

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestDecideApprovalNote is WL-REQ-1847: a request for changes and a rejection
// each say why, an approval may, and the row keeps the last decision's note.
func TestDecideApprovalNote(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t) // project "horndb", actor "stig"
	del, err := createDeliverable(s, DeliverableInput{ProjectID: "horndb", Name: "the report"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		decision, note, state, stored string
		err                           error
	}{
		{"approve", "", "approved", "", nil},
		{"approve", " well argued ", "approved", "well argued", nil},
		{"request_changes", "", "awaiting", "", ErrNoDecisionNote},
		{"request_changes", " \n", "awaiting", "", ErrNoDecisionNote},
		{"request_changes", "cite the source", "changes_requested", "cite the source", nil},
		{"reject", "", "awaiting", "", ErrNoDecisionNote},
		{"reject", "out of scope", "rejected", "out of scope", nil},
	} {
		t.Run(tc.decision+" "+tc.note, func(t *testing.T) {
			tx := mustBegin(t, s)
			id := openApprovalID(t, tx, "deliverable", del.ID, "rev1", "lane")
			got, err := DecideApproval(tx, DecideInput{
				ApprovalID: id, Decision: tc.decision, ActorID: "stig", Note: tc.note, Now: taskTestNow,
			})
			if !errors.Is(err, tc.err) {
				t.Fatalf("err = %v, want %v", err, tc.err)
			}
			row := approvalRowByID(t, tx, id)
			if row.State != tc.state || noteText(row) != tc.stored {
				t.Errorf("row = %s %q, want %s %q", row.State, noteText(row), tc.state, tc.stored)
			}
			if tc.err == nil && noteText(got) != tc.stored {
				t.Errorf("returned note = %q, want %q", noteText(got), tc.stored)
			}
		})
	}
}

// TestDecisionNoteFollowsTheDecision: a second decision replaces the note, and
// a row that goes back to awaiting, or takes a verdict from GitHub that gives
// none, keeps no note of a decision that no longer stands.
func TestDecisionNoteFollowsTheDecision(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	del, err := createDeliverable(s, DeliverableInput{ProjectID: "horndb", Name: "the report"})
	if err != nil {
		t.Fatal(err)
	}
	tx := mustBegin(t, s)
	id := openApprovalID(t, tx, "deliverable", del.ID, "rev1", "lane")
	decide := func(decision, note string) {
		t.Helper()
		if _, err := DecideApproval(tx, DecideInput{
			ApprovalID: id, Decision: decision, ActorID: "stig", Note: note, Now: taskTestNow,
		}); err != nil {
			t.Fatal(err)
		}
	}
	want := func(state, note string) {
		t.Helper()
		if a := approvalRowByID(t, tx, id); a.State != state || noteText(a) != note {
			t.Errorf("row = %s %q, want %s %q", a.State, noteText(a), state, note)
		}
	}

	decide("request_changes", "cite the source")
	decide("request_changes", "the second table too")
	want("changes_requested", "the second table too")
	if err := ReopenApproval(tx, id); err != nil {
		t.Fatal(err)
	}
	want("awaiting", "")
	decide("request_changes", "still no source")
	if err := ResolveApproval(tx, id, "changes_requested", nil, taskTestNow); err != nil {
		t.Fatal(err)
	}
	want("changes_requested", "")
	decide("approve", "")
	want("approved", "")
}

// TestReviewDecisionSHA256: only a review of a document, a task or a pull
// request says which decision stands on it.
func TestReviewDecisionSHA256(t *testing.T) {
	t.Parallel()
	for _, a := range []Approval{{EntityKind: "deliverable", ReviewKind: "review"}, {EntityKind: "pr", ReviewKind: "impact"}} {
		if got := ReviewDecisionSHA256(&a); got != "" {
			t.Errorf("%s %s = %q, want nothing", a.EntityKind, a.ReviewKind, got)
		}
	}
	ada, why, other := "ada", "Cite it", "Cite both"
	seen := map[string]bool{}
	for _, a := range []Approval{
		{State: "awaiting"},
		{State: "changes_requested", DecisionNote: &why},
		{State: "changes_requested", ResolvingActor: &ada, DecisionNote: &why},
		{State: "changes_requested", ResolvingActor: &ada, DecisionNote: &other},
		{State: "approved", ResolvingActor: &ada, DecisionNote: &other},
	} {
		a.EntityKind, a.ReviewKind = "doc", "review"
		seen[ReviewDecisionSHA256(&a)] = true
	}
	if len(seen) != 5 || seen[""] {
		t.Errorf("five decisions have the hashes %v", seen)
	}
}

func approvalRowByID(t *testing.T, tx *sql.Tx, id int64) *model.Approval {
	t.Helper()
	a, err := scanApproval(tx.QueryRow(`SELECT `+approvalColumns+` FROM approvals WHERE id = $1`, id))
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func noteText(a *model.Approval) string {
	if a.DecisionNote == nil {
		return ""
	}
	return *a.DecisionNote
}
