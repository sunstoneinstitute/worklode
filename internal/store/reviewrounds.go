package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/kg/iri"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/review"
)

// roundClients are the review_rounds_client_known CHECK's values.
var roundClients = map[string]bool{"crit": true, "web": true, "cli": true, "agent": true}

// verdictDecisions maps a round verdict (review_rounds_verdict_known) to the
// approvals decision that resolves the reviewer's lane (WL-REQ-1324).
var verdictDecisions = map[string]string{"approved": "approve", "changes_requested": "request_changes"}

// Reviewer is who casts a verdict, as the server knows them.
type Reviewer struct {
	Actor string
	// Person is true when a human acts in their own session: a cockpit login or a
	// `lode login` token, never a task-scoped token or an agent's client
	// (WL-RULE-1321). Only such a verdict counts as a person's.
	Person bool
	// TaskToken is true for a task-scoped token.
	TaskToken bool
	// Judged is true when the server read which files the change touches at the
	// heads the round names, and NeedsPerson is why they need a person.
	Judged      bool
	NeedsPerson []string
}

// Bounds on the reasons an agent gives for why a change needs a person.
const (
	maxNeedsPerson       = 20
	maxNeedsPersonLength = 300
)

// SubmitReviewerRound records one reviewer's round: the threads it settles, the
// threads it opens and its verdict at the review's base_ref. An approval is
// refused while a change_request thread is open (WL-REQ-1777). On a document the
// verdict resolves the reviewer's approvals lane at base_ref (WL-REQ-1324),
// which is where the document's self-approval rule and its flow exception live.
//
// On a change the verdict covers in.Heads, which must be the change's pull
// requests as Worklode has them now, else ErrHeadsMoved. A change with a review
// gate takes no verdict without heads. Who may cast one is checkReviewer's.
// changes_requested moves an in_review task back to in_progress, lease untouched
// (WL-REQ-1324), except where the gate is advisory and must change nothing.
func SubmitReviewerRound(tx *sql.Tx, now time.Time, reviewID int64, in model.ReviewRoundInput, by Reviewer, eventID int64) (*model.Review, error) {
	decision, ok := verdictDecisions[in.Verdict]
	if !ok {
		return nil, fmt.Errorf("verdict %q is not approved or changes_requested: %w", in.Verdict, ErrInvalidInput)
	}
	if !roundClients[in.Client] {
		return nil, fmt.Errorf("client %q is not crit, web, cli or agent: %w", in.Client, ErrInvalidInput)
	}
	ctx := context.Background()
	if err := lockReviewedDoc(tx, reviewID); err != nil {
		return nil, err
	}
	taskState, err := lockReviewTask(tx, reviewID)
	if err != nil {
		return nil, err
	}
	rev, err := lockReview(tx, reviewID)
	if err != nil {
		return nil, err
	}
	roster, err := reviewRoster(ctx, tx, rev)
	if err != nil {
		return nil, err
	}
	rostered := slices.Contains(roster, by.Actor)
	var change *GateChange
	var selfReview bool
	if rev.IsChange() {
		if change, err = openChange(ctx, tx, reviewID); err != nil {
			return nil, err
		}
		if selfReview, err = checkReviewer(ctx, tx, change, by); err != nil {
			return nil, err
		}
	}
	// The gate says whose verdict counts, so it needs no roster, and a pull
	// request with no task has none.
	if !rostered && (change == nil || (!change.Gated() && rev.Task != "")) {
		return nil, fmt.Errorf("%s is not a reviewer on review %d: %w", by.Actor, reviewID, ErrForbidden)
	}
	needs, err := roundNeeds(in, by)
	if err != nil {
		return nil, err
	}
	if change != nil {
		if err := checkHeads(change, in.Heads); err != nil {
			return nil, err
		}
	} else if len(in.Heads) > 0 {
		return nil, fmt.Errorf("review %d is of a %s and has no pull requests: %w", reviewID, rev.Subject, ErrInvalidInput)
	}
	if err := settleThreads(tx, now, reviewID, in.Resolve, by, eventID); err != nil {
		return nil, err
	}
	for _, th := range in.Threads {
		if _, err := OpenThread(tx, now, reviewID, th, by.Actor, "", "", eventID); err != nil {
			return nil, err
		}
	}
	threads, err := reviewThreads(ctx, tx, reviewID)
	if err != nil {
		return nil, err
	}
	if in.Verdict == "approved" && review.BlocksApproval(threads) {
		var open []string
		for _, t := range threads {
			if t.Status == "open" && t.Intent == "change_request" {
				open = append(open, strconv.FormatInt(t.ID, 10))
			}
		}
		return nil, fmt.Errorf("review %d cannot be approved while change_request threads %s are open: %w",
			reviewID, strings.Join(open, ", "), ErrInvalidInput)
	}

	ts := now.UTC().Truncate(time.Second)
	round := rev.Round + 1
	if _, err := tx.Exec(
		`INSERT INTO review_rounds (review_id, round, actor_id, client, base_ref, focused, overall_note, verdict, submitted_at,
		                            needs_person, person, self_review)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::text[], $11, $12)`,
		reviewID, round, by.Actor, in.Client, rev.BaseRef, in.Focused, in.OverallNote, in.Verdict, ts,
		needs, by.Person, selfReview); err != nil {
		return nil, fmt.Errorf("record round of review %d: %w", reviewID, err)
	}
	for _, h := range in.Heads {
		if _, err := tx.Exec(
			`INSERT INTO review_round_heads (review_id, round, repo, pr_number, head_sha, base_ref) VALUES ($1, $2, $3, $4, $5, $6)`,
			reviewID, round, h.Repo, h.Number, h.HeadSHA, h.BaseRef); err != nil {
			return nil, fmt.Errorf("record heads of review %d: %w", reviewID, err)
		}
	}
	if _, err := tx.Exec(`UPDATE reviews SET round = $2 WHERE id = $1`, reviewID, round); err != nil {
		return nil, fmt.Errorf("advance round of review %d: %w", reviewID, err)
	}
	if rev.Doc != 0 {
		note := in.OverallNote
		if strings.TrimSpace(note) == "" {
			// The threads carry the reasons, so the lane says where they are
			note = fmt.Sprintf("See round %d of review %d.", rev.Round+1, reviewID)
		}
		if err := decideReviewerLane(tx, ts, rev, by.Actor, decision, note); err != nil {
			return nil, err
		}
	}
	r, err := getReview(ctx, tx, reviewID)
	if err != nil {
		return nil, err
	}
	r.State = review.State(r.Reviewers, r.Rounds, r.BaseRef, review.BlocksApproval(r.Threads))
	if change != nil && (change.Gated() || rev.Task == "") {
		r.State = stateOfGate(r.Gate.State)
	}
	if _, err := tx.Exec(`UPDATE reviews SET state = $2 WHERE id = $1`, reviewID, r.State); err != nil {
		return nil, fmt.Errorf("set state of review %d: %w", reviewID, err)
	}
	subject := iri.CURIE(iri.Review(reviewID))
	if err := recordReviewEvent(tx, ts, "wl:ReviewRoundSubmitted", subject, by.Actor, eventID, map[string]any{
		"wl:reviewRole": "reviewer", "wl:client": in.Client, "wl:focused": in.Focused, "wl:threadCount": len(in.Threads),
	}); err != nil {
		return nil, err
	}
	if err := recordReviewEvent(tx, ts, "wl:ReviewVerdictRecorded", subject, by.Actor, eventID,
		map[string]any{"wl:reviewVerdict": "wlc:" + in.Verdict}); err != nil {
		return nil, err
	}
	if taskState == "in_review" && in.Verdict == "changes_requested" && movesTask(change, by, rostered) {
		if err := transitionKnown(tx, ts, rev.Task, taskState, "in_review", "in_progress", eventID); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// movesTask reports whether a changes_requested verdict sends the task back to
// its worker. Under an advisory gate it moves nothing, and under any gate the
// verdict of an agent nobody chose does not either.
func movesTask(c *GateChange, by Reviewer, rostered bool) bool {
	return c.Mode != review.GateAdvisory && (rostered || by.Person || slices.Contains(c.Agents, by.Actor))
}

// stateOfGate is reviews.state for a change whose gate says state.
func stateOfGate(state string) string {
	switch state {
	case "approved":
		return "approved"
	case "rejected":
		return "changes_requested"
	}
	return "open"
}

// checkHeads holds a verdict to the change it was cast on. A change with no gate
// takes one without heads, from a client older than the gate; it never counts.
func checkHeads(c *GateChange, heads []model.ReviewHead) error {
	switch {
	case len(heads) == 0 && (!c.Gated() || len(c.Pulls) == 0), review.SameHeads(heads, c.Pulls):
		return nil
	case len(heads) == 0:
		return fmt.Errorf("a verdict on %s names the pull request heads it covers; read the review again: %w", c.Subject(), ErrHeadsMoved)
	}
	return fmt.Errorf("%s is not at the pull request heads this verdict covers; read the review again: %w", c.Subject(), ErrHeadsMoved)
}

// roundNeeds is the round's needs_person column: null when nobody judged the
// change, so that an agent's approval does not count, else the server's reasons
// and then the caller's.
func roundNeeds(in model.ReviewRoundInput, by Reviewer) ([]string, error) {
	out := slices.Clone(by.NeedsPerson)
	for _, n := range in.NeedsPerson {
		n = strings.Join(strings.Fields(n), " ")
		if n == "" || slices.Contains(out, n) {
			continue
		}
		if len(n) > maxNeedsPersonLength {
			return nil, fmt.Errorf("a needs_person reason is at most %d bytes: %w", maxNeedsPersonLength, ErrInvalidInput)
		}
		out = append(out, n)
	}
	if len(in.NeedsPerson) > maxNeedsPerson {
		return nil, fmt.Errorf("a round gives at most %d needs_person reasons: %w", maxNeedsPerson, ErrInvalidInput)
	}
	if by.Judged {
		return nonNil(out), nil
	}
	return out, nil // nil unless the caller gave a reason
}

// settleThreads resolves the open threads the round settles, before its verdict
// is judged. One that is closed already needs nothing. An agent settles its own
// threads only: another reviewer's request is not its to drop.
func settleThreads(tx *sql.Tx, now time.Time, reviewID int64, ids []int64, by Reviewer, eventID int64) error {
	for _, id := range slices.Compact(slices.Sorted(slices.Values(ids))) {
		var review int64
		var author, status string
		err := tx.QueryRow(`SELECT coalesce(review_id, 0), author_id, status FROM review_threads WHERE id = $1`, id).
			Scan(&review, &author, &status)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read thread %d: %w", id, err)
		}
		switch {
		case review != reviewID:
			return fmt.Errorf("thread %d is not a thread of review %d: %w", id, reviewID, ErrInvalidInput)
		case status != "open":
			continue
		case !by.Person && author != by.Actor:
			return fmt.Errorf("thread %d is %s's; only its author or a person resolves it: %w", id, author, ErrForbidden)
		}
		if _, err := ResolveThread(tx, now, id, by.Actor, "resolved", eventID); err != nil {
			return err
		}
	}
	return nil
}

// lockReviewTask locks the task a change review is over and returns its state,
// or "" for a review of anything else. Lock order is task, then review: the close hook
// in transitionKnown holds the task when it reaches the review, so a writer
// that may transition the task takes the task first.
func lockReviewTask(tx *sql.Tx, reviewID int64) (string, error) {
	var state string
	err := tx.QueryRow(
		`SELECT t.state FROM tasks t JOIN reviews r ON r.task_id = t.id WHERE r.id = $1 FOR UPDATE OF t`,
		reviewID).Scan(&state)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("lock task of review %d: %w", reviewID, err)
	}
	return state, nil
}

