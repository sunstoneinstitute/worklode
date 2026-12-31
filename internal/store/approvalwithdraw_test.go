package store

import (
	"database/sql"
	"testing"
	"time"
)

// The rules of a withdrawal are tested through the API
// (internal/api/approvalwithdraw_test.go). These cover what it leaves behind
// on the kinds that have no versions of their own.

func withdraw(t *testing.T, tx *sql.Tx, id int64, by string) {
	t.Helper()
	eventID, err := InsertEventTx(tx, time.Now(), "cli", "approval.withdrawn", map[string]any{"approval_id": id, "actor": by})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := WithdrawSignOff(tx, WithdrawInput{ApprovalID: id, ActorID: by, Reason: "done", Now: time.Now(), EventID: eventID}); err != nil {
		t.Fatalf("withdraw approval %d: %v", id, err)
	}
}

// TestWithdrawnReviewStaysAwayFromTheNextRevision: the approval an earlier
// commit has is kept, and no later commit asks for one because of it.
func TestWithdrawnReviewStaysAwayFromTheNextRevision(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	tx := mustBegin(t, s)
	now := time.Now().UTC()
	ada := "ada"
	designate := func(revision string, want RevisionOutcome) {
		t.Helper()
		got, _, err := DesignateRevision(tx, now, "pr", "acme/site#7", revision)
		if err != nil || got != want {
			t.Fatalf("designate %s = %v, %v, want %v", revision, got, err, want)
		}
	}
	if _, err := InsertAwaitingApproval(tx, now, "pr", "acme/site#7", "aaa111", "", nil, nil, &ada); err != nil {
		t.Fatal(err)
	}
	mustResolve(t, tx, mustOpenApproval(t, tx, "pr", "acme/site#7").ID, "approved", now)
	designate("bbb222", RevisionCandidate)
	withdraw(t, tx, mustOpenApproval(t, tx, "pr", "acme/site#7").ID, ada)
	designate("ccc333", RevisionNoop)

	rows, err := ListApprovalsForEntity(tx, "pr", "acme/site#7")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].State != "approved" || rows[0].SubjectRevision != "aaa111" {
		t.Errorf("rows = %+v", rows)
	}
}

// TestWithdrawLastOpenReviewOfAPatch: the marks of a patch come off a document
// once its reviewers have approved it, also when the only one left was
// somebody nobody needs any more.
func TestWithdrawLastOpenReviewOfAPatch(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	seedDocsActor(t, s, "bob")
	spec := mustCreateDoc(t, s, DocInput{
		Project: "p1", Kind: "spec", Number: 171, Slug: "171-withdrawn", Body: patchSpecBody, CreatedBy: "stig", Status: "accepted",
	})
	assignDocReviewers(t, s, spec.ID, []string{"ada"})
	patched, _, err := patchDoc(t, s, DocPatchInput{ID: spec.ID, Body: narrowRule(patchSpecBody), Substantive: true, ActorID: "stig"})
	if err != nil {
		t.Fatalf("PatchDoc: %v", err)
	}
	act := func(f func(tx *sql.Tx)) {
		t.Helper()
		tx := mustBegin(t, s)
		f(tx)
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	bob, stig := "bob", "stig"
	ask := func(lane string) (id int64) {
		act(func(tx *sql.Tx) {
			revision, err := DefaultSubjectRevision(tx, "doc", DocEntityID(patched.ID))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := InsertAwaitingApproval(tx, time.Now(), "doc", DocEntityID(spec.ID), revision, lane, nil, &bob, &stig); err != nil {
				t.Fatal(err)
			}
			id = openApprovalID(t, tx, "doc", DocEntityID(spec.ID), revision, lane)
		})
		return id
	}

	first := ask("bob")
	act(func(tx *sql.Tx) { withdraw(t, tx, first, "stig") })
	if got := patchedAnchors(t, s, spec.ID); len(got) != 1 {
		t.Errorf("patched anchors while ada has not approved = %v", got)
	}
	second := ask("bob")
	decideDocLane(t, s, spec.ID, "ada")
	if got := patchedAnchors(t, s, spec.ID); len(got) != 1 {
		t.Errorf("patched anchors while bob has not approved = %v", got)
	}
	act(func(tx *sql.Tx) { withdraw(t, tx, second, "stig") })
	if got := patchedAnchors(t, s, spec.ID); got != nil {
		t.Errorf("patched anchors once nobody is left = %v", got)
	}
}
