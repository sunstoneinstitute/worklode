package runner

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
)

// next asks the server for another task and starts its agent. It reports
// whether there may be more.
func (r *Runner) next(ctx context.Context) bool {
	back, err := r.sentBack(ctx)
	if err != nil {
		r.sayErr("next", err)
		r.cfg.Metrics.action(run.ActNext, err)
		return false
	}
	if err := r.st.update(func(s *state) {
		if s.Next == "" {
			s.Next = newID()
		}
	}); err != nil {
		r.sayErr("state", err)
		return false
	}
	a, agent, token, err := r.askNext(ctx, back)
	if err != nil {
		r.sayErr("next", err)
		r.cfg.Metrics.action(run.ActNext, err)
		return false
	}
	r.quiet("next")
	if a == nil {
		return false
	}
	r.cfg.Metrics.action(run.ActNext, nil)
	if agent == nil {
		return true // the next pass sees how its pull request does
	}
	s := &seen{Attempt: run.Attempt{RunAttempt: *a}}
	s.Sandbox.Agent = agent
	r.begin(ctx, s, token)
	return true
}

// askNext sends the request for a task that the state directory holds, and
// stores the answer. It returns no attempt when the server hands none out, and
// no agent for a change that an earlier run finished.
func (r *Runner) askNext(ctx context.Context, back []model.SentBack) (*model.RunAttempt, *model.RunAgent, string, error) {
	var id string
	r.st.read(func(s *state) { id = s.Next })
	got, err := r.cfg.Server.NextAttempt(ctx, r.cfg.RunID, model.NextAttemptInput{Epoch: r.epochNow(), RequestID: id, SentBack: back})
	if err != nil {
		return nil, nil, "", r.serverError(ctx, "ask for a task", err)
	}
	if a := got.Attempt; a != nil && got.Agent == nil && finished(a) {
		if err := r.st.update(func(s *state) { s.Next = ""; s.begin(a) }); err != nil {
			return nil, nil, "", err
		}
		r.set(func() { r.lastNext = "" })
		r.say(a.Task, fmt.Sprintf("took pull request #%d of an earlier run up again. It was finished, and its merge had to wait.", a.PRNumber))
		return a, nil, "", nil
	}
	if got.Attempt == nil || got.Agent == nil {
		now := r.cfg.Now()
		r.set(func() { r.lastNext, r.nextAt = got.Reason, now })
		return nil, nil, "", r.st.update(func(s *state) { s.Next = "" })
	}
	err = r.st.update(func(s *state) {
		s.Next = ""
		s.begin(got.Attempt)
		s.Launches[got.Agent.ID] = &launch{Request: id, First: true, Attempt: got.Attempt.ID, Purpose: got.Agent.Purpose, Reserved: got.Agent.ReservedMicros}
	})
	if err != nil {
		return nil, nil, "", err
	}
	r.set(func() { r.lastNext = "" })
	took := "took it"
	if goesOn(got.Attempt) {
		took = fmt.Sprintf("took it up again, with pull request #%d", got.Attempt.PRNumber)
	}
	r.say(got.Attempt.Task, fmt.Sprintf("%s. An agent may spend up to %s on it.", took, usd(got.Agent.ReservedMicros)))
	return got.Attempt, got.Agent, got.TaskToken, nil
}

// finished reports whether the attempt still is the change that an earlier run
// had finished. No agent has touched it since.
func finished(a *model.RunAttempt) bool {
	return a.Earlier != nil && a.Earlier.Finished && len(a.Agents) == 0
}

