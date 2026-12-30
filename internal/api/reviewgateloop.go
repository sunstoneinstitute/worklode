// The review gate loop (WL-REQ-1777): it keeps one open review for each change in
// a repository whose project has the gate on, puts the gate's answer on every
// commit GitHub could merge, and lands what is approved. Like the merge status, it
// compares what should be with what was done last, so a change needs no hook of its
// own and a failed call is tried again.

package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/githubauth"
	"github.com/sunstoneinstitute/worklode/internal/review"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

const (
	// reviewStatusContext is the name a ruleset requires.
	reviewStatusContext = "worklode/review"
	// reviewGateEvery is how often the loop looks without being asked to.
	reviewGateEvery = 10 * time.Second
	// reviewGateSoon is when it looks again after a pass that left work, or that
	// another server's pass kept it from.
	reviewGateSoon = time.Second
	// reviewGateTimeout bounds one pass, so an unresponsive GitHub delays the
	// next pass and does not stop the loop.
	reviewGateTimeout = 2 * time.Minute
	// reviewGateMaxPosts and reviewGateMaxLandings bound one pass. The next one
	// takes the rest.
	reviewGateMaxPosts    = 50
	reviewGateMaxLandings = 10
	// reviewGateMaxDelay is the longest wait between tries after failures. It is
	// short because a rejection can be among what waits.
	reviewGateMaxDelay = 2 * time.Minute
)

// reviewGateLoop does the passes. One goroutine uses it.
type reviewGateLoop struct {
	s     *server
	every time.Duration
	// retries is keyed by repo, by repo@sha for a commit, and by what
	// landingKey says for a landing to take back.
	retries map[string]mergeStatusRetry
	// clients are this pass's, by repo.
	clients map[string]*githubauth.RepoClient
}

func newReviewGateLoop(s *server, every time.Duration) *reviewGateLoop {
	return &reviewGateLoop{s: s, every: every, retries: map[string]mergeStatusRetry{}}
}

// run does a pass on start, on every tick and on every kick, until ctx is done.
func (l *reviewGateLoop) run(ctx context.Context) {
	t := time.NewTicker(l.every)
	defer t.Stop()
	for {
		var soon <-chan time.Time
		if l.pass(ctx) {
			soon = time.After(min(reviewGateSoon, l.every))
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-l.s.reviewGateKick:
		case <-soon:
		}
	}
}

// pass runs one pass, unless another server is running one, and reports whether
// there is more to do. Reviews come first, because the gate reads them. Statuses
// come before landings, because GitHub lands nothing without them.
func (l *reviewGateLoop) pass(ctx context.Context) (more bool) {
	ctx, cancel := context.WithTimeout(ctx, reviewGateTimeout)
	defer cancel()
	unlock, ok, err := l.s.st.LockReviewGate(ctx)
	if err != nil {
		l.logErr("lock", err)
		return false
	}
	if !ok {
		return true
	}
	defer unlock()
	l.clients = map[string]*githubauth.RepoClient{}
	l.reviews(ctx)
	more = l.statuses(ctx)
	return l.landings(ctx) || more
}

func (l *reviewGateLoop) logErr(doing string, err error, args ...any) {
	if !errors.Is(err, context.Canceled) {
		l.s.log.Error("review gate: "+doing, append(args, "err", err)...)
	}
}

// client returns this pass's client for repo.
func (l *reviewGateLoop) client(ctx context.Context, repo string) (*githubauth.RepoClient, error) {
	if rc := l.clients[repo]; rc != nil {
		return rc, nil
	}
	rc, err := l.s.appAuth.NewRepoClient(ctx, repo)
	if err == nil {
		l.clients[repo] = rc
	}
	return rc, err
}

func (l *reviewGateLoop) waiting(key string) bool { return l.s.st.Now().Before(l.retries[key].at) }

// delay is how long to wait after the given number of failures in a row.
func (l *reviewGateLoop) delay(failures int, most time.Duration) time.Duration {
	return min(l.every<<min(failures, 10), most)
}

// failed schedules the next try of key, doubling the wait each time.
func (l *reviewGateLoop) failed(key, doing string, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	r := l.retries[key]
	delay := l.delay(r.failures, reviewGateMaxDelay)
	l.retries[key] = mergeStatusRetry{failures: r.failures + 1, at: l.s.st.Now().Add(delay)}
	l.s.log.Warn("review gate: "+doing, "on", key, "retry_in", delay, "err", err)
}