// lockReviewedDoc locks the document a review is of, if it is of one. AcceptDoc
// holds the document when it closes the review, so a verdict, which may accept
// the document (WL-REQ-1659), takes them in the same order.
func lockReviewedDoc(tx *sql.Tx, reviewID int64) error {
	var doc int64
	err := tx.QueryRow(`SELECT doc_id FROM reviews WHERE id = $1 AND doc_id IS NOT NULL`, reviewID).Scan(&doc)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read document of review %d: %w", reviewID, err)
	}
	return LockDocForAccept(tx, doc)
}

// checkReviewer refuses a verdict on a change from somebody who may not decide it
// (WL-RULE-1321), and reports whether it is a self review: a person deciding, in
// their own session, a change their own agent wrote. Nobody decides while they
// hold the task's lease. An agent never decides a change that is its own by
// assignment or as the pull request's author, nor, where there is a gate, one
// whose lease it held before. No row records the agent session behind a round,
// so the lease holder stands in for it.
func checkReviewer(ctx context.Context, tx *sql.Tx, c *GateChange, by Reviewer) (selfReview bool, err error) {
	b, err := changeBars(ctx, tx, c, by.Actor)
	if err != nil {
		return false, err
	}
	switch {
	case b.Lease || (b.Assignee && !by.Person):
		return false, fmt.Errorf("self-approval: %s holds the lease or the assignment of task %s: %w", by.Actor, c.Task, ErrForbidden)
	case by.Person:
		return b.wrote(), nil
	case b.Author:
		return false, fmt.Errorf("self-approval: %s opened a pull request of %s: %w", by.Actor, c.Subject(), ErrForbidden)
	case !c.Gated():
		return false, nil
	case b.HadLease:
		return false, fmt.Errorf("self-approval: %s held the lease of task %s: %w", by.Actor, c.Task, ErrForbidden)
	case by.TaskToken:
		return false, fmt.Errorf("a task-scoped token decides no change: %w", ErrForbidden)
	}
	var kind string
	if err := tx.QueryRowContext(ctx, `SELECT kind FROM actors WHERE id = $1`, by.Actor).Scan(&kind); err != nil {
		return false, fmt.Errorf("read actor %s: %w", by.Actor, err)
	}
	if kind == "human" {
		return false, fmt.Errorf("%s decides a change in the cockpit or with a `lode login` token, not through an agent: %w", by.Actor, ErrForbidden)
	}
	return false, nil
}

