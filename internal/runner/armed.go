package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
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
// A yes that came after the push is for the push, and stays.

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
	// Pushed is when the commit sha arrived on branch, by GitHub's clock, or
	// zero when GitHub does not say.
	Pushed(ctx context.Context, branch, sha string) (time.Time, error)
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
	// Since is when somebody gave the order that Armed or Queued stands for, by
	// GitHub's clock. It is zero when GitHub does not say.
	Since time.Time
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
		if r.st.attempt(&s.RunAttempt).Back != nil && !r.failed(fmt.Sprintf("%d armed", s.ID), 3, giveUpAfter) {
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
	if b := st.Back; b != nil && yes.Open {
		return r.takeBack(ctx, s, yes)
	} else if b != nil && b.Tried && at == b.To {
		// The order was for that, or somebody has closed it.
		return r.first(s, "", func(st *attemptState) {
			next := *b
			next.Done = true
			st.Shown, st.Back = "", &next
			st.Unseen = st.backNote(number)
		})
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
		return r.first(s, "", func(st *attemptState) { st.Shown, st.Back = "", nil })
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
		if b := st.Back; b != nil && b.Tried {
			did := "had set out to move"
			if b.Done {
				did = "moved"
			}
			note = sentence(note, fmt.Sprintf("The run %s its branch from %s back to %s just then.", did, short(b.From), short(b.To)))
		}
		r.cfg.Metrics.unseenCommits(unseenArmed)
		return r.first(s, note, func(st *attemptState) { st.Shown, st.Disarmed, st.Back, st.Unseen = "", "", nil, note })
	}
	arrived, err := gh.Pushed(sctx, s.Branch, pushed)
	when, known := " while the run pushed to it", err == nil && !arrived.IsZero() && !yes.Since.IsZero()
	key := fmt.Sprintf("%d order", s.ID)
	switch {
	case known && yes.Since.After(arrived):
		return done() // whoever gave it could see the push
	case known:
		r.worked(key)
	default:
		if err == nil {
			err = errNotSaid
		}
		err = fmt.Errorf("ask which came first, the order to merge #%d or the run's last push: %w", number, err)
		if !refused(err) && !r.failed(key, orderTries, 0) {
			return err
		}
		r.sayErr(s.Task+" order", err)
		when = ", and nobody here knows whether that was before the run's last push to it"
	}
	back := &retreat{Order: said + when + ", and that needs a person: " + strings.TrimSuffix(lower(why), "."), Since: yes.Since, From: pushed, To: st.Shown}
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
	key = fmt.Sprintf("%d disarm", s.ID)
	switch {
	case err == nil:
		r.worked(key)
		r.cfg.Metrics.unseenCommits(unseenDisarmed)
		r.say(s.Task, note)
		return done()
	case !refused(err) && !r.failed(key, orderTries, 0):
		return fmt.Errorf("take back the order to merge #%d: %w", number, err)
	}
	r.sayErr(s.Task+" armed", fmt.Errorf("take back the order to merge #%d: %w", number, err))
	// Whatever ends the run before the push is taken back, this is told.
	err = r.first(s, attemptState{Back: back}.backNote(number), func(st *attemptState) { st.Disarmed, st.Back = "", back })
	if err != nil {
		return err
	}
	if _, ok := r.cfg.Repo.(PutterBack); !ok || !known || unknown {
		return r.leaveArmed(ctx, s, model.ParkReview, attemptState{Back: back}.backNote(number), nil)
	}
	return r.lookOnce(ctx, s)
}

// errNotSaid is an answer without what the runner asked for. It may come later.
var errNotSaid = errorString("GitHub does not say")

// orderTries is how often the runner asks GitHub about an order to merge
// without an answer. The checks may pass in the meantime.
const orderTries = 3

// retreat is a push that the run takes off a pull request again, because a
// person wants that merged who has seen only what it showed before, and GitHub
// does not let the run take the order back.
type retreat struct {
	Order string    `json:"order"` // what a person reads of the order
	Since time.Time `json:"since"` // when it was given
	From  string    `json:"from"`  // the push
	To    string    `json:"to"`    // what the person saw
	// Tried is written before the branch moves. From then on nobody may count on
	// the push being there, and Done says that it is not.
	Tried bool `json:"tried,omitempty"`
	Done  bool `json:"done,omitempty"`
}

