package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
)

// The order of steps. A runner can be killed between any two of them, and the
// next one starts again from what it finds. So every step first looks whether
// it is already true, and no step makes an earlier one impossible to repeat.
//
//	next     1. write the request id to the state directory
//	         2. ask the server, which reserves the money: the same id gets the same answer
//	         3. write the launch down, then start it
//	launch   the same, with one request id per attempt
//	start    1. nothing, when the sandbox exists
//	         2. make its pull request a draft, if there is one, then clone the
//	            workspace beside its place, then rename it there
//	         3. write down that the meter knows the launch, then open the meter
//	         4. read the run once more: a stopped run starts nothing
//	         5. start the sandbox, which does nothing when it exists
//	         6. write down that it has started
//	settle   1. kill the sandbox, and wait until nothing of it runs
//	         2. export its work, save it in the runner's repository, write down what it said
//	            and tell the server where that is, because its workspace goes
//	         3. push the saved work, when nobody will go on with it
//	         4. close the meter, and write the final spend down
//	         5. tell the server the outcome and the final spend, which frees the rest
//	         6. remove the sandbox and its workspace, then forget the launch
//	publish  1. see the open pull request as a draft that nothing merges, or
//	            make it one: out of the merge queue first, then the draft
//	         2. write down the commit that is about to be pushed, and what the
//	            pull request shows before that
//	         3. push it, only over what the runner pushed before, and look
//	            whether that is a draft still
//	         4. open the pull request as a draft, or update the open one
//	         5. tell the server the commit, the number and the state
//	rebase   1. rebase in the runner's repository, and write the new commit down
//	         2. push it as publish does, and tell the server
//	rerun    1. write down which attempt of the check failed
//	         2. ask GitHub, which does nothing while a repeat runs
//	         3. tell the server the new count, which is a number and no increment
//	ready    1. read the run once more, tell the review gate why a person has to
//	            see it, then make the pull request ready. The next pass looks at
//	            it again, and merges
//	merge    1. read the run once more: a stopped run merges nothing, nor one
//	            that waits for the deploy of another task or for its review
//	         2. write down the commit, and ask GitHub for that commit only; the
//	            run's end is looked at right before the request that merges
//	         3. tell the server
//	park     1. settle what still runs
//	         2. take the pull request out of the merge queue
//	         3. push work that is not on the pull request under another name, or
//	            write it to files when it may not be pushed or GitHub stays away
//	         4. tell the review gate why a person has to see it, then make the
//	            pull request ready, when all of it is there and passed
//	         5. tell the server, which ends the attempt
//	end      1. read the run once more: nothing may be open
//	         2. tell the server
//
// What is left between "tell the server" and the end of an action is found
// again by sweep: a sandbox whose launch the server has closed.

// carryOut does what the rules said.
func (r *Runner) carryOut(ctx context.Context, w *view, actions []run.Action) {
	byID := map[int64]*seen{}
	for _, s := range w.attempts {
		byID[s.ID] = s
	}
	// What must stop, stops first. Saving its work can wait, and a copy of it
	// that is under way is worth nothing any more.
	for _, act := range actions {
		if act.Kind == run.ActKill || act.Kind == run.ActSettle {
			r.dropCopy(act.AttemptID)
		}
		if s := byID[act.AttemptID]; act.Kind == run.ActKill && s != nil && s.box != nil && s.box.Alive {
			if r.kill(ctx, s.box.AgentID) {
				s.box.Alive = false
			}
		}
	}

	var order []int64
	todo := map[int64][]run.Action{}
	next, end := 0, (*run.Action)(nil)
	for _, act := range actions {
		switch act.Kind {
		case run.ActNext:
			next++
		case run.ActEnd:
			end = &act
		default:
			if todo[act.AttemptID] == nil {
				order = append(order, act.AttemptID)
			}
			todo[act.AttemptID] = append(todo[act.AttemptID], act)
		}
	}
	for _, s := range w.attempts {
		if r.st.attempt(&s.RunAttempt).Shown != "" && todo[s.ID] == nil && !s.foreign && !r.isBusy(s.ID) {
			order = append(order, s.ID)
		}
	}
	for _, id := range order {
		s, acts := byID[id], todo[id]
		r.do(ctx, id, func(ctx context.Context) {
			gone := r.lookNow(ctx, s)
			for i, act := range acts {
				if gone && act.Kind != run.ActKill && act.Kind != run.ActSettle {
					return // what the rules knew of its pull request is not so any more
				}
				err := r.guarded(func() error { return r.carry(ctx, s, act) })
				if waits := errors.Is(err, errTaken) || errors.Is(err, errHeld) || errors.Is(err, errOver) || errors.Is(err, ErrRunBusy); !waits {
					r.cfg.Metrics.action(act.Kind, err)
				}
				switch {
				case mayNotLeave(err):
					r.sayErr(s.Task+" park", r.byHand(ctx, s, err))
					return
				case errors.Is(err, errTaken), errors.Is(err, errHeld), errors.Is(err, errOver), errors.Is(err, ErrRunBusy):
					r.quiet(s.Task + " " + string(act.Kind))
					return // the next pass sees what there is to do instead
				case err != nil:
					r.sayErr(s.Task+" "+string(act.Kind), fmt.Errorf("%s: %w", s.Task, err))
					r.gaveUp(ctx, s, act, err)
					if act.Kind == run.ActUnqueue && i+1 < len(acts) && (acts[i+1].Kind == run.ActKill || acts[i+1].Kind == run.ActSettle) {
						continue // the end of an agent waits for no queue
					}
					return
				}
				r.quiet(s.Task + " " + string(act.Kind))
				r.worked(troubleKey(s.ID, act.Kind))
			}
		})
	}
	for _, s := range w.attempts {
		if s.foreign && !r.isBusy(s.ID) {
			r.do(ctx, s.ID, func(ctx context.Context) {
				note := fmt.Sprintf("the task is in %s, and this runner only works in %s", s.Repo, r.cfg.Repository)
				r.sayErr(s.Task+" park", r.park(ctx, s, model.ParkBlocked, note))
			})
		}
	}
	for range next {
		if r.isFenced() || r.isFull() || r.isNotYet() || !r.next(ctx) {
			break
		}
	}
	if end != nil && !r.isFenced() {
		r.end(ctx, *end)
	}
}

func troubleKey(id int64, k run.ActionKind) string { return fmt.Sprintf("%d %s", id, k) }

// gaveUp leaves an attempt to a person when a step of it is refused again and
// again. Without this a refusal would be repeated until the run expires.
func (r *Runner) gaveUp(ctx context.Context, s *seen, act run.Action, err error) {
	if !refused(err) || !r.failed(troubleKey(s.ID, act.Kind), refusals, refusedAfter) {
		return
	}
	reason := model.ParkBlocked
	switch act.Kind {
	case run.ActMerge, run.ActReady:
		reason = model.ParkReview // the branch rules want something only a person can give
	case run.ActLaunch, run.ActPublish, run.ActRebase, run.ActRerun:
	default:
		return
	}
	r.sayErr(s.Task+" park", r.park(ctx, s, reason, "refused again and again: "+err.Error()))
}

