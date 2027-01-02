package model

import (
	"strconv"
	"strings"
	"time"
)

// ApprovalEntityKinds are the entity_kind values an approvals row takes
// (WL-REQ-124). Declared here because three layers need the same list: the API
// validates an ad-hoc requirement against it, the CLI spells it in help and
// completion, and the store reads it back. A document is 'doc' — the table's
// own spelling, and what DocEntityID's ids agree with.
var ApprovalEntityKinds = []string{"doc", "deliverable", "task", "pr"}

// ApprovalLaneByHand begins the lanes Worklode gives to sign-offs somebody
// asks for without naming one (WL-REQ-1607), as two rows of one lane can never
// be at the same version. The first to be asked gets the lane "", and on a
// pull request, where "" is that of the review the GitHub ingest opens with it,
// ApprovalLaneByHand itself. Whoever is asked beside them gets
// "by-hand/role:<role>", "by-hand/person:<actor>" or "by-hand/anybody".
const ApprovalLaneByHand = "by-hand"

// LaneByHand reports whether lane is one of ApprovalLaneByHand's, which say
// nothing to a person that the rest of the approval does not.
func LaneByHand(lane string) bool {
	return lane == ApprovalLaneByHand || strings.HasPrefix(lane, ApprovalLaneByHand+"/")
}

// DocEntityID renders the approvals entity_id for a document: "doc:" plus the
// docs id. Writer and reader share this one spelling, and it stays parseable
// back to the id, which is what lets the queue query correlate a row to its
// document in SQL.
func DocEntityID(docID int64) string {
	return "doc:" + strconv.FormatInt(docID, 10)
}

// DocIDFromEntityID is DocEntityID's inverse: the document id an approvals
// entity_id names, and false for an id under any other entity kind.
func DocIDFromEntityID(entityID string) (int64, bool) {
	rest, ok := strings.CutPrefix(entityID, "doc:")
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseInt(rest, 10, 64)
	if err != nil {
		return 0, false
	}
	return id, true
}

// Approval is one row of the approvals table (WL-REQ-118): the human
// decision one entity revision is waiting on, or the settled record of one.
// Lane names the flow requirement the row answers (WL-REQ-118): one revision
// carries several independent lanes, and the row is unique on lane, so ""
// is the no-lane row a PR ingest writes, or an ad-hoc request that named none
// (ApprovalLaneByHand has the others). CreatedBy is who put the requirement
// here, nil for what the ingest or a reviewer list wrote and for rows that
// predate the column.
// ReviewKind separates an ordinary review row ("review", the zero value)
// from a dependent-object impact review ("impact", WL-REQ-118) minted when an
// upstream decision the dependent relied on gets reopened; its DB column
// lands with the exact "review"/"impact" spelling. internal/store aliases
// this type rather than declaring its own, so the queue reader scans into
// the shape internal/api serializes (WL-RULE-1349).
type Approval struct {
	ID              int64   `json:"id"`
	EntityKind      string  `json:"entity_kind"`
	EntityID        string  `json:"entity_id"`
	SubjectRevision string  `json:"subject_revision"`
	Lane            string  `json:"lane"`
	RequiredRole    *string `json:"required_role,omitempty"`
	RequiredActor   *string `json:"required_actor,omitempty"`
	ResolvingActor  *string `json:"resolving_actor,omitempty"`
	State           string  `json:"state"`
	ReviewKind      string  `json:"review_kind,omitempty"`
	// Note carries the downstream owner's impact note (WL-REQ-118); set on
	// impact rows, empty on ordinary reviews. ExceptionAuthorizedBy is the
	// author who decided their own entity under a flow that allows
	// self-review (WL-REQ-124), rendered beside the decision (WL-REQ-344).
	Note                  *Markdown  `json:"note,omitempty"`
	ExceptionAuthorizedBy *string    `json:"exception_authorized_by,omitempty"`
	CreatedAt             time.Time  `json:"created_at"`
	CreatedBy             *string    `json:"created_by,omitempty"`
	ResolvedAt            *time.Time `json:"resolved_at,omitempty"`
	// DecisionNote is why the decider decided so (WL-REQ-1847), apart from the
	// impact note above. A later decision on the row replaces it; the
	// approval.decided event keeps each one.
	DecisionNote *string `json:"decision_note,omitempty"`
	// DecisionSHA256 is the hash of the decision that stands on an open
	// approval, "no decision yet" included; "" on a closed one. It is another
	// one each time that an impact review opens the approval again. The next
	// decision sends it back (DecideApprovalInput).
	DecisionSHA256 string `json:"decision_sha256,omitempty"`
}

