// Branch rules: whether a branch is protected by a merge queue
// (WL-REQ-1340) and whether it requires pull requests (WL-REQ-6). Read through an installation token, like every other
// per-repo fact in this package.

package githubauth

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// BranchRules reports whether branch in repo ("owner/name") is covered by a
// merge-queue rule and by a pull-request rule. GET
// /repos/{repo}/rules/branches/{branch} lists the rules in force on that
// branch, flattened across every ruleset that applies. Classic branch
// protection is not part of that list.
//
// A branch with no rulesets answers with an empty array — a fact ("no
// queue, no PR rule"), not an error. A transport failure or a non-200 is an error, so a
// caller never records "no queue" because GitHub was unreachable.
func (a *AppAuth) BranchRules(ctx context.Context, repo, branch string) (mergeQueue, pullRequest bool, err error) {
	r, err := a.ProtectionOf(ctx, repo, branch)
	return r.MergeQueue, r.PullRequest, err
}

// BranchProtection is what the rulesets of a repo ask of a branch.
type BranchProtection struct {
	MergeQueue  bool
	PullRequest bool
	// RequiredStatuses are the contexts of the statuses and checks a merge
	// needs.
	RequiredStatuses []string
}

// ProtectionOf reads the rules BranchRules reports on, with the statuses they
// require.
func (a *AppAuth) ProtectionOf(ctx context.Context, repo, branch string) (BranchProtection, error) {
	var out BranchProtection
	path, err := repoPath(repo)
	if err != nil {
		return out, err
	}
	token, err := a.InstallationToken(ctx, repo)
	if err != nil {
		return out, err
	}
	var rules []struct {
		Type       string `json:"type"`
		Parameters struct {
			Checks []struct {
				Context string `json:"context"`
			} `json:"required_status_checks"`
		} `json:"parameters"`
	}
	rulesURL := a.BaseURL + "/repos/" + path + "/rules/branches/" + url.PathEscape(branch)
	code, err := githubJSON(ctx, http.MethodGet, rulesURL, "Bearer "+token, &rules)
	if err != nil {
		return out, err
	}
	if code != http.StatusOK {
		return out, fmt.Errorf("branch rules %s#%s: status %d", repo, branch, code)
	}
	for _, r := range rules {
		switch r.Type {
		case "merge_queue":
			out.MergeQueue = true
		case "pull_request":
			out.PullRequest = true
		case "required_status_checks":
			for _, c := range r.Parameters.Checks {
				out.RequiredStatuses = append(out.RequiredStatuses, c.Context)
			}
		}
	}
	return out, nil
}