// carry does one action.
func (r *Runner) carry(ctx context.Context, s *seen, act run.Action) (err error) {
	if act.Outage != "" {
		// Written first: a repeat the rules do not know of would count as the
		// change failing twice.
		f := r.lastFacts()
		var before run.Outage
		var had bool
		err := r.st.update(func(all *state) {
			before, had = all.Outages[act.Outage]
			f.Outages = all.Outages
			all.Outages = r.remember(f, []run.Action{act})
		})
		if err != nil {
			return err
		}
		defer func() {
			if errors.Is(err, ErrRunBusy) {
				// Nothing was repeated after all.
				err = errors.Join(err, r.st.update(func(all *state) {
					next := maps.Clone(all.Outages)
					if delete(next, act.Outage); had {
						next[act.Outage] = before
					}
					all.Outages = next
				}))
			}
		}()
	}
	if act.Kind == run.ActPublish || act.Kind == run.ActMerge {
		if st := r.st.attempt(&s.RunAttempt); st.Lost != nil {
			// What is saved is a part of the change, whatever its agent said.
			return r.park(ctx, s, model.ParkUnsaved, st.Lost.say())
		}
	}
	switch act.Kind {
	case run.ActKill, run.ActSettle:
		if act.Note != "" {
			r.say(s.Task, act.Note)
		}
		outcome := act.Outcome
		if outcome == "" {
			outcome = model.AgentKilled
		}
		return r.settle(ctx, s, outcome)
	case run.ActLaunch:
		return r.launch(ctx, s, act.Purpose, act.Check, act.Note)
	case run.ActPublish:
		return r.publish(ctx, s)
	case run.ActRebase:
		return r.rebase(ctx, s)
	case run.ActRerun:
		return r.rerun(ctx, s, act)
	case run.ActRedeploy:
		return r.redeploy(ctx, s, act)
	case run.ActReady:
		return r.makeReady(ctx, s)
	case run.ActMerge:
		return r.merge(ctx, s, act.HeadSHA)
	case run.ActUnqueue:
		return r.unqueue(ctx, s)
	case run.ActState:
		if act.State == model.AttemptMerging && r.timeUp() {
			return ErrTooLate // and the merge that follows is left out
		}
		return r.moveTo(ctx, s, act.State, act.Note)
	case run.ActPark:
		s.hold = act.Hold
		return r.park(ctx, s, act.Park, act.Note)
	}
	return fmt.Errorf("the rules asked for %q, which this runner does not know", act.Kind)
}

// patch changes the attempt on the server, and in s once the server has it.
func (r *Runner) patch(ctx context.Context, s *seen, in model.UpdateAttemptInput) error {
	// What the server says of another runner's attempt is all there is to go
	// on, so it is written down before this changes it.
	if err := r.st.remember(&s.RunAttempt); err != nil {
		return err
	}
	in.Epoch = r.epochNow()
	got, err := r.cfg.Server.UpdateAttempt(ctx, r.cfg.RunID, s.ID, in)
	if err != nil {
		err = r.attemptError(ctx, s.ID, "tell the server about "+s.Task, err)
		if refused(err) && in.State != nil && *in.State == model.AttemptMerging && r.held(s.ID) {
			return errHeld
		}
		return err
	}
	if in.State != nil {
		s.State = *in.State
	}
	if in.HeadSHA != nil {
		s.HeadSHA = *in.HeadSHA
	}
	if in.PRNumber != nil {
		s.PRNumber = *in.PRNumber
	}
	if in.MergeSHA != nil {
		s.MergeSHA = *in.MergeSHA
	}
	if in.SavedAt != nil {
		s.SavedAt = *in.SavedAt
	}
	if in.Reruns != nil {
		s.Reruns = *in.Reruns
	}
	return r.hear(s, got, in)
}

// forget drops what GitHub last said, because the runner has just changed it.
func (r *Runner) forget(id int64) {
	r.set(func() { delete(r.polls, id); delete(r.deploys, id) })
}

func (r *Runner) kill(ctx context.Context, agent int64) bool {
	sctx, cancel := r.step(ctx)
	defer cancel()
	if err := r.cfg.Launcher.Kill(sctx, agent); err != nil {
		r.sayErr(fmt.Sprintf("kill %d", agent), fmt.Errorf("kill agent %d: %w", agent, err))
		return false
	}
	return true
}

// settle ends the attempt's open launch.
func (r *Runner) settle(ctx context.Context, s *seen, outcome model.AgentOutcome) error {
	agent := s.Sandbox.Agent
	if agent == nil {
		return nil
	}
	if s.box != nil {
		if s.box.Alive {
			sctx, cancel := r.step(ctx)
			err := r.cfg.Launcher.Kill(sctx, agent.ID)
			cancel()
			if err != nil {
				return fmt.Errorf("kill its agent: %w", err)
			}
			s.box.Alive = false
		}
		s.Sandbox.Alive = false
		if err := r.saveDead(ctx, s.RunAttempt, *s.box); err != nil {
			return err
		}
	} else if l, ok := r.st.launch(agent.ID); ok && l.Started && !l.SavedDead {
		// The sandbox is gone and nobody here removed it. Its workspace may
		// still be on this machine, with minutes of work nobody has a copy of.
		if files, err := os.ReadDir(r.st.workspace(agent.ID)); err == nil && len(files) > 0 {
			if err := r.giveUpSaving(s.RunAttempt, Status{AgentID: agent.ID}, r.workspaceOf(agent.ID), true, errors.New("its sandbox is gone")); err != nil {
				return err
			}
		}
	}
	if outcome == model.AgentBroke && s.Sandbox.Note != "" {
		if err := r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) {
			st.Stopped = &stopped{Agent: agent.ID, Note: s.Sandbox.Note}
		}); err != nil {
			return err
		}
	}
	if err := r.tellSaved(ctx, s, agent.ID); err != nil && (!refused(err) || !r.failed(fmt.Sprintf("%d saved", s.ID), refusals, refusedAfter)) {
		return err
	}
	spent, unknown, err := r.closeMeter(agent)
	if err != nil {
		return err
	}
	in := model.ReportAgentInput{Epoch: r.epochNow(), SpentMicros: spent, Outcome: outcome, SpentUnknown: unknown}
	if _, err := r.cfg.Server.ReportAgent(ctx, r.cfg.RunID, agent.ID, in); err != nil {
		return r.serverError(ctx, "settle its agent", err)
	}
	what := usd(spent)
	if unknown {
		what = "nobody knows how much"
	}
	r.say(s.Task, fmt.Sprintf("its agent is over (%s) after spending %s of %s.", outcome, what, usd(agent.ReservedMicros)))
	r.cfg.Metrics.agentEnded(outcome)
	if outcome != model.AgentDone && outcome != model.AgentBlocked {
		// The attempt may stay open with nobody to go on with it, so its work
		// goes to GitHub now, when the token of its agent is worth nothing any
		// more. Parking tries again, and does not give up as easily.
		place, err := r.keepElsewhere(ctx, &s.RunAttempt)
		if err == nil {
			err = r.tellPlace(ctx, s, place)
		}
		r.sayErr(fmt.Sprintf("keep %d", s.ID), err)
	}
	r.remove(ctx, agent.ID)
	s.Sandbox, s.box, s.settled = run.Sandbox{}, nil, true
	r.forget(s.ID)
	return nil
}

// closeMeter returns the launch's final spend. Where the runner cannot know
// it, unknown is set, and spent is what is certain.
func (r *Runner) closeMeter(agent *model.RunAgent) (spent int64, unknown bool, err error) {
	l, known := r.st.launch(agent.ID)
	switch {
	case !known:
		var others bool
		r.st.read(func(s *state) { others = s.Others })
		if others {
			// Another runner started it, on a meter this one never saw.
			return 0, true, nil
		}
		return 0, false, nil // the answer that paid for it never came, so nobody did
	case l.Final != nil:
		return *l.Final, l.Unknown, nil
	case !l.Metered:
		return 0, false, nil // it never had a key
	}
	key := fmt.Sprintf("meter %d", agent.ID)
	u, err := r.cfg.Meter.Close(agent.ID)
	switch {
	case err == nil:
		spent = u.SpentMicros
	case !r.failed(key, 3, 0):
		return 0, false, fmt.Errorf("close the meter of agent %d: %w", agent.ID, err)
	case l.Started:
		spent, unknown = r.cfg.Meter.Usage(agent.ID).ConfirmedMicros, true
	} // else opening the meter may be what went wrong, and nobody had the key
	r.worked(key)
	return spent, unknown, r.st.updateLaunch(agent.ID, func(l *launch) { l.Final, l.Unknown = &spent, unknown })
}

// remove deletes a dead sandbox whose work is saved, and forgets its launch.
func (r *Runner) remove(ctx context.Context, agent int64) {
	l, known := r.st.launch(agent)
	if known && l.Keep {
		return
	}
	key := fmt.Sprintf("remove %d", agent)
	sctx, cancel := r.step(ctx)
	err := r.cfg.Launcher.Remove(sctx, agent)
	cancel()
	if err != nil {
		r.sayErr(key, fmt.Errorf("remove the sandbox of agent %d: %w", agent, err))
		return // sweep finds it again
	}
	r.quiet(key)
	r.st.tidy(agent)
	if known {
		r.sayErr("state", r.st.update(func(s *state) { delete(s.Launches, agent) }))
	}
}

