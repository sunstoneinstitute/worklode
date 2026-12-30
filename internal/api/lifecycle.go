package api

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// toLeaseJSON converts a store.Lease (which additionally carries the
// database primary key and released_at — see store.Lease's doc comment) to
// its wire form, model.Lease.
func toLeaseJSON(l *store.Lease) model.Lease {
	return model.Lease{
		TaskID:     l.TaskID,
		ActorID:    l.ActorID,
		Worktree:   l.Worktree,
		AcquiredAt: l.AcquiredAt,
		RenewedAt:  l.RenewedAt,
		ExpiresAt:  l.ExpiresAt,
	}
}

// SlugifyTitle re-exports store.SlugifyTitle so api callers keep a local name
// for the branch-name slug helper (see store.SlugifyTitle for the rules).
func SlugifyTitle(title string) string {
	return store.SlugifyTitle(title)
}

// readOptionalJSON is readJSON, but an empty request body leaves v at its
// zero value instead of failing — the lifecycle endpoints have all-optional
// bodies.
func readOptionalJSON(w http.ResponseWriter, r *http.Request, v any) error {
	if err := readJSON(w, r, v); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// claimTask handles POST /api/v1/tasks/{id}/claim: lease the task to the
// caller and move it ready -> in_progress, bound to the caller's worktree
// identity (required). A 409 for an already-leased task carries the current
// holder.
func (s *server) claimTask(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req model.ClaimInput
	if err := readOptionalJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	if req.Worktree == "" {
		writeErr(w, http.StatusBadRequest, "worktree is required")
		return
	}
	actorID := actorIDFrom(r)

	lease, err := s.st.Claim(r.Context(), id, actorID, req.Worktree,
		time.Duration(req.TTLSeconds)*time.Second)
	if errors.Is(err, store.ErrLeased) {
		body := model.ClaimConflictResponse{Error: "task already leased"}
		// Best-effort holder info: if the lease vanished in the race window,
		// the conflict answer still stands, just without a holder.
		if holder, herr := s.st.ActiveLease(r.Context(), id); herr == nil {
			body.Holder = &model.ClaimHolder{
				ActorID:   holder.ActorID,
				ExpiresAt: holder.ExpiresAt,
			}
		} else if errors.Is(herr, store.ErrNotFound) {
			// The task itself has no active lease, so the conflict came from
			// the claimant already holding a lease on this worktree.
			body.Error = "you already hold an active lease on another task from this worktree"
		}
		writeJSON(w, http.StatusConflict, body)
		return
	}
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}

	t, err := s.st.GetTask(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	// WL-REQ-171's claim-time flag: the plan this task was minted from may have
	// gone stale under it. Reported, never refused — deciding what survives
	// is the re-planning task's job, not this claim's.
	stalePlan, err := s.st.StalePlanRef(r.Context(), t.PlanDoc)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, model.ClaimResponse{
		Lease:     toLeaseJSON(lease),
		Branch:    store.BranchFor(t),
		StalePlan: stalePlan,
	})
}

// toTaskPickJSON builds a claim-next response task, including a lease shard
// only when lease is non-nil (dry-run and no-ready-task responses have none).
func (s *server) toTaskPickJSON(t *model.Task, fanOut int, lease *store.Lease) model.ClaimNextPick {
	pick := model.ClaimNextPick{
		ID:       t.ID,
		Slug:     SlugifyTitle(string(t.Title)),
		Branch:   store.BranchFor(t),
		Concern:  t.Concern,
		Priority: t.Priority,
		FanOut:   fanOut,
		Project:  t.Project,
	}
	if lease != nil {
		pick.Lease = &model.ClaimNextPickLease{Worktree: lease.Worktree, ExpiresAt: lease.ExpiresAt}
	}
	return pick
}