// decideReviewerLane resolves the reviewer's approvals lane at the review's
// base_ref. The lane is created first when the reviewer joined the roster
// after it was requested; a lane already in the verdict's state is left
// alone, so a repeated approval is not an error.
func decideReviewerLane(tx *sql.Tx, ts time.Time, rev *model.Review, actorID, decision, note string) error {
	entity := DocEntityID(rev.Doc)
	if _, err := InsertAwaitingApproval(tx, ts, "doc", entity, rev.BaseRef, actorID, nil, &actorID, nil); err != nil {
		return err
	}
	lane, err := ApprovalByKey(tx, "doc", entity, rev.BaseRef, actorID)
	if err != nil {
		return err
	}
	if want, _ := DecisionState(decision); lane.State == want {
		return nil
	}
	_, err = DecideApproval(tx, DecideInput{ApprovalID: lane.ID, Decision: decision, ActorID: actorID, Note: note, Now: ts})
	return err
}

// SubmitAuthorRound records the author's new round on a document review: the
// author read version in.BaseRef, which must be the document's current
// version and differ from the reviewed one. It is refused while a question is
// open (WL-REQ-1774). Every earlier verdict stops counting (WL-REQ-1777),
// and each reviewer gets an awaiting lane at the new version.
func SubmitAuthorRound(tx *sql.Tx, now time.Time, reviewID int64, in model.ReviewRoundInput, actorID string, eventID int64) (*model.Review, error) {
	if in.Verdict != "" {
		return nil, fmt.Errorf("an author round carries no verdict: %w", ErrInvalidInput)
	}
	if !roundClients[in.Client] {
		return nil, fmt.Errorf("client %q is not crit, web, cli or agent: %w", in.Client, ErrInvalidInput)
	}
	ctx := context.Background()
	if _, err := lockReviewTask(tx, reviewID); err != nil {
		return nil, err
	}
	rev, err := lockReview(tx, reviewID)
	if err != nil {
		return nil, err
	}
	author, err := reviewAuthor(tx, rev)
	if err != nil {
		return nil, err
	}
	if author == "" || actorID != author {
		return nil, fmt.Errorf("%s is not the author of review %d: %w", actorID, reviewID, ErrForbidden)
	}
	threads, err := reviewThreads(ctx, tx, reviewID)
	if err != nil {
		return nil, err
	}
	if review.OpenQuestion(threads) {
		return nil, fmt.Errorf("review %d has an open question; answer it in its thread first: %w", reviewID, ErrInvalidInput)
	}
	if rev.Doc == 0 {
		return submitChangeAuthorRound(tx, now, rev, threads, in, actorID, eventID)
	}
	var version int
	if err := tx.QueryRow(`SELECT version FROM docs WHERE id = $1`, rev.Doc).Scan(&version); err != nil {
		return nil, fmt.Errorf("read version of doc %d: %w", rev.Doc, err)
	}
	current := strconv.Itoa(version)
	if in.BaseRef != current {
		return nil, fmt.Errorf("doc %d is at version %s, not %q; read it again: %w", rev.Doc, current, in.BaseRef, ErrInvalidInput)
	}
	if in.BaseRef == rev.BaseRef {
		return nil, fmt.Errorf("nothing new to review: doc %d is still at version %s; a `lode rule edit` moves no version, so write the spec through `lode doc edit`: %w",
			rev.Doc, current, ErrInvalidInput)
	}
	ts := now.UTC().Truncate(time.Second)
	if _, err := tx.Exec(`UPDATE reviews SET base_ref = $2, round = round + 1, state = 'open' WHERE id = $1`,
		reviewID, current); err != nil {
		return nil, fmt.Errorf("advance review %d: %w", reviewID, err)
	}
	if err := RequestDocApproval(tx, ts, rev.Doc, version); err != nil {
		return nil, err
	}
	if err := recordReviewEvent(tx, ts, "wl:ReviewRoundSubmitted", iri.CURIE(iri.Review(reviewID)), actorID, eventID, map[string]any{
		"wl:reviewRole": "author", "wl:client": in.Client, "wl:focused": in.Focused, "wl:threadCount": 0,
	}); err != nil {
		return nil, err
	}
	return getReview(ctx, tx, reviewID)
}