// sweep clears up after launches the server has closed: what a kill left
// behind between settling and removing, and agents whose task was taken away
// while they worked. Those are killed, and their work is kept.
func (r *Runner) sweep(ctx context.Context, w *view) {
	type owned struct {
		attempt model.RunAttempt
		open    bool
	}
	closed := map[int64]owned{}
	for _, a := range w.run.Attempts {
		for _, g := range a.Agents {
			if g.EndedAt != nil {
				closed[g.ID] = owned{attempt: a, open: isOpen(a)}
			}
		}
	}
	var left []Status
	present := map[int64]bool{}
	for _, box := range w.left {
		present[box.AgentID] = true
		o, known := closed[box.AgentID]
		if !known {
			o.attempt, _, known = r.owner(box.AgentID)
		}
		l, _ := r.st.launch(box.AgentID)
		if box.Alive && !r.kill(ctx, box.AgentID) {
			left = append(left, box)
			continue
		}
		box.Alive = false
		if !known || l.Keep {
			// Nobody knows whose it is, or its work could not be taken out. It
			// is dead, and it stays for a person.
			if !known {
				r.sayErr(fmt.Sprintf("left %d", box.AgentID), fmt.Errorf("agent %d belongs to no task of this run; it is dead, and its workspace is kept", box.AgentID))
			}
			continue
		}
		if r.isBusy(o.attempt.ID) {
			left = append(left, box)
			continue
		}
		if err := r.guarded(func() error { return r.clear(ctx, o.attempt, o.open, box) }); err != nil {
			r.sayErr(fmt.Sprintf("left %d", box.AgentID), err)
			left = append(left, box)
			continue
		}
		r.quiet(fmt.Sprintf("left %d", box.AgentID))
	}
	w.left = left

	// A launch that is closed and has no sandbox needs no record either.
	var gone []int64
	r.st.read(func(s *state) {
		for id := range s.Launches {
			if _, isClosed := closed[id]; isClosed && !present[id] {
				gone = append(gone, id)
			}
		}
	})
	slices.Sort(gone)
	for _, id := range gone {
		o := closed[id]
		if r.isBusy(o.attempt.ID) {
			continue
		}
		if l, ok := r.st.launch(id); ok && l.Metered && l.Final == nil {
			_, _ = r.cfg.Meter.Close(id) // the server has its final spend; only the key must go
		}
		r.st.tidy(id)
		r.sayErr("state", r.st.update(func(s *state) { delete(s.Launches, id) }))
	}
}

// clear saves and removes one dead sandbox whose launch is closed.
func (r *Runner) clear(ctx context.Context, a model.RunAttempt, open bool, box Status) error {
	l, _ := r.st.launch(box.AgentID)
	if l.Metered && l.Final == nil {
		if _, _, err := r.closeMeter(&model.RunAgent{ID: box.AgentID}); err != nil {
			return err
		}
	}
	if !l.SavedDead {
		if err := r.saveDead(ctx, a, box); err != nil {
			return err
		}
	}
	if !open {
		place, err := r.keepElsewhere(ctx, &a)
		if err != nil {
			if !r.failed(fmt.Sprintf("keep %d", a.ID), 3, giveUpAfter) {
				return err
			}
			place = r.localPlace(ctx, a)
		}
		if st := r.st.attempt(&a); place != a.SavedAt && (place != "" || st.knows()) {
			s, in := &seen{Attempt: run.Attempt{RunAttempt: a}}, model.UpdateAttemptInput{SavedAt: &place}
			if more := r.st.attempt(&a).secretNote(a.Note); more != "" {
				note := sentence(more, a.Note)
				in.Note = &note
			}
			if err := r.patch(ctx, s, in); err != nil {
				if !refused(err) {
					return err
				}
				r.say(a.Task, "its work is kept: "+place+".") // the server takes no more news about it
			}
		}
	}
	r.remove(ctx, box.AgentID)
	return nil
}

// byHand leaves a change that no machine may push to a person, with the files
// to do it from.
func (r *Runner) byHand(ctx context.Context, s *seen, why error) error {
	// What was not committed is in the files too, and may hold a credential.
	if _, err := r.keepRest(ctx, s); err != nil {
		return err
	}
	secret := r.st.attempt(&s.RunAttempt).Secret
	if e := (*SecretError)(nil); errors.As(why, &e) {
		secret = e.Error()
	}
	fetch, push := "git fetch "+s.Branch+" from the .bundle file", "push it and open its pull request."
	if s.PRNumber != 0 {
		push = fmt.Sprintf("push it to #%d, which is older.", s.PRNumber)
	}
	note := "It changes files under .github/workflows, so no machine may push it. If the .patch file is good, " + fetch + ", " + push
	if secret != "" {
		note = secret + ", so no machine may push it. " + cmp.Or(revoke(secret), "To push it yourself") + ", " + fetch + ", take it out of every commit, and " + push
	}
	return r.park(ctx, s, model.ParkReview, sentence(note, r.st.attempt(&s.RunAttempt).doubt()))
}

// publish pushes the saved change and makes its pull request say what it is.
func (r *Runner) publish(ctx context.Context, s *seen) error {
	st := r.st.attempt(&s.RunAttempt)
	if st.Save == nil || !st.Save.Changed {
		return errors.New("there is no change to publish")
	}
	if ok, err := r.stillOurs(ctx, s.ID); err != nil || !ok {
		return err
	}
	number, err := r.push(ctx, s, st.Save.SHA)
	if errors.Is(err, ErrHeadMoved) {
		// Nothing on GitHub may be overwritten. The rules see the foreign head
		// when there is a pull request, or that it merged and its branch is
		// gone; without one, only the runner knows.
		if number == 0 {
			return r.park(ctx, s, model.ParkTaken, "somebody else has pushed to "+s.Branch)
		}
		r.forget(s.ID)
		if number == s.PRNumber {
			return nil
		}
		return r.patch(ctx, s, model.UpdateAttemptInput{PRNumber: &number})
	}
	if err != nil {
		return err
	}
	var res Result
	if st.Result != nil {
		res = Result{Outcome: st.Result.Outcome, Title: st.Result.Title, Body: st.Result.Body, Note: strings.Join(st.Result.Doubts, "\n")}
	}
	title, body := r.cfg.PRText(s.RunAttempt, res)
	sctx, cancel := r.step(ctx)
	pr, err := r.cfg.GitHub.OpenPullRequest(sctx, s.Branch, title, body, r.own(s))
	cancel()
	r.githubAway(ctx, err)
	if err != nil {
		return fmt.Errorf("open the pull request: %w", err)
	}
	if !pr.Open {
		return r.over(ctx, s, pr.Number, pr.HeadSHA)
	}
	r.forget(s.ID)
	waiting := model.AttemptWaiting
	in := model.UpdateAttemptInput{State: &waiting, HeadSHA: &st.Save.SHA, PRNumber: &pr.Number, NeedsPerson: r.reasonsOf(s, st.Save.SHA)}
	if rest, ok := st.beside(); ok && rest != s.SavedAt {
		in.SavedAt = &rest // the copy on GitHub is older now, and goes with the rest at the end
	}
	if err := r.patch(ctx, s, in); err != nil {
		return err
	}
	r.say(s.Task, fmt.Sprintf("pushed %s to pull request #%d.", short(st.Save.SHA), pr.Number))
	return nil
}

