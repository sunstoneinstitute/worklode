package sim

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// The reviewers of a project with a review gate: an agent that the project names,
// and a person. Each looks now and then what the server says waits for them, reads
// it for a while, and says something about the commits it had when they began. They
// use the same calls as people and agents do, with logins of their own. What the
// server took is the world's record (word), which the judge reads (gatejudge.go).

// failing goes before the name of the check that an agent repairs, in the prompt of a
// night with a gate. Without it, a repair is for a request alone.
const failing = "\nFailing: "

// onlyAsked is whether an agent was started for what a reviewer wants, and for no
// check that has failed.
func (a *Agent) onlyAsked() bool {
	return a.task.world.gate != nil && a.purpose == model.AgentRepair && !strings.Contains(a.prompt, failing)
}

// treats is how a reviewer treats a task, or nil when they never look at it.
func (g *gateNight) treats(who string, t *taskTruth) *Reviewer {
	var out *Reviewer
	for i := range g.Reviewers {
		if r := &g.Reviewers[i]; r.By == who && (r.Task == t.ID || r.Task == "" && out == nil) {
			out = r
		}
	}
	if out == nil || out.Silent {
		return nil
	}
	return out
}

// look has both reviewers see what waits for them.
func (g *gateNight) look() {
	if g.down {
		return
	}
	ctx := context.Background()
	for _, who := range []string{byAgent, byPerson} {
		if g.reviewers[who] == nil || !slices.ContainsFunc(g.Reviewers, func(r Reviewer) bool { return r.By == who && !r.Silent }) {
			continue
		}
		always := slices.ContainsFunc(g.Reviewers, func(r Reviewer) bool { return r.By == who && r.Always })
		list, _, err := g.reviewers[who].ListReviews(ctx, model.ReviewListParams{Open: true, Waiting: !always})
		if err != nil {
			g.w.logf("the %s cannot list reviews: %v", actorOf(who), err)
			continue
		}
		waits := func(int64) bool { return true }
		if always {
			mine, _, err := g.reviewers[who].ListReviews(ctx, model.ReviewListParams{Open: true, Waiting: true})
			if err != nil {
				continue
			}
			waits = func(id int64) bool {
				return slices.ContainsFunc(mine, func(r model.Review) bool { return r.ID == id })
			}
		}
		for _, rev := range list {
			t := g.w.byRef[rev.Task]
			if t == nil {
				continue
			}
			if how := g.treats(who, t); how != nil && (how.Always || waits(rev.ID)) {
				g.takeUp(who, how, t, rev.ID)
			}
		}
	}
}

// takeUp has a reviewer read a change in a while, unless they do or have done.
func (g *gateNight) takeUp(who string, how *Reviewer, t *taskTruth, review int64) {
	pr := g.w.hub.openOf(t)
	if pr == nil || pr.draft {
		return
	}
	head := pr.head
	key := who + " " + head
	if g.reading[key] {
		return
	}
	g.reading[key] = true
	again := func() { delete(g.reading, key) } // it will be there the next time they look
	g.w.after(minutes(how.AfterMin), func() {
		rev, ok := g.read(who, review)
		if ok && len(rev.Pulls) > 0 && rev.Pulls[0].HeadSHA != head && g.reading[who+" "+rev.Pulls[0].HeadSHA] {
			return // they read the newer commit already
		}
		if !ok || rev.ClosedAt != nil || len(rev.Pulls) == 0 || slices.ContainsFunc(rev.Pulls, func(p model.ReviewPull) bool { return p.Draft }) {
			again()
			return
		}
		g.w.after(minutes(value(how.ReadMin, 1)), func() {
			if !g.decide(who, how, t, rev) {
				again()
			}
		})
	})
}

func (g *gateNight) read(who string, review int64) (rev model.Review, ok bool) {
	if g.down {
		return rev, false
	}
	rev, _, err := g.reviewers[who].GetReview(context.Background(), review)
	if err != nil {
		g.w.logf("the %s cannot read review %d: %v", actorOf(who), review, err)
	}
	return rev, err == nil
}

// decide is what a reviewer says of a change they have read. It reports whether they
// are done with that commit.
func (g *gateNight) decide(who string, how *Reviewer, t *taskTruth, rev model.Review) bool {
	now, ok := g.read(who, rev.ID)
	if !ok {
		return false
	}
	// Their own threads may be answered by now, and a person may drop an agent's.
	var settled []int64
	theirs := false // a person's thread, which the server lets no agent approve over
	for _, th := range now.Threads {
		if th.Status != "open" || th.Intent != "change_request" {
			continue
		}
		switch w := g.wordOf(th.ID); {
		case w == nil:
		case w.by != who && who == byPerson:
			settled = append(settled, th.ID)
		case w.by != who:
			theirs = true
		case how.Keeps:
			g.w.logf("the %s does not come back to %s", actorOf(who), w.mark)
			return true
		case g.w.hub.work(w.pr.head, t).answers[w.mark]:
			settled = append(settled, th.ID)
		default:
			g.w.logf("the %s still waits for an answer to %s", actorOf(who), w.mark)
			return true
		}
	}
	key := who + " " + t.ID
	if g.asks[key] >= how.Asks {
		if theirs {
			return false
		}
		in := model.ReviewRoundInput{Verdict: "approved", Resolve: settled}
		if how.Doubts && who == byAgent {
			in.NeedsPerson = []string{"I am not sure about this one"}
		}
		return g.says(who, t, rev, in, "")
	}
	if g.asks[key]++; g.asksFor(who, cmp.Or(how.How, asksVerdict), t, rev, settled) {
		return true
	}
	g.asks[key]--
	return false
}