// submitChangeAuthorRound is SubmitAuthorRound for a change review: in.BaseRef
// is the new head sha, in.Reanchors say where each open thread's line went
// (WL-REQ-1317). The server never sees the repository, so the client computes
// them. A thread left unnamed stays as it was. The task moves back to
// in_review when it was in_progress.
func submitChangeAuthorRound(tx *sql.Tx, now time.Time, rev *model.Review, threads []model.ReviewThread,
	in model.ReviewRoundInput, actorID string, eventID int64) (*model.Review, error) {
	if !gitSHA.MatchString(in.BaseRef) {
		return nil, fmt.Errorf("base_ref must be a 40-hex git sha, got %q: %w", in.BaseRef, ErrInvalidInput)
	}
	change, err := openChange(context.Background(), tx, rev.ID)
	if err != nil {
		return nil, err
	}
	// Where there is a gate, Worklode may have advanced the review already.
	if in.BaseRef == rev.BaseRef && !change.Gated() {
		return nil, fmt.Errorf("nothing new to review: review %d is already at %s: %w", rev.ID, in.BaseRef, ErrInvalidInput)
	}
	open, held := map[int64]bool{}, map[int64]bool{}
	for _, t := range threads {
		open[t.ID] = t.Status == "open"
		// The author does not drop a request the gate holds the change for,
		// whatever became of its line.
		held[t.ID] = change.Mode == review.GateEnforce && t.Intent == "change_request" && t.Author != actorID
	}
	ts := now.UTC().Truncate(time.Second)
	for _, ra := range in.Reanchors {
		if !open[ra.Thread] {
			return nil, fmt.Errorf("thread %d is not an open thread of review %d: %w", ra.Thread, rev.ID, ErrInvalidInput)
		}
		switch {
		case ra.Status == "obsolete" && held[ra.Thread]:
		case ra.Status == "obsolete":
			if _, err := ResolveThread(tx, ts, ra.Thread, actorID, "obsolete", eventID); err != nil {
				return nil, err
			}
		case ra.Status == "" && ra.Anchor.Line > 0 && ra.Anchor.BlobSHA != "":
			if _, err := tx.Exec(`UPDATE review_threads SET line_number = $2, blob_sha = $3 WHERE id = $1`,
				ra.Thread, ra.Anchor.Line, ra.Anchor.BlobSHA); err != nil {
				return nil, fmt.Errorf("re-anchor thread %d: %w", ra.Thread, err)
			}
		default:
			return nil, fmt.Errorf("re-anchor of thread %d needs a line and blob_sha, or status obsolete: %w", ra.Thread, ErrInvalidInput)
		}
		open[ra.Thread] = false
	}
	if in.BaseRef != rev.BaseRef {
		if err := advanceReview(tx, rev.ID, in.BaseRef); err != nil {
			return nil, err
		}
	}
	if err := recordReviewEvent(tx, ts, "wl:ReviewRoundSubmitted", iri.CURIE(iri.Review(rev.ID)), actorID, eventID, map[string]any{
		"wl:reviewRole": "author", "wl:client": in.Client, "wl:focused": in.Focused, "wl:threadCount": 0,
	}); err != nil {
		return nil, err
	}
	if rev.Task == "" {
		return getReview(context.Background(), tx, rev.ID)
	}
	var state string
	if err := tx.QueryRow(`SELECT state FROM tasks WHERE id = $1`, rev.Task).Scan(&state); err != nil {
		return nil, fmt.Errorf("read state of task %s: %w", rev.Task, err)
	}
	if state == "in_progress" {
		if err := Transition(tx, ts, rev.Task, "in_progress", "in_review", eventID); err != nil {
			return nil, err
		}
	}
	return getReview(context.Background(), tx, rev.ID)
}