// AwaitingApproval is one row of the awaiting queue: the approval plus what a
// person needs to act on it. The entity fields are kind-neutral — Title is
// the PR title, document title, deliverable name or task title, whichever the
// row governs — so the queue does not grow a parallel set of columns per
// kind. URL is the one address that opens the row's entity: GitHub for a PR,
// its declared address for a deliverable that has one, a cockpit page
// otherwise. Only a 'pr' row names a Task — a document, deliverable or task
// hangs off its project directly, so Task is "" there. Author is the PR's
// author login where there is one, otherwise the actor that filed the
// requirement.
type AwaitingApproval struct {
	Approval
	// EntityRef is what a person cites the entity by: a numbered document's ref
	// ("WL-PLAN-7"), the entity id otherwise.
	EntityRef         string  `json:"entity_ref"`
	Title             string  `json:"title"`
	URL               string  `json:"url"`
	Author            string  `json:"author,omitempty"`
	Task              string  `json:"task,omitempty"`
	Project           string  `json:"project,omitempty"`
	ProjectName       string  `json:"project_name,omitempty"`
	RequiredActorName *string `json:"required_actor_name,omitempty"`
	// Doc is the document the row is about, nil for every other kind.
	Doc *ApprovalDoc `json:"doc,omitempty"`
	// WaitingOn is who the row waits on, from the caller's side (WL-REQ-1765):
	// one of ApprovalWaitingOn. "" once the row is decided.
	WaitingOn string `json:"waiting_on,omitempty"`
	// Decide says whether the caller may decide the row now, by the same rules
	// the decide route applies (WL-REQ-1766).
	Decide *ApprovalAct `json:"decide,omitempty"`
	// WriteNote says whether the caller may write the note on an impact
	// review, by the rules the note route applies; nil on an ordinary review.
	WriteNote *ApprovalAct `json:"write_note,omitempty"`
	// NoteSHA256 is the hash of the note as it stands on an impact review, of
	// the empty text while there is none. Writing the note sends it back
	// (ApprovalNoteInput), and so does deciding (DecideApprovalInput).
	NoteSHA256 string `json:"note_sha256,omitempty"`
	// Withdraw says whether the caller may withdraw the row, by the rules the
	// withdraw route applies; nil on a row nobody can: one the review flow
	// asks for, an impact review, and one that has been given.
	Withdraw *ApprovalAct `json:"withdraw,omitempty"`
	// TextSHA256 is the hash of the document's text as it stands, on an open
	// approval of a document. A decision sends it back (DecideApprovalInput).
	TextSHA256 string `json:"text_sha256,omitempty"`
}

// WaitingOwner is the owner of the document an approval is about when it waits
// on them because it names neither a person nor a role (WL-REQ-1765), nil
// otherwise. An impact review waits on others.
func (a *AwaitingApproval) WaitingOwner() *ActorSummary {
	if a.Doc == nil || a.RequiredActor != nil || a.RequiredRole != nil || a.ReviewKind == "impact" {
		return nil
	}
	return a.Doc.Owner
}

// ApprovalDoc is what the row of a document says about the document itself.
// Owner is nil when it has none.
type ApprovalDoc struct {
	Kind    string        `json:"kind"`
	Status  string        `json:"status"`
	Deleted bool          `json:"deleted,omitempty"`
	Owner   *ActorSummary `json:"owner,omitempty"`
}

// ApprovalAct says whether the caller may take one act on an approval. Reason
// is the refusal the act would get, set only when Allowed is false.
// SelfReview is true when taking it records that the author reviewed their
// own work (exception_authorized_by).
type ApprovalAct struct {
	Allowed    bool   `json:"allowed"`
	Reason     string `json:"reason,omitempty"`
	SelfReview bool   `json:"self_review,omitempty"`
}

// ApprovalWaitingOn are the values of AwaitingApproval.WaitingOn: the caller,
// nobody in particular, or somebody else.
var ApprovalWaitingOn = []string{"you", "nobody", "someone_else"}

