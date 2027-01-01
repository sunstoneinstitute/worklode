package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
)

// view is one pass's picture of the run.
type view struct {
	run      model.Run
	at       time.Time // when the server was asked for run
	attempts []*seen
	left     []Status // sandboxes whose launch the server has closed
}

// seen is one open attempt with everything known about it.
type seen struct {
	run.Attempt
	box *Status
	// starting is set while the launch is paid for and its sandbox is not up.
	starting bool
	// unknown says why the facts are incomplete; the rules may then only stop
	// things.
	unknown string
	// foreign is set when the task is in a repository this runner cannot work.
	foreign bool
	// settled is set once this pass has settled its last launch.
	settled bool
	// hold is what holds a change that is handed over now (run.Action).
	hold string
}

func isOpen(a model.RunAttempt) bool {
	return a.EndedAt == nil && a.State != model.AttemptLanded && a.State != model.AttemptParked
}

func openAttempts(r model.Run) []model.RunAttempt {
	var out []model.RunAttempt
	for _, a := range r.Attempts {
		if isOpen(a) {
			out = append(out, a)
		}
	}
	return out
}

func newView(cur model.Run, at time.Time, boxes []Status) *view {
	w := &view{run: cur, at: at}
	byAgent := make(map[int64]*Status, len(boxes))
	for i := range boxes {
		byAgent[boxes[i].AgentID] = &boxes[i]
	}
	open := map[int64]bool{}
	for _, a := range openAttempts(cur) {
		s := &seen{Attempt: run.Attempt{RunAttempt: a, Taken: a.LeaseLost}}
		for i := range a.Agents {
			if a.Agents[i].EndedAt == nil {
				agent := a.Agents[i]
				s.Sandbox.Agent = &agent
				s.box = byAgent[agent.ID]
				open[agent.ID] = true
			}
		}
		if s.box != nil {
			s.Sandbox.Alive = s.box.Alive
		}
		w.attempts = append(w.attempts, s)
	}
	for _, box := range boxes {
		if !open[box.AgentID] {
			w.left = append(w.left, box)
		}
	}
	return w
}

// gather fills in the facts of every open attempt. An attempt a job is still
// working on keeps what the server says, and its actions are dropped.
func (r *Runner) gather(ctx context.Context, w *view) {
	modelDown, asked := false, false
	broken := map[int64]error{}
	for _, s := range w.attempts {
		s.foreign = r.isForeign(s.Repo)
		s.Moved = r.st.attempt(&s.RunAttempt).Moved
		if s.Sandbox.Agent != nil {
			asked = true
			err := r.guarded(func() error {
				modelDown = r.sandboxFacts(w, s).Down || modelDown
				return nil
			})
			if err != nil {
				broken[s.ID] = err
			}
		} else if st := r.st.attempt(&s.RunAttempt); st.Result != nil && lastAgent(s.RunAttempt) == st.Result.Agent {
			// What the last agent said stays known after its launch is closed.
			s.Sandbox.Result, s.Sandbox.Note = st.Result.Outcome, st.Result.Note
		} else if st.Stopped != nil && lastAgent(s.RunAttempt) == st.Stopped.Agent {
			s.Sandbox.Note = st.Stopped.Note
		}
	}
	if asked {
		r.note(run.ServiceModel, !modelDown)
	} else {
		// No agent is left to find out whether the model answers again. After a
		// while the next one may try.
		var try bool
		r.set(func() {
			h := r.health[run.ServiceModel]
			try = h.fails > 0 && r.cfg.Now().Sub(h.last) >= modelRetry
		})
		if try {
			r.note(run.ServiceModel, true)
		}
	}

	// Somebody else is asked for first in every pass, so that one slow answer
	// does not hold up the same tasks each time.
	var turn int
	r.set(func() { turn = r.turn; r.turn++ })
	for i := range w.attempts {
		s := w.attempts[(i+turn)%len(w.attempts)]
		err := broken[s.ID]
		if err == nil {
			err = r.guarded(func() error { r.attemptFacts(ctx, w, s); return nil })
		}
		if err != nil {
			r.cannotHandle(ctx, s, err)
		} else {
			r.quiet(s.Task + " look")
			r.worked(fmt.Sprintf("%d look", s.ID))
		}
	}

	// Nobody asked GitHub anything this pass. If it was failing, find out
	// whether it still is, or it would stay down for ever.
	var failing, asking bool
	r.set(func() {
		h := r.health[run.ServiceGitHub]
		failing, asking = h.fails > 0, h.last.Equal(r.cfg.Now())
	})
	if failing && !asking {
		sctx, cancel := r.step(ctx)
		_, err := r.cfg.GitHub.DefaultBranchHead(sctx)
		cancel()
		r.note(run.ServiceGitHub, err == nil || refused(err))
	}
}