// push sends the attempt's branch to GitHub, and returns the number of its pull
// request if there is one already. It pushes only while that is a draft which
// nothing merges (hold). The commit is written down first: a head on GitHub that
// nobody here knows is somebody else's. So is what the pull request shows until
// then, for lookBehind, which comes right after the push.
func (r *Runner) push(ctx context.Context, s *seen, sha string) (number int64, err error) {
	defer func() {
		if refused(err) && !mayNotLeave(err) {
			// It is tried again for a while. Until then the work must not be on
			// this machine alone.
			place, kerr := r.keepElsewhere(ctx, &s.RunAttempt)
			if kerr == nil {
				kerr = r.tellPlace(ctx, s, place)
			}
			r.sayErr(fmt.Sprintf("keep %d", s.ID), kerr)
		}
	}()
	if err := r.lookBehind(ctx, s); err != nil {
		return 0, err
	}
	yes, err := r.hold(ctx, s)
	if err != nil {
		return yes.Number, err
	}
	now := r.cfg.Now()
	err = r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) {
		if n := len(st.Heads); n == 0 || st.Heads[n-1] != sha {
			heads := append(slices.Clone(st.Heads), sha)
			st.Heads = heads[max(0, len(heads)-20):]
		}
		if yes.HeadSHA != sha {
			st.Shown = cmp.Or(st.Shown, yes.HeadSHA)
			if yes.Approved != "" && (st.Agreed == nil || st.Agreed.Head != yes.HeadSHA) {
				st.Agreed = &agreed{Say: fmt.Sprintf("%s approved #%d as it was at %s", yes.Approved, yes.Number, short(yes.HeadSHA)), Head: yes.HeadSHA}
			}
		}
		st.PushedAt = now
	})
	if err != nil {
		return yes.Number, err
	}
	sctx, cancel := r.step(ctx)
	defer cancel()
	got, err := r.cfg.Repo.Push(sctx, s.Branch)
	switch {
	case errors.Is(err, ErrHeadMoved):
		return yes.Number, err
	case err != nil:
		r.githubAway(ctx, err)
		return yes.Number, fmt.Errorf("push %s: %w", s.Branch, err)
	case got != sha:
		return yes.Number, fmt.Errorf("pushed %s where %s was saved", short(got), short(sha))
	}
	r.note(run.ServiceGitHub, true)
	if r.lookNow(ctx, s) {
		return yes.Number, errOver
	}
	return yes.Number, nil
}

// rebase moves the change onto the newest default branch.
func (r *Runner) rebase(ctx context.Context, s *seen) error {
	st := r.st.attempt(&s.RunAttempt)
	if st.Save == nil {
		return errors.New("there is no change to rebase")
	}
	old := st.Save.SHA
	sctx, cancel := r.step(ctx)
	sha, err := r.cfg.Repo.Rebase(sctx, s.Branch)
	cancel()
	if errors.Is(err, ErrConflict) {
		r.say(s.Task, "it conflicts with the default branch.")
		return r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.Conflict = old })
	}
	if err != nil {
		r.githubAway(ctx, err)
		return fmt.Errorf("rebase %s: %w", s.Branch, err)
	}
	if sha != old {
		next := *st.Save
		next.SHA, next.Was = sha, append(slices.Clone(next.Was), old)
		if err := r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.Save = &next }); err != nil {
			return err
		}
	}
	s.Change.SHA = sha
	if s.PRNumber == 0 {
		return nil // publish follows
	}
	if ok, err := r.stillOurs(ctx, s.ID); err != nil || !ok {
		return err
	}
	switch _, err := r.push(ctx, s, sha); {
	case errors.Is(err, ErrHeadMoved):
		r.forget(s.ID)
		return nil // the next look at GitHub shows whose head it is
	case err != nil:
		return err
	}
	r.forget(s.ID)
	waiting := model.AttemptWaiting
	if err := r.patch(ctx, s, model.UpdateAttemptInput{State: &waiting, HeadSHA: &sha}); err != nil {
		return err
	}
	r.say(s.Task, fmt.Sprintf("rebased onto the default branch and pushed %s.", short(sha)))
	return nil
}

// rerun repeats the failed jobs of a check on the same commit.
func (r *Runner) rerun(ctx context.Context, s *seen, act run.Action) error {
	c := act.Check
	if c == nil {
		return errors.New("the rules named no check to repeat")
	}
	now := r.cfg.Now()
	st := r.st.attempt(&s.RunAttempt)
	re := rerun{RunID: c.RunID, Check: c.Name, Attempt: c.Attempt, Reruns: s.Reruns + 1, At: now}
	if old := st.Rerun; old != nil && !old.Sent && old.RunID == re.RunID && old.Attempt == re.Attempt {
		re.Reruns = max(old.Reruns, s.Reruns) // the same repeat, asked for again
	}
	if err := r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.Rerun = &re }); err != nil {
		return err
	}
	if c.RunID != 0 {
		sctx, cancel := r.step(ctx)
		err := r.cfg.GitHub.RerunFailed(sctx, c.RunID)
		cancel()
		if errors.Is(err, ErrRunBusy) {
			// Nothing was asked for, and the next look may say when it can be.
			r.forget(s.ID)
			return errors.Join(err, r.st.updateAttempt(&s.RunAttempt, func(now *attemptState) { now.Rerun = st.Rerun }))
		}
		r.githubAway(ctx, err)
		if err != nil {
			return fmt.Errorf("repeat %s: %w", c.Name, err)
		}
	} // else the check is not a workflow's, and nobody but its owner can repeat it
	r.forget(s.ID)
	sent := re
	sent.Sent = true
	if err := r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.Rerun = &sent }); err != nil {
		return err
	}
	if err := r.patch(ctx, s, model.UpdateAttemptInput{Reruns: &re.Reruns}); err != nil {
		return err
	}
	r.say(s.Task, "repeating the check "+c.Name+orNote(act.Note))
	return nil
}

func orNote(note string) string {
	if note == "" {
		return "."
	}
	return ": " + note
}

// merge asks GitHub to merge exactly head.
func (r *Runner) merge(ctx context.Context, s *seen, head string) error {
	if s.PR == nil || head == "" {
		return errors.New("there is no pull request to merge")
	}
	if err := r.lookBehind(ctx, s); err != nil || s.PR.Theirs != "" {
		return err // when it is a person's now, the rules leave it to them
	}
	if main := s.PR.Main; main != "" {
		// The rules allowed the merge on top of this commit. Without a merge
		// queue nothing else notices that another change landed since.
		sctx, cancel := r.step(ctx)
		now, err := r.cfg.GitHub.DefaultBranchHead(sctx)
		cancel()
		r.githubAway(ctx, err)
		if err != nil {
			r.forget(s.ID)
			return fmt.Errorf("read the default branch before the merge: %w", err)
		}
		if now != main {
			r.forget(s.ID)
			r.say(s.Task, "the default branch has moved since the last look. Looking again before the merge.")
			return nil
		}
	}
	// What this look says may be old by the time GitHub is asked: a machine can sleep
	// in between, and somebody asks for a change or stops the run meanwhile.
	until := r.cfg.Now().Add(r.cfg.StepTimeout)
	if ok, err := r.mayStart(ctx, s.ID); err != nil || !ok {
		return err
	}
	if end := r.current().Limits.ExpiresAt; !end.IsZero() && end.Before(until) {
		until = end
	}
	if cur := r.current(); !cur.Limits.MayMerge {
		return errors.New("this run may not merge")
	}
	if r.held(s.ID) {
		return errHeld // since the rules looked
	}
	if err := r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) {
		st.Ordered, st.QueuedHead, st.LeftQueueAt = head, head, s.PR.LeftQueueAt
	}); err != nil {
		return err
	}
	r.forget(s.ID)
	mctx, over := r.starting(ctx)
	sctx, cancel := r.step(mctx)
	err := r.cfg.GitHub.Merge(sctx, s.PR.Number, head, until)
	cancel()
	over()
	if refused(err) || errors.Is(err, ErrHeadMoved) { // so nothing merges it
		err = errors.Join(err, r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.Ordered = "" }))
	}
	if errors.Is(err, ErrTooLate) {
		if !r.timeUp() {
			r.say(s.Task, "it took too long since the last look. Looking again before the merge.")
			return nil
		}
		return err
	}
	if errors.Is(err, ErrHeadMoved) {
		r.githubAway(ctx, nil)
		return nil // the next look at GitHub shows whose head it is
	}
	r.githubAway(ctx, err)
	if err != nil {
		return fmt.Errorf("merge pull request #%d: %w", s.PR.Number, err)
	}
	r.say(s.Task, fmt.Sprintf("asked GitHub to merge pull request #%d.", s.PR.Number))
	if s.State == model.AttemptMerging {
		return nil
	}
	return r.moveTo(ctx, s, model.AttemptMerging, "")
}

