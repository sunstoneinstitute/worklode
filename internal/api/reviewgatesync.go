// The search for lost deliveries (WL-REQ-1777). GitHub sends a webhook once. Where
// a status is required, a pull request Worklode never heard of, or a push to one,
// would wait for it for ever, so the open pull requests of every gated repository
// are read from GitHub now and then and stored the way the webhook stores them.

package api

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/githubauth"
	"github.com/sunstoneinstitute/worklode/internal/hooks"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

const (
	// reviewSyncEvery is how often the gated repositories are read.
	reviewSyncEvery = 3 * time.Minute
	// reviewSyncTimeout bounds the read of one repository.
	reviewSyncTimeout = time.Minute
)

// syncGatedRepos reads every gated repository once. A repository that cannot be
// read does not hold back the others.
func (s *server) syncGatedRepos(ctx context.Context) {
	repos, err := s.st.GatedRepos(ctx)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			s.log.Error("review gate sync: list repos", "err", err)
		}
		return
	}
	for _, repo := range repos {
		if ctx.Err() != nil {
			return
		}
		repaired, err := s.syncRepo(ctx, repo)
		if repaired > 0 {
			s.kickReviewGate()
		}
		switch {
		case errors.Is(err, context.Canceled):
		case err != nil:
			s.reviewMetrics.GateSync("error")
			s.log.Warn("review gate sync: repo not read", "repo", repo, "err", err)
		default:
			s.reviewMetrics.GateSync("ok")
		}
	}
}

// syncRepo stores what GitHub has and Worklode does not for the open pull requests
// and the merge queue entries of repo, and returns how many of them differed.
func (s *server) syncRepo(ctx context.Context, repo string) (repaired int, err error) {
	ctx, cancel := context.WithTimeout(ctx, reviewSyncTimeout)
	defer cancel()
	// Read what is stored first: whatever opens in between is in neither list, or
	// in GitHub's alone.
	numbers, err := s.st.OpenPRNumbers(ctx, repo)
	if err != nil {
		return 0, err
	}
	rc, err := s.appAuth.NewRepoClient(ctx, repo)
	if err != nil {
		return 0, err
	}
	s.observeGitHubCall("review_sync")
	open, err := rc.OpenPRs(ctx)
	if err != nil {
		return 0, err
	}
	var errs []error
	sync := func(pr *githubauth.PRFacts, err error) {
		changed := false
		if err == nil {
			changed, err = s.syncPull(ctx, repo, pr)
		}
		if changed {
			repaired++
		}
		errs = append(errs, err)
	}
	for _, pr := range open {
		numbers = slices.DeleteFunc(numbers, func(n int64) bool { return n == pr.Number })
		sync(pr, nil)
	}
	for _, n := range numbers {
		s.observeGitHubCall("review_pull")
		sync(rc.PR(ctx, n))
	}

	s.observeGitHubCall("review_queue")
	refs, err := rc.QueueRefs(ctx)
	if err != nil {
		return repaired, errors.Join(append(errs, err)...)
	}
	if len(refs) == 0 {
		return repaired, errors.Join(errs...)
	}
	known, err := s.st.QueueEntryCommits(ctx, repo)
	if err != nil {
		return repaired, errors.Join(append(errs, err)...)
	}
	for _, ref := range refs {
		if slices.Contains(known, ref.SHA) {
			continue
		}
		repaired++
		errs = append(errs, s.observeLost(ctx, repo, "merge_group", "checks_requested", map[string]any{
			"head_ref": ref.Ref, "head_sha": ref.SHA, "base_sha": ref.Ref[strings.LastIndex(ref.Ref, "-")+1:],
		}))
	}
	return repaired, errors.Join(errs...)
}

// syncPull stores live, a pull request of repo as GitHub has it, when Worklode has
// it otherwise, and reports whether it did.
func (s *server) syncPull(ctx context.Context, repo string, live *githubauth.PRFacts) (changed bool, err error) {
	stored, err := s.st.GetPR(ctx, repo, live.Number)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return false, err
	}
	action := changedPull(stored, live)
	if action == "" {
		return false, nil
	}
	return true, s.observeLost(ctx, repo, "pull_request", action, live.Raw)
}

// observeLost applies one thing read from GitHub as the delivery that was lost.
func (s *server) observeLost(ctx context.Context, repo, event, action string, object any) error {
	id, err := randomExternalID()
	if err != nil {
		return err
	}
	if err := hooks.Observe(ctx, s.st, s.log, s.hookMetrics, id, repo, event, action, object); err != nil {
		return err
	}
	s.reviewMetrics.GateSync("repaired")
	s.log.Info("review gate sync: stored what no delivery brought", "repo", repo, "event", event, "action", action)
	return nil
}
