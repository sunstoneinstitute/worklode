package store

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// Sentinel errors returned by store operations.
var (
	// ErrNotFound means the requested entity does not exist.
	ErrNotFound = errors.New("not found")
	// ErrReviewerLocked refuses removing a reviewer whose approval stands on
	// the document's current version (WL-RULE-1882).
	ErrReviewerLocked = errors.New("reviewer has approved the current version")
	// ErrBadTransition means the requested task state transition is not allowed.
	ErrBadTransition = errors.New("invalid state transition")
	// ErrLeased means the task already has an active lease.
	ErrLeased = errors.New("task is leased")
	// ErrBlocked means something holds the task: an open blocking edge, or a
	// plan ordered before its plan (see IsBlocked).
	ErrBlocked = errors.New("task is blocked")
	// ErrRepoTaken means the repo is already mapped to another project.
	ErrRepoTaken = errors.New("repo already mapped to a project")
	// ErrKeyTaken means the project key is already used by another project.
	ErrKeyTaken = errors.New("project key already in use")
	// ErrCycle means the edge would close a loop: in the task childOf
	// hierarchy or the task blocks graph.
	ErrCycle = errors.New("edge would create a cycle")
	// ErrEdgeExists means the exact edge (from, to, type) already exists.
	ErrEdgeExists = errors.New("edge already exists")
	// ErrInvalidInput means a field value failed validation.
	ErrInvalidInput = errors.New("invalid input")
	// ErrAmbiguousSkill means a bare skill name matched more than one
	// plugin-qualified skill; the caller must qualify it (WL-REQ-321).
	ErrAmbiguousSkill = errors.New("ambiguous skill name")
	// ErrDocExists means the project already holds a document with that slug
	// or that (kind, number).
	ErrDocExists = errors.New("document already exists")
	// ErrDecisionExists means the task already poses a question under that
	// key; (task, key) is how a decision row is addressed (WL-REQ-176).
	ErrDecisionExists = errors.New("decision key already used on this task")
	// ErrForbidden means the actor may not perform this operation on this
	// entity — a document accept is the owner's act (WL-REQ-170).
	ErrForbidden = errors.New("forbidden")
	// ErrVersionMismatch means the caller named the document version it
	// expected to overwrite and the stored version has moved past it. The
	// write is refused rather than applied: compare-and-swap, so two writers
	// racing on one body get a refusal instead of a silent clobber.
	ErrVersionMismatch = errors.New("document version moved")
	// ErrRevisionExists means the document already has an open candidate
	// revision; WL-REQ-170 allows one at a time.
	ErrRevisionExists = errors.New("revision already open")
	// ErrApprovalResolved means the approval is no longer open: it has already
	// been approved, rejected, or (for a decision that would resolve it)
	// closed. A second decision on the same row is a conflict, not a retry.
	ErrApprovalResolved = errors.New("approval is already resolved")
	// ErrNotQualified means the decider does not hold the group the approval's
	// required_role names (WL-REQ-124).
	ErrNotQualified = errors.New("not qualified to decide this approval")
	// ErrNotPriorApprover means the decider never approved the entity an
	// impact review asks about. WL-REQ-124 puts that question to "a qualified
	// prior approver": only someone whose own approval is at stake may say
	// whether it still holds.
	ErrNotPriorApprover = errors.New("only a prior approver may decide an impact review")
	// ErrSelfApproval means the decider authored the change under review.
	// WL-REQ-124 refuses this by default; the policy-permitted exception is not
	// implemented.
	ErrSelfApproval = errors.New("cannot decide your own change")
	// ErrNoRevision means the approval names no subject_revision, so nothing
	// has been designated for review. WL-REQ-124 binds a decision to "the
	// immutable revision the actor actually saw"; with no revision there is
	// nothing to bind, so the row is a visible gap rather than a decidable
	// item.
	ErrNoRevision = errors.New("nothing has been designated for review")
	// ErrUnknownBlob means a task reference names a hash with no blobs row.
	// Only the insert direction of task_blobs_hash_fkey maps to this: the
	// delete direction is a GC bug, and must stay a 500.
	ErrUnknownBlob = errors.New("body references an unknown blob")
	// ErrMissingApprovals means AcceptDoc's mechanical reviewer gate (WL-REQ-170)
	// is not satisfied: at least one reviewer in the document's stored
	// set has not approved its current version. It wraps ErrForbidden — the
	// actor is not the one blocked, the document's review state is — so a
	// caller mapping errors to HTTP status needs no new case for it.
	ErrMissingApprovals = errors.New("document reviewer approval missing")
	// ErrReferenceExists means the exact entity_edges row (from, to, rel)
	// already exists (WL-REQ-122).
	ErrReferenceExists = errors.New("reference already exists")
	// ErrActorExists means actors_pkey rejected the id: the caller picks it,
	// so a collision is a caller mistake.
	ErrActorExists = errors.New("actor already exists")
	// ErrProjectExists means projects_pkey rejected the id. Distinct from
	// ErrKeyTaken, which is the other caller-chosen column on the same insert
	// (projects_key_unique).
	ErrProjectExists = errors.New("project already exists")
	// ErrRuleCovered means the rule is covered by an accepted plan, so it
	// cannot leave the requirement kind (WL-REQ-165). No constraint backs
	// it; SetRuleMeta checks covered_rules.
	ErrRuleCovered = errors.New("rule is covered by an accepted plan")
	// ErrNotShared means an intake-side act named an idea its author has not
	// shared yet (WL-REQ-1799). Only the author sees it: anyone else gets
	// ErrNotFound for a private idea.
	ErrNotShared = errors.New("idea not shared")
	// ErrReviewOpen means the subject already has a review that is not
	// closed: the reviews_open_doc and reviews_open_task partial unique
	// indexes (WL-REQ-1322).
	ErrReviewOpen = errors.New("subject already has an open review")
	// ErrRefTaken means a rename's new ref is held by a node or reserved by
	// an earlier rename: the primary keys of tasks, milestones and
	// deliverables, rules_project_id_number_key, docs_project_kind_number
	// and ref_aliases_pkey (WL-REQ-1945, WL-RULE-1946).
	ErrRefTaken = errors.New("ref already taken")
)

