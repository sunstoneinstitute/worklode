package runner

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/githubauth"
	"github.com/sunstoneinstitute/worklode/internal/run"
)

// GitHubConfig is what a GitHubREST needs.
type GitHubConfig struct {
	Repository string // owner/name
	Token      Credential
	BaseURL    string // defaults to https://api.github.com
	// Environment is the GitHub environment of the deploy to dev. Empty means
	// the repository does not deploy, so a merged change has landed.
	Environment string
	// DeployWorkflow is the file name of the workflow that deploys to dev, like
	// "deploy.yml". Its success then stands for the deploy, and no deployment is
	// asked for: Environment does not count.
	DeployWorkflow string
	// Granted returns the permissions a GitHub App has on the repository, by
	// GitHub's own keys ("contents": "write"). Without it Ready can only tell
	// what the runner may read.
	Granted func(context.Context) (map[string]string, error)
	HTTP    *http.Client     // defaults to one with a timeout
	Now     func() time.Time // defaults to the real clock
}

// GitHubREST is GitHub for one repository, over its REST API. That has nothing
// for the merge queue, nor to make a pull request a draft or ready, so those use
// GraphQL.
//
// It asks politely: what it has read before it asks for with the ETag, which
// costs nothing when nothing changed, and when GitHub says it is too much it
// asks nothing at all until the time GitHub named.
type GitHubREST struct {
	cfg   GitHubConfig
	hide  redactor
	owner string
	path  string // /repos/owner/name

	mu      sync.Mutex // guards what follows
	cache   map[string]cached
	until   time.Time // no request before this
	strikes int       // rate limits in a row without a time
	rules   *branchRules
	repo    *repoFacts
	logs    map[int64]string
	holds   map[[2]string]bool // whether the first commit contains the second
	writers map[string]writer  // who may write to the repository
	login   string             // who the token acts as, once it was asked for
}

type cached struct {
	etag string
	body []byte
	next string // the next page
}

const (
	maxReply  = 32 << 20
	maxCached = 1000
	// rulesEvery is how old the repository's settings may get.
	rulesEvery = 5 * time.Minute
	// settleTime is how long after the last sign of life of a commit without
	// required checks another check may still appear.
	settleTime = time.Minute
)