// movedNote is in what the server knows of an attempt whose branch the run may
// have moved, for a runner that goes on with it on another machine.
const movedNote = "The run set out to move #"

// backNote says how far the run is with that.
func (st attemptState) backNote(number int64) string {
	b, did := st.Back, ""
	switch {
	case b.Done:
		did = fmt.Sprintf("GitHub did not take the order back, so the run moved #%d from %s back to %s.", number, short(b.From), short(b.To))
	case b.Tried:
		did = fmt.Sprintf("%s%d from %s back to %s, and nobody knows whether it did: look at it before its checks pass.", movedNote, number, short(b.From), short(b.To))
	default:
		return sentence(b.Order, fmt.Sprintf("GitHub does not let the run take the order back, so #%d merges as soon as its checks pass. Look at it first.", number))
	}
	return sentence(b.Order, did, "What it had pushed is in "+st.places()+".")
}

// takeBack goes on with a retreat: the push goes into a copy, and then the
// branch goes back. Whatever comes next depends on what GitHub shows by then, so
// each step ends with another look. The runner may have died after any of them.
func (r *Runner) takeBack(ctx context.Context, s *seen, yes Yes) error {
	st, number := r.st.attempt(&s.RunAttempt), yes.Number
	b := *st.Back
	keep := func() error {
		next := b
		return r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.Back = &next })
	}
	tell := func(note string) error {
		if s.Note == note {
			return nil
		}
		return r.patch(ctx, s, model.UpdateAttemptInput{Note: &note})
	}
	switch {
	case b.Done, b.Tried && yes.HeadSHA == b.To:
		b.Done = true
		if err := keep(); err != nil {
			return err
		}
		return r.tookBack(ctx, s, number)
	case yes.Armed == "" && !yes.Queued, !yes.Since.Equal(b.Since):
		note := sentence(b.Order, "That order is gone.")
		if b.Tried {
			if err := tell(note); err != nil {
				return err
			}
		}
		if err := r.first(s, "", func(st *attemptState) { st.Back, st.Disarmed = nil, note }); err != nil {
			return err
		}
		return r.lookOnce(ctx, s) // there may be another one
	}
	if ok, err := r.stillOurs(ctx, s.ID); err != nil || !ok {
		return err
	}
	if !st.kept() {
		key := fmt.Sprintf("%d copy", s.ID)
		place, err := r.keepElsewhere(ctx, &s.RunAttempt)
		if refused(err) || err != nil && r.failed(key, 3, giveUpAfter) {
			if place, err = r.pack(ctx, &s.RunAttempt); err == nil {
				place, err = r.keptAt(&s.RunAttempt, place)
			}
			r.sayErr(s.Task+" pack", err)
		} else if err != nil {
			return err
		}
		if st = r.st.attempt(&s.RunAttempt); !st.kept() {
			return r.leaveArmed(ctx, s, model.ParkReview, sentence(st.backNote(number), "The run could not keep its push anywhere else, so it left the branch alone."), nil)
		}
		r.worked(key)
		r.worked(fmt.Sprintf("%d armed", s.ID)) // the wait for the next step begins now
		r.sayErr(s.Task+" place", r.tellPlace(ctx, s, place))
	}
	if !b.Tried {
		b.Tried = true
		if err := keep(); err != nil {
			return err
		}
		if err := tell(r.st.attempt(&s.RunAttempt).backNote(number)); err != nil {
			return err
		}
		return r.lookOnce(ctx, s) // the order may be gone by now
	}
	sctx, cancel := r.step(ctx)
	defer cancel()
	err := r.cfg.Repo.(PutterBack).PutBack(sctx, s.Branch, b.To)
	key := fmt.Sprintf("%d back", s.ID)
	switch {
	case err == nil:
		r.worked(key)
		b.Done = true
		if err := keep(); err != nil {
			return err
		}
		return r.lookOnce(ctx, s) // it may have merged as it was
	case errors.Is(err, ErrHeadMoved):
		// So it is when GitHub has deleted the branch of what merged.
		now, err := r.cfg.GitHub.(Yeses).Yes(sctx, s.Branch, number)
		if r.githubAway(ctx, err); err != nil {
			return err
		}
		if !now.Open {
			return r.lookOnce(ctx, s)
		}
		return r.leaveTaken(ctx, s, &b, number)
	case refused(err) || mayNotLeave(err):
		r.sayErr(s.Task+" back", fmt.Errorf("put the branch of #%d back: %w", number, err))
		return r.leaveArmed(ctx, s, model.ParkReview, attemptState{Back: &retreat{Order: b.Order}}.backNote(number), nil)
	case r.failed(key, 3, giveUpAfter):
		return r.leaveArmed(ctx, s, model.ParkReview, st.backNote(number), &b)
	}
	r.githubAway(ctx, err)
	return fmt.Errorf("put the branch of #%d back: %w", number, err)
}