// attemptFacts fills in what is known of one attempt outside its sandbox.
func (r *Runner) attemptFacts(ctx context.Context, w *view, s *seen) {
	if r.isBusy(s.ID) {
		s.unknown = "it is being worked on"
		r.changeFacts(ctx, s, false)
		return
	}
	r.keepAlive(ctx)
	if s.box != nil && s.box.Alive && w.run.State != model.RunEnded && r.saveDue(s.RunAttempt, *s.box) {
		r.copyLive(ctx, s.RunAttempt, *s.box)
	}
	r.pullRequestFacts(ctx, s)
	r.changeFacts(ctx, s, s.Sandbox.Agent == nil && !s.foreign)
	r.gateFacts(ctx, s)
}

// isForeign reports whether a task is in a repository this runner cannot work.
func (r *Runner) isForeign(repo string) bool {
	return r.cfg.Repository != "" && repo != "" && !strings.EqualFold(repo, r.cfg.Repository)
}

func (r *Runner) note(s run.Service, ok bool) {
	now := r.cfg.Now()
	var down bool
	r.set(func() { r.health[s].note(now, ok); down = r.health[s].down(now) })
	r.cfg.Metrics.service(s, down)
}

func lastAgent(a model.RunAttempt) int64 {
	if len(a.Agents) == 0 {
		return 0
	}
	return a.Agents[len(a.Agents)-1].ID
}

// sandboxFacts says how the attempt's open launch is doing.
func (r *Runner) sandboxFacts(w *view, s *seen) Usage {
	agent := s.Sandbox.Agent
	l, known := r.st.launch(agent.ID)
	now := r.cfg.Now()
	if s.box != nil && s.box.Alive {
		r.reopen(agent.ID, l)
	}
	u := r.cfg.Meter.Usage(agent.ID)
	if known && l.Metered && (l.Started || s.box != nil) {
		// The meter keeps a launch inside its reservation. Should it fail, the
		// launch has to end all the same.
		s.Sandbox.OutOfMoney = u.OutOfMoney || u.Stopped != "" || u.SpentMicros > agent.ReservedMicros
		if u.Stopped != "" {
			s.Sandbox.Note = "the meter stopped its agent: " + u.Stopped
			r.sayErr(fmt.Sprintf("meter %d", agent.ID), fmt.Errorf("%s: the meter lets its agent spend nothing more: %s", s.Task, u.Stopped))
		}
	}
	switch {
	case s.box != nil:
		if known && !l.Started {
			// The runner died between starting it and writing that down, or the
			// launcher's answer was lost.
			r.sayErr("state", r.st.updateLaunch(agent.ID, func(l *launch) { l.Started = true }))
		}
		s.Sandbox.Alive = s.box.Alive
		if s.box.Result != nil {
			s.Sandbox.Result, s.Sandbox.Note = s.box.Result.Outcome, orElse(s.box.Result.Note, s.Sandbox.Note)
		}
		s.Sandbox.ProgressAt = latest(agent.StartedAt, u.LastCallAt, s.box.ActiveAt)
	case known && !l.Started && !l.gaveUp(now):
		s.starting, s.Sandbox.Preparing = true, true
		s.Sandbox.Alive = true // not dead, at least: nothing was lost
		s.Sandbox.ProgressAt = agent.StartedAt
	case !known && r.st.asking(&s.RunAttempt):
		s.starting, s.Sandbox.Preparing = true, true // the next pass asks for the answer again
		s.Sandbox.Alive = true
		s.Sandbox.ProgressAt = now
	case known && l.Started:
		s.Sandbox.ProgressAt = agent.StartedAt // it ran, and nothing of it is left
	} // else it never ran here, which no progress at all says
	return u
}