// ApprovalDetail is the response of GET /api/v1/approvals/{id}
// (WL-REQ-1766): one approval, the entity it governs, its decision history
// and the references its revision recorded.
type ApprovalDetail struct {
	AwaitingApproval
	// CreatedByName, ResolvingActorName and ExceptionAuthorizedByName are the
	// display names of the actors those fields name.
	CreatedByName             string `json:"created_by_name,omitempty"`
	ResolvingActorName        string `json:"resolving_actor_name,omitempty"`
	ExceptionAuthorizedByName string `json:"exception_authorized_by_name,omitempty"`
	// DecisionSource is where the decision was made: "web", "cli" (the API,
	// the CLI and MCP) or "github". "" when there is none, or none on record.
	DecisionSource string `json:"decision_source,omitempty"`
	// FlowName and FlowRev are the review flow the project is stamped with.
	FlowName string `json:"flow_name,omitempty"`
	FlowRev  string `json:"flow_rev,omitempty"`
	// CompareURL is GitHub's diff from the last decided revision of a pull
	// request to this one, "" when nothing was decided before.
	CompareURL string `json:"compare_url,omitempty"`
	// PRState is "merged" or "closed" once the pull request the approval is of
	// is no longer open. GET /api/v1/approvals lists no open approval of one.
	PRState string `json:"pr_state,omitempty"`
	// Upstream is the entity whose change opened an impact review, at its new
	// revision; nil on an ordinary review. ReviewedRevision is the entity's own
	// revision the earlier approval was for, which an impact review's
	// subject_revision joins with the upstream.
	Upstream         *GovernedReference `json:"upstream,omitempty"`
	ReviewedRevision string             `json:"reviewed_revision,omitempty"`
	// History is every approval of the entity, newest first, this one
	// included.
	History []ApprovalHistoryEntry `json:"history"`
	// Governed are the references of SubjectRevision, or of ReviewedRevision on
	// an impact review.
	Governed []GovernedReference `json:"governed"`
}

// ApprovalHistoryEntry is one approval in an entity's decision history.
type ApprovalHistoryEntry struct {
	Approval
	ResolvingActorName string `json:"resolving_actor_name,omitempty"`
}

// GovernedReference is one entity, at one revision, that an approval's own
// revision refers to (WL-REQ-124). Ref is what a person cites it by, as
// AwaitingApproval.EntityRef is. Title and URL are the entity's, "" when
// Worklode has no record of it.
type GovernedReference struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Ref      string `json:"ref"`
	Revision string `json:"revision"`
	Title    string `json:"title,omitempty"`
	URL      string `json:"url,omitempty"`
}

// ApprovalStates are the approvals table's state values. Awaiting and
// changes_requested are open: either can still be decided (WL-REQ-1608).
var ApprovalStates = []string{"awaiting", "changes_requested", "approved", "rejected"}

// ApprovalStateAll asks GET /api/v1/approvals for every state. It is a
// filter, never a state a row holds.
const ApprovalStateAll = "all"

// ApprovalListParams is the query string of GET /api/v1/approvals.
type ApprovalListParams struct {
	// State is one of ApprovalStates, or "all" for every state; omitted for
	// awaiting.
	State string `query:"state,omitempty"`
	// Project, EntityKind and EntityID narrow the list to one project or one
	// entity.
	Project    string `query:"project,omitempty"`
	EntityKind string `query:"entity_kind,omitempty"`
	EntityID   string `query:"entity_id,omitempty"`
}

// ApprovalListResponse is the response body of GET /api/v1/approvals.
type ApprovalListResponse struct {
	Approvals []AwaitingApproval `json:"approvals"`
}

// RequireApprovalInput is the body of POST /api/v1/approvals: WL-REQ-118's
// ad-hoc requirement, filed by hand on a governed target rather than minted
// by a project's review flow. EntityKind is the approvals table's own
// spelling — 'doc', 'deliverable', 'task' or 'pr' — and EntityID is the id
// spelled the way that kind's writer spells it ("doc:<id>" for a document,
// "repo#number" for a PR).
//
// Role and Actor are optional and mutually exclusive: a lane demands a group
// or a person, never both. A request without a Lane is known by whom it asks:
// the same role or person again is the sign-off already there, another one gets
// a lane of its own (ApprovalLaneByHand). Revision defaults to the current
// version of a document or deliverable, a pull request's head commit, and a
// task's updated_at.
type RequireApprovalInput struct {
	EntityKind string `json:"entity_kind"`
	EntityID   string `json:"entity_id"`
	Revision   string `json:"revision,omitempty"`
	Lane       string `json:"lane,omitempty"`
	Role       string `json:"role,omitempty"`
	Actor      string `json:"actor,omitempty"`
}

