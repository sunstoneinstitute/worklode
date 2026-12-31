package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/gitexec"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
)

// A person can say yes to a pull request while the run still works on it. GitHub
// takes none of that back when somebody pushes, so what the run pushes later
// would merge on the word of a person who has not seen it. But GitHub merges no
// draft. So a pull request of a run is a draft for as long as the run may push to
// it (hold), and is made ready once its checks have passed and the run has nothing
// more to do on it (run.ActReady, handOver). A person can still make it ready
// between the last look before a push and the push itself. The look after the push
// (lookBehind) finds that.

// Yes is how a pull request stands for a merge, and what people have said for
// one. One that is not open has nobody's yes any more.
type Yes struct {
	Number   int64
	HeadSHA  string
	OpenedAt time.Time
	OpenedBy string // the person who opened it; empty when the run did, as far as anybody can tell
	Open     bool
	Merged   bool
	Draft    bool
	Armed    string // who told GitHub to merge it once its checks pass
	Queued   bool   // it is in the merge queue, where a draft stays and merges
	Approved string // who approved the commit it shows now, and has not taken that back
}

// held is whether nothing merges it.
func (y Yes) held() bool { return y.Draft && !y.Queued && y.Armed == "" }

// agreed is a person's yes to a commit that is not the newest any more.
type agreed struct {
	Say  string `json:"say"`
	Head string `json:"head"` // or shownUnknown
	// Order is whether it was an order to merge, and Back whether GitHub has
	// shown since that nothing merges it any more.
	Order bool `json:"order,omitempty"`
	Back  bool `json:"back,omitempty"`
}

// Turned is the last time that somebody made a pull request a draft, or ready.
// It is empty when nobody has since it was opened.
type Turned struct {
	Draft bool
	At    time.Time
	By    string
	Us    bool // the runner's own login did it
	// Shared is whether a person acts under the runner's login too.
	Shared bool
}

// theirs says why a pull request is a person's, or nothing: they have opened it,
// or have made it a draft. The run then leaves it to them, whatever else it was
// asked, until they make it ready.
func (r *Runner) theirs(ctx context.Context, s *seen, yes Yes) (why string, err error) {
	if yes.OpenedBy != "" {
		return theyOpened(yes), nil
	}
	was := r.st.attempt(&s.RunAttempt)
	by, turned, turning := "", was.Turned, was.Turning
	if yes.Draft {
		sctx, cancel := r.step(ctx)
		last, err := r.cfg.GitHub.Turned(sctx, yes.Number)
		cancel()
		r.githubAway(ctx, err)
		newer := last.At.After(turned)
		if err == nil && (turning == "ready" && !newer || !last.Draft && !last.At.IsZero()) {
			err = errorString("GitHub shows a draft, and does not list yet who made it one")
		}
		key := fmt.Sprintf("%d draft", s.ID)
		switch {
		case err != nil && !r.enough(key, err):
			return "", fmt.Errorf("ask who has made #%d a draft: %w", yes.Number, err)
		case err != nil:
			by = nobodyKnows
		case !last.At.IsZero() && (!last.Us || last.Shared && turning != "draft" && !last.At.Equal(turned)):
			by = last.By
		case newer:
			// The mark has done its work. No case is known in which leaving it would
			// do harm: hold writes it anew before each draft, and undraft the other.
			turned, turning = last.At, ""
		}
		if err == nil {
			r.worked(key)
		}
	}
	if by != was.DraftBy || !turned.Equal(was.Turned) {
		err = r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.DraftBy, st.Turned, st.Turning = by, turned, turning })
	}
	if by == "" {
		return "", err
	}
	return theirDraft(yes.Number, by), err
}

// warnNamed says at the start which of the tasks that the run was named for have a
// pull request of a person. It is left to them once the run gets to it.
func (r *Runner) warnNamed(ctx context.Context, tasks []string) {
	var warned bool
	if r.set(func() { warned, r.warned = r.warned, true }); warned || len(tasks) == 0 {
		return
	}
	for _, p := range r.leftOpen() {
		if !slices.Contains(tasks, p.Task) || r.skipGitHub() {
			continue
		}
		sctx, cancel := r.step(ctx)
		yes, err := r.cfg.GitHub.Yes(sctx, p.Branch, p.Number)
		if err == nil && yes.OpenedBy != "" {
			r.say(p.Task, theyOpened(yes)+".")
		} else if err == nil && yes.Draft {
			var last Turned
			if last, err = r.cfg.GitHub.Turned(sctx, p.Number); err == nil && last.Draft && (!last.Us || last.Shared) {
				r.say(p.Task, theirDraft(p.Number, last.By)+".")
			}
		}
		cancel()
		r.askedGitHub(ctx, "read whose the pull request of "+p.Task+" is", err)
	}
}