func orElse(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func latest(ts ...time.Time) time.Time {
	var out time.Time
	for _, t := range ts {
		if t.After(out) {
			out = t
		}
	}
	return out
}

// pullRequestFacts fills in the pull request and the deploy, asking GitHub
// only when the last answer is old. While an agent works on it the answer may
// be older: all that counts then is whether somebody closed or merged it.
func (r *Runner) pullRequestFacts(ctx context.Context, s *seen) {
	if s.State == model.AttemptMerged {
		// Nothing about it can change any more.
		s.PR = &run.PullRequest{Number: s.PRNumber, HeadSHA: s.HeadSHA, Merged: true, MergeSHA: s.MergeSHA, ChecksDone: true}
		r.deployFacts(ctx, s)
		return
	}
	if s.HeadSHA == "" && s.PRNumber == 0 && len(r.st.attempt(&s.RunAttempt).Heads) == 0 && !r.openedElsewhere(ctx, s) {
		return // nothing of it is on GitHub
	}
	now := r.cfg.Now()
	var p *poll
	r.set(func() { p = r.polls[s.ID] })
	every := r.cfg.PollEvery
	if s.Sandbox.Agent != nil {
		every = max(every, agentPollEvery)
	}
	old := p == nil || now.Sub(p.at) >= every
	if end := r.current().EndedAt; end != nil && !old {
		old = p.at.Before(*end) // the note it is parked with must say how it stands
	}
	if old && !r.skipGitHub() {
		sctx, cancel := r.step(ctx)
		pr, err := r.cfg.GitHub.PullRequest(sctx, s.Branch, s.PRNumber)
		cancel()
		r.askedGitHub(ctx, "read the pull request of "+s.Task, err)
		r.shown(ctx, s, err)
		var asked *string
		if err == nil && pr != nil && pr.Open && s.Earlier != nil && s.Earlier.Finished {
			// Its agents are not told of it, so no push answers it.
			asked, err = r.wanted(ctx, s)
			r.askedGitHub(ctx, "read what people want of "+s.Task, err)
			if refused(err) {
				err = nil // nobody can look
			}
			if err != nil {
				p = nil // without that the rules may not merge it, nor give it up
			}
		}
		if err == nil && pr != nil {
			if pr.Open && pr.Draft && r.st.attempt(&s.RunAttempt).Ordered != "" {
				// The run makes nothing a draft that it has ordered to merge. One
				// merges from the queue too, however long GitHub takes to say whose
				// it is.
				out := r.takeOut(ctx, s, Yes{Number: pr.Number, HeadSHA: pr.HeadSHA})
				if r.sayErr(s.Task+" queue", out); out == nil {
					s.unknown = "it was in the merge queue as a draft"
					return
				}
			}
			pr.Theirs, err = r.theirs(ctx, s, Yes{Number: pr.Number, OpenedBy: pr.OpenedBy, Draft: pr.Draft})
			if r.askedGitHub(ctx, "read whose the pull request of "+s.Task+" is", err); err != nil {
				p = nil
			}
		}
		if err == nil {
			p = &poll{pr: pr, asked: asked, at: now}
			r.set(func() { r.polls[s.ID] = p })
		}
	}
	if p == nil {
		if s.Sandbox.Agent == nil {
			s.unknown = "GitHub has not said how its pull request is doing"
		}
		return
	}
	if p.pr == nil {
		return
	}
	pr := *p.pr
	pr.Asked = p.asked
	pr.Checks = slices.Clone(pr.Checks)
	r.reconcile(ctx, s, &pr)
	s.PR = &pr
	if pr.Merged {
		r.deployFacts(ctx, s)
	}
}

// openedElsewhere looks for a pull request that a lost machine opened for the
// attempt and never told the server of, and does that now. Whose work is in it
// nobody here knows, so the attempt does not go on with it.
func (r *Runner) openedElsewhere(ctx context.Context, s *seen) bool {
	if !noRecordOf(s, r.st.attempt(&s.RunAttempt)) {
		return false
	}
	const unknown = "GitHub has not said whether its work is there"
	if r.skipGitHub() {
		s.unknown = unknown
		return false
	}
	sctx, cancel := r.step(ctx)
	yes, err := r.cfg.GitHub.Yes(sctx, s.Branch, 0)
	cancel()
	r.askedGitHub(ctx, "look for a pull request of "+s.Task, err)
	if err != nil {
		if !refused(err) {
			s.unknown = unknown
		}
		return false
	}
	if yes.Number == 0 || !r.own(s).Is(yes.Number, yes.HeadSHA, yes.OpenedAt) {
		return false
	}
	if err := r.patch(ctx, s, model.UpdateAttemptInput{HeadSHA: &yes.HeadSHA, PRNumber: &yes.Number}); err != nil {
		s.unknown = "the server does not know its pull request yet"
		r.sayErr(s.Task+" head", err)
		return false
	}
	return true
}

// noRecord is why a person looks at the work of an agent whose runner is gone.
const noRecord = "No record is left of what the agent said about this change."

// noRecordOf is whether the attempt's last agent finished, and this runner has
// saved nothing of it: another machine ran it.
func noRecordOf(s *seen, st attemptState) bool {
	if s.box != nil || len(s.Agents) == 0 {
		return false
	}
	last := s.Agents[len(s.Agents)-1]
	return last.EndedAt != nil && last.Outcome == model.AgentDone && st.Lost == nil && (st.Save == nil || st.Save.Agent != last.ID)
}

// reconcile squares what GitHub says with what the runner knows it did: it
// finishes a write whose record a kill cut off, and does not take GitHub's
// delay for somebody else's doing.
func (r *Runner) reconcile(ctx context.Context, s *seen, pr *run.PullRequest) {
	st := r.st.attempt(&s.RunAttempt)
	now := r.cfg.Now()

	if ours := slices.Contains(st.Heads, pr.HeadSHA); pr.HeadSHA != s.HeadSHA && (ours || s.PRNumber != 0) {
		switch {
		case pr.Merged, ours && (!pr.Open || s.HeadSHA == "" || pr.HeadSHA == st.Heads[len(st.Heads)-1]):
			// The push arrived and the runner died before telling the server. Or
			// it ended with this commit, and nothing newer is in it.
			in := model.UpdateAttemptInput{HeadSHA: &pr.HeadSHA, PRNumber: &pr.Number}
			if err := r.patch(ctx, s, in); err != nil {
				s.unknown = "the server does not know its commit yet"
				r.sayErr(s.Task+" head", err)
			}
		case ours && now.Sub(st.PushedAt) < lagAfter:
			// GitHub still shows the head before the runner's last push.
			pr.HeadSHA = s.HeadSHA
			pr.Checks, pr.ChecksDone, pr.Conflicting = nil, false, false
		}
	}

	if re := st.Rerun; re != nil {
		sent := re.Sent
		for i := range pr.Checks {
			c := &pr.Checks[i]
			switch {
			case c.RunID != re.RunID, re.Check != "" && c.Name != re.Check:
			case c.Conclusion == "" || c.Attempt > re.Attempt:
				sent = true // it arrived, whether or not the runner lived to see the answer
			case re.Sent && c.Conclusion != "success" && c.FinishedAt.Before(re.At) && now.Sub(re.At) < lagAfter:
				// The repeat was asked for and GitHub still shows the failure.
				c.Conclusion, c.Log = "", ""
				pr.ChecksDone = false
			}
		}
		if sent && s.Reruns < re.Reruns {
			if err := r.patch(ctx, s, model.UpdateAttemptInput{Reruns: &re.Reruns}); err != nil {
				r.sayErr(s.Task+" reruns", err)
			}
		}
	}

	// A change that was pushed again, or that the runner took out itself, has
	// not been thrown out of the queue. Nor has one that left it before this
	// attempt began, or before the runner queued it last: GitHub may not show
	// yet that it is back.
	old := !pr.LeftQueueAt.IsZero() && !pr.LeftQueueAt.After(latest(s.StartedAt, st.LeftQueueAt))
	if pr.Dequeued && (old || st.QueuedHead == "" || pr.HeadSHA != st.QueuedHead) {
		pr.Dequeued, pr.TakenOut = false, false
		pr.Checks = slices.DeleteFunc(pr.Checks, func(c run.Check) bool { return c.FromQueue })
	} else if pr.Dequeued && !pr.Queued && st.Ordered == pr.HeadSHA { // there is nothing to take out
		r.sayErr("state", r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.Ordered = "" }))
	}
}

