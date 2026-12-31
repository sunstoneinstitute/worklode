package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sunstoneinstitute/worklode/internal/gitexec"
	"github.com/sunstoneinstitute/worklode/internal/githubauth"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
)

// A person can say yes to a pull request while the run still works on it: tell
// GitHub to merge it once its checks pass, put it in the merge queue, or
// approve it. GitHub takes back none of that when somebody with write access
// pushes, as the runner does, so what the run pushes later would merge on the
// word of a person who has not seen it. Before each push to an open pull
// request the runner asks whether somebody has said yes, and pushes nothing
// there that they would have to look at first. A yes may still arrive between
// that question and the push, so the runner asks again after it, until GitHub
// has answered. It then takes the yes back, and where GitHub does not let it, it
// takes the push back: the yes stands for what the person saw, and for no more.

// Yeses is implemented by a GitHub that can say whether a person wants a pull
// request merged as it is.
type Yeses interface {
	// Yes returns what people have said for the merge of pull request number,
	// or when that is zero of the newest one of branch, read now. Without one
	// it is empty.
	Yes(ctx context.Context, branch string, number int64) (Yes, error)
	// Disarm takes back an order to merge once the checks pass. GitHub may
	// refuse that, so nothing may depend on it.
	Disarm(ctx context.Context, number int64) error
}

// Yes is what people have said for the merge of a pull request. One that is not
// open has nobody's yes any more.
type Yes struct {
	Number   int64
	HeadSHA  string
	OpenedAt time.Time
	Open     bool
	Merged   bool
	Armed    string // who told GitHub to merge it once its checks pass
	Queued   bool   // it is in the merge queue
	Approved string // who approved it last, and has not taken that back
}

// say is that in words, or nothing when nobody has said yes.
func (y Yes) say(number int64) string {
	switch {
	case y.Armed != "":
		return fmt.Sprintf("%s told GitHub to merge #%d", y.Armed, number)
	case y.Queued:
		return fmt.Sprintf("#%d is in the merge queue", number)
	case y.Approved != "":
		return fmt.Sprintf("%s approved #%d", y.Approved, number)
	}
	return ""
}

// Unseen is implemented by a Repo that can tell a change that was moved to a
// newer default branch from one with something new in it.
type Unseen interface {
	// Since returns branch's change as it was at the commit shown, as it is at
	// the commit at, and the files of the latter that do not say the same in
	// the former. An empty at is the work on branch. Each is what the change
	// does since it left the default branch, so what others landed is in none
	// of them. Everything is new when one of the commits is not here.
	Since(ctx context.Context, branch, shown, at string) (was, now, fresh run.Diff, err error)
}

// PutterBack is implemented by a Repo that can take back its own last push.
type PutterBack interface {
	// PutBack sets branch on GitHub to sha, which it was at before. The work on
	// branch here stays as it is. It returns ErrHeadMoved, and changes nothing,
	// when what is on GitHub now is not this Repo's own last push.
	PutBack(ctx context.Context, branch, sha string) error
}

var (
	_ Yeses      = (*GitHubREST)(nil)
	_ Unseen     = (*GitRepo)(nil)
	_ PutterBack = (*GitRepo)(nil)
)

// Since says what is new in a change. See Unseen.
func (g *GitRepo) Since(ctx context.Context, branch, shown, at string) (was, now, fresh run.Diff, err error) {
	sha, main, err := g.changeOf(ctx, branch)
	if err != nil {
		return was, now, fresh, err
	}
	if at != "" {
		if at, err = g.resolve(ctx, at); err != nil {
			return was, now, fresh, err
		}
		if at == "" {
			shown = ""
		} else {
			sha = at
		}
	}
	if now, err = g.diffOf(ctx, main, sha); err != nil {
		return was, now, fresh, err
	}
	if shown != "" {
		shown, err = g.resolve(ctx, shown)
	}
	if err != nil || shown == "" {
		return was, now, now, err
	}
	if was, err = g.diffOf(ctx, main, shown); err != nil {
		return was, now, fresh, err
	}
	differs, err := g.replayed(ctx, main, sha, shown)
	if err != nil {
		// A git before 2.38 cannot do that. Everything is new then.
		return was, now, now, ctx.Err()
	}
	for _, f := range now.Files {
		if differs[f.Path] || differs[f.OldPath] {
			fresh.Files = append(fresh.Files, f)
		}
	}
	return was, now, fresh, nil
}

