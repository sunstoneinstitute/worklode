// reviewgate.go is what the change review gate (WL-REQ-1777) asks of a request:
// who a verdict comes from and what the changed files say about it.
// reviewgateloop.go puts the gate's answer on GitHub.
package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/review"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// decidesAsPerson reports whether a human makes the request in their own session
// (WL-RULE-1321): a cockpit login or a `lode login` token. An MCP client's token
// is a person's too, but an agent uses it.
func (s *server) decidesAsPerson(r *http.Request) (bool, error) {
	if !subjectFrom(r).humanSession() {
		return false, nil
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		return true, nil
	}
	mcp, err := s.st.IsMCPToken(r.Context(), token)
	return err == nil && !mcp, err
}

// judgeFiles finds out why the change needs a person, from the files its pull
// requests touch, before the reviewer agent's verdict is stored. The store holds
// the verdict to the same heads. An approval is refused with 502 when GitHub does
// not say what the change touches, so the agent tries again; a rejection is worth
// keeping without it. It writes the error response itself.
func (s *server) judgeFiles(w http.ResponseWriter, r *http.Request, id int64, in model.ReviewRoundInput, by *store.Reviewer) bool {
	if by.Person || len(in.Heads) == 0 {
		return true
	}
	c, err := s.st.OpenChange(r.Context(), id)
	if err != nil || !c.Gated() || !slices.Contains(c.Agents, by.Actor) || !review.SameHeads(in.Heads, c.Pulls) {
		return true // the store says what is wrong, if anything is
	}
	needs, err := s.needsPerson(r.Context(), in.Heads)
	switch {
	case err == nil:
		by.Judged, by.NeedsPerson = true, needs
	case errors.Is(err, store.ErrHeadsMoved):
		s.reviewMetrics.RoundRefused("heads")
		s.mapStoreErr(w, err)
		return false
	case in.Verdict != "approved":
		s.log.Warn("review: changed files not read for a rejection", "review", id, "err", err)
	case s.appAuth == nil:
		s.reviewMetrics.RoundRefused("files")
		writeErr(w, http.StatusServiceUnavailable, "no GitHub App is configured, so nobody can tell what the change touches")
		return false
	default:
		s.reviewMetrics.RoundRefused("files")
		s.log.Error("review: changed files not read", "review", id, "err", err)
		writeErr(w, http.StatusBadGateway, "github could not be read: "+githubMessage(err))
		return false
	}
	return true
}

// needsPerson reads the changed files of every pull request in heads and returns
// why they need a person. A pull request GitHub has at another head or base
// branch by now is an error: its files are not the ones the verdict is about.
func (s *server) needsPerson(ctx context.Context, heads []model.ReviewHead) ([]string, error) {
	if s.appAuth == nil {
		return nil, fmt.Errorf("no GitHub App is configured")
	}
	var files []review.ChangedFile
	truncated := false
	for _, h := range heads {
		rc, err := s.appAuth.NewRepoClient(ctx, h.Repo)
		if err != nil {
			return nil, err
		}
		s.observeGitHubCall("review_files")
		pr, err := rc.PR(ctx, h.Number)
		if err != nil {
			return nil, err
		}
		list, cut, err := rc.ChangedFiles(ctx, pr)
		if err != nil {
			return nil, err
		}
		// Read last, so that a push while the list was read shows.
		if pr, err = rc.PR(ctx, h.Number); err != nil {
			return nil, err
		}
		if pr.HeadSHA() != h.HeadSHA || pr.Base.Ref != h.BaseRef {
			return nil, fmt.Errorf("GitHub has %s#%d at another head or base branch; read the review again in a moment: %w",
				h.Repo, h.Number, store.ErrHeadsMoved)
		}
		truncated = truncated || cut
		for _, f := range list {
			files = append(files, review.ChangedFile{Path: f.Filename, Previous: f.Previous})
		}
	}
	return review.NeedsPersonFor(files, truncated), nil
}

// kickAfterDelivery makes the review gate loop look once next has stored a GitHub
// delivery the gate can depend on.
func (s *server) kickAfterDelivery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
		switch r.Header.Get("X-GitHub-Event") {
		case "pull_request", "merge_group", "push":
			s.kickReviewGate()
		}
	})
}

// kickReviewGate makes the review gate loop look now.
func (s *server) kickReviewGate() {
	select {
	case s.reviewGateKick <- struct{}{}:
	default: // one is waiting already
	}
}
