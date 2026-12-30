package runnertest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/run"
	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// Hub is GitHub: pull requests, checks that take their time, a merge queue
// and deploys. What takes time moves on when the clock does.
type Hub struct {
	*Calls
	Clock  *Clock
	Origin Origin

	// Queue is whether the branch rules ask for a merge queue.
	Queue bool
	// Checks says what the one check of a head comes to. It passes by default.
	Checks func(Head) run.Check
	// Deploys says what comes of the deploy of a merged commit. It works by
	// default.
	Deploys func(sha string) run.DeployState
	// How long things take.
	CheckTime, QueueTime, DeployTime time.Duration

	mu     sync.Mutex
	prs    []*pull
	merges []string
	reruns []int64
}

// Head is one commit of a pull request, and how often its check has run.
type Head struct {
	Branch  string
	SHA     string
	Nth     int // 1 for the first commit the pull request had
	Attempt int
}

type pull struct {
	run.PullRequest
	branch, title, body string
	heads               []*head
	queuedAt            time.Time
	queuedHead          string
	mergedAt            time.Time
}

type head struct {
	sha      string
	at       time.Time // when its check started
	attempts int
	runID    int64
}

var _ runner.GitHub = (*Hub)(nil)

// NewHub returns GitHub without pull requests.
func NewHub(calls *Calls, clock *Clock, origin Origin) *Hub {
	return &Hub{Calls: calls, Clock: clock, Origin: origin, CheckTime: 8 * time.Minute, QueueTime: 9 * time.Minute, DeployTime: 4 * time.Minute}
}

// Merges returns the pull requests that merged, as "#number title".
func (h *Hub) Merges() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.play()
	return append([]string(nil), h.merges...)
}

// Reruns returns the workflow runs that were repeated.
func (h *Hub) Reruns() []int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]int64(nil), h.reruns...)
}

// PRs returns how many pull requests were ever opened.
func (h *Hub) PRs() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.prs)
}

// Edit changes a pull request as a person would.
func (h *Hub) Edit(number int64, fn func(*run.PullRequest)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.play()
	fn(&h.prs[number-1].PullRequest)
}

// play moves every pull request on to now.
func (h *Hub) play() {
	now := h.Clock.Now()
	for _, p := range h.prs {
		if !p.Open {
			continue
		}
		if sha := h.Origin.Head(p.branch); sha != p.HeadSHA {
			p.HeadSHA, p.UpdatedAt = sha, now
			if p.Queued {
				p.Queued, p.Dequeued = false, true
			}
		}
		if len(p.heads) == 0 || p.heads[len(p.heads)-1].sha != p.HeadSHA {
			p.heads = append(p.heads, &head{sha: p.HeadSHA, at: now, attempts: 1, runID: p.Number*1000 + int64(len(p.heads))})
		}
		if p.Queued && now.Sub(p.queuedAt) >= h.QueueTime {
			p.Queued = false
			h.land(p, p.queuedAt.Add(h.QueueTime))
		}
	}
}

func (h *Hub) land(p *pull, at time.Time) {
	if h.Origin.Conflicts(p.HeadSHA) {
		p.Dequeued = true
		p.Dequeues++
		return
	}
	p.MergeSHA = h.Origin.Merge(p.HeadSHA, p.title)
	p.Merged, p.Open, p.mergedAt, p.UpdatedAt = true, false, at, at
	h.merges = append(h.merges, fmt.Sprintf("#%d %s", p.Number, p.title))
}

func (h *Hub) check(p *pull) run.Check {
	last := p.heads[len(p.heads)-1]
	c := run.Check{Name: "test", RunID: last.runID, JobID: last.runID*10 + int64(last.attempts), Attempt: last.attempts}
	if h.Clock.Now().Sub(last.at) < h.CheckTime {
		return c
	}
	c.Conclusion = "success"
	if h.Checks != nil {
		got := h.Checks(Head{Branch: p.branch, SHA: last.sha, Nth: len(p.heads), Attempt: last.attempts})
		if got.Conclusion != "" {
			c.Conclusion, c.Log = got.Conclusion, got.Log
		}
	}
	c.FinishedAt = last.at.Add(h.CheckTime)
	return c
}

func (h *Hub) do(name string, fn func() error) error {
	return h.Do(name, func() error {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.play()
		return fn()
	})
}

func (h *Hub) newest(branch string) *pull {
	for i := len(h.prs) - 1; i >= 0; i-- {
		if h.prs[i].branch == branch {
			return h.prs[i]
		}
	}
	return nil
}

