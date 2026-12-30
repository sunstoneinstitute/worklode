// WL-REQ-124: one approvals table for every entity that needs a
// human decision. Functions here are tx-scoped so the GitHub review ingest
// and the web decide handler both call them inside a RecordEvent
// transaction (WL-REQ-229).

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// Approval is one row of the approvals table. It is model.Approval: the row
// crosses the HTTP boundary on GET /api/v1/approvals, so it is declared once,
// in internal/model (WL-RULE-1349), and scanned into directly here.
type Approval = model.Approval

// PREntityID renders the approvals entity_id for a pull request: the webhook
// ingest and the queue reader must share this one spelling.
func PREntityID(repo string, number int64) string {
	return fmt.Sprintf("%s#%d", repo, number)
}

// DocEntityID renders the approvals entity_id for a document: "doc:" plus the
// docs.id. Same contract as PREntityID — writer and reader share one spelling
// — and it stays parseable back to the id, which is what lets the queue query
// correlate a row to its docs row (and its project) in SQL. The spelling
// itself lives in internal/model, where the CLI can reach it too.
func DocEntityID(docID int64) string {
	return model.DocEntityID(docID)
}

// InsertAwaitingApproval materializes one requirement as an 'awaiting' row,
// idempotent on the whole unique key: entity_kind, entity_id,
// subject_revision, lane and review_kind. This writer creates ordinary
// reviews, so review_kind takes its 'review' default. Two reviewer lanes on
// one document revision coexist; a redelivered or reopened PR, which rewrites
// the same no-lane row, still does not duplicate the requirement. Returns
// whether a row was inserted, so materialization can count and event payloads
// can say what actually changed.
func InsertAwaitingApproval(tx *sql.Tx, now time.Time,
	entityKind, entityID, subjectRevision, lane string,
	requiredRole, requiredActor, createdBy *string) (bool, error) {
	res, err := tx.Exec(
		`INSERT INTO approvals
		   (entity_kind, entity_id, subject_revision, required_role,
		    required_actor, lane, state, created_at, created_by)
		 VALUES ($1, $2, $3, $4, $5, $6, 'awaiting', $7, $8)
		 ON CONFLICT (entity_kind, entity_id, subject_revision, lane, review_kind) DO NOTHING`,
		entityKind, entityID, subjectRevision, requiredRole, requiredActor, lane,
		now.UTC(), createdBy)
	if err != nil {
		return false, fmt.Errorf("insert awaiting approval %s %s@%s lane %q: %w",
			entityKind, entityID, subjectRevision, lane, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("insert awaiting approval %s %s@%s lane %q: %w",
			entityKind, entityID, subjectRevision, lane, err)
	}
	return n > 0, nil
}

// RequestDocApproval materializes WL-REQ-170's durable reviewer set (WL-359:
// doc_reviewers, assigned separately via SetDocReviewers) for one document
// revision: one 'awaiting' row per assigned reviewer, all on the same
// subject_revision (the docs.version the reviewers see), which is exactly the
// shape migration 0064's per-lane unique key permits. Re-running it for the
// same version is a no-op, and a reviewer assigned later gets only the new
// lane the next time this runs.
//
// WL-REQ-124's role-scoped lanes (a flow requiring "someone in this group")
// call InsertAwaitingApproval directly with a required_role: that assignment
// is project policy, not a document's own reviewer set, and the two lane
// kinds coexist on one revision under 0064's key without conflict.
func RequestDocApproval(tx *sql.Tx, now time.Time, docID int64, version int) error {
	reviewers, err := docReviewers(tx, docID)
	if err != nil {
		return err
	}
	if len(reviewers) == 0 {
		return fmt.Errorf("%w: doc %d has no assigned reviewers; add them with `lode doc reviewers add` first", ErrInvalidInput, docID)
	}
	entityID := DocEntityID(docID)
	revision := strconv.Itoa(version)
	for _, r := range reviewers {
		// The reviewer is the lane: one reviewer owes one decision on this
		// revision, which is exactly the row 0064's key keeps distinct.
		if _, err := InsertAwaitingApproval(tx, now, "doc", entityID, revision,
			r, nil, &r, nil); err != nil {
			return err
		}
	}
	return nil
}

// DefaultSubjectRevision returns the revision an ad-hoc requirement binds to
// when the caller names none: a document's or deliverable's current version, a
// task's updated_at (tasks carry no version column, and an approval without a
// revision can never be decided, WL-REQ-1608), "" for every other kind and for
// a deliverable nothing was submitted for.
//
// It doubles as the existence check the ad-hoc route needs: ErrNotFound when
// no row under kind has entityID, ErrInvalidInput for a kind outside
// model.ApprovalEntityKinds. Each arm matches entity_id the way the writer
// spells it, the same correlation approvalEntityJoins states.
func DefaultSubjectRevision(tx *sql.Tx, kind, entityID string) (string, error) {
	if kind == "doc" {
		var version int
		err := tx.QueryRow(`SELECT version FROM docs WHERE 'doc:' || id = $1`,
			entityID).Scan(&version)
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrNotFound
		}
		if err != nil {
			return "", fmt.Errorf("current version of %s: %w", entityID, err)
		}
		return strconv.Itoa(version), nil
	}
	if kind == "task" {
		var updated time.Time
		err := tx.QueryRow(`SELECT updated_at FROM tasks WHERE id = $1`, entityID).Scan(&updated)
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrNotFound
		}
		if err != nil {
			return "", fmt.Errorf("revision of task %s: %w", entityID, err)
		}
		return updated.UTC().Format(time.RFC3339Nano), nil
	}
	var query string
	switch kind {
	case "deliverable":
		query = `SELECT coalesce((SELECT 'v' || max(dv.n) FROM deliverable_versions dv
		                           WHERE dv.deliverable_id = d.id), '') FROM deliverables d WHERE d.id = $1`
	case "pr":
		query = `SELECT '' FROM github_pull_requests WHERE ` + prEntityIDSQL + ` = $1`
	default:
		return "", fmt.Errorf("%w: entity_kind %q is not one of %v",
			ErrInvalidInput, kind, model.ApprovalEntityKinds)
	}
	var revision string
	err := tx.QueryRow(query, entityID).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("look up %s %s: %w", kind, entityID, err)
	}
	return revision, nil
}

// ApprovalByKey loads the row migration 0064's unique key names — entity
// kind, entity id, subject revision and lane — so a caller that has just run
// InsertAwaitingApproval can return the row whether or not its own insert
// won. ErrNotFound when absent.
func ApprovalByKey(tx *sql.Tx, entityKind, entityID, subjectRevision, lane string) (*Approval, error) {
	a, err := scanApproval(tx.QueryRow(
		`SELECT `+approvalColumns+` FROM approvals
		 WHERE entity_kind = $1 AND entity_id = $2
		   AND subject_revision = $3 AND lane = $4`,
		entityKind, entityID, subjectRevision, lane))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("approval for %s %s@%s lane %q: %w",
			entityKind, entityID, subjectRevision, lane, err)
	}
	return a, nil
}

// scanString reads a single-column string row — the shared scan collectRows
// takes for every one-column query in this file.
func scanString(row rowScanner) (string, error) {
	var s string
	err := row.Scan(&s)
	return s, err
}

// docReviewers returns doc's durable reviewer set (WL-359), in assignment
// order.
func docReviewers(tx *sql.Tx, docID int64) ([]string, error) {
	rows, err := tx.Query(
		`SELECT actor_id FROM doc_reviewers WHERE doc_id = $1 ORDER BY assigned_at, actor_id`,
		docID)
	if err != nil {
		return nil, fmt.Errorf("load reviewers for doc %d: %w", docID, err)
	}
	return collectRows(rows, fmt.Sprintf("load reviewers for doc %d", docID), scanString)
}