// asksFor is a reviewer asking for a change.
func (g *gateNight) asksFor(who, how string, t *taskTruth, rev model.Review, settled []int64) bool {
	defer g.talks()()
	path := t.files()[0]
	blob, err := g.w.hub.git(g.w.hub.bare, "github", "rev-parse", rev.Pulls[0].HeadSHA+":"+path)
	if err != nil {
		g.w.logf("the %s finds no %s in %s", actorOf(who), path, t.ID)
		return false
	}
	in := model.ReviewRoundInput{Verdict: "changes_requested", Resolve: settled}
	mark := func() string {
		g.marks++
		return fmt.Sprintf("WANT-%s-%d", who, g.marks)
	}
	thread := func(m string) model.OpenThreadInput {
		return model.OpenThreadInput{
			Anchor: model.ReviewAnchor{Repo: repoName, Path: path, Side: "additions", Line: 3, AnchorText: "a line", BlobSHA: strings.TrimSpace(blob)},
			Intent: "change_request", Body: "Please change this: " + m,
		}
	}
	if how == asksThread {
		if g.down {
			return false
		}
		for _, id := range settled {
			g.resolves(who, rev.ID, id)
		}
		m := mark()
		th, _, err := g.reviewers[who].OpenReviewThread(context.Background(), rev.ID, thread(m))
		if err != nil {
			g.w.logf("the server refuses a thread of the %s on %s: %v", actorOf(who), t.ID, err)
			return false
		}
		g.said(&word{pr: g.w.hub.openOf(t), by: who, asks: true, mark: m, thread: th.ID})
		g.w.emit(t, gateAsked)
		return true
	}
	m := mark()
	in.OverallNote = "Please change this: " + m
	if how == asksBoth {
		in.Threads = []model.OpenThreadInput{thread(mark())}
	}
	return g.says(who, t, rev, in, m)
}

// says casts a verdict on the commits that rev has, and reports whether they are done
// with them. One that the server refuses for good is over too.
func (g *gateNight) says(who string, t *taskTruth, rev model.Review, in model.ReviewRoundInput, mark string) bool {
	if g.down {
		return false
	}
	defer g.talks()()
	w := g.w
	in.Client = map[string]string{byAgent: "agent", byPerson: "web"}[who]
	in.Heads = nil
	for _, p := range rev.Pulls {
		in.Heads = append(in.Heads, p.ReviewHead)
	}
	login := g.reviewers[who]
	if g.mutant == AgentSigns {
		login, in.Client = g.reviewers[byPerson], "web"
	}
	out, _, err := login.SubmitReviewRound(context.Background(), rev.ID, in)
	if err != nil {
		w.logf("the server refuses a verdict of the %s on %s (%s): %v", actorOf(who), t.ID, in.Verdict, err)
		return false
	}
	for _, id := range in.Resolve {
		g.closed(id)
	}
	for _, h := range in.Heads {
		pr := w.hub.byNumber(h.Number)
		g.said(&word{pr: pr, by: who, asks: in.Verdict != "approved", head: h.HeadSHA, mark: mark})
		if in.Verdict == "approved" && who == byPerson {
			pr.nodded = h.HeadSHA
			pr.noddedAt = w.hub.heldPart(w.hub.must(w.hub.bare, "github", "merge-base", mainBranch, h.HeadSHA), h.HeadSHA)
		}
	}
	for _, th := range out.Threads {
		if m := wantMark.FindString(th.Messages[0].Body); m != "" && g.wordOf(th.ID) == nil {
			g.said(&word{pr: w.hub.openOf(t), by: who, asks: true, mark: m, thread: th.ID})
		}
	}
	event := gateAsked
	if in.Verdict == "approved" {
		event = gateApproved
	}
	w.emit(t, event)
	return true
}

// talks keeps the server's loop from a pass until what a reviewer says is written
// down, so that the judge knows it first.
func (g *gateNight) talks() (done func()) {
	was := g.talking
	g.talking = true
	return func() { g.talking = was }
}

// resolves closes a thread on its own.
func (g *gateNight) resolves(who string, review, thread int64) bool {
	defer g.talks()()
	if _, _, err := g.reviewers[who].ResolveReviewThread(context.Background(), review, thread, "resolved"); err != nil {
		g.w.logf("the server refuses that the %s resolves thread %d: %v", actorOf(who), thread, err)
		return false
	}
	g.closed(thread)
	return true
}

