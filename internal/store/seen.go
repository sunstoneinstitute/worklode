package store

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// seen.go keeps an accept, a decision, an answer, a publish (PublishTasks), an
// impact note (CheckNoteSeen) or a new title on the text its caller was shown
// (WL-REQ-1925, WL-REQ-124). The caller names the version and the hash of that
// text, or a title itself. The write's own transaction compares them with what
// it is about to act on, after it has locked the rows it writes. A hash is
// needed beside the version because a draft is rewritten in place. A decision on
// an approval names the one it replaces, or comes after, in the same way. A
// caller who names none is not checked.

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
// the revision in names, the document it is about still has the text in names,
// and an impact review still has the note in names, which is what its decision
// judges. A spec's text may also be named with the newest drafts of its rules in
// place, which is what accepting it puts into force. An open approval of a pull
// request moves to each new commit (DesignateRevision); one of a document keeps
// its version while the document's text moves on. Whoever writes a note takes
// the same locks (lockImpactReview).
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
	if a.ReviewKind == "impact" && !sameSHA(in.NoteSHA256, string(deref(a.Note))) {
		return &ChangedError{Act: "decided", What: a.EntityID, Why: "somebody wrote or changed the note on what this change means after you read it"}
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
	if d.Kind != "plan" {
		_, text, err := readDocDrafts(context.Background(), tx, id)
		if err != nil {
			return err
		}
		if sameSHA(in.TextSHA256, text) {
			return nil
		}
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

// ReviewDecisionSHA256 is the hash of the decision that stands on an open
// approval, "none yet" included, and "" on a closed one, which asks for no
// decision. reopenedBy is the event that last opened it again, 0 for none
// (approvalReopenedBy): whoever gave it before has not read why it is asked for
// once more.
func ReviewDecisionSHA256(a *Approval, reopenedBy int64) string {
	if !isOpen(a) {
		return ""
	}
	stands, err := json.Marshal([]any{a.State, a.ResolvingActor, a.DecisionNote, reopenedBy})
	if err != nil {
		return "" // strings and numbers always marshal
	}
	return TextSHA256(string(stands))
}

// AlreadyDecidedError stops a decision that its decider recorded already, as
// when the answer to it got lost and they sent it again. Approval is the row as
// it stands, and PromotedTo the project that the decision created, "" for none.
// Nothing is written a second time.
type AlreadyDecidedError struct {
	Approval   *Approval
	PromotedTo string
}

func (e *AlreadyDecidedError) Error() string { return "you already made this decision" }

// checkRepeated returns an AlreadyDecidedError when in is the decision that its
// decider recorded on a, locked, and in names the one before it.
func checkRepeated(tx *sql.Tx, a *Approval, in DecideInput) error {
	state, _ := DecisionState(in.Decision)
	if in.DecisionSHA256 == "" || in.DecisionSHA256 == a.DecisionSHA256 ||
		deref(a.ResolvingActor) != in.ActorID || state != a.State || strings.TrimSpace(in.Note) != deref(a.DecisionNote) {
		return nil
	}
	again := &AlreadyDecidedError{Approval: a}
	if IsEditorialSignOff(a) {
		var err error
		if again.PromotedTo, err = promotedBy(tx, a.EntityID, in.ActorID); err != nil {
			return err
		}
	}
	return again
}

// checkReviewSeen refuses a decision on a, locked, that would replace an
// earlier one, or come after it, without its decider having seen that one.
func checkReviewSeen(tx *sql.Tx, a *Approval, in DecideInput) error {
	if in.DecisionSHA256 == "" || in.DecisionSHA256 == a.DecisionSHA256 {
		return nil
	}
	if a.State == "awaiting" && in.Revision != "" && in.Revision != a.SubjectRevision {
		return nil // a new version asked again: checkApprovalSeen says so
	}
	what, name, err := calledInADecision(tx, a)
	if err != nil {
		return err
	}
	e := changed("recorded", what)
	if a.State != "awaiting" {
		act := approvalAct{Type: "approval.decided", Actor: deref(a.ResolvingActor), ReviewKind: a.ReviewKind,
			State: a.State, Why: deref(a.DecisionNote)}
		e.Why = act.news(tx, in.ActorID, name, "")
		return e
	}
	var reopenedBy int64
	if err := tx.QueryRow(`SELECT `+approvalReopenedBy("a")+` FROM approvals a WHERE a.id = $1`, a.ID).Scan(&reopenedBy); err != nil {
		return fmt.Errorf("what opened approval %d again: %w", a.ID, err)
	}
	if reopenedBy == 0 {
		e.Why = "the decision on " + name + " that you read was taken back"
		return e
	}
	act, err := loadApprovalAct(tx, reopenedBy)
	if err != nil {
		return err
	}
	e.Why = act.news(tx, in.ActorID, name, ", so it is asked for again")
	return e
}

// approvalAct is what somebody did to an approval, as its event tells it.
type approvalAct struct {
	Type       string // of the event
	Actor      string // "" when nobody is known
	ReviewKind string
	State      string // what a decision left on the approval, "" for another act
	Why        string // in the actor's words, "" for none
}

func loadApprovalAct(tx *sql.Tx, eventID int64) (*approvalAct, error) {
	var act approvalAct
	var decision string
	if err := tx.QueryRow(
		`SELECT type, coalesce(payload ->> 'actor', ''), coalesce(payload ->> 'review_kind', ''),
		        coalesce(payload ->> 'decision', ''), coalesce(payload ->> 'note', payload ->> 'reason', '')
		   FROM events WHERE id = $1`, eventID).
		Scan(&act.Type, &act.Actor, &act.ReviewKind, &decision, &act.Why); err != nil {
		return nil, fmt.Errorf("load the act of event %d: %w", eventID, err)
	}
	act.State, _ = DecisionState(decision)
	return &act, nil
}

// news is the act on an approval of name as a clause for reader, whose page is
// from before it, with what came of it and its reason: "Ada asked for changes
// to WL-PLAN-7 after you read it: “Cite the source.”"
func (act *approvalAct) news(tx *sql.Tx, reader, name, outcome string) string {
	who, unseen := cmp.Or(actorName(tx, act.Actor), "somebody"), " after you read it"
	if act.Actor == reader {
		who, unseen = "you already", ""
	}
	var what string
	switch {
	case act.Type == "approval.withdrawn":
		what = who + " withdrew this sign-off of " + name + unseen
	case act.State == "":
		// The one other act that touches approvals is a new version, whose
		// reason is a note about that version.
		return "there is a new version of " + name + outcome
	case act.ReviewKind == "impact" && ImpactDecisionEffect(act.State) == ImpactConfirm:
		what = who + " said" + unseen + " that the approval of " + name + " still holds"
	case act.ReviewKind == "impact":
		what = who + " said" + unseen + " that the approval of " + name + " no longer holds"
	default:
		did := map[string]string{"changes_requested": "asked for changes to", "approved": "approved", "rejected": "rejected"}[act.State]
		what = who + " " + did + " " + name + unseen
	}
	what += outcome
	if act.Why != "" {
		what += ": " + quoted(act.Why)
	}
	return what
}

// approvalGone refuses a decision by actorID on approval id, which there is no
// more: a ChangedError with what took it away, as far as the log says, else an
// ErrNotFound for a person to read. A withdrawal is logged on what the approval
// was about (logWithdrawal). One that sent a dossier back is an event of its own
// that names the decision, which is the event before it (withdrawSignOffs).
func approvalGone(tx *sql.Tx, id int64, actorID string) error {
	var a Approval
	var eventID int64
	err := tx.QueryRow(
		`SELECT l.entity_kind, l.entity_id, coalesce(l.change ->> 'lane', ''), coalesce(l.change ->> 'old', ''), l.event_id
		   FROM state_log l
		  WHERE l.change ->> 'field' = 'approval' AND l.change ->> 'op' = 'withdraw' AND l.change ->> 'approval' = $1
		    AND (l.entity_kind = 'deliverable'
		         OR l.event_id = ANY (ARRAY(SELECT w.id FROM events w WHERE w.type = 'approval.withdrawn')))
		 UNION ALL
		 SELECT 'task', w.payload ->> 'task', w.payload ->> 'lane', w.payload ->> 'revision',
		        (SELECT max(d.id) FROM events d
		          WHERE d.type = 'approval.decided' AND d.id < w.id AND d.payload ->> 'approval_id' = w.payload ->> 'because_of')
		   FROM events w
		  WHERE w.type = 'approval.withdrawn' AND w.payload ->> 'approval_id' = $1 AND w.payload ? 'because_of'
		  LIMIT 1`, strconv.FormatInt(id, 10)).
		Scan(&a.EntityKind, &a.EntityID, &a.Lane, &a.SubjectRevision, &eventID)
	if errors.Is(err, sql.ErrNoRows) {
		return plainly(ErrNotFound, "this approval was not found: it may no longer be asked for, so open the page again to see what is")
	}
	if err != nil {
		return fmt.Errorf("what became of approval %d: %w", id, err)
	}
	what, name, err := calledInADecision(tx, &a)
	if err != nil {
		return err
	}
	act, err := loadApprovalAct(tx, eventID)
	if err != nil {
		return err
	}
	outcome := ", so this sign-off is no longer asked for"
	switch {
	case act.Type == "approval.withdrawn":
		outcome = ""
	case strings.Contains(a.SubjectRevision, "+"): // an impact question names both versions
		outcome = ", so nobody has to answer this question any more"
	}
	e := changed("recorded", what)
	e.Why = act.news(tx, actorID, name, outcome)
	return e
}

// calledInADecision is what a refusal calls the subject of an approval: cite is
// how people cite it, and name is it in a sentence.
func calledInADecision(tx *sql.Tx, a *Approval) (cite, name string, err error) {
	if id, ok := model.DocIDFromEntityID(a.EntityID); ok && a.EntityKind == "doc" {
		ref, err := docRefByID(tx, id)
		return ref, ref, err
	}
	switch {
	case a.EntityKind == "deliverable":
		err = tx.QueryRow(`SELECT name FROM deliverables WHERE id = $1`, a.EntityID).Scan(&name)
	case IsEditorialSignOff(a):
		if err = tx.QueryRow(`SELECT title FROM tasks WHERE id = $1`, a.EntityID).Scan(&name); err == nil {
			name = "the idea " + quoted(name)
		}
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", "", fmt.Errorf("name %s: %w", a.EntityID, err)
	}
	return a.EntityID, cmp.Or(name, a.EntityID), nil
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