// askedGitHub takes in how a question to GitHub went, and says so once when it
// failed: under one name for all while GitHub is away.
func (r *Runner) askedGitHub(ctx context.Context, what string, err error) {
	away := r.githubAway(ctx, err)
	switch {
	case away:
		r.sayErr("github", fmt.Errorf("%s: %w", what, err))
	case err != nil:
		r.sayErr(what, fmt.Errorf("%s: %w", what, err))
	default:
		r.quiet("github")
		r.quiet(what)
	}
}

// unpublished says where an agent's finished work is that is no commit on the
// branch here, so that nobody takes the task for one without a change.
func (r *Runner) unpublished(s *seen, st attemptState) string {
	if noRecordOf(s, st) {
		// What is saved here, if anything, is an earlier agent's. An agent's
		// start sets the state to working, and only the push of its work to
		// waiting. Until then the copy and the pull request are older.
		if s.PRNumber != 0 && (s.State == model.AttemptWaiting || s.State == model.AttemptMerging) {
			return fmt.Sprintf("pull request #%d", s.PRNumber)
		}
		return "the machine that ran it: this one has no record of its work"
	}
	if s.box != nil || len(s.Agents) == 0 || st.Lost != nil || st.Save == nil {
		return ""
	}
	last := s.Agents[len(s.Agents)-1]
	if done := last.EndedAt != nil && last.Outcome == model.AgentDone; done && !st.Save.Changed && (st.Save.Snapshot != "" || st.Save.Other > 0) {
		return cmp.Or(st.places(), "what it did not commit to its branch")
	}
	return ""
}

