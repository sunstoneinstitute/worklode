package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// seen.go keeps an accept, a decision or an answer on the text its caller was
// shown (WL-REQ-1925, WL-REQ-124). The caller names the version and the hash of
// that text. The write's own transaction compares them with what it is about to
// act on, after it has locked the rows it writes. A hash is needed beside the
// version because a draft is rewritten in place. A caller who names neither is
// not checked.

// ChangedError refuses an act because someone changed what its caller was shown.
// Nothing was written.
type ChangedError struct {
	Act  string // what did not happen: "accepted", "decided"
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
// and text of in. A spec's text is the rendered one, with the text of its rules,
// so the draft rules an accept takes along are locked as well.
func CheckDocSeen(tx *sql.Tx, id int64, in model.AcceptDocInput) error {
	if in == (model.AcceptDocInput{}) {
		return nil
	}
	if _, err := lockDoc(tx, id); err != nil {
		return err
	}
	if err := lockDraftRules(tx, "doc_rules", id); err != nil {
		return err
	}
	// Read again: a rule's text may have moved until its lock was held.
	d, err := lockDoc(tx, id)
	if err != nil {
		return err
	}
	if (in.Version == 0 || in.Version == d.version) && sameSHA(in.SHA256, d.body) {
		return nil
	}
	return docChanged(tx, "accepted", id)
}

// CheckRevisionSeen refuses to land document id's candidate revision unless
// in.Version is still the version it replaces and in.SHA256 the hash of the text
// it lands (RevisionText).
func CheckRevisionSeen(ctx context.Context, tx *sql.Tx, id int64, in model.AcceptDocInput) error {
	if in == (model.AcceptDocInput{}) {
		return nil
	}
	d, err := lockDoc(tx, id)
	if err != nil {
		return err
	}
	rev := model.DocRevision{Doc: id}
	err = tx.QueryRowContext(ctx, `SELECT body FROM doc_revisions WHERE doc_id = $1 FOR UPDATE`, id).Scan(&rev.Body)
	if errors.Is(err, sql.ErrNoRows) {
		gone := docChanged(tx, "accepted", id)
		if ce := (*ChangedError)(nil); errors.As(gone, &ce) {
			ce.Why = "someone accepted or discarded the change to " + ce.What + " after you read it"
		}
		return gone
	}
	if err != nil {
		return fmt.Errorf("load revision of doc %d: %w", id, err)
	}
	rev.Body = designdoc.StripRuleRefs(rev.Body) // as GetDocRevision serves it
	if err := lockDraftRules(tx, "doc_revision_rules", id); err != nil {
		return err
	}
	text, err := revisionText(ctx, tx, &rev)
	if err != nil {
		return err
	}
	if (in.Version == 0 || in.Version == d.version) && sameSHA(in.SHA256, text) {
		return nil
	}
	return docChanged(tx, "accepted", id)
}

// lockDraftRules locks the draft rules that table, doc_rules or
// doc_revision_rules, arranges in document id: the ones whose text can change
// under one version. In id order, as lockDocDrafts takes them.
func lockDraftRules(tx *sql.Tx, table string, id int64) error {
	if _, err := tx.Exec(
		`SELECT 1 FROM rules WHERE status = 'draft' AND id IN (SELECT rule_id FROM `+table+` WHERE doc_id = $1)
		  ORDER BY id FOR NO KEY UPDATE`, id); err != nil {
		return fmt.Errorf("lock the draft rules of doc %d: %w", id, err)
	}
	return nil
}

func docChanged(tx *sql.Tx, act string, id int64) error {
	var ref string
	if err := tx.QueryRow(
		`SELECT coalesce(`+docRefSQL("p", "d")+`, d.slug) FROM docs d JOIN projects p ON p.id = d.project_id WHERE d.id = $1`,
		id).Scan(&ref); err != nil {
		return fmt.Errorf("name doc %d: %w", id, err)
	}
	return changed(act, ref)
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
