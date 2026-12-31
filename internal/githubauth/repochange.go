// Reads of one commit of a change, for a review of it (WL-REQ-1862): the blob
// a thread anchors to and the diff against the default branch.

package githubauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
)

// maxChangeBody caps a diff, and the contents reply a blob sha is read from.
const maxChangeBody = 10 << 20

// ErrDiffTooLarge is a diff GitHub does not make, or one too long to pass on.
var ErrDiffTooLarge = errors.New("diff too large")

// BlobSHA returns the git blob sha of path at commit sha, or
// ErrContentNotFound when there is no such file or commit. A path git could
// not hold ("../x", "/x") is also not found: it would reach another endpoint.
func (c *RepoClient) BlobSHA(ctx context.Context, sha, path string) (string, error) {
	notFound := fmt.Errorf("%s at %s in %s: %w", path, sha, c.path, ErrContentNotFound)
	if path == "." || !fs.ValidPath(path) {
		return "", notFound
	}
	u := c.base + "/repos/" + c.path + "/contents/" + escapeRepoPath(path) + "?ref=" + url.QueryEscape(sha)
	// The object media type answers a directory as an object, not an array.
	raw, err := githubRaw(ctx, http.MethodGet, u, c.auth, "application/vnd.github.object+json", nil, maxChangeBody)
	if isNotFound(err) {
		return "", notFound
	}
	if err != nil {
		return "", err
	}
	var f struct {
		Type string `json:"type"`
		SHA  string `json:"sha"`
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		return "", fmt.Errorf("decode content %s %s: %w", c.path, path, err)
	}
	if f.Type == "dir" || f.SHA == "" {
		return "", notFound
	}
	return f.SHA, nil
}

// DiffFromDefault returns the unified diff of commit sha from its merge base
// with the repo's default branch, or ErrContentNotFound when the repo has no
// such commit.
func (c *RepoClient) DiffFromDefault(ctx context.Context, sha string) (string, error) {
	branch, err := c.DefaultBranch(ctx)
	if err != nil {
		return "", err
	}
	return c.Diff(ctx, branch, sha)
}

// Diff returns the unified diff of commit sha from its merge base with branch,
// which is what a pull request of sha into branch shows, or ErrContentNotFound
// when the repo has no such commit or branch. ErrDiffTooLarge when it is too long.
func (c *RepoClient) Diff(ctx context.Context, branch, sha string) (string, error) {
	// A compare's three dots start from the merge base.
	u := fmt.Sprintf("%s/repos/%s/compare/%s...%s", c.base, c.path, url.PathEscape(branch), url.PathEscape(sha))
	raw, err := githubRaw(ctx, http.MethodGet, u, c.auth, "application/vnd.github.diff", nil, maxChangeBody)
	if isNotFound(err) {
		return "", fmt.Errorf("commit %s against %s in %s: %w", sha, branch, c.path, ErrContentNotFound)
	}
	var refused *GitHubError
	if errors.Is(err, errReplyTooLarge) || (errors.As(err, &refused) && refused.Status == http.StatusNotAcceptable) {
		return "", fmt.Errorf("commit %s against %s in %s: %w", sha, branch, c.path, ErrDiffTooLarge)
	}
	return string(raw), err
}

// isNotFound reports whether err is GitHub answering 404.
func isNotFound(err error) bool {
	var ghErr *GitHubError
	return errors.As(err, &ghErr) && ghErr.Status == http.StatusNotFound
}