func theyOpened(yes Yes) string {
	return fmt.Sprintf("%s opened #%d for its branch, so a run leaves it to them", yes.OpenedBy, yes.Number)
}

// nobodyKnows is the person who made it a draft where GitHub does not say.
const nobodyKnows = "?"

// theirDraft is what a person reads about a draft that is theirs.
func theirDraft(number int64, by string) string {
	who := " that " + by + " made"
	if by == nobodyKnows {
		who = ", and GitHub does not say who made it one"
	}
	return fmt.Sprintf("#%d is a draft%s. Make it ready if a run should go on with it", number, who)
}

// holdTries is how often the runner looks at a pull request again that does not
// become a draft, before it leaves that for a later pass.
const holdTries = 5

// errOver means that the attempt's pull request is not open any more. A person
// has closed or merged it, and does not want another one.
var errOver = errorString("its pull request is not open any more")

// own says which pull requests are the attempt's.
func (r *Runner) own(s *seen) Own {
	return Own{Number: s.PRNumber, Since: s.StartedAt, Heads: r.st.attempt(&s.RunAttempt).Heads}
}

// stands reads how the attempt's pull request stands now, and writes down when
// what a person had ordered is gone.
func (r *Runner) stands(ctx context.Context, s *seen) (Yes, error) {
	sctx, cancel := r.step(ctx)
	yes, err := r.cfg.GitHub.Yes(sctx, s.Branch, s.PRNumber)
	cancel()
	r.githubAway(ctx, err)
	if err != nil {
		return yes, fmt.Errorf("read how the pull request of %s stands: %w", s.Task, err)
	}
	if was := r.st.attempt(&s.RunAttempt).Agreed; was != nil && was.Order && !was.Back && yes.Armed == "" && !yes.Queued {
		now := *was
		now.Back = true
		err = r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.Agreed = &now })
	}
	return yes, err
}

// hold sees to it that nobody can merge the attempt's pull request, before the
// run does something that ends in a push to it. It returns what GitHub showed
// after the last change: a draft, in no merge queue, without an order to merge,
// and at a commit of the run. There is no pull request when the number is zero.
//
// The error is errOver when it is not open any more, which is written down then,
// and ErrHeadMoved when it is a person's: somebody else has pushed, or theirs
// says why. A RefusedError means that it does not become a draft of the run now.
func (r *Runner) hold(ctx context.Context, s *seen) (yes Yes, err error) {
	for range holdTries {
		if yes, err = r.stands(ctx, s); err != nil {
			return yes, err
		}
		if s.PR != nil && s.PR.Number == yes.Number {
			s.PR.Draft = yes.Draft
		}
		st := r.st.attempt(&s.RunAttempt)
		ours := yes.HeadSHA == s.HeadSHA || slices.Contains(st.Heads, yes.HeadSHA) || s.Earlier != nil && yes.HeadSHA == s.Earlier.HeadSHA
		switch {
		case yes.Number == 0:
			return yes, nil
		case !yes.Open && r.own(s).Is(yes.Number, yes.HeadSHA, yes.OpenedAt):
			return yes, r.over(ctx, s, yes.Number, yes.HeadSHA)
		case !yes.Open:
			return Yes{}, nil // it belongs to earlier work on the same branch
		case !ours && (st.Shown == "" || yes.held()):
			// It is theirs now. Only an order that may stand for a push of the
			// run is still taken back.
			return yes, ErrHeadMoved
		case st.Ordered != "":
			// GitHub may not show yet what the run has asked for, nor whose a draft
			// is, and one that is in the queue merges from there.
			if err = r.takeOut(ctx, s, yes); err != nil {
				return yes, err
			}
			continue
		}
		if why, err := r.theirs(ctx, s, yes); err != nil {
			return yes, err
		} else if why != "" {
			if s.PR != nil && s.PR.Number == yes.Number {
				s.PR.Theirs = why
			}
			r.forget(s.ID)
			return yes, ErrHeadMoved
		}
		if yes.held() {
			return yes, nil
		}
		r.forget(s.ID)
		// Out of the queue first: a draft stays in it, and merges from there.
		if yes.Queued {
			err = r.takeOut(ctx, s, yes)
		} else if err = cmp.Or(r.agree(s, yes), r.turning(s, "draft")); err == nil {
			if err = r.setDraft(ctx, yes.Number, true); refused(err) {
				err = errors.Join(err, r.turning(s, st.Turning))
			}
		}
		if err != nil {
			return yes, err
		}
	}
	why := "somebody makes it ready again each time"
	if yes.Queued {
		why = "it stays in the merge queue"
	}
	return yes, &RefusedError{What: fmt.Sprintf("make #%d a draft before the run pushes to it", yes.Number), Err: errors.New(why)}
}

