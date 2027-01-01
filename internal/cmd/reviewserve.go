package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/gitexec"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/reviewer"
)

const (
	reviewPoll = 15 * time.Second
	// reviewRetryMax is the longest wait before a failed review is tried again.
	reviewRetryMax = 30 * time.Minute
	// reviewResend is the longest wait before a verdict already paid for is
	// sent again.
	reviewResend = time.Minute
	// reviewFetchTimeout bounds the fetch of one pull request.
	reviewFetchTimeout = 5 * time.Minute
	// maxMoved is how often one pass starts over because the change moved.
	maxMoved = 3
	// maxReasons and maxReasonLen (in bytes) are the server's limits on
	// needs_person.
	maxReasons   = 20
	maxReasonLen = 300
)

// newReviewServeCmd is `lode review serve`: the reviewer agent answering the
// change reviews that wait for it (WL-1839).
func newReviewServeCmd() *cobra.Command {
	var o reviewer.Options
	var once bool
	var jobs int
	var limit float64
	var cloneURL, cache, tree string
	cmd := &cobra.Command{
		Use:         "serve [--once] [--jobs <n>]",
		Annotations: local(),
		Short:       "Run the independent reviewer agent on the change reviews that wait for it",
		Long: `Review every open change review that still needs a verdict from the signed-in
actor, and keep doing so until stopped. Sign in as the project's review_agent:
an agent may not decide its own work, so this must not be the actor that writes
the code.

Each pull request is fetched into a local cache with this machine's git
credentials, exported without history, and read by the agent, which can neither
run commands nor see anything else on this machine. The verdict is submitted for
exactly the commits that were read. A review that fails gives no verdict, never an
approval, and is tried again later.

With --monthly-limit it starts no review once this month's reviews have cost that
much. Those changes keep waiting, and a person can decide them.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if tree != "" {
				return reviewer.ServeTree(cmd.Context(), tree)
			}
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			if cache == "" {
				d, err := os.UserCacheDir()
				if err != nil {
					return err
				}
				cache = filepath.Join(d, "worklode", "review")
			}
			if err := os.MkdirAll(cache, 0o700); err != nil {
				return err
			}
			budget := &reviewBudget{path: filepath.Join(cache, "spent.json"), limit: limit, now: time.Now}
			o.Spent = budget.add
			s := &reviewServer{api: c, out: cmd.OutOrStdout(), cache: cache, cloneURL: cloneURL, jobs: max(1, jobs),
				review: func(ctx context.Context, ch reviewer.Change) (*reviewer.Report, error) {
					return reviewer.Review(ctx, ch, o)
				}, afford: budget.check, failed: map[int64]retry{}, unsent: map[int64]model.ReviewRoundInput{}, now: time.Now}
			if once {
				return s.pass(cmd.Context())
			}
			for {
				if err := s.pass(cmd.Context()); err != nil {
					s.logf("%v", err)
				}
				select {
				case <-cmd.Context().Done():
					return nil
				case <-time.After(reviewPoll):
				}
			}
		},
	}
	cmd.Flags().BoolVar(&once, "once", false, "answer what waits now, then exit")
	cmd.Flags().IntVar(&jobs, "jobs", 2, "how many reviews to run at a time")
	cmd.Flags().Float64Var(&limit, "monthly-limit", 0, "dollars the reviews may cost per calendar month (0 for no limit)")
	cmd.Flags().StringVar(&cloneURL, "clone-url", "https://github.com/{repo}.git", "where to fetch a repository from")
	cmd.Flags().StringVar(&cache, "cache", "", "directory for the fetched repositories (default in the user cache)")
	pathFlag(cmd, "cache", false)
	// Codex starts this to read the tree under review. Nobody types it.
	cmd.Flags().StringVar(&tree, reviewer.TreeFlag, "", "only serve the reviewer's file tools for this directory, over MCP on standard input and output")
	pathFlag(cmd, reviewer.TreeFlag, false)
	if err := cmd.Flags().MarkHidden(reviewer.TreeFlag); err != nil {
		panic(err)
	}
	addReviewerFlags(cmd, &o)
	return cmd
}

// reviewAPI is what the server asks of Worklode.
type reviewAPI interface {
	ListReviews(ctx context.Context, p model.ReviewListParams) ([]model.Review, []byte, error)
	GetReview(ctx context.Context, id int64) (model.Review, []byte, error)
	SubmitReviewRound(ctx context.Context, id int64, in model.ReviewRoundInput) (model.Review, []byte, error)
}

type retry struct {
	n  int
	at time.Time
}

type reviewServer struct {
	api      reviewAPI
	out      io.Writer
	cache    string
	cloneURL string
	jobs     int
	review   func(context.Context, reviewer.Change) (*reviewer.Report, error)
	afford   func() error // an error while no review may start
	now      func() time.Time

	fetch sync.Mutex // one git fetch at a time: two would race on a repository's lock files

	mu     sync.Mutex // guards out and what follows
	failed map[int64]retry
	// unsent are the verdicts the server did not take, by review. Reading a
	// change costs money and sending a verdict does not, so the same commits
	// are not read twice.
	unsent map[int64]model.ReviewRoundInput
	broke  string // why no review may start, as last logged
}

func (s *reviewServer) logf(format string, a ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fmt.Fprintf(s.out, "%s "+format+"\n", append([]any{s.now().Format(time.TimeOnly)}, a...)...)
}

// pass answers every review that waits now. A review that fails is logged and
// tried again later, and does not hold up the others.
func (s *reviewServer) pass(ctx context.Context) error {
	list, _, err := s.api.ListReviews(ctx, model.ReviewListParams{Subject: "change", Open: true, Waiting: true})
	if err != nil {
		return fmt.Errorf("list the waiting reviews: %w", err)
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, s.jobs)
	for _, r := range list {
		s.mu.Lock()
		wait := s.now().Before(s.failed[r.ID].at)
		s.mu.Unlock()
		if wait {
			continue
		}
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			err := s.answer(ctx, r.ID)
			s.mu.Lock()
			if err == nil {
				delete(s.failed, r.ID)
			} else {
				f, most := s.failed[r.ID], reviewRetryMax
				if _, ok := s.unsent[r.ID]; ok {
					most = reviewResend
				}
				s.failed[r.ID] = retry{f.n + 1, s.now().Add(min(time.Minute<<min(f.n, 10), most))}
			}
			s.mu.Unlock()
			if err != nil {
				s.logf("review %d: %v", r.ID, err)
			}
		})
	}
	wg.Wait()
	return nil
}

// mayStart reports whether there is money for a review, and logs the reason
// once when there is not.
func (s *reviewServer) mayStart() bool {
	why := ""
	if err := s.afford(); err != nil {
		why = err.Error()
	}
	s.mu.Lock()
	say := why != "" && why != s.broke
	s.broke = why
	s.mu.Unlock()
	if say {
		s.logf("%s", why)
	}
	return why == ""
}

// answer reviews one change and submits the verdict, starting over when the
// change moved in the meantime.
func (s *reviewServer) answer(ctx context.Context, id int64) error {
	for range maxMoved {
		rev, _, err := s.api.GetReview(ctx, id)
		if err != nil {
			return err
		}
		if len(rev.Pulls) == 0 || rev.ClosedAt != nil {
			return nil
		}
		s.mu.Lock()
		in, ok := s.unsent[id]
		s.mu.Unlock()
		if ok = ok && sameHeads(in.Heads, rev.Pulls); !ok {
			if !s.mayStart() {
				return nil
			}
			if in, err = s.round(ctx, rev); err != nil {
				return err
			}
		}
		in.Resolve = slices.DeleteFunc(slices.Clone(in.Resolve), func(id int64) bool { return !stillOpen(rev, id) })
		s.mu.Lock()
		s.unsent[id] = in
		s.mu.Unlock()
		_, _, err = s.api.SubmitReviewRound(ctx, id, in)
		if apiErr := (*cli.ClientError)(nil); errors.As(err, &apiErr) && apiErr.Status == 409 {
			s.logf("review %d: the change moved, reading it again", id)
			continue
		}
		if err != nil {
			return fmt.Errorf("submit the verdict: %w", err)
		}
		s.mu.Lock()
		delete(s.unsent, id)
		s.mu.Unlock()
		s.logf("review %d: %s (%d findings)", id, in.Verdict, len(in.Threads))
		return nil
	}
	return errors.New("the change keeps moving")
}

// sameHeads reports whether a verdict on heads covers exactly pulls.
func sameHeads(heads []model.ReviewHead, pulls []model.ReviewPull) bool {
	return slices.EqualFunc(heads, pulls, func(h model.ReviewHead, p model.ReviewPull) bool { return h == p.ReviewHead })
}

func stillOpen(rev model.Review, thread int64) bool {
	return slices.ContainsFunc(rev.Threads, func(t model.ReviewThread) bool { return t.ID == thread && t.Status == "open" })
}

// loaded is one pull request ready for the agent.
type loaded struct {
	pull   model.ReviewPull
	change reviewer.Change
	repo   string // the cached repository
}

// round reviews every pull request of rev and adds the outcomes up.
func (s *reviewServer) round(ctx context.Context, rev model.Review) (model.ReviewRoundInput, error) {
	in := model.ReviewRoundInput{Verdict: "approved", Client: "agent"}
	dir, err := os.MkdirTemp("", "lode-review-")
	if err != nil {
		return in, err
	}
	defer os.RemoveAll(dir)
	var ls []loaded
	for i, p := range rev.Pulls {
		l, err := s.load(ctx, p, filepath.Join(dir, fmt.Sprint(i)))
		if err != nil {
			return in, fmt.Errorf("read %s#%d: %w", p.Repo, p.Number, err)
		}
		ls = append(ls, l)
		in.Heads = append(in.Heads, p.ReviewHead)
	}
	var notes []string
	for i, l := range ls {
		for j, o := range ls {
			if j != i {
				l.change.Related = append(l.change.Related, reviewer.Related{Repo: o.pull.Repo, Title: o.pull.Title, Diff: o.change.Diff})
			}
		}
		l.change.Earlier = ownFindings(rev, l.pull.Repo)
		r, err := s.review(ctx, l.change)
		if errors.Is(err, reviewer.ErrEmptyChange) {
			notes = append(notes, fmt.Sprintf("%s#%d changes nothing to review.", l.pull.Repo, l.pull.Number))
			continue
		}
		if err != nil {
			return in, fmt.Errorf("review %s#%d: %w", l.pull.Repo, l.pull.Number, err)
		}
		if r.Verdict != "approved" {
			in.Verdict = r.Verdict
		}
		in.Resolve = append(in.Resolve, r.Resolved...)
		for _, n := range r.NeedsPerson {
			if !slices.Contains(in.NeedsPerson, n) {
				in.NeedsPerson = append(in.NeedsPerson, n)
			}
		}
		notes = append(notes, r.Summary)
		for _, f := range r.Findings {
			t, ok := l.thread(f)
			if !ok {
				notes = append(notes, fmt.Sprintf("%s:%d %s", f.File, f.Line, findingBody(f)))
				continue
			}
			in.Threads = append(in.Threads, t)
		}
	}
	in.NeedsPerson = capReasons(in.NeedsPerson)
	in.OverallNote = strings.Join(notes, "\n\n")
	return in, nil
}

// capReasons fits the reasons for a person's approval into what the server
// accepts. It shortens and folds, and never drops the need for a person.
func capReasons(rs []string) []string {
	for i, r := range rs {
		if len(r) > maxReasonLen {
			cut := maxReasonLen - len("...")
			for !utf8.RuneStart(r[cut]) {
				cut--
			}
			rs[i] = r[:cut] + "..."
		}
	}
	if len(rs) > maxReasons {
		more := len(rs) - maxReasons + 1
		rs = append(rs[:maxReasons-1], fmt.Sprintf("%d more reasons", more))
	}
	return rs
}

// ownFindings are the open change requests the reviewer itself left in repo.
func ownFindings(rev model.Review, repo string) []reviewer.Earlier {
	own := map[string]bool{}
	for _, r := range rev.Rounds {
		if r.Client == "agent" {
			own[r.Actor] = true
		}
	}
	var out []reviewer.Earlier
	for _, t := range rev.Threads {
		if t.Status == "open" && t.Intent == "change_request" && own[t.Author] && cmp.Or(t.Anchor.Repo, repo) == repo && len(t.Messages) > 0 {
			out = append(out, reviewer.Earlier{ID: t.ID, File: t.Anchor.Path, Line: t.Anchor.Line, Text: t.Messages[0].Body})
		}
	}
	return out
}

// load fetches a pull request's head and base branch into the cache and
// exports the head into dir.
func (s *reviewServer) load(ctx context.Context, p model.ReviewPull, dir string) (loaded, error) {
	l := loaded{pull: p, repo: filepath.Join(s.cache, filepath.FromSlash(p.Repo)+".git")}
	if !filepath.IsLocal(filepath.FromSlash(p.Repo)) {
		return l, fmt.Errorf("%q is not a repository name", p.Repo)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return l, err
	}
	s.fetch.Lock()
	defer s.fetch.Unlock()
	ctx, cancel := context.WithTimeout(ctx, reviewFetchTimeout)
	defer cancel()
	if _, err := os.Stat(filepath.Join(l.repo, "HEAD")); err != nil {
		if err := os.MkdirAll(l.repo, 0o700); err != nil {
			return l, err
		}
		if err := gitexec.Run(l.repo, "init", "-q", "--bare"); err != nil {
			return l, err
		}
	}
	base := "refs/worklode/base/" + p.BaseRef
	fetch := gitexec.CmdContext(ctx, l.repo, "fetch", "-q", "--no-tags", "--end-of-options",
		strings.ReplaceAll(s.cloneURL, "{repo}", p.Repo), p.HeadSHA, "+refs/heads/"+p.BaseRef+":"+base)
	if out, err := fetch.CombinedOutput(); err != nil {
		return l, fmt.Errorf("fetch: %w: %s", err, strings.TrimSpace(string(out)))
	}
	c, err := reviewer.Load(ctx, l.repo, base, p.HeadSHA, dir)
	if err != nil {
		return l, err
	}
	c.Title, c.Body = p.Title, c.Title+"\n\n"+c.Body
	l.change = c
	return l, nil
}

// thread anchors a finding to its line, or reports false when the file has no
// such line, as for a fault in something the change left out, or a blank one,
// which the server takes no thread on.
func (l loaded) thread(f reviewer.Finding) (model.OpenThreadInput, bool) {
	a := model.ReviewAnchor{Repo: l.pull.Repo, Path: f.File, Side: "additions", Line: f.Line}
	rev := l.pull.HeadSHA
	if f.Deleted {
		a.Side = "deletions"
		mb, err := gitexec.Text(l.repo, "merge-base", "refs/worklode/base/"+l.pull.BaseRef, rev)
		if err != nil {
			return model.OpenThreadInput{}, false
		}
		rev = mb
	}
	blob, err := gitexec.Text(l.repo, "rev-parse", "--verify", "--end-of-options", rev+":"+f.File)
	if err != nil {
		return model.OpenThreadInput{}, false
	}
	text, err := gitexec.Bytes(l.repo, "cat-file", "blob", blob)
	lines := fileLines(string(text))
	if err != nil || f.Line < 1 || f.Line > len(lines) || strings.TrimSpace(lines[f.Line-1]) == "" {
		return model.OpenThreadInput{}, false
	}
	a.BlobSHA, a.AnchorText = blob, lines[f.Line-1]
	intent := "note"
	if f.Stops {
		intent = "change_request"
	}
	return model.OpenThreadInput{Anchor: a, Intent: intent, Body: findingBody(f)}, true
}

func findingBody(f reviewer.Finding) string {
	return fmt.Sprintf("**%s**\n\n%s\n\nWhat goes wrong: %s", f.Title, f.Detail, f.Failure)
}