// docReviewersCtx is docReviewers for a caller with a context and no open
// transaction — GetDoc's shape, not RequestDocApproval's.
func (s *Store) docReviewersCtx(ctx context.Context, docID int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT actor_id FROM doc_reviewers WHERE doc_id = $1 ORDER BY assigned_at, actor_id`,
		docID)
	if err != nil {
		return nil, fmt.Errorf("load reviewers for doc %d: %w", docID, err)
	}
	return collectRows(rows, fmt.Sprintf("load reviewers for doc %d", docID), scanString)
}

// SetDocReviewers changes doc's durable reviewer set (WL-REQ-1658): in.Add
// and in.Remove leave the other reviewers assigned, and with neither,
// in.Reviewers replaces the set. The new set is computed under the document
// row's lock, so concurrent adds and removes cannot drop each other. The set is
// not versioned: it survives an accept/revise cycle.
//
// Removing a reviewer whose approval stands on the current version is refused
// with ErrReviewerLocked (WL-RULE-1882).
//
// The current owner or an admin may change it — the same authority
// TransferDocOwner checks — since who reviews a document is the same kind of
// call as who owns it: the author's, not a role's.
func SetDocReviewers(tx *sql.Tx, now time.Time, docID int64, actorID string, in model.SetDocReviewersInput, eventID int64) error {
	d, err := lockDoc(tx, docID)
	if err != nil {
		return err
	}
	if err := checkDocOwnerOrAdmin(tx, docID, d.owner, actorID); err != nil {
		return err
	}
	edit := len(in.Add) > 0 || len(in.Remove) > 0
	if edit && len(in.Reviewers) > 0 {
		return fmt.Errorf("%w: send reviewers, or add and remove, not both", ErrInvalidInput)
	}
	for _, r := range slices.Concat(in.Reviewers, in.Add, in.Remove) {
		// required_actor (via doc_reviewers.actor_id) is an FK to actors, so
		// an unknown reviewer would otherwise surface as a constraint
		// violation — a 500 naming a constraint instead of the name the
		// caller got wrong.
		if err := checkActorExists(tx, r); err != nil {
			return err
		}
	}
	old, err := docReviewers(tx, docID)
	if err != nil {
		return err
	}
	want := in.Reviewers
	if edit {
		want = slices.Concat(old, in.Add)
		for _, r := range in.Remove {
			if slices.Contains(in.Add, r) {
				return fmt.Errorf("%w: %s is both added and removed", ErrInvalidInput, r)
			}
		}
		want = slices.DeleteFunc(want, func(r string) bool { return slices.Contains(in.Remove, r) })
	}
	for _, r := range old {
		if slices.Contains(want, r) {
			continue
		}
		// FOR UPDATE waits out a decision in flight on this lane, so it cannot
		// slip past the lock.
		var state string
		err := tx.QueryRow(
			`SELECT state FROM approvals
			 WHERE entity_kind = 'doc' AND entity_id = $1 AND subject_revision = $2
			   AND required_actor = $3
			 ORDER BY (state = 'approved') DESC LIMIT 1 FOR UPDATE`,
			DocEntityID(docID), strconv.Itoa(d.version), r).Scan(&state)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("load approval of %s on doc %d: %w", r, docID, err)
		}
		if state == "approved" {
			return fmt.Errorf("%w: %s approved version %d and cannot be removed", ErrReviewerLocked, r, d.version)
		}
		if _, err := tx.Exec(`DELETE FROM doc_reviewers WHERE doc_id = $1 AND actor_id = $2`, docID, r); err != nil {
			return fmt.Errorf("remove reviewer %s from doc %d: %w", r, docID, err)
		}
	}
	for _, r := range want {
		// DO NOTHING keeps an assigned reviewer's row, and makes a repeated
		// name the same set rather than a doc_reviewers_pkey 500.
		if _, err := tx.Exec(
			`INSERT INTO doc_reviewers (doc_id, actor_id, assigned_at) VALUES ($1, $2, $3)
			 ON CONFLICT DO NOTHING`,
			docID, r, now.UTC()); err != nil {
			return fmt.Errorf("assign reviewer %s to doc %d: %w", r, docID, err)
		}
	}
	got, err := docReviewers(tx, docID)
	if err != nil {
		return err
	}
	return logDocChange(tx, docID, eventID, map[string]string{
		"field": "reviewers",
		"old":   strings.Join(old, ","),
		"new":   strings.Join(got, ","),
	})
}

// DocReviewersAwaiting returns the reviewer ids doc's current version still
// owes an approval from — WL-REQ-170's "who still owes a review on this
// document" as a query, oldest lane first. A document's reviewer set is
// several open lanes on purpose, unlike the PR ingest's single no-lane row,
// so this reads every open one rather than the newest.
func (s *Store) DocReviewersAwaiting(ctx context.Context, docID int64) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT required_actor FROM approvals
		 WHERE entity_kind = 'doc' AND entity_id = $1
		   AND state IN ('awaiting', 'changes_requested')
		   AND required_actor IS NOT NULL
		 ORDER BY id`,
		DocEntityID(docID))
	if err != nil {
		return nil, fmt.Errorf("reviewers awaiting for doc %d: %w", docID, err)
	}
	return collectRows(rows, fmt.Sprintf("reviewers awaiting for doc %d", docID), scanString)
}

// openDocApprovals counts the open ('awaiting' or 'changes_requested') rows
// bound to one entity revision, across every lane — "does anyone still owe a
// decision on exactly this version". Shared by the accept gate below and by
// OpenApprovalBound, so the doc-lifecycle guard and the gate it feeds cannot
// disagree about what counts as open.
const openDocApprovals = `SELECT count(*) FROM approvals
	 WHERE entity_kind = $1 AND entity_id = $2 AND subject_revision = $3
	   AND state IN ('awaiting', 'changes_requested')`

// OpenApprovalBound reports whether such a row exists — the guard fact the
// doc-lifecycle watcher's approval-on-submit rule consults before
// materializing another one (WL-REQ-170).
func (s *Store) OpenApprovalBound(ctx context.Context, entityKind, entityID, revision string) (bool, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, openDocApprovals,
		entityKind, entityID, revision).Scan(&n); err != nil {
		return false, fmt.Errorf("open approvals on %s %s@%s: %w",
			entityKind, entityID, revision, err)
	}
	return n > 0, nil
}