// NewGitHub returns GitHub for cfg.Repository.
func NewGitHub(cfg GitHubConfig) (*GitHubREST, error) {
	owner, name, ok := strings.Cut(cfg.Repository, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return nil, fmt.Errorf("the repository %q is not owner/name", cfg.Repository)
	}
	if cfg.Token == nil {
		return nil, errors.New("a GitHub credential is needed")
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = "https://api.github.com"
	}
	cfg.BaseURL = strings.TrimSuffix(cfg.BaseURL, "/")
	if cfg.HTTP == nil {
		cfg.HTTP = &http.Client{Timeout: 30 * time.Second}
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	return &GitHubREST{
		cfg: cfg, owner: owner, path: "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name),
		cache: map[string]cached{}, logs: map[int64]string{}, holds: map[[2]string]bool{}, writers: map[string]writer{},
	}, nil
}

// token returns the credential for one request.
func (g *GitHubREST) token(ctx context.Context) (string, error) {
	token, err := g.cfg.Token(ctx)
	if err != nil {
		return "", fmt.Errorf("get the GitHub credential: %w", err)
	}
	g.hide.add(token)
	return token, nil
}

// send makes one request below the base URL and returns the body of a 2xx.
//
// An error is a RefusedError when GitHub understood and said no. Everything
// that may pass is an ordinary error: no answer, a 5xx, a rate limit, and a
// token GitHub does not accept, which is nobody's change's fault.
func (g *GitHubREST) send(ctx context.Context, method, target string, in any) (body []byte, next string, err error) {
	what := method + " " + strings.TrimPrefix(target, g.cfg.BaseURL)
	what, _, _ = strings.Cut(what, "?")
	fail := func(err error) error {
		return errors.New("GitHub: " + g.hide.clean(what+": "+err.Error()))
	}
	now := g.cfg.Now()
	g.mu.Lock()
	until, was := g.until, g.cache[target]
	g.mu.Unlock()
	if now.Before(until) {
		return nil, "", fmt.Errorf("GitHub asked for fewer requests; waiting until %s", until.UTC().Format("15:04 MST"))
	}

	var payload io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, "", fail(err)
		}
		payload = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, payload)
	if err != nil {
		return nil, "", fail(err)
	}
	token, err := g.token(ctx)
	if err != nil {
		return nil, "", fail(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "lode-runner")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if method == http.MethodGet && was.etag != "" {
		req.Header.Set("If-None-Match", was.etag)
	}
	resp, err := g.cfg.HTTP.Do(req)
	if err != nil {
		return nil, "", fail(err)
	}
	defer resp.Body.Close()
	next = nextPage(resp.Header.Get("Link"))
	if next != "" && !strings.HasPrefix(next, g.cfg.BaseURL+"/") {
		next = "" // the token goes nowhere else
	}
	if resp.StatusCode == http.StatusNotModified && was.etag != "" {
		return was.body, cmp.Or(next, was.next), nil // a full page stays the same when the next one begins
	}
	body, err = io.ReadAll(io.LimitReader(resp.Body, maxReply+1))
	if err != nil {
		return nil, "", fail(err)
	}
	if len(body) > maxReply {
		if method == http.MethodGet { // it will not get shorter
			return nil, "", &RefusedError{What: what, Err: errTooMuch}
		}
		return nil, "", fail(errTooMuch)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.strikes = 0
		if etag := resp.Header.Get("ETag"); method == http.MethodGet && etag != "" {
			if len(g.cache) >= maxCached {
				clear(g.cache)
			}
			g.cache[target] = cached{etag: etag, body: body, next: next}
		}
		return body, next, nil
	}

	msg := struct {
		Message string `json:"message"`
		Errors  []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}{}
	_ = json.Unmarshal(body, &msg) // a proxy's error page has no message
	if msg.Message == "" {
		msg.Message = resp.Status
	}
	for _, e := range msg.Errors {
		if e.Message != "" {
			msg.Message += ": " + e.Message
		}
	}
	msg.Message = g.hide.clean(msg.Message) + accepted(resp)
	if wait := g.tooMuch(resp, msg.Message, now); wait > 0 {
		return nil, "", fail(fmt.Errorf("too many requests; waiting %s", wait.Round(time.Second)))
	}
	ghErr := &githubauth.GitHubError{Status: resp.StatusCode, Message: msg.Message}
	switch {
	case resp.StatusCode >= 500, resp.StatusCode == http.StatusRequestTimeout, resp.StatusCode == http.StatusUnauthorized:
		return nil, "", fmt.Errorf("GitHub: %s: %w", what, ghErr)
	}
	return nil, "", &RefusedError{What: what, Err: ghErr}
}

// tooMuch reads GitHub's rate limits off a refusal, and stops every request
// for as long as it asks.
func (g *GitHubREST) tooMuch(resp *http.Response, msg string, now time.Time) time.Duration {
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusTooManyRequests {
		return 0
	}
	var wait time.Duration
	after, aerr := strconv.Atoi(resp.Header.Get("Retry-After"))
	reset, rerr := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64)
	g.mu.Lock()
	defer g.mu.Unlock()
	switch {
	case aerr == nil:
		wait = time.Duration(after) * time.Second
	case resp.Header.Get("X-RateLimit-Remaining") == "0" && rerr == nil:
		wait = time.Unix(reset, 0).Sub(now)
	case resp.StatusCode == http.StatusTooManyRequests, strings.Contains(strings.ToLower(msg), "rate limit"):
		wait = time.Minute << min(g.strikes, 5)
		g.strikes++
	default:
		return 0
	}
	wait = min(max(wait, time.Second), time.Hour)
	g.until = now.Add(wait)
	return wait
}