// changeFacts says what the runner has saved of the attempt's work. With look
// set it reads the change too, and asks whether a person must look at it.
func (r *Runner) changeFacts(ctx context.Context, s *seen, look bool) {
	st := r.st.attempt(&s.RunAttempt)
	if s.box != nil {
		s.Change.Unsaved = st.Save == nil || st.Save.Agent != s.box.AgentID || !st.Save.At.After(latest(s.box.ActiveAt, s.box.EndedAt))
		if l, ok := r.st.launch(s.box.AgentID); ok && l.SavedDead {
			s.Change.Unsaved = false
		}
	}
	s.Change.Lost = st.Lost.say()
	if s.Change.Kept = r.unpublished(s, st); s.Change.Kept != "" {
		return
	}
	if st.Save == nil || !st.Save.Changed {
		return
	}
	if finished(&s.RunAttempt) && !st.TakenUp {
		if ok, err := r.takeUp(ctx, s, look); !ok {
			if err != nil {
				s.unknown = "its change is not here yet"
				r.sayErr(s.Task+" take up", err)
			}
			return
		}
	}
	s.Change.SHA = st.Save.SHA
	s.Change.Pushed = s.Change.SHA == s.HeadSHA
	s.Change.Conflict = st.Conflict == s.Change.SHA
	if !look || s.State == model.AttemptMerged {
		return
	}
	if st.Save.Agent == 0 && !finished(&s.RunAttempt) {
		// All that is known here is a commit on GitHub, from another machine or
		// an earlier run, and the last agent did not finish. Another one goes on
		// from it, and what that makes of it is looked at.
		return
	}
	if err := r.lookAt(ctx, s, st); err != nil {
		s.unknown = "nobody has looked at what it changes yet"
		r.sayErr(s.Task+" diff", err)
	}
}

// takeUp gets the change that an earlier run finished from GitHub. It reports
// whether that is still what the pull request shows; when it is not, a person
// has done something with it, which the rules see.
func (r *Runner) takeUp(ctx context.Context, s *seen, look bool) (ok bool, err error) {
	t, can := r.cfg.Repo.(TakerUp)
	if !look || s.unknown != "" || s.PR == nil || !s.PR.Open || s.PR.HeadSHA != s.HeadSHA {
		return false, nil
	}
	if can {
		sctx, cancel := r.step(ctx)
		err := t.TakeUp(sctx, s.Branch, s.HeadSHA)
		cancel()
		if errors.Is(err, ErrHeadMoved) {
			r.forget(s.ID)
			return false, nil
		}
		r.githubAway(ctx, err)
		if err != nil {
			return false, fmt.Errorf("get the change of %s: %w", s.Task, err)
		}
	}
	return true, r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.TakenUp = true })
}

