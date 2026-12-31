package runnertest

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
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
	// UpToDate is whether they ask for a pull request on top of the newest
	// default branch.
	UpToDate bool
	// Meanwhile is called while GitHub merges without a queue. When it says true,
	// something else has landed in that moment, and GitHub does not merge.
	Meanwhile func() bool
	// TooMany has a pull request have more comments than anybody reads. Blind
	// is why GitHub does not say, when asked for them, who may write.
	TooMany bool
	Blind   string
	// Lags is whether GitHub does not show yet that the default branch has what
	// has just merged.
	Lags func() bool
	// Checks says what the one check of a head comes to. It passes by default.
	Checks func(Head) run.Check
	// Deploys says what comes of the deploy of a merged commit, by how often it
	// was tried. It works by default.
	Deploys func(sha string, try int) run.DeployState
	// NoDeploys is why GitHub shows nobody how a deploy does. Optional.
	NoDeploys error
	// How long things take. Hears is how long Worklode takes to hear of a push.
	CheckTime, QueueTime, DeployTime, Hears time.Duration

	// Readers may write comments and nothing else. Everybody else may write to
	// the repository.
	Readers []string
	// NoDraft and NoReady are whether GitHub refuses the runner to make a pull
	// request a draft, or ready.
	NoDraft, NoReady bool
	// OneLogin is whether the runner and the persons have the same login.
	OneLogin bool
	// Late is whether GitHub's list of events is behind: it does not show yet who
	// made something a draft, or ready, the last time, nor what the merge queue
	// has. Optional.
	Late func() bool
	// NoUnqueue is whether GitHub refuses the runner to take a pull request out
	// of the merge queue. TooLate is whether it says that it does, and merges it.
	NoUnqueue bool
	TooLate   func() bool
	// Owners is whether GitHub asks somebody for a review of what is made ready,
	// and SkipsDrafts whether the check does not run before that.
	Owners, SkipsDrafts bool
	// Deletes is whether GitHub deletes the branch of what merged.
	Deletes bool
	// Slow is whether a pull request does not show the newest push yet. Optional.
	Slow func() bool
	// NeedsReview is whether the branch rules ask for the commit status of the
	// review gate.
	NeedsReview bool

	mu       sync.Mutex
	prs      []*pull
	merges   []string
	landings []Landing
	reruns   []int64
	reviewed map[string]string // the status of the review gate, by commit
	enforced bool              // whether nothing may merge that it does not approve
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
	openedAt            time.Time
	heads               []*head
	queuedAt            time.Time
	queuedHead          string
	mergedAt            time.Time
	redeploys           []time.Time
	says                []word
	order               string          // who has told GitHub to merge it once its checks pass
	by                  string          // who ordered the merge it is queued for
	approved, saw       string          // who approved it, and at which commit
	turned, before      runner.Turned   // by whom it was made a draft or ready last, and the time before
	listed              run.PullRequest // as the list of events last showed it
}

// word is what somebody wrote on a pull request.
type word struct {
	run.Comment
	asks bool // for changes
}

type head struct {
	sha      string
	nth      int       // of the commits the pull request had, by when each came first
	at       time.Time // when its check started
	pushed   time.Time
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

// Say is somebody writing on a pull request. With asks set it requests changes.
func (h *Hub) Say(number int64, by, text string, asks bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	p := h.prs[number-1]
	p.says = append(p.says, word{run.Comment{By: by, At: h.Clock.Now(), Text: text}, asks})
	if asks {
		p.ReviewOpen = true
	}
}

// Body is the text of a pull request.
func (h *Hub) Body(number int64) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.prs[number-1].body
}

// Disown makes a pull request one that somebody else opened.
func (h *Hub) Disown(number int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.prs[number-1].OpenedBy = Opener
}

// OpenAs is a person opening a pull request for a branch, if it has none, and
// says whether they could.
func (h *Hub) OpenAs(branch, title string, draft bool) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if p := h.newest(branch); p != nil && p.Open || h.Origin.Head(branch) == "" {
		return false
	}
	p := h.open(branch)
	p.title, p.Draft, p.OpenedBy = title, draft, Opener
	return true
}

// open is a new pull request, as a draft.
func (h *Hub) open(branch string) *pull {
	p := &pull{branch: branch, openedAt: h.Clock.Now()}
	p.Number, p.HeadSHA, p.Open, p.Draft, p.UpdatedAt = int64(len(h.prs)+1), h.Origin.Head(branch), true, true, p.openedAt
	h.prs = append(h.prs, p)
	h.play()
	return p
}

