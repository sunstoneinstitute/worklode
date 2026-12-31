// Acting on a pull request (WL-REQ-1785): enqueue it into the
// repository's merge queue, or merge it outright. Both act as the App's
// installation, like every other per-repo write in this package.
//
// A refusal GitHub explained is a *GitHubError carrying its message, because
// the Progress page shows that message to the person who pressed the button.

package githubauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// GitHubError is a status GitHub returned with its own explanation of it.
// Status is the HTTP status, or — for a GraphQL mutation, which explains a
// refusal in a 200's body — 422.
type GitHubError struct {
	Status  int
	Message string
}

func (e *GitHubError) Error() string {
	return fmt.Sprintf("github: status %d: %s", e.Status, e.Message)
}

// errReplyTooLarge is a reply over the caller's limit.
var errReplyTooLarge = errors.New("reply exceeds the limit")

// maxGitHubBody bounds what a reply may cost us in memory. Every reply these
// calls read is a small JSON object.
const maxGitHubBody = 1 << 20

// githubCall performs an authenticated request, optionally carrying in as a
// JSON body, and decodes a 2xx into out. Anything else becomes a
// *GitHubError with GitHub's message. githubJSON cannot serve here: it sends
// no body and drops the body of a non-2xx, which is exactly the text
// WL-REQ-1785 passes back.
func githubCall(ctx context.Context, method, url, auth string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("encode github request %s %s: %w", method, url, err)
		}
		body = bytes.NewReader(b)
	}
	raw, err := githubRaw(ctx, method, url, auth, "application/vnd.github+json", body, maxGitHubBody)
	if err != nil {
		return err
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode github %s %s: %w", method, url, err)
		}
	}
	return nil
}

// githubRaw performs an authenticated request and returns a 2xx body in the
// media type accept names. A body over limit bytes is an error, and a status
// outside 2xx is a *GitHubError. body, when set, is JSON.
func githubRaw(ctx context.Context, method, url, auth, accept string, body io.Reader, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, url, body)
	if err != nil {
		return nil, fmt.Errorf("build github request %s %s: %w", method, url, err)
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("Accept", accept)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("github %s %s: %w", method, url, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read github %s %s: %w", method, url, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, &GitHubError{Status: resp.StatusCode, Message: githubMessage(raw, resp.Status)}
	}
	if int64(len(raw)) > limit {
		return nil, fmt.Errorf("github %s %s: %w of %d bytes", method, url, errReplyTooLarge, limit)
	}
	return raw, nil
}

// githubMessage is the "message" field of a GitHub error body, or the status
// line when the body does not carry one.
func githubMessage(raw []byte, fallback string) string {
	var e struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &e) == nil && e.Message != "" {
		return e.Message
	}
	return fallback
}

// prURL is the REST URL of one pull request in repo ("owner/name").
func (a *AppAuth) prURL(repo string, number int64) (string, error) {
	path, err := repoPath(repo)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s/repos/%s/pulls/%d", a.BaseURL, path, number), nil
}

// PRNodeID returns a pull request's GraphQL node id, which is what
// enqueuePullRequest takes and the REST payload is the only place to get.
func (a *AppAuth) PRNodeID(ctx context.Context, repo string, number int64) (string, error) {
	url, err := a.prURL(repo, number)
	if err != nil {
		return "", err
	}
	token, err := a.InstallationToken(ctx, repo)
	if err != nil {
		return "", err
	}
	var pr struct {
		NodeID string `json:"node_id"`
	}
	if err := githubCall(ctx, http.MethodGet, url, "Bearer "+token, nil, &pr); err != nil {
		return "", err
	}
	if pr.NodeID == "" {
		return "", fmt.Errorf("pull request %s#%d: no node_id", repo, number)
	}
	return pr.NodeID, nil
}

// graphQL runs one query or mutation and decodes its data into data, when set. A
// GraphQL error arrives as a 200 with an errors array, and comes back as a
// *GitHubError a caller maps to a 409 like any other 4xx. It may be a refusal, a
// rate limit or a failure at GitHub: nothing here tells them apart.
func (a *AppAuth) graphQL(ctx context.Context, repo, query string, vars map[string]any, data any) error {
	token, err := a.InstallationToken(ctx, repo)
	if err != nil {
		return err
	}
	var out struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := githubCall(ctx, http.MethodPost, a.BaseURL+"/graphql", "Bearer "+token,
		map[string]any{"query": query, "variables": vars}, &out); err != nil {
		return err
	}
	if len(out.Errors) > 0 {
		return &GitHubError{Status: http.StatusUnprocessableEntity, Message: out.Errors[0].Message}
	}
	if data == nil {
		return nil
	}
	if err := json.Unmarshal(out.Data, data); err != nil {
		return fmt.Errorf("decode github graphql data: %w", err)
	}
	return nil
}

