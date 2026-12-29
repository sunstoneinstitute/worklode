// The merge status (WL-REQ-1901, Deploy order): a commit status that is pending
// while a deployDependsOn edge holds the merge. The loop compares what each
// commit should say with what was last posted, so a change needs no hook of its
// own and a failed post is tried again.

package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/githubauth"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

const (
	// mergeStatusContext is the name a ruleset requires.
	mergeStatusContext = "worklode/deploy-order"
	// mergeStatusEvery is how often the loop looks for statuses to post.
	mergeStatusEvery = 10 * time.Second
	// mergeStatusTimeout bounds one pass, so an unresponsive GitHub delays the
	// next pass and does not stop the loop.
	mergeStatusTimeout = 2 * time.Minute
	// mergeStatusMaxPosts is the most statuses one pass posts. The next pass
	// takes the rest.
	mergeStatusMaxPosts = 50
	// mergeStatusMaxDelay is the longest wait between tries after failures.
	mergeStatusMaxDelay = 10 * time.Minute
)

// mergeStatusRetry is when to try again after failures in a row.
type mergeStatusRetry struct {
	failures int
	at       time.Time
}

// mergeStatusPoster posts the statuses that are due. One goroutine uses it.
type mergeStatusPoster struct {
	s *server
	// retries is keyed by repo, and by repo@sha for a commit GitHub refuses.
	retries map[string]mergeStatusRetry
}

// post runs one pass, unless another server is running one. A failure to reach a repo costs one attempt for the whole
// repo, and a commit GitHub refuses leaves the repo's other commits alone.
func (p *mergeStatusPoster) post(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, mergeStatusTimeout)
	defer cancel()
	unlock, ok, err := p.s.st.LockMergeStatuses(ctx)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			p.s.log.Error("merge status: lock", "err", err)
		}
		return
	}
	if !ok {
		return
	}
	defer unlock()
	due, err := p.s.st.DueMergeStatuses(ctx)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			p.s.log.Error("merge status: read due statuses", "err", err)
		}
		return
	}
	clients := map[string]*githubauth.RepoClient{}
	posts := 0
	for _, m := range due {
		commit := m.Repo + "@" + m.SHA
		if p.waiting(m.Repo) || p.waiting(commit) {
			continue
		}
		if posts++; posts > mergeStatusMaxPosts || ctx.Err() != nil {
			return
		}
		rc := clients[m.Repo]
		if rc == nil {
			if rc, err = p.s.appAuth.NewRepoClient(ctx, m.Repo); err != nil {
				p.failed(m, m.Repo, err)
				continue
			}
			clients[m.Repo] = rc
		}
		if err := p.s.st.ForgetMergeStatus(ctx, m); err != nil {
			p.s.log.Error("merge status: forget", "repo", m.Repo, "sha", m.SHA, "err", err)
			return
		}
		p.s.observeGitHubCall("commit_status")
		st := commitStatus(m)
		if err := rc.PostStatus(ctx, m.SHA, st); err != nil {
			key := m.Repo
			var refused *githubauth.GitHubError
			if errors.As(err, &refused) && refused.Status == http.StatusUnprocessableEntity {
				key = commit
			}
			p.failed(m, key, err)
			continue
		}
		p.s.observeMergeStatus(st.State)
		delete(p.retries, m.Repo)
		delete(p.retries, commit)
		if err := p.s.st.RecordMergeStatus(ctx, m); err != nil {
			p.s.log.Error("merge status: record", "repo", m.Repo, "sha", m.SHA, "err", err)
		}
	}
}

func (p *mergeStatusPoster) waiting(key string) bool {
	return p.s.st.Now().Before(p.retries[key].at)
}

// failed schedules the next try of key, doubling the wait each time.
func (p *mergeStatusPoster) failed(m store.MergeStatus, key string, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	p.s.observeMergeStatus("error")
	r := p.retries[key]
	delay := min(mergeStatusEvery<<min(r.failures, 10), mergeStatusMaxDelay)
	p.retries[key] = mergeStatusRetry{failures: r.failures + 1, at: p.s.st.Now().Add(delay)}
	p.s.log.Warn("merge status: post failed", "repo", m.Repo, "sha", m.SHA, "retry_in", delay, "err", err)
}

// commitStatus renders m for GitHub, within its 140-character description.
func commitStatus(m store.MergeStatus) githubauth.CommitStatus {
	st := githubauth.CommitStatus{State: "success", Context: mergeStatusContext, Description: "No task to wait for"}
	if m.WaitsFor != "" {
		st.State, st.Description = "pending", "Waits for "+m.WaitsFor
		if len(st.Description) > 140 {
			st.Description = st.Description[:137] + "..."
		}
	}
	return st
}
