// RepoClient: authenticated calls against one repo, for the reconcile poll
// engine (WL-SPEC-80 engine 2) and the merge status (WL-REQ-1901). One installation token is minted per repo per
// run — the spec's batching unit for rate limits.

package githubauth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"
)

// RepoClient performs GitHub calls for one repo with an installation token.
type RepoClient struct {
	base string
	path string // escaped "owner/name"
	auth string
}

// NewRepoClient mints an installation token for repo and returns a client
// bound to it. Token minting failing IS the "App not installed" signal.
func (a *AppAuth) NewRepoClient(ctx context.Context, repo string) (*RepoClient, error) {
	path, err := repoPath(repo)
	if err != nil {
		return nil, err
	}
	token, err := a.InstallationToken(ctx, repo)
	if err != nil {
		return nil, err
	}
	return &RepoClient{base: a.BaseURL, path: path, auth: "Bearer " + token}, nil
}

// PRFacts is the subset of a GitHub pull request the poll engine writes
// back through store.UpsertPR — the same fields the webhook payload carries.
type PRFacts struct {
	Number         int64      `json:"number"`
	Title          string     `json:"title"`
	State          string     `json:"state"`
	Merged         bool       `json:"merged"`
	Body           string     `json:"body"`
	HTMLURL        string     `json:"html_url"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	MergedAt       *time.Time `json:"merged_at"`
	MergeCommitSHA *string    `json:"merge_commit_sha"`
	Head           struct {
		Ref string `json:"ref"`
		SHA string `json:"sha"`
	} `json:"head"`
	// Base.Ref is the branch the PR merges into, and Draft whether it is still
	// a draft: a review verdict covers the first, and a draft never lands
	// (WL-REQ-1777).
	Base struct {
		Ref  string `json:"ref"`
		Repo struct {
			DefaultBranch string `json:"default_branch"`
		} `json:"repo"`
	} `json:"base"`
	Draft bool `json:"draft"`
	// ChangedFiles is how many files the PR changes, and MergeableState what
	// GitHub makes of merging it now. Only a read of one PR carries them, not
	// a list.
	ChangedFiles   int    `json:"changed_files"`
	MergeableState string `json:"mergeable_state"`
	// NodeID is the PR's GraphQL id. AutoMerge is null unless GitHub merges the
	// PR when its checks pass.
	NodeID    string          `json:"node_id"`
	AutoMerge json.RawMessage `json:"auto_merge"`
	// Raw is the whole object as GitHub sent it, the pull_request of a delivery.
	Raw json.RawMessage `json:"-"`
	// User.Login is the PR's author (store.PullRequest.Author). Leaving it
	// unread would let a PR the poller first observes sit with a NULL
	// author — and therefore an unrefusable self-approval (WL-REQ-118) —
	// until some later webhook delivery fills it in (WL-244).
	User struct {
		Login string `json:"login"`
	} `json:"user"`
}

// HeadRef and HeadSHA give PRFacts the flat accessors the poller uses.
func (p *PRFacts) HeadRef() string { return p.Head.Ref }
func (p *PRFacts) HeadSHA() string { return p.Head.SHA }

// AutoMergeArmed reports whether GitHub merges the PR when its checks pass.
func (p *PRFacts) AutoMergeArmed() bool {
	return len(p.AutoMerge) > 0 && string(p.AutoMerge) != "null"
}

func decodePR(raw json.RawMessage) (*PRFacts, error) {
	pr := PRFacts{Raw: raw}
	if err := json.Unmarshal(raw, &pr); err != nil {
		return nil, fmt.Errorf("decode pull request: %w", err)
	}
	return &pr, nil
}

// PR reads one pull request's current truth.
func (c *RepoClient) PR(ctx context.Context, number int64) (*PRFacts, error) {
	var raw json.RawMessage
	u := fmt.Sprintf("%s/repos/%s/pulls/%d", c.base, c.path, number)
	code, err := githubJSON(ctx, http.MethodGet, u, c.auth, &raw)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("get PR %s#%d: status %d", c.path, number, code)
	}
	return decodePR(raw)
}

// maxOpenPRPages caps OpenPRs' pagination, so that a repo that answers with full
// pages for ever does not hold the caller.
const maxOpenPRPages = 20

// OpenPRs lists the repo's open pull requests. It is an error when there are more
// than it reads: a caller takes a pull request that is not listed for closed.
func (c *RepoClient) OpenPRs(ctx context.Context) ([]*PRFacts, error) {
	var out []*PRFacts
	for page := 1; page <= maxOpenPRPages; page++ {
		prs, err := c.listPRs(ctx, fmt.Sprintf("/pulls?state=open&per_page=%d&page=%d", maxPerPage, page))
		if err != nil {
			return nil, err
		}
		out = append(out, prs...)
		if len(prs) < maxPerPage {
			return out, nil
		}
	}
	return nil, fmt.Errorf("list open PRs of %s: more than %d", c.path, maxPerPage*maxOpenPRPages)
}

// OpenPRsAt lists the open pull requests whose head is commit sha.
func (c *RepoClient) OpenPRsAt(ctx context.Context, sha string) ([]*PRFacts, error) {
	prs, err := c.listPRs(ctx, fmt.Sprintf("/commits/%s/pulls?per_page=%d", url.PathEscape(sha), maxPerPage))
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(prs, func(pr *PRFacts) bool { return pr.State != "open" || pr.HeadSHA() != sha }), nil
}

// QueueRef is the branch GitHub makes for one merge queue entry. Ref is its full
// name, which ends in pr-<number>-<base sha>, and SHA the commit it tests.
type QueueRef struct {
	Ref string
	SHA string
}

// QueueRefs lists the branches of the repo's merge queue entries.
func (c *RepoClient) QueueRefs(ctx context.Context) ([]QueueRef, error) {
	var refs []struct {
		Ref    string `json:"ref"`
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	u := c.base + "/repos/" + c.path + "/git/matching-refs/heads/gh-readonly-queue/"
	code, err := githubJSON(ctx, http.MethodGet, u, c.auth, &refs)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("list merge queue branches of %s: status %d", c.path, code)
	}
	out := make([]QueueRef, len(refs))
	for i, r := range refs {
		out[i] = QueueRef{Ref: r.Ref, SHA: r.Object.SHA}
	}
	return out, nil
}

func (c *RepoClient) listPRs(ctx context.Context, path string) ([]*PRFacts, error) {
	var raw []json.RawMessage
	code, err := githubJSON(ctx, http.MethodGet, c.base+"/repos/"+c.path+path, c.auth, &raw)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("list PRs of %s: status %d", c.path, code)
	}
	out := make([]*PRFacts, len(raw))
	for i := range raw {
		if out[i], err = decodePR(raw[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// PRReview is one review of a pull request, as GitHub sends it.
type PRReview struct {
	User struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"user"`
	State       string    `json:"state"`
	SubmittedAt time.Time `json:"submitted_at"`
}