// launch pays for another agent on an attempt and starts it.
func (r *Runner) launch(ctx context.Context, s *seen, purpose model.AgentPurpose, check *run.Check, note string) error {
	if s.Sandbox.Agent != nil {
		return errors.New("an agent is still open on it")
	}
	if check != nil {
		c := *check
		c.Log = cutLog(c.Log) // the agent reads this part, and it is written to disk
		check = &c
	}
	err := r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) {
		if st.Request == nil {
			st.Request = &launchRequest{ID: newID(), Purpose: purpose, Check: check, Since: run.AnsweredAt(s.RunAttempt)}
		}
	})
	if err != nil {
		return err
	}
	if ok, err := r.stillOurs(ctx, s.ID); err != nil || !ok {
		return err
	}
	agent, token, err := r.askAgent(ctx, &s.RunAttempt)
	if err != nil || agent == nil {
		return err
	}
	if note != "" {
		r.say(s.Task, note)
	}
	r.say(s.Task, fmt.Sprintf("paid for another agent (%s), up to %s.", purpose, usd(agent.ReservedMicros)))
	s.Sandbox = run.Sandbox{Agent: agent, Alive: true, Preparing: true, ProgressAt: agent.StartedAt}
	r.start(ctx, s, token)
	return nil
}

// askAgent sends the request for an agent that the attempt's state holds, and
// stores the answer. It returns none when the server pays for none.
func (r *Runner) askAgent(ctx context.Context, a *model.RunAttempt) (*model.RunAgent, string, error) {
	req := r.st.attempt(a).Request
	got, err := r.cfg.Server.StartAgent(ctx, r.cfg.RunID, a.ID, model.StartAgentInput{
		Epoch: r.epochNow(), RequestID: req.ID, Purpose: req.Purpose,
	})
	if err != nil {
		err = r.attemptError(ctx, a.ID, "pay for an agent", err)
		if errors.Is(err, errTaken) {
			err = errors.Join(err, r.st.updateAttempt(a, func(st *attemptState) { st.Request = nil }))
		}
		return nil, "", err
	}
	err = r.st.update(func(s *state) {
		s.forAttempt(a).Request = nil
		if got.Agent != nil {
			s.Launches[got.Agent.ID] = &launch{Request: req.ID, Attempt: a.ID, Purpose: req.Purpose, Check: req.Check, Since: req.Since, Reserved: got.Agent.ReservedMicros}
		}
	})
	if err != nil {
		return nil, "", err
	}
	if got.Agent == nil {
		r.say(a.Task, fmt.Sprintf("the server pays for no agent now (%s).", got.Reason))
	}
	return got.Agent, got.TaskToken, nil
}

// resolve sends again every request whose answer was not stored. The server
// may have acted on it, and then money is held for an agent nobody starts. A
// single refusal may be another lost reply. One that repeats means the server
// never acted, or it would give its first answer again; the request is then
// dropped and the rules decide anew.
func (r *Runner) resolve(ctx context.Context) {
	var next bool
	var waiting []int64
	r.st.read(func(s *state) {
		next = s.Next != ""
		for id, st := range s.Attempts {
			if st.Request != nil {
				waiting = append(waiting, id)
			}
		}
	})
	if next && r.mayTake(ctx) {
		// The server may have answered already, so this does not wait for GitHub.
		back, _ := r.sentBack(ctx)
		_, _, _, err := r.askNext(ctx, back)
		if refused(err) && r.failed("next", refusals, 0) {
			err = errors.Join(err, r.st.update(func(s *state) { s.Next = "" }))
		}
		if err == nil {
			r.worked("next")
		}
		r.sayErr("next", err)
	}
	slices.Sort(waiting)
	for _, id := range waiting {
		if r.isBusy(id) {
			continue
		}
		var a model.RunAttempt
		r.st.read(func(s *state) {
			a = model.RunAttempt{ID: id, Task: s.Attempts[id].Task, Branch: s.Attempts[id].Branch}
		})
		_, _, err := r.askAgent(ctx, &a)
		key := fmt.Sprintf("agent %d", id)
		if refused(err) && r.failed(key, refusals, 0) {
			err = errors.Join(err, r.st.updateAttempt(&a, func(st *attemptState) { st.Request = nil }))
		}
		if err == nil {
			r.worked(key)
		}
		r.sayErr(a.Task+" launch", err)
	}
}

// mayTake reports whether this machine may take a task of the run now. The
// server may never have got the last question for one, and other runs may have
// begun since.
func (r *Runner) mayTake(ctx context.Context) bool {
	cur, err := r.readRun(ctx)
	if err == nil {
		err = r.admitted(cur)
	}
	if err != nil && !errors.Is(err, ErrFenced) {
		r.sayErr("admit", err)
	}
	return err == nil
}

