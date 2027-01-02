// approvals.go serves the JSON approval surfaces: requesting review on a
// document, filing an ad-hoc requirement on any governed target (WL-REQ-124),
// listing approvals by state, reading one with its history, noting an impact
// review, and deciding a row (WL-REQ-1608).
package api

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// requestDocApproval handles POST /api/v1/docs/{id}/request-approval: opens
// one awaiting lane per reviewer in the document's durable reviewer set
// (WL-REQ-170, assigned separately via POST /api/v1/docs/{id}/reviewers —
// WL-359) on its current version. Re-requesting at the same version adds
// only the lanes that are missing, so a caller who has just added a
// reviewer can simply run this again.
//
// The response is the document, as submitDoc's is: what the caller cannot
// derive locally is the version the lanes were opened against, and the
// document carries it. Takes no body: there is nothing left for a caller to
// name once the reviewer set lives in storage.
//
// No dedicated metric. Like every other document verb this goes through
// RecordDocEvent, so its outcomes land on
// worklode_doc_operations_total{op="request_approval"}, and the
// no-reviewers-assigned refusal is a 422 on http_requests_total's
// {route, code}.
func (s *server) requestDocApproval(w http.ResponseWriter, r *http.Request) {
	id, ok := docID(w, r)
	if !ok {
		return
	}
	d, err := s.st.GetDoc(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	now := s.st.Now()
	// The version is read before the transaction and written into it. A body
	// edited in between bumps the version, so the lanes would name the older
	// one — harmless: the reviewer set is re-requested per version anyway,
	// and no gate keys off it yet.
	version := d.Version
	if err := s.recordDocEvent(w, r, "request_approval", "doc.approval_requested", id, nil,
		func(tx *sql.Tx, eventID int64) error {
			return store.RequestDocApproval(tx, now, id, version)
		}); err != nil {
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// setDocReviewers handles POST /api/v1/docs/{id}/reviewers: adds and removes
// reviewers, or replaces the set (WL-REQ-1658) — the owner
// or an admin's call, same authority as transferDocOwner checks. Unlike
// request-approval this opens no approval lanes itself; it only changes what
// the next request-approval call reads.
func (s *server) setDocReviewers(w http.ResponseWriter, r *http.Request) {
	id, ok := docID(w, r)
	if !ok {
		return
	}
	var req model.SetDocReviewersInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	actorID := actorIDFrom(r)
	now := s.st.Now()
	if err := s.recordDocEvent(w, r, "set_reviewers", "doc.reviewers_changed", id, req,
		func(tx *sql.Tx, eventID int64) error {
			return store.SetDocReviewers(tx, now, id, actorID, req, eventID)
		}); err != nil {
		return
	}
	s.writeDoc(w, r, id)
}

// requireApproval handles POST /api/v1/approvals: WL-REQ-124's "ad-hoc
// requirements can be added to any governed target". A flow mints rows from
// project policy; this files one by hand, on the same table, so the queue
// reads both without knowing which is which.
//
// Filing is not deciding: an agent or a CI job may say "this needs review",
// and deciding is decideApprovalAPI's separate permission. created_by is the requesting actor, not
// the 'worklode' system actor: a human filed this policy, and only
// rule-created rows belong to worklode (store.FlowActorID).
//
// A lane the process itself requires is refused (store.AdhocApprovalRevision):
// filing one by hand would stand in for the sign-off it demands.
//
// Re-filing is safe: migration 0064's key is (kind, id, revision, lane), so a
// second call on the same key returns the existing row with 200 rather than a
// conflict, and only an actual insert counts on
// worklode_approval_requirements_total{origin="adhoc"}.
func (s *server) requireApproval(w http.ResponseWriter, r *http.Request) {
	var req model.RequireApprovalInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	req.EntityKind = strings.TrimSpace(req.EntityKind)
	req.EntityID = strings.TrimSpace(req.EntityID)
	req.Lane, req.Role, req.Actor = strings.TrimSpace(req.Lane), strings.TrimSpace(req.Role), strings.TrimSpace(req.Actor)
	if req.EntityID == "" {
		writeErr(w, http.StatusUnprocessableEntity, "entity_id is required")
		return
	}
	if req.Role != "" && req.Actor != "" {
		writeErr(w, http.StatusUnprocessableEntity,
			"role and actor are mutually exclusive: a lane demands a group or a person, not both")
		return
	}

	actor := actorIDFrom(r)
	now := s.st.Now()
	var created *model.Approval
	inserted := false
	if err := s.recordEvent(r.Context(), "cli", "approval.required", map[string]any{
		"entity_kind": req.EntityKind,
		"entity_id":   req.EntityID,
		"revision":    req.Revision,
		"role":        req.Role,
		"required":    req.Actor,
		"actor":       actor,
	}, func(tx *sql.Tx, eventID int64) error {
		if err := store.RefuseAdHocSignOff(tx, req.EntityKind, req.EntityID); err != nil {
			return err
		}
		if err := requirePlanAuthority(tx, req.EntityKind, req.EntityID, subjectFrom(r)); err != nil {
			return err
		}
		var err error
		if created, inserted, err = store.RequireByHand(tx, now, req, actor); err != nil {
			return err
		}
		if err := store.MergeEventPayload(tx, eventID, map[string]any{"lane": created.Lane}); err != nil {
			return err
		}
		return store.AttributeEventToApproval(tx, eventID, created.ID)
	}); err != nil {
		s.mapStoreErr(w, err)
		return
	}

	status := http.StatusOK
	if inserted {
		s.observeApprovalRequirements(originAdhoc, 1)
		status = http.StatusCreated
	}
	writeJSON(w, status, created)
}

// listApprovals handles GET /api/v1/approvals: the approvals in one state, by
// default the awaiting queue (WL-REQ-124), oldest first; state=all is every
// state. project, entity_kind and entity_id narrow it. Each row says who it
// waits on and whether the caller may decide it, so the Reviews page and any
// other client show the answer the decide route would give. A list of open rows
// leaves out one whose PR has since closed (WL-663): tasks carry no review
// requirement by default (WL-REQ-124), so a closed, unreviewed PR is not an
// outstanding requirement, just an ingest artifact nobody can act on any more.
// state=all keeps it, for the release check that needs every review.
//
// No dedicated metric, on resolveDocRef's reasoning: every outcome this route
// has is already a status code on http_requests_total's {route, code}.
func (s *server) listApprovals(w http.ResponseWriter, r *http.Request) {
	var params model.ApprovalListParams
	if err := readQuery(r, &params); err != nil {
		writeBodyErr(w, err)
		return
	}
	if params.State == "" {
		params.State = "awaiting"
	}
	if params.State != model.ApprovalStateAll && !slices.Contains(model.ApprovalStates, params.State) {
		writeErr(w, http.StatusUnprocessableEntity,
			"state must be one of "+strings.Join(model.ApprovalStates, ", ")+" or "+model.ApprovalStateAll)
		return
	}
	if params.EntityKind != "" && !slices.Contains(model.ApprovalEntityKinds, params.EntityKind) {
		writeErr(w, http.StatusUnprocessableEntity,
			"entity_kind must be one of "+strings.Join(model.ApprovalEntityKinds, ", "))
		return
	}
	rows, err := s.st.ListApprovals(r.Context(), params)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	if err := s.addQueueFacts(r, rows); err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, model.ApprovalListResponse{Approvals: nonNilSlice(rows)})
}

// getApproval handles GET /api/v1/approvals/{id} (WL-REQ-1766): one approval
// with the entity it governs, its decision history and its governed
// references, and the acts the caller may take on it.
func (s *server) getApproval(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	d, err := s.st.GetApprovalDetail(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	if err := s.addCallerFacts(r, []*model.AwaitingApproval{&d.AwaitingApproval}); err != nil {
		s.mapStoreErr(w, err)
		return
	}
	d.CompareURL = approvalCompareURL(d)
	writeJSON(w, http.StatusOK, d)
}

// addCallerFacts fills WaitingOn, Decide, WriteNote and Withdraw on each row
// for r's subject, and what a decision or a note by them sends back.
func (s *server) addCallerFacts(r *http.Request, rows []*model.AwaitingApproval) error {
	if err := s.addActs(r, rows); err != nil {
		return err
	}
	return s.addTextHashes(r.Context(), rows)
}

// addActs is addCallerFacts without the hashes of the documents' texts, which
// only a reader who decides sends back.
func (s *server) addActs(r *http.Request, rows []*model.AwaitingApproval) error {
	sub := subjectFrom(r)
	ids := make([]int64, len(rows))
	gated := false
	for i, a := range rows {
		ids[i] = a.ID
		gated = gated || roleGated(&a.Approval)
	}
	facts, err := s.st.ApprovalDecisionFacts(r.Context(), sub.ActorID, ids)
	if err != nil {
		return err
	}
	withdrawals, err := s.st.WithdrawalFacts(r.Context(), sub.ActorID, ids)
	if err != nil {
		return err
	}
	stale := false
	if gated && sub.Via == authToken {
		if stale, err = s.groupsStale(r.Context(), sub.ActorID); err != nil {
			return err
		}
	}
	for _, a := range rows {
		f := facts[a.ID]
		if a.State == "awaiting" || a.State == "changes_requested" {
			a.WaitingOn = waitingOn(sub, a, f)
		}
		act := decideAct(sub, &a.Approval, f, stale)
		a.Decide = &act
		if a.ReviewKind == "impact" {
			note := noteAct(sub, &a.Approval, f)
			a.WriteNote, a.NoteSHA256 = &note, store.NoteSHA256(&a.Approval)
		}
		if w := withdrawals[a.ID]; store.Withdrawable(&a.Approval, w) {
			act := withdrawAct(sub, &a.Approval, w)
			a.Withdraw = &act
		}
	}
	return nil
}

// addTextHashes fills TextSHA256 on the open approvals of documents.
func (s *server) addTextHashes(ctx context.Context, rows []*model.AwaitingApproval) error {
	docs := map[*model.AwaitingApproval]int64{}
	for _, a := range rows {
		if id, ok := model.DocIDFromEntityID(a.EntityID); ok && a.EntityKind == "doc" && a.WaitingOn != "" {
			docs[a] = id
		}
	}
	texts, err := s.st.DocTextSHAs(ctx, slices.Collect(maps.Values(docs)))
	if err != nil {
		return err
	}
	for a, id := range docs {
		a.TextSHA256 = texts[id]
	}
	return nil
}

// addQueueFacts is addCallerFacts for a list.
func (s *server) addQueueFacts(r *http.Request, rows []model.AwaitingApproval) error {
	return s.addCallerFacts(r, each(rows))
}

// each points at every element of rows.
func each(rows []model.AwaitingApproval) []*model.AwaitingApproval {
	out := make([]*model.AwaitingApproval, len(rows))
	for i := range rows {
		out[i] = &rows[i]
	}
	return out
}

// waitingOn is who an open approval waits on from sub's side (WL-REQ-1765):
// "you" when it names them, names one of their groups, is their own work and
// the project's flow leaves the decision to its author, or is about a document
// they own and names neither a person nor a role; "nobody" when it names
// neither and no document's owner answers for it; else "someone_else". An
// impact review names nobody, but store.ImpactWaitsOn knows whose turn it is.
func waitingOn(sub Subject, a *model.AwaitingApproval, f store.DecisionFacts) string {
	if a.ReviewKind == "impact" {
		switch theirs, anybodys := store.ImpactWaitsOn(&a.Approval, f, sub.Groups); {
		case theirs && sub.ActorID != "":
			return "you"
		case anybodys:
			return "nobody"
		}
		return "someone_else"
	}
	owner := a.WaitingOwner()
	switch {
	case sub.ActorID != "" && owner != nil && owner.ID == sub.ActorID,
		sub.ActorID != "" && a.RequiredActor != nil && *a.RequiredActor == sub.ActorID,
		a.RequiredRole != nil && slices.Contains(sub.Groups, *a.RequiredRole),
		f.SelfReviewable():
		return "you"
	case a.RequiredActor == nil && a.RequiredRole == nil && owner == nil:
		return "nobody"
	default:
		return "someone_else"
	}
}

// errSignInToAct is why a caller with no identity may not act: a decision
// needs somebody to attribute it to.
const errSignInToAct = "sign in to act on this approval"

// decideAct is what the decide route would answer sub about one approval.
func decideAct(sub Subject, a *model.Approval, f store.DecisionFacts, staleGroups bool) model.ApprovalAct {
	selfReview, err := store.CheckDecision(a, f, sub.Groups, sub.humanSession())
	switch {
	case errors.Is(err, store.ErrApprovalResolved), errors.Is(err, store.ErrNoRevision):
		// True of the row whoever asks, so it is said before anything about
		// the caller.
	case sub.ActorID == "":
		return model.ApprovalAct{Reason: errSignInToAct}
	case staleGroups && roleGated(a):
		return model.ApprovalAct{Reason: errGroupsStale}
	}
	if err != nil {
		_, msg := approvalRefusal(err)
		return model.ApprovalAct{Reason: msg}
	}
	return model.ApprovalAct{Allowed: true, SelfReview: selfReview}
}

// noteAct is what the note route would answer sub about one impact review.
func noteAct(sub Subject, a *model.Approval, f store.DecisionFacts) model.ApprovalAct {
	err := store.CheckImpactNote(a, f)
	switch {
	case errors.Is(err, store.ErrForbidden) && sub.ActorID == "":
		return model.ApprovalAct{Reason: errSignInToAct}
	case err != nil:
		_, msg := approvalRefusal(err)
		return model.ApprovalAct{Reason: msg}
	case sub.Via != authSession:
		return model.ApprovalAct{Reason: errSignInToAct}
	}
	return model.ApprovalAct{Allowed: true}
}

// withdrawAct is what the withdraw route would answer sub about one sign-off.
func withdrawAct(sub Subject, a *model.Approval, f store.WithdrawalFacts) model.ApprovalAct {
	if sub.ActorID == "" {
		return model.ApprovalAct{Reason: errSignInToAct}
	}
	if err := store.CheckWithdrawal(a, f, sub.ActorID, sub.HasRole(RoleAdmin)); err != nil {
		_, msg := approvalRefusal(err)
		return model.ApprovalAct{Reason: msg}
	}
	return model.ApprovalAct{Allowed: true}
}

// approvalCompareURL is GitHub's compare view from the last decided revision
// of a pull request to d's own. "" for any other kind, for an impact review
// (its pull request did not change), when nothing older was decided, and when
// the PR's address or either revision is unknown.
func approvalCompareURL(d *model.ApprovalDetail) string {
	if d.EntityKind != "pr" || d.ReviewKind == "impact" {
		return ""
	}
	older := false
	for _, h := range d.History {
		if h.ID == d.ID {
			older = true
			continue
		}
		if older && (h.State == "approved" || h.State == "rejected") {
			return prCompareURL(d.URL, h.SubjectRevision, d.SubjectRevision)
		}
	}
	return ""
}

// prCompareURL builds GitHub's compare view between two head commits of one
// pull request, from its stored address (".../pull/<n>" ->
// ".../compare/<prev>...<current>"). "" when either revision is empty or
// prURL does not look like a GitHub pull request's.
func prCompareURL(prURL, prev, current string) string {
	i := strings.Index(prURL, "/pull/")
	if i < 0 || prev == "" || current == "" {
		return ""
	}
	return prURL[:i] + "/compare/" + prev + "..." + current
}

// noteApprovalAPI handles POST /api/v1/approvals/{id}/note: the dependent
// owner's note on an open impact review (WL-REQ-124), what the upstream change
// means for this entity, written before a prior approver decides whether
// their approval still holds. store.CheckImpactNote says who that owner is.
// Session-only (WL-REQ-1771).
func (s *server) noteApprovalAPI(w http.ResponseWriter, r *http.Request) {
	var req model.ApprovalNoteInput
	if err := readJSON(w, r, &req); err != nil {
		s.observeApprovalAct("note", decisionInvalid)
		writeBodyErr(w, err)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.observeApprovalAct("note", "not_found")
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	err = s.recordEvent(r.Context(), "web", "approval.impact_noted", map[string]any{
		"approval_id": id, "actor": actorIDFrom(r), "note": req.Note, "revision": req.Revision,
	}, func(tx *sql.Tx, eventID int64) error {
		if err := store.CheckNoteSeen(tx, id, req); err != nil {
			return err
		}
		if err := store.SetImpactNote(tx, id, actorIDFrom(r), string(req.Note)); err != nil {
			return err
		}
		return store.AttributeEventToApproval(tx, eventID, id)
	})
	s.observeApprovalAct("note", approvalActOutcome(err))
	if err != nil {
		s.approvalActAPIErr(w, err)
		return
	}
	a, err := s.st.GetApproval(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}

// withdrawApproval handles POST /api/v1/approvals/{id}/withdraw: a sign-off
// somebody asked for by hand is not needed any more (WL-REQ-1607).
// store.CheckWithdrawal says which ones can be withdrawn, and by whom.
func (s *server) withdrawApproval(w http.ResponseWriter, r *http.Request) {
	var req model.WithdrawApprovalInput
	if err := readJSON(w, r, &req); err != nil {
		s.observeApprovalAct("withdraw", decisionInvalid)
		writeBodyErr(w, err)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.observeApprovalAct("withdraw", "not_found")
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	sub := subjectFrom(r)
	if sub.ActorID == "" {
		s.observeApprovalAct("withdraw", "refused")
		writeErr(w, http.StatusForbidden, errSignInToAct)
		return
	}
	var out *model.WithdrawnSignOff
	err = s.recordEvent(r.Context(), writeSource(r), "approval.withdrawn", map[string]any{
		"approval_id": id, "actor": sub.ActorID, "reason": strings.TrimSpace(req.Reason),
	}, func(tx *sql.Tx, eventID int64) (err error) {
		out, err = store.WithdrawSignOff(tx, store.WithdrawInput{
			ApprovalID: id, ActorID: sub.ActorID, Admin: sub.HasRole(RoleAdmin), Reason: req.Reason,
			Now: s.st.Now(), EventID: eventID,
		})
		return err
	})
	s.observeApprovalAct("withdraw", approvalActOutcome(err))
	if err != nil {
		s.approvalActAPIErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// roleGated reports whether deciding a depends on the decider's groups: it
// names a role, or it is a deliverable's impact question, which needs the role
// behind the approval at stake.
func roleGated(a *model.Approval) bool {
	return a.RequiredRole != nil && *a.RequiredRole != "" ||
		a.EntityKind == "deliverable" && a.ReviewKind == "impact"
}

// errGroupsStale is the WL-REQ-1608 refusal: the answer says to log in again.
const errGroupsStale = "your group membership was last synced more than 24 hours ago: " +
	"log in again (lode login, or reconnect the MCP connector) to decide this approval"

// decideApprovalAPI handles POST /api/v1/approvals/{id}/decide (WL-REQ-1608):
// store.DecideApproval with the subject's
// actor as the decider. A task-scoped token never reaches it (routeGuards).
// A token subject deciding a role-gated row must have had its groups synced
// within store.GroupsFreshFor; a session subject is fresh by construction.
//
// The last approval of a submitted draft also accepts the document
// (WL-REQ-1659), and the response says how that went.
func (s *server) decideApprovalAPI(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req model.DecideApprovalInput
	if err := readJSON(w, r, &req); err != nil {
		s.observeApprovalDecision(decisionInvalid, decisionInvalid)
		writeBodyErr(w, err)
		return
	}
	verdict := strings.ReplaceAll(strings.TrimSpace(req.Verdict), " ", "_")
	if _, ok := store.DecisionState(verdict); !ok {
		s.observeApprovalDecision(decisionInvalid, decisionInvalid)
		writeErr(w, http.StatusUnprocessableEntity,
			"verdict must be approve, request_changes or reject")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		s.observeApprovalDecision(verdict, "not_found")
		writeErr(w, http.StatusNotFound, "not found")
		return
	}

	sub := subjectFrom(r)
	if sub.ActorID == "" {
		s.observeApprovalDecision(verdict, "invalid")
		writeErr(w, http.StatusForbidden, errSignInToAct)
		return
	}
	if sub.Via == authToken {
		stale, err := s.groupsStaleFor(ctx, id, sub.ActorID)
		if err != nil {
			s.observeApprovalDecision(verdict, approvalDecisionOutcome(err))
			s.mapStoreErr(w, err)
			return
		}
		if stale {
			s.observeApprovalDecision(verdict, "refused_stale")
			writeErr(w, http.StatusForbidden, errGroupsStale)
			return
		}
	}

	out, err := s.recordDecision(ctx, writeSource(r), sub, id, verdict, req)
	if err != nil {
		s.approvalActAPIErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// recordDecision is the write both decide surfaces share: one event, the
// decision, and what the decision sets in motion, in one transaction. source
// names the surface. It counts the attempt on
// worklode_approval_decisions_total. A decision its decider recorded already is
// not written again and gets the answer it got the first time.
func (s *server) recordDecision(ctx context.Context, source string, sub Subject,
	id int64, decision string, req model.DecideApprovalInput) (out model.DecideApprovalResponse, err error) {
	var accept approvalAcceptance
	err = s.recordEvent(ctx, source, "approval.decided", map[string]any{
		"approval_id": id, "decision": decision, "actor": sub.ActorID, "note": req.Note, "revision": req.Revision,
	}, func(tx *sql.Tx, eventID int64) error {
		in := store.DecideInput{
			ApprovalID:     id,
			Decision:       decision,
			ActorID:        sub.ActorID,
			Groups:         sub.Groups,
			HumanSession:   sub.humanSession(),
			Now:            s.st.Now(),
			Revision:       req.Revision,
			TextSHA256:     req.TextSHA256,
			NoteSHA256:     req.NoteSHA256,
			DecisionSHA256: req.DecisionSHA256,
			Note:           req.Note,
			EventID:        eventID,
			Flows:          s.flows,
		}
		decided, err := store.DecideApproval(tx, in)
		if err != nil {
			return err
		}
		if err := store.AttributeEventToApproval(tx, eventID, id); err != nil {
			return err
		}
		out.Approval = *decided
		if out.PromotedTo, err = store.AfterGovernedDecision(tx, decided, in); err != nil {
			return err
		}
		accept, err = s.acceptOnLastApproval(ctx, tx, decided, req.TextSHA256, eventID)
		out.Acceptance = accept.out
		return err
	})
	s.observeApprovalDecision(decision, approvalDecisionOutcome(err))
	if again := (*store.AlreadyDecidedError)(nil); errors.As(err, &again) {
		out = model.DecideApprovalResponse{Approval: *again.Approval, PromotedTo: again.PromotedTo}
		out.Acceptance, err = s.st.DecidedAcceptance(ctx, id)
		return out, err
	}
	if err == nil {
		s.observeEditorialDecision(&out.Approval, out.PromotedTo)
		s.countAcceptance(accept)
	}
	return out, err
}

// groupsStaleFor reports whether approval id is role-gated and actorID's
// groups are stale. Only a roleGated row needs the check (WL-REQ-1608). An
// approval there is none of is not stale: the decision says what became of it.
func (s *server) groupsStaleFor(ctx context.Context, id int64, actorID string) (bool, error) {
	a, err := s.st.GetApproval(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil || !roleGated(a) {
		return false, err
	}
	return s.groupsStale(ctx, actorID)
}

// groupsStale reports whether actorID's groups were synced longer than
// store.GroupsFreshFor ago, or never.
func (s *server) groupsStale(ctx context.Context, actorID string) (bool, error) {
	actor, err := s.st.GetActor(ctx, actorID)
	if err != nil {
		return false, err
	}
	return !store.GroupsFresh(actor, s.st.Now()), nil
}

// errVersionMoved answers a decision on a version that is no longer the one
// up for sign-off.
const errVersionMoved = "this changed since you opened it: read the current version, then decide"

// errOwnWork answers the author of a change the project's flow does not leave
// to them.
const errOwnWork = "you authored this change, so you cannot decide it"

// approvalRefusal is the status and sentence for a rule that refused an act
// on an approval, each naming something the person can act on. status 0
// means err is not one of them.
func approvalRefusal(err error) (status int, msg string) {
	switch {
	case errors.Is(err, store.ErrApprovalResolved):
		return http.StatusConflict, "this approval has already been decided"
	case errors.Is(err, store.ErrNoRevision):
		return http.StatusUnprocessableEntity, "no version has been chosen for review yet"
	case errors.Is(err, store.ErrStaleRevision):
		return http.StatusConflict, errVersionMoved
	case errors.Is(err, store.ErrNoDecisionNote):
		return http.StatusUnprocessableEntity, "say why in a note: the author needs it to know what to do next"
	case errors.Is(err, store.ErrSelfApproval):
		return http.StatusForbidden, errOwnWork
	case errors.Is(err, store.ErrNotNamedReviewer):
		return http.StatusForbidden, "this sign-off waits for the reviewer it names, and that is somebody else"
	case errors.Is(err, store.ErrNotQualified):
		return http.StatusForbidden, "deciding this approval needs a role you do not hold"
	case errors.Is(err, store.ErrNotPriorApprover):
		return http.StatusForbidden,
			"only someone who approved this before can say whether that decision still holds"
	case errors.Is(err, store.ErrForbidden):
		// The editorial path words its own refusals
		return http.StatusForbidden, err.Error()
	case errors.Is(err, store.ErrProcess), errors.Is(err, store.ErrProjectClosed), errors.Is(err, store.ErrKeyTaken):
		return http.StatusConflict, err.Error()
	}
	return 0, ""
}

// approvalActAPIErr writes a refused act on an approval as a JSON error.
func (s *server) approvalActAPIErr(w http.ResponseWriter, err error) {
	if status, msg := approvalRefusal(err); status != 0 {
		writeErr(w, status, msg)
		return
	}
	s.mapStoreErr(w, err)
}

// approvalRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var approvalRouteDocs = map[string]routeDoc{
	"GET /api/v1/approvals": {
		summary:   "List approvals by state, project and entity, by default the awaiting queue",
		params:    model.ApprovalListParams{},
		responses: map[int]any{http.StatusOK: model.ApprovalListResponse{}},
	},
	"GET /api/v1/approvals/{id}": {
		summary:   "Get an approval with its entity, decision history, governed references and the acts the caller may take",
		responses: map[int]any{http.StatusOK: model.ApprovalDetail{}, http.StatusNotFound: model.ErrorResponse{}},
	},
	"POST /api/v1/approvals/{id}/note": {
		summary: "Write the note on an open impact review, as the owner of what it is about; refused when the change or the note is no longer what the caller names",
		request: model.ApprovalNoteInput{},
		responses: map[int]any{
			http.StatusOK:                  model.Approval{},
			http.StatusForbidden:           model.ErrorResponse{},
			http.StatusConflict:            model.ErrorResponse{},
			http.StatusUnprocessableEntity: model.ErrorResponse{},
		},
	},
	"POST /api/v1/approvals": {
		summary: "File an ad-hoc approval requirement on a governed target",
		request: model.RequireApprovalInput{},
		// 200 when the requirement already existed, 201 on a fresh insert.
		responses: map[int]any{
			http.StatusOK:                  model.Approval{},
			http.StatusCreated:             model.Approval{},
			http.StatusConflict:            model.ErrorResponse{},
			http.StatusUnprocessableEntity: model.ErrorResponse{},
		},
	},
	"POST /api/v1/approvals/{id}/decide": {
		summary:   "Decide an approval: approve, request changes or reject; refused when what it is about, or the decision that stands on it, is no longer what the caller names; the same decision sent again gets the first answer. The last approval of a submitted draft also accepts the document",
		request:   model.DecideApprovalInput{},
		responses: map[int]any{http.StatusOK: model.DecideApprovalResponse{}, http.StatusConflict: model.ErrorResponse{}, http.StatusUnprocessableEntity: model.ErrorResponse{}},
	},
	"POST /api/v1/approvals/{id}/withdraw": {
		summary: "Withdraw a sign-off that was asked for by hand, on every version",
		request: model.WithdrawApprovalInput{},
		responses: map[int]any{
			http.StatusOK:                  model.WithdrawnSignOff{},
			http.StatusForbidden:           model.ErrorResponse{},
			http.StatusNotFound:            model.ErrorResponse{},
			http.StatusConflict:            model.ErrorResponse{},
			http.StatusUnprocessableEntity: model.ErrorResponse{},
		},
	},
	"POST /api/v1/docs/{id}/reviewers": {
		summary:   "Add or remove a document's reviewers, or replace the set",
		request:   model.SetDocReviewersInput{},
		responses: map[int]any{http.StatusOK: model.Doc{}, http.StatusUnprocessableEntity: model.ErrorResponse{}, http.StatusConflict: model.ErrorResponse{}},
	},
	"POST /api/v1/docs/{id}/request-approval": {
		summary:   "Open approval lanes for a document's assigned reviewers",
		responses: map[int]any{http.StatusOK: model.Doc{}},
	},
}