// UndeclaredTransitionError refuses an edge that some workflow declares and the
// one governing the task does not (WL-REQ-146). It wraps ErrBadTransition; a
// caller that tolerates a project having no such step tells it apart from a
// wrong from-state with errors.As. Its text ends in what to do instead, since
// the refusal alone leaves a worker that finished with no way to say so.
type UndeclaredTransitionError struct {
	Task, From, To, Workflow, Project string
	// OnceStarted is set when the workflow has the step from in_progress, so a
	// ready task only has to be claimed first.
	OnceStarted bool
}

func (e *UndeclaredTransitionError) Error() string {
	advice := fmt.Sprintf("`lode project workflow %s` lists the steps it has, and `lode task edit %s --workflow <name>` puts the task under another",
		e.Project, e.Task)
	switch {
	case e.From == "ready" && e.OnceStarted:
		advice = fmt.Sprintf("Claim %s or start it with `lode task start %s`, then try again", e.Task, e.Task)
	case e.From == "in_progress" && e.To == "in_review":
		advice = fmt.Sprintf("Open the task's pull request, whose merge moves it on, or close work that is not code with `lode task complete %s`. Otherwise, %s",
			e.Task, advice)
	}
	return fmt.Sprintf("task %s: workflow %q has no step %s -> %s: %v. %s",
		e.Task, e.Workflow, e.From, e.To, ErrBadTransition, advice)
}

func (e *UndeclaredTransitionError) Unwrap() error { return ErrBadTransition }

// FieldError is an ErrInvalidInput that names the one request field at
// fault by its wire name, so a handler can answer 422 with
// model.ErrorResponse.Fields (WL-REQ-1811).
type FieldError struct {
	Field, Msg string
}

func (e *FieldError) Error() string { return e.Field + ": " + e.Msg }
func (e *FieldError) Unwrap() error { return ErrInvalidInput }

// pgViolation reports whether err is a Postgres error with the given
// SQLSTATE, optionally narrowed to one named constraint (an empty constraint
// matches any).
func pgViolation(err error, code, constraint string) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code {
		return false
	}
	return constraint == "" || pgErr.ConstraintName == constraint
}

// isUniqueViolation reports whether err is a Postgres unique-index violation
// (SQLSTATE 23505), the backstop for claim races and duplicate edges.
func isUniqueViolation(err error) bool { return pgViolation(err, "23505", "") }

// isUniqueViolationOn reports whether err is a unique violation on the named
// constraint/index, for callers that need to know which backstop fired.
func isUniqueViolationOn(err error, constraint string) bool {
	return pgViolation(err, "23505", constraint)
}

// isCheckViolationOn reports whether err is a Postgres CHECK-constraint
// violation (SQLSTATE 23514) on the named constraint.
func isCheckViolationOn(err error, constraint string) bool {
	return pgViolation(err, "23514", constraint)
}

// abortCause names why Postgres aborted a transaction that would succeed run
// again: "deadlock" (SQLSTATE 40P01), "serialization" (40001), or "" when err is
// anything else.
func abortCause(err error) string {
	switch {
	case pgViolation(err, "40P01", ""):
		return "deadlock"
	case pgViolation(err, "40001", ""):
		return "serialization"
	}
	return ""
}

// IsTransient reports whether err is the database's trouble and none of the
// statement's: Postgres aborted the transaction (a deadlock, 40P01), ran short,
// gave up on a lock or shut down, or the connection failed. The same call can
// succeed later, so a consumer must keep its event.
func IsTransient(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		// 57014, a cancelled statement, is left out: a statement that runs
		// into its timeout does so again.
		return pgErr.Code == "55P03" || slices.ContainsFunc([]string{"08", "40", "53", "57P"},
			func(class string) bool { return strings.HasPrefix(pgErr.Code, class) })
	}
	var netErr net.Error
	var connErr *pgconn.ConnectError
	return errors.As(err, &netErr) || errors.As(err, &connErr) || pgconn.SafeToRetry(err) ||
		errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrConnDone) || errors.Is(err, io.ErrUnexpectedEOF)
}

// requireOneAffected turns a single-row write that matched nothing into
// notFound. Ten update paths in the package end this way; sharing the tail
// keeps "the row was not there" reading the same at all of them.
func requireOneAffected(res sql.Result, what string, notFound error) error {
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("%s rows affected: %w", what, err)
	}
	if n == 0 {
		return notFound
	}
	return nil
}