func nextPage(link string) string {
	for part := range strings.SplitSeq(link, ",") {
		target, params, ok := strings.Cut(part, ">")
		if ok && strings.Contains(params, `rel="next"`) {
			return strings.TrimPrefix(strings.TrimSpace(target), "<")
		}
	}
	return ""
}

func (g *GitHubREST) call(ctx context.Context, method, path string, in, out any) error {
	body, _, err := g.send(ctx, method, g.cfg.BaseURL+path, in)
	if err != nil || out == nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("GitHub: %s %s: %w", method, path, err)
	}
	return nil
}

func (g *GitHubREST) get(ctx context.Context, path string, out any) error {
	return g.call(ctx, http.MethodGet, path, nil, out)
}

// errTooMuch means that GitHub has more to say than this runner reads.
var errTooMuch = errorString("the answer is too long")

// pages reads a list to its end. One of a length that no list here should have
// is a refusal, like an answer that is too long: others can write in some of
// them, and to ask again gives no other answer.
func pages[P any](ctx context.Context, g *GitHubREST, path string, each func(P)) error {
	target := g.cfg.BaseURL + path
	for range 20 {
		body, next, err := g.send(ctx, http.MethodGet, target, nil)
		if err != nil {
			return err
		}
		var page P
		if err := json.Unmarshal(body, &page); err != nil {
			return fmt.Errorf("GitHub: GET %s: %w", path, err)
		}
		each(page)
		if next == "" {
			return nil
		}
		target = next
	}
	what, _, _ := strings.Cut(path, "?")
	return &RefusedError{What: "GET " + what, Err: errTooMuch}
}

// status returns the HTTP status behind an error, or 0.
func status(err error) int {
	var ge *githubauth.GitHubError
	if errors.As(err, &ge) {
		return ge.Status
	}
	return 0
}

type repoFacts struct {
	DefaultBranch string `json:"default_branch"`
	Squash        *bool  `json:"allow_squash_merge"`
	Merge         *bool  `json:"allow_merge_commit"`
	Rebase        *bool  `json:"allow_rebase_merge"`
	at            time.Time
}

func (g *GitHubREST) facts(ctx context.Context) (repoFacts, error) {
	now := g.cfg.Now()
	g.mu.Lock()
	known := g.repo
	g.mu.Unlock()
	if known != nil && now.Sub(known.at) < rulesEvery {
		return *known, nil
	}
	var r repoFacts
	if err := g.get(ctx, g.path, &r); err != nil {
		return r, err
	}
	if r.DefaultBranch == "" {
		return r, errors.New("GitHub names no default branch")
	}
	r.at = now
	g.mu.Lock()
	defer g.mu.Unlock()
	g.repo = &r
	return r, nil
}

// branchRules is what the rulesets ask of a change to the default branch.
type branchRules struct {
	queue    bool
	strict   bool // a pull request has to be on top of the newest default branch
	required []requiredCheck
	methods  []string // allowed merge methods; empty when the rules name none
	at       time.Time
}

type requiredCheck struct {
	Context string `json:"context"`
	App     *int64 `json:"integration_id"`
}

