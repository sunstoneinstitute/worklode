package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/gitexec"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/reviewer"
)

// fakeReviews is a Worklode holding one change review.
type fakeReviews struct {
	review model.Review
	onRead func(n int, r *model.Review) // edits the review before the nth read
	reads  int
	errs   []error // what the next submits answer
	rounds []model.ReviewRoundInput
}

func (f *fakeReviews) ListReviews(_ context.Context, p model.ReviewListParams) ([]model.Review, []byte, error) {
	if !p.Waiting || !p.Open || p.Subject != "change" {
		return nil, nil, errors.New("asked for more than the waiting change reviews")
	}
	return []model.Review{f.review}, nil, nil
}

func (f *fakeReviews) GetReview(context.Context, int64) (model.Review, []byte, error) {
	f.reads++
	if f.onRead != nil {
		f.onRead(f.reads, &f.review)
	}
	return f.review, nil, nil
}

func (f *fakeReviews) SubmitReviewRound(_ context.Context, _ int64, in model.ReviewRoundInput) (model.Review, []byte, error) {
	f.rounds = append(f.rounds, in)
	if len(f.errs) > 0 {
		err := f.errs[0]
		f.errs = f.errs[1:]
		return model.Review{}, nil, err
	}
	return f.review, nil, nil
}

// hub is a directory of repositories the server can clone from.
type hub struct {
	t   *testing.T
	dir string
}

