// WL-REQ-124's explicit impact review, end to end: the fan-out a
// designation triggers on the entities governed by what moved, the dependent
// owner's note, and the prior approver's decision.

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

// mustApproved seeds an entity's approved review row at revision, with an
// optional role requirement — the state a dependent must be in before an
// upstream move can raise an impact question about it.
func mustApproved(t *testing.T, tx *sql.Tx, now time.Time,
	kind, entityID, revision string, role *string) {
	t.Helper()
	mustInsertAwaiting(t, tx, now, kind, entityID, revision, role, nil)
	ap := mustOpenApproval(t, tx, kind, entityID)
	mustResolve(t, tx, ap.ID, "approved", now)
}

// mustGovern records that dependent@revision references upstream@upstreamRev,
// which is what makes it a dependent for the impact fan-out.
func mustGovern(t *testing.T, tx *sql.Tx, now time.Time,
	depKind, depID, depRev, upKind, upID, upRev string) {
	t.Helper()
	if err := InsertGovernedRefs(tx, now, nil, depKind, depID, depRev,
		[]GovernedRef{{Kind: upKind, ID: upID, Revision: upRev}}); err != nil {
		t.Fatal(err)
	}
}

// impactRows returns an entity's impact-kind approvals, newest first.
func impactRows(t *testing.T, tx *sql.Tx, kind, entityID string) []Approval {
	t.Helper()
	all, err := ListApprovalsForEntity(tx, kind, entityID)
	if err != nil {
		t.Fatal(err)
	}
	var out []Approval
	for _, a := range all {
		if a.ReviewKind == "impact" {
			out = append(out, a)
		}
	}
	return out
}

// TestDesignateRevisionFansOutImpactRows: a designation raises exactly one
// impact question per dependent that already approved something, and none
// for a dependent whose own review is still open.
func TestDesignateRevisionFansOutImpactRows(t *testing.T) {
	t.Parallel()
	s := OpenTestStore(t)
	tx := mustBegin(t, s)
	now := time.Now().UTC()
	role := "science-leads"

	// The upstream: an open review row, so designating rebinds it.
	mustInsertAwaiting(t, tx, now, "pr", "acme/up#1", "up-a", nil, nil)
	// A decided dependent and an undecided one, both referencing the upstream.
	mustApproved(t, tx, now, "pr", "acme/dep#1", "dep-a", &role)
	mustInsertAwaiting(t, tx, now, "pr", "acme/dep#2", "dep-b", nil, nil)
	mustGovern(t, tx, now, "pr", "acme/dep#1", "dep-a", "pr", "acme/up#1", "up-a")
	mustGovern(t, tx, now, "pr", "acme/dep#2", "dep-b", "pr", "acme/up#1", "up-a")

	out, opened, err := DesignateRevision(tx, now, "pr", "acme/up#1", "up-b")
	if err != nil {
		t.Fatal(err)
	}
	if out != RevisionRebind {
		t.Fatalf("outcome = %v, want RevisionRebind", out)
	}
	if opened != 1 {
		t.Fatalf("opened = %d impact rows, want 1 (only the approved dependent)", opened)
	}
	got := impactRows(t, tx, "pr", "acme/dep#1")
	if len(got) != 1 {
		t.Fatalf("got %d impact rows on the approved dependent, want 1", len(got))
	}
	if want := ImpactRevision("dep-a", "acme/up#1", "up-b"); got[0].SubjectRevision != want {
		t.Errorf("subject_revision = %q, want %q", got[0].SubjectRevision, want)
	}
	if got[0].State != "awaiting" || got[0].RequiredActor != nil ||
		got[0].RequiredRole == nil || *got[0].RequiredRole != role {
		t.Errorf("unexpected impact row: %+v", got[0])
	}
	if n := len(impactRows(t, tx, "pr", "acme/dep#2")); n != 0 {
		t.Errorf("got %d impact rows on the undecided dependent, want 0", n)
	}
}