// errNotShown is an answer of GitHub that is older than the run's last push.
var errNotShown error = errorString("GitHub does not show the run's last push yet")

// enough reports whether the last steps of an attempt have waited long enough
// for something that keeps failing. They then go on without it, and say so.
func (r *Runner) enough(key string, err error) bool {
	if refused(err) {
		return r.failed(key, 3, refusedAfter)
	}
	return r.failed(key, 3, giveUpAfter)
}

// timeUp reports whether the run's time is over, by this machine's clock.
func (r *Runner) timeUp() bool {
	end := r.current().Limits.ExpiresAt
	return !end.IsZero() && !r.cfg.Now().Before(end)
}

// mayStart reads the run once more, right before something that a stopped
// run must not do, nor one that has lost the task.
func (r *Runner) mayStart(ctx context.Context, attempt int64) (bool, error) {
	if ok, err := r.stillOurs(ctx, attempt); err != nil || !ok {
		return false, err
	}
	var held bool
	r.set(func() { held = r.halting || r.paused })
	return r.current().State == model.RunActive && !held, nil
}

// stillOurs reads the run once more and reports whether it holds the
// attempt's task. When somebody took it, the next pass leaves it to them.
func (r *Runner) stillOurs(ctx context.Context, attempt int64) (bool, error) {
	if _, err := r.readRun(ctx); err != nil {
		return false, err
	}
	return !r.leaseLost(attempt), nil
}

func (r *Runner) unqueue(ctx context.Context, s *seen) error {
	yes := Yes{Number: s.PRNumber}
	if s.PR != nil {
		yes = Yes{Number: s.PR.Number, HeadSHA: s.PR.HeadSHA, Queued: s.PR.Queued}
	}
	if yes.Number == 0 {
		return nil
	}
	return r.takeOut(ctx, s, yes)
}

// leaveQueue takes it out and looks whether it is out. The error is errOver when
// it is not open any more.
func (r *Runner) leaveQueue(ctx context.Context, s *seen) error {
	if err := r.unqueue(ctx, s); err != nil {
		return err
	}
	yes, err := r.stands(ctx, s)
	switch {
	case err != nil || yes.Number == 0:
		return err
	case !yes.Open && r.own(s).Is(yes.Number, yes.HeadSHA, yes.OpenedAt):
		return r.over(ctx, s, yes.Number, yes.HeadSHA)
	case yes.Queued:
		return errors.New("it is still in the merge queue")
	}
	return nil
}

// takeOut takes a pull request of the attempt out of the merge queue.
func (r *Runner) takeOut(ctx context.Context, s *seen, yes Yes) error {
	if err := r.agree(s, yes); err != nil {
		return err
	}
	// Written first, so that leaving the queue does not look like being
	// thrown out of it.
	number := yes.Number
	if err := r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.QueuedHead = "" }); err != nil {
		return err
	}
	sctx, cancel := r.step(ctx)
	defer cancel()
	err := r.cfg.GitHub.Unqueue(sctx, number)
	r.githubAway(ctx, err)
	if err != nil {
		return fmt.Errorf("take pull request #%d out of the merge queue: %w", number, err)
	}
	if err := r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.Ordered = "" }); err != nil {
		return err
	}
	r.forget(s.ID)
	if s.PR != nil && s.PR.Queued {
		s.PR.Queued = false
		r.say(s.Task, fmt.Sprintf("took pull request #%d out of the merge queue.", number))
	}
	return nil
}

// moveTo changes the attempt's state. It tells the server even when the state
// is the same: the server's answer says whether the run still goes on, and the
// rules count from the last change.
func (r *Runner) moveTo(ctx context.Context, s *seen, to model.AttemptState, note string) (err error) {
	in := model.UpdateAttemptInput{State: &to}
	if note != "" {
		in.Note = &note
	}
	if (to == model.AttemptMerged || to == model.AttemptLanded) && s.PR != nil && s.PR.MergeSHA != "" && s.PR.MergeSHA != s.MergeSHA {
		in.MergeSHA = &s.PR.MergeSHA
	}
	if to == model.AttemptMerged && s.PRNumber == 0 && s.PR != nil && s.PR.Number != 0 {
		s.PRNumber = s.PR.Number // it merged before the run knew its number
		in.PRNumber = &s.PR.Number
	}
	if to == model.AttemptMerging || to == model.AttemptMerged {
		// In these states the server counts the last push as looked behind.
		err := r.lookBehind(ctx, s)
		pending := r.st.attempt(&s.RunAttempt).Shown != ""
		switch {
		case to == model.AttemptMerging && (err != nil || pending):
			return cmp.Or(err, errNotShown)
		case pending && !r.enough(fmt.Sprintf("%d look behind", s.ID), err):
			return cmp.Or(err, errNotShown)
		case pending:
			if err := r.unseen(s, mergedUnknown(s.PRNumber)); err != nil {
				return err
			}
		}
	}
	if to == model.AttemptMerged {
		if err := r.mergedDraft(s); err != nil {
			return err
		}
		note = sentence(r.st.attempt(&s.RunAttempt).mergedNote(s.PRNumber, s.HeadSHA), note)
		in.Note = &note
	}
	if to == model.AttemptLanded {
		// Files the agent left uncommitted are not in what merged.
		if in.SavedAt, err = r.keepRest(ctx, s); err != nil {
			return err
		}
		var copies Dropped
		if in.SavedAt, copies, err = r.dropLanded(ctx, s, in.SavedAt); err != nil {
			return err
		}
		st := r.st.attempt(&s.RunAttempt)
		note = sentence(st.Unseen, st.leftNote(true), note)
		if left := slices.DeleteFunc(copies.More, func(name string) bool { return strings.Contains(note, name) }); len(left) > 0 {
			note = sentence("Work that did not land is in "+strings.Join(left, " and ")+".", note)
		}
		note = sentence(note, stuckNote(copies.Stuck))
		if in.Note = &note; note != "" {
			r.say(s.Task, note)
		}
	}
	if err := r.patch(ctx, s, in); err != nil {
		return err
	}
	switch to {
	case model.AttemptMerged:
		r.say(s.Task, "merged as "+short(s.MergeSHA)+".")
	case model.AttemptLanded:
		r.say(s.Task, "landed.")
		r.cfg.Metrics.attempt("")
	default:
		if note != "" {
			r.say(s.Task, note)
		}
	}
	return nil
}

