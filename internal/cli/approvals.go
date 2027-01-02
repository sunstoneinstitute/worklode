package cli

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// RequestDocApproval calls POST /api/v1/docs/{id}/request-approval, opening
// one awaiting lane per reviewer in the document's durable reviewer set
// (WL-REQ-1658; assigned separately, see SetDocReviewers) on its current version. A
// document with no reviewers assigned is a 422 naming it. Re-requesting the
// same set at the same version changes nothing.
func (c *Client) RequestDocApproval(ctx context.Context, id int64) (model.Doc, []byte, error) {
	return doJSON[model.Doc](ctx, c, http.MethodPost,
		"/api/v1/docs/"+strconv.FormatInt(id, 10)+"/request-approval",
		nil, "doc")
}

// ListApprovals calls GET /api/v1/approvals: every approval in params.State
// (awaiting when empty), oldest first, across entity kinds and projects.
func (c *Client) ListApprovals(ctx context.Context, params model.ApprovalListParams) (model.ApprovalListResponse, []byte, error) {
	return doJSON[model.ApprovalListResponse](ctx, c, http.MethodGet,
		withParams("/api/v1/approvals", params), nil, "approval list")
}

// RequireApproval calls POST /api/v1/approvals: WL-REQ-124's ad-hoc
// requirement on any governed target. Re-filing the same
// (kind, id, revision, lane) returns the row already there, so this is safe
// to repeat.
func (c *Client) RequireApproval(ctx context.Context, in model.RequireApprovalInput) (model.Approval, []byte, error) {
	return doJSON[model.Approval](ctx, c, http.MethodPost, "/api/v1/approvals", in, "approval")
}

// DecideApproval calls POST /api/v1/approvals/{id}/decide (WL-REQ-1608) and
// returns the decided row, the project the decision created, and what became of
// the document when this was the last approval it waited for (WL-REQ-1659). A
// token whose group sync is over 24 hours old is refused on a role-gated row with
// a 403 saying to log in again.
func (c *Client) DecideApproval(ctx context.Context, id int64, in model.DecideApprovalInput) (model.DecideApprovalResponse, []byte, error) {
	return doJSON[model.DecideApprovalResponse](ctx, c, http.MethodPost,
		"/api/v1/approvals/"+strconv.FormatInt(id, 10)+"/decide", in, "approval")
}

// WithdrawApproval calls POST /api/v1/approvals/{id}/withdraw (WL-REQ-1607):
// the approval was required by hand and is not needed any more.
func (c *Client) WithdrawApproval(ctx context.Context, id int64, reason string) (model.WithdrawnSignOff, []byte, error) {
	return doJSON[model.WithdrawnSignOff](ctx, c, http.MethodPost,
		"/api/v1/approvals/"+strconv.FormatInt(id, 10)+"/withdraw", model.WithdrawApprovalInput{Reason: reason}, "withdrawn approval")
}

// ApprovalRender writes one approval in full: what it governs, which lane,
// what state it is in, and who owes the decision.
func ApprovalRender(w io.Writer, a model.Approval) {
	fmt.Fprintf(w, "%s %s\n", a.EntityKind, a.EntityID)
	tw := newTabwriter(w)
	fmt.Fprintf(tw, "  approval:\t%d\n", a.ID)
	if a.SubjectRevision != "" {
		fmt.Fprintf(tw, "  revision:\t%s\n", a.SubjectRevision)
	}
	if a.Lane != "" {
		fmt.Fprintf(tw, "  lane:\t%s\n", a.Lane)
	}
	fmt.Fprintf(tw, "  state:\t%s\n", a.State)
	fmt.Fprintf(tw, "  awaiting:\t%s\n", awaits(a.RequiredActor, a.RequiredRole))
	fmt.Fprintf(tw, "  requested:\t%s by %s\n", LocalTime(a.CreatedAt), awaits(a.CreatedBy, nil))
	if a.ResolvedAt != nil {
		fmt.Fprintf(tw, "  resolved:\t%s by %s\n", LocalTime(*a.ResolvedAt), awaits(a.ResolvingActor, nil))
	}
	if a.DecisionNote != nil {
		fmt.Fprintf(tw, "  note:\t%s\n", *a.DecisionNote)
	}
	tw.Flush()
}

