package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/sunstoneinstitute/worklode/internal/githubauth"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// The reads of a change review that need its repository: the diff and an
// anchored file's blob. They come from GitHub, so a reviewer without a checkout
// can read the change and anchor a thread to it (WL-REQ-1862, WL-REQ-1317). With
// repo and number they are of one of the review's pull requests, at the head
// Worklode has for it. Without, they are of the review's base_ref, in the
// repository of the task's pull request.

// changeRead is one commit to read, and the branch its pull request merges into,
// "" for the repository's default branch.
type changeRead struct {
	repo    string
	number  int64
	sha     string
	baseRef string
}

// getReviewDiff handles GET /api/v1/reviews/{id}/diff.
func (s *server) getReviewDiff(w http.ResponseWriter, r *http.Request) {
	var p model.ReviewDiffParams
	if err := readQuery(r, &p); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	s.readChange(w, r, "review_diff", p, func(ctx context.Context, rc *githubauth.RepoClient, c changeRead) (any, error) {
		out := model.ReviewDiff{Repo: c.repo, Number: c.number, HeadSHA: c.sha}
		var err error
		if c.baseRef == "" {
			out.Diff, err = rc.DiffFromDefault(ctx, c.sha)
		} else {
			out.Diff, err = rc.Diff(ctx, c.baseRef, c.sha)
		}
		return out, err
	})
}

// getReviewBlob handles GET /api/v1/reviews/{id}/blob?path=.
func (s *server) getReviewBlob(w http.ResponseWriter, r *http.Request) {
	var p model.ReviewBlobParams
	if err := readQuery(r, &p); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if p.Path == "" {
		writeErr(w, http.StatusBadRequest, "path is required")
		return
	}
	s.readChange(w, r, "review_blob", model.ReviewDiffParams{Repo: p.Repo, Number: p.Number},
		func(ctx context.Context, rc *githubauth.RepoClient, c changeRead) (any, error) {
			blob, err := rc.BlobSHA(ctx, c.sha, p.Path)
			return model.ReviewBlob{Repo: c.repo, SHA: blob}, err
		})
}

// readChange answers with what read returns for the pull request which names, or
// at the review's base_ref from the first repository of the change that has it. op
// labels worklode_github_calls_total.
func (s *server) readChange(w http.ResponseWriter, r *http.Request, op string, which model.ReviewDiffParams,
	read func(ctx context.Context, rc *githubauth.RepoClient, c changeRead) (any, error)) {
	id, ok := pathInt64(w, r, "id")
	if !ok {
		return
	}
	if (which.Repo == "") != (which.Number == 0) {
		writeErr(w, http.StatusBadRequest, "repo and number name a pull request together")
		return
	}
	ctx := r.Context()
	rev, err := s.st.GetReview(ctx, id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	if !allowTaskSubject(w, r, rev.Subject == "change", permTaskRead) {
		return
	}
	if rev.Subject != "change" {
		writeErr(w, http.StatusUnprocessableEntity, fmt.Sprintf("review %d is of a %s, not of a change", id, rev.Subject))
		return
	}
	if s.appAuth == nil {
		writeErr(w, http.StatusServiceUnavailable, "no GitHub App is configured")
		return
	}
	reads, missing, err := s.changeReads(ctx, rev, which)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	for _, c := range reads {
		s.observeGitHubCall(op)
		var rc *githubauth.RepoClient
		var out any
		if rc, err = s.appAuth.NewRepoClient(ctx, c.repo); err == nil {
			out, err = read(ctx, rc, c)
		}
		if err == nil {
			writeJSON(w, http.StatusOK, out)
			return
		}
		if !errors.Is(err, githubauth.ErrContentNotFound) && !errors.Is(err, githubauth.ErrAppNotInstalled) {
			break
		}
		// The first repository's answer, the likeliest to hold the commit.
		missing, err = cmp.Or(missing, err.Error()), nil
	}
	if err == nil {
		writeErr(w, http.StatusNotFound, missing)
		return
	}
	if errors.Is(err, githubauth.ErrDiffTooLarge) {
		writeErr(w, http.StatusRequestEntityTooLarge, "the diff is too large to show; read it on GitHub")
		return
	}
	s.log.Error("review change: github read failed", "op", op, "review", id, "err", err)
	writeErr(w, http.StatusBadGateway, "github could not be read: "+githubMessage(err))
}

// changeReads lists the commits to try for one read of a change review. With none
// to try, missing says why.
func (s *server) changeReads(ctx context.Context, rev *model.Review, which model.ReviewDiffParams) (reads []changeRead, missing string, err error) {
	if which.Repo == "" && rev.PRNumber != 0 && len(rev.Pulls) == 1 {
		which = model.ReviewDiffParams{Repo: rev.PRRepo, Number: rev.PRNumber}
	}
	if which.Repo != "" {
		for _, p := range rev.Pulls {
			if p.Repo == which.Repo && p.Number == which.Number {
				return []changeRead{{repo: p.Repo, number: p.Number, sha: p.HeadSHA, baseRef: p.BaseRef}}, "", nil
			}
		}
		return nil, fmt.Sprintf("review %d has no open pull request %s#%d", rev.ID, which.Repo, which.Number), nil
	}
	repos := []string{rev.PRRepo}
	if rev.Task != "" {
		prs, err := s.st.PRsForTask(ctx, rev.Task)
		if err != nil {
			return nil, "", err
		}
		repos = changeRepos(prs, rev.BaseRef)
	}
	for _, repo := range repos {
		reads = append(reads, changeRead{repo: repo, sha: rev.BaseRef})
	}
	if len(reads) == 0 {
		missing = fmt.Sprintf("task %s has no pull request to read the change from", rev.Task)
	}
	return reads, missing, nil
}

// changeRepos returns the distinct repositories of prs, those whose pull
// request head is sha first.
func changeRepos(prs []store.PullRequest, sha string) []string {
	var heads, rest []string
	for _, pr := range prs {
		if pr.HeadSHA == sha {
			heads = append(heads, pr.Repo)
		} else {
			rest = append(rest, pr.Repo)
		}
	}
	var out []string
	for _, repo := range append(heads, rest...) {
		if !slices.Contains(out, repo) {
			out = append(out, repo)
		}
	}
	return out
}

// reviewchangeRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var reviewchangeRouteDocs = map[string]routeDoc{
	"GET /api/v1/reviews/{id}/diff": {
		summary: "Get a change review's diff, from GitHub: the head of the pull request repo and number name against its base branch, or base_ref from its merge base with the default branch",
		responses: map[int]any{http.StatusOK: model.ReviewDiff{}, http.StatusBadRequest: model.ErrorResponse{},
			http.StatusNotFound: model.ErrorResponse{}, http.StatusRequestEntityTooLarge: model.ErrorResponse{},
			http.StatusUnprocessableEntity: model.ErrorResponse{},
			http.StatusBadGateway:          model.ErrorResponse{}, http.StatusServiceUnavailable: model.ErrorResponse{}},
		params: model.ReviewDiffParams{},
	},
	"GET /api/v1/reviews/{id}/blob": {
		summary: "Get the git blob sha of a file at a change review's base_ref, or at the head of the pull request repo and number name, from GitHub",
		responses: map[int]any{http.StatusOK: model.ReviewBlob{}, http.StatusBadRequest: model.ErrorResponse{},
			http.StatusNotFound: model.ErrorResponse{}, http.StatusUnprocessableEntity: model.ErrorResponse{},
			http.StatusBadGateway: model.ErrorResponse{}, http.StatusServiceUnavailable: model.ErrorResponse{}},
		params: model.ReviewBlobParams{},
	},
}