// park ends the attempt for this run.
func (r *Runner) park(ctx context.Context, s *seen, reason model.ParkReason, note string) error {
	if s.Sandbox.Agent != nil {
		if err := r.settle(ctx, s, model.AgentKilled); err != nil {
			return err
		}
	}
	// GitHub may not show yet that it is in the queue, and nobody looks again.
	unqueue := s.PR != nil && s.PR.Queued || (s.PR == nil || s.PR.Open) && r.st.attempt(&s.RunAttempt).Ordered != ""
	first := "" // what a person must not miss: the report shows one sentence
	switch err := r.lookBehind(ctx, s); {
	case errors.Is(err, errOver):
		return err
	case err != nil && !r.enough(fmt.Sprintf("%d look behind", s.ID), err):
		return err
	case err != nil:
		first = fmt.Sprintf("Look first whether #%d is a draft: GitHub could not be asked whether somebody made it ready while the run pushed to it.", s.PRNumber)
	}
	if unqueue {
		if err := r.leaveQueue(ctx, s); errors.Is(err, errOver) {
			return err
		} else if err != nil {
			if !r.failed(fmt.Sprintf("unqueue %d", s.ID), 3, giveUpAfter) {
				return err
			}
			first = "It may still be in the merge queue: the run could not take it out."
			if refused(err) {
				first = "It may still be in the merge queue: GitHub does not let the run take it out."
			}
		}
	}
	place, err := r.keepRest(ctx, s)
	if err != nil {
		return err
	}
	if err := r.handReasons(ctx, s, reason); err != nil {
		return err
	}
	still, err := r.handOver(ctx, s)
	if err != nil && !r.enough(fmt.Sprintf("%d hand over", s.ID), err) {
		return err
	}
	if st := r.st.attempt(&s.RunAttempt); note != "" && st.Stopped != nil && st.Stopped.Agent == lastAgent(s.RunAttempt) {
		note += "; " + st.Stopped.Note
	}
	if note == "" {
		note = s.Sandbox.Note
		if st := r.st.attempt(&s.RunAttempt); note == "" && reason == model.ParkBlocked && st.Result != nil {
			note = st.Result.Note
		}
	}
	st := r.st.attempt(&s.RunAttempt)
	if lost := st.Lost.say(); !strings.Contains(note, lost) {
		first = sentence(first, lost)
	}
	first = sentence(first, st.secretNote(note))
	if s.PR != nil && s.PR.Theirs != "" && strings.Contains(note, s.PR.Theirs) {
		still = "" // it is why the run leaves it
	}
	note = sentence(first, note)
	note = sentence(note, r.stillAsked(s), st.leftNote(false), st.Unseen, r.agreedNote(ctx, s), still, r.hiddenNote(s.ID))
	if st.Behind && (reason == model.ParkClosed || s.PR != nil && s.PR.Theirs != "") {
		note = sentence(note, behindNote)
	}
	if reason == model.ParkCrashed {
		log := filepath.Join(r.st.dir, "logs", fmt.Sprintf("%d.log", lastAgent(s.RunAttempt)))
		if _, err := os.Stat(log); err == nil {
			note = sentence(note, fmt.Sprintf("Why is in the end of its last log, %s on %s.", log, hostname()))
		}
	}
	if r.st.attempt(&s.RunAttempt).NoRoom {
		note = sentence(note, fmt.Sprintf("The disk of %s was too full to start its agent.", hostname()))
	}
	parked := model.AttemptParked
	in := model.UpdateAttemptInput{State: &parked, ParkReason: &reason, Note: &note, SavedAt: place}
	if err := r.patch(ctx, s, in); err != nil {
		return err
	}
	line := fmt.Sprintf("left to a person (%s)", reason) + orNote(note)
	if place != nil && *place != "" {
		line = sentence(line, "Its work is kept: "+*place+".")
	}
	r.say(s.Task, line)
	r.cfg.Metrics.attempt(reason)
	return nil
}

// keepRest puts work that is not on GitHub yet there, and names the place, or
// says nothing when there is none. It tries for a while before it settles for
// the copy on this machine: a report that names a place nobody can reach is
// worth little. Once all of it is on the pull request, the copy made while the
// agent worked goes away.
func (r *Runner) keepRest(ctx context.Context, s *seen) (*string, error) {
	st := r.st.attempt(&s.RunAttempt)
	named := func(place string) *string {
		if place == "" && s.SavedAt == "" {
			return nil
		}
		return &place
	}
	published := st.published(&s.RunAttempt)
	if st.allThere(&s.RunAttempt) {
		switch {
		case !st.knows():
			return nil, nil // another machine's copy may be named already, and stays
		case st.Place != "" && published:
			sctx, cancel := r.step(ctx)
			err := r.cfg.Repo.DropSaved(sctx, s.Branch)
			cancel()
			if errors.Is(err, ErrHeadMoved) {
				return named(st.places()), nil // GitHub shows something else than that push
			}
			if err != nil && !r.failed(fmt.Sprintf("drop %d", s.ID), 3, 0) {
				return nil, fmt.Errorf("remove the copy of its unfinished work: %w", err)
			}
			r.sayErr(s.Task+" copy", err) // it is one branch too many, and nothing else
			st.Place, st.Dropped = "", true
			if err := r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.Place, st.PlaceOf, st.Dropped, st.Secret = "", "", true, "" }); err != nil {
				return nil, err
			}
		}
		return named(st.places()), nil
	}
	place, err := r.keepElsewhere(ctx, &s.RunAttempt)
	if err != nil {
		if !r.failed(fmt.Sprintf("keep %d", s.ID), 3, giveUpAfter) {
			return nil, err
		}
		place = r.localPlace(ctx, s.RunAttempt)
	}
	return named(place), nil
}

func hostname() string {
	host, _ := os.Hostname()
	return host
}

// copyOut puts the newest save of an agent that still works on GitHub, and
// tells the server where that is and where the agent goes on. If this runner
// never comes back, the report names both, and the next runner goes on from the
// copy. It is a branch of its own and holds the uncommitted files too: CI and
// people take what is on the task's branch for finished. A stop does not wait
// for a copy, and one that fails is only logged.
func (r *Runner) copyOut(ctx context.Context, a model.RunAttempt, agent int64) {
	ctx, over := r.starting(ctx)
	defer over()
	ctx, cancel := context.WithTimeout(ctx, copyPatience)
	defer cancel()
	if st := r.st.attempt(&a); st.allThere(&a) {
		return // the server was told of the workspace before the agent began
	}
	key := fmt.Sprintf("copy %d", a.ID)
	place, err := r.pushCopy(ctx, &a)
	if err == nil {
		err = r.tellPlace(ctx, &seen{Attempt: run.Attempt{RunAttempt: a}}, r.withWorkspace(place, agent))
	}
	if err != nil && ctx.Err() == nil {
		r.sayErr(key, fmt.Errorf("%s: copy its unfinished work to GitHub: %w", a.Task, err))
	} else if err == nil {
		r.quiet(key)
	}
}

// tellPlace tells the server where the unfinished work of an open attempt is.
func (r *Runner) tellPlace(ctx context.Context, s *seen, place string) error {
	var up bool
	r.set(func() { up = r.health[run.ServiceWorklode].fails == 0 })
	if st := r.st.attempt(&s.RunAttempt); place == s.SavedAt || place == "" && !st.knows() || !up {
		return nil
	}
	return r.patch(ctx, s, model.UpdateAttemptInput{SavedAt: &place})
}

// tellWorkspace names the workspace of an agent that is about to begin, beside what is
// kept already. If this runner never comes back, nobody else knows where that work is.
func (r *Runner) tellWorkspace(ctx context.Context, s *seen, agent int64) error {
	st := r.st.attempt(&s.RunAttempt)
	if !st.knows() {
		was := s.SavedAt
		if err := r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.Was = &was }); err != nil {
			return err
		}
		st.Was = &was
	}
	place, ok := "", false
	if st.published(&s.RunAttempt) {
		place, ok = st.beside()
	}
	if !ok {
		place = st.places()
	}
	if e := s.Earlier; place == "" && e != nil && (s.HeadSHA == "" || s.HeadSHA == e.HeadSHA) {
		place = e.SavedAt // it goes on from there
	}
	// Also when the server seems to say so already: an answer in this pass can have
	// been lost.
	place = r.withWorkspace(place, agent)
	return r.patch(ctx, s, model.UpdateAttemptInput{SavedAt: &place})
}

// tellSaved names where the work of an agent is once its workspace is gone: until the
// push, in the runner's repository.
func (r *Runner) tellSaved(ctx context.Context, s *seen, agent int64) error {
	st := r.st.attempt(&s.RunAttempt)
	if l, known := r.st.launch(agent); !known || l.Keep || !strings.Contains(s.SavedAt, r.workspaceOf(agent)) {
		return nil // it stays, or was never named
	}
	if st.allThere(&s.RunAttempt) {
		st.Place = ""
	} else {
		st.Place = r.inRepository(s.Branch)
	}
	place := st.places()
	return r.patch(ctx, s, model.UpdateAttemptInput{SavedAt: &place})
}

// Whereabouts is implemented by a Repo that can say where on this machine it keeps the
// work of a branch.
type Whereabouts interface {
	Whereabouts(branch string) string
}

// inRepository is where on this machine the work of a branch is.
func (r *Runner) inRepository(branch string) string {
	at := r.cfg.StateDir + ", branch " + branch
	if w, ok := r.cfg.Repo.(Whereabouts); ok {
		at = w.Whereabouts(branch)
	}
	return fmt.Sprintf("the runner's repository (%s) on %s", at, hostname())
}

