// Landing what the review gate approved (WL-REQ-1777). Every call to GitHub names
// the approved head, so a push that arrives first makes GitHub refuse it.

package api

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/githubauth"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// reviewLandingMaxDelay is the longest wait before a pull request that could not
// land is looked at again, for example because its checks are still running.
const reviewLandingMaxDelay = 10 * time.Minute

// landings takes back the landings whose approval is gone, then lands the approved
// pull requests.
func (l *reviewGateLoop) landings(ctx context.Context) (more bool) {
	land, undo, err := l.s.st.DueGateLandings(ctx)
	if err != nil {
		l.logErr("read landings", err)
		return false
	}
	for _, d := range undo {
		l.undo(ctx, d)
	}
	done := 0
	for _, d := range land {
		if l.waiting(d.Repo) {
			continue
		}
		if done++; done > reviewGateMaxLandings || ctx.Err() != nil {
			return true
		}
		l.land(ctx, d)
	}
	return false
}

// land asks GitHub to land one approved pull request, by the way its branch takes.
// A pull request that cannot land yet is left for later without a call.
func (l *reviewGateLoop) land(ctx context.Context, d store.GateLanding) {
	settle := func(op, outcome, message string) {
		var next *time.Time
		if outcome != "ok" {
			at := l.s.st.Now().Add(l.delay(d.Failures, reviewLandingMaxDelay))
			next = &at
		}
		stored := outcome
		if outcome == "waiting" {
			stored = "refused"
		}
		l.s.reviewMetrics.Landing(op, outcome)
		// The call may have used up ctx, and its answer still counts.
		if err := l.s.st.SettleLanding(context.WithoutCancel(ctx), d, op, stored, message, next); err != nil {
			l.logErr("record landing", err, "repo", d.Repo, "number", d.Number)
		}
	}
	rc, err := l.client(ctx, d.Repo)
	if err != nil {
		settle(d.Op, "error", err.Error())
		return
	}
	l.s.observeGitHubCall("review_pull")
	pr, err := rc.PR(ctx, d.Number)
	if err != nil {
		settle(d.Op, "error", err.Error())
		return
	}
	if changed, err := l.s.syncPull(ctx, d.Repo, pr); changed || err != nil {
		if err != nil {
			l.logErr("store pull request", err, "repo", d.Repo, "number", d.Number)
		}
		l.s.kickReviewGate()
		return
	}
	if d.Unsure {
		// Until GitHub says that it did not do it, the row stays one to take back.
		switch did, err := l.took(ctx, d, pr); {
		case err != nil:
			settle(d.Op, "error", githubMessage(err))
			return
		case did:
			settle(d.Op, "ok", "")
			return
		}
	}
	op, method, wait, err := l.landingWay(ctx, d, pr)
	if err != nil {
		settle(op, "error", githubMessage(err))
		return
	}
	if wait != "" {
		settle(op, "waiting", wait)
		return
	}
	payload := func() map[string]any {
		return map[string]any{"repo": d.Repo, "number": d.Number, "op": op, "head_sha": d.HeadSHA}
	}
	// The request is in the event log before the call leaves (WL-REQ-1338), and
	// storing it is the last look at the gate.
	err = l.s.recordGateEvent(ctx, "pr.merge_requested", d.Task, payload(), func(tx *sql.Tx, _ int64) error {
		return store.RequestLanding(tx, l.s.st.Now(), d, op)
	})
	if errors.Is(err, store.ErrRunHolds) {
		l.s.reviewMetrics.Landing(op, "held")
		return
	}
	if errors.Is(err, store.ErrNotApproved) {
		return
	}
	if err != nil {
		l.logErr("record landing", err, "repo", d.Repo, "number", d.Number)
		return
	}
	switch op {
	case "merge":
		l.s.observeGitHubCall("merge_pr")
		err = l.s.appAuth.MergePR(ctx, d.Repo, d.Number, method, d.HeadSHA)
	case "enqueue":
		l.s.observeGitHubCall("enqueue_pr")
		err = l.s.appAuth.EnqueuePR(ctx, d.Repo, pr.NodeID, d.HeadSHA)
	case "auto_merge":
		l.s.observeGitHubCall("auto_merge_pr")
		err = l.s.appAuth.EnableAutoMerge(ctx, d.Repo, pr.NodeID, d.HeadSHA, method)
	}
	outcome, message := "ok", ""
	if err != nil {
		outcome, message = "error", githubMessage(err)
		var refused *githubauth.GitHubError
		if errors.As(err, &refused) && refused.Status < http.StatusInternalServerError {
			outcome = "refused"
		}
		l.s.log.Warn("review gate: not landed", "repo", d.Repo, "number", d.Number, "op", op, "err", err)
	}
	if outcome == "refused" && op != "merge" {
		// GraphQL has one kind of error for "already queued", for a failure half way
		// and for a real refusal.
		l.s.observeGitHubCall("review_pull")
		did := false
		if pr, err = rc.PR(ctx, d.Number); err == nil {
			did, err = l.took(ctx, d, pr)
		}
		if err != nil {
			outcome = "error"
		} else if did {
			outcome, message = "ok", ""
		}
	}
	settle(op, outcome, message)
	result := payload()
	result["outcome"], result["message"] = outcome, message
	if err := l.s.recordGateEvent(context.WithoutCancel(ctx), "pr.merge_result", d.Task, result, nil); err != nil {
		l.logErr("record landing result", err, "repo", d.Repo, "number", d.Number)
	}
}

