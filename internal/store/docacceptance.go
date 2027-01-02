package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// docacceptance.go is what the decision that settles the last approval of a
// submitted draft needs to accept it in the same transaction (WL-REQ-1659).
// internal/api's acceptOnLastApproval puts the parts together, because
// wl:DocumentAccepted is emitted from there.

// LockDocForAccept takes the locks AcceptDoc takes. A caller that records
// wl:DocumentAccepted takes them before it inserts that event: an accept that
// held the event's key and waited for the document would deadlock with one that
// held the document and waited for the key.
func LockDocForAccept(tx *sql.Tx, id int64) error { return lockDocsThenRules(tx, id) }

// LockProjectOfDoc locks the investigation document id belongs to, as recording
// an act in it does ahead of every other row (refuseClosedProject). A caller
// that locks the document before it records its event takes this lock first, or
// it would deadlock with one that recorded an event and waits for the document.
// Any other project is not locked. A closed one is no error here: recording the
// event refuses it.
func LockProjectOfDoc(tx *sql.Tx, id int64) error {
	var project string
	err := tx.QueryRow(`SELECT project_id FROM docs WHERE id = $1`, id).Scan(&project)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read project of doc %d: %w", id, err)
	}
	if err := requireChangeable(tx, project); err != nil && !errors.Is(err, ErrProjectClosed) {
		return err
	}
	return nil
}

// DraftSettledBy is the draft document whose last open approval was a, just
// approved by DecideApproval in tx. It is nil when approving a accepts nothing:
// a is not an approved review of a draft's current version, the gate of
// WL-REQ-1658 does not hold yet, or an approval on that version was rejected,
// which ended the submission. One that was withdrawn while it waited is gone
// and counts for nothing. Whether that version was submitted is the caller's to
// check.
func DraftSettledBy(ctx context.Context, tx *sql.Tx, a *Approval) (*model.Doc, error) {
	id, ok := model.DocIDFromEntityID(a.EntityID)
	if !ok || a.EntityKind != "doc" || a.ReviewKind == "impact" || a.State != "approved" {
		return nil, nil
	}
	d, err := getDocTx(tx, id)
	if err != nil {
		return nil, err
	}
	if d.Status != "draft" || strconv.Itoa(d.Version) != a.SubjectRevision {
		return nil, nil
	}
	err = checkDocReviewerGate(tx, id, d.Version)
	if errors.Is(err, ErrMissingApprovals) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rejected bool
	if err := tx.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM approvals WHERE entity_kind = 'doc' AND entity_id = $1
		                   AND subject_revision = $2 AND state = 'rejected')`,
		a.EntityID, a.SubjectRevision).Scan(&rejected); err != nil {
		return nil, fmt.Errorf("rejected approvals on doc %d@%d: %w", id, d.Version, err)
	}
	if rejected {
		return nil, nil
	}
	return d, nil
}

// CheckDraftsShown refuses to accept document id on an approval when that would
// put drafts of its rules into force that the approver was not shown. sha is
// the hash of the text they read: the one with the drafts in place
// (DocDrafts) covers them, and the document's own text, or none, does not.
func CheckDraftsShown(ctx context.Context, tx *sql.Tx, id int64, sha string) error {
	drafts, text, err := readDocDrafts(ctx, tx, id)
	if err != nil || len(drafts) == 0 || (sha != "" && sameSHA(sha, text)) {
		return err
	}
	refs := make([]string, len(drafts))
	for i, d := range drafts {
		refs[i] = d.Rule
	}
	return &NotAcceptedError{Why: "accepting it also accepts newer drafts of its rules that the approval did not cover: " +
		strings.Join(refs, ", ") + "; its owner can read them and accept it"}
}

// NotAcceptedError refuses to let the last approval of a document accept it. It
// is an ErrInvalidInput whose text is only the reason.
type NotAcceptedError struct{ Why string }

func (e *NotAcceptedError) Error() string { return e.Why }
func (e *NotAcceptedError) Unwrap() error { return ErrInvalidInput }

// Savepoint runs fn under a savepoint. When fn fails with a refusal, an error
// that says why the write may not happen, its writes are undone, the
// transaction goes on, and refused is that error. Any other error is err, and
// fails the transaction.
func Savepoint(tx *sql.Tx, fn func() error) (refused, err error) {
	if _, err := tx.Exec(`SAVEPOINT refusable`); err != nil {
		return nil, fmt.Errorf("savepoint: %w", err)
	}
	if err := fn(); err != nil {
		if !isRefusal(err) {
			return nil, err
		}
		if _, err := tx.Exec(`ROLLBACK TO SAVEPOINT refusable`); err != nil {
			return nil, fmt.Errorf("roll back to savepoint: %w", err)
		}
		refused = err
	}
	if _, err := tx.Exec(`RELEASE SAVEPOINT refusable`); err != nil {
		return nil, fmt.Errorf("release savepoint: %w", err)
	}
	return refused, nil
}

func isRefusal(err error) bool {
	for _, refusal := range []error{ErrInvalidInput, ErrForbidden, ErrNotFound, ErrBadTransition, ErrCycle, ErrEdgeExists} {
		if errors.Is(err, refusal) {
			return true
		}
	}
	return false
}

// acceptanceKey is where the event of a decision says what became of the
// document it was the last to approve.
const acceptanceKey = "acceptance"

// RecordAcceptance writes what became of document id, accepted or not, on
// eventID, the event of the decision that tried. A failure is also a message on
// the open review task about the document, when there is one (WL-REQ-1659).
func RecordAcceptance(ctx context.Context, tx *sql.Tx, id, eventID int64, out model.DocAcceptance) error {
	if err := MergeEventPayload(tx, eventID, map[string]any{acceptanceKey: out}); err != nil || out.Accepted {
		return err
	}
	task, err := openTaskForDoc(ctx, tx, id, "review")
	if err != nil || task == "" {
		return err
	}
	return LogChange(tx, "task", task, eventID, map[string]string{
		"field": "message",
		"new":   "The last approval is in, but the document was not accepted: " + out.Reason,
	})
}

// DecidedAcceptance is what RecordAcceptance wrote for the newest decision on
// approval id, nil when that decision was not the last one a draft waited for.
func (s *Store) DecidedAcceptance(ctx context.Context, id int64) (*model.DocAcceptance, error) {
	var raw []byte
	err := s.db.QueryRowContext(ctx,
		`SELECT payload->'`+acceptanceKey+`' FROM events
		  WHERE type = 'approval.decided' AND payload->'approval_id' = to_jsonb($1::bigint)
		  ORDER BY id DESC LIMIT 1`, id).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && raw == nil) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("acceptance on approval %d: %w", id, err)
	}
	var out model.DocAcceptance
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode acceptance on approval %d: %w", id, err)
	}
	return &out, nil
}

// EventAgent is who did event (source, externalID), as its
// prov:wasAssociatedWith names them. ErrNotFound when the log has no such event.
func EventAgent(ctx context.Context, tx *sql.Tx, source, externalID string) (string, error) {
	var agent string
	err := tx.QueryRowContext(ctx,
		`SELECT coalesce(payload->>'prov:wasAssociatedWith', '') FROM events WHERE source = $1 AND external_id = $2`,
		source, externalID).Scan(&agent)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("who did event %s: %w", externalID, err)
	}
	return agent, nil
}
