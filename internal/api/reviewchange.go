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
// anchored file's blob. They come from GitHub at the review's base_ref, in the
// repository of the task's pull request, so a reviewer without a checkout can
// read the change and anchor a thread to it (WL-REQ-1862, WL-REQ-1317).

// getReviewDiff handles GET /api/v1/reviews/{id}/diff.
func (s *server) getReviewDiff(w http.ResponseWriter, r *http.Request) {
	s.readChange(w, r, "review_diff", func(ctx context.Context, rc *githubauth.RepoClient, repo, sha string) (any, error) {
		diff, err := rc.DiffFromDefault(ctx, sha)
		return model.ReviewDiff{Repo: repo, Diff: diff}, err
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
	s.readChange(w, r, "review_blob", func(ctx context.Context, rc *githubauth.RepoClient, repo, sha string) (any, error) {
		blob, err := rc.BlobSHA(ctx, sha, p.Path)
		return model.ReviewBlob{Repo: repo, SHA: blob}, err
	})
}

// readChange answers with what read returns at the review's base_ref, from the
// first repository of the task's pull requests that has it. op labels
// worklode_github_calls_total.
func (s *server) readChange(w http.ResponseWriter, r *http.Request, op string,
	read func(ctx context.Context, rc *githubauth.RepoClient, repo, sha string) (any, error)) {
	id, ok := pathInt64(w, r, "id")
	if !ok {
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
	if rev.Task == "" {
		writeErr(w, http.StatusUnprocessableEntity, fmt.Sprintf("review %d is of a %s, not of a task's change", id, rev.Subject))
		return
	}
	if s.appAuth == nil {
		writeErr(w, http.StatusServiceUnavailable, "no GitHub App is configured")
		return
	}
	prs, err := s.st.PRsForTask(ctx, rev.Task)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	repos := changeRepos(prs, rev.BaseRef)
	if len(repos) == 0 {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("task %s has no pull request to read the change from", rev.Task))
		return
	}
	var missing error // the first repository's answer, the likeliest to hold the commit
	for _, repo := range repos {
		s.observeGitHubCall(op)
		var rc *githubauth.RepoClient
		var out any
		if rc, err = s.appAuth.NewRepoClient(ctx, repo); err == nil {
			out, err = read(ctx, rc, repo, rev.BaseRef)
		}
		if err == nil {
			writeJSON(w, http.StatusOK, out)
			return
		}
		if !errors.Is(err, githubauth.ErrContentNotFound) && !errors.Is(err, githubauth.ErrAppNotInstalled) {
			break
		}
		missing, err = cmp.Or(missing, err), nil
	}
	if err == nil {
		writeErr(w, http.StatusNotFound, missing.Error())
		return
	}
	s.log.Error("review change: github read failed", "op", op, "review", id, "err", err)
	writeErr(w, http.StatusBadGateway, "github could not be read: "+githubMessage(err))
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
		summary: "Get a change review's diff, from GitHub: base_ref from its merge base with the default branch",
		responses: map[int]any{http.StatusOK: model.ReviewDiff{}, http.StatusNotFound: model.ErrorResponse{},
			http.StatusUnprocessableEntity: model.ErrorResponse{}, http.StatusBadGateway: model.ErrorResponse{},
			http.StatusServiceUnavailable: model.ErrorResponse{}},
		params: model.ReviewDiffParams{},
	},
	"GET /api/v1/reviews/{id}/blob": {
		summary: "Get the git blob sha of a file at a change review's base_ref, from GitHub",
		responses: map[int]any{http.StatusOK: model.ReviewBlob{}, http.StatusBadRequest: model.ErrorResponse{},
			http.StatusNotFound: model.ErrorResponse{}, http.StatusUnprocessableEntity: model.ErrorResponse{},
			http.StatusBadGateway: model.ErrorResponse{}, http.StatusServiceUnavailable: model.ErrorResponse{}},
		params: model.ReviewBlobParams{},
	},
}