// recordGateEvent records something the loop did, on the task when there is one.
func (s *server) recordGateEvent(ctx context.Context, eventType, task string, payload map[string]any,
	apply func(tx *sql.Tx, eventID int64) error) error {
	payload["actor"] = store.GateActorID
	if task == "" {
		return s.recordEvent(ctx, "system", eventType, payload, apply)
	}
	return s.recordTaskEvent(ctx, "system", eventType, task, payload, apply)
}

// reviews opens the reviews that are missing, brings the others up to their
// change, and closes those that are over.
func (l *reviewGateLoop) reviews(ctx context.Context) {
	work, err := l.s.st.GateReviewWork(ctx)
	if err != nil {
		l.logErr("read reviews", err)
		return
	}
	for _, w := range work {
		now := l.s.st.Now()
		var action, eventType, task string
		payload := map[string]any{}
		var apply func(tx *sql.Tx, eventID int64) error
		switch {
		case w.Open != nil:
			action, eventType, task = "opened", "review.opened", w.Open.Task
			if task == "" {
				payload["repo"], payload["number"] = w.Open.PR.Repo, w.Open.PR.Number
			}
			apply = func(tx *sql.Tx, eventID int64) error { return store.OpenGateReview(tx, now, w.Open, eventID) }
		case w.Refresh != nil:
			action, eventType, task = "refreshed", "review.refreshed", w.Refresh.Task
			payload["review"] = w.Refresh.Review.ID
			apply = func(tx *sql.Tx, _ int64) error { return store.RefreshGateReview(tx, w.Refresh.Review.ID) }
		case w.Adopt != nil:
			action, eventType = "adopted", "review.adopted"
			payload["review"] = w.Adopt.ID
			apply = func(tx *sql.Tx, eventID int64) error { return store.AdoptGateReview(tx, now, w.Adopt.ID, eventID) }
		case w.Close != nil:
			action, eventType, task = "closed", "review.closed", w.Close.Task
			payload["review"] = w.Close.ID
			apply = func(tx *sql.Tx, eventID int64) error {
				return store.CloseReview(tx, now, w.Close.ID, "finished", eventID)
			}
		}
		switch err := l.s.recordGateEvent(ctx, eventType, task, payload, apply); {
		case errors.Is(err, store.ErrReviewOpen): // somebody was faster
		case err != nil:
			l.s.reviewMetrics.GateReview("error")
			l.logErr(eventType, err, "task", task)
		default:
			l.s.reviewMetrics.GateReview(action)
		}
	}
}

// statuses posts the statuses that are due, those that hold a merge first. A
// failure to reach a repo costs one attempt for the whole repo, and a commit GitHub
// refuses leaves the repo's other commits alone.
func (l *reviewGateLoop) statuses(ctx context.Context) (more bool) {
	due, counts, err := l.s.st.DueGateStatuses(ctx)
	if err != nil {
		l.logErr("read due statuses", err)
		return false
	}
	l.s.reviewMetrics.SetGateChanges(counts)
	posts := 0
	for _, g := range due {
		commit := g.Repo + "@" + g.SHA
		if l.waiting(g.Repo) || l.waiting(commit) {
			continue
		}
		if posts++; posts > reviewGateMaxPosts || ctx.Err() != nil {
			return true
		}
		outcome := g.State
		var unsure error
		if g.State == "success" && (len(g.Stands) > 0 || g.On != "") {
			var why string
			if why, unsure = l.hold(ctx, g); why != "" {
				g.State, g.Description, outcome = "pending", review.StatusDescription(why), "held"
			}
		}
		if g.State != g.Shown || g.Description != g.ShownDescription {
			if !l.postStatus(ctx, g, outcome) {
				continue
			}
		}
		if unsure != nil {
			l.failed(commit, "approval not confirmed", unsure)
		}
	}
	return false
}

