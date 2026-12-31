package runner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
)

// A person answers a run on its pull request: with a review that requests
// changes, the next run goes on with it. So it does when somebody asks for
// changes in Worklode, which the server says (askedAgain). The server knows which
// pull requests runs have opened and since when nothing was answered. The runner
// looks at each of them on GitHub before it asks for a task, and names those that
// were sent back. What the people wrote goes to the agent as their words and not
// as the runner's.

// standingEvery is how old what is known of an earlier run's pull request may
// get.
const standingEvery = 5 * time.Minute

// closedEvery is the same for one that somebody closed without merging it: it
// may be opened again.
const closedEvery = time.Hour

// standing is what GitHub last said about one.
type standing struct {
	Standing
	at time.Time
}

// sentBack returns the pull requests of earlier runs that a person wants
// changed. While GitHub does not answer it fails, because without the answer a
// new task would be taken before one that somebody waits for. One pull request
// that cannot be read again and again is left out.
func (r *Runner) sentBack(ctx context.Context) ([]model.SentBack, error) {
	var out []model.SentBack
	for _, p := range r.leftOpen() {
		if !p.GoOn {
			continue // this run may not take it
		}
		got, err := r.standing(ctx, p.Number)
		if err != nil {
			return nil, err
		}
		if got == nil || !got.Open {
			continue
		}
		by, at := got.By, got.At
		if by == "" || !at.After(p.Since) {
			q := askedAgain(p)
			if q == nil {
				continue
			}
			by, at = q.By, q.At
		}
		if why := got.notOurs(p.Branch, p.HeadSHA); why != "" {
			r.sayErr(fmt.Sprintf("back %d", p.Number), fmt.Errorf("%s: %s requested changes on #%d, and it stays with a person: %s", p.Task, by, p.Number, why))
			continue
		}
		out = append(out, model.SentBack{Repo: p.Repo, Number: p.Number, HeadSHA: got.HeadSHA, By: by, At: at})
	}
	return out, nil
}

// leftOpen returns the pull requests that runs left to a person, as far as this
// runner can look at them.
func (r *Runner) leftOpen() (out []model.RunPullRequest) {
	if _, ok := r.cfg.GitHub.(Reviews); !ok {
		return nil
	}
	r.set(func() { out = slices.Clone(r.left) })
	return slices.DeleteFunc(out, func(p model.RunPullRequest) bool { return r.isForeign(p.Repo) || p.Number == 0 })
}

// standing says how such a pull request does, from what GitHub said a moment
// ago where it can. It is nil for one that cannot be read again and again.
func (r *Runner) standing(ctx context.Context, number int64) (*standing, error) {
	now := r.cfg.Now()
	var got *standing
	r.set(func() { got = r.standings[number] })
	if got != nil {
		fresh := standingEvery
		if !got.Open && !got.Merged {
			fresh = closedEvery
		}
		if now.Sub(got.at) < fresh {
			return got, nil
		}
	}
	if r.skipGitHub() {
		return nil, errors.New("GitHub has not said how the pull requests of earlier runs do")
	}
	r.keepAlive(ctx)
	sctx, cancel := r.step(ctx)
	st, err := r.cfg.GitHub.(Reviews).Standing(sctx, number)
	cancel()
	key := fmt.Sprintf("read what people want of #%d", number)
	r.askedGitHub(ctx, key, err)
	switch {
	case refused(err):
		st = Standing{Open: true} // nobody has sent it back or merged it, as far as this runner may know
	case err != nil && !r.failed(key, 3, refusedAfter):
		return nil, fmt.Errorf("%s: %w", key, err)
	case err != nil:
		return nil, nil //nolint:nilnil // it is left out, and the log says why
	default:
		r.worked(key)
	}
	if st.Blind != "" {
		r.blind(st.Blind)
	}
	got = &standing{st, now}
	r.set(func() { r.standings[number] = got })
	return got, nil
}

// blind says that GitHub does not tell who may write to the repository.
func (r *Runner) blind(why string) {
	r.sayErr("writers", errors.New("GitHub does not say who may write to the repository, so no pull request counts as sent back: "+why))
}

// notOurs says why no agent may go on with a pull request, or nothing.
func (s Standing) notOurs(branch, head string) string {
	switch {
	case !s.Open:
		return "it is not open any more"
	case !s.Own:
		return fmt.Sprintf("%s opened it, and not this runner", orElse(s.Author, "somebody else"))
	case s.Branch != branch:
		return "it is not from the branch " + branch
	case s.HeadSHA != head:
		return "somebody else has pushed to it"
	}
	return ""
}

// goesOn reports whether the attempt goes on with the pull request of an
// earlier run.
func goesOn(a *model.RunAttempt) bool {
	return a.PRNumber != 0 && a.Earlier != nil && a.Earlier.PRNumber == a.PRNumber
}