// TestDesignateRevisionAbsorbsIntoOpenImpactRow: one open impact question per
// dependent, whatever the upstream does next. Both paths are pinned — a
// genuinely new upstream head (which varies subject_revision, so ON CONFLICT
// alone would not catch it) and a redelivery of the head already recorded.
func TestDesignateRevisionAbsorbsIntoOpenImpactRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, second string }{
		{"a different upstream head", "up-c"},
		{"a redelivery of the same head", "up-b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := OpenTestStore(t)
			tx := mustBegin(t, s)
			now := time.Now().UTC()

			mustInsertAwaiting(t, tx, now, "pr", "acme/up#2", "up-a", nil, nil)
			mustApproved(t, tx, now, "pr", "acme/dep#3", "dep-a", nil)
			mustGovern(t, tx, now, "pr", "acme/dep#3", "dep-a", "pr", "acme/up#2", "up-a")

			if _, opened, err := DesignateRevision(tx, now, "pr", "acme/up#2", "up-b"); err != nil {
				t.Fatal(err)
			} else if opened != 1 {
				t.Fatalf("first designation opened %d, want 1", opened)
			}
			_, opened, err := DesignateRevision(tx, now, "pr", "acme/up#2", tc.second)
			if err != nil {
				t.Fatal(err)
			}
			if opened != 0 {
				t.Errorf("second designation opened %d, want 0 (absorbed)", opened)
			}
			if n := len(impactRows(t, tx, "pr", "acme/dep#3")); n != 1 {
				t.Errorf("got %d impact rows, want 1: the open one absorbs the change", n)
			}
		})
	}
}

// impactFixture seeds an approved dependent, the upstream it references, and
// the designation that raises the impact question; it returns the open impact
// row's id. decider is provisioned as the dependent's prior approver.
func impactFixture(t *testing.T, tx *sql.Tx, upID, depID, decider string) int64 {
	t.Helper()
	now := taskTestNow
	mustInsertAwaiting(t, tx, now, "pr", upID, "up-a", nil, nil)
	mustInsertAwaiting(t, tx, now, "pr", depID, "dep-a", nil, nil)
	ap := mustOpenApproval(t, tx, "pr", depID)
	if err := ResolveApproval(tx, ap.ID, "approved", &decider, now); err != nil {
		t.Fatal(err)
	}
	mustGovern(t, tx, now, "pr", depID, "dep-a", "pr", upID, "up-a")
	if _, opened, err := DesignateRevision(tx, now, "pr", upID, "up-b"); err != nil {
		t.Fatal(err)
	} else if opened != 1 {
		t.Fatalf("fixture opened %d impact rows, want 1", opened)
	}
	rows := impactRows(t, tx, "pr", depID)
	if len(rows) != 1 {
		t.Fatalf("fixture left %d impact rows, want 1", len(rows))
	}
	return rows[0].ID
}

// mustNote writes the note an impact review needs before it can be decided.
func mustNote(t *testing.T, tx *sql.Tx, id int64) {
	t.Helper()
	if err := SetImpactNote(tx, id, "stig", "the change reaches one table"); err != nil {
		t.Fatal(err)
	}
}