// EnqueuePR adds a pull request to its repository's merge queue. GraphQL,
// not REST: GitHub refuses a REST merge on a queue-protected branch, and
// enqueuePullRequest is the only API that queues one. GitHub refuses when the pull
// request's head is not head, which is "" when any will do.
func (a *AppAuth) EnqueuePR(ctx context.Context, repo, nodeID, head string) error {
	vars := map[string]any{"id": nodeID}
	if head == "" {
		return a.graphQL(ctx, repo, `mutation($id:ID!){enqueuePullRequest(input:{pullRequestId:$id}){clientMutationId}}`, vars, nil)
	}
	vars["head"] = head
	return a.graphQL(ctx, repo,
		`mutation($id:ID!,$head:GitObjectID!){enqueuePullRequest(input:{pullRequestId:$id,expectedHeadOid:$head}){clientMutationId}}`, vars, nil)
}

// DequeuePR takes a pull request out of the merge queue.
func (a *AppAuth) DequeuePR(ctx context.Context, repo, nodeID string) error {
	return a.graphQL(ctx, repo, `mutation($id:ID!){dequeuePullRequest(input:{id:$id}){clientMutationId}}`, map[string]any{"id": nodeID}, nil)
}

// InMergeQueue reports whether a pull request is in the merge queue now.
func (a *AppAuth) InMergeQueue(ctx context.Context, repo, nodeID string) (bool, error) {
	var out struct {
		Node struct {
			Queued *bool `json:"isInMergeQueue"`
		} `json:"node"`
	}
	if err := a.graphQL(ctx, repo, `query($id:ID!){node(id:$id){... on PullRequest{isInMergeQueue}}}`, map[string]any{"id": nodeID}, &out); err != nil {
		return false, err
	}
	if out.Node.Queued == nil {
		return false, fmt.Errorf("github does not say whether %s of %s is in the merge queue", nodeID, repo)
	}
	return *out.Node.Queued, nil
}

// EnableAutoMerge leaves a pull request for GitHub to merge, or to put in its
// merge queue, once its required checks pass. GitHub refuses when the pull
// request's head is not head now, but keeps it armed when somebody pushes later.
// method is MergeMethod's.
func (a *AppAuth) EnableAutoMerge(ctx context.Context, repo, nodeID, head, method string) error {
	vars := map[string]any{"id": nodeID, "head": head}
	if method == "" {
		return a.graphQL(ctx, repo,
			`mutation($id:ID!,$head:GitObjectID!){enablePullRequestAutoMerge(input:{pullRequestId:$id,expectedHeadOid:$head}){clientMutationId}}`, vars, nil)
	}
	vars["method"] = strings.ToUpper(method)
	return a.graphQL(ctx, repo,
		`mutation($id:ID!,$head:GitObjectID!,$method:PullRequestMergeMethod!){enablePullRequestAutoMerge(input:{pullRequestId:$id,expectedHeadOid:$head,mergeMethod:$method}){clientMutationId}}`, vars, nil)
}

// DisableAutoMerge undoes EnableAutoMerge.
func (a *AppAuth) DisableAutoMerge(ctx context.Context, repo, nodeID string) error {
	return a.graphQL(ctx, repo,
		`mutation($id:ID!){disablePullRequestAutoMerge(input:{pullRequestId:$id}){clientMutationId}}`, map[string]any{"id": nodeID}, nil)
}

// MergeMethod is the merge method MergePR should use on repo: the first of
// squash, merge, rebase that the repository allows (WL-REQ-1337). A
// repository that reports none of them gets "", which leaves the choice to
// GitHub.
func (a *AppAuth) MergeMethod(ctx context.Context, repo string) (string, error) {
	path, err := repoPath(repo)
	if err != nil {
		return "", err
	}
	token, err := a.InstallationToken(ctx, repo)
	if err != nil {
		return "", err
	}
	var r struct {
		Squash bool `json:"allow_squash_merge"`
		Merge  bool `json:"allow_merge_commit"`
		Rebase bool `json:"allow_rebase_merge"`
	}
	if err := githubCall(ctx, http.MethodGet, a.BaseURL+"/repos/"+path, "Bearer "+token, nil, &r); err != nil {
		return "", err
	}
	switch {
	case r.Squash:
		return "squash", nil
	case r.Merge:
		return "merge", nil
	case r.Rebase:
		return "rebase", nil
	}
	return "", nil
}

// MergePR merges a pull request through the REST merge endpoint with method
// (see MergeMethod). An empty method leaves the choice to GitHub. GitHub answers
// 409 when the pull request's head is not head, which is "" when any will do.
func (a *AppAuth) MergePR(ctx context.Context, repo string, number int64, method, head string) error {
	url, err := a.prURL(repo, number)
	if err != nil {
		return err
	}
	token, err := a.InstallationToken(ctx, repo)
	if err != nil {
		return err
	}
	in := map[string]any{}
	if method != "" {
		in["merge_method"] = method
	}
	if head != "" {
		in["sha"] = head
	}
	return githubCall(ctx, http.MethodPut, url+"/merge", "Bearer "+token, in, nil)
}