func (r *Runner) setDraft(ctx context.Context, number int64, draft bool) error {
	sctx, cancel := r.step(ctx)
	defer cancel()
	err := r.cfg.GitHub.SetDraft(sctx, number, draft)
	r.githubAway(ctx, err)
	return err
}

// turning writes down for theirs that the run makes it a draft, or has made it
// ready.
func (r *Runner) turning(s *seen, to string) error {
	return r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.Turning = to })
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

// agree writes down who has told GitHub to merge the pull request, before the
// run takes that back or makes it a draft. Nobody may lose an order without being
// told, and which commit it was for.
func (r *Runner) agree(s *seen, yes Yes) error {
	st := r.st.attempt(&s.RunAttempt)
	next := agreed{Head: cmp.Or(st.Shown, yes.HeadSHA), Order: true}
	switch {
	case yes.Armed != "":
		next.Say = fmt.Sprintf("%s told GitHub to merge #%d", yes.Armed, yes.Number)
	case yes.Queued && st.Ordered != yes.HeadSHA:
		next.Say = fmt.Sprintf("#%d was in the merge queue", yes.Number)
	default:
		return nil
	}
	switch {
	case st.Shown == "":
		next.Say += " as it was at " + short(next.Head)
	case st.Shown == shownUnknown:
		next.Say += " at a commit that nobody here knows"
	default:
		next.Say += " while the run pushed to it"
	}
	if was := st.Agreed; was != nil && !was.Back && next == *was {
		return nil
	}
	r.cfg.Metrics.earlyOrder(orderTaken)
	return r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.Agreed = &next })
}

// agreedNote is that for the person who gets the pull request, whether it still
// stands, and whether the change is another one since.
func (r *Runner) agreedNote(ctx context.Context, s *seen) string {
	was := r.st.attempt(&s.RunAttempt).Agreed
	if was == nil {
		return ""
	}
	again := false
	if was.Order {
		yes, err := r.stands(ctx, s)
		r.sayErr(s.Task+" order", err)
		again = was.Back && (yes.Armed != "" || yes.Queued)
		was = r.st.attempt(&s.RunAttempt).Agreed
	}
	note := was.Say
	switch {
	case again:
		note += ", and the run took that back. An order to merge it stands again"
	case was.Back:
		note += ", and the run took that back"
	case was.Order:
		note += ", and the run could not take that back, so it may still merge"
	}
	if same, err := r.same(ctx, s, was.Head, ""); err == nil && same {
		return note + ": nothing has changed since but the default branch under it."
	}
	return note + ": look at what has changed since."
}

func (r *Runner) same(ctx context.Context, s *seen, was, now string) (bool, error) {
	if was == shownUnknown {
		return false, nil
	}
	sctx, cancel := r.step(ctx)
	defer cancel()
	return r.cfg.Repo.Same(sctx, s.Branch, was, now)
}

// Same compares two commits of a change. See Repo.
func (g *GitRepo) Same(ctx context.Context, branch, was, now string) (bool, error) {
	work, main, err := g.changeOf(ctx, branch)
	if err != nil {
		return false, err
	}
	if was, err = g.resolve(ctx, was); err != nil || was == "" {
		return false, err
	}
	if now, err = g.resolve(ctx, cmp.Or(now, work)); err != nil || now == "" {
		return false, err
	}
	onto, err := g.base(ctx, main, now)
	if err != nil {
		return false, err
	}
	tree, err := g.git(ctx, opt{}, "merge-tree", "--write-tree", "--no-messages", onto, was)
	if err != nil {
		if gitexec.ExitCode(err) > 0 { // they conflict, or this git is older than 2.38
			err = nil
		}
		return false, err
	}
	has, err := g.line(ctx, opt{}, "rev-parse", now+"^{tree}")
	return strings.TrimSpace(tree) == has, err
}

