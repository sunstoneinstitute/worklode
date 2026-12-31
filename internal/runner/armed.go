package runner

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"
	"unicode"
	"unicode/utf8"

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
// there that they would have to look at first.

// Yeses is implemented by a GitHub that can say whether a person wants a pull
// request merged as it is.
type Yeses interface {
	// Yes returns what people have said for the merge, read now.
	Yes(ctx context.Context, number int64) (Yes, error)
	// Disarm takes back an order to merge once the checks pass. GitHub may
	// refuse that, so nothing may depend on it.
	Disarm(ctx context.Context, number int64) error
}

// Yes is what people have said for the merge of an open pull request.
type Yes struct {
	HeadSHA  string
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
	// Since returns branch's change as it was at the commit shown, as it is
	// now, and the files of the latter that do not say the same in the former.
	// Each is what the change does since it left the default branch, so what
	// others landed is in none of them. Everything is new since a commit that
	// is not here.
	Since(ctx context.Context, branch, shown string) (was, now, fresh run.Diff, err error)
}

var (
	_ Yeses  = (*GitHubREST)(nil)
	_ Unseen = (*GitRepo)(nil)
)

// Since says what is new in a change. See Unseen.
func (g *GitRepo) Since(ctx context.Context, branch, shown string) (was, now, fresh run.Diff, err error) {
	sha, main, err := g.changeOf(ctx, branch)
	if err != nil {
		return was, now, fresh, err
	}
	now, sides, err := g.diffOf(ctx, main, sha)
	if err != nil {
		return was, now, fresh, err
	}
	if shown, err = g.resolve(ctx, shown); err != nil || shown == "" {
		return was, now, now, err
	}
	was, before, err := g.diffOf(ctx, main, shown)
	if err != nil {
		return was, now, fresh, err
	}
	for i, f := range now.Files {
		if j := slices.IndexFunc(was.Files, func(o run.DiffFile) bool { return o.Path == f.Path }); j < 0 || !sameChange(was.Files[j], f, before[j], sides[i]) {
			fresh.Files = append(fresh.Files, f)
		}
	}
	return was, now, fresh, nil
}

// sameChange is whether two changes do the same to a file. Where the default
// branch has changed the file in between, their lines are compared.
func sameChange(a, b run.DiffFile, was, is [2]side) bool {
	if a.Status != b.Status || a.OldPath != b.OldPath || a.Mode != b.Mode || a.Binary != b.Binary {
		return false
	}
	if was[0] == is[0] {
		return was[1] == is[1]
	}
	return !a.Binary && len(a.Added)+len(a.Removed) > 0 && slices.Equal(a.Added, b.Added) && slices.Equal(a.Removed, b.Removed)
}

// news says why the attempt's newest commits need a person who has seen only
// the commit shown, or nothing when they do not. What the run did not change
// is no reason, and neither is one that person has seen as it is.
func (r *Runner) news(ctx context.Context, s *seen, shown string) (string, error) {
	repo, ok := r.cfg.Repo.(Unseen)
	if !ok {
		return "Nobody can say what is new in it.", nil
	}
	sctx, cancel := r.step(ctx)
	defer cancel()
	was, now, fresh, err := repo.Since(sctx, s.Branch, shown)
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

// mayPush reports whether the attempt's newest commits may go to its pull
// request, or parks the attempt with them in a copy. yes is what people had
// said just before the push, for armedSince.
func (r *Runner) mayPush(ctx context.Context, s *seen, number int64) (yes Yes, err error) {
	gh, ok := r.cfg.GitHub.(Yeses)
	if !ok || number == 0 {
		return Yes{}, nil
	}
	sctx, cancel := r.step(ctx)
	defer cancel()
	yes, err = gh.Yes(sctx, number)
	r.githubAway(ctx, err)
	if err != nil {
		return yes, fmt.Errorf("read who wants #%d merged: %w", number, err)
	}
	said := yes.say(number)
	ours := yes.HeadSHA == s.HeadSHA || slices.Contains(r.st.attempt(&s.RunAttempt).Heads, yes.HeadSHA)
	if said == "" || !ours { // the push itself finds a commit of somebody else
		return yes, nil
	}
	why, err := r.news(ctx, s, yes.HeadSHA)
	if err != nil || why == "" {
		return yes, err
	}
	place, err := r.keepElsewhere(ctx, &s.RunAttempt)
	if err != nil {
		if !r.failed(fmt.Sprintf("keep %d", s.ID), 3, giveUpAfter) {
			return yes, err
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
		return yes, err
	}
	return yes, errLeft
}

// armedSince looks again after a push. Whoever told GitHub to merge the pull
// request in the meantime meant what it showed before. before is what they had
// said then.
func (r *Runner) armedSince(ctx context.Context, s *seen, before Yes) error {
	gh, ok := r.cfg.GitHub.(Yeses)
	number := s.PRNumber
	if !ok || before.HeadSHA == "" || before.Armed != "" {
		return nil
	}
	sctx, cancel := r.step(ctx)
	defer cancel()
	now, err := gh.Yes(sctx, number)
	if err != nil || now.Armed == "" {
		r.sayErr(s.Task+" armed", err)
		return nil
	}
	why, err := r.news(ctx, s, before.HeadSHA)
	if err != nil || why == "" {
		r.sayErr(s.Task+" armed", err)
		return nil
	}
	said := now.say(number) + " while the run pushed to it"
	if err := gh.Disarm(sctx, number); err != nil {
		r.sayErr(s.Task+" armed", fmt.Errorf("take back the order to merge #%d: %w", number, err))
		r.cfg.Metrics.unseenCommits(unseenArmed)
		note := sentence(said+", and that needs a person: "+lower(why),
			fmt.Sprintf("GitHub does not let the run take the order back, so #%d merges as soon as its checks pass. Look at it first.", number))
		if err := r.st.update(func(st *state) { st.First = append(st.First, s.Task+": "+note) }); err != nil {
			return err
		}
		if err := r.park(ctx, s, model.ParkReview, note); err != nil {
			return err
		}
		return errLeft
	}
	r.cfg.Metrics.unseenCommits(unseenDisarmed)
	note := said + ", and the run took the order back."
	r.say(s.Task, note)
	return r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.Disarmed = note })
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
func (g *GitHubREST) Yes(ctx context.Context, number int64) (Yes, error) {
	p, err := g.pull(ctx, number)
	if err != nil {
		return Yes{}, err
	}
	out := Yes{HeadSHA: p.Head.SHA}
	if p.State != "open" {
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