// lookAt reads the saved change and asks the rules whether a person must see
// it. Both are done once per commit.
func (r *Runner) lookAt(ctx context.Context, s *seen, st attemptState) error {
	sha, judged := s.Change.SHA, st.ReviewedSHA == s.Change.SHA
	if judged {
		s.Change.Review = st.Review // also when the change cannot be read now: the run may end like this
	}
	var why []string
	var known *diffOf
	r.set(func() { known = r.diffs[s.ID] })
	if known == nil || known.sha != sha || !judged {
		sctx, cancel := r.step(ctx)
		d, err := r.cfg.Repo.Diff(sctx, s.Branch)
		cancel()
		if err != nil {
			return fmt.Errorf("read the change of %s: %w", s.Task, err)
		}
		if !judged {
			why = append(why, r.cfg.Review(d))
		}
		// Only the verdict needs whole files, and they are many times larger
		// than the rest. The rules must not take a missing one for an empty one.
		for i := range d.Files {
			d.Files[i].Old, d.Files[i].New, d.Files[i].Whole = "", "", false
		}
		known = &diffOf{sha: sha, diff: d}
		r.set(func() { r.diffs[s.ID] = known })
	}
	s.Change.Diff = known.diff
	if judged {
		return nil
	}
	switch {
	case st.Result == nil && finished(&s.RunAttempt):
		// One with a doubt would have been left for a review.
	case st.Result == nil:
		// The runner that heard the agent out is gone, and a doubt may be gone
		// with it.
		why = append(why, noRecord)
	case len(st.Result.Doubts) > 0:
		why = append(why, st.doubt())
	}
	why = goesOnReview(&s.RunAttempt, st, append([]string{st.unanswered(&s.RunAttempt)}, why...))
	why = slices.DeleteFunc(why, func(w string) bool { return w == "" })
	s.Change.Review = sentence(why...)
	return r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) {
		st.Review, st.Reasons, st.ReviewedSHA = s.Change.Review, why, sha
	})
}

// sentence puts one sentence after the other.
func sentence(parts ...string) string {
	parts = slices.DeleteFunc(slices.Clone(parts), func(p string) bool { return p == "" })
	for i := range max(0, len(parts)-1) {
		if !strings.ContainsAny(parts[i][len(parts[i])-1:], ".!?:") {
			parts[i] += "."
		}
	}
	return strings.Join(parts, " ")
}

// mainFacts says how the default branch is doing, for the rules that hold
// every change of a repository: what fails on it, and whether a broken deploy
// works again.
func (r *Runner) mainFacts(ctx context.Context, w *view, f *run.Facts) {
	now := r.cfg.Now()
	due := func(at time.Time) bool { return !r.skipGitHub() && now.Sub(at) >= mainEvery }

	fixed, broken := map[string]bool{}, map[string]bool{}
	for _, a := range w.run.Attempts {
		if a.ParkReason != model.ParkDeploy || a.MergeSHA == "" {
			continue
		}
		var d *deploy
		r.set(func() { d = r.deploys[a.ID] })
		if d == nil || (d.State != run.DeployConfirmed && due(d.at)) {
			if got, err := r.askDeploy(ctx, a.MergeSHA); err == nil {
				d = &deploy{Deploy: got, at: now}
				r.set(func() { r.deploys[a.ID] = d })
			}
		}
		if d != nil && d.State == run.DeployConfirmed {
			fixed[a.Repo] = true
		} else {
			broken[a.Repo] = true
		}
	}
	for repo := range fixed {
		if !broken[repo] {
			f.DeployFixed[repo] = true
		}
	}

	gh, ok := r.cfg.GitHub.(MainChecks)
	if !ok {
		return
	}
	repo, failing := r.cfg.Repository, false
	for _, s := range w.attempts {
		if s.PR == nil || s.foreign {
			continue
		}
		if s.Repo != "" {
			repo = s.Repo
		}
		failing = failing || slices.ContainsFunc(s.PR.Checks, func(c run.Check) bool { return c.Conclusion != "" && !passed(c.Conclusion) })
	}
	if !failing {
		return
	}
	var m mainFailures
	r.set(func() { m = r.main })
	if due(m.at) {
		sctx, cancel := r.step(ctx)
		checks, err := gh.DefaultBranchFailures(sctx)
		cancel()
		r.askedGitHub(ctx, "read the checks of the default branch", err)
		if err == nil {
			m = mainFailures{checks: checks, at: now}
			r.set(func() { r.main = m })
		}
	}
	if len(m.checks) > 0 {
		f.MainChecks[repo] = m.checks
	}
}