// replayed puts the change that ends in shown on top of the commit where the
// one that ends in sha left main, and returns the files that then differ from
// what sha has. Where the two do not merge, git writes the conflict into the
// file, so that differs too.
func (g *GitRepo) replayed(ctx context.Context, main, sha, shown string) (map[string]bool, error) {
	onto, err := g.base(ctx, main, sha)
	if err != nil {
		return nil, err
	}
	out, err := g.git(ctx, opt{}, "merge-tree", "--write-tree", "--no-messages", onto, shown)
	if err != nil && gitexec.ExitCode(err) != 1 { // 1 is a conflict
		return nil, err
	}
	tree, _, _ := strings.Cut(out, "\n")
	if out, err = g.git(ctx, opt{}, "diff", "--no-ext-diff", "--no-textconv", "--no-renames", "--name-only", "-z", tree, sha); err != nil {
		return nil, err
	}
	differs := map[string]bool{}
	for name := range strings.SplitSeq(out, "\x00") {
		differs[name] = name != "" // which stands for no old name
	}
	return differs, nil
}

// news says why the commit at, or the attempt's newest one when that is empty,
// needs a person who has seen only the commit shown. It says nothing when it
// needs none. What the run did not change is no reason, and neither is one that
// person has seen as it is.
func (r *Runner) news(ctx context.Context, s *seen, shown, at string) (string, error) {
	if shown == shownUnknown {
		if finished(&s.RunAttempt) {
			return "", nil // the run has moved it to a newer default branch, and no more
		}
		return noRecord, nil
	}
	repo, ok := r.cfg.Repo.(Unseen)
	if !ok {
		return "Nobody can say what is new in it.", nil
	}
	sctx, cancel := r.step(ctx)
	defer cancel()
	was, now, fresh, err := repo.Since(sctx, s.Branch, shown, at)
	if err != nil {
		return "", fmt.Errorf("read what is new in the change of %s: %w", s.Task, err)
	}
	if len(fresh.Files) == 0 && len(was.Files) == len(now.Files) {
		return "", nil // it was moved to a newer default branch, and no more
	}
	why := r.cfg.Review(now)
	if why != "" {
		part := ""
		if len(fresh.Files) > 0 {
			part = r.cfg.Review(fresh)
		}
		if part != "" || r.cfg.Review(was) != "" {
			why = part // the rest is what they have seen
		}
	}
	st := r.st.attempt(&s.RunAttempt)
	if st.Result == nil && !finished(&s.RunAttempt) {
		return sentence(why, noRecord), nil
	}
	return sentence(why, st.doubt()), nil
}

// noRecord is why a person looks at the work of an agent whose runner is gone.
const noRecord = "No record is left of what the agent said about this change."

// errLeft means the attempt was left to a person instead.
var errLeft = errorString("it was left to a person")

// errOver means that the attempt's pull request is not open any more. A person
// has closed or merged it, and does not want another one.
var errOver = errorString("its pull request is not open any more")

// own says which pull requests are the attempt's.
func (r *Runner) own(s *seen) Own {
	return Own{Number: s.PRNumber, Since: s.StartedAt, Heads: r.st.attempt(&s.RunAttempt).Heads}
}