// checkDocReviewerGate is AcceptDoc's mechanical approval gate, in two parts,
// both scoped to the version being accepted.
//
// The named half (WL-REQ-170) is the stored reviewer set: every reviewer
// WL-359's doc_reviewers names for id must hold an 'approved' approvals row
// at version, or the accept is refused naming who is still owed a decision. A
// reviewer with no row at all, an 'awaiting' row, or a 'changes_requested'
// row all read the same here — not yet approved. An empty reviewer set skips
// this half.
//
// The unnamed half (WL-REQ-124) then refuses while any open row remains on that
// version. It is what catches the unlaned row a submission materializes,
// which names no reviewer and so is invisible to the half above; it also
// catches a role-scoped lane (WL-REQ-124) nobody was named for. The two cannot
// double-report: the named half returns first, and once it passes, every row
// it covers is approved and no longer counted here.
//
// A row at an older version never blocks either half: RequestDocApproval
// opens a fresh set of lanes on every revision, and the version bump
// superseded whatever came before. A document with no reviewer set and no row
// accepts exactly as it did before this gate existed — nothing already in
// flight is trapped by it.
func checkDocReviewerGate(tx *sql.Tx, id int64, version int) error {
	entityID := DocEntityID(id)
	revision := strconv.Itoa(version)
	reviewers, err := docReviewers(tx, id)
	if err != nil {
		return err
	}
	if len(reviewers) > 0 {
		states := make(map[string]string, len(reviewers))
		for _, r := range reviewers {
			a, err := ApprovalByKey(tx, "doc", entityID, revision, r)
			if errors.Is(err, ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			states[r] = a.State
		}
		if err := reviewerGateRefusal(id, reviewers, states); err != nil {
			return err
		}
	}
	var open int
	if err := tx.QueryRow(openDocApprovals, "doc", entityID, revision).Scan(&open); err != nil {
		return fmt.Errorf("open approvals on doc %d@%s: %w", id, revision, err)
	}
	return openApprovalRefusal(id, open)
}

// checkDocReviewerGateCtx is checkDocReviewerGate for CheckDocAcceptable's
// pre-flight, which reads outside a transaction — so the two cannot answer
// differently about whether an accept would be refused. Both halves live in
// both, for that reason.
func (s *Store) checkDocReviewerGateCtx(ctx context.Context, id int64, version int) error {
	entityID := DocEntityID(id)
	revision := strconv.Itoa(version)
	reviewers, err := s.docReviewersCtx(ctx, id)
	if err != nil {
		return err
	}
	if len(reviewers) > 0 {
		rows, err := s.db.QueryContext(ctx,
			`SELECT lane, state FROM approvals
			 WHERE entity_kind = 'doc' AND entity_id = $1 AND subject_revision = $2
			   AND lane = ANY($3)`,
			entityID, revision, reviewers)
		if err != nil {
			return fmt.Errorf("reviewer approvals for doc %d: %w", id, err)
		}
		states := make(map[string]string, len(reviewers))
		for rows.Next() {
			var lane, state string
			if err := rows.Scan(&lane, &state); err != nil {
				rows.Close()
				return fmt.Errorf("reviewer approvals for doc %d: %w", id, err)
			}
			states[lane] = state
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("reviewer approvals for doc %d: %w", id, err)
		}
		if err := reviewerGateRefusal(id, reviewers, states); err != nil {
			return err
		}
	}
	var open int
	if err := s.db.QueryRowContext(ctx, openDocApprovals, "doc", entityID, revision).Scan(&open); err != nil {
		return fmt.Errorf("open approvals on doc %d@%s: %w", id, revision, err)
	}
	return openApprovalRefusal(id, open)
}

// openApprovalRefusal is the unnamed half's refusal: open says how many rows
// on the version being accepted still owe a decision. nil at zero.
func openApprovalRefusal(id int64, open int) error {
	if open == 0 {
		return nil
	}
	return fmt.Errorf("doc %d has %d open approval(s) on the version being accepted; decide them at /reviews: %w: %w",
		id, open, ErrMissingApprovals, ErrForbidden)
}

// reviewerGateRefusal builds checkDocReviewerGate's refusal from each
// reviewer's approval state ("" when none is on file at this version):
// anything but "approved" counts as missing, named in reviewer (assignment)
// order. nil once nothing is missing.
func reviewerGateRefusal(id int64, reviewers []string, states map[string]string) error {
	var missing []string
	for _, r := range reviewers {
		if states[r] != "approved" {
			missing = append(missing, r)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("doc %d is missing review approval from %s; see /reviews: %w: %w",
		id, strings.Join(missing, ", "), ErrMissingApprovals, ErrForbidden)
}

// checkActorExists returns ErrInvalidInput naming id when no actor has it.
func checkActorExists(tx *sql.Tx, id string) error {
	var exists bool
	err := tx.QueryRow(`SELECT true FROM actors WHERE id = $1`, id).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: no actor %q", ErrInvalidInput, id)
	}
	if err != nil {
		return fmt.Errorf("look up actor %s: %w", id, err)
	}
	return nil
}

// approvalColumns is the SELECT list scanApproval expects, in order.
const approvalColumns = `id, entity_kind, entity_id, subject_revision, lane,
	required_role, required_actor, resolving_actor, state, review_kind, note,
	exception_authorized_by, created_at, created_by, resolved_at, decision_note`

func scanApproval(row rowScanner) (*Approval, error) {
	var a Approval
	err := row.Scan(&a.ID, &a.EntityKind, &a.EntityID, &a.SubjectRevision,
		&a.Lane, &a.RequiredRole, &a.RequiredActor, &a.ResolvingActor, &a.State,
		&a.ReviewKind, &a.Note, &a.ExceptionAuthorizedBy,
		&a.CreatedAt, &a.CreatedBy, &a.ResolvedAt, &a.DecisionNote)
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// OpenApprovalForLane returns the open row — state 'awaiting' or
// 'changes_requested', both counting as open — for one lane of one entity;
// ErrNotFound otherwise. It replaces OpenApprovalForEntity: with WL-REQ-124's
// lanes, "the" open row of an entity is no longer a single thing. The PR
// ingest reads lane "". ORDER BY id DESC is a deterministic tiebreak, not a
// selector: the key keeps at most one open row per lane in practice.
func OpenApprovalForLane(tx *sql.Tx, entityKind, entityID, lane string) (*Approval, error) {
	a, err := scanApproval(tx.QueryRow(
		`SELECT `+approvalColumns+` FROM approvals
		 WHERE entity_kind = $1 AND entity_id = $2 AND lane = $3
		   AND state IN ('awaiting', 'changes_requested')
		 ORDER BY id DESC LIMIT 1`,
		entityKind, entityID, lane))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("open approval for %s %s lane %q: %w",
			entityKind, entityID, lane, err)
	}
	return a, nil
}

// OpenApprovalsForEntity lists every open row of one entity, in lane order —
// the whole set of decisions it is still waiting on.
func OpenApprovalsForEntity(tx *sql.Tx, entityKind, entityID string) ([]Approval, error) {
	rows, err := tx.Query(
		`SELECT `+approvalColumns+` FROM approvals
		 WHERE entity_kind = $1 AND entity_id = $2
		   AND state IN ('awaiting', 'changes_requested')
		 ORDER BY lane, id`,
		entityKind, entityID)
	if err != nil {
		return nil, fmt.Errorf("open approvals for %s %s: %w", entityKind, entityID, err)
	}
	return collectRows(rows, fmt.Sprintf("open approvals for %s %s", entityKind, entityID),
		byValue(scanApproval))
}

// ResolveApproval stamps state, resolving_actor and resolved_at for a verdict
// given outside Worklode, as the pull request review ingest does. It carries
// no decision note and drops the one an earlier decision left. There is no
// state guard here: callers reach the row through OpenApprovalForLane (or
// their own open-state check) first.
func ResolveApproval(tx *sql.Tx, id int64, state string,
	resolvingActor *string, at time.Time) error {
	return resolveApproval(tx, id, state, resolvingActor, nil, at)
}

// resolveApproval is the one write of a decision's columns, shared by
// ResolveApproval and DecideApproval so the two paths cannot drift.
func resolveApproval(tx *sql.Tx, id int64, state string,
	resolvingActor, note *string, at time.Time) error {
	_, err := tx.Exec(
		`UPDATE approvals SET state = $1, resolving_actor = $2, resolved_at = $3,
		   decision_note = $4
		 WHERE id = $5`,
		state, resolvingActor, at.UTC(), note, id)
	if err != nil {
		return fmt.Errorf("resolve approval %d: %w", id, err)
	}
	return nil
}

// DecideInput is one decision on an approval, as the web act submits it.
// Groups is the decider's stored groups claim, carried from the session
// subject: WL-REQ-124 gates the act on a session precisely so it is no older
// than the login that refreshed it.
type DecideInput struct {
	ApprovalID int64
	Decision   string // approve | request_changes | reject
	ActorID    string // the deciding actor; never "" (requireSession holds)
	Groups     []string
	// HumanSession is true when a human decides on their own credential: a
	// cockpit session or a `lode login` token, never a task-scoped one.
	HumanSession bool
	Now          time.Time
	// Revision is the subject_revision the decider read. A sign-off on the
	// editorial path must carry it; any decision that carries one is refused
	// when the row has moved on.
	Revision string
	// Note says why. A decision that sends the work back or refuses it must
	// carry one (WL-REQ-1847).
	Note string
	// EventID is the event recording this decision. A promotion hangs its
	// writes on it.
	EventID int64
	// Flows is the instance's loaded flow set; a promotion snapshots the one
	// that matches the new project's labels.
	Flows []model.ApprovalFlow
}

// ErrNoDecisionNote refuses a request for changes or a rejection that does not
// say why (WL-REQ-1847).
var ErrNoDecisionNote = fmt.Errorf("%w: a request for changes and a rejection each need a note saying why", ErrInvalidInput)

// DecideApproval records a decision on an open approval: CheckDecision over
// the row and its DecisionFacts, then what the request itself has to carry (a
// revision, a note), then ResolveApproval. A decision the rules refuse
// returns their sentinel; an unknown approval is ErrNotFound. An allowed
// self-decision stamps the author as exception_authorized_by, so the row
// records that it was self-reviewed.
//
// The row is locked FOR UPDATE, so two concurrent decisions serialize and the
// second sees the resolved state rather than overwriting it: ResolveApproval
// itself has no state guard.
func DecideApproval(tx *sql.Tx, in DecideInput) (*Approval, error) {
	state, ok := DecisionState(in.Decision)
	if !ok {
		return nil, fmt.Errorf("%w: unknown decision %q", ErrInvalidInput, in.Decision)
	}
	if in.ActorID == "" {
		return nil, fmt.Errorf("%w: a decision needs a deciding actor", ErrInvalidInput)
	}

	// A closed project is CheckDecision's to refuse, so that the refusal is the
	// one the pages show.
	if err := lockApprovalSubject(tx, in.ApprovalID); err != nil && !errors.Is(err, ErrProjectClosed) {
		return nil, err
	}
	a, err := scanApproval(tx.QueryRow(
		`SELECT `+approvalColumns+` FROM approvals WHERE id = $1 FOR UPDATE`,
		in.ApprovalID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load approval %d: %w", in.ApprovalID, err)
	}
	facts, err := decisionFacts(context.Background(), tx, in.ActorID, []int64{a.ID})
	if err != nil {
		return nil, err
	}
	selfReview, err := CheckDecision(a, facts[a.ID], in.Groups, in.HumanSession)
	if err != nil {
		return nil, err
	}
	var note *string
	if n := strings.TrimSpace(in.Note); n != "" {
		note = &n
	}
	governed := facts[a.ID].governed != nil
	switch {
	case governed && in.Revision == "":
		return nil, fmt.Errorf("%w: say which version you are deciding on", ErrInvalidInput)
	case in.Revision != "" && in.Revision != a.SubjectRevision:
		return nil, ErrStaleRevision
	case note == nil && state != "approved":
		return nil, ErrNoDecisionNote
	}
	if selfReview {
		if _, err := tx.Exec(
			`UPDATE approvals SET exception_authorized_by = $2 WHERE id = $1`,
			a.ID, in.ActorID); err != nil {
			return nil, fmt.Errorf("record self-review on approval %d: %w", a.ID, err)
		}
		a.ExceptionAuthorizedBy = &in.ActorID
	}

	if err := resolveApproval(tx, a.ID, state, &in.ActorID, note, in.Now); err != nil {
		return nil, err
	}
	if err := clearPatchedOnFullApproval(tx, a, state); err != nil {
		return nil, err
	}
	if a.ReviewKind == "impact" && ImpactDecisionEffect(state) == ImpactReopen {
		if governed {
			err = reopenSignOffs(tx, a, in)
		} else {
			err = reopenDependentReview(tx, in.Now, a)
		}
		if err != nil {
			return nil, err
		}
	}
	a.State = state
	a.ResolvingActor = &in.ActorID
	resolvedAt := in.Now.UTC()
	a.ResolvedAt = &resolvedAt
	a.DecisionNote = note
	return a, nil
}

// reopenDependentReview is ImpactReopen's side effect (WL-REQ-124): the prior
// approver says their decision no longer holds, so the dependent goes back
// into review at the revision that approval bound.
//
// The insert is what the spec asks for, and it lands whenever the approved
// row sits in a named reviewer lane. On an unlaned row — every PR, which is
// what governed references are recorded from today — the awaiting row would
// occupy the approved row's own unique key (entity_kind, entity_id,
// subject_revision, lane, review_kind), so the insert is absorbed and the
// approved row itself is reopened instead. Either way the dependent ends with
// one open review row at that revision, which is the outcome the reopen
// exists for.
func reopenDependentReview(tx *sql.Tx, now time.Time, impact *Approval) error {
	approved, err := approvedReviewFor(tx, impact.EntityKind, impact.EntityID)
	if err != nil || approved == nil {
		return err
	}
	inserted, err := InsertAwaitingApproval(tx, now, impact.EntityKind, impact.EntityID,
		approved.SubjectRevision, "", approved.RequiredRole, approved.RequiredActor, nil)
	if err != nil || inserted {
		return err
	}
	if _, err := tx.Exec(
		`UPDATE approvals SET state = 'awaiting', resolving_actor = NULL,
		   resolved_at = NULL, decision_note = NULL
		 WHERE id = $1`, approved.ID); err != nil {
		return fmt.Errorf("reopen review %d after an impact decision: %w", approved.ID, err)
	}
	return nil
}

// clearPatchedOnFullApproval is WL-REQ-170's other half: the WL-REQ-171 patched marks
// come off a document once its reviewers have settled the version that
// carries them. It runs on a document row only, after the decision is
// recorded, and clears nothing until every lane on that revision reads
// 'approved' — an open lane means someone still owes a decision, and a
// rejected one means the amendment did not pass, which is not a state the
// last approver's decision can undo.
//
// It lives here rather than in the web handler because it is a consequence of
// the decision, like the self-approval and qualification checks above it, and
// this is the one place a decision is recorded.
func clearPatchedOnFullApproval(tx *sql.Tx, a *Approval, state string) error {
	if a.EntityKind != "doc" || state != "approved" {
		return nil
	}
	docID, ok := model.DocIDFromEntityID(a.EntityID)
	if !ok {
		return nil
	}
	version, err := strconv.Atoi(a.SubjectRevision)
	if err != nil {
		// A document revision is always docs.version; anything else was
		// written by an ad-hoc requester and names no version to clear at.
		return nil
	}
	var unsettled int
	if err := tx.QueryRow(
		`SELECT count(*) FROM approvals
		  WHERE entity_kind = 'doc' AND entity_id = $1 AND subject_revision = $2
		    AND state <> 'approved'`,
		a.EntityID, a.SubjectRevision).Scan(&unsettled); err != nil {
		return fmt.Errorf("count open lanes on doc %d@%d: %w", docID, version, err)
	}
	if unsettled > 0 {
		return nil
	}
	return ClearPatchedSections(tx, docID, version)
}

// prEntityIDSQL renders a pull_requests row's approvals entity_id in SQL,
// unaliased (no "pr." table prefix).
const prEntityIDSQL = `repo || '#' || number`

// ApprovalDecisionFacts reads the DecisionFacts of each approval in ids for
// actorID, in one query however many there are, so a whole queue can say what
// its reader may decide. Rows that sign off an idea's dossier add the reads of
// loadIntake, once for all of them. An empty actorID matches nothing.
func (s *Store) ApprovalDecisionFacts(ctx context.Context, actorID string, ids []int64) (map[int64]DecisionFacts, error) {
	return decisionFacts(ctx, s.db, actorID, ids)
}

// decisionFacts is ApprovalDecisionFacts on any connection, so DecideApproval
// reads the same facts under its row lock. An author no row names comes back
// "", which IsSelfApproval never matches.
//
// WL-RULE-1321 refuses the lease holder and the agent session that authored
// the round; no row records the session behind a request, so the lease holder
// stands in for it.
// ponytail: an agent using its person's `lode login` token after the lease
// ended passes; recording the calling session on the request would close it.
func decisionFacts(ctx context.Context, db rowsQueryer, actorID string, ids []int64) (map[int64]DecisionFacts, error) {
	out := make(map[int64]DecisionFacts, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := db.QueryContext(ctx,
		`SELECT a.id,
		        CASE WHEN a.entity_kind = 'pr' THEN coalesce(pr.author, '')
		             ELSE coalesce(d.created_by, `+deliverableAuthor("del")+`, tk.created_by, '') END,
		        CASE WHEN a.entity_kind = 'pr' THEN coalesce(me.github_username, '')
		             ELSE $1::text END,
		        coalesce(d.kind = 'plan', false),
		        coalesce(p.approval_flow->'flow'->'self_review' ? a.entity_kind, false),
		        EXISTS (SELECT 1 FROM leases l
		                 WHERE l.task_id = pr.task_id AND l.actor_id = $1 AND l.released_at IS NULL),
		        EXISTS (SELECT 1 FROM approvals h
		                 WHERE h.entity_kind = a.entity_kind AND h.entity_id = a.entity_id
		                   AND h.review_kind <> 'impact' AND h.state = 'approved'
		                   AND h.resolving_actor = $1),
		        `+governedColumns+`
		 FROM approvals a
		 `+approvalEntityJoins+`
		 LEFT JOIN projects p ON p.id = `+approvalProjectID+`
		 LEFT JOIN actors me ON me.id = $1
		 `+governedJoin+`
		 WHERE a.id = ANY($2)`,
		actorID, ids)
	if err != nil {
		return nil, fmt.Errorf("decision facts for %s: %w", actorID, err)
	}
	defer rows.Close()
	dossiers := map[string][]int64{} // approvals of an idea's dossier, by intake task
	human := false
	for rows.Next() {
		var id int64
		var f DecisionFacts
		var g governedScan
		if err := rows.Scan(append([]any{&id, &f.Author, &f.Decider, &f.Plan, &f.FlowSelfReview,
			&f.HoldsLease, &f.PriorApprover}, g.dest()...)...); err != nil {
			return nil, fmt.Errorf("decision facts for %s: %w", actorID, err)
		}
		if g.dossierOf != "" {
			dossiers[g.dossierOf], human = append(dossiers[g.dossierOf], id), g.human
		}
		if v, err := g.version(); err != nil {
			return nil, fmt.Errorf("decision facts for %s: %w", actorID, err)
		} else if v != nil {
			f.governed = v
		}
		out[id] = f
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("decision facts for %s: %w", actorID, err)
	}
	if len(dossiers) == 0 {
		return out, nil
	}
	ideas, err := loadIntake(ctx, db, slices.Collect(maps.Keys(dossiers))...)
	if err != nil {
		return nil, err
	}
	for _, c := range ideas {
		for _, id := range dossiers[c.Idea.Task] {
			f := out[id]
			f.governed = &dossierRules{intakeState: c, human: human}
			out[id] = f
		}
	}
	return out, nil
}

// deliverableAuthor is the SQL for who wrote what is up for sign-off on
// deliverable d: the submitter of its current version, else whoever declared
// it. Promotion declares deliverables, which is no authorship of a version.
func deliverableAuthor(d string) string {
	return `(CASE WHEN EXISTS (SELECT 1 FROM deliverable_versions dv WHERE dv.deliverable_id = ` + d + `.id)
	              THEN (SELECT dv.created_by FROM deliverable_versions dv
	                     WHERE dv.deliverable_id = ` + d + `.id ORDER BY dv.n DESC LIMIT 1)
	              ELSE ` + d + `.created_by END)`
}

// projectForApproval returns the project owning what an approval governs; ""
// when nothing correlates (a PR with no task, a kind with no project column).
// A 'pr' reaches its project through the task its PR is correlated to; every
// other kind carries project_id on its own row.
func projectForApproval(tx *sql.Tx, kind, entityID string) (string, error) {
	var query string
	switch kind {
	case "pr":
		query = `SELECT coalesce(t.project_id, '') FROM github_pull_requests p
		           JOIN tasks t ON t.id = p.task_id
		          WHERE p.repo || '#' || p.number = $1`
	case "doc":
		query = `SELECT coalesce(project_id, '') FROM docs WHERE 'doc:' || id = $1`
	case "deliverable":
		query = `SELECT coalesce(project_id, '') FROM deliverables WHERE id = $1`
	case "task":
		query = `SELECT coalesce(project_id, '') FROM tasks WHERE id = $1`
	default:
		return "", nil
	}
	var projectID string
	err := tx.QueryRow(query, entityID).Scan(&projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("project for %s %s: %w", kind, entityID, err)
	}
	return projectID, nil
}

// SelfReviewAllowed reports whether the project's stamped flow lets the
// author of an entity of this kind decide their own approval (WL-REQ-1606).
// False when the entity has no project or the project no flow.
func SelfReviewAllowed(tx *sql.Tx, kind, entityID string) (bool, error) {
	projectID, err := projectForApproval(tx, kind, entityID)
	if err != nil || projectID == "" {
		return false, err
	}
	snap, err := ProjectApprovalFlow(tx, projectID)
	if err != nil || snap == nil {
		return false, err
	}
	return slices.Contains(snap.Flow.SelfReview, kind), nil
}

// ReopenApproval flips changes_requested back to awaiting (WL-REQ-124's
// re-request edge), clearing resolving_actor, resolved_at and the decision's
// note. No-op on any
// other state, including approved.
func ReopenApproval(tx *sql.Tx, id int64) error {
	_, err := tx.Exec(
		`UPDATE approvals SET state = 'awaiting', resolving_actor = NULL,
		   resolved_at = NULL, decision_note = NULL
		 WHERE id = $1 AND state = 'changes_requested'`,
		id)
	if err != nil {
		return fmt.Errorf("reopen approval %d: %w", id, err)
	}
	return nil
}

// SetRequiredActor fills required_actor when it is currently NULL (a later
// review_requested resolves a reviewer the open ingest could not).
func SetRequiredActor(tx *sql.Tx, id int64, actorID string) error {
	_, err := tx.Exec(
		`UPDATE approvals SET required_actor = $1
		 WHERE id = $2 AND required_actor IS NULL`,
		actorID, id)
	if err != nil {
		return fmt.Errorf("set required actor on approval %d: %w", id, err)
	}
	return nil
}

// ActorIDForGitHubLogin maps a GitHub login to an actor id via
// lower(github_username); "" when no actor matches.
func ActorIDForGitHubLogin(tx *sql.Tx, login string) (string, error) {
	var id string
	err := tx.QueryRow(
		`SELECT id FROM actors WHERE lower(github_username) = lower($1)`,
		login).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("actor for github login %s: %w", login, err)
	}
	return id, nil
}

// GetApproval loads one row by id; ErrNotFound when absent.
func (s *Store) GetApproval(ctx context.Context, id int64) (*Approval, error) {
	a, err := scanApproval(s.db.QueryRowContext(ctx,
		`SELECT `+approvalColumns+` FROM approvals WHERE id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get approval %d: %w", id, err)
	}
	return a, nil
}

// approvalEntityJoins correlates an approvals row to whatever it governs,
// one LEFT JOIN per entity_kind, each matching entity_id the way the writer
// spelled it (PREntityID, DocEntityID). Kept in one place so
// ListAwaitingApprovals and ApprovalsAwaiting cannot drift apart.
//
// Every join is a LEFT JOIN, and that is the point: a doc has no task between
// it and its project, and an entity_kind added later has no join here at all.
// An inner join would silently drop those rows from the queue — the one thing
// WL-REQ-124's "a missing approval is a visible row" cannot afford. A row whose
// kind nothing correlates still lists, with empty columns. (approvalPROpen
// below adds a narrower, deliberate exclusion on top of these joins — a
// pr-kind row whose PR has closed — which is a display decision, not a
// correlation failure; see its comment.)
//
// Every join is on a primary key (or pull_requests' unique repo+number), so
// no branch can fan a single approvals row out into several queue rows.
const approvalEntityJoins = `LEFT JOIN github_pull_requests pr
		ON a.entity_kind = 'pr' AND a.entity_id = pr.repo || '#' || pr.number
	LEFT JOIN tasks t ON t.id = pr.task_id
	LEFT JOIN docs d ON a.entity_kind = 'doc' AND a.entity_id = 'doc:' || d.id
	LEFT JOIN deliverables del ON a.entity_kind = 'deliverable' AND a.entity_id = del.id
	LEFT JOIN tasks tk ON a.entity_kind = 'task' AND a.entity_id = tk.id`

// approvalProjectID is the project an approvals row belongs to under those
// joins: through its task for a PR, directly for every other kind.
const approvalProjectID = `coalesce(t.project_id, d.project_id, del.project_id, tk.project_id)`

// approvalEntityTitle and approvalEntityURL are what a queue row renders of
// whichever entity join matched: the title a reader scans for, and the one
// address that opens it. A PR jumps out to GitHub and a deliverable to the
// address of the version under review, or its declared address if it has one;
// the rest are cockpit pages. A numbered
// document opens at its canonical URL, the same spelling as
// model.DocCanonicalURL. Every arm
// resolves to somewhere, because the queue renders the title as a link and
// an empty href is a link that reloads the page. A row no join correlates
// still lists, with both columns empty (see approvalEntityJoins).
//
// A task-kind row's own id is its EntityID, so the Task column below stays
// the PR's task and does not restate it.
const (
	approvalEntityTitle = `coalesce(pr.title, d.title, del.name, tk.title)`
	approvalEntityURL   = `coalesce(pr.url,
		'/projects/' || d.project_id || '/' || d.kind || '/' || nullif(d.number, 0),
		'/docs/' || d.id,
		(SELECT nullif(dv.url, '') FROM deliverable_versions dv
		  WHERE dv.deliverable_id = del.id AND 'v' || dv.n = split_part(a.subject_revision, '+', 1)),
		nullif(del.url, ''),
		'/projects/' || del.project_id || '/deliverables', '/tasks/' || tk.id)`
)

// approvalPROpen is true for every non-pr approval, every pr-kind approval
// not yet correlated to a pull_requests row, and every pr-kind approval
// whose PR is still open. Shared so the open-approval readers below cannot
// spell "hide a closed PR's stale approval" three different ways.
//
// This is a display filter, not a resolution: it never marks a row decided,
// and OpenApprovalForEntity (unfiltered, ingest-only) still finds it if a
// late review lands. Tasks carry no review requirement by default
// — the requirement pull_request_review ingest materializes as an
// awaiting row on every task-correlated PR open, regardless of policy — so
// a closed PR's still-awaiting row is not evidence a required sign-off was
// skipped, only that nobody can act on it any more (WL-663).
const approvalPROpen = `(a.entity_kind <> 'pr' OR pr.state IS NULL OR pr.state = 'open')`

// AwaitingApproval is one queue row: the approval plus what a person needs to
// act on it. Declared in internal/model for the same reason Approval is; see
// there for what each field means and when it is empty.
type AwaitingApproval = model.AwaitingApproval

// scanAwaitingApproval reads one row selected with the SELECT list
// ListAwaitingApprovals builds: approvalColumns qualified under "a", then the
// entity/task/project/actor columns in the order below. All of them scan
// through sql.NullString: under the LEFT JOINs every one can be NULL.
func scanAwaitingApproval(row rowScanner) (*AwaitingApproval, error) {
	var aa AwaitingApproval
	var title, url, author, taskID, projectID, projectName, actorName sql.NullString
	err := row.Scan(&aa.ID, &aa.EntityKind, &aa.EntityID, &aa.SubjectRevision,
		&aa.Lane, &aa.RequiredRole, &aa.RequiredActor, &aa.ResolvingActor,
		&aa.State, &aa.ReviewKind, &aa.Note, &aa.ExceptionAuthorizedBy,
		&aa.CreatedAt, &aa.CreatedBy, &aa.ResolvedAt, &aa.DecisionNote,
		&title, &url, &author, &taskID, &projectID, &projectName, &actorName)
	if err != nil {
		return nil, err
	}
	aa.Title = title.String
	aa.URL = url.String
	aa.Author = author.String
	aa.Task = taskID.String
	aa.Project = projectID.String
	aa.ProjectName = projectName.String
	if actorName.Valid {
		aa.RequiredActorName = &actorName.String
	}
	return &aa, nil
}

// awaitingApprovalSelect is the SELECT list and joins scanAwaitingApproval
// reads. Title/URL come from whichever entity join matched
// (approvalEntityTitle/URL); Author is the PR's login where there is one and
// otherwise the actor that filed the requirement.
var awaitingApprovalSelect = `SELECT ` + qualifyColumns(approvalColumns, "a") + `,
	        ` + approvalEntityTitle + `, ` + approvalEntityURL + `,
	        coalesce(pr.author, a.created_by), t.id,
	        ` + approvalProjectID + `, p.name, ra.display_name
	 FROM approvals a
	 ` + approvalEntityJoins + `
	 LEFT JOIN projects p ON p.id = ` + approvalProjectID + `
	 LEFT JOIN actors ra ON ra.id = a.required_actor`

// ListAwaitingApprovals is ListApprovals for the whole awaiting queue.
func (s *Store) ListAwaitingApprovals(ctx context.Context) ([]AwaitingApproval, error) {
	return s.ListApprovals(ctx, model.ApprovalListParams{State: "awaiting"})
}

// ListApprovals returns the approvals in one state, or in every state for
// model.ApprovalStateAll, with the entity each governs, oldest first, narrowed
// to one project or one entity. An open row whose PR has closed is left out
// (approvalPROpen, WL-663); a decided row on a merged PR is still a record of
// that decision.
func (s *Store) ListApprovals(ctx context.Context, p model.ApprovalListParams) ([]AwaitingApproval, error) {
	rows, err := s.db.QueryContext(ctx, awaitingApprovalSelect+`
		 WHERE (a.state = $1 OR $1 = '`+model.ApprovalStateAll+`')
		   AND ($2 = '' OR `+approvalProjectID+` = $2)
		   AND ($3 = '' OR a.entity_kind = $3)
		   AND ($4 = '' OR a.entity_id = $4)
		   AND (a.state NOT IN ('awaiting', 'changes_requested') OR `+approvalPROpen+`)
		 ORDER BY a.created_at, a.id`, p.State, p.Project, p.EntityKind, p.EntityID)
	if err != nil {
		return nil, fmt.Errorf("list %s approvals: %w", p.State, err)
	}
	return collectRows(rows, "list "+p.State+" approvals", byValue(scanAwaitingApproval))
}

// ApprovalCount is one project's tally of awaiting approvals that name an
// actor or a required_role the actor's groups contain, for the Home page's
// per-project badge.
type ApprovalCount struct {
	ProjectID string
	Count     int
}

// ApprovalsAwaiting counts awaiting approvals whose required_actor is
// actorID or whose required_role names a group actorID belongs to, grouped
// by project, excluding a pr-kind row whose PR has closed (approvalPROpen —
// WL-663). An empty actorID with no groups (the open-instance subject)
// matches nothing, by design. Unlike the queue, a row no entity join
// correlates is dropped rather than listed: this feeds a per-project badge,
// and a row with no project has no badge to land on.
func (s *Store) ApprovalsAwaiting(ctx context.Context,
	actorID string, groups []string) ([]ApprovalCount, error) {
	if actorID == "" && len(groups) == 0 {
		return nil, nil
	}
	if groups == nil {
		groups = []string{}
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+approvalProjectID+`, count(*)
		 FROM approvals a
		 `+approvalEntityJoins+`
		 WHERE a.state = 'awaiting'
		   AND `+approvalPROpen+`
		   AND (a.required_actor = $1 OR a.required_role = ANY($2))
		   AND `+approvalProjectID+` IS NOT NULL
		 GROUP BY 1`,
		actorID, groups)
	if err != nil {
		return nil, fmt.Errorf("approvals awaiting for %s: %w", actorID, err)
	}
	return collectRows(rows, "approvals awaiting", func(r rowScanner) (ApprovalCount, error) {
		var c ApprovalCount
		err := r.Scan(&c.ProjectID, &c.Count)
		return c, err
	})
}

// SelfReviewableApprovals returns the ids of the awaiting approvals actorID
// may decide as the author: they created the entity (a PR's author login is
// matched against their GitHub login), and the project's flow lists the
// entity's kind under self_review. This is the self-review half of
// DecideApproval's rule (SelfReviewAllowed), read for the whole queue at
// once. A plan's author-may-approve rule is not included. Empty actorID
// matches nothing.
func (s *Store) SelfReviewableApprovals(ctx context.Context, actorID string) (map[int64]bool, error) {
	out := map[int64]bool{}
	if actorID == "" {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT a.id
		 FROM approvals a
		 `+approvalEntityJoins+`
		 JOIN projects p ON p.id = `+approvalProjectID+`
		 LEFT JOIN actors me ON me.id = $1
		 WHERE a.state = 'awaiting'
		   AND `+approvalPROpen+`
		   AND coalesce(p.approval_flow->'flow'->'self_review', '[]'::jsonb) ? a.entity_kind
		   AND (coalesce(d.created_by, `+deliverableAuthor("del")+`, tk.created_by) = $1
		        OR (pr.author <> '' AND lower(pr.author) = lower(me.github_username)))`,
		actorID)
	if err != nil {
		return nil, fmt.Errorf("self-reviewable approvals for %s: %w", actorID, err)
	}
	ids, err := collectRows(rows, "self-reviewable approvals", func(r rowScanner) (int64, error) {
		var id int64
		err := r.Scan(&id)
		return id, err
	})
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

// InboxReview is one open pr-kind approval as the cross-project inbox
// consumes it (WL-REQ-347).
type InboxReview struct {
	ApprovalID    int64
	Project       string
	EntityID      string // repo#number
	Title, URL    string
	AuthorLogin   string
	RequiredActor *string
	RequiredRole  *string
	CreatedAt     time.Time
}

func scanInboxReview(row rowScanner) (*InboxReview, error) {
	var r InboxReview
	var project, title, url, author sql.NullString
	err := row.Scan(&r.ApprovalID, &project, &r.EntityID, &title, &url, &author,
		&r.RequiredActor, &r.RequiredRole, &r.CreatedAt)
	if err != nil {
		return nil, err
	}
	r.Project = project.String
	r.Title = title.String
	r.URL = url.String
	r.AuthorLogin = author.String
	return &r, nil
}

// ListInboxReviews returns every open ('awaiting' | 'changes_requested')
// pr-kind approval whose PR is still open (approvalPROpen — WL-663) across
// all projects, oldest first, id tiebreak — the membership scoping happens
// in the pure assembly (WL-REQ-347's score-wide-filter-late rule applied
// uniformly). Join shape is approvalEntityJoins/approvalProjectID, the same
// as ListAwaitingApprovals,
// plus the PR's author column.
func (s *Store) ListInboxReviews(ctx context.Context) ([]InboxReview, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT a.id, `+approvalProjectID+`, a.entity_id,
		        coalesce(pr.title, ''), coalesce(pr.url, ''), coalesce(pr.author, ''),
		        a.required_actor, a.required_role, a.created_at
		 FROM approvals a
		 `+approvalEntityJoins+`
		 WHERE a.entity_kind = 'pr' AND a.state IN ('awaiting', 'changes_requested')
		   AND `+approvalPROpen+`
		 ORDER BY a.created_at, a.id`)
	if err != nil {
		return nil, fmt.Errorf("list inbox reviews: %w", err)
	}
	return collectRows(rows, "list inbox reviews", byValue(scanInboxReview))
}

// InboxChangeReview is one open change review as the inbox consumes it
// (WL-REQ-1778). Assigned is true when the actor is a reviewer who has no
// round at the review's current base_ref, false when the actor owns the task.
type InboxChangeReview struct {
	ReviewID int64
	Task     string
	Title    string
	Project  string
	OpenedAt time.Time
	Assigned bool
}

// inboxChangeReviewFrom is the shared FROM/WHERE for ListInboxChangeReviews and
// HasInboxItems ($1 = actor), so the list and the indicator cannot diverge.
// assigned: a roster member with no round at the current base_ref. owned: the
// task's creator or lease holder with someone else on the roster.
const inboxChangeReviewFrom = `
	FROM reviews r
	JOIN tasks t ON t.id = r.task_id
	CROSS JOIN LATERAL (SELECT
	    EXISTS (SELECT 1 FROM task_reviewers tr WHERE tr.task_id = r.task_id AND tr.actor_id = $1)
	    AND NOT EXISTS (SELECT 1 FROM review_rounds rr
	                     WHERE rr.review_id = r.id AND rr.actor_id = $1 AND rr.base_ref = r.base_ref)
	    AS assigned,
	    (t.created_by = $1
	     OR EXISTS (SELECT 1 FROM leases l WHERE l.task_id = r.task_id AND l.actor_id = $1 AND l.released_at IS NULL))
	    AND EXISTS (SELECT 1 FROM task_reviewers tr WHERE tr.task_id = r.task_id AND tr.actor_id <> $1)
	    AS owned) b
	WHERE r.subject = 'change' AND r.state IN ('open', 'changes_requested')
	  AND t.deleted_at IS NULL AND (b.assigned OR b.owned)`

// ListInboxChangeReviews returns the open change reviews assigned to or owned
// by the actor, oldest opened first, id tiebreak (WL-REQ-1778). A review that
// is both is assigned.
func (s *Store) ListInboxChangeReviews(ctx context.Context, actorID string) ([]InboxChangeReview, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT r.id, r.task_id, t.title, t.project_id, r.opened_at, b.assigned`+
			inboxChangeReviewFrom+` ORDER BY r.opened_at, r.id`, actorID)
	if err != nil {
		return nil, fmt.Errorf("list inbox change reviews: %w", err)
	}
	return collectRows(rows, "list inbox change reviews", byValue(func(row rowScanner) (*InboxChangeReview, error) {
		var c InboxChangeReview
		err := row.Scan(&c.ReviewID, &c.Task, &c.Title, &c.Project, &c.OpenedAt, &c.Assigned)
		return &c, err
	}))
}

// HasInboxItems answers WL-REQ-333's indicator: does at least one inbox item
// exist for the actor. One statement of EXISTS branches, each commented
// with the WL-REQ-347 bucket it answers, so this reader and ListInboxReviews plus
// the pure assembly (internal/api's assembleInbox, over ListInboxReviews and
// ListProjectWorkFacts) cannot silently diverge. Postgres evaluates an
// EXISTS(... UNION ALL ...) lazily and stops at the first row produced, so
// this never runs the full ranked query. Every PR-kind branch excludes a
// closed PR's approval (WL-663), the same rule as ListInboxReviews: bucket 1
// left-joins pull_requests (so `pr.state IS NULL` still counts an
// approval not yet correlated to a PR row), buckets 2 and 3 already inner-join
// it, so a bare `pr.state = 'open'` is enough — there is no NULL case to
// spell there.
func (s *Store) HasInboxItems(ctx context.Context, actorID string) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS (
			-- WL-REQ-1769 bucket 1: reviews assigned to the actor
			SELECT 1 FROM approvals a
			 LEFT JOIN github_pull_requests pr ON a.entity_id = pr.repo || '#' || pr.number
			 WHERE a.entity_kind = 'pr' AND a.state IN ('awaiting', 'changes_requested')
			   AND a.required_actor = $1
			   AND (pr.state IS NULL OR pr.state = 'open')

			UNION ALL

			-- WL-REQ-1769 bucket 2: unassigned reviews in a project the actor leads
			SELECT 1 FROM approvals a
			 JOIN github_pull_requests pr ON a.entity_id = pr.repo || '#' || pr.number
			 JOIN tasks t ON t.id = pr.task_id
			 JOIN project_participants pp
			   ON pp.project_id = t.project_id AND pp.actor_id = $1 AND pp.is_lead
			 WHERE a.entity_kind = 'pr' AND a.state IN ('awaiting', 'changes_requested')
			   AND a.required_actor IS NULL
			   AND pr.state = 'open'

			UNION ALL

			-- WL-REQ-1769 bucket 3: reviews the actor owns -- they authored the PR
			-- and somebody else is the required reviewer
			SELECT 1 FROM approvals a
			 JOIN github_pull_requests pr ON a.entity_id = pr.repo || '#' || pr.number
			 JOIN actors act ON act.id = $1
			 WHERE a.entity_kind = 'pr' AND a.state IN ('awaiting', 'changes_requested')
			   AND pr.author IS NOT NULL AND act.github_username IS NOT NULL
			   AND lower(pr.author) = lower(act.github_username)
			   AND a.required_actor IS NOT NULL AND a.required_actor <> $1
			   AND pr.state = 'open'

			UNION ALL

			-- WL-REQ-1778: open change reviews assigned to or owned by the actor
			SELECT 1`+inboxChangeReviewFrom+`

			UNION ALL

			-- WL-REQ-1769 buckets 4-5: active-state work assigned to or created by
			-- the actor
			SELECT 1 FROM tasks t
			 WHERE t.deleted_at IS NULL
			   AND t.state IN ('ready', 'in_progress', 'in_review')
			   AND (t.assignee = $1 OR t.created_by = $1)

			UNION ALL

			-- WL-REQ-1769 bucket 6: other active-state work in a project the actor
			-- is a member of
			SELECT 1 FROM tasks t
			 JOIN project_participants pp
			   ON pp.project_id = t.project_id AND pp.actor_id = $1
			 WHERE t.deleted_at IS NULL
			   AND t.state IN ('ready', 'in_progress', 'in_review')
		 )`, actorID).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("has inbox items for %s: %w", actorID, err)
	}
	return exists, nil
}

// RevisionRef renders a revision-bound entity reference, "<id>@<revision>".
// The one spelling for governed-edge endpoints (InsertGovernedRefs et al.)
// and the CI gate's queries (WL-REQ-124).
func RevisionRef(entityID, revision string) string {
	return entityID + "@" + revision
}

// ImpactRevision renders an impact row's subject_revision:
// "<dependentRevision>+<upstreamID>@<upstreamRevision>" — the pair the
// impact decision reviews, unique per upstream move (WL-REQ-124).
func ImpactRevision(dependentRevision, upstreamID, upstreamRevision string) string {
	return dependentRevision + "+" + RevisionRef(upstreamID, upstreamRevision)
}

// ListApprovalsForEntity returns every row for (kind, id), newest first — the
// shared history for the detail page, the impact checks (PriorApprover), and
// the read API. No review_kind filter: an impact row is history too.
func ListApprovalsForEntity(tx *sql.Tx, entityKind, entityID string) ([]Approval, error) {
	rows, err := tx.Query(
		`SELECT `+approvalColumns+` FROM approvals
		 WHERE entity_kind = $1 AND entity_id = $2
		 ORDER BY id DESC`,
		entityKind, entityID)
	if err != nil {
		return nil, fmt.Errorf("approval history for %s %s: %w", entityKind, entityID, err)
	}
	return collectRows(rows, fmt.Sprintf("approval history for %s %s", entityKind, entityID),
		byValue(scanApproval))
}

// ListApprovalsForEntityCtx is ListApprovalsForEntity for the detail page
// (GET /approvals/{id}, WL-REQ-344), which reads outside the caller's own
// transaction — the same shape docReviewersCtx gives docReviewers.
func (s *Store) ListApprovalsForEntityCtx(ctx context.Context, entityKind, entityID string) ([]Approval, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+approvalColumns+` FROM approvals
		 WHERE entity_kind = $1 AND entity_id = $2
		 ORDER BY id DESC`,
		entityKind, entityID)
	if err != nil {
		return nil, fmt.Errorf("approval history for %s %s: %w", entityKind, entityID, err)
	}
	return collectRows(rows, fmt.Sprintf("approval history for %s %s", entityKind, entityID),
		byValue(scanApproval))
}

// GovernedRefsForCtx is GovernedRefsFor for the detail page, which reads
// outside the caller's own transaction.
func (s *Store) GovernedRefsForCtx(ctx context.Context, kind, id, revision string) ([]GovernedRef, error) {
	from := RevisionRef(id, revision)
	rows, err := s.db.QueryContext(ctx,
		`SELECT to_kind, split_part(to_id, '@', 1), split_part(to_id, '@', 2)
		 FROM entity_edges
		 WHERE from_kind = $1 AND from_id = $2 AND rel = 'references_revision'
		 ORDER BY to_kind, to_id`,
		kind, from)
	if err != nil {
		return nil, fmt.Errorf("governed references from %s %s: %w", kind, from, err)
	}
	return collectRows(rows, fmt.Sprintf("governed references from %s %s", kind, from), scanGovernedRef)
}

// GetApprovalDetail loads one approval with everything a person needs to
// trust or revisit it (WL-REQ-1766): the entity it governs, named and linked
// as the queue does, the full decision history newest first, and the governed
// references its own designation recorded. ErrNotFound when absent. The
// fields that depend on the caller are the API's to fill.
func (s *Store) GetApprovalDetail(ctx context.Context, id int64) (*model.ApprovalDetail, error) {
	row, err := scanAwaitingApproval(s.db.QueryRowContext(ctx, awaitingApprovalSelect+` WHERE a.id = $1`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get approval %d: %w", id, err)
	}
	d := &model.ApprovalDetail{AwaitingApproval: *row}
	history, err := s.ListApprovalsForEntityCtx(ctx, row.EntityKind, row.EntityID)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(history)+3)
	for _, h := range append([]Approval{row.Approval}, history...) {
		for _, a := range []*string{h.ResolvingActor, h.ExceptionAuthorizedBy, h.CreatedBy} {
			if a != nil && !slices.Contains(ids, *a) {
				ids = append(ids, *a)
			}
		}
	}
	names, err := s.ActorDisplayNames(ctx, ids)
	if err != nil {
		return nil, err
	}
	name := func(id *string) string {
		if id == nil {
			return ""
		}
		return names[*id]
	}
	d.ResolvingActorName = name(row.ResolvingActor)
	d.ExceptionAuthorizedByName = name(row.ExceptionAuthorizedBy)
	d.CreatedByName = name(row.CreatedBy)
	d.History = make([]model.ApprovalHistoryEntry, 0, len(history))
	for _, h := range history {
		d.History = append(d.History, model.ApprovalHistoryEntry{Approval: h, ResolvingActorName: name(h.ResolvingActor)})
	}
	refs, err := s.GovernedRefsForCtx(ctx, row.EntityKind, row.EntityID, row.SubjectRevision)
	if err != nil {
		return nil, err
	}
	d.Governed = make([]model.GovernedReference, 0, len(refs))
	for _, g := range refs {
		d.Governed = append(d.Governed, model.GovernedReference(g))
	}
	if row.Project != "" {
		if err := s.db.QueryRowContext(ctx,
			`SELECT coalesce(approval_flow_name, ''), coalesce(approval_flow_rev, '')
			   FROM projects WHERE id = $1`, row.Project).Scan(&d.FlowName, &d.FlowRev); err != nil {
			return nil, fmt.Errorf("approval flow of project %s: %w", row.Project, err)
		}
	}
	if d.DecisionSource, err = s.decisionSource(ctx, &row.Approval); err != nil {
		return nil, err
	}
	return d, nil
}

// decisionSource says where a decision was made (WL-REQ-1766): the source of
// the approval.decided event that recorded it, or "github" for a pull
// request's row the review webhook resolved, which records no such event. ""
// for a row nobody has decided and for one whose event is not on file.
func (s *Store) decisionSource(ctx context.Context, a *Approval) (string, error) {
	if a.ResolvedAt == nil {
		return "", nil
	}
	var source string
	// The time bound tells this decision from one on the same row before it
	// was reopened. received_at is stamped just before the decision itself.
	err := s.db.QueryRowContext(ctx,
		`SELECT source FROM events
		  WHERE type = 'approval.decided' AND payload->'approval_id' = to_jsonb($1::bigint)
		    AND received_at BETWEEN $2::timestamptz - interval '1 minute' AND $2::timestamptz + interval '1 minute'
		  ORDER BY id DESC LIMIT 1`, a.ID, *a.ResolvedAt).Scan(&source)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if a.EntityKind == "pr" {
			return "github", nil
		}
		return "", nil
	case err != nil:
		return "", fmt.Errorf("decision source of approval %d: %w", a.ID, err)
	}
	return source, nil
}

// EntityTitleURL resolves the title and URL for one approval's governed
// entity, through the exact join and columns ListAwaitingApprovals's queue
// uses (approvalEntityJoins, approvalEntityTitle, approvalEntityURL) — so
// the detail page cannot name an entity, or link it, differently than the
// queue row a reviewer reached it from. Both come back "" when no join
// correlates (an entity kind with no row yet): an honest empty, not a
// fabricated identity.
func (s *Store) EntityTitleURL(ctx context.Context, approvalID int64) (title, url string, err error) {
	var t, u sql.NullString
	err = s.db.QueryRowContext(ctx,
		`SELECT `+approvalEntityTitle+`, `+approvalEntityURL+`
		 FROM approvals a
		 `+approvalEntityJoins+`
		 WHERE a.id = $1`,
		approvalID).Scan(&t, &u)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", ErrNotFound
	}
	if err != nil {
		return "", "", fmt.Errorf("entity title/url for approval %d: %w", approvalID, err)
	}
	return t.String, u.String, nil
}

// designationScope narrows DesignateRevision's queries to the no-lane,
// 'review'-kind row: the single decision a PR-style entity carries. A
// document's several reviewer lanes (WL-REQ-170) are RequestDocApproval's
// concern, not DesignateRevision's — nothing here reruns that fan-out.
const designationScope = `lane = '' AND review_kind = 'review'`

// DesignateRevision applies OnNewRevision (approval_rules.go) inside the
// caller's event transaction (WL-REQ-124): rebinds the open review row's
// subject_revision, or inserts a candidate row copying required_role/
// required_actor from the newest decided review row. A designation that moved
// something (rebind or candidate) then fans the change out to the entities
// governed by it — see impactFanOut. Returns the outcome and how many impact
// rows opened, both for the caller's metric.
func DesignateRevision(tx *sql.Tx, now time.Time,
	entityKind, entityID, newRevision string) (RevisionOutcome, int, error) {
	open, err := scanApproval(tx.QueryRow(
		`SELECT `+approvalColumns+` FROM approvals
		 WHERE entity_kind = $1 AND entity_id = $2 AND `+designationScope+`
		   AND state IN ('awaiting', 'changes_requested')
		 ORDER BY id DESC LIMIT 1`,
		entityKind, entityID))
	if errors.Is(err, sql.ErrNoRows) {
		open = nil
	} else if err != nil {
		return 0, 0, fmt.Errorf("open review for %s %s: %w", entityKind, entityID, err)
	}

	var hasDecided, boundAlready bool
	if err := tx.QueryRow(
		`SELECT
		   EXISTS (SELECT 1 FROM approvals WHERE entity_kind = $1 AND entity_id = $2
		             AND `+designationScope+` AND state IN ('approved', 'rejected')),
		   EXISTS (SELECT 1 FROM approvals WHERE entity_kind = $1 AND entity_id = $2
		             AND `+designationScope+` AND subject_revision = $3)`,
		entityKind, entityID, newRevision).Scan(&hasDecided, &boundAlready); err != nil {
		return 0, 0, fmt.Errorf("revision history for %s %s: %w", entityKind, entityID, err)
	}

	outcome := OnNewRevision(open, hasDecided, boundAlready)
	switch outcome {
	case RevisionRebind:
		if _, err := tx.Exec(`UPDATE approvals SET subject_revision = $1 WHERE id = $2`,
			newRevision, open.ID); err != nil {
			return 0, 0, fmt.Errorf("rebind %s %s to %s: %w", entityKind, entityID, newRevision, err)
		}
	case RevisionCandidate:
		decided, err := scanApproval(tx.QueryRow(
			`SELECT `+approvalColumns+` FROM approvals
			 WHERE entity_kind = $1 AND entity_id = $2 AND `+designationScope+`
			   AND state IN ('approved', 'rejected')
			 ORDER BY id DESC LIMIT 1`,
			entityKind, entityID))
		if err != nil {
			return 0, 0, fmt.Errorf("newest decided review for %s %s: %w", entityKind, entityID, err)
		}
		if _, err := InsertAwaitingApproval(tx, now, entityKind, entityID, newRevision, "",
			decided.RequiredRole, decided.RequiredActor, nil); err != nil {
			return 0, 0, err
		}
	default:
		return outcome, 0, nil
	}
	opened, err := impactFanOut(tx, now, entityKind, entityID, newRevision)
	if err != nil {
		return 0, 0, err
	}
	return outcome, opened, nil
}

// approvedReviewFor returns an entity's newest approved review-kind row, or
// nil when it has none — the row an impact question is asked about, and the
// row a reopen puts back in review.
func approvedReviewFor(tx *sql.Tx, entityKind, entityID string) (*Approval, error) {
	a, err := scanApproval(tx.QueryRow(
		`SELECT `+approvalColumns+` FROM approvals
		 WHERE entity_kind = $1 AND entity_id = $2 AND review_kind = 'review'
		   AND state = 'approved'
		 ORDER BY id DESC LIMIT 1`,
		entityKind, entityID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("approved review for %s %s: %w", entityKind, entityID, err)
	}
	return a, nil
}

// impactFanOut opens WL-REQ-124's explicit impact review: for every entity
// governed by (entityKind, entityID) that already approved something, one
// 'awaiting' impact row asking its prior approver whether that decision still
// holds at the upstream's new revision. The requirement is copied from the
// dependent's approved row; required_actor stays NULL, since the question is
// open to any qualified prior approver. Returns how many rows opened.
func impactFanOut(tx *sql.Tx, now time.Time,
	entityKind, entityID, newRevision string) (int, error) {
	deps, err := DependentsOf(tx, entityKind, entityID)
	if err != nil {
		return 0, err
	}
	opened := 0
	for _, d := range deps {
		approved, err := approvedReviewFor(tx, d.Kind, d.ID)
		if err != nil {
			return 0, err
		}
		if approved == nil {
			continue
		}
		// The NOT EXISTS is the absorption rule: a dependent's owner owes one
		// answer at a time, not one per upstream push. ON CONFLICT alone would
		// only absorb a redelivery of the same head, because subject_revision
		// varies with the upstream revision (ImpactRevision); it stays for
		// exactly that redelivery case.
		res, err := tx.Exec(
			`INSERT INTO approvals
			   (entity_kind, entity_id, subject_revision, required_role,
			    required_actor, lane, state, review_kind, created_at)
			 SELECT $1, $2, $3, $4, NULL, '', 'awaiting', 'impact', $5
			  WHERE NOT EXISTS (
			    SELECT 1 FROM approvals
			     WHERE entity_kind = $1 AND entity_id = $2 AND review_kind = 'impact'
			       AND state IN ('awaiting', 'changes_requested'))
			 ON CONFLICT (entity_kind, entity_id, subject_revision, lane, review_kind)
			 DO NOTHING`,
			d.Kind, d.ID, ImpactRevision(approved.SubjectRevision, entityID, newRevision),
			approved.RequiredRole, now.UTC())
		if err != nil {
			return 0, fmt.Errorf("open impact review on %s %s: %w", d.Kind, d.ID, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, fmt.Errorf("open impact review on %s %s: %w", d.Kind, d.ID, err)
		}
		opened += int(n)
	}
	return opened, nil
}

// SetImpactNote records the dependent owner's note on an open impact review
// (WL-REQ-124): what the upstream change means for this entity, written before
// a prior approver decides. ErrApprovalResolved once the row is decided,
// ErrInvalidInput on an ordinary review row or an empty note.
func SetImpactNote(tx *sql.Tx, id int64, note string) error {
	if strings.TrimSpace(note) == "" {
		return fmt.Errorf("%w: an impact note needs text", ErrInvalidInput)
	}
	if err := lockApprovalSubject(tx, id); err != nil {
		return err
	}
	var state, reviewKind string
	err := tx.QueryRow(
		`SELECT state, review_kind FROM approvals WHERE id = $1 FOR UPDATE`,
		id).Scan(&state, &reviewKind)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("load approval %d: %w", id, err)
	}
	if reviewKind != "impact" {
		return fmt.Errorf("%w: approval %d is not an impact review", ErrInvalidInput, id)
	}
	if state != "awaiting" && state != "changes_requested" {
		return ErrApprovalResolved
	}
	derive, err := refsBefore(tx, model.NodeKindApproval, strconv.FormatInt(id, 10))
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE approvals SET note = $1 WHERE id = $2`, note, id); err != nil {
		return fmt.Errorf("set impact note on approval %d: %w", id, err)
	}
	return derive()
}

// GovernedRef is one revision-bound reference a designation recorded:
// an entity_edges endpoint split back into its kind, id and revision.
type GovernedRef struct {
	Kind, ID, Revision string
}

// InsertGovernedRefs writes rel='references_revision' entity_edges rows from
// RevisionRef(fromID, fromRevision) to each RevisionRef(ref.ID, ref.Revision)
// (WL-REQ-124). Idempotent on the table's primary key (from_kind, from_id,
// to_kind, to_id, rel) — a re-designation that references the same set is a
// no-op, not a conflict.
func InsertGovernedRefs(tx *sql.Tx, now time.Time, createdBy *string,
	fromKind, fromID, fromRevision string, refs []GovernedRef) error {
	from := RevisionRef(fromID, fromRevision)
	ts := now.UTC()
	for _, ref := range refs {
		to := RevisionRef(ref.ID, ref.Revision)
		if _, err := tx.Exec(
			`INSERT INTO entity_edges (from_kind, from_id, to_kind, to_id, rel, created_at, created_by)
			 VALUES ($1, $2, $3, $4, 'references_revision', $5, $6)
			 ON CONFLICT (from_kind, from_id, to_kind, to_id, rel) DO NOTHING`,
			fromKind, from, ref.Kind, to, ts, createdBy,
		); err != nil {
			return fmt.Errorf("insert governed reference %s %s -> %s %s: %w",
				fromKind, from, ref.Kind, to, err)
		}
	}
	return nil
}

// scanGovernedRef reads one row selected as (kind, id, revision) — either
// GovernedRefsFor's to_-side split or DependentsOf's from_-side split.
func scanGovernedRef(row rowScanner) (GovernedRef, error) {
	var g GovernedRef
	err := row.Scan(&g.Kind, &g.ID, &g.Revision)
	return g, err
}

// GovernedRefsFor returns the references recorded from (kind, id) at
// revision — exactly what that revision's own designation wrote.
func GovernedRefsFor(tx *sql.Tx, kind, id, revision string) ([]GovernedRef, error) {
	from := RevisionRef(id, revision)
	rows, err := tx.Query(
		`SELECT to_kind, split_part(to_id, '@', 1), split_part(to_id, '@', 2)
		 FROM entity_edges
		 WHERE from_kind = $1 AND from_id = $2 AND rel = 'references_revision'
		 ORDER BY to_kind, to_id`,
		kind, from)
	if err != nil {
		return nil, fmt.Errorf("governed references from %s %s: %w", kind, from, err)
	}
	return collectRows(rows, fmt.Sprintf("governed references from %s %s", kind, from), scanGovernedRef)
}

// DependentsOf returns the distinct entities holding a references_revision
// edge pointing at (kind, id) at any revision of it — the impact fan-out set
// (WL-REQ-124). A referrer that recorded the reference at more than one of its
// own revisions is returned once, at its newest.
func DependentsOf(tx *sql.Tx, kind, id string) ([]GovernedRef, error) {
	rows, err := tx.Query(
		`SELECT DISTINCT ON (from_kind, split_part(from_id, '@', 1))
		        from_kind, split_part(from_id, '@', 1), split_part(from_id, '@', 2)
		 FROM entity_edges
		 WHERE to_kind = $1 AND split_part(to_id, '@', 1) = $2 AND rel = 'references_revision'
		 ORDER BY from_kind, split_part(from_id, '@', 1), created_at DESC`,
		kind, id)
	if err != nil {
		return nil, fmt.Errorf("dependents of %s %s: %w", kind, id, err)
	}
	return collectRows(rows, fmt.Sprintf("dependents of %s %s", kind, id), scanGovernedRef)
}