// decidedEvent records the event of a decision, for one that opens an approval
// again.
func decidedEvent(t *testing.T, tx *sql.Tx) int64 {
	t.Helper()
	id, err := InsertEventTx(tx, taskTestNow, "web", "approval.decided", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// TestImpactDecideConfirmLeavesDependentUntouched: confirming that the prior
// decision still holds resolves the impact row and touches nothing else.
func TestImpactDecideConfirmLeavesDependentUntouched(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t) // project "horndb", actor "stig"
	tx := mustBegin(t, s)
	id := impactFixture(t, tx, "acme/up#10", "acme/dep#10", "stig")
	mustNote(t, tx, id)

	got, err := DecideApproval(tx, DecideInput{
		ApprovalID: id, Decision: "approve", ActorID: "stig", Now: taskTestNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "approved" {
		t.Fatalf("impact state = %q, want approved", got.State)
	}
	rows, err := ListApprovalsForEntity(tx, "pr", "acme/dep#10")
	if err != nil {
		t.Fatal(err)
	}
	// Two rows: the original approved review and the now-confirmed impact.
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want 2: a confirmation mints nothing", len(rows))
	}
	for _, r := range rows {
		if r.State != "approved" {
			t.Errorf("row %d state = %q, want approved (untouched)", r.ID, r.State)
		}
	}
}

// TestImpactDecideReopenMintsReviewRow: reopening puts the dependent back in
// review at the revision its approved row bound.
func TestImpactDecideReopenMintsReviewRow(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	tx := mustBegin(t, s)
	id := impactFixture(t, tx, "acme/up#11", "acme/dep#11", "stig")
	mustNote(t, tx, id)

	if _, err := DecideApproval(tx, DecideInput{
		ApprovalID: id, Decision: "request_changes", ActorID: "stig", Note: "no longer holds", Now: taskTestNow, EventID: decidedEvent(t, tx),
	}); err != nil {
		t.Fatal(err)
	}
	rows, err := ListApprovalsForEntity(tx, "pr", "acme/dep#11")
	if err != nil {
		t.Fatal(err)
	}
	var open []Approval
	for _, r := range rows {
		if r.ReviewKind == "review" && r.State == "awaiting" {
			open = append(open, r)
		}
	}
	if len(open) != 1 || open[0].SubjectRevision != "dep-a" {
		t.Fatalf("review rows = %+v, want exactly one awaiting row at dep-a", rows)
	}
}

// TestImpactDecideRefusesNonPriorApprover: only someone who approved the
// dependent may say whether their own decision still holds (WL-REQ-124).
func TestImpactDecideRefusesNonPriorApprover(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	if err := s.CreateActor(t.Context(), "ada", "human", "Ada", false); err != nil {
		t.Fatal(err)
	}
	tx := mustBegin(t, s)
	id := impactFixture(t, tx, "acme/up#12", "acme/dep#12", "stig")

	if _, err := DecideApproval(tx, DecideInput{
		ApprovalID: id, Decision: "approve", ActorID: "ada", Now: taskTestNow,
	}); !errors.Is(err, ErrNotPriorApprover) {
		t.Fatalf("err = %v, want ErrNotPriorApprover", err)
	}
	if got := impactRows(t, tx, "pr", "acme/dep#12"); got[0].State != "awaiting" {
		t.Errorf("state = %q after a refused decide, want awaiting", got[0].State)
	}
}

// TestSetImpactNote: the note lands on an open impact row, and is refused on
// a decided one, on an ordinary review row, and when empty.
func TestSetImpactNote(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	tx := mustBegin(t, s)
	id := impactFixture(t, tx, "acme/up#13", "acme/dep#13", "stig")

	if err := SetImpactNote(tx, id, "ada", ""); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("empty note: err = %v, want ErrInvalidInput", err)
	}
	reviewID := openApprovalID(t, tx, "pr", "acme/other#1", "sha1", "")
	if err := SetImpactNote(tx, reviewID, "ada", "not an impact row"); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("review-kind row: err = %v, want ErrInvalidInput", err)
	}
	if err := SetImpactNote(tx, id, "ada", "the schema change does not reach us"); err != nil {
		t.Fatal(err)
	}
	got := impactRows(t, tx, "pr", "acme/dep#13")
	if got[0].Note == nil || *got[0].Note != "the schema change does not reach us" {
		t.Fatalf("note = %v, want the submitted text", got[0].Note)
	}

	if _, err := DecideApproval(tx, DecideInput{
		ApprovalID: id, Decision: "approve", ActorID: "stig", Now: taskTestNow,
	}); err != nil {
		t.Fatal(err)
	}
	if err := SetImpactNote(tx, id, "ada", "too late"); !errors.Is(err, ErrApprovalResolved) {
		t.Errorf("decided row: err = %v, want ErrApprovalResolved", err)
	}
}