// tookBack leaves the attempt to a person once its branch is back.
func (r *Runner) tookBack(ctx context.Context, s *seen, number int64) error {
	st := r.st.attempt(&s.RunAttempt)
	if s.HeadSHA != st.Back.To || s.PRNumber != number {
		if err := r.patch(ctx, s, model.UpdateAttemptInput{HeadSHA: &st.Back.To, PRNumber: &number}); err != nil {
			return err
		}
	}
	r.forget(s.ID)
	// It is no news for the top of the report any more.
	if err := r.first(s, "", func(*attemptState) {}); err != nil {
		return err
	}
	note := st.backNote(number)
	if st.Secret == "" {
		note = strings.TrimSuffix(note, ".") + fmt.Sprintf(": push it to %s if you agree.", s.Branch)
	}
	if err := r.park(ctx, s, model.ParkReview, note); err != nil {
		return err
	}
	r.cfg.Metrics.unseenCommits(unseenBack)
	return errLeft
}

// leaveTaken leaves an attempt to a person when somebody else has pushed to the
// branch. The run changes nothing there any more, and keeps its work in a copy.
func (r *Runner) leaveTaken(ctx context.Context, s *seen, back *retreat, number int64) error {
	return r.leaveArmed(ctx, s, model.ParkTaken, sentence(back.Order,
		fmt.Sprintf("Somebody else has pushed since, so the run left the branch alone. #%d merges as soon as its checks pass: look at it first.", number)), back)
}

// leaveArmed leaves an attempt to a person while an order to merge stands for more
// than they saw. back is nil when GitHub still shows the run's last push.
func (r *Runner) leaveArmed(ctx context.Context, s *seen, reason model.ParkReason, note string, back *retreat) error {
	if err := r.first(s, note, func(st *attemptState) { st.Disarmed, st.Back = "", back }); err != nil {
		return err
	}
	if err := r.park(ctx, s, reason, note); err != nil {
		return err
	}
	r.cfg.Metrics.unseenCommits(unseenArmed)
	return errLeft
}

// first writes down what a person must read of a task before anything else of
// the run, in place of what was there. It is one line for each task.
func (r *Runner) first(s *seen, note string, more func(*attemptState)) error {
	return r.st.update(func(st *state) {
		line := s.Task + ": "
		st.First = slices.DeleteFunc(slices.Clone(st.First), func(l string) bool { return strings.HasPrefix(l, line) })
		if note != "" {
			st.First = append(st.First, line+note)
		}
		more(st.forAttempt(&s.RunAttempt))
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
	if err != nil || !rules.queue && out.Armed == "" {
		return out, err
	}
	err = pages(ctx, g, fmt.Sprintf("%s/issues/%d/events?per_page=100", g.path, number), func(page []struct {
		Event string    `json:"event"`
		At    time.Time `json:"created_at"`
	}) {
		for _, e := range page {
			switch e.Event {
			case "auto_merge_enabled", "auto_squash_enabled", "auto_rebase_enabled":
				out.Since = e.At
			case "added_to_merge_queue":
				// GitHub itself does that for an order it was given before.
				if out.Queued = rules.queue; out.Since.IsZero() {
					out.Since = e.At
				}
			case "auto_merge_disabled", "removed_from_merge_queue":
				out.Queued, out.Since = false, time.Time{}
			}
		}
	})
	return out, err
}

// Pushed says when a commit arrived. See Yeses.
func (g *GitHubREST) Pushed(ctx context.Context, branch, sha string) (time.Time, error) {
	var all []struct {
		After string    `json:"after"`
		At    time.Time `json:"timestamp"`
	}
	err := g.get(ctx, g.path+"/activity?per_page=100&ref="+url.QueryEscape("refs/heads/"+branch), &all)
	for _, a := range all { // newest first
		if a.After == sha {
			return a.At, err
		}
	}
	return time.Time{}, err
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