// claimNext handles POST /api/v1/tasks/claim-next: rank the ready set (see
// store.ClaimNext) and atomically claim the top candidate, falling through to
// the next-ranked one whenever a claim loses the race. worktree is required
// unless dry_run is set. Three response shapes: no ready task (claimed=false,
// reason set), a dry-run hit (claimed=false, dry_run=true, task set, no
// lease), or a real claim (claimed=true, task set with its new lease).
func (s *server) claimNext(w http.ResponseWriter, r *http.Request) {
	var req model.ClaimNextInput
	if err := readOptionalJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	if req.Worktree == "" && !req.DryRun {
		writeErr(w, http.StatusBadRequest, "worktree is required")
		return
	}
	kinds, bad, ok := s.normalizeTaskKindList(req.Kind, "claim_next")
	if !ok {
		writeErr(w, http.StatusUnprocessableEntity, fmt.Sprintf("%s (got %q)", invalidKindMsg, bad))
		return
	}
	req.Kind = kinds
	actorID := actorIDFrom(r)

	res, err := s.st.ClaimNext(r.Context(), store.ClaimNextOpts{
		ProjectID:   req.Project,
		Kind:        req.Kind,
		StrictFocus: req.StrictFocus,
		DryRun:      req.DryRun,
		Worktree:    req.Worktree,
		ActorID:     actorID,
		TTL:         time.Duration(req.TTLSeconds) * time.Second,
	})
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}

	s.writeClaimNextResult(w, r, res, req.DryRun, "no-ready-task")
}

// writeClaimNextResult converts a store.ClaimNextResult to the wire
// model.ClaimNextResponse and writes it — the one conversion claimNext and
// replan (replan.go) both end in, so a replanned claim renders exactly like
// an ordinary one. notClaimedReason is the wire reason for a not-claimed
// result that carries none of its own (res.Reason takes priority: ClaimNext
// never sets it, ReplanNext always does on its not-claimed path).
func (s *server) writeClaimNextResult(w http.ResponseWriter, r *http.Request, res *store.ClaimNextResult, dryRun bool, notClaimedReason string) {
	if !res.Claimed && res.Task == nil {
		reason := res.Reason
		if reason == "" {
			reason = notClaimedReason
		}
		writeJSON(w, http.StatusOK, model.ClaimNextResponse{Claimed: false, Reason: reason})
		return
	}
	// Same WL-REQ-171 flag claimTask carries, on the pick rather than the
	// response: a dry run reports it too, since it is a fact about the task
	// the ranking picked and not about the claim.
	stalePlan, err := s.st.StalePlanRef(r.Context(), res.Task.PlanDoc)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	if dryRun {
		pick := s.toTaskPickJSON(res.Task, res.FanOut, nil)
		pick.StalePlan = stalePlan
		writeJSON(w, http.StatusOK, model.ClaimNextResponse{Claimed: false, DryRun: true, Task: &pick})
		return
	}
	pick := s.toTaskPickJSON(res.Task, res.FanOut, res.Lease)
	pick.StalePlan = stalePlan
	writeJSON(w, http.StatusOK, model.ClaimNextResponse{Claimed: true, Task: &pick})
}

// renewLease handles POST /api/v1/tasks/{id}/renew.
func (s *server) renewLease(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req model.RenewInput
	if err := readOptionalJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	actorID := actorIDFrom(r)

	lease, err := s.st.Renew(r.Context(), id, actorID, time.Duration(req.TTLSeconds)*time.Second)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toLeaseJSON(lease))
}