// MergeAs is a person making a pull request ready and merging it.
func (h *Hub) MergeAs(number int64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	p := h.prs[number-1]
	h.setDraft(p, false, Somebody)
	p.by = Somebody
	h.land(p, h.Clock.Now())
}

// SetDraftAs is a person making a pull request a draft, or ready.
func (h *Hub) SetDraftAs(number int64, draft bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.play()
	h.setDraft(h.prs[number-1], draft, Somebody)
}

// setDraft takes back an order to merge what becomes a draft, for good. It
// leaves that in the merge queue.
func (h *Hub) setDraft(p *pull, draft bool, by string) {
	if !p.Open || p.Draft == draft {
		return
	}
	at := h.Clock.Now()
	if !at.After(p.UpdatedAt) {
		at = p.UpdatedAt.Add(time.Second)
	}
	if h.OneLogin {
		by = "carol"
	}
	p.before, p.turned = p.turned, runner.Turned{Draft: draft, At: at, By: by, Us: by == TheRun || h.OneLogin, Shared: h.OneLogin}
	if p.Draft, p.UpdatedAt = draft, at; draft {
		p.order = ""
		return
	}
	p.ReviewOpen = p.ReviewOpen || h.Owners
	if h.SkipsDrafts {
		p.heads[len(p.heads)-1].at = p.UpdatedAt
	}
}

// Arm is a person telling GitHub to merge a pull request once its checks pass,
// which it does not do for a draft. Nobody, "", takes that back.
func (h *Hub) Arm(number int64, by string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.play()
	p := h.prs[number-1]
	if p.order = by; p.Draft {
		p.order = ""
	}
	h.armed(p)
}

// Approve is a person approving a pull request.
func (h *Hub) Approve(number int64, by string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.play()
	p := h.prs[number-1]
	p.approved, p.saw = by, p.HeadSHA
}

// armed merges a pull request that a person has told GitHub to merge, if its
// checks have passed. A push by the runner takes nothing back.
func (h *Hub) armed(p *pull) {
	if !p.Open || p.Queued || p.order == "" || h.check(p).Conclusion != "success" {
		return
	}
	at := h.check(p).FinishedAt
	p.by = p.order
	if p.order = ""; h.Queue && p.OtherBase == "" {
		p.Queued, p.Dequeued, p.queuedAt, p.queuedHead = true, false, at, p.HeadSHA
		return
	}
	h.land(p, at)
}

// Yes is for runner.GitHub.
func (h *Hub) Yes(_ context.Context, branch string, number int64) (out runner.Yes, err error) {
	err = h.do("github.Yes", func() error {
		p, err := h.find(branch, number)
		if err != nil || p == nil {
			return err
		}
		out = runner.Yes{Number: p.Number, HeadSHA: p.HeadSHA, OpenedAt: p.openedAt, OpenedBy: p.OpenedBy, Open: p.Open, Merged: p.Merged, Draft: p.Draft}
		if p.Open && p.OpenedBy == "" {
			out.Armed, out.Queued = p.order, p.listed.Queued
			if p.saw == p.HeadSHA {
				out.Approved = p.approved
			}
		}
		return nil
	})
	return out, err
}

// SetDraft is for runner.GitHub.
func (h *Hub) SetDraft(_ context.Context, number int64, draft bool) error {
	return h.do("github.SetDraft", func() error {
		p, err := h.byNumber(number)
		if err == nil && (draft && h.NoDraft || !draft && h.NoReady) {
			return &runner.RefusedError{What: "make it a draft, or ready", Err: errors.New("Resource not accessible by integration")} //nolint:staticcheck // GitHub's own words
		}
		if err == nil && !p.Open {
			err = errors.New("it is not open any more")
		}
		if err == nil {
			h.setDraft(p, draft, TheRun)
		}
		return err
	})
}

// Turned says who made a pull request a draft, or ready, the last time.
func (h *Hub) Turned(_ context.Context, number int64) (out runner.Turned, err error) {
	err = h.do("github.Turned", func() error {
		p, err := h.byNumber(number)
		if err == nil {
			out = p.turned
			if h.Late != nil && h.Late() {
				out = p.before
			}
		}
		return err
	})
	return out, err
}

