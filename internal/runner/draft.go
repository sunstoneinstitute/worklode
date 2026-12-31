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
	Say   string `json:"say"`
	Head  string `json:"head"` // or shownUnknown
	Order bool   `json:"order,omitempty"`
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

// hold sees to it that nobody can merge the attempt's pull request, before the
// run does something that ends in a push to it. It returns what GitHub showed
// after the last change: a draft, in no merge queue, without an order to merge,
// and at a commit of the run. There is no pull request when the number is zero.
//
// The error is errOver when it is not open any more, which is written down then,
// and ErrHeadMoved when somebody else has pushed. A RefusedError means that it
// does not become such a draft now.
func (r *Runner) hold(ctx context.Context, s *seen) (yes Yes, err error) {
	for range holdTries {
		sctx, cancel := r.step(ctx)
		yes, err = r.cfg.GitHub.Yes(sctx, s.Branch, s.PRNumber)
		cancel()
		r.githubAway(ctx, err)
		if err != nil {
			return yes, fmt.Errorf("read how the pull request of %s stands: %w", s.Task, err)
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
		case yes.held():
			return yes, nil
		}
		r.forget(s.ID)
		// Out of the queue first: a draft stays in it, and merges from there.
		if yes.Queued {
			err = r.takeOut(ctx, s, yes)
		} else if err = r.agree(s, yes); err == nil {
			err = r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.ReadyHead = "" })
			if err == nil {
				err = r.setDraft(ctx, yes.Number, true)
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
	if st.Agreed != nil && next == *st.Agreed {
		return nil
	}
	r.cfg.Metrics.earlyOrder(orderTaken)
	return r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.Agreed = &next })
}

// agreedNote is that for the person who gets the pull request, and whether it
// has changed since. queued is whether it could not be taken out of the queue.
func (r *Runner) agreedNote(ctx context.Context, s *seen, queued bool) string {
	was := r.st.attempt(&s.RunAttempt).Agreed
	if was == nil {
		return ""
	}
	note := was.Say
	if was.Order && !queued {
		note += ", and the run took that back"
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
		note = sentence(note, "Nobody here knows whether the work that its last agent finished is in it: if not, look at the machine that ran it.")
	}
	r.cfg.Metrics.earlyOrder(orderMerged)
	return r.st.update(func(all *state) {
		st := all.forAttempt(&s.RunAttempt)
		st.Shown, st.Unseen = "", note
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
	if r.st.attempt(&s.RunAttempt).ReadyHead == s.PR.HeadSHA {
		return r.park(ctx, s, model.ParkTaken, fmt.Sprintf("this run did not make #%d a draft, so somebody may not want it merged", s.PR.Number))
	}
	if err := r.lookBehind(ctx, s); err != nil {
		return err
	}
	r.forget(s.ID)
	if err := r.setDraft(ctx, s.PR.Number, false); err != nil {
		return fmt.Errorf("make #%d ready: %w", s.PR.Number, err)
	}
	r.say(s.Task, fmt.Sprintf("made #%d ready to merge.", s.PR.Number))
	return r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.ReadyHead = s.PR.HeadSHA })
}

// handOver makes the pull request of a finished change ready for the person who
// gets it, or says why it is still a draft.
func (r *Runner) handOver(ctx context.Context, s *seen) (still string, err error) {
	st, pr, why := r.st.attempt(&s.RunAttempt), s.PR, ""
	switch last := lastAgentOf(s.RunAttempt); {
	case s.PRNumber == 0 || pr != nil && (!pr.Open || !pr.Draft || st.ReadyHead == pr.HeadSHA):
		return "", nil // or a person has made it a draft
	case pr == nil:
		return fmt.Sprintf("#%d may still be a draft, because GitHub could not be asked how its checks do.", s.PRNumber), nil
	case pr.HeadSHA != s.HeadSHA:
		why = "somebody else has pushed to it"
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
		if err = r.setDraft(ctx, pr.Number, false); err == nil {
			return "", nil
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