// releaseLease handles POST /api/v1/tasks/{id}/release.
func (s *server) releaseLease(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	actorID := actorIDFrom(r)
	if err := s.st.Release(r.Context(), id, actorID); err != nil {
		s.mapStoreErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// finishTask is the shared body of the done and abandon handlers: one
// recorded event whose apply transitions the task and closes any active
// lease, then the updated task JSON.
func (s *server) finishTask(w http.ResponseWriter, r *http.Request, eventType string,
	transition func(tx *sql.Tx, now time.Time, taskID string, eventID int64) error) {
	s.finishTaskWith(w, r, eventType, map[string]string{"task": r.PathValue("id")}, transition)
}

// finishTaskWith is finishTask with the caller's own event payload.
func (s *server) finishTaskWith(w http.ResponseWriter, r *http.Request, eventType string, payload any,
	transition func(tx *sql.Tx, now time.Time, taskID string, eventID int64) error) {
	if t := s.finish(w, r, eventType, payload, transition); t != nil {
		writeJSON(w, http.StatusOK, t)
	}
}

// finish is finishTaskWith without the success response: the updated task, or
// nil when it has written an error.
func (s *server) finish(w http.ResponseWriter, r *http.Request, eventType string, payload any,
	transition func(tx *sql.Tx, now time.Time, taskID string, eventID int64) error) *model.Task {
	id := r.PathValue("id")

	err := s.recordEvent(r.Context(), "cli", eventType, payload,
		func(tx *sql.Tx, eventID int64) error {
			now := s.st.Now()
			if err := transition(tx, now, id, eventID); err != nil {
				return err
			}
			return store.CloseActiveLease(tx, now, id)
		})
	if err != nil {
		s.mapStoreErr(w, err)
		return nil
	}
	t, err := s.st.GetTask(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return nil
	}
	return t
}

// transitionTo builds the finishTask transition that reads the task's current
// state inside the transaction — so a concurrent change cannot be raced — and
// moves it to target. The guard inside store.Transition stays the gate on which
// from-states are allowed.
func transitionTo(target string) func(tx *sql.Tx, now time.Time, taskID string, eventID int64) error {
	return func(tx *sql.Tx, now time.Time, taskID string, eventID int64) error {
		cur, err := store.LockTaskState(tx, taskID)
		if err != nil {
			return err
		}
		return store.Transition(tx, now, taskID, cur, target, eventID)
	}
}

// reopenableStates are the states reopenTask accepts as the from-state.
var reopenableStates = map[string]bool{
	"merged": true, "deployed_dev": true, "deployed_prod": true,
	"released": true, "abandoned": true, "completed": true,
}

// setStateEventType names the event a manual move to state records. merged
// keeps "task.done", the name this transition has carried since the endpoint
// was POST /tasks/{id}/done, so the log stays one series across the rename.
func setStateEventType(state string) string {
	if state == "merged" {
		return "task.done"
	}
	return "task." + state
}

// setTaskState handles POST /api/v1/tasks/{id}/state: current state -> the
// requested one of model.SettableTaskStates, closing any active lease in the
// same transaction. The from-state is read inside the transaction so a
// concurrent change cannot be raced, exactly as abandonTask does.
//
// It does not hardcode a from-state. The guard in store.Transition is the whole
// gate, and it is deliberately not widened here: these four states are
// normally supplied by ingestion (the PR-merge webhook, the Flux frontier
// resolver), and this endpoint is the manual route for work no webhook can
// see — an admin UI change, a CMS edit, a deploy the backbone never observed.
// Every refusal the store makes (draft, a terminal state, a container whose
// state follows its children) still stands.
func (s *server) setTaskState(w http.ResponseWriter, r *http.Request) {
	var req model.SetTaskStateInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	if !slices.Contains(model.SettableTaskStates, req.State) {
		writeErr(w, http.StatusUnprocessableEntity,
			"state must be one of "+strings.Join(model.SettableTaskStates, ", ")+
				"; use the claim, release, complete, abandon, reopen, or PATCH endpoints for other transitions")
		return
	}
	if req.Merge != nil {
		s.closeOnMerge(w, r, req)
		return
	}
	s.finishTask(w, r, setStateEventType(req.State),
		func(tx *sql.Tx, now time.Time, taskID string, eventID int64) error {
			return store.ManualTransition(tx, now, taskID, req.State, eventID)
		})
}

// closeOnMerge is setTaskState for a close that names the merge its caller
// found (WL-REQ-135). One transaction records the merge, closes the task and
// ends the lease, so the close cannot revoke a task token the report still
// needs, and a refused close leaves no trace of the merge.
func (s *server) closeOnMerge(w http.ResponseWriter, r *http.Request, req model.SetTaskStateInput) {
	if req.State != "merged" {
		writeErr(w, http.StatusUnprocessableEntity, "merge goes with state merged only")
		return
	}
	repo, sha, err := parseMerge(req.Merge.Repo, req.Merge.SHA)
	if err != nil {
		writeErr(w, http.StatusUnprocessableEntity, "merge: "+err.Error())
		return
	}
	id := r.PathValue("id")
	var result string
	var mapped bool
	t := s.finish(w, r, setStateEventType(req.State),
		map[string]any{"task": id, "merge": model.LandedMerge{Repo: repo, SHA: sha}},
		func(tx *sql.Tx, now time.Time, taskID string, eventID int64) (err error) {
			result, mapped, err = store.CloseAsMerged(tx, now, taskID, repo, sha, eventID)
			return err
		})
	if t == nil {
		return
	}
	if mapped {
		s.recordLocalMerge(result)
	} else {
		result = model.MergeUnmappedRepo
	}
	writeJSON(w, http.StatusOK, model.SetTaskStateResult{Task: *t, Merge: &model.MergeResult{Task: id, Result: result}})
}

// abandonTask handles POST /api/v1/tasks/{id}/abandon: current state ->
// abandoned (422 from terminal states), closing any active lease in the same
// transaction. The from-state is read inside the transaction so a concurrent
// change cannot be raced.
func (s *server) abandonTask(w http.ResponseWriter, r *http.Request) {
	s.finishTask(w, r, "task.abandoned", transitionTo("abandoned"))
}

// completeTask handles POST /api/v1/tasks/{id}/complete: ready, in_progress or
// in_review -> completed, closing any active lease in the same transaction.
// Completed is for work whose outcome is not code (WL-REQ-1884), so the store
// refuses a task with a pull request, and a parent (WL-REQ-90).
//
// An optional body carries a message saying why (WL-REQ-1931). It goes into
// the event payload and is logged as a "message" change under the same
// event, so the task's timeline shows it beside the state change.
func (s *server) completeTask(w http.ResponseWriter, r *http.Request) {
	var req model.CompleteTaskInput
	if err := readOptionalJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	msg := strings.TrimSpace(req.Message)
	payload := map[string]string{"task": r.PathValue("id")}
	if msg != "" {
		payload["message"] = msg
	}
	s.finishTaskWith(w, r, "task.completed", payload,
		func(tx *sql.Tx, now time.Time, taskID string, eventID int64) error {
			if err := store.ManualTransition(tx, now, taskID, "completed", eventID); err != nil {
				return err
			}
			if msg == "" {
				return nil
			}
			return store.LogChange(tx, "task", taskID, eventID,
				map[string]string{"field": "message", "new": msg})
		})
}

// reopenTask handles POST /api/v1/tasks/{id}/reopen: any delivered state
// (merged, deployed_dev, deployed_prod, released), completed or abandoned -> ready
// (422 from any other state), closing any active lease in the same
// transaction as a belt-and-suspenders measure (such tasks should not hold
// one). The from-state is read inside the transaction so a concurrent
// change cannot be raced. Reopen always lands on ready, never
// in_progress, so re-entry always goes through a fresh claim; "ready" is
// deliberately not read off the state machine here, since ready is also the
// target of unrelated transitions (draft's publish, in_progress's
// release/expiry) that must not be reachable through this endpoint.
//
// Reopening also clears the task's commit attribution, in the same
// transaction: the prior delivery no longer counts, and leaving it in place
// would let the next webhook resolve the task straight back to its former
// delivered state (see store.ClearTaskCommits).
func (s *server) reopenTask(w http.ResponseWriter, r *http.Request) {
	s.finishTask(w, r, "task.reopened",
		func(tx *sql.Tx, now time.Time, taskID string, eventID int64) error {
			cur, err := store.LockTaskState(tx, taskID)
			if err != nil {
				return err
			}
			if !reopenableStates[cur] {
				return fmt.Errorf("task %s is in state %s, not reopenable: %w",
					taskID, cur, store.ErrBadTransition)
			}
			if err := store.Transition(tx, now, taskID, cur, "ready", eventID); err != nil {
				return err
			}
			return store.ClearTaskCommits(tx, taskID)
		})
}

// lifecycleRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var lifecycleRouteDocs = map[string]routeDoc{
	"POST /api/v1/tasks/claim-next": {
		summary:   "Claim the top-ranked ready task",
		request:   model.ClaimNextInput{},
		responses: map[int]any{http.StatusOK: model.ClaimNextResponse{}},
	},
	"POST /api/v1/tasks/{id}/claim": {
		summary: "Claim a task by id",
		request: model.ClaimInput{},
		responses: map[int]any{
			http.StatusOK:       model.ClaimResponse{},
			http.StatusConflict: model.ClaimConflictResponse{},
		},
	},
	"POST /api/v1/tasks/{id}/renew": {
		summary:   "Renew the caller's lease on a task",
		request:   model.RenewInput{},
		responses: map[int]any{http.StatusOK: model.Lease{}},
	},
	"POST /api/v1/tasks/{id}/release": {
		summary:   "Release the caller's lease on a task",
		responses: map[int]any{http.StatusNoContent: nil},
	},
	"POST /api/v1/tasks/{id}/state": {
		summary:   "Move a task to one of its manually settable states",
		request:   model.SetTaskStateInput{},
		responses: map[int]any{http.StatusOK: model.SetTaskStateResult{}},
	},
	"POST /api/v1/tasks/{id}/abandon": {
		summary:   "Abandon a task",
		responses: map[int]any{http.StatusOK: model.Task{}},
	},
	"POST /api/v1/tasks/{id}/complete": {
		summary:   "Complete a task whose outcome is not code",
		request:   model.CompleteTaskInput{},
		responses: map[int]any{http.StatusOK: model.Task{}},
	},
	"POST /api/v1/tasks/{id}/reopen": {
		summary:   "Reopen a delivered, completed or abandoned task back to ready",
		responses: map[int]any{http.StatusOK: model.Task{}},
	},
}