// goOn starts the launches that are paid for and have no sandbox yet.
func (r *Runner) goOn(ctx context.Context, w *view) {
	for _, s := range w.attempts {
		// A job may be changing what it says about the sandbox.
		if !s.starting || s.foreign || r.isBusy(s.ID) || s.Sandbox.Agent == nil || r.isFenced() {
			continue
		}
		if r.isDraining() || w.run.State == model.RunEnded {
			// Nobody will start it, so its money goes back.
			r.do(ctx, s.ID, func(ctx context.Context) {
				r.sayErr(s.Task+" settle", r.settle(ctx, s, model.AgentKilled))
			})
			continue
		}
		if w.run.State == model.RunActive {
			r.begin(ctx, s, "")
		}
	}
}

func (r *Runner) begin(ctx context.Context, s *seen, token string) {
	if r.isForeign(s.Repo) {
		return // the next pass gives it back
	}
	r.do(ctx, s.ID, func(ctx context.Context) { r.start(ctx, s, token) })
}

// start brings up the sandbox of a launch that is paid for. A failure is
// tried again on the next pass, until the launch counts as crashed.
func (r *Runner) start(ctx context.Context, s *seen, token string) {
	agent := s.Sandbox.Agent
	l, ok := r.st.launch(agent.ID)
	if !ok || l.Started {
		return
	}
	ctx, over := r.starting(ctx)
	defer over()
	key := s.Task + " start"
	var blame bool
	err := r.guarded(func() (err error) {
		blame = true
		blame, err = r.bringUp(ctx, s, l, token)
		return err
	})
	if err == nil {
		r.quiet(key)
		return
	}
	if errors.Is(err, ErrNoRoom) {
		r.full(s, err)
		return
	}
	r.sayErr(key, fmt.Errorf("%s: start its agent: %w", s.Task, err))
	if blame && ctx.Err() == nil {
		now := r.cfg.Now()
		r.sayErr("state", r.st.updateLaunch(agent.ID, func(l *launch) {
			if l.Failed++; l.Failed == 1 {
				l.FailedAt = now
			}
		}))
	}
}