// took asks GitHub whether pull request pr is armed, or in the merge queue at the head
// d is for, whoever did it. A push leaves the queue, and auto-merge stays on.
func (l *reviewGateLoop) took(ctx context.Context, d store.GateLanding, pr *githubauth.PRFacts) (bool, error) {
	if armed := pr.State == "open" && pr.AutoMergeArmed(); armed || pr.State != "open" || pr.HeadSHA() != d.HeadSHA {
		return armed, nil
	}
	l.s.observeGitHubCall("review_queue_entry")
	return l.s.appAuth.InMergeQueue(ctx, d.Repo, pr.NodeID)
}

// landingWay decides how pr lands: into the merge queue where its branch has one,
// else merged. While GitHub waits for checks it is left for GitHub to merge, but
// only where the branch requires the review status: an armed pull request stays
// armed after a push, and nothing else would stop the new commits. wait says why it
// cannot land yet.
func (l *reviewGateLoop) landingWay(ctx context.Context, d store.GateLanding, pr *githubauth.PRFacts) (op, method, wait string, err error) {
	op = "merge"
	if main := pr.Base.Repo.DefaultBranch; pr.Base.Ref != main {
		return op, "", fmt.Sprintf("It merges into %s. Worklode lands on %s alone", pr.Base.Ref, main), nil
	}
	if pr.AutoMergeArmed() {
		return op, "", "GitHub merges it when its checks pass", nil
	}
	l.s.observeGitHubCall("branch_rules")
	rules, err := l.s.appAuth.ProtectionOf(ctx, d.Repo, pr.Base.Ref)
	if err != nil {
		return op, "", "", err
	}
	if rules.MergeQueue {
		op = "enqueue"
	}
	checked := slices.ContainsFunc(rules.RequiredStatuses, func(c string) bool { return !strings.HasPrefix(c, "worklode/") })
	switch pr.MergeableState {
	case "clean", "has_hooks":
	case "unstable": // a check that is not required has not passed
		if op == "merge" && !checked {
			return op, "", "Not every check has passed", nil
		}
	case "blocked", "behind":
		if !slices.Contains(rules.RequiredStatuses, reviewStatusContext) {
			return op, "", "GitHub does not let it merge yet", nil
		}
		op = "auto_merge"
	case "dirty":
		return op, "", "It has merge conflicts", nil
	default:
		return op, "", "GitHub has not worked out yet whether it can merge", nil
	}
	if !rules.MergeQueue { // the queue has a method of its own
		l.s.observeGitHubCall("merge_method")
		method, err = l.s.appAuth.MergeMethod(ctx, d.Repo)
	}
	return op, method, "", err
}

// undo takes back a landing Worklode asked for whose approval is gone: a rejection,
// a push, or the gate no longer enforced. The status stops the merge where it is
// required. This stops it elsewhere too. Only GitHub saying that the pull request is
// neither armed nor queued counts as nothing to take back. An error of any kind is
// tried again.
func (l *reviewGateLoop) undo(ctx context.Context, d store.GateLanding) {
	key := fmt.Sprintf("landing of %s#%d@%s", d.Repo, d.Number, d.HeadSHA)
	if l.waiting(d.Repo) || l.waiting(key) {
		return
	}
	failed := func(err error) {
		l.s.reviewMetrics.Landing("cancel", "error")
		l.failed(key, "landing not taken back", err)
	}
	rc, err := l.client(ctx, d.Repo)
	if err != nil {
		failed(err)
		return
	}
	l.s.observeGitHubCall("review_pull")
	pr, err := rc.PR(ctx, d.Number)
	if err != nil {
		failed(err)
		return
	}
	message := ""
	switch {
	case pr.State != "open": // the sync stores it
		message = "It is closed"
	case pr.AutoMergeArmed():
		l.s.observeGitHubCall("auto_merge_pr")
		err = l.s.appAuth.DisableAutoMerge(ctx, d.Repo, pr.NodeID)
	case pr.HeadSHA() != d.HeadSHA:
		message = "A push took it out of the merge queue"
	default:
		l.s.observeGitHubCall("review_queue_entry")
		var queued bool
		if queued, err = l.s.appAuth.InMergeQueue(ctx, d.Repo, pr.NodeID); err == nil && !queued {
			message = "It was no longer in the merge queue"
		} else if err == nil {
			l.s.observeGitHubCall("dequeue_pr")
			err = l.s.appAuth.DequeuePR(ctx, d.Repo, pr.NodeID)
		}
	}
	if err != nil {
		failed(err)
		return
	}
	delete(l.retries, key)
	l.s.reviewMetrics.Landing("cancel", "ok")
	if err := l.s.st.SettleLanding(ctx, d, d.Op, "cancelled", message, nil); err != nil {
		l.logErr("record landing", err, "repo", d.Repo, "number", d.Number)
		return
	}
	if err := l.s.recordGateEvent(ctx, "pr.merge_cancelled", d.Task, map[string]any{
		"repo": d.Repo, "number": d.Number, "op": d.Op, "head_sha": d.HeadSHA, "outcome": "ok", "message": message,
	}, nil); err != nil {
		l.logErr("record landing taken back", err, "repo", d.Repo, "number", d.Number)
	}
}
