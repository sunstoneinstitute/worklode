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
	began := s.st.Now()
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
		if err == nil && !changed && pr.State == "open" {
			changed, err = s.syncLanding(ctx, rc, repo, pr, began)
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
	found, err := s.syncReviews(ctx, rc, repo)
	repaired += found
	errs = append(errs, err)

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

// syncReviews stores what people said on GitHub of the runs' open pull requests of repo
// and no delivery brought: it can hold them. It asks GitHub who of those that want
// changes may write to the repository, which no delivery says.
func (s *server) syncReviews(ctx context.Context, rc *githubauth.RepoClient, repo string) (repaired int, err error) {
	numbers, err := s.st.RunPullNumbers(ctx, repo)
	if err != nil {
		return 0, err
	}
	var errs []error
	for _, n := range numbers {
		known, err := s.st.ReviewsForPR(ctx, repo, n)
		if err != nil {
			return repaired, err
		}
		s.observeGitHubCall("review_list")
		live, err := rc.Reviews(ctx, n)
		errs = append(errs, err)
		last := map[string]githubauth.PRReview{} // of each person, as only that one counts
		for _, r := range live {
			if r.State = strings.ToLower(r.State); r.State != "commented" && r.State != "pending" {
				last[r.User.Login] = r
			}
		}
		for login, r := range last {
			if slices.ContainsFunc(known, func(k store.Review) bool {
				return k.Reviewer == login && k.SubmittedAt.Equal(r.SubmittedAt) && k.State == r.State
			}) {
				continue
			}
			action := "submitted"
			if r.State == "dismissed" {
				action = r.State
			}
			repaired++
			errs = append(errs, s.observeLost(ctx, repo, "pull_request_review", action,
				map[string]any{"review": r, "pull_request": map[string]any{"number": n}}))
		}
		people, err := s.st.UnknownReviewers(ctx, repo, n)
		errs = append(errs, err)
		for _, login := range people {
			s.observeGitHubCall("review_writer")
			may, err := rc.MayWrite(ctx, login)
			if err == nil {
				err = s.st.SetReviewer(ctx, repo, login, may)
			}
			errs = append(errs, err)
		}
	}
	return repaired, errors.Join(errs...)
}

// syncLanding is syncPull for what became of a landing: whether open pull request
// live, read after began, still waits for GitHub to merge it. It asks about the merge
// queue only for one that should be in it.
func (s *server) syncLanding(ctx context.Context, rc *githubauth.RepoClient, repo string, live *githubauth.PRFacts, began time.Time) (changed bool, err error) {
	asked, err := s.st.LandingAsked(ctx, repo, live.Number, live.HeadSHA(), began)
	if err != nil {
		return false, err
	}
	action := ""
	if live.AutoMergeArmed() {
		if asked.Dropped != "" {
			action = "auto_merge_enabled"
		}
	} else if asked.Op != "" || asked.Queued {
		s.observeGitHubCall("review_queue_entry")
		queued, err := s.appAuth.InMergeQueue(ctx, repo, live.NodeID)
		switch {
		case err != nil:
			return false, err
		case queued && asked.Dropped != "":
			action = "enqueued"
		case queued, asked.Dropped != "" && !asked.Queued:
			return false, nil
		case !asked.Queued && asked.Dropped == "" && asked.Op == "auto_merge":
			action = "auto_merge_disabled"
		default:
			action = "dequeued"
		}
		if !queued {
			// It may have left the queue because it merged since it was listed.
			s.observeGitHubCall("review_pull")
			if live, err = rc.PR(ctx, live.Number); err != nil {
				return false, err
			}
			if changed, err := s.syncPull(ctx, repo, live); changed || err != nil || live.State != "open" || live.AutoMergeArmed() {
				return changed, err
			}
		}
	}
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