// mayPush reports whether the attempt's newest commits may go to its pull
// request. When a person would have to look at them first who has said yes to
// it, the attempt is parked with them in a copy, and the error is errLeft. When
// it is not open any more, that is written down, and the error is errOver.
//
// shown is what the pull request shows before the push, for lookBehind; empty when
// there is none. number is the pull request, or zero.
func (r *Runner) mayPush(ctx context.Context, s *seen) (shown string, number int64, err error) {
	gh, ok := r.cfg.GitHub.(Yeses)
	if !ok {
		return "", s.PRNumber, nil
	}
	sctx, cancel := r.step(ctx)
	yes, err := gh.Yes(sctx, s.Branch, s.PRNumber)
	cancel()
	r.githubAway(ctx, err)
	if err != nil {
		return "", 0, fmt.Errorf("read who wants the pull request of %s merged: %w", s.Task, err)
	}
	number = yes.Number
	switch {
	case number == 0:
		return "", 0, nil
	case !yes.Open && r.own(s).Is(number, yes.HeadSHA, yes.OpenedAt):
		return "", number, r.over(ctx, s, number, yes.HeadSHA)
	case !yes.Open:
		return "", 0, nil // it belongs to earlier work on the same branch
	}
	st := r.st.attempt(&s.RunAttempt)
	ours := yes.HeadSHA == s.HeadSHA || slices.Contains(st.Heads, yes.HeadSHA) || s.Earlier != nil && yes.HeadSHA == s.Earlier.HeadSHA
	if !ours {
		return "", number, nil // the push itself finds a commit of somebody else
	}
	shown, said := cmp.Or(st.Shown, yes.HeadSHA), yes.say(number)
	if said == "" {
		return shown, number, nil
	}
	why, err := r.news(ctx, s, shown, "")
	if err != nil || why == "" {
		return shown, number, err
	}
	place, err := r.keepElsewhere(ctx, &s.RunAttempt)
	if err != nil {
		if !r.failed(fmt.Sprintf("keep %d", s.ID), 3, giveUpAfter) {
			return "", number, err
		}
		place = r.localPlace(ctx, s.RunAttempt)
	}
	push := fmt.Sprintf("Push it to %s if you agree.", s.Branch)
	if r.st.attempt(&s.RunAttempt).Secret != "" {
		push = "" // not as it is, and park says why
	}
	note := sentence(fmt.Sprintf("%s, and what the run did since needs a person: %s", said, lower(why)),
		fmt.Sprintf("It is in %s, and not on #%d.", place, number), push)
	r.cfg.Metrics.unseenCommits(unseenKept)
	if err := r.park(ctx, s, model.ParkReview, note); err != nil {
		return "", number, err
	}
	return "", number, errLeft
}

// over writes down which pull request of the attempt is not open any more, and
// what it ended with. The next pass sees whether that was a merge.
func (r *Runner) over(ctx context.Context, s *seen, number int64, head string) error {
	r.forget(s.ID)
	if s.PRNumber != number || s.HeadSHA != head {
		if err := r.patch(ctx, s, model.UpdateAttemptInput{HeadSHA: &head, PRNumber: &number}); err != nil {
			return err
		}
	}
	return errOver
}

// shownUnknown stands for what a pull request showed before the last push of
// another runner, which this one does not know.
const shownUnknown = "unknown"

// lookBehind asks, after a push, whether somebody wants the pull request merged who
// meant what it showed before. Until GitHub has said, attemptState.Shown stays
// and every pass asks again. The error is errLeft when the attempt was parked.
func (r *Runner) lookBehind(ctx context.Context, s *seen) error {
	key := fmt.Sprintf("%d armed", s.ID)
	err := r.lookOnce(ctx, s)
	if err == nil || errors.Is(err, errLeft) {
		r.worked(key)
		return err
	}
	r.failed(key, 0, 0)
	return fmt.Errorf("ask again who wants the pull request of %s merged: %w", s.Task, err)
}

// lookNow is lookBehind where nothing waits for the answer. Only while a push
// must be taken back is nothing else done with the attempt, for a while.
func (r *Runner) lookNow(ctx context.Context, s *seen) error {
	what := s.Task + " armed"
	err := r.lookBehind(ctx, s)
	switch {
	case err == nil:
		r.quiet(what)
	case !errors.Is(err, errLeft):
		r.sayErr(what, err)
		if r.st.attempt(&s.RunAttempt).Back != "" && !r.failed(fmt.Sprintf("%d armed", s.ID), 3, giveUpAfter) {
			return errLeft
		}
		return nil
	}
	return err
}

