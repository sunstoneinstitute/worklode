package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// seen.go keeps an accept, a decision, an answer, a publish (PublishTasks) or a
// new title on the text its caller was shown (WL-REQ-1925, WL-REQ-124). The
// caller names the version and the hash of that text, or a title itself. The
// write's own transaction compares them with what it is about to act on, after
// it has locked the rows it writes. A hash is needed beside the version because
// a draft is rewritten in place. A decision on a review names the one it
// replaces in the same way. A caller who names none is not checked.

// ChangedError refuses an act because someone changed what its caller was shown.
// Nothing was written.
type ChangedError struct {
	Act  string // what did not happen: "accepted", "decided", "published"
	What string // what changed, as people cite it: "WL-REQ-12"
	Why  string // the change, as a clause
}

func (e *ChangedError) Error() string {
	return "nothing was " + e.Act + ", because " + e.Why
}

func changed(act, what string) *ChangedError {
	return &ChangedError{Act: act, What: what, Why: "someone changed " + what + " after you read it"}
}

// TextSHA256 is the hash a reader of text sends back to act on that text.
func TextSHA256(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// sameSHA reports whether text is the one whose hash is sha. An empty sha asks
// for no check.
func sameSHA(sha, text string) bool {
	return sha == "" || strings.EqualFold(sha, TextSHA256(text))
}

// CheckDocSeen refuses to accept document id unless it is still at the version
// of in, and in.SHA256 is the hash of the text the accept puts into force: a
// plan's own, or a spec's with the newest draft of each of its rules in place
// (DocDrafts), because those are accepted with it. The locks are the ones
// AcceptDoc takes. They hold the accepted rules too, so none gets a new draft
// before the accept that would take it along.
func CheckDocSeen(ctx context.Context, tx *sql.Tx, id int64, in model.AcceptDocInput) error {
	if in == (model.AcceptDocInput{}) {
		return nil
	}
	if err := lockDocsThenRules(tx, id); err != nil {
		return err
	}
	d, err := lockDoc(tx, id)
	if err != nil {
		return err
	}
	if d.kind != "plan" {
		body, texts, err := textsWithDrafts(ctx, tx, id)
		if err != nil {
			return err
		}
		d.body = renderBody(body, texts)
	}
	if (in.Version == 0 || in.Version == d.version) && sameSHA(in.SHA256, d.body) {
		return nil
	}
	return docChanged(tx, "accepted", id)
}

// CheckRevisionSeen refuses to land document id's candidate revision unless
// in.Version is still the version it replaces, and in.SHA256 the hash of the
// text that landing it puts into force (RevisionDrafts). The locks are as for
// CheckDocSeen, with the rules the candidate names and the document lacks.
func CheckRevisionSeen(ctx context.Context, tx *sql.Tx, id int64, in model.AcceptDocInput) error {
	if in == (model.AcceptDocInput{}) {
		return nil
	}
	l, err := readLanding(ctx, tx, id, true)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	if err := lockDocsThenRules(tx, id, l.rules...); err != nil {
		return err
	}
	d, err := lockDoc(tx, id)
	if err != nil {
		return err
	}
	var open bool
	err = tx.QueryRowContext(ctx, `SELECT true FROM doc_revisions WHERE doc_id = $1 FOR UPDATE`, id).Scan(&open)
	if errors.Is(err, sql.ErrNoRows) {
		gone := docChanged(tx, "accepted", id)
		if ce := (*ChangedError)(nil); errors.As(gone, &ce) {
			ce.Why = "someone accepted or discarded the change to " + ce.What + " after you read it"
		}
		return gone
	}
	if err != nil {
		return fmt.Errorf("lock revision of doc %d: %w", id, err)
	}
	// Read again: the text may have moved until the locks were held.
	if l, err = readLanding(ctx, tx, id, true); err != nil {
		return err
	}
	if (in.Version == 0 || in.Version == d.version) && sameSHA(in.SHA256, l.text) {
		return nil
	}
	return docChanged(tx, "accepted", id)
}

func docChanged(tx *sql.Tx, act string, id int64) error {
	ref, err := docRefByID(tx, id)
	if err != nil {
		return err
	}
	return changed(act, ref)
}

// docRefByID is what people call document id: its ref, or its slug while it has
// no number.
func docRefByID(tx *sql.Tx, id int64) (ref string, err error) {
	if err := tx.QueryRow(
		`SELECT coalesce(`+docRefSQL("p", "d")+`, d.slug) FROM docs d JOIN projects p ON p.id = d.project_id WHERE d.id = $1`,
		id).Scan(&ref); err != nil {
		return "", fmt.Errorf("name doc %d: %w", id, err)
	}
	return ref, nil
}

// RuleTextSHA256 is the hash of a rule's text, its heading and its body, as its
// reader sends it back.
func RuleTextSHA256(heading, body string) string {
	return TextSHA256(ruleDraft{heading: heading, body: body}.text())
}

func (rd ruleDraft) text() string { return rd.heading + "\n" + rd.body }

// checkSeen refuses to accept rd unless it is still the version and text of in.
func (rd ruleDraft) checkSeen(in model.AcceptRuleInput) error {
	if (in.Version == 0 || in.Version == rd.version) && sameSHA(in.SHA256, rd.text()) {
		return nil
	}
	return changed("accepted", rd.ref)
}

// checkApprovalSeen refuses a decision on a, locked, unless it still asks about
// the revision in names, and the document it is about still has the text in
// names. An open approval of a pull request moves to each new commit
// (DesignateRevision); one of a document keeps its version while the document's
// text moves on.
func checkApprovalSeen(tx *sql.Tx, a *Approval, in DecideInput) error {
	if in.Revision != "" && in.Revision != a.SubjectRevision {
		e := changed("decided", a.EntityID)
		if a.EntityKind == "pr" {
			e.Why = a.EntityID + " got new commits after you read it"
		} else {
			e.Why = "the version under review changed after you read it"
		}
		return e
	}
	if in.TextSHA256 == "" || a.EntityKind != "doc" {
		return nil
	}
	id, ok := model.DocIDFromEntityID(a.EntityID)
	if !ok {
		return nil
	}
	d, err := getDocTx(tx, id)
	if err != nil {
		return err
	}
	if sameSHA(in.TextSHA256, string(d.Body)) {
		return nil
	}
	return docChanged(tx, "decided", id)
}

// CheckTitleSeen refuses to give task id another title unless the stored one is
// in known: the one its writer read, or their own from a save whose answer got
// lost. An empty known asks for no check. A title that is stored already
// passes, so a save sent again does.
func CheckTitleSeen(tx *sql.Tx, id string, title *model.Markdown, known []string) error {
	if title == nil || len(known) == 0 {
		return nil
	}
	var stored string
	err := tx.QueryRow(`SELECT title FROM tasks WHERE id = $1 FOR UPDATE`, id).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("task %s: %w", id, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("lock task %s: %w", id, err)
	}
	if slices.Contains(known, stored) || stored == string(*title) {
		return nil
	}
	e := changed("saved", "the title")
	e.Why = "someone changed the title to " + quoted(stored) + " after you read it"
	return e
}

// ReviewDecisionSHA256 is the hash of the decision that stands on a review of a
// document, a task or a pull request, "none yet" included. It is "" on an
// approval whose decisions are not checked: a deliverable's, or an impact
// review.
func ReviewDecisionSHA256(a *Approval) string {
	if a.EntityKind == "deliverable" || a.ReviewKind == "impact" {
		return ""
	}
	stands, err := json.Marshal([]any{a.State, a.ResolvingActor, a.DecisionNote})
	if err != nil {
		return "" // strings always marshal
	}
	return TextSHA256(string(stands))
}

// AlreadyDecidedError stops a decision that its decider recorded already, as
// when the answer to it got lost and they sent it again. Approval is the row as
// it stands. Nothing is written a second time.
type AlreadyDecidedError struct{ Approval *Approval }

func (e *AlreadyDecidedError) Error() string { return "you already made this decision" }

// checkReviewSeen refuses a decision on a, locked, that would replace an
// earlier one, or come after it, without its decider having seen that one. The
// same decision by the same person is an AlreadyDecidedError.
func checkReviewSeen(tx *sql.Tx, a *Approval, in DecideInput) error {
	stands := ReviewDecisionSHA256(a)
	if in.DecisionSHA256 == "" || stands == "" || in.DecisionSHA256 == stands {
		return nil
	}
	own := a.ResolvingActor != nil && *a.ResolvingActor == in.ActorID
	if state, _ := DecisionState(in.Decision); own && state == a.State && strings.TrimSpace(in.Note) == deref(a.DecisionNote) {
		return &AlreadyDecidedError{Approval: a}
	}
	ref := a.EntityID
	if id, ok := model.DocIDFromEntityID(a.EntityID); ok && a.EntityKind == "doc" {
		var err error
		if ref, err = docRefByID(tx, id); err != nil {
			return err
		}
	}
	e := changed("recorded", ref)
	did := map[string]string{"changes_requested": "asked for changes to", "approved": "approved", "rejected": "rejected"}[a.State]
	if did == "" {
		e.Why = "the decision on " + ref + " that you read was taken back"
		return e
	}
	switch {
	case own:
		e.Why = "you already " + did + " " + ref
	case a.ResolvingActor != nil:
		e.Why = actorName(tx, *a.ResolvingActor) + " " + did + " " + ref + " after you read it"
	default:
		e.Why = "somebody " + did + " " + ref + " after you read it"
	}
	if a.DecisionNote != nil {
		e.Why += ": " + quoted(*a.DecisionNote)
	}
	return e
}

// DocTextSHAs is the hash of each document's text as it stands, by document id.
func (s *Store) DocTextSHAs(ctx context.Context, ids []int64) (map[int64]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, kind, body FROM docs WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("texts of docs %v: %w", ids, err)
	}
	docs, err := collectRows(rows, "texts of docs", func(r rowScanner) (model.Doc, error) {
		var d model.Doc
		return d, r.Scan(&d.ID, &d.Kind, &d.Body)
	})
	if err != nil {
		return nil, err
	}
	if err := renderDocList(ctx, s.db, docs); err != nil {
		return nil, err
	}
	out := make(map[int64]string, len(docs))
	for _, d := range docs {
		out[d.ID] = TextSHA256(string(d.Body))
	}
	return out, nil
}

// DecisionSHA256 is the hash of what a question asks and the answers it takes,
// as its reader sends it back with an answer.
func DecisionSHA256(d model.Decision) string {
	asked, err := json.Marshal([]any{d.Question, d.Context, d.ResponseType, d.Options, d.MinPicks, d.MaxPicks})
	if err != nil {
		return "" // strings and numbers always marshal
	}
	return TextSHA256(string(asked))
}