// TestImpactNoteRace: of two people who write the note at once, both having
// read the same one or none, the first is recorded and the other is told, and
// may write theirs once they have read it (WL-REQ-1925).
func TestImpactNoteRace(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	var id int64
	if err := s.Tx(t.Context(), func(tx *sql.Tx) error { id = impactFixture(t, tx, "acme/up#14", "acme/dep#14", "stig"); return nil }); err != nil {
		t.Fatal(err)
	}
	write := func(in model.ApprovalNoteInput) error {
		return s.Tx(t.Context(), func(tx *sql.Tx) error {
			if err := CheckNoteSeen(tx, id, in); err != nil {
				return err
			}
			return SetImpactNote(tx, id, "ada", string(in.Note))
		})
	}
	for round := range 20 {
		read, err := s.GetApproval(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		in := func(who string) model.ApprovalNoteInput {
			return model.ApprovalNoteInput{Note: model.Markdown(fmt.Sprint(who, round)), Revision: read.SubjectRevision, NoteSHA256: NoteSHA256(read)}
		}
		errs, wrote := make(chan error, 2), make(chan string, 2)
		for _, who := range []string{"one", "two"} {
			go func() {
				err := write(in(who))
				if err == nil {
					wrote <- string(in(who).Note)
				}
				errs <- err
			}()
		}
		first, second := <-errs, <-errs
		if first != nil {
			first, second = second, first
		}
		var changed *ChangedError
		if first != nil || !errors.As(second, &changed) || changed.What != "acme/dep#14" {
			t.Fatalf("round %d: %v and %v, want one recorded and a ChangedError", round, first, second)
		}
		now, err := s.GetApproval(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if won := <-wrote; string(*now.Note) != won {
			t.Fatalf("round %d: note = %q, want %q", round, *now.Note, won)
		}
	}
}

// TestImpactAnswerJudgesTheNoteRead: the answer to an impact question is about
// the note its reader saw. When somebody changed it first, also in the moment
// between, nothing is decided; when the answer came first, the note stays as it
// was read (WL-REQ-1925).
func TestImpactAnswerJudgesTheNoteRead(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	inTx := func(f func(tx *sql.Tx) error) error { return s.Tx(t.Context(), f) }
	var id int64
	if err := inTx(func(tx *sql.Tx) error {
		id = impactFixture(t, tx, "acme/up#15", "acme/dep#15", "stig")
		mustNote(t, tx, id)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	now := func() *Approval {
		t.Helper()
		a, err := s.GetApproval(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	note := func(text string) error {
		return inTx(func(tx *sql.Tx) error { return SetImpactNote(tx, id, "ada", text) })
	}
	answer := func(sha string) error {
		return inTx(func(tx *sql.Tx) error {
			_, err := DecideApproval(tx, DecideInput{ApprovalID: id, Decision: "approve", ActorID: "stig", NoteSHA256: sha, Now: taskTestNow})
			return err
		})
	}
	refused := func(err error) {
		t.Helper()
		var changed *ChangedError
		if !errors.As(err, &changed) || changed.Act != "decided" || changed.What != "acme/dep#15" || !strings.Contains(changed.Why, "changed the note") {
			t.Fatalf("answer to a note that was not read: %v, want a ChangedError", err)
		}
		if a := now(); a.State != "awaiting" || a.ResolvingActor != nil {
			t.Fatalf("the refused answer left %+v", a)
		}
	}

	// The note is being changed as the answer comes in: the answer waits for it.
	read := NoteSHA256(now())
	tx := mustBegin(t, s)
	if err := SetImpactNote(tx, id, "ada", "two tables"); err != nil {
		t.Fatal(err)
	}
	answered := make(chan error, 1)
	go func() { answered <- answer(read) }()
	waitForLock(t, s)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	refused(<-answered)
	refused(answer(TextSHA256("")))

	for round := range 20 {
		read, text := now(), fmt.Sprint("round ", round)
		noted, answered := make(chan error, 1), make(chan error, 1)
		go func() { noted <- note(text) }()
		go func() { answered <- answer(NoteSHA256(read)) }()
		noteErr, answerErr := <-noted, <-answered
		a := now()
		switch {
		case noteErr == nil:
			refused(answerErr)
			if string(*a.Note) != text {
				t.Fatalf("round %d: note = %q, want %q", round, *a.Note, text)
			}
		case errors.Is(noteErr, ErrApprovalResolved):
			if answerErr != nil || a.State != "approved" || *a.Note != *read.Note {
				t.Fatalf("round %d: answer %v on %+v, want it recorded on the note that was read", round, answerErr, a)
			}
		default:
			t.Fatalf("round %d: note: %v", round, noteErr)
		}
		if _, err := s.db.Exec(`UPDATE approvals SET state = 'awaiting', resolving_actor = NULL, resolved_at = NULL WHERE id = $1`, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := answer(strings.ToUpper(NoteSHA256(now()))); err != nil {
		t.Errorf("answer to the note that was read: %v", err)
	}
}

// TestImpactNoteOwners: on work no flow governs, whoever wrote it, the
// project's lead and the deputy write the note, and the refusal names them.
// Work with none of the three leaves it to anyone.
func TestImpactNoteOwners(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t) // stig leads horndb
	ctx := t.Context()
	for id, kind := range map[string]string{"ann": "human", "dev": "human", "eve": "human", "bot": "agent"} {
		if err := s.CreateActor(ctx, id, kind, strings.ToUpper(id[:1])+id[1:], false); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.CreateProject(ctx, "loose", "Loose", "LOO"); err != nil {
		t.Fatal(err)
	}
	doc := mustCreateDoc(t, s, DocInput{Project: "horndb", Kind: "spec", Number: 77, Slug: "note-owners",
		Body: specBody, CreatedBy: "ann"})
	task := func(project, by string) string {
		in := defaultTaskInput()
		in.ProjectID, in.CreatedBy = project, by
		return createTask(t, s, taskTestNow, in).ID
	}
	entities := []struct{ kind, id string }{
		{"doc", DocEntityID(doc.ID)}, {"task", task("horndb", "ann")}, {"task", task("horndb", "bot")},
		{"task", task("loose", "bot")}, {"pr", PREntityID("acme/site", 9)},
	}
	tx := mustBegin(t, s)
	event, err := InsertEventTx(tx, taskTestNow, "cli", "crew.member_added", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	if err := AddParticipant(tx, taskTestNow, "horndb", "dev", "member", false, true, "stig", event); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`UPDATE actors SET github_username = 'AnnLee' WHERE id = 'ann'`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := UpsertPR(tx, PullRequest{Repo: "acme/site", Number: 9, Title: "t", State: "open",
		HeadRef: entities[1].id + "-fix", HeadSHA: "sha1", OpenedAt: taskTestNow, Author: "annlee"}, ""); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"Ann, Stig or Dev", "Ann, Stig or Dev", "Stig or Dev", "", "Ann, Stig or Dev"} {
		var id int64
		if err := tx.QueryRow(
			`INSERT INTO approvals (entity_kind, entity_id, subject_revision, lane, state, review_kind, created_at)
			 VALUES ($1, $2, 'r1', '', 'awaiting', 'impact', $3) RETURNING id`,
			entities[i].kind, entities[i].id, taskTestNow).Scan(&id); err != nil {
			t.Fatal(err)
		}
		for actor, name := range map[string]string{"ann": "Ann", "stig": "Stig", "dev": "Dev", "eve": "Eve"} {
			err := SetImpactNote(tx, id, actor, "by "+name)
			if want == "" || strings.Contains(want, name) {
				if err != nil {
					t.Errorf("%s %s: %s's note: %v", entities[i].kind, entities[i].id, actor, err)
				}
			} else if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "Only "+want+" can write") {
				t.Errorf("%s %s: %s's note: %v, want a refusal naming %s", entities[i].kind, entities[i].id, actor, err, want)
			}
		}
	}
}