// advanceReview moves a change review to the commit baseRef, a new round.
func advanceReview(tx *sql.Tx, id int64, baseRef string) error {
	if _, err := tx.Exec(`UPDATE reviews SET base_ref = $2, round = round + 1, state = 'open' WHERE id = $1`, id, baseRef); err != nil {
		return fmt.Errorf("advance review %d: %w", id, err)
	}
	return nil
}

// CloseReview closes an open review with outcome and emits wl:ReviewClosed.
func CloseReview(tx *sql.Tx, now time.Time, reviewID int64, outcome string, eventID int64) error {
	if _, err := lockReview(tx, reviewID); err != nil {
		return err
	}
	ts := now.UTC().Truncate(time.Second)
	if _, err := tx.Exec(`UPDATE reviews SET state = 'closed', closed_at = $2 WHERE id = $1`, reviewID, ts); err != nil {
		return fmt.Errorf("close review %d: %w", reviewID, err)
	}
	return recordReviewEvent(tx, ts, "wl:ReviewClosed", iri.CURIE(iri.Review(reviewID)), "", eventID,
		map[string]any{"wl:outcome": outcome})
}

// closeTaskReview closes the task's open review, if any, with outcome. The
// caller holds the task row, and CloseReview moves no task, so a close cannot
// re-enter transitionKnown. A task lands when its first repository does, and the
// gate still needs the review for a pull request open in another: the review loop
// closes it after the last one (GateReviewWork).
func closeTaskReview(tx *sql.Tx, now time.Time, taskID, outcome string, eventID int64) error {
	var id int64
	err := tx.QueryRow(`SELECT id FROM reviews WHERE task_id = $1 AND closed_at IS NULL`, taskID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read open review of task %s: %w", taskID, err)
	}
	if c, err := openChange(context.Background(), tx, id); err != nil {
		return err
	} else if c.Gated() && len(c.Pulls) > 0 {
		return nil
	}
	return CloseReview(tx, now, id, outcome, eventID)
}