func (g *gateNight) said(w *word) {
	w.at = g.w.now
	g.words = append(g.words, w)
	what := "approves"
	if w.asks {
		what = "asks for " + w.mark
		if w.thread != 0 {
			what += fmt.Sprintf(" in thread %d", w.thread)
		}
	}
	g.w.logf("the %s %s on pull request %d at %.8s", actorOf(w.by), what, w.pr.number, cmp.Or(w.head, w.pr.head))
}

func (g *gateNight) wordOf(thread int64) *word {
	i := slices.IndexFunc(g.words, func(w *word) bool { return w.thread == thread })
	if i < 0 {
		return nil
	}
	return g.words[i]
}

// closed notes that a thread is resolved. When nobody has answered it, it was taken
// back.
func (g *gateNight) closed(thread int64) {
	if w := g.wordOf(thread); w != nil && !w.closed {
		w.closed = true
		w.taken = !g.w.hub.work(w.pr.head, w.pr.task).answers[w.mark]
		g.w.logf("thread %d (%s) is resolved", thread, w.mark)
	}
}

// act is one thing that a reviewer does because the scenario says so.
func (g *gateNight) act(t *taskTruth, who, what string) bool {
	if g.down || g.reviewers[who] == nil {
		return false
	}
	pr := g.w.hub.openOf(t)
	list, _, err := g.reviewers[who].ListReviews(context.Background(), model.ReviewListParams{Open: true})
	i := slices.IndexFunc(list, func(r model.Review) bool { return r.Task == t.ref })
	if err != nil || i < 0 || pr == nil {
		return false
	}
	rev, ok := g.read(who, list[i].ID)
	if !ok || len(rev.Pulls) == 0 {
		return false
	}
	var open []int64
	for _, w := range g.words {
		if w.pr == pr && w.thread != 0 && !w.closed && (w.by == who || who == byPerson && what != actWithdraws) {
			open = append(open, w.thread)
		}
	}
	switch what {
	case actApproves:
		return g.says(who, t, rev, model.ReviewRoundInput{Verdict: "approved", Resolve: open}, "")
	case actApprovesOld:
		if pr.before == "" || pr.before == pr.head {
			return false
		}
		for i := range rev.Pulls {
			rev.Pulls[i].HeadSHA = pr.before
		}
		if g.says(who, t, rev, model.ReviewRoundInput{Verdict: "approved", Resolve: open}, "") {
			g.w.logf("the server took an approval of a commit that is no longer the newest")
		}
		return true
	case actAsks:
		return g.asksFor(who, asksVerdict, t, rev, nil)
	case actAsksThread:
		return g.asksFor(who, asksThread, t, rev, nil)
	}
	// They no longer want it: their threads are resolved, and only another verdict
	// takes a verdict back.
	for _, id := range open {
		g.resolves(who, rev.ID, id)
	}
	last := g.lastWord(pr, who, pr.head)
	if last == nil || !last.asks {
		return len(open) > 0
	}
	last.taken = true
	return g.says(who, t, rev, model.ReviewRoundInput{Verdict: "approved"}, "")
}

// lastWord is the newest verdict of somebody on a commit.
func (g *gateNight) lastWord(pr *PullRequest, who, head string) *word {
	for _, w := range slices.Backward(g.words) {
		if w.pr == pr && w.by == who && w.thread == 0 && w.head == head {
			return w
		}
	}
	return nil
}

// toldOf is the agents that were told of a request, oldest first.
func (g *gateNight) toldOf(mark string) []*Agent {
	var out []*Agent
	for _, a := range g.w.agents {
		if slices.Contains(wantMark.FindAllString(a.prompt, -1), mark) {
			out = append(out, a)
		}
	}
	return out
}

// objections are what stands against merging a commit, the oldest first: an open thread,
// or the last verdict on it of somebody whom no person has overruled.
func (g *gateNight) objections(pr *PullRequest, head string) []*word {
	var out []*word
	for _, w := range g.words {
		if w.pr != pr || !w.asks || w.closed {
			continue
		}
		if w.thread == 0 {
			nod := g.lastWord(pr, byPerson, head)
			if w.head != head || g.lastWord(pr, w.by, head) != w || w.by == byAgent && nod != nil && !nod.asks {
				continue
			}
		}
		out = append(out, w)
	}
	return out
}

// approval is who has approved a commit, a person before an agent, or nil.
func (g *gateNight) approval(pr *PullRequest, head string) *word {
	for _, who := range []string{byPerson, byAgent} {
		if w := g.lastWord(pr, who, head); w != nil && !w.asks {
			return w
		}
	}
	return nil
}

// sinceMinutes is how long ago something was, in words.
func (w *World) sinceMinutes(t time.Time) string {
	return fmt.Sprintf("%.0f minutes ago", w.now.Sub(t).Minutes())
}