// Reviews lists the reviews of one pull request, oldest first.
func (c *RepoClient) Reviews(ctx context.Context, number int64) (out []PRReview, err error) {
	for page := 1; page <= maxOpenPRPages; page++ {
		var got []PRReview
		code, err := githubJSON(ctx, http.MethodGet,
			fmt.Sprintf("%s/repos/%s/pulls/%d/reviews?per_page=%d&page=%d", c.base, c.path, number, maxPerPage, page), c.auth, &got)
		if err != nil {
			return nil, err
		}
		if code != http.StatusOK {
			return nil, fmt.Errorf("list reviews of %s#%d: status %d", c.path, number, code)
		}
		out = append(out, got...)
		if len(got) < maxPerPage {
			return out, nil
		}
	}
	return nil, fmt.Errorf("list reviews of %s#%d: more than %d", c.path, number, maxPerPage*maxOpenPRPages)
}

// MayWrite reports whether login may write to the repo.
func (c *RepoClient) MayWrite(ctx context.Context, login string) (bool, error) {
	var got struct {
		Permission string `json:"permission"` // maintain is write here
	}
	code, err := githubJSON(ctx, http.MethodGet, c.base+"/repos/"+c.path+"/collaborators/"+url.PathEscape(login)+"/permission", c.auth, &got)
	switch {
	case err != nil:
		return false, err
	case code == http.StatusNotFound:
		return false, nil
	case code != http.StatusOK || got.Permission == "":
		return false, fmt.Errorf("read what %s may do in %s: status %d", login, c.path, code)
	}
	return got.Permission == "admin" || got.Permission == "write", nil
}