// shownUnknown stands for what a pull request showed before the last push of
// another runner, which this one does not know.
const shownUnknown = "unknown"

// lookBehind asks, after a push, whether somebody made the pull request ready
// between the last look before it and the push. It then becomes a draft again.
// When it has merged by then, the report begins with that. Until GitHub has
// answered and shows the push, attemptState.Shown stays, every pass asks again,
// and the run neither merges it nor pushes again.
//
// The error is errOver when the pull request is not open any more.
func (r *Runner) lookBehind(ctx context.Context, s *seen) error {
	st := r.st.attempt(&s.RunAttempt)
	if st.Shown == "" || len(st.Heads) == 0 {
		return nil
	}
	yes, err := r.hold(ctx, s)
	switch {
	case errors.Is(err, errOver) && yes.Merged && yes.HeadSHA != st.Shown:
		same, serr := r.same(ctx, s, st.Shown, yes.HeadSHA)
		if serr != nil {
			return fmt.Errorf("compare what merged as #%d with what it showed before: %w", yes.Number, serr)
		}
		if !same {
			note := fmt.Sprintf("#%d merged just as the run pushed to it, so a person may not have seen that push. Look at what landed.", yes.Number)
			if st.Shown == shownUnknown {
				note = mergedUnknown(yes.Number)
			}
			return errors.Join(r.unseen(s, note), err)
		}
	case errors.Is(err, errOver):
	case errors.Is(err, ErrHeadMoved):
		err = nil // the rules see that
	case err != nil:
		return err
	case yes.Number != 0 && yes.HeadSHA != st.Heads[len(st.Heads)-1]:
		return nil // the push did not arrive, or is not shown yet
	}
	return errors.Join(r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.Shown = "" }), err)
}

// mergedDraft writes down that the pull request has merged although a person had
// made it a draft: from the merge queue, GitHub merges one.
func (r *Runner) mergedDraft(s *seen) error {
	st := r.st.attempt(&s.RunAttempt)
	note := allTheSame(s.PRNumber, st.DraftBy)
	if st.DraftBy == "" || strings.Contains(st.Unseen, note) {
		return nil
	}
	return r.first(s, note)
}

func allTheSame(number int64, by string) string {
	if by == nobodyKnows {
		by = "Somebody"
	}
	return fmt.Sprintf("%s had made #%d a draft, and it has merged since. Unless they did that themselves, look at what landed.", by, number)
}

// theirsMerged looks at the changes that the run has left to whoever made their
// pull request a draft. The note of one that merges all the same, while the run
// goes on, says so instead of that it is a draft.
func (r *Runner) theirsMerged(ctx context.Context) {
	for _, a := range r.current().Attempts {
		s, by := new(seen), r.st.attempt(&a).DraftBy
		s.RunAttempt = a
		was := theirDraft(a.PRNumber, by)
		if a.State != model.AttemptParked || by == "" || !strings.Contains(a.Note, was) || r.isForeign(a.Repo) {
			continue
		}
		if got, err := r.standing(ctx, a.PRNumber); err != nil || got == nil || !got.Merged {
			continue // the log says what went wrong
		}
		err := r.mergedDraft(s)
		if err == nil {
			note := sentence(allTheSame(a.PRNumber, by), strings.TrimLeft(strings.Replace(a.Note, was, "", 1), ". "))
			err = r.patch(ctx, s, model.UpdateAttemptInput{Note: &note})
		}
		r.sayErr(s.Task+" merged", err)
	}
}

// lookNow is lookBehind where something else goes on whatever it says. It reports
// whether the pull request is not open any more.
func (r *Runner) lookNow(ctx context.Context, s *seen) bool {
	err := r.lookBehind(ctx, s)
	what, gone := s.Task+" look behind", errors.Is(err, errOver)
	if err == nil || gone {
		r.quiet(what)
	} else {
		r.sayErr(what, err)
	}
	return gone
}

// mergedUnknown is for a merge after which nobody could ask GitHub, or not on
// this machine.
func mergedUnknown(number int64) string {
	return fmt.Sprintf("#%d has merged, and nobody here knows whether a person has seen the last push of the run. Look at what landed.", number)
}

// unseen writes down that the pull request has merged, and that a person may not
// have seen what it merged with. The report begins with that.
func (r *Runner) unseen(s *seen, note string) error {
	if r.st.attempt(&s.RunAttempt).Behind {
		note = sentence(note, behindNote)
	}
	r.cfg.Metrics.earlyOrder(orderMerged)
	return r.first(s, note)
}