// Standing is for runner.Reviews.
func (h *Hub) Standing(_ context.Context, number int64) (out runner.Standing, err error) {
	err = h.do("github.Standing", func() error {
		p, err := h.byNumber(number)
		if err != nil {
			return err
		}
		out = runner.Standing{Open: p.Open, HeadSHA: p.HeadSHA, Branch: p.branch, Author: cmp.Or(p.OpenedBy, "bot"), Own: p.OpenedBy == "", Body: p.body, Merged: p.Merged, MergeSHA: p.MergeSHA}
		if h.Lags != nil && h.Lags() {
			out.MergeSHA = ""
		}
		for _, w := range p.says {
			if w.asks && !slices.Contains(h.Readers, w.By) {
				out.By, out.At = w.By, w.At
			}
		}
		return nil
	})
	return out, err
}

// Comments is for runner.Reviews.
func (h *Hub) Comments(_ context.Context, number int64, since time.Time) (out runner.Heard, err error) {
	err = h.do("github.Comments", func() error {
		p, err := h.byNumber(number)
		if err != nil {
			return err
		}
		if h.TooMany {
			return &runner.RefusedError{What: fmt.Sprintf("#%d has more comments than this runner reads", number), Err: errors.New("the answer is too long")}
		}
		for _, w := range p.says {
			switch {
			case !w.At.After(since):
			case h.Blind != "":
				out.Blind = h.Blind
			case slices.Contains(h.Readers, w.By):
				out.Others++
			default:
				out.Comments = append(out.Comments, w.Comment)
			}
		}
		return nil
	})
	return out, err
}

// play moves every pull request on to now.
func (h *Hub) play() {
	now := h.Clock.Now()
	for _, p := range h.prs {
		if !p.Open {
			continue
		}
		if sha := h.Origin.Head(p.branch); sha != p.HeadSHA && (h.Slow == nil || !h.Slow()) {
			p.HeadSHA, p.UpdatedAt = sha, now
			if p.Queued {
				p.Queued, p.Dequeued = false, true
			}
		}
		if len(p.heads) == 0 || p.heads[len(p.heads)-1].sha != p.HeadSHA {
			nth := len(p.heads) + 1
			if i := slices.IndexFunc(p.heads, func(h *head) bool { return h.sha == p.HeadSHA }); i >= 0 {
				nth = p.heads[i].nth // somebody put it back, and its checks run again
			}
			p.heads = append(p.heads, &head{sha: p.HeadSHA, nth: nth, at: now, pushed: now, attempts: 1, runID: p.Number*1000 + int64(len(p.heads))})
		}
		h.armed(p)
		if p.Queued && now.Sub(p.queuedAt) >= h.QueueTime {
			p.Queued = false
			h.land(p, p.queuedAt.Add(h.QueueTime))
		}
	}
	for _, p := range h.prs {
		if h.Late == nil || !h.Late() {
			p.listed = p.PullRequest
		}
	}
}

func (h *Hub) land(p *pull, at time.Time) {
	if h.Origin.Conflicts(p.HeadSHA) {
		p.Dequeued = true
		p.Dequeues++
		return
	}
	if p.OtherBase == "" {
		p.MergeSHA = h.Origin.Merge(p.HeadSHA, p.title)
	} else {
		p.MergeSHA = hash([]any{p.OtherBase, p.HeadSHA})
	}
	p.Merged, p.Open, p.mergedAt, p.UpdatedAt = true, false, at, at
	h.merges = append(h.merges, fmt.Sprintf("#%d %s", p.Number, p.title))
	h.landings = append(h.landings, Landing{Number: p.Number, Branch: p.branch, Base: p.OtherBase, HeadSHA: p.HeadSHA, By: p.by, At: at})
	if h.Deletes && h.Origin.Head(p.branch) == p.HeadSHA {
		h.Origin.Delete(p.branch)
	}
}