// DefaultBranch reads the repo's default branch name.
func (c *RepoClient) DefaultBranch(ctx context.Context) (string, error) {
	var repo struct {
		DefaultBranch string `json:"default_branch"`
	}
	code, err := githubJSON(ctx, http.MethodGet, c.base+"/repos/"+c.path, c.auth, &repo)
	if err != nil {
		return "", err
	}
	if code != http.StatusOK || repo.DefaultBranch == "" {
		return "", fmt.Errorf("get repo %s: status %d", c.path, code)
	}
	return repo.DefaultBranch, nil
}

// CommitOnBranch reports whether sha is an ancestor of (i.e. contained in)
// branch, via the compare API: base=sha, head=branch — "ahead" or
// "identical" means the branch contains the sha. A 404 (unknown sha) is
// false, not an error.
//
// committed is the base commit's committer date, carried by the same
// response. The poll engine needs it to append main_commits in the order the
// commits actually landed; it is zero when GitHub omits it.
func (c *RepoClient) CommitOnBranch(ctx context.Context, branch, sha string) (on bool, committed time.Time, err error) {
	var cmp struct {
		Status     string `json:"status"`
		BaseCommit struct {
			Commit struct {
				Committer struct {
					Date time.Time `json:"date"`
				} `json:"committer"`
			} `json:"commit"`
		} `json:"base_commit"`
	}
	u := fmt.Sprintf("%s/repos/%s/compare/%s...%s",
		c.base, c.path, url.PathEscape(sha), url.PathEscape(branch))
	code, err := githubJSON(ctx, http.MethodGet, u, c.auth, &cmp)
	if err != nil {
		return false, time.Time{}, err
	}
	switch code {
	case http.StatusOK:
		on = cmp.Status == "ahead" || cmp.Status == "identical"
		return on, cmp.BaseCommit.Commit.Committer.Date, nil
	case http.StatusNotFound:
		return false, time.Time{}, nil
	default:
		return false, time.Time{}, fmt.Errorf("compare %s %s...%s: status %d", c.path, sha, branch, code)
	}
}

// ReleaseFacts is one published release as the poll engine consumes it.
type ReleaseFacts struct {
	TagName         string    `json:"tag_name"`
	TargetCommitish string    `json:"target_commitish"`
	PublishedAt     time.Time `json:"published_at"`
}

// Releases lists the repo's releases, newest first (GitHub's order).
// per_page=100 matches DiscoverDoneState's pagination stance.
func (c *RepoClient) Releases(ctx context.Context) ([]ReleaseFacts, error) {
	var rels []ReleaseFacts
	u := c.base + "/repos/" + c.path + "/releases?per_page=100"
	code, err := githubJSON(ctx, http.MethodGet, u, c.auth, &rels)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("list releases %s: status %d", c.path, code)
	}
	return rels, nil
}

// DeployOrderStatus is the context of the commit status that Worklode posts on a
// pull request: pending while a deployDependsOn edge holds its merge
// (WL-REQ-1901). A ruleset may require it.
const DeployOrderStatus = "worklode/deploy-order"

// CommitStatus is one commit status, as the statuses API takes it.
type CommitStatus struct {
	State       string `json:"state"` // success | pending | failure | error
	Context     string `json:"context"`
	Description string `json:"description"` // GitHub refuses more than 140 characters
}

// PostStatus sets a commit status on sha. A later status with the same context
// replaces it.
func (c *RepoClient) PostStatus(ctx context.Context, sha string, st CommitStatus) error {
	return githubCall(ctx, http.MethodPost,
		c.base+"/repos/"+c.path+"/statuses/"+url.PathEscape(sha), c.auth, st, nil)
}