const behindNote = "Nobody here knows whether the work that its last agent finished is in it: if not, look at the machine that ran it."

// first writes down what a person must know of a pull request that has merged.
// The report begins with that, and the note of the task keeps it.
func (r *Runner) first(s *seen, note string) error {
	return r.st.update(func(all *state) {
		st := all.forAttempt(&s.RunAttempt)
		st.Shown, st.Unseen = "", sentence(st.Unseen, note)
		all.First = append(all.First, s.Task+": "+note)
	})
}

// makeReady makes a pull request ready whose checks have passed. The next look at
// it shows whether GitHub now asks somebody for a review or starts more checks,
// and the rules then merge it.
func (r *Runner) makeReady(ctx context.Context, s *seen) error {
	if s.PR == nil {
		return errors.New("there is no pull request to make ready")
	}
	if ok, err := r.mayStart(ctx, s.ID); err != nil || !ok {
		return err
	}
	if err := r.tellReasons(ctx, s); err != nil {
		return err // a reviewer looks at it as soon as it is ready
	}
	err := r.lookBehind(ctx, s)
	if err == nil {
		err = r.undraft(ctx, s)
	}
	if err != nil {
		err = fmt.Errorf("make #%d ready: %w", s.PR.Number, err)
		if !errors.Is(err, errOver) && r.stuck(ctx, fmt.Sprintf("%d ready", s.ID), err) {
			return r.park(ctx, s, model.ParkOutage, "its checks passed, and GitHub gave no answer to what comes before its merge")
		}
		return err
	}
	return nil
}

// stuck reports whether one call to GitHub has failed for long, without being
// refused, while GitHub answers others.
func (r *Runner) stuck(ctx context.Context, key string, err error) bool {
	return err != nil && ctx.Err() == nil && !refused(err) && !r.githubAway(ctx, err) && r.failed(key, 3, giveUpAfter)
}

// undraft makes a pull request ready, unless it is a person's by now: what is
// known of it may be a while old.
func (r *Runner) undraft(ctx context.Context, s *seen) error {
	r.forget(s.ID)
	yes, err := r.stands(ctx, s)
	if err != nil {
		return err
	}
	switch s.PR.Theirs, err = r.theirs(ctx, s, yes); {
	case err != nil:
		return err
	case !yes.Open:
		return errOver
	case yes.HeadSHA != s.PR.HeadSHA:
		return ErrHeadMoved
	case s.PR.Theirs != "" || !yes.Draft:
		return nil
	}
	if err := r.setDraft(ctx, yes.Number, false); err != nil {
		return err
	}
	r.say(s.Task, fmt.Sprintf("made #%d ready to merge.", yes.Number))
	return r.turning(s, "ready")
}

// handOver makes the pull request of a finished change ready for the person who
// gets it, or says why it is still a draft.
func (r *Runner) handOver(ctx context.Context, s *seen) (still string, err error) {
	st, pr, why := r.st.attempt(&s.RunAttempt), s.PR, ""
	switch last := lastAgentOf(s.RunAttempt); {
	case s.PRNumber == 0 || pr != nil && !pr.Open:
		return "", nil
	case pr != nil && pr.Theirs != "":
		return pr.Theirs, nil
	case pr != nil && !pr.Draft:
		return "", nil
	case pr == nil:
		return fmt.Sprintf("#%d may still be a draft, because GitHub could not be asked how its checks do.", s.PRNumber), nil
	case pr.HeadSHA != s.HeadSHA:
		why = "nobody here knows the commit that it shows"
	case s.Change.Kept != "":
		why = "nobody here knows whether the newest work is on it"
	case !st.published(&s.RunAttempt) || st.Lost != nil:
		why = "the newest work is not on it"
	case last != nil && last.Outcome != model.AgentDone:
		why = "its last agent did not finish"
	case pr.Conflicting || s.Change.Conflict:
		why = "it conflicts with the default branch"
	case !run.Passed(pr):
		why = "its checks have not passed"
	default:
		if err = r.undraft(ctx, s); err == nil {
			return pr.Theirs, nil
		}
		why = "GitHub did not make it ready: " + err.Error()
	}
	return fmt.Sprintf("#%d is still a draft, because %s.", pr.Number, strings.TrimSuffix(why, ".")), err
}