func (h *Hub) check(p *pull) run.Check {
	last := p.heads[len(p.heads)-1]
	c := run.Check{Name: "test", RunID: last.runID, JobID: last.runID*10 + int64(last.attempts), Attempt: last.attempts}
	if p.Draft && h.SkipsDrafts {
		return run.Check{Name: "test"} // it is required, and nobody has reported it
	}
	if h.Clock.Now().Sub(last.at) < h.CheckTime {
		return c
	}
	c.Conclusion = "success"
	if h.Checks != nil {
		got := h.Checks(Head{Branch: p.branch, SHA: last.sha, Nth: last.nth, Attempt: last.attempts})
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

// find is the pull request number, or the newest one of branch when that is
// zero, or nil.
func (h *Hub) find(branch string, number int64) (*pull, error) {
	if number != 0 {
		return h.byNumber(number)
	}
	return h.newest(branch), nil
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
func (h *Hub) PullRequest(_ context.Context, branch string, number int64) (out *run.PullRequest, err error) {
	err = h.do("github.PullRequest", func() error {
		p, err := h.find(branch, number)
		if err != nil || p == nil {
			return err
		}
		pr, l := p.PullRequest, p.listed
		pr.Queued, pr.Dequeued, pr.Dequeues = l.Queued, l.Dequeued, l.Dequeues
		if pr.OpenedBy != "" { // the runner asks for no more
			pr.Queued, pr.Dequeued = false, false
		} else if pr.Open {
			c := h.check(p)
			pr.Checks, pr.ChecksDone = []run.Check{c}, c.Conclusion != ""
			if h.NeedsReview {
				pr.ReviewStatus = cmp.Or(h.reviewed[pr.HeadSHA], "pending")
			}
			pr.Behind, pr.Conflicting = h.Origin.Behind(pr.HeadSHA), h.Origin.Conflicts(pr.HeadSHA)
			if pr.Queue, pr.Outdated = h.Queue, h.UpToDate && pr.Behind; !h.Queue && pr.ChecksDone {
				pr.Main, pr.Since = h.Origin.Main(), h.Origin.Since(pr.HeadSHA)
			}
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
func (h *Hub) OpenPullRequest(_ context.Context, branch, title, body string, own runner.Own) (out *run.PullRequest, err error) {
	err = h.do("github.OpenPullRequest", func() error {
		p, err := h.find(branch, own.Number)
		if err != nil {
			return err
		}
		if p != nil && !p.Open && own.Is(p.Number, p.HeadSHA, p.openedAt) {
			pr := p.PullRequest
			out = &pr
			return nil
		}
		if p == nil || !p.Open {
			if h.Origin.Head(branch) == "" {
				return &runner.RefusedError{What: "open a pull request", Err: errors.New("there is no such branch")}
			}
			p = h.open(branch)
		}
		if p.OpenedBy == "" {
			p.title, p.body = title, body
		}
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
			if runID == deployRun+p.Number {
				if state, _ := h.deployed(p); state != run.DeployFailed {
					h.problem("the deploy of #%d is repeated while it is %s", p.Number, state)
				}
				p.redeploys = append(p.redeploys, h.Clock.Now())
				return nil
			}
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
		case p.OtherBase != "":
			return &runner.RefusedError{What: "merge", Err: errors.New("it goes to another branch")}
		case p.Merged || p.Queued:
			return nil
		case !p.Open:
			return &runner.RefusedError{What: "merge", Err: errors.New("it is closed")}
		case p.HeadSHA != sha:
			return runner.ErrHeadMoved
		case p.Draft:
			return &runner.RefusedError{What: "merge", Err: errors.New("Pull Request is still a draft")} //nolint:staticcheck // GitHub's own words
		case !until.IsZero() && !h.Clock.Now().Before(until):
			return runner.ErrTooLate
		case h.check(p).Conclusion != "success":
			h.problem("asked to merge #%d while its check says %q", number, h.check(p).Conclusion)
			return &runner.RefusedError{What: "merge", Err: errors.New("the checks have not passed")}
		case p.DeployOrder == "pending":
			h.problem("asked to merge #%d while its deploy order is pending", number)
			return &runner.RefusedError{What: "merge", Err: errors.New("a required status is pending")}
		case (h.NeedsReview || h.enforced) && h.reviewed[sha] != "success":
			h.problem("asked to merge #%d while its review is %q", number, h.reviewed[sha])
			return &runner.RefusedError{What: "merge", Err: errors.New("the status worklode/review is not a success")}
		}
		p.by = TheRun
		if h.Queue && p.OtherBase == "" {
			p.Queued, p.Dequeued, p.queuedAt, p.queuedHead = true, false, h.Clock.Now(), sha
			return nil
		}
		if h.Origin.Conflicts(sha) {
			return &runner.RefusedError{What: "merge", Err: errors.New("it conflicts")}
		}
		if h.UpToDate && h.Origin.Behind(sha) {
			return &runner.RefusedError{What: "merge", Err: errors.New("the head branch is not up to date with the base branch")}
		}
		if mine, theirs := slices.Sorted(maps.Keys(h.Origin.Files(p.branch))), h.Origin.Since(sha); untested(mine, theirs) {
			h.problem("asked to merge #%d with %v, and its checks never saw %v", number, mine, theirs)
		}
		if h.Meanwhile != nil && h.Meanwhile() {
			return errors.New("the default branch moved while GitHub merged")
		}
		h.land(p, h.Clock.Now())
		return nil
	})
}

// untested is whether two changes may break each other although each one passed
// its checks alone.
func untested(mine, theirs []string) bool {
	code := func(f string) bool { return !strings.HasSuffix(f, ".md") }
	both := func(f string) bool { return slices.Contains(theirs, f) }
	return slices.ContainsFunc(mine, both) || slices.ContainsFunc(mine, code) && slices.ContainsFunc(theirs, code)
}

// Unqueue is for runner.GitHub.
func (h *Hub) Unqueue(_ context.Context, number int64) error {
	return h.do("github.Unqueue", func() error {
		p, err := h.byNumber(number)
		if err == nil && h.NoUnqueue && p.Queued {
			return &runner.RefusedError{What: "take it out of the merge queue", Err: errors.New("Resource not accessible by integration")} //nolint:staticcheck // GitHub's own words
		}
		if err == nil && p.Queued {
			if p.Queued, p.Dequeued = false, true; h.TooLate != nil && h.TooLate() {
				h.land(p, h.Clock.Now())
			}
		}
		return err
	})
}

// Deploy is for runner.GitHub.
func (h *Hub) Deploy(_ context.Context, sha string) (out runner.Deploy, err error) {
	err = h.do("github.Deploy", func() error {
		if h.NoDeploys != nil {
			return &runner.RefusedError{What: "read the deployments", Err: h.NoDeploys}
		}
		out.State = run.DeployPending
		later := false
		for _, p := range h.prs { // each merged after the one before it
			if !p.Merged {
				continue
			}
			own := p.MergeSHA == sha
			if !own && !later {
				continue
			}
			state, c := h.deployed(p)
			switch {
			case own:
				out.State, out.Run, later = state, c, true
			case out.State == run.DeployConfirmed:
				out.Newer = true
			default:
				out.State, out.Newer = state, true
			}
		}
		return nil
	})
	return out, err
}

// deployed is how the deploy of a merge does, and its workflow run once it has
// failed.
func (h *Hub) deployed(p *pull) (run.DeployState, *run.Check) {
	began, try := p.mergedAt, 1
	if n := len(p.redeploys); n > 0 {
		began, try = p.redeploys[n-1], n+1
	}
	if h.Clock.Now().Sub(began) < h.DeployTime {
		return run.DeployPending, nil
	}
	if h.Deploys == nil {
		return run.DeployConfirmed, nil
	}
	state := h.Deploys(p.MergeSHA, try)
	if state != run.DeployFailed {
		return state, nil
	}
	return state, &run.Check{
		Name: "deploy", RunID: deployRun + p.Number, JobID: deployRun + p.Number, Attempt: try, Conclusion: "failure",
		Log: "the server does not start", FinishedAt: began.Add(h.DeployTime),
	}
}

// deployRun is where the workflow runs of deploys begin to count.
const deployRun = 1_000_000

// Redeploys is how many deploys were repeated.
func (h *Hub) Redeploys() (n int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, p := range h.prs {
		n += len(p.redeploys)
	}
	return n
}

// Landed is for runner.GitHub.
func (h *Hub) Landed(_ context.Context, number int64) (at time.Time, files []run.DiffFile, err error) {
	err = h.do("github.Landed", func() error {
		p, err := h.byNumber(number)
		if err != nil {
			return err
		}
		at = p.mergedAt
		for _, name := range slices.Sorted(maps.Keys(h.Origin.At(p.HeadSHA))) {
			files = append(files, run.DiffFile{Path: name, Status: "A"})
		}
		return nil
	})
	return at, files, err
}

// DefaultBranchHead is for runner.GitHub.
func (h *Hub) DefaultBranchHead(context.Context) (sha string, err error) {
	err = h.do("github.DefaultBranchHead", func() error {
		sha = h.Origin.Main()
		return nil
	})
	return sha, err
}