func (r *Runner) lookOnce(ctx context.Context, s *seen) error {
	gh, ok := r.cfg.GitHub.(Yeses)
	st := r.st.attempt(&s.RunAttempt)
	if !ok || st.Shown == "" || len(st.Heads) == 0 {
		return nil
	}
	sctx, cancel := r.step(ctx)
	defer cancel()
	yes, err := gh.Yes(sctx, s.Branch, s.PRNumber)
	r.githubAway(ctx, err)
	if err != nil {
		return err
	}
	number, at, unknown := yes.Number, yes.HeadSHA, st.Shown == shownUnknown
	if st.Back != "" && yes.Open {
		return r.putBack(ctx, s, number)
	}
	last := st.Heads[len(st.Heads)-1]
	taken := !unknown && !slices.Contains(st.Heads, at) && at != st.Shown
	if number == 0 || taken && (!yes.Open || yes.Armed == "" && !yes.Queued) {
		return nil // somebody else has pushed since, which the rules see
	}
	// While GitHub shows an older commit, the push did not arrive or is not
	// shown yet, and the next look says which.
	settled := unknown || !yes.Open || at == last
	done := func() error {
		if !settled {
			return nil
		}
		return r.first(s, "", func(st *attemptState) { st.Shown, st.Back = "", "" })
	}
	said, why := yes.say(number), ""
	if yes.Merged {
		said = fmt.Sprintf("#%d has merged", number)
	}
	// The run asked for that merge itself.
	asked := s.State == model.AttemptMerging && at == s.HeadSHA && yes.Armed == ""
	if approved := yes.Armed == "" && !yes.Queued && !yes.Merged; said == "" || approved || asked || at == st.Shown {
		return done() // an approval merges nothing
	}
	pushed := at
	if taken {
		pushed = last // it is in what they pushed, or was
	}
	if why, err = r.news(ctx, s, st.Shown, pushed); err != nil {
		return err
	}
	if why == "" {
		return done()
	}
	if yes.Merged {
		note := sentence(said+" since the run pushed to it, and nobody knows whether a person has seen that push: "+lower(why), "Look at what landed.")
		if st.Behind && at == last {
			note = sentence(note, "Nobody here knows whether the work that its last agent finished is in it: if not, look at the machine that ran it.")
		}
		r.cfg.Metrics.unseenCommits(unseenArmed)
		return r.first(s, note, func(st *attemptState) { st.Shown, st.Disarmed, st.Back, st.Unseen = "", "", "", note })
	}
	when := " while the run pushed to it"
	if unknown {
		when = ", and nobody here knows whether that was before the run's last push to it"
	}
	back := said + when + ", and that needs a person: " + strings.TrimSuffix(lower(why), ".")
	if taken {
		return r.leaveTaken(ctx, s, back, number)
	}
	// Written down first: nobody may lose an order without being told.
	note := said + when + ", and the run took the order back."
	if st.Disarmed != note {
		if err := r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.Disarmed = note }); err != nil {
			return err
		}
	}
	if yes.Armed != "" {
		err = gh.Disarm(sctx, number)
	} else {
		err = r.takeOut(ctx, s, number)
	}
	key := fmt.Sprintf("%d disarm", s.ID)
	switch {
	case err == nil:
		r.worked(key)
		r.cfg.Metrics.unseenCommits(unseenDisarmed)
		r.say(s.Task, note)
		return done()
	case !refused(err) && !r.failed(key, disarmTries, 0):
		return fmt.Errorf("take back the order to merge #%d: %w", number, err)
	}
	r.sayErr(s.Task+" armed", fmt.Errorf("take back the order to merge #%d: %w", number, err))
	// Whatever ends the run before the push is taken back, this is told.
	if err := r.first(s, stillArmed(back, number), func(st *attemptState) { st.Disarmed, st.Back = "", back }); err != nil {
		return err
	}
	return r.putBack(ctx, s, number)
}

// disarmTries is how often the runner asks GitHub to take an order to merge
// back that it gets no answer to. The checks may pass in the meantime.
const disarmTries = 3