// lastAgentOf is the attempt's newest agent, or nil.
func lastAgentOf(a model.RunAttempt) *model.RunAgent {
	if len(a.Agents) == 0 {
		return nil
	}
	return &a.Agents[len(a.Agents)-1]
}

// Turned says who last made a pull request a draft, or ready. See GitHub.
func (g *GitHubREST) Turned(ctx context.Context, number int64) (out Turned, err error) {
	err = g.events(ctx, number, func(e event) {
		switch e.Event {
		case "convert_to_draft", "ready_for_review":
			out = Turned{Draft: e.Event == "convert_to_draft", At: e.At, By: cmp.Or(e.Actor.Login, nobodyKnows)}
		}
	})
	if err != nil || out.At.IsZero() {
		return out, err
	}
	us, err := g.whoami(ctx)
	out.Us = out.By == us
	out.Shared = out.Us && !strings.HasSuffix(us, "[bot]")
	return out, err
}

// openedBy is who opened a pull request, or nobody when the runner's own login did.
// Another App is somebody else, also the one that the runner had before.
func (g *GitHubREST) openedBy(ctx context.Context, p *pull) (string, error) {
	us, err := g.whoami(ctx)
	if p.User.Login == us {
		return "", err
	}
	return orElse(p.User.Login, "somebody"), err
}

// Yes says how a pull request stands. See GitHub.
func (g *GitHubREST) Yes(ctx context.Context, branch string, number int64) (Yes, error) {
	p, err := g.find(ctx, branch, number)
	if err != nil || p == nil {
		return Yes{}, err
	}
	number = p.Number
	out := Yes{Number: number, HeadSHA: p.Head.SHA, OpenedAt: p.CreatedAt, Open: p.State == "open", Merged: p.Merged, Draft: p.Draft}
	if !out.Open {
		return out, nil
	}
	if out.OpenedBy, err = g.openedBy(ctx, p); err != nil || out.OpenedBy != "" {
		return out, err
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
		if r.State != "APPROVED" || r.Commit != p.Head.SHA || !r.At.After(at) {
			continue
		}
		w, err := g.writer(ctx, who)
		if err != nil {
			return Yes{}, err
		}
		if w.yes || w.blind != "" {
			out.Approved, at = who.Login, r.At
		}
	}
	rules, err := g.branchRules(ctx)
	if err != nil || !rules.queue {
		return out, err
	}
	err = g.events(ctx, number, func(e event) {
		switch e.Event {
		case "added_to_merge_queue":
			out.Queued = true
		case "removed_from_merge_queue":
			out.Queued = false
		}
	})
	return out, err
}

// SetDraft makes a pull request a draft, or ready. See GitHub.
func (g *GitHubREST) SetDraft(ctx context.Context, number int64, draft bool) error {
	p, err := g.pull(ctx, number)
	if err != nil {
		return err
	}
	if p.State != "open" {
		return fmt.Errorf("#%d is not open any more", number)
	}
	what, call := "make it ready", "markPullRequestReadyForReview"
	switch {
	case draft && !p.Draft:
		what, call = "make it a draft", "convertPullRequestToDraft" // which takes back an order to merge
	case draft && p.AutoMerge != nil:
		what, call = "take back the order to merge it", "disablePullRequestAutoMerge"
	case draft == p.Draft:
		return nil
	}
	return g.graphQL(ctx, what, "mutation($id:ID!){"+call+"(input:{pullRequestId:$id}){clientMutationId}}", map[string]any{"id": p.NodeID}, nil)
}

// draftsThere finds out before the first task whether the repository can have
// drafts. Without them nothing keeps a half-done change from being merged.
func (g *GitHubREST) draftsThere(ctx context.Context) error {
	var out struct {
		Repository struct {
			Plan struct {
				Drafts bool `json:"draftPullRequests"`
			} `json:"planFeatures"`
		} `json:"repository"`
	}
	owner, name, _ := strings.Cut(g.cfg.Repository, "/")
	err := g.graphQL(ctx, "ask whether "+g.cfg.Repository+" can have draft pull requests, which a run needs",
		`query($owner:String!,$name:String!){repository(owner:$owner,name:$name){planFeatures{draftPullRequests}}}`,
		map[string]any{"owner": owner, "name": name}, &out)
	if err == nil && !out.Repository.Plan.Drafts {
		err = &RefusedError{What: "start a run on " + g.cfg.Repository, Err: errors.New("GitHub allows no draft pull requests there on its plan, and a run keeps each of its own a draft while it works on it")}
	}
	return err
}