// postStatus puts g on GitHub and reports whether GitHub took it.
func (l *reviewGateLoop) postStatus(ctx context.Context, g store.GateStatus, outcome string) bool {
	commit := g.Repo + "@" + g.SHA
	rc, err := l.client(ctx, g.Repo)
	if err != nil {
		l.s.reviewMetrics.StatusPost("error")
		l.failed(g.Repo, "no access to the repository", err)
		return false
	}
	if err := l.s.st.ForgetGateStatus(ctx, g); err != nil {
		l.logErr("forget status", err)
		return false
	}
	l.s.observeGitHubCall("review_status")
	if err := rc.PostStatus(ctx, g.SHA, githubauth.CommitStatus{
		State: g.State, Context: reviewStatusContext, Description: g.Description}); err != nil {
		key := g.Repo
		var refused *githubauth.GitHubError
		if errors.As(err, &refused) && refused.Status == http.StatusUnprocessableEntity {
			key = commit
		}
		l.s.reviewMetrics.StatusPost("error")
		l.failed(key, "post failed", err)
		return false
	}
	l.s.reviewMetrics.StatusPost(outcome)
	delete(l.retries, g.Repo)
	delete(l.retries, commit)
	if err := l.s.st.RecordGateStatus(ctx, g); err != nil {
		l.logErr("record status", err)
	}
	return true
}

// errGateMoved keeps a commit whose facts keep moving from being asked about in
// every pass.
var errGateMoved = errors.New("GitHub has the change otherwise")

// hold says why a success must not go out after all, or "" when it may. A
// delivery can be late or lost, so GitHub is asked for every pull request the
// approval rests on, for others at the same commit, and for what a merge queue
// entry is built on. Whatever differs is stored, so the next pass judges it. The
// store is asked last, as close to the post as it gets. err is set when asking
// again at once is no use.
func (l *reviewGateLoop) hold(ctx context.Context, g store.GateStatus) (why string, err error) {
	const unread = "Approved, but GitHub could not be asked whether that still holds"
	moved := false
	branches := []string{}
	for i, h := range g.Stands {
		if slices.Contains(g.Stands[:i], h) {
			continue
		}
		if h.Repo == g.Repo && !slices.Contains(branches, h.BaseRef) {
			branches = append(branches, h.BaseRef)
		}
		rc, err := l.client(ctx, h.Repo)
		if err != nil {
			return unread, err
		}
		l.s.observeGitHubCall("review_pull")
		pr, err := rc.PR(ctx, h.Number)
		if err != nil {
			return unread, err
		}
		changed, err := l.s.syncPull(ctx, h.Repo, pr)
		if err != nil {
			return unread, err
		}
		moved = moved || changed
	}
	rc, err := l.client(ctx, g.Repo)
	if err != nil {
		return unread, err
	}
	l.s.observeGitHubCall("review_pulls_at")
	others, err := rc.OpenPRsAt(ctx, g.SHA)
	if err != nil {
		return unread, err
	}
	for _, pr := range others {
		changed, err := l.s.syncPull(ctx, g.Repo, pr)
		if err != nil {
			return unread, err
		}
		moved = moved || changed
	}
	if g.On != "" {
		landed := false
		if len(branches) == 0 {
			branch, err := rc.DefaultBranch(ctx)
			if err != nil {
				return unread, err
			}
			branches = append(branches, branch)
		}
		for _, b := range branches {
			l.s.observeGitHubCall("review_queue_base")
			on, _, err := rc.CommitOnBranch(ctx, b, g.On)
			if err != nil {
				return unread, err
			}
			landed = landed || on
		}
		if !landed {
			return "Approved. Waits for what is ahead in the merge queue", nil
		}
	}
	if !moved {
		still, err := l.s.st.StillApproved(ctx, g.Stands)
		if err != nil {
			return "Approved, but Worklode could not check whether that still holds", err
		}
		moved = !still
	}
	if moved {
		l.s.kickReviewGate()
		return "Changed while its status was on the way", errGateMoved
	}
	return "", nil
}

// changedPull compares what GitHub has for a pull request with what Worklode has
// stored, and names the delivery that would have brought the difference, or "".
func changedPull(stored *store.PullRequest, live *githubauth.PRFacts) string {
	switch {
	case stored == nil && live.State == "open":
		return "opened"
	case stored == nil:
		return ""
	case live.State != "open" && stored.State == "open":
		return "closed"
	case live.State != "open":
		return ""
	case stored.State != "open":
		return "reopened"
	case stored.Draft && !live.Draft:
		return "ready_for_review"
	case stored.HeadSHA != live.HeadSHA():
		return "synchronize"
	case !stored.Draft && live.Draft:
		return "converted_to_draft"
	case stored.BaseRef != live.Base.Ref:
		return "edited"
	}
	return ""
}