// stillArmed is what a person must know of an order to merge that stands for more
// than they saw. back is attemptState.Back.
func stillArmed(back string, number int64) string {
	return sentence(back, fmt.Sprintf("GitHub does not let the run take the order back, so #%d merges as soon as its checks pass. Look at it first.", number))
}

// leaveArmed leaves an attempt to a person while such an order stands.
func (r *Runner) leaveArmed(ctx context.Context, s *seen, number int64) error {
	back := r.st.attempt(&s.RunAttempt).Back
	if err := r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.Back = "" }); err != nil {
		return err
	}
	if err := r.park(ctx, s, model.ParkReview, stillArmed(back, number)); err != nil {
		return err
	}
	r.cfg.Metrics.unseenCommits(unseenArmed)
	return errLeft
}

// leaveTaken does that when somebody else has pushed to the branch since. The
// run changes nothing there any more, and keeps its own work in a copy.
func (r *Runner) leaveTaken(ctx context.Context, s *seen, back string, number int64) error {
	note := sentence(back, fmt.Sprintf("Somebody else has pushed since, so the run left the branch alone. #%d merges as soon as its checks pass: look at it first.", number))
	if err := r.first(s, note, func(st *attemptState) { st.Disarmed, st.Back = "", back }); err != nil {
		return err
	}
	if err := r.park(ctx, s, model.ParkTaken, note); err != nil {
		return err
	}
	r.cfg.Metrics.unseenCommits(unseenArmed)
	return errLeft
}

// putBack takes the run's last push off a pull request that a person wants
// merged who has seen only what it showed before, and leaves the attempt to a
// person. The push goes into a copy first. The runner may have died after any
// step of this, so each does nothing when it is done already.
func (r *Runner) putBack(ctx context.Context, s *seen, number int64) error {
	st := r.st.attempt(&s.RunAttempt)
	key := fmt.Sprintf("%d back", s.ID)
	repo, ok := r.cfg.Repo.(PutterBack)
	if !ok || st.Shown == shownUnknown {
		return r.leaveArmed(ctx, s, number) // nobody here knows what they saw
	}
	if ok, err := r.stillOurs(ctx, s.ID); err != nil || !ok {
		return err
	}
	place, err := r.keepElsewhere(ctx, &s.RunAttempt)
	switch {
	case err == nil:
		r.sayErr(s.Task+" place", r.tellPlace(ctx, s, place))
	case refused(err) || r.failed(key, 3, giveUpAfter):
		place = r.localPlace(ctx, s.RunAttempt)
	default:
		return err
	}
	sctx, cancel := r.step(ctx)
	defer cancel()
	err = repo.PutBack(sctx, s.Branch, st.Shown)
	if err == nil || errors.Is(err, ErrHeadMoved) {
		// It may have merged as it was, and GitHub deletes the branch then.
		yes, yerr := r.cfg.GitHub.(Yeses).Yes(sctx, s.Branch, number)
		r.githubAway(ctx, yerr)
		if yerr != nil {
			return yerr
		}
		if !yes.Open {
			return r.lookOnce(ctx, s)
		}
	}
	switch {
	case err == nil:
		r.worked(key)
	case errors.Is(err, ErrHeadMoved):
		return r.leaveTaken(ctx, s, st.Back, number)
	case refused(err) || mayNotLeave(err) || r.failed(key, 3, giveUpAfter):
		r.sayErr(s.Task+" back", fmt.Errorf("put the branch of #%d back: %w", number, err))
		return r.leaveArmed(ctx, s, number)
	default:
		r.githubAway(ctx, err)
		return fmt.Errorf("put the branch of #%d back: %w", number, err)
	}
	// It is no news for the top of the report any more.
	if err := r.first(s, "", func(*attemptState) {}); err != nil {
		return err
	}
	if s.HeadSHA != st.Shown || s.PRNumber != number {
		if err := r.patch(ctx, s, model.UpdateAttemptInput{HeadSHA: &st.Shown, PRNumber: &number}); err != nil {
			return err
		}
	}
	r.forget(s.ID)
	push := fmt.Sprintf("push it to %s if you agree", s.Branch)
	if r.st.attempt(&s.RunAttempt).Secret != "" {
		push = "do not push it as it is"
	}
	note := sentence(st.Back, fmt.Sprintf("GitHub did not take the order back, so the run put #%d back to %s, as it was before.", number, short(st.Shown)),
		fmt.Sprintf("What it had pushed is in %s: %s.", place, push))
	if err := r.park(ctx, s, model.ParkReview, note); err != nil {
		return err
	}
	r.cfg.Metrics.unseenCommits(unseenBack)
	return errLeft
}