// escalateOnQuestions replies on each open question of the task's open review,
// so the reviewer sees why the answer is late (WL-REQ-1774). The reply's
// author role comes from the lease, so this runs before the lease is released.
func escalateOnQuestions(tx *sql.Tx, now time.Time, taskID, escalation, actorID string, eventID int64) error {
	rows, err := tx.Query(
		`SELECT th.id FROM review_threads th JOIN reviews r ON r.id = th.review_id
		  WHERE r.task_id = $1 AND r.closed_at IS NULL AND th.intent = 'question' AND th.status = 'open'
		  ORDER BY th.id`, taskID)
	if err != nil {
		return fmt.Errorf("open questions of task %s: %w", taskID, err)
	}
	threads, err := collectRows(rows, "open questions of task "+taskID, func(row rowScanner) (int64, error) {
		var id int64
		err := row.Scan(&id)
		return id, err
	})
	if err != nil || len(threads) == 0 {
		return err
	}
	// Task before review, the order lockReviewTask states.
	if _, err := tx.Exec(`SELECT 1 FROM tasks WHERE id = $1 FOR UPDATE`, taskID); err != nil {
		return fmt.Errorf("lock task %s: %w", taskID, err)
	}
	body := fmt.Sprintf("Escalated to %s: the plan or spec does not cover this, so the answer waits on it.", escalation)
	for _, th := range threads {
		if _, _, _, err := addReply(tx, now, th, body, actorID, eventID, true); err != nil {
			return err
		}
	}
	return nil
}

// closeDocReview closes the document's open review, if any, with outcome.
func closeDocReview(tx *sql.Tx, now time.Time, docID int64, outcome string, eventID int64) error {
	var id int64
	err := tx.QueryRow(`SELECT id FROM reviews WHERE doc_id = $1 AND closed_at IS NULL`, docID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read open review of doc %d: %w", docID, err)
	}
	return CloseReview(tx, now, id, outcome, eventID)
}