// withWorkspace is a place and the workspace of an agent that goes on from there.
func (r *Runner) withWorkspace(place string, agent int64) string {
	const afterThat = ", and what its agent did after that in "
	switch at := r.workspaceOf(agent); {
	case place == "":
		return at
	case copyIn(place) == "" || strings.Contains(place, afterThat):
		return place + " and " + at
	default:
		return place + afterThat + at
	}
}

// keepElsewhere pushes the attempt's saved work under a name of its own, and
// names every place that holds work of it.
func (r *Runner) keepElsewhere(ctx context.Context, a *model.RunAttempt) (string, error) {
	place, err := r.pushCopy(ctx, a)
	if !mayNotLeave(err) {
		return place, err
	}
	if place, err = r.pack(ctx, a); err != nil {
		return "", err
	}
	return r.keptAt(a, place)
}

// pushCopy is the part of keepElsewhere that needs GitHub.
func (r *Runner) pushCopy(ctx context.Context, a *model.RunAttempt) (string, error) {
	st := r.st.attempt(a)
	// What is on the pull request needs no copy, and neither does no work.
	if st.allThere(a) {
		return st.places(), nil
	}
	if st.Place != "" && st.PlaceOf == st.Save.key() {
		return st.places(), nil
	}
	sctx, cancel := r.step(ctx)
	defer cancel()
	r.setTrailers(a)
	name, err := r.cfg.Repo.PushSaved(sctx, a.Branch)
	if err != nil {
		if !mayNotLeave(err) {
			r.githubAway(ctx, err)
		}
		return "", fmt.Errorf("keep the work of %s: %w", a.Task, err)
	}
	if st.Secret != "" {
		if err := r.st.updateAttempt(a, func(st *attemptState) { st.Secret = "" }); err != nil {
			return "", err
		}
	}
	return r.keptAt(a, "branch "+name)
}

// reCopy is the name of a copy on GitHub in what the server knows of a place.
// No branch the server makes has a comma or a space.
var reCopy = regexp.MustCompile(regexp.QuoteMeta(SavedPrefix) + `[^\s,;]+`)

// copyIn is the copy on GitHub that a place names, or nothing.
func copyIn(savedAt string) string { return reCopy.FindString(savedAt) }

// keptAt writes down where the attempt's newest save is kept, and names every
// place that holds work of it.
func (r *Runner) keptAt(a *model.RunAttempt, place string) (all string, err error) {
	err = r.st.updateAttempt(a, func(st *attemptState) {
		st.Place, st.PlaceOf, st.Dropped = place, st.Save.key(), false
		all = st.places()
	})
	return all, err
}

// pack writes the attempt's work to files on this machine and names them.
func (r *Runner) pack(ctx context.Context, a *model.RunAttempt) (string, error) {
	sctx, cancel := r.step(ctx)
	defer cancel()
	base := filepath.Join(r.st.dir, "kept", esc(a.Branch))
	r.setTrailers(a)
	err, secret, found := r.cfg.Repo.Pack(sctx, a.Branch, base), (*SecretError)(nil), ""
	if errors.As(err, &secret) {
		found = secret.Error()
	} else if err != nil {
		return "", err
	}
	if err := r.st.updateAttempt(a, func(st *attemptState) { st.Secret = found }); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s.bundle and .patch on %s", base, hostname()), nil
}

// localPlace is where work is that GitHub did not take in time.
func (r *Runner) localPlace(ctx context.Context, a model.RunAttempt) string {
	st := r.st.attempt(&a)
	place, err := r.pack(ctx, &a)
	if err != nil {
		r.sayErr(a.Task+" pack", err)
		place = r.inRepository(a.Branch)
	}
	st.Place = place
	return st.places()
}

// end ends the run on the server, if nothing is open there.
func (r *Runner) end(ctx context.Context, act run.Action) {
	cur, err := r.readRun(ctx)
	if err != nil {
		r.sayErr("beat", err)
		return
	}
	var asked bool
	r.st.read(func(s *state) { asked = s.Next != "" })
	if len(openAttempts(cur)) > 0 || r.anyBusy() || asked || cur.State == model.RunEnded {
		return
	}
	act.Note = r.words(act.Note)
	in := model.EndRunInput{Epoch: r.epochNow(), Reason: act.End, Note: act.Note}
	if cur, err = r.cfg.Server.EndRun(ctx, r.cfg.RunID, in); err != nil {
		r.sayErr("end", r.serverError(ctx, "end the run", err))
		r.cfg.Metrics.action(run.ActEnd, err)
		return
	}
	r.cfg.Metrics.action(run.ActEnd, nil)
	r.set(func() { r.run = cur })
	r.say("", fmt.Sprintf("The run is over (%s)%s", act.End, orNote(act.Note)))
}

// words are what a person must know of the whole run, the most urgent first.
func (r *Runner) words(why string) (out string) {
	r.st.read(func(s *state) {
		full := ""
		if s.Full != nil {
			full = fmt.Sprintf("The disk of %s was too full to start an agent, first at %s and last at %s.",
				hostname(), s.Full.From.UTC().Format("15:04"), s.Full.To.UTC().Format("15:04 UTC"))
		}
		out = sentence(append(slices.Clone(s.First), why, full, stuckNote(s.Stuck))...)
	})
	return out
}

// lastWords gives the server those words for a run that its time or a person
// ended before the runner could say them. It reports whether that is done.
func (r *Runner) lastWords(ctx context.Context) bool {
	cur, words := r.current(), r.words("")
	if words == "" || strings.Contains(cur.EndNote, words) {
		return true
	}
	cur, err := r.cfg.Server.EndRun(ctx, r.cfg.RunID, model.EndRunInput{Epoch: r.epochNow(), Reason: cur.EndReason, Note: words})
	if err == nil {
		r.set(func() { r.run = cur })
		return true
	}
	err = r.serverError(ctx, "add to the note of the run", err)
	r.sayErr("end", err)
	patience := giveUpAfter // the server is away
	if refused(err) {
		patience = 0
	}
	if !errors.Is(err, ErrFenced) && !r.failed("last words", 3, patience) {
		return false
	}
	r.say("", "The run ended without this note: "+words)
	return true
}

// saveDue says whether a live agent's work is worth copying now. One copy
// after another that goes wrong is tried less and less often.
func (r *Runner) saveDue(a model.RunAttempt, box Status) bool {
	last := box.StartedAt
	if st := r.st.attempt(&a); st.Save != nil && st.Save.Agent == box.AgentID {
		last = st.Save.At
	}
	now := r.cfg.Now()
	if l, _ := r.st.launch(box.AgentID); l.LiveTries > 0 && now.Sub(l.LiveAt) < r.cfg.SaveEvery<<min(l.LiveTries-1, 4) {
		return false
	}
	return now.Sub(last) >= r.cfg.SaveEvery && box.ActiveAt.After(last)
}

// saveLive copies the work of a live agent, so that a lost machine costs a
// few minutes of it.
func (r *Runner) saveLive(ctx context.Context, a model.RunAttempt, box Status) {
	if !r.saveDue(a, box) {
		return
	}
	key := fmt.Sprintf("save %d", box.AgentID)
	now := r.cfg.Now()
	err := r.st.updateLaunch(box.AgentID, func(l *launch) { l.LiveTries++; l.LiveAt = now })
	if err == nil {
		err = r.guarded(func() error { return r.save(ctx, a, box) })
	}
	switch {
	case err == nil:
		r.quiet(key)
		r.copyOut(ctx, a, box.AgentID)
		return
	case ctx.Err() != nil:
		err = r.st.updateLaunch(box.AgentID, func(l *launch) { l.LiveTries-- }) // it was cut off, and says nothing
	}
	r.sayErr(key, err)
}