// bringUp does the steps of a start. blame is whether a failure is the
// launch's own, and not that of a service that is away.
func (r *Runner) bringUp(ctx context.Context, s *seen, l launch, token string) (blame bool, err error) {
	agent := s.Sandbox.Agent
	sctx, cancel := r.step(ctx)
	defer cancel()

	boxes, err := r.cfg.Launcher.List(sctx, r.cfg.RunID)
	if err != nil {
		return false, fmt.Errorf("list the sandboxes: %w", err)
	}
	for _, box := range boxes {
		switch {
		case box.AgentID == agent.ID:
			return false, r.st.updateLaunch(agent.ID, func(l *launch) { l.Started = true })
		case box.Alive && r.sameAttempt(box.AgentID, s):
			return false, fmt.Errorf("agent %d still runs on it", box.AgentID)
		}
	}
	if token == "" {
		if token, err = r.askToken(ctx, s, l); err != nil {
			return refused(err), err
		}
	}

	ok := true
	if s.PRNumber != 0 {
		// What the agent does ends in a push.
		if _, err = r.hold(ctx, s); errors.Is(err, errOver) || errors.Is(err, ErrHeadMoved) {
			r.forget(s.ID)
			return false, nil // the next pass sees that too, and nothing was spent
		}
	}
	var want *run.Requests
	told := l.Purpose == model.AgentBuild || l.Purpose == model.AgentResume
	if err == nil && told {
		ok, err = r.readRequests(ctx, s, l.First)
	}
	if err != nil || !ok {
		var no *RefusedError
		if errors.As(err, &no) && r.failed(fmt.Sprintf("%d requests", s.ID), refusals, refusedAfter) {
			// It would not go better for another agent.
			return false, r.park(ctx, s, model.ParkBlocked, "no agent could go on with it: "+no.Error())
		}
		if r.stuck(ctx, fmt.Sprintf("%d unanswered", s.ID), err) {
			return false, r.park(ctx, s, model.ParkOutage, "no agent could go on with it, because GitHub gave no answer: "+err.Error())
		}
		return refused(err), err
	}
	if told {
		want = r.st.attempt(&s.RunAttempt).Requests
	}
	asked, err := r.readAsked(ctx, s, l)
	if err != nil {
		if refused(err) && r.failed(fmt.Sprintf("%d asked", s.ID), refusals, refusedAfter) {
			return false, r.park(ctx, s, model.ParkBlocked, "no agent could go on with it: "+err.Error())
		}
		return refused(err), err
	}
	want = both(want, asked)
	if l.forAsked() && want == nil {
		return false, r.nothingToDo(ctx, s)
	}
	prompt, err := r.cfg.Prompt(l.Purpose, s.RunAttempt, l.Check, want)
	if err != nil {
		return true, fmt.Errorf("write its prompt: %w", err)
	}
	dir := r.st.workspace(agent.ID)
	if _, err := os.Stat(dir); err != nil {
		fresh := dir + ".new" // renamed once it is whole
		if err := os.RemoveAll(fresh); err != nil {
			return true, fmt.Errorf("clear the workspace: %w", err)
		}
		if err := os.Mkdir(fresh, 0o700); err != nil {
			return true, fmt.Errorf("make the workspace: %w", err)
		}
		err := error(nil)
		if b, ok := r.cfg.Repo.(Beginner); ok && l.First {
			err = b.Begin(sctx, s.Branch)
		}
		if c, ok := r.cfg.Repo.(Copies); ok {
			name, pushed := copyIn(s.SavedAt), ""
			if e := s.Earlier; name == "" && e != nil {
				name, pushed = copyIn(e.SavedAt), e.HeadSHA
			}
			c.SetCopy(s.Branch, name, pushed)
		}
		if err == nil {
			err = r.cfg.Repo.Prepare(sctx, fresh, s.Branch)
		}
		if err != nil {
			// The commits come from GitHub. While it is away nobody can tell
			// whether this workspace would have come about.
			away := ctx.Err() == nil && r.githubAway(ctx, err)
			return !away, fmt.Errorf("fill the workspace: %w", err)
		}
		if err := os.Rename(fresh, dir); err != nil {
			return true, fmt.Errorf("put the workspace in place: %w", err)
		}
	}
	if err := r.tellWorkspace(ctx, s, agent.ID); err != nil &&
		(!refused(err) || !r.failed(fmt.Sprintf("%d workspace", s.ID), refusals, refusedAfter)) {
		return false, err
	}

	if err := r.st.updateLaunch(agent.ID, func(l *launch) { l.Metered = true }); err != nil {
		return false, err
	}
	meterKey, err := r.cfg.Meter.Open(agent.ID, agent.ReservedMicros)
	if err != nil {
		return true, fmt.Errorf("open the meter: %w", err)
	}
	r.set(func() { r.opened[agent.ID] = true })
	if ok, err := r.mayStart(ctx, s.ID); err != nil || !ok {
		return false, err
	}
	err = r.cfg.Launcher.Start(sctx, Spec{
		RunID: r.cfg.RunID, AttemptID: s.ID, Agent: *agent, Task: s.Task, Branch: s.Branch,
		Workspace: dir,
		Prompt:    prompt,
		Env:       r.cfg.Env(token, meterKey),
	})
	if err != nil {
		return true, err
	}
	r.room(s)
	r.say(s.Task, fmt.Sprintf("started an agent (%s).", l.Purpose))
	if asked != nil {
		r.say(s.Task, "it is told what "+asked.Who()+" asked for in Worklode.")
		r.cfg.Metrics.handedBack()
	}
	r.cfg.Metrics.agentStarted(l.Purpose)
	return false, r.st.updateLaunch(agent.ID, func(l *launch) { l.Started = true })
}