// readRequests gets what people want of the change before an agent begins on
// it. It reports whether an agent may begin: not when the pull request is no
// longer the one the server handed out. The next pass then sees that too, and
// nothing was spent.
func (r *Runner) readRequests(ctx context.Context, s *seen, first bool) (ok bool, err error) {
	gh, can := r.cfg.GitHub.(Reviews)
	st := r.st.attempt(&s.RunAttempt)
	if !can || !goesOn(&s.RunAttempt) || st.Requests != nil {
		return true, nil
	}
	sctx, cancel := r.step(ctx)
	defer cancel()
	what := fmt.Sprintf("read what people want of #%d", s.PRNumber)
	now, err := gh.Standing(sctx, s.PRNumber)
	if err != nil {
		r.githubAway(ctx, err)
		return false, fmt.Errorf("%s: %w", what, err)
	}
	req := &run.Requests{Number: s.PRNumber}
	switch why := now.notOurs(s.Branch, s.HeadSHA); {
	case why != "" && first && (!now.Open || now.HeadSHA != s.HeadSHA):
		r.forget(s.ID)
		return false, nil
	case why != "":
		r.say(s.Task, fmt.Sprintf("its agent is not told what people wrote on #%d: %s.", s.PRNumber, why))
	case s.Earlier.AnsweredAt != nil:
		heard, err := gh.Comments(sctx, s.PRNumber, *s.Earlier.AnsweredAt)
		if err != nil {
			r.githubAway(ctx, err)
			return false, fmt.Errorf("%s: %w", what, err)
		}
		if now.At.After(*s.Earlier.AnsweredAt) {
			req.By, req.At = now.By, now.At
		}
		for i := range heard.Comments {
			heard.Comments[i].Text = r.cfg.Secrets.Blank(heard.Comments[i].Text)
		}
		req.SetComments(heard.Comments)
		if heard.Others > 0 {
			r.say(s.Task, fmt.Sprintf("left out %d comments on #%d by people who may not write to the repository.", heard.Others, s.PRNumber))
		}
		if heard.Blind != "" {
			r.say(s.Task, fmt.Sprintf("left out comments on #%d, because GitHub does not say who may write to the repository: %s.", s.PRNumber, heard.Blind))
		}
	}
	if len(req.Comments) > 0 {
		r.say(s.Task, fmt.Sprintf("its agent goes on with #%d: %s.", s.PRNumber, req.Say()))
		r.cfg.Metrics.handedBack()
	}
	doubt := r.cfg.Secrets.Blank(run.NoteIn(now.Body))
	return true, r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.Requests, st.EarlierDoubt = req, doubt })
}

// wanted says what somebody wants of a change that an earlier run finished,
// for run.PullRequest.Asked.
func (r *Runner) wanted(ctx context.Context, s *seen) (*string, error) {
	gh, can := r.cfg.GitHub.(Reviews)
	if !can || s.Earlier.AnsweredAt == nil {
		return nil, nil //nolint:nilnil // nobody can look, which the rules know
	}
	sctx, cancel := r.step(ctx)
	defer cancel()
	now, err := gh.Standing(sctx, s.PRNumber)
	if err != nil {
		return nil, err
	}
	heard, err := gh.Comments(sctx, s.PRNumber, *s.Earlier.AnsweredAt)
	if err != nil {
		return nil, err
	}
	var req run.Requests
	if now.At.After(*s.Earlier.AnsweredAt) {
		req.By, req.At = now.By, now.At
	}
	if heard.Blind != "" {
		r.blind(heard.Blind)
	}
	req.SetComments(heard.Comments)
	say := req.Say()
	return &say, nil
}

// earlierReview is how the note begins of a change that an earlier run had left
// for a review.
const earlierReview = "An earlier run left it for a person's review: "

// goesOnReview says why a change on an earlier run's pull request needs a
// person, whatever the change itself looks like: somebody was asked to look at
// it, and nobody has said that they did.
func goesOnReview(a *model.RunAttempt, st attemptState, why []string) []string {
	if !goesOn(a) {
		return why
	}
	if st.Requests != nil && len(st.Requests.Comments) > 0 && !st.Answered {
		why = append([]string{"No commit answers what people wrote on its pull request."}, why...)
	}
	if left := a.Earlier.Review; left != "" && sentence(why...) == "" {
		if i := strings.LastIndex(left, earlierReview); i >= 0 {
			left = left[i+len(earlierReview):]
		}
		text := []rune(left)
		if len(text) > maxDoubt {
			text = append(text[:maxDoubt], '…')
		}
		why = []string{earlierReview + string(text)}
	}
	return why
}