func (g *GitHubREST) branchRules(ctx context.Context) (branchRules, error) {
	now := g.cfg.Now()
	g.mu.Lock()
	known := g.rules
	g.mu.Unlock()
	if known != nil && now.Sub(known.at) < rulesEvery {
		return *known, nil
	}
	repo, err := g.facts(ctx)
	if err != nil {
		return branchRules{}, err
	}
	type rule struct {
		Type       string `json:"type"`
		Parameters struct {
			Checks  []requiredCheck `json:"required_status_checks"`
			Strict  bool            `json:"strict_required_status_checks_policy"`
			Methods []string        `json:"allowed_merge_methods"`
		} `json:"parameters"`
	}
	r := branchRules{at: now}
	err = pages(ctx, g, g.path+"/rules/branches/"+url.PathEscape(repo.DefaultBranch)+"?per_page=100", func(page []rule) {
		for _, x := range page {
			switch x.Type {
			case "merge_queue":
				r.queue = true
			case "required_status_checks":
				r.required = append(r.required, x.Parameters.Checks...)
				r.strict = r.strict || x.Parameters.Strict
			case "pull_request":
				r.methods = x.Parameters.Methods
			}
		}
	})
	if status(err) == http.StatusForbidden && strings.Contains(err.Error(), "Upgrade to GitHub") {
		err = nil // a private repository on a plan that has no rules
	}
	if err != nil {
		return r, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.rules = &r
	return r, nil
}

// pull is a pull request as GitHub describes it.
type pull struct {
	Number         int64     `json:"number"`
	NodeID         string    `json:"node_id"`
	State          string    `json:"state"`
	Title          string    `json:"title"`
	Body           string    `json:"body"`
	Merged         bool      `json:"merged"`
	Draft          bool      `json:"draft"`
	User           person    `json:"user"`
	MergeCommitSHA string    `json:"merge_commit_sha"`
	Mergeable      *bool     `json:"mergeable"`
	MergeableState string    `json:"mergeable_state"`
	MergedAt       time.Time `json:"merged_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	CreatedAt      time.Time `json:"created_at"`
	Head           struct {
		SHA string `json:"sha"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
	AutoMerge *struct {
		By person `json:"enabled_by"`
	} `json:"auto_merge"`
	Reviewers []struct{} `json:"requested_reviewers"`
	Teams     []struct{} `json:"requested_teams"`
}

func (g *GitHubREST) pullPath(number int64) string { return fmt.Sprintf("%s/pulls/%d", g.path, number) }

func (g *GitHubREST) pull(ctx context.Context, number int64) (pull, error) {
	var p pull
	err := g.get(ctx, g.pullPath(number), &p)
	return p, err
}

// find returns the pull request number, or when that is zero the newest one of
// branch, or nil.
func (g *GitHubREST) find(ctx context.Context, branch string, number int64) (*pull, error) {
	if number != 0 {
		p, err := g.pull(ctx, number)
		return &p, err
	}
	q := url.Values{
		"head": {g.owner + ":" + branch}, "state": {"all"}, "sort": {"created"}, "direction": {"desc"}, "per_page": {"5"},
	}
	var list []pull
	if err := g.get(ctx, g.path+"/pulls?"+q.Encode(), &list); err != nil {
		return nil, err
	}
	if len(list) == 0 {
		return nil, nil
	}
	p, err := g.pull(ctx, list[0].Number)
	return &p, err
}

// otherBase is the branch a pull request goes to when that is not the default
// one.
func (g *GitHubREST) otherBase(ctx context.Context, p *pull) (string, error) {
	repo, err := g.facts(ctx)
	if err != nil || p.Base.Ref == repo.DefaultBranch {
		return "", err
	}
	return p.Base.Ref, nil
}

// PullRequest returns a pull request with its checks. See GitHub.
func (g *GitHubREST) PullRequest(ctx context.Context, branch string, number int64) (*run.PullRequest, error) {
	p, err := g.find(ctx, branch, number)
	if err != nil || p == nil {
		return nil, err
	}
	other, err := g.otherBase(ctx, p)
	if err != nil {
		return nil, err
	}
	pr := &run.PullRequest{
		OtherBase: other,
		Number:    p.Number, HeadSHA: p.Head.SHA, Open: p.State == "open", Draft: p.Draft, Merged: p.Merged, UpdatedAt: p.UpdatedAt,
		Conflicting: p.MergeableState == "dirty" || (p.Mergeable != nil && !*p.Mergeable),
		ReviewOpen:  len(p.Reviewers)+len(p.Teams) > 0,
	}
	if p.Merged {
		pr.MergeSHA, pr.MergedAt = p.MergeCommitSHA, p.MergedAt
	}
	if !pr.Open {
		pr.Conflicting = false
		return pr, nil
	}
	if pr.OpenedBy, err = g.openedBy(ctx, p); err != nil || pr.OpenedBy != "" {
		return pr, err
	}
	rules, err := g.branchRules(ctx)
	if err != nil {
		return nil, err
	}
	got, err := g.checks(ctx, pr.HeadSHA, rules.required)
	if err != nil {
		return nil, err
	}
	pr.Checks, pr.ChecksDone, pr.DeployOrder, pr.ReviewStatus = got.checks, got.done, got.order, got.review
	if got.free && len(pr.Checks) > 0 {
		// Nothing says which checks to expect, so one that starts late looks
		// like none.
		last := p.UpdatedAt
		for _, c := range pr.Checks {
			last = latest(last, c.FinishedAt)
		}
		pr.ChecksDone = pr.ChecksDone && g.cfg.Now().Sub(last) >= settleTime
	}
	base := url.PathEscape(p.Base.Ref)
	if pr.Queue = rules.queue; !pr.Queue && pr.ChecksDone {
		if pr.Main, err = g.DefaultBranchHead(ctx); err != nil {
			return nil, err
		}
		base = pr.Main
	}
	var cmp struct {
		BehindBy int `json:"behind_by"`
	}
	// The second page leaves out the files, which nobody here reads.
	if err := g.get(ctx, g.path+"/compare/"+base+"..."+pr.HeadSHA+"?per_page=1&page=2", &cmp); err != nil {
		return nil, err
	}
	pr.Behind = cmp.BehindBy > 0
	// GitHub says "behind" only where a rule asks for more, also one of the older
	// kind that the runner may not read.
	pr.Outdated = !pr.Queue && (p.MergeableState == "behind" || rules.strict && pr.Behind)
	if pr.Main != "" {
		pr.Since = []string{}
		if pr.Behind {
			if pr.Since, err = g.changedSince(ctx, pr.HeadSHA, pr.Main); err != nil {
				return nil, err
			}
		}
	}
	if !pr.ReviewOpen {
		if pr.ReviewOpen, err = g.changesAsked(ctx, pr.Number); err != nil {
			return nil, err
		}
	}
	if rules.queue {
		if err := g.queueFacts(ctx, pr, p.Base.Ref, rules); err != nil {
			return nil, err
		}
	}
	return pr, nil
}

// changesAsked reports whether somebody's last word on the pull request is
// that it must change.
func (g *GitHubREST) changesAsked(ctx context.Context, number int64) (bool, error) {
	type review struct {
		State string `json:"state"`
		User  struct {
			Login string `json:"login"`
		} `json:"user"`
	}
	last := map[string]string{}
	err := pages(ctx, g, g.pullPath(number)+"/reviews?per_page=100", func(page []review) {
		for _, r := range page {
			if r.State != "COMMENTED" && r.State != "PENDING" {
				last[r.User.Login] = r.State
			}
		}
	})
	for _, state := range last {
		if state == "CHANGES_REQUESTED" {
			return true, err
		}
	}
	return false, err
}

// queueBot is who takes a pull request out of the merge queue when its checks
// fail there. Anybody else who does it means it, but for the runner itself.
const queueBot = "github-merge-queue[bot]"

// event is something that happened to a pull request.
type event struct {
	Event string    `json:"event"`
	At    time.Time `json:"created_at"`
	Actor person    `json:"actor"`
}

// events calls each for all that happened to a pull request, the oldest first.
func (g *GitHubREST) events(ctx context.Context, number int64, each func(event)) error {
	return pages(ctx, g, fmt.Sprintf("%s/issues/%d/events?per_page=100", g.path, number), func(page []event) {
		for _, e := range page {
			each(e)
		}
	})
}

func (g *GitHubREST) queueFacts(ctx context.Context, pr *run.PullRequest, base string, rules branchRules) error {
	by := "" // who took it out last
	err := g.events(ctx, pr.Number, func(e event) {
		switch e.Event {
		case "added_to_merge_queue":
			pr.Queued, pr.Dequeued = true, false
		case "removed_from_merge_queue":
			pr.Queued, pr.Dequeued, pr.LeftQueueAt, by = false, true, e.At, e.Actor.Login
			if by == queueBot {
				pr.Dequeues++
			}
		}
	})
	if err != nil || !pr.Dequeued {
		return err
	}
	if by != queueBot {
		us, err := g.whoami(ctx)
		if err != nil {
			return err
		}
		pr.TakenOut = by != us
	}
	// What failed did so on the queue's commit, which holds the changes ahead
	// of this one too. Its branch is gone, its workflow runs are not.
	var runs struct {
		Runs []struct {
			HeadBranch string `json:"head_branch"`
			HeadSHA    string `json:"head_sha"`
		} `json:"workflow_runs"`
	}
	if err := g.get(ctx, g.path+"/actions/runs?event=merge_group&per_page=100", &runs); err != nil {
		return err
	}
	prefix := fmt.Sprintf("gh-readonly-queue/%s/pr-%d-", base, pr.Number)
	for _, r := range runs.Runs { // newest first
		if !strings.HasPrefix(r.HeadBranch, prefix) {
			continue
		}
		got, err := g.checks(ctx, r.HeadSHA, rules.required)
		if err != nil {
			return err
		}
		for _, c := range got.checks {
			if c.Conclusion != "" {
				c.FromQueue = true
				pr.Checks = append(pr.Checks, c)
			}
		}
		break
	}
	return nil
}

// whoami returns the login the runner's own writes show.
func (g *GitHubREST) whoami(ctx context.Context) (string, error) {
	g.mu.Lock()
	login := g.login
	g.mu.Unlock()
	if login != "" {
		return login, nil
	}
	var out struct {
		Viewer struct {
			Login string `json:"login"`
		} `json:"viewer"`
	}
	if err := g.graphQL(ctx, "ask who the runner is", `query{viewer{login}}`, nil, &out); err != nil {
		return "", err
	}
	if out.Viewer.Login == "" {
		return "", &RefusedError{What: "ask who the runner is", Err: errors.New("GitHub names nobody")}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.login = out.Viewer.Login
	return g.login, nil
}

// OpenPullRequest opens the branch's pull request or updates it. See GitHub.
func (g *GitHubREST) OpenPullRequest(ctx context.Context, branch, title, body string, own Own) (*run.PullRequest, error) {
	p, err := g.find(ctx, branch, own.Number)
	if err != nil {
		return nil, err
	}
	switch {
	case p != nil && p.State != "open" && own.Is(p.Number, p.Head.SHA, p.CreatedAt):
	case p == nil || p.State != "open":
		repo, err := g.facts(ctx)
		if err != nil {
			return nil, err
		}
		in := map[string]any{"title": title, "body": body, "head": branch, "base": repo.DefaultBranch, "draft": true}
		p = &pull{}
		if err := g.call(ctx, http.MethodPost, g.path+"/pulls", in, p); err != nil {
			return nil, err
		}
	case p.Title != title || p.Body != body:
		if by, err := g.openedBy(ctx, p); err != nil || by != "" {
			return &run.PullRequest{Number: p.Number, HeadSHA: p.Head.SHA, Open: true, Draft: p.Draft, OpenedBy: by, UpdatedAt: p.UpdatedAt}, err
		}
		in := map[string]any{"title": title, "body": body}
		if err := g.call(ctx, http.MethodPatch, g.pullPath(p.Number), in, p); err != nil {
			return nil, err
		}
	}
	return &run.PullRequest{Number: p.Number, HeadSHA: p.Head.SHA, Open: p.State == "open", Draft: p.Draft, Merged: p.Merged, UpdatedAt: p.UpdatedAt}, nil
}

// RerunFailed repeats the failed jobs of a workflow run. See GitHub.
func (g *GitHubREST) RerunFailed(ctx context.Context, runID int64) error {
	r, err := g.workflowRun(ctx, runID)
	switch {
	case err != nil:
		return err
	case r.Status != "completed":
		return ErrRunBusy
	case r.Conclusion == "success":
		return nil // somebody else repeated it
	}
	what := "/rerun-failed-jobs"
	if r.Conclusion == "startup_failure" {
		what = "/rerun" // no job of it ever failed
	}
	err = g.call(ctx, http.MethodPost, fmt.Sprintf("%s/actions/runs/%d%s", g.path, runID, what), nil, nil)
	if err != nil && refused(err) && strings.Contains(err.Error(), "already running") {
		return ErrRunBusy
	}
	return err
}

// Merge queues or merges a pull request. See GitHub.
func (g *GitHubREST) Merge(ctx context.Context, number int64, headSHA string, until time.Time) error {
	p, err := g.pull(ctx, number)
	if err != nil {
		return err
	}
	other, err := g.otherBase(ctx, &p)
	what := fmt.Sprintf("merge pull request #%d", number)
	switch {
	case err != nil:
		return err
	case other != "":
		// The change and its checks were looked at for the default branch.
		return &RefusedError{What: what, Err: fmt.Errorf("it goes to %s, which is not the default branch", other)}
	case p.Merged:
		return nil
	case p.State != "open":
		return &RefusedError{What: what, Err: errors.New("it is closed")}
	case p.Head.SHA != headSHA:
		return ErrHeadMoved
	}
	rules, err := g.branchRules(ctx)
	if err != nil {
		return err
	}
	method := ""
	if !rules.queue {
		if method, err = g.mergeMethod(ctx, rules); err != nil {
			return err
		}
	}
	if !until.IsZero() && !g.cfg.Now().Before(until) {
		return ErrTooLate
	}
	if rules.queue {
		return g.enqueue(ctx, p, headSHA)
	}
	in := map[string]any{"sha": headSHA}
	if method != "" {
		in["merge_method"] = method
	}
	err = g.call(ctx, http.MethodPut, g.pullPath(number)+"/merge", in, nil)
	switch status(err) {
	case http.StatusConflict:
		return ErrHeadMoved
	case http.StatusMethodNotAllowed:
		if strings.Contains(err.Error(), "Base branch was modified") {
			// No refusal. The next look shows what landed, and the rules say
			// after a minute whether to ask again or to rebase first.
			return errors.New("the default branch moved while GitHub merged")
		}
	}
	return err
}

// maxCompared is the most files that GitHub lists between two commits.
const maxCompared = 300

// changedSince returns the files that changed on the way to main since head left
// it, with the old names of renames. Nil means that they are too many to tell.
func (g *GitHubREST) changedSince(ctx context.Context, head, main string) ([]string, error) {
	var cmp struct {
		Files []struct {
			Name string `json:"filename"`
			Old  string `json:"previous_filename"`
		} `json:"files"`
	}
	// All files are on the first page, whatever its size.
	if err := g.get(ctx, g.path+"/compare/"+head+"..."+main+"?per_page=1", &cmp); err != nil {
		return nil, err
	}
	if len(cmp.Files) >= maxCompared {
		return nil, nil
	}
	out := []string{}
	for _, f := range cmp.Files {
		out = append(out, f.Name)
		if f.Old != "" {
			out = append(out, f.Old)
		}
	}
	return out, nil
}

func (g *GitHubREST) mergeMethod(ctx context.Context, rules branchRules) (string, error) {
	repo, err := g.facts(ctx)
	if err != nil {
		return "", err
	}
	for _, m := range []struct {
		name string
		on   *bool
	}{{"squash", repo.Squash}, {"merge", repo.Merge}, {"rebase", repo.Rebase}} {
		if (m.on == nil || *m.on) && (len(rules.methods) == 0 || slices.Contains(rules.methods, m.name)) {
			if m.on == nil && len(rules.methods) == 0 {
				return "", nil // GitHub does not show the settings to this token
			}
			return m.name, nil
		}
	}
	return "", nil
}

// graphQL sends a query, and reads its data into out unless that is nil. what
// is the query in plain words, for an answer that refuses it.
func (g *GitHubREST) graphQL(ctx context.Context, what, query string, vars map[string]any, out any) error {
	target := g.cfg.BaseURL + "/graphql"
	if base, ok := strings.CutSuffix(g.cfg.BaseURL, "/api/v3"); ok { // GitHub Enterprise Server
		target = base + "/api/graphql"
	}
	body, _, err := g.send(ctx, http.MethodPost, target, map[string]any{"query": query, "variables": vars})
	if err != nil {
		return err
	}
	var got struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		return fmt.Errorf("GitHub: %w", err)
	}
	if len(got.Errors) > 0 {
		return &RefusedError{What: what, Err: &githubauth.GitHubError{Status: http.StatusUnprocessableEntity, Message: got.Errors[0].Message}}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(got.Data, out); err != nil {
		return fmt.Errorf("GitHub: %w", err)
	}
	return nil
}

func (g *GitHubREST) enqueue(ctx context.Context, p pull, headSHA string) error {
	err := g.graphQL(ctx, "put it in the merge queue",
		`mutation($id:ID!,$head:GitObjectID!){enqueuePullRequest(input:{pullRequestId:$id,expectedHeadOid:$head}){clientMutationId}}`,
		map[string]any{"id": p.NodeID, "head": headSHA}, nil)
	if err == nil || !refused(err) {
		return err
	}
	switch now, qerr := g.queued(ctx, p.Number); {
	case qerr != nil:
	case now.Head != headSHA:
		return ErrHeadMoved
	case now.In != nil && *now.In:
		return nil // since before
	}
	return err
}

// inQueue is a pull request as the merge queue has it.
type inQueue struct {
	ID   string `json:"id"`
	Head string `json:"headRefOid"`
	In   *bool  `json:"isInMergeQueue"`
}

// queued asks whether a pull request is in the merge queue, to understand a
// refusal: what one says about that is written down nowhere. The answer may be old.
func (g *GitHubREST) queued(ctx context.Context, number int64) (inQueue, error) {
	var out struct {
		Repository struct {
			PullRequest inQueue `json:"pullRequest"`
		} `json:"repository"`
	}
	owner, name, _ := strings.Cut(g.cfg.Repository, "/")
	err := g.graphQL(ctx, "ask whether it is in the merge queue",
		`query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name){pullRequest(number:$number){id headRefOid isInMergeQueue}}}`,
		map[string]any{"owner": owner, "name": name, "number": number}, &out)
	if err == nil && out.Repository.PullRequest.ID == "" {
		err = fmt.Errorf("GitHub shows no pull request #%d", number)
	}
	return out.Repository.PullRequest, err
}

// Unqueue takes a pull request out of the merge queue. See GitHub.
func (g *GitHubREST) Unqueue(ctx context.Context, number int64) error {
	rules, err := g.branchRules(ctx)
	if err != nil || !rules.queue {
		return err
	}
	p, err := g.queued(ctx, number)
	if err != nil {
		return err
	}
	err = g.graphQL(ctx, "take it out of the merge queue", `mutation($id:ID!){dequeuePullRequest(input:{id:$id}){clientMutationId}}`, map[string]any{"id": p.ID}, nil)
	if refused(err) && p.In != nil && !*p.In {
		return nil // there was nothing to take out
	}
	return err
}

// DefaultBranchHead returns the newest commit on the default branch.
func (g *GitHubREST) DefaultBranchHead(ctx context.Context) (string, error) {
	repo, err := g.facts(ctx)
	if err != nil {
		return "", err
	}
	var b struct {
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	if err := g.get(ctx, g.path+"/branches/"+url.PathEscape(repo.DefaultBranch), &b); err != nil {
		return "", err
	}
	if b.Commit.SHA == "" {
		return "", errors.New("GitHub names no commit for the default branch")
	}
	return b.Commit.SHA, nil
}