// first writes down what a person must read before anything else of the run. It
// takes the place of what is there of an order to merge that still stands.
func (r *Runner) first(s *seen, note string, more func(*attemptState)) error {
	return r.st.update(func(all *state) {
		st, line := all.forAttempt(&s.RunAttempt), s.Task+": "
		all.First = slices.DeleteFunc(slices.Clone(all.First), func(l string) bool {
			return st.Back != "" && strings.HasPrefix(l, line+st.Back)
		})
		if line += note; note != "" && !slices.Contains(all.First, line) {
			all.First = append(all.First, line)
		}
		more(st)
	})
}

// lower makes a sentence the second half of another one.
func lower(s string) string {
	first, n := utf8.DecodeRuneInString(s)
	if second, _ := utf8.DecodeRuneInString(s[n:]); unicode.IsUpper(second) {
		return s
	}
	return string(unicode.ToLower(first)) + s[n:]
}

// Yes says what people have said for a merge. See Yeses.
func (g *GitHubREST) Yes(ctx context.Context, branch string, number int64) (Yes, error) {
	p, err := g.find(ctx, branch, number)
	if err != nil || p == nil {
		return Yes{}, err
	}
	number = p.Number
	out := Yes{Number: number, HeadSHA: p.Head.SHA, OpenedAt: p.CreatedAt, Open: p.State == "open", Merged: p.Merged}
	if !out.Open {
		return out, nil
	}
	if p.AutoMerge != nil {
		out.Armed = orElse(p.AutoMerge.By.Login, "somebody")
	}
	all, err := g.reviews(ctx, number)
	if err != nil {
		return Yes{}, err
	}
	last := map[person]review{}
	for _, r := range all {
		if r.State != "COMMENTED" {
			last[r.User] = r
		}
	}
	var at time.Time
	for who, r := range last {
		if r.State != "APPROVED" || !r.At.After(at) {
			continue
		}
		w, err := g.writer(ctx, who)
		if err != nil {
			return Yes{}, err
		}
		// When GitHub does not say who may write, a yes counts all the same:
		// that only holds a push back.
		if w.yes || w.blind != "" {
			out.Approved, at = who.Login, r.At
		}
	}
	rules, err := g.branchRules(ctx)
	if err != nil || !rules.queue {
		return out, err
	}
	err = pages(ctx, g, fmt.Sprintf("%s/issues/%d/events?per_page=100", g.path, number), func(page []struct {
		Event string `json:"event"`
	}) {
		for _, e := range page {
			switch e.Event {
			case "added_to_merge_queue":
				out.Queued = true
			case "removed_from_merge_queue":
				out.Queued = false
			}
		}
	})
	return out, err
}

// Disarm takes back an order to merge. See Yeses.
func (g *GitHubREST) Disarm(ctx context.Context, number int64) error {
	p, err := g.pull(ctx, number)
	if err != nil || p.AutoMerge == nil {
		return err
	}
	err = g.graphQL(ctx, "take back the order to merge it", `mutation($id:ID!){disablePullRequestAutoMerge(input:{pullRequestId:$id}){clientMutationId}}`, map[string]any{"id": p.NodeID}, nil)
	if err != nil {
		return err
	}
	// GitHub says yes to a mutation it did not carry out, now and then.
	if p, err = g.pull(ctx, number); err == nil && p.AutoMerge != nil {
		return &RefusedError{What: "take back the order to merge it", Err: &githubauth.GitHubError{Status: http.StatusConflict, Message: "it still stands"}}
	}
	return err
}