// saveDead takes everything out of a dead sandbox, once. When that cannot be
// done, the sandbox or its bundle is kept and named, and the run goes on.
func (r *Runner) saveDead(ctx context.Context, a model.RunAttempt, box Status) error {
	l, known := r.st.launch(box.AgentID)
	if l.SavedDead || l.Keep {
		return nil
	}
	now := r.cfg.Now()
	enough := func() bool { return l.Tries >= refusals && now.Sub(l.TriedAt) >= giveUpAfter/3 }
	if enough() {
		return r.giveUpSaving(a, box, r.workspaceOf(box.AgentID), true, fmt.Errorf("the runner stopped each of the %d times it tried", l.Tries))
	}
	// The try is counted before it is made. Should the bundle stop the runner,
	// the next one does not begin to count again.
	if l.Tries++; l.Tries == 1 {
		l.TriedAt = now
	}
	if err := r.st.update(func(s *state) {
		if !known {
			// Found on this machine without a record: the state was lost.
			s.forAttempt(&a)
			s.Launches[box.AgentID] = &launch{Attempt: a.ID, Started: true, Metered: true}
		}
		s.Launches[box.AgentID].Tries, s.Launches[box.AgentID].TriedAt = l.Tries, l.TriedAt
	}); err != nil {
		return err
	}
	key := fmt.Sprintf("save %d", box.AgentID)
	err := r.guarded(func() error { return r.save(ctx, a, box) })
	if err == nil {
		r.quiet(key)
		return nil
	}
	if ctx.Err() != nil {
		return errors.Join(err, r.st.updateLaunch(box.AgentID, func(l *launch) { l.Tries-- })) // it was cut off, and says nothing
	}
	if refused(err) {
		held, rerr := r.setAside(box.AgentID)
		if rerr == nil {
			r.sayErr(key, err)
			return r.giveUpSaving(a, box, held, false, err)
		}
		err = errors.Join(err, rerr)
	}
	if !enough() {
		return err
	}
	r.sayErr(key, err)
	return r.giveUpSaving(a, box, r.workspaceOf(box.AgentID), true, err)
}

func (r *Runner) workspaceOf(agent int64) string {
	at := ""
	if r.cfg.WorkspaceAt != nil {
		at = r.cfg.WorkspaceAt(agent)
	}
	return fmt.Sprintf("the workspace of agent %d (%s) on %s", agent, cmp.Or(at, r.st.workspace(agent)), hostname())
}

// giveUpSaving leaves the last work of an agent where it is, for a person. What
// was saved of it before is from then on known to be a part only.
func (r *Runner) giveUpSaving(a model.RunAttempt, box Status, place string, keep bool, why error) error {
	var re *RefusedError
	if errors.As(why, &re) {
		why = re.Err
	}
	gone := &lost{Agent: box.AgentID, Why: strings.TrimSpace(why.Error()), Place: place}
	r.say(a.Task, gone.say())
	return r.st.update(func(s *state) {
		st := s.forAttempt(&a)
		if !slices.Contains(st.Held, place) {
			st.Held = append(slices.Clone(st.Held), place)
		}
		if l := s.Launches[box.AgentID]; l != nil {
			l.SavedDead, l.Keep = true, keep
		}
		st.Lost = gone
		st.hear(box)
	})
}

// setTrailers has every commit made for the attempt name its task and its run,
// also those the runner makes itself to keep what no agent committed. CI can
// then tell code of a run from a person's, whoever opens the pull request.
func (r *Runner) setTrailers(a *model.RunAttempt) {
	if t, ok := r.cfg.Repo.(Trailers); ok {
		t.SetTrailers(a.Branch, []string{"Worklode-Task: " + a.Task, fmt.Sprintf("Worklode-Run: %d", r.cfg.RunID)})
	}
}

// save copies the sandbox's work into the runner's repository.
func (r *Runner) save(ctx context.Context, a model.RunAttempt, box Status) error {
	at := r.cfg.Now()
	path := r.st.bundle(box.AgentID)
	sctx, cancel := r.step(ctx)
	defer cancel()
	if err := r.export(sctx, box.AgentID, path); err != nil {
		return fmt.Errorf("copy the work of agent %d: %w", box.AgentID, err)
	}
	r.setTrailers(&a)
	saved, err := r.cfg.Repo.Save(sctx, a.Branch, path)
	if err != nil {
		return fmt.Errorf("save the work of agent %d: %w", box.AgentID, err)
	}
	var left *lost
	if saved.Left != "" {
		left = &lost{Agent: box.AgentID, Why: saved.Left}
		if box.Alive {
			r.sayErr(fmt.Sprintf("left %d", box.AgentID), fmt.Errorf("%s: the copy of its work leaves out %s", a.Task, saved.Left))
		} else if left.Place, err = r.setAside(box.AgentID); err != nil {
			return err
		}
	}
	err = r.st.update(func(s *state) {
		st := s.forAttempt(&a)
		st.Save = &save{Saved: saved, Agent: box.AgentID, At: at}
		st.Answered = st.Answered || saved.Added && st.Requests != nil
		if saved.Added && st.Asked != nil {
			st.Asked = &asked{By: st.Asked.By, At: st.Asked.At, Answered: true}
		}
		l := s.Launches[box.AgentID]
		if l != nil {
			l.LiveTries = 0
		}
		if box.Alive {
			return
		}
		if l != nil {
			l.SavedDead = true
		}
		st.Lost, st.Left = nil, left
		if left != nil {
			if !slices.Contains(st.Held, left.Place) {
				st.Held = append(slices.Clone(st.Held), left.Place)
			}
			if !saved.Added && box.Result != nil && box.Result.Outcome == model.AgentDone {
				// It says that it is done and committed nothing, so its work is
				// among what was left out.
				st.Lost, st.Left = left, nil
			}
		}
		st.hear(box)
	})
	if err != nil {
		return err
	}
	if left == nil || box.Alive {
		_ = os.Remove(path)
	}
	return nil
}

// maxAside is how much disk the bundles take that the runner refused, those of
// earlier runs among them. They stay until a person deletes them, and an agent can
// make as many as it is started.
const maxAside = 8 * MaxBundle

// setAside keeps the bundle of a dead agent, under a name that says that nobody
// should open it unawares, and returns the place. When there are too many already,
// it deletes the bundle and fails, so that the work stays in the sandbox.
func (r *Runner) setAside(agent int64) (string, error) {
	path := r.st.bundle(agent)
	held := strings.TrimSuffix(path, ".bundle") + ".refused.bundle"
	bundles := filepath.Join(r.st.root, "runs", "*", "bundles", "*.refused.bundle")
	aside, _ := filepath.Glob(bundles) // it fails for a bad pattern alone
	var size int64
	for _, name := range append(aside, path) {
		if info, err := os.Stat(name); err == nil && name != held {
			size += info.Size()
		}
	}
	if size > maxAside {
		_ = os.Remove(path)
		return "", fmt.Errorf("the refused bundles in %s take more than %d GiB, so delete some", bundles, int64(maxAside)>>30)
	}
	if err := os.Rename(path, held); err != nil {
		return "", fmt.Errorf("keep the bundle of agent %d: %w", agent, err)
	}
	return "the bundle " + held + " on " + hostname(), nil
}

// hear adds what a dead sandbox's agent said to what is known. Whether a
// person must look at the change rests on it too, so that is asked again.
func (st *attemptState) hear(box Status) {
	old := st.Result
	if box.Result == nil || (old != nil && old.Agent == box.AgentID) {
		return
	}
	next := &result{
		Agent: box.AgentID, Outcome: box.Result.Outcome,
		Title: box.Result.Title, Body: box.Result.Body, Note: box.Result.Note,
	}
	if old != nil {
		next.Doubts = slices.Clone(old.Doubts)
		if next.Title == "" {
			next.Title = old.Title
		}
		if next.Body == "" {
			next.Body = old.Body
		}
	} else if st.EarlierDoubt != "" {
		next.Doubts = []string{st.EarlierDoubt}
	}
	if n := strings.TrimSpace(next.Note); n != "" && next.Outcome == model.AgentDone && !slices.Contains(next.Doubts, n) {
		next.Doubts = append(next.Doubts, n)
	}
	st.Result, st.ReviewedSHA = next, ""
}

func (r *Runner) export(ctx context.Context, agent int64, path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) //nolint:gosec // the runner's own directory
	if err != nil {
		return err
	}
	err = r.cfg.Launcher.Export(ctx, agent, f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
