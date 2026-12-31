package store

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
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

// TestWithdrawalLeavesTheReviewsNobodyAskedFor: the review a pull request
// brings along and the one a document's reviewer list asks for stay as they
// are, also in the lane of the sign-off that is withdrawn (WL-REQ-1607).
func TestWithdrawalLeavesTheReviewsNobodyAskedFor(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	doc := mustCreateDoc(t, s, DocInput{
		Project: "p1", Kind: "spec", Number: 172, Slug: "172-withdrawn", Body: patchSpecBody, CreatedBy: "stig", Status: "draft",
	})
	ada := "ada"
	for _, c := range []struct{ kind, id, lane, own, asked string }{
		{"pr", "acme/site#7", "", "aaa111", ""},
		{"pr", "acme/site#7", "", "aaa111", "aaa000"},
		{"doc", DocEntityID(doc.ID), "ada", "2", "1"},
	} {
		for _, state := range []string{"awaiting", "changes_requested", "approved"} {
			for _, askedFirst := range []bool{true, false} {
				tx := mustBegin(t, s)
				now := time.Now().UTC()
				insert := func(revision string, by *string) {
					t.Helper()
					if _, err := InsertAwaitingApproval(tx, now, c.kind, c.id, revision, c.lane, nil, nil, by); err != nil {
						t.Fatal(err)
					}
				}
				if askedFirst {
					insert(c.asked, &ada)
				}
				insert(c.own, nil)
				if !askedFirst {
					insert(c.asked, &ada)
				}
				if state != "awaiting" {
					mustResolve(t, tx, idAt(t, tx, c.kind, c.id, c.own), state, now)
				}
				withdraw(t, tx, idAt(t, tx, c.kind, c.id, c.asked), ada)
				rows, err := ListApprovalsForEntity(tx, c.kind, c.id)
				if err != nil {
					t.Fatal(err)
				}
				if len(rows) != 1 || rows[0].State != state || rows[0].SubjectRevision != c.own {
					t.Fatalf("%s, own row %s, asked first %v: rows = %+v", c.id, state, askedFirst, rows)
				}
				if gone, err := isWithdrawn(tx, rows[0].ID); err != nil || gone {
					t.Errorf("%s: the %s own row counts as withdrawn (%v)", c.id, state, err)
				}
				if err := tx.Rollback(); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

// TestOneLaneAskedOfTwo: sign-offs without a name once shared the lane "", at
// different versions, also when they asked different people. Each is still one
// of its own: found by whom it asks, withdrawn alone, and moved alone.
func TestOneLaneAskedOfTwo(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	tx := mustBegin(t, s)
	now := time.Now().UTC()
	pushHead(t, tx, "ccc333")
	const pr = "acme/site#7"
	ada, editors, lawyers := "ada", "editors", "lawyers"
	for revision, role := range map[string]*string{"aaa111": &editors, "bbb222": &lawyers} {
		if _, err := InsertAwaitingApproval(tx, now, "pr", pr, revision, "", role, nil, &ada); err != nil {
			t.Fatal(err)
		}
	}
	lanes := func() string {
		t.Helper()
		var got string
		if err := tx.QueryRow(`SELECT string_agg(lane || '@' || subject_revision, ', ' ORDER BY subject_revision, lane) FROM approvals
			WHERE created_by IS NOT NULL`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	facts, err := withdrawalFacts(t.Context(), tx, ada, []int64{idAt(t, tx, "pr", pr, "aaa111")})
	if err != nil || facts[idAt(t, tx, "pr", pr, "aaa111")].newer != "" {
		t.Errorf("the editors' facts = %+v, %v, want no newer one", facts, err)
	}
	ask := func(role string) {
		t.Helper()
		if _, added, err := RequireByHand(tx, now, model.RequireApprovalInput{EntityKind: "pr", EntityID: pr, Role: role}, ada); err != nil || !added {
			t.Fatalf("ask the %s = %v, %v", role, added, err)
		}
	}
	ask(lawyers)
	withdraw(t, tx, idAt(t, tx, "pr", pr, "bbb222"), ada)
	if got := lanes(); got != "@aaa111, by-hand@ccc333" {
		t.Errorf("after the old one of the lawyers = %q", got)
	}

	// The pull request's own review makes room for them all.
	if _, err := InsertAwaitingApproval(tx, now, "pr", pr, "ccc333", "", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := DesignateRevision(tx, now, "pr", pr, "ddd444"); err != nil {
		t.Fatal(err)
	}
	if got := lanes(); got != "by-hand@ddd444, by-hand/role:editors@ddd444" {
		t.Errorf("after a push = %q", got)
	}
}

// TestAnswersOutliveAWithdrawal: changes asked for on a commit cannot be
// withdrawn there, also once a force push brings that commit back. A refusal
// newer than what is withdrawn goes on asking, an older one does not.
func TestAnswersOutliveAWithdrawal(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	tx := mustBegin(t, s)
	now := time.Now().UTC()
	pushHead(t, tx, "aaa111")
	const pr = "acme/site#7"
	ada := "ada"
	ask := func(revision string) int64 {
		t.Helper()
		a, added, err := RequireByHand(tx, now, model.RequireApprovalInput{EntityKind: "pr", EntityID: pr, Lane: "legal", Role: "editors", Revision: revision}, ada)
		if err != nil || !added {
			t.Fatalf("ask at %q = %v, %v", revision, added, err)
		}
		return a.ID
	}
	refuse := func(id int64) {
		t.Helper()
		if _, err := tx.Exec(`UPDATE approvals SET state = 'changes_requested', resolving_actor = $1, resolved_at = $2 WHERE id = $3`, ada, now, id); err != nil {
			t.Fatal(err)
		}
	}
	push := func(revision, want string) {
		t.Helper()
		if _, _, err := DesignateRevision(tx, now, "pr", pr, revision); err != nil {
			t.Fatal(err)
		}
		var got string
		if err := tx.QueryRow(`SELECT string_agg(state || '@' || subject_revision, ', ' ORDER BY id) FROM approvals`).Scan(&got); err != nil || got != want {
			t.Fatalf("after %s = %q, %v, want %q", revision, got, err, want)
		}
	}
	check := func(id int64) error {
		t.Helper()
		a, err := scanApproval(tx.QueryRow(`SELECT `+approvalColumns+` FROM approvals WHERE id = $1`, id))
		if err != nil {
			t.Fatal(err)
		}
		facts, err := withdrawalFacts(t.Context(), tx, ada, []int64{id})
		if err != nil {
			t.Fatal(err)
		}
		return CheckWithdrawal(a, facts[id], ada, false)
	}

	first := ask("")
	refuse(first)
	push("bbb222", "changes_requested@bbb222")
	if err := check(first); err != nil {
		t.Errorf("on the next commit = %v", err)
	}
	push("aaa111", "changes_requested@aaa111")
	if err := check(first); !errors.Is(err, ErrProcess) {
		t.Errorf("back on the commit it was refused on = %v, want ErrProcess", err)
	}

	second := ask("ccc333")
	withdraw(t, tx, second, ada)
	push("ddd444", "changes_requested@aaa111")

	third := ask("ddd444")
	refuse(ask("eee555"))
	withdraw(t, tx, third, ada)
	push("fff666", "changes_requested@aaa111, changes_requested@fff666")
}

// TestAskBesideAnImpactQuestion: a question about an earlier approval has the
// lane "" as well, and is never the sign-off somebody gets for asking.
func TestAskBesideAnImpactQuestion(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	doc := DocEntityID(mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Number: 1, Slug: "001-pump", Body: specBody, CreatedBy: "ada"}).ID)
	tx := mustBegin(t, s)
	var question int64
	if err := tx.QueryRow(`INSERT INTO approvals (entity_kind, entity_id, subject_revision, lane, state, review_kind, created_at)
		VALUES ('doc', $1, '1', '', 'awaiting', 'impact', now()) RETURNING id`, doc).Scan(&question); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"", "editors"} {
		a, added, err := RequireByHand(tx, time.Now(), model.RequireApprovalInput{EntityKind: "doc", EntityID: doc, Role: role}, "ada")
		if err != nil || !added || a.ID == question || a.ReviewKind != "review" {
			t.Errorf("asked %q = %+v, %v, %v, want a sign-off of its own", role, a, added, err)
		}
	}
}

func idAt(t *testing.T, tx *sql.Tx, kind, id, revision string) (row int64) {
	t.Helper()
	if err := tx.QueryRow(`SELECT id FROM approvals WHERE entity_kind = $1 AND entity_id = $2 AND subject_revision = $3`,
		kind, id, revision).Scan(&row); err != nil {
		t.Fatal(err)
	}
	return row
}