// SetDocReviewersInput is the body of POST /api/v1/docs/{id}/reviewers. It
// either adds and removes reviewers, leaving the others assigned (WL-REQ-1658),
// or, with neither, replaces the whole set with Reviewers. Sending both is
// refused.
type SetDocReviewersInput struct {
	Reviewers []string `json:"reviewers,omitempty"`
	Add       []string `json:"add,omitempty"`
	Remove    []string `json:"remove,omitempty"`
}

// DecideApprovalInput is the body of POST /api/v1/approvals/{id}/decide
// (WL-REQ-1608). Verdict is approve, request_changes or reject. Note says why:
// required to request changes or reject, optional to approve (WL-REQ-1847).
//
// Revision, TextSHA256 and NoteSHA256 are what the caller was shown: the
// approval's subject_revision, which moves with each new commit of a pull
// request, on a document its text_sha256, and on an impact review the
// note_sha256 of the note the decision judges. DecisionSHA256 is the row's
// decision_sha256, so a decision replaces an earlier one, or comes after it,
// only when its caller saw that one. The decision is refused with a 409 when
// one of them has changed since; the same decision by the same person is not,
// and gets the answer it got the first time. A field left out is not checked.
//
// On a spec, TextSHA256 may also be the accept.sha256 of its page, which covers
// the newer drafts of its rules. The last approval of a draft accepts those
// drafts with it only when it names that hash (WL-REQ-1659).
type DecideApprovalInput struct {
	Verdict string `json:"verdict"`
	Note    string `json:"note,omitempty"`
	// Revision is the exact version the approver saw: the row's
	// subject_revision as they read it. An editorial or deliverable sign-off
	// requires it.
	Revision   string `json:"revision,omitempty"`
	TextSHA256 string `json:"text_sha256,omitempty"`
	// NoteSHA256 is read on an impact review only.
	NoteSHA256     string `json:"note_sha256,omitempty"`
	DecisionSHA256 string `json:"decision_sha256,omitempty"`
}

// DecideApprovalResponse is the decided row. PromotedTo is the project the
// decision created, "" when it created none.
type DecideApprovalResponse struct {
	Approval
	PromotedTo string `json:"promoted_to,omitempty"`
	// Acceptance is set when this was the last approval a submitted draft waited
	// for, which accepts the document in the same act (WL-REQ-1659). The approval
	// stands either way.
	Acceptance *DocAcceptance `json:"acceptance,omitempty"`
}

// DocAcceptance says whether the last approval of a document accepted it.
// Reason is why not, set only when Accepted is false.
type DocAcceptance struct {
	Accepted bool   `json:"accepted"`
	Reason   string `json:"reason,omitempty"`
}

// ApprovalNoteInput is the body of POST /api/v1/approvals/{id}/note: what an
// upstream change means for the entity an open impact review governs
// (WL-REQ-124).
type ApprovalNoteInput struct {
	Note Markdown `json:"note"`
	// Revision is the row's subject_revision as the writer read it. When it is
	// given, the note is refused with 409 once the question is about a newer
	// change.
	Revision string `json:"revision,omitempty"`
	// NoteSHA256 is the note_sha256 the writer was shown with the approval.
	// When it is given, the note is refused with 409 once somebody else has
	// written or changed the note.
	NoteSHA256 string `json:"note_sha256,omitempty"`
}

// WithdrawApprovalInput is the body of POST /api/v1/approvals/{id}/withdraw.
// Reason says why the sign-off is no longer needed, and is required.
type WithdrawApprovalInput struct {
	Reason string `json:"reason"`
}

// WithdrawnSignOff is a sign-off somebody added by hand and somebody withdrew
// again (WL-REQ-1607): what it asked for and how far it was, who withdrew it,
// and why.
type WithdrawnSignOff struct {
	Approval      int64   `json:"approval"`
	EntityKind    string  `json:"entity_kind"`
	EntityID      string  `json:"entity_id"`
	Revision      string  `json:"revision"`
	Lane          string  `json:"lane"`
	RequiredRole  *string `json:"required_role,omitempty"`
	RequiredActor *string `json:"required_actor,omitempty"`
	RequestedBy   *string `json:"requested_by,omitempty"`
	// State is where it stood: awaiting, or, once DecidedBy had turned it
	// down, changes_requested or rejected.
	State       string    `json:"state"`
	DecidedBy   *string   `json:"decided_by,omitempty"`
	WithdrawnBy string    `json:"withdrawn_by"`
	WithdrawnAt time.Time `json:"withdrawn_at"`
	Reason      string    `json:"reason"`
}