func (h hub) git(repo string, args ...string) string {
	h.t.Helper()
	out, err := gitexec.Text(filepath.Join(h.dir, repo+".git"), append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
	if err != nil {
		h.t.Fatal(err)
	}
	return out
}

// pull creates repo if it is new, commits text to a.go on a branch off main,
// and returns the pull request.
func (h hub) pull(repo string, number int64, text string) model.ReviewPull {
	h.t.Helper()
	d := filepath.Join(h.dir, repo+".git")
	write := func(s string) {
		h.t.Helper()
		if err := os.WriteFile(filepath.Join(d, "a.go"), []byte(s), 0o600); err != nil {
			h.t.Fatal(err)
		}
	}
	if _, err := os.Stat(d); err != nil {
		if err := os.MkdirAll(d, 0o700); err != nil {
			h.t.Fatal(err)
		}
		h.git(repo, "init", "-q", "-b", "main")
		h.git(repo, "config", "uploadpack.allowAnySHA1InWant", "true")
		write("first\ngone\n")
		h.git(repo, "add", "-A")
		h.git(repo, "commit", "-qm", "base")
	}
	h.git(repo, "checkout", "-q", "-B", "change", "main")
	write(text)
	h.git(repo, "commit", "-qam", "Change")
	return model.ReviewPull{ReviewHead: model.ReviewHead{Repo: repo, Number: number, HeadSHA: h.git(repo, "rev-parse", "HEAD"), BaseRef: "main"}, Title: "Change " + repo}
}

func newTestServer(t *testing.T, api reviewAPI, h hub, review func(context.Context, reviewer.Change) (*reviewer.Report, error)) (*reviewServer, *strings.Builder) {
	var log strings.Builder
	return &reviewServer{api: api, out: &log, cache: t.TempDir(), cloneURL: h.dir + "/{repo}.git", jobs: 1, review: review,
		afford: func() error { return nil }, failed: map[int64]retry{}, unsent: map[int64]model.ReviewRoundInput{}, now: time.Now}, &log
}

func blocker(line int, deleted bool) reviewer.Finding {
	return reviewer.Finding{File: "a.go", Line: line, Deleted: deleted, Title: "Broken", Detail: "d", Failure: "f", Stops: true}
}

// TestReviewServeTwoRepositories: a change over two repositories gets one
// verdict naming both heads, a fault in either stops it, and every finding is
// anchored to the line it is about.
func TestReviewServeTwoRepositories(t *testing.T) {
	t.Parallel()
	h := hub{t, t.TempDir()}
	one, two := h.pull("acme/one", 1, "first\nadded\n"), h.pull("acme/two", 2, "first\n\nlast\n")
	f := &fakeReviews{review: model.Review{ID: 5, Subject: "change", Pulls: []model.ReviewPull{one, two},
		Rounds: []model.ReviewRound{{Actor: "reviewer", Client: "agent"}},
		Threads: []model.ReviewThread{
			{ID: 11, Status: "open", Intent: "change_request", Author: "reviewer", Anchor: model.ReviewAnchor{Repo: "acme/one", Path: "a.go", Line: 2}, Messages: []model.ReviewMessage{{Body: "mine"}}},
			{ID: 12, Status: "open", Intent: "change_request", Author: "dana", Anchor: model.ReviewAnchor{Repo: "acme/one", Path: "a.go", Line: 2}, Messages: []model.ReviewMessage{{Body: "a person's"}}},
		}}}
	s, log := newTestServer(t, f, h, func(_ context.Context, c reviewer.Change) (*reviewer.Report, error) {
		if len(c.Related) != 1 {
			t.Errorf("%s: %d related changes, want the other repository's", c.Title, len(c.Related))
		}
		if c.Title == "Change acme/two" {
			if len(c.Earlier) != 0 {
				t.Errorf("acme/two got acme/one's findings: %v", c.Earlier)
			}
			return &reviewer.Report{Verdict: "changes_requested", Summary: "Two is broken.", NeedsPerson: []string{"removes a route"},
				Findings: []reviewer.Finding{blocker(2, true), {File: "b.go", Line: 1, Title: "Missing"}, {File: "a.go", Line: 2, Title: "Blank"}}}, nil
		}
		if len(c.Earlier) != 1 || c.Earlier[0].ID != 11 {
			t.Errorf("earlier findings = %v, want only the reviewer's own", c.Earlier)
		}
		return &reviewer.Report{Verdict: "approved", Summary: "One is fine.", Resolved: []int64{11}}, nil
	})
	if err := s.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(f.rounds) != 1 {
		t.Fatalf("%d rounds, want 1; log:\n%s", len(f.rounds), log)
	}
	in := f.rounds[0]
	if in.Verdict != "changes_requested" || in.Client != "agent" || len(in.Heads) != 2 || in.Heads[0] != one.ReviewHead || in.Heads[1] != two.ReviewHead {
		t.Errorf("round = %+v", in)
	}
	if len(in.Resolve) != 1 || in.Resolve[0] != 11 || len(in.NeedsPerson) != 1 {
		t.Errorf("resolve %v, needs a person %v", in.Resolve, in.NeedsPerson)
	}
	if len(in.Threads) != 1 {
		t.Fatalf("threads = %+v, want the one with a line", in.Threads)
	}
	a := in.Threads[0].Anchor
	if a.Side != "deletions" || a.AnchorText != "gone" || a.Repo != "acme/two" || len(a.BlobSHA) != 40 || in.Threads[0].Intent != "change_request" {
		t.Errorf("anchor = %+v", a)
	}
	if !strings.Contains(in.OverallNote, "One is fine.") || !strings.Contains(in.OverallNote, "b.go:1") || !strings.Contains(in.OverallNote, "a.go:2") {
		t.Errorf("a finding with no line, or on a blank one, should be in the note: %q", in.OverallNote)
	}
}

// TestReviewServeStartsOverWhenTheChangeMoves: a 409 means the commits read
// are no longer the change, so the verdict is thrown away and the new ones read.
func TestReviewServeStartsOverWhenTheChangeMoves(t *testing.T) {
	t.Parallel()
	h := hub{t, t.TempDir()}
	f := &fakeReviews{review: model.Review{ID: 5, Pulls: []model.ReviewPull{h.pull("acme/one", 1, "v1\n")}},
		errs: []error{&cli.ClientError{Status: 409}}}
	f.onRead = func(n int, r *model.Review) {
		if n == 2 {
			r.Pulls = []model.ReviewPull{h.pull("acme/one", 1, "v2\n")}
		}
	}
	var read []string
	s, _ := newTestServer(t, f, h, func(_ context.Context, c reviewer.Change) (*reviewer.Report, error) {
		b, err := os.ReadFile(filepath.Join(c.Tree, "a.go"))
		read = append(read, string(b))
		return &reviewer.Report{Verdict: "approved"}, err
	})
	if err := s.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(read) != 2 || read[1] != "v2\n" || len(f.rounds) != 2 || f.rounds[1].Heads[0].HeadSHA != f.review.Pulls[0].HeadSHA {
		t.Errorf("read %q, rounds %+v", read, f.rounds)
	}
}

// TestReviewServeNeverApprovesOnFailure: when the agent fails there is no
// verdict, and the review waits a while before the next try.
func TestReviewServeNeverApprovesOnFailure(t *testing.T) {
	t.Parallel()
	h := hub{t, t.TempDir()}
	f := &fakeReviews{review: model.Review{ID: 5, Pulls: []model.ReviewPull{h.pull("acme/one", 1, "v1\n")}}}
	calls := 0
	s, log := newTestServer(t, f, h, func(context.Context, reviewer.Change) (*reviewer.Report, error) {
		calls++
		return nil, errors.New("agent down")
	})
	now := time.Now()
	s.now = func() time.Time { return now }
	for range 2 {
		if err := s.pass(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 || len(f.rounds) != 0 || !strings.Contains(log.String(), "agent down") {
		t.Errorf("calls %d, rounds %d, log %q", calls, len(f.rounds), log)
	}
	now = now.Add(2 * time.Minute)
	if err := s.pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Errorf("calls = %d after the wait, want 2", calls)
	}
}

// TestReviewServeStopsAtTheLimit: past the month's limit no review starts, the
// reason is logged once, and the next month starts from zero.
func TestReviewServeStopsAtTheLimit(t *testing.T) {
	t.Parallel()
	h := hub{t, t.TempDir()}
	f := &fakeReviews{review: model.Review{ID: 5, Pulls: []model.ReviewPull{h.pull("acme/one", 1, "v1\n")}}}
	now := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	path := filepath.Join(t.TempDir(), "spent.json")
	open := func() *reviewBudget {
		return &reviewBudget{path: path, limit: 3, now: func() time.Time { return now }}
	}
	b := open()
	s, log := newTestServer(t, f, h, func(context.Context, reviewer.Change) (*reviewer.Report, error) {
		b.add(1.5)
		return &reviewer.Report{Verdict: "approved"}, nil
	})
	s.now, s.afford = b.now, b.check
	for i, want := range []int{1, 2, 2, 2, 3} {
		if i == 3 {
			b = open() // a restart
			s.afford = b.check
		}
		if i == 4 {
			now = now.AddDate(0, 0, 1)
		}
		if err := s.pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(f.rounds) != want {
			t.Fatalf("pass %d: %d rounds, want %d; log:\n%s", i, len(f.rounds), want, log)
		}
	}
	if n := strings.Count(log.String(), "limit is $3.00"); n != 1 {
		t.Errorf("the reason was logged %d times, want once:\n%s", n, log)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b.check() == nil {
		t.Error("an unreadable sum should stop the reviews")
	}
}

// TestReviewServeSendsAPaidVerdictAgain: when the server refuses a verdict, the
// same one is sent again without a new review, less what was settled meanwhile,
// until the change has other commits.
func TestReviewServeSendsAPaidVerdictAgain(t *testing.T) {
	t.Parallel()
	h := hub{t, t.TempDir()}
	f := &fakeReviews{errs: []error{&cli.ClientError{Status: 422}, &cli.ClientError{Status: 503}, &cli.ClientError{Status: 422}},
		review: model.Review{ID: 5, Pulls: []model.ReviewPull{h.pull("acme/one", 1, "v1\n")}, Threads: []model.ReviewThread{{ID: 11, Status: "open"}, {ID: 12, Status: "open"}}}}
	calls := 0
	s, _ := newTestServer(t, f, h, func(context.Context, reviewer.Change) (*reviewer.Report, error) {
		calls++
		return &reviewer.Report{Verdict: "approved", Resolved: []int64{11, 12}}, nil
	})
	now := time.Now()
	s.now = func() time.Time { return now }
	for i, want := range []struct{ calls, resolve int }{{1, 2}, {1, 1}, {1, 1}, {2, 1}} {
		switch i {
		case 1:
			f.review.Threads[0].Status = "resolved"
			s.afford = func() error { return errors.New("no money") } // sending costs nothing
		case 3:
			s.afford = func() error { return nil }
			f.review.Pulls = []model.ReviewPull{h.pull("acme/one", 1, "v2\n")}
		}
		if err := s.pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(f.rounds) != i+1 || calls != want.calls || len(f.rounds[i].Resolve) != want.resolve || f.rounds[i].Heads[0] != f.review.Pulls[0].ReviewHead {
			t.Fatalf("pass %d: %d reviews, rounds %+v; want %+v", i, calls, f.rounds, want)
		}
		now = now.Add(reviewResend)
	}
	if len(s.unsent) != 0 {
		t.Error("a verdict the server took should be forgotten")
	}
}

func TestCapReasons(t *testing.T) {
	t.Parallel()
	var many []string
	for i := range 25 {
		many = append(many, fmt.Sprintf("reason %d", i))
	}
	many[0] = strings.Repeat("é", 200)
	got := capReasons(many)
	if len(got) != 20 || got[19] != "6 more reasons" || got[18] != "reason 18" {
		t.Errorf("%d reasons, last two %q", len(got), got[len(got)-2:])
	}
	if want := strings.Repeat("é", 148) + "..."; got[0] != want {
		t.Errorf("long reason = %d bytes, want %d whole characters", len(got[0]), 148)
	}
	if capReasons(nil) != nil {
		t.Error("no reasons should stay none")
	}
}