func (h *Hub) byNumber(n int64) (*pull, error) {
	if n < 1 || n > int64(len(h.prs)) {
		return nil, &runner.RefusedError{What: "find a pull request", Err: fmt.Errorf("there is no #%d", n)}
	}
	return h.prs[n-1], nil
}

// PullRequest is for runner.GitHub.
func (h *Hub) PullRequest(_ context.Context, branch string) (out *run.PullRequest, err error) {
	err = h.do("github.PullRequest", func() error {
		p := h.newest(branch)
		if p == nil {
			return nil
		}
		pr := p.PullRequest
		if pr.Open {
			c := h.check(p)
			pr.Checks, pr.ChecksDone = []run.Check{c}, c.Conclusion != ""
			pr.Behind, pr.Conflicting = h.Origin.Behind(pr.HeadSHA), h.Origin.Conflicts(pr.HeadSHA)
		}
		out = &pr
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// OpenPullRequest is for runner.GitHub.
func (h *Hub) OpenPullRequest(_ context.Context, branch, title, body string) (out *run.PullRequest, err error) {
	err = h.do("github.OpenPullRequest", func() error {
		p := h.newest(branch)
		if p == nil || !p.Open {
			sha := h.Origin.Head(branch)
			if sha == "" {
				return &runner.RefusedError{What: "open a pull request", Err: errors.New("there is no such branch")}
			}
			p = &pull{branch: branch}
			p.Number, p.HeadSHA, p.Open, p.UpdatedAt = int64(len(h.prs)+1), sha, true, h.Clock.Now()
			h.prs = append(h.prs, p)
			h.play()
		}
		p.title, p.body = title, body
		pr := p.PullRequest
		out = &pr
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// RerunFailed is for runner.GitHub.
func (h *Hub) RerunFailed(_ context.Context, runID int64) error {
	return h.do("github.RerunFailed", func() error {
		for _, p := range h.prs {
			if len(p.heads) == 0 || p.heads[len(p.heads)-1].runID != runID {
				continue
			}
			if c := h.check(p); c.Conclusion == "" || c.Conclusion == "success" {
				return nil
			}
			last := p.heads[len(p.heads)-1]
			last.attempts++
			last.at = h.Clock.Now()
			h.reruns = append(h.reruns, runID)
		}
		return nil
	})
}

// Merge is for runner.GitHub.
func (h *Hub) Merge(_ context.Context, number int64, sha string, until time.Time) error {
	return h.do("github.Merge", func() error {
		p, err := h.byNumber(number)
		switch {
		case err != nil:
			return err
		case p.Merged || p.Queued:
			return nil
		case !p.Open:
			return &runner.RefusedError{What: "merge", Err: errors.New("it is closed")}
		case p.HeadSHA != sha:
			return runner.ErrHeadMoved
		case !until.IsZero() && !h.Clock.Now().Before(until):
			return runner.ErrTooLate
		case h.check(p).Conclusion != "success":
			h.problem("asked to merge #%d while its check says %q", number, h.check(p).Conclusion)
			return &runner.RefusedError{What: "merge", Err: errors.New("the checks have not passed")}
		}
		if h.Queue {
			p.Queued, p.Dequeued, p.queuedAt, p.queuedHead = true, false, h.Clock.Now(), sha
			return nil
		}
		if h.Origin.Conflicts(sha) {
			return &runner.RefusedError{What: "merge", Err: errors.New("it conflicts")}
		}
		h.land(p, h.Clock.Now())
		return nil
	})
}

// Unqueue is for runner.GitHub.
func (h *Hub) Unqueue(_ context.Context, number int64) error {
	return h.do("github.Unqueue", func() error {
		p, err := h.byNumber(number)
		if err == nil && p.Queued {
			p.Queued, p.Dequeued = false, true
		}
		return err
	})
}

// Deploy is for runner.GitHub.
func (h *Hub) Deploy(_ context.Context, sha string) (out run.DeployState, err error) {
	err = h.do("github.Deploy", func() error {
		out = run.DeployPending
		for _, p := range h.prs {
			if p.MergeSHA == sha && p.Merged && h.Clock.Now().Sub(p.mergedAt) >= h.DeployTime {
				out = run.DeployConfirmed
				if h.Deploys != nil {
					out = h.Deploys(sha)
				}
			}
		}
		return nil
	})
	return out, err
}

// DefaultBranchHead is for runner.GitHub.
func (h *Hub) DefaultBranchHead(context.Context) (sha string, err error) {
	err = h.do("github.DefaultBranchHead", func() error {
		sha = h.Origin.Main()
		return nil
	})
	return sha, err
}