// facts is what the rules are asked with.
func (r *Runner) facts(ctx context.Context, w *view) run.Facts {
	f := run.Facts{
		Now: r.cfg.Now(), Run: w.run, RunAt: w.at,
		Down: map[run.Service]bool{}, BackAt: map[run.Service]time.Time{},
		MainChecks: map[string][]run.Check{}, DeployFixed: map[string]bool{},
		Outages: map[string]run.Outage{},
	}
	r.mainFacts(ctx, w, &f)
	for _, s := range w.attempts {
		f.Attempts = append(f.Attempts, s.Attempt)
	}
	r.set(func() {
		for svc, h := range r.health {
			if h.down(f.Now) {
				f.Down[svc] = true
			}
			f.BackAt[svc] = latest(h.back, r.started)
		}
		f.LastNext, f.LastNextAt = r.lastNext, r.nextAt
		f.ModelGone = r.modelGone
	})
	r.st.read(func(st *state) { maps.Copy(f.Outages, st.Outages) })
	if left := r.remember(f, nil); len(left) != len(f.Outages) {
		for sig := range f.Outages {
			// One task alone is a merge or a rebase that was asked for, or a
			// failure that only one change had.
			if _, ok := left[sig]; !ok && len(f.Outages[sig].Tasks) > 1 {
				r.say("", "The failure that several checks were repeated for is over.")
				break
			}
		}
		f.Outages = left
		r.sayErr("state", r.st.update(func(st *state) { st.Outages = left }))
	}
	r.set(func() { r.asked = f })
	return f
}

// lastFacts is what the rules were last asked with.
func (r *Runner) lastFacts() (f run.Facts) {
	r.set(func() { f = r.asked })
	return f
}

// allowed drops the actions that must wait: for an attempt somebody is
// working on, for facts that did not arrive, and for a runner that is
// leaving. Stopping something is never held back for a missing fact.
func (r *Runner) allowed(w *view, actions []run.Action) []run.Action {
	byID := map[int64]*seen{}
	for _, s := range w.attempts {
		byID[s.ID] = s
	}
	draining := r.isDraining()
	ended := map[int64]bool{}
	var out []run.Action
	for _, act := range actions {
		switch act.Kind {
		case run.ActNext:
			if draining || r.away() >= pauseAfter || !r.mayTakeMore(w) {
				continue
			}
		case run.ActEnd:
		default:
			s := byID[act.AttemptID]
			if s == nil || s.foreign {
				continue
			}
			if r.isBusy(s.ID) {
				// The copy of a living agent's work holds no end of it up. What
				// the rules want right after that goes with it.
				ends := act.Kind == run.ActKill || act.Kind == run.ActSettle
				if ends && !s.starting && r.onlyCopying(s.ID) {
					ended[s.ID] = true
				}
				if ended[s.ID] {
					out = append(out, act)
				}
				continue
			}
			if act.Kind == run.ActLaunch && draining {
				continue
			}
			stops := act.Kind == run.ActKill || act.Kind == run.ActSettle || act.Kind == run.ActUnqueue ||
				(act.Kind == run.ActPark && (w.run.State == model.RunEnded || r.timeUp()))
			if s.unknown != "" && !stops {
				continue
			}
			if s.starting && act.Kind == run.ActSettle {
				continue
			}
		}
		out = append(out, act)
	}
	return out
}