// AcceptanceSentence says what the last approval of a document did to it, "" for
// a decision that was not the last one.
func AcceptanceSentence(a *model.DocAcceptance) string {
	switch {
	case a == nil:
		return ""
	case a.Accepted:
		return "That was the last approval, so the document is now accepted."
	}
	return "That was the last approval, but the document was not accepted: " + strings.TrimSuffix(a.Reason, ".") + "."
}

// ApprovalDecisionRender writes a decided approval, the project the decision
// created when it created one, and, after the last approval of a submitted
// draft, whether that accepted the document.
func ApprovalDecisionRender(w io.Writer, d model.DecideApprovalResponse) {
	ApprovalRender(w, d.Approval)
	if d.PromotedTo != "" {
		fmt.Fprintf(w, "created project %s\n", d.PromotedTo)
	}
	if s := AcceptanceSentence(d.Acceptance); s != "" {
		fmt.Fprintln(w, s)
	}
}

// WithdrawnSignOffRender says in one line what was withdrawn.
func WithdrawnSignOffRender(w io.Writer, a model.WithdrawnSignOff) {
	fmt.Fprintf(w, "withdrew approval %d on %s %s\n", a.Approval, a.EntityKind, a.EntityID)
}

// FlowRolesRender names the roles a project's review flow uses below an
// approval that was just required of a role, or of nobody: a misspelled role
// would wait for good. Nothing where no flow names any.
func FlowRolesRender(w io.Writer, a model.Approval, roles []string) {
	if len(roles) == 0 {
		return
	}
	if a.RequiredRole != nil && !slices.Contains(roles, *a.RequiredRole) {
		fmt.Fprintf(w, "The project's review flow has no role %q. If that is a slip, run `lode approval withdraw %d --reason \"…\"`.\n",
			*a.RequiredRole, a.ID)
	}
	fmt.Fprintf(w, "Roles the project's review flow uses: %s\n", strings.Join(roles, ", "))
}

// ApprovalTable prints one row per approval: the id and the revision that
// `lode approval decide` takes, the entity kind, the lane, the reviewer it
// waits on, the project, how long it has waited, and the title. The revision is
// in full, because a decision has to name it exactly.
//
// The title comes last and is the wrapping column, as in DocTable: it is the
// widest value and the one a reader scans for. Who it awaits falls back to
// the actor id when the actor has no display name, and to the required role
// when the lane names a group rather than a person. A document's lane naming
// neither waits on its owner; any other (an unqualified PR lane) renders "-".
//
// Decided rows add a NOTE column with why (WL-REQ-1847), when any has one.
func ApprovalTable(w io.Writer, rows []model.AwaitingApproval) {
	cols := []column{
		column{header: "ID"},
		column{header: "KIND"},
		column{header: "LANE"},
		column{header: "REVISION"},
		holderColumn("AWAITING"),
		column{header: "PROJECT"},
		column{header: "REQUESTED"},
		titleColumn("TITLE"),
	}
	noted := slices.ContainsFunc(rows, func(a model.AwaitingApproval) bool { return a.DecisionNote != nil })
	if noted {
		cols = append(cols, titleColumn("NOTE"))
	}
	tbl := newTable(cols...)
	for _, a := range rows {
		cells := []string{strconv.FormatInt(a.ID, 10), a.EntityKind, dash(a.Lane), dash(a.SubjectRevision), approvalAwaits(a),
			dash(a.Project), LocalTime(a.CreatedAt), a.Title}
		if noted {
			note := ""
			if a.DecisionNote != nil {
				note = *a.DecisionNote
			}
			cells = append(cells, dash(note))
		}
		tbl.add(cells...)
	}
	tbl.flush(w)
}

// approvalAwaits renders who a lane is waiting on, preferring a display name
// over the raw actor id and falling back to the required role. A document's
// approval that names nobody waits on the document's owner.
func approvalAwaits(a model.AwaitingApproval) string {
	if a.RequiredActorName != nil && *a.RequiredActorName != "" {
		return *a.RequiredActorName
	}
	if owner := a.WaitingOwner(); owner != nil {
		return owner.Name
	}
	return awaits(a.RequiredActor, a.RequiredRole)
}

// awaits is approvalAwaits over the bare approval row, which carries no
// display name: the actor, else the role, else "-". Passing a nil role reads
// one nullable actor column on its own.
func awaits(actor, role *string) string {
	if actor != nil && *actor != "" {
		return *actor
	}
	if role != nil && *role != "" {
		return *role
	}
	return "-"
}