// full notes that the disk of this machine has no room for another sandbox. No
// launch is to blame for that, and the paid ones wait for room.
func (r *Runner) full(s *seen, err error) {
	now := r.cfg.Now()
	var again bool
	r.set(func() { again, r.noRoom, r.fullAt = r.noRoom, true, now })
	r.sayErr("state", r.st.update(func(all *state) {
		if all.Full == nil {
			all.Full = &span{From: now}
		}
		all.Full.To = now
		all.forAttempt(&s.RunAttempt).NoRoom = true
	}))
	if !again {
		r.say("", fmt.Sprintf("The disk of %s is too full to start an agent (%v). No new task is taken until there is room.", hostname(), err))
	}
}

// room notes that a sandbox started.
func (r *Runner) room(s *seen) {
	var was bool
	r.set(func() { was, r.noRoom = r.noRoom, false })
	if was {
		r.say("", "The disk has room for an agent again.")
	}
	if r.st.attempt(&s.RunAttempt).NoRoom {
		r.sayErr("state", r.st.updateAttempt(&s.RunAttempt, func(st *attemptState) { st.NoRoom = false }))
	}
}

// isFull is whether a new task would have to wait for room on the disk. When
// nothing has asked for room in a while, the next task finds out.
func (r *Runner) isFull() (full bool) {
	now := r.cfg.Now()
	r.set(func() { full = r.noRoom && now.Sub(r.fullAt) < fullFor })
	return full
}

// reopen lets a live agent go on calling the model after the runner was
// started again: the meter is part of the runner's process.
func (r *Runner) reopen(agent int64, l launch) {
	var open bool
	r.set(func() { open = r.opened[agent] })
	if open || !l.Metered || l.Final != nil {
		return
	}
	if _, err := r.cfg.Meter.Open(agent, l.Reserved); err != nil {
		r.sayErr(fmt.Sprintf("meter %d", agent), fmt.Errorf("open the meter of agent %d again: %w", agent, err))
		return
	}
	r.set(func() { r.opened[agent] = true })
}

// reopenAll does so for every launch the last runner left open, once.
func (r *Runner) reopenAll() {
	var again bool
	r.set(func() { again, r.reopened = r.reopened, true })
	if again {
		return
	}
	launches := map[int64]launch{}
	r.st.read(func(s *state) {
		for id, l := range s.Launches {
			if l.Started {
				launches[id] = *l
			}
		}
	})
	for _, id := range slices.Sorted(maps.Keys(launches)) {
		r.reopen(id, launches[id]) // one that fails is tried again when its sandbox is seen
	}
}

// sameAttempt reports whether another agent belongs to the attempt too.
func (r *Runner) sameAttempt(agent int64, s *seen) bool {
	if slices.ContainsFunc(s.Agents, func(g model.RunAgent) bool { return g.ID == agent }) {
		return true
	}
	l, ok := r.st.launch(agent)
	return ok && l.Attempt == s.ID
}

// askToken asks for the launch's answer again, because the task token in it
// is never written to disk.
func (r *Runner) askToken(ctx context.Context, s *seen, l launch) (string, error) {
	var agent *model.RunAgent
	var token string
	var none model.NoAttemptReason
	if l.First {
		got, err := r.cfg.Server.NextAttempt(ctx, r.cfg.RunID, model.NextAttemptInput{Epoch: r.epochNow(), RequestID: l.Request})
		if err != nil {
			return "", r.serverError(ctx, "ask for the task token again", err)
		}
		agent, token, none = got.Agent, got.TaskToken, got.Reason
	} else {
		got, err := r.cfg.Server.StartAgent(ctx, r.cfg.RunID, s.ID, model.StartAgentInput{
			Epoch: r.epochNow(), RequestID: l.Request, Purpose: l.Purpose,
		})
		if err != nil {
			return "", r.serverError(ctx, "ask for the task token again", err)
		}
		agent, token, none = got.Agent, got.TaskToken, got.Reason
	}
	if none != "" {
		return "", fmt.Errorf("the server starts nothing now (%s)", none)
	}
	if agent == nil || agent.ID != s.Sandbox.Agent.ID || token == "" {
		return "", &RefusedError{What: "ask for the task token again", Err: errors.New("the server gave another answer than the first time")}
	}
	return token, nil
}
