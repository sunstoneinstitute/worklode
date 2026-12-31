package runnertest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// Server is the Worklode API of one run. It refuses what the real one refuses.
type Server struct {
	*Calls
	Clock *Clock
	// Earlier is what the runs before left of each task.
	Earlier *model.EarlierWork
	// Finished are changes that an earlier run left finished, because their
	// merge had to wait for another task. Their Earlier is worked out.
	Finished []model.RunPullRequest
	// Left are pull requests that earlier runs left to a person, with why. The
	// run goes on with one that the runner says was sent back.
	Left map[string]model.RunPullRequest
	// HalfDone are pull requests that earlier runs left for a reason that says
	// nothing about the task, or whose tasks the run names. It goes on with
	// them unasked.
	HalfDone []model.RunPullRequest
	// NoGoingOn is a run that may not go on with any of them.
	NoGoingOn bool
	// OldServer does not know that people merge them by hand.
	OldServer bool
	// Gate is the mode of the project's review gate, advisory or enforce, and
	// empty when it is off. Hub has the pull requests it is about. Began is when
	// the newest agent of the runs before was started, by task.
	Gate  string
	Hub   *Hub
	Began map[string]time.Time

	mu       sync.Mutex
	run      model.Run
	ready    []Task
	requests map[string]int64 // request id: agent
	finished map[string]int64 // request id: attempt
	ceilings map[int64]int64  // agent: the most it can have spent
	lastID   int64
	tokens   int
	byHand   []model.MergedPullRequest
	said     map[int64][]said // by pull request
}

// Task is one that is ready.
type Task struct {
	Ref, Title, Repo string
}

var _ runner.Server = (*Server)(nil)

var (
	errConflict  = errors.New("the run does not allow that")
	errNotRunner = errors.New("another runner drives the run")
)

// minLaunch is the least money a launch is worth starting with.
const minLaunch = 1_000_000

// NewServer returns a run that has just been started.
func NewServer(calls *Calls, clock *Clock, limits model.RunLimits, ready ...Task) *Server {
	if limits.ExpiresAt.IsZero() {
		limits.ExpiresAt = clock.Now().Add(8 * time.Hour)
	}
	return &Server{
		Calls: calls, Clock: clock, ready: ready, requests: map[string]int64{}, finished: map[string]int64{}, ceilings: map[int64]int64{}, lastID: 100,
		run: model.Run{ID: 1, State: model.RunActive, Limits: limits, AuthorizedBy: "ann", CreatedAt: clock.Now()},
	}
}

// Limits is what a test's run may do unless it says otherwise.
func Limits() model.RunLimits {
	return model.RunLimits{
		Projects: []string{"p"}, MaxAgents: 2, BudgetMicros: 50_000_000, TaskMicros: 10_000_000,
		MaxRestarts: 2, MaxRepairs: 2, MayMerge: true,
	}
}

// Change edits the record as a person or another runner would.
func (s *Server) Change(fn func(*model.Run)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.run)
}

// Record returns the run as it is stored.
func (s *Server) Record() model.Run {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.copyRun()
}

// Hold makes the merge of a task wait for others, as a deployDependsOn edge
// does. Without any it lets go.
func (s *Server) Hold(task string, others ...string) {
	order := model.MergeOrder{After: others, WaitsFor: []model.MergeWait{}}
	for _, o := range others {
		order.WaitsFor = append(order.WaitsFor, model.MergeWait{Task: o, State: "in_progress", Needs: model.NeedsMerge})
	}
	s.Change(func(r *model.Run) {
		for i := range r.Attempts {
			if r.Attempts[i].Task == task {
				r.Attempts[i].MergeOrder = &order
			}
		}
	})
}

// release lets go of what waits for a task's merge.
func (s *Server) release(task string) {
	for i := range s.run.Attempts {
		if o := s.run.Attempts[i].MergeOrder; o != nil {
			o.WaitsFor = slices.DeleteFunc(o.WaitsFor, func(w model.MergeWait) bool { return w.Task == task })
		}
	}
}

// ByHand is what the runner has said people merged.
func (s *Server) ByHand() []model.MergedPullRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.byHand)
}

// Stop ends the run as a person does. It counts also when the run's time was
// up before.
func (s *Server) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.end(model.RunEndStopped, "")
	if s.run.EndReason == model.RunEndExpired {
		s.run.EndReason = model.RunEndStopped
	}
}

func (s *Server) end(why model.RunEndReason, note string) {
	if s.run.State != model.RunEnded {
		now := s.Clock.Now()
		s.run.State, s.run.EndedAt, s.run.EndReason, s.run.EndNote = model.RunEnded, &now, why, note
	}
}

func (s *Server) copyRun() model.Run { return clone(s.run) }

func clone[T any](v T) T {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	var out T
	if err := json.Unmarshal(b, &out); err != nil {
		panic(err)
	}
	return out
}

// call is one request: it ends a run whose time is up, and checks the epoch.
func call[T any](s *Server, name string, epoch int64, fn func() (T, error)) (T, error) {
	var out T
	err := s.Do(name, func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !s.Clock.Now().Before(s.run.Limits.ExpiresAt) {
			s.end(model.RunEndExpired, "")
		}
		if epoch >= 0 && epoch != s.run.Epoch {
			return errNotRunner
		}
		s.gates()
		got, err := fn()
		s.gates()
		if err != nil {
			return err
		}
		out = clone(got)
		return nil
	})
	if err != nil {
		var none T
		return none, err
	}
	return out, nil
}

// Run is for runner.Server.
func (s *Server) Run(_ context.Context, id int64) (model.Run, error) {
	return call(s, "server.Run", -1, func() (model.Run, error) { return s.run, s.known(id) })
}

func (s *Server) known(id int64) error {
	if id != s.run.ID {
		return fmt.Errorf("run %d: not found", id)
	}
	return nil
}

// RunnerBeat is for runner.Server.
func (s *Server) RunnerBeat(_ context.Context, id int64, in model.RunnerInput) (model.Run, error) {
	epoch := in.Epoch
	if epoch == 0 {
		epoch = -1
	}
	return call(s, "server.RunnerBeat", epoch, func() (model.Run, error) {
		now := s.Clock.Now()
		if s.run.Limits.OnPlan != in.OnPlan {
			return s.run, errConflict
		}
		if in.Epoch == 0 {
			if s.run.Runner != in.Runner && s.run.RunnerSeenAt != nil && now.Sub(*s.run.RunnerSeenAt) <= 30*time.Minute {
				return s.run, errNotRunner
			}
			s.run.Runner = in.Runner
			s.run.Epoch++
		}
		s.run.RunnerSeenAt = &now
		for _, c := range in.Agents {
			if _, g := s.agent(c.Agent); g != nil && g.EndedAt == nil {
				g.ConfirmedMicros = max(g.ConfirmedMicros, min(c.ConfirmedMicros, g.ReservedMicros))
				g.SpentMicros = max(g.SpentMicros, g.ConfirmedMicros)
				s.ceilings[g.ID] = max(s.ceilings[g.ID], min(c.CeilingMicros, g.ReservedMicros))
			}
		}
		for _, m := range in.Merged {
			if s.OldServer || in.Epoch == 0 {
				return s.run, errConflict
			}
			for why, p := range s.Left {
				if p.Repo == m.Repo && p.Number == m.Number {
					delete(s.Left, why)
					s.byHand = append(s.byHand, m)
					s.release(p.Task)
				}
			}
		}
		out := s.run
		for _, why := range slices.Sorted(maps.Keys(s.Left)) {
			p := s.Left[why]
			p.GoOn = !s.NoGoingOn
			if s.run.State == model.RunActive {
				out.PullRequests = append(out.PullRequests, p)
			}
		}
		return out, s.known(id)
	})
}

func (s *Server) noStart() model.NoAttemptReason {
	switch s.run.State {
	case model.RunActive:
		return ""
	case model.RunEnded:
		if s.run.EndReason == model.RunEndExpired {
			return model.NoAttemptExpired
		}
	}
	return model.NoAttemptNotActive
}

func (s *Server) left() int64 {
	return s.run.Limits.BudgetMicros - s.run.SpentMicros - s.run.ReservedMicros
}

func (s *Server) token() string {
	s.tokens++
	return fmt.Sprintf("task-token-%d", s.tokens)
}

// NextAttempt is for runner.Server.
func (s *Server) NextAttempt(_ context.Context, id int64, in model.NextAttemptInput) (model.NextAttemptResponse, error) {
	return call(s, "server.NextAttempt", in.Epoch, func() (model.NextAttemptResponse, error) {
		none := func(why model.NoAttemptReason) (model.NextAttemptResponse, error) {
			return model.NextAttemptResponse{Reason: why}, s.known(id)
		}
		if agent, ok := s.requests[in.RequestID]; ok {
			a, g := s.agent(agent)
			if g.EndedAt != nil {
				return model.NextAttemptResponse{Attempt: a, Agent: g}, nil
			}
			if why := s.noStart(); why != "" {
				return none(why)
			}
			return model.NextAttemptResponse{Attempt: a, Agent: g, TaskToken: s.token()}, nil
		}
		if id, ok := s.finished[in.RequestID]; ok {
			a, err := s.attempt(id)
			return model.NextAttemptResponse{Attempt: a}, err
		}
		if len(s.Finished) > 0 && s.noStart() == "" {
			p := s.Finished[0]
			s.Finished = s.Finished[1:]
			a := s.begin(Task{Ref: p.Task, Title: "Title of " + p.Task, Repo: p.Repo})
			a.State, a.HeadSHA, a.PRNumber, a.Branch = model.AttemptWaiting, p.HeadSHA, p.Number, p.Branch
			a.Earlier = &model.EarlierWork{Branch: p.Branch, HeadSHA: p.HeadSHA, PRNumber: p.Number, AnsweredAt: &p.Since, Finished: true}
			s.finished[in.RequestID] = a.ID
			return model.NextAttemptResponse{Attempt: a}, nil
		}
		busy := 0
		for i := range s.run.Attempts {
			if a := &s.run.Attempts[i]; a.EndedAt == nil && (a.State == model.AttemptWorking || openAgent(a) != nil) {
				busy++
			}
		}
		switch why, left := s.noStart(), s.left(); {
		case why != "":
			return none(why)
		case busy >= s.run.Limits.MaxAgents:
			return none(model.NoAttemptCapacity)
		case left <= 0 || 2*left < s.run.Limits.TaskMicros:
			return none(model.NoAttemptBudget)
		}
		for _, b := range in.SentBack {
			for why, p := range s.Left {
				if b.Repo != p.Repo || b.Number != p.Number || b.HeadSHA != p.HeadSHA || b.By == "" || !b.At.After(p.Since) && !sentBack(b, p.Gate) {
					continue
				}
				delete(s.Left, why)
				a := s.begin(Task{Ref: p.Task, Title: "Title of " + p.Task, Repo: p.Repo})
				a.HeadSHA, a.PRNumber, a.Branch = p.HeadSHA, p.Number, p.Branch
				a.Earlier = &model.EarlierWork{Branch: p.Branch, HeadSHA: p.HeadSHA, PRNumber: p.Number, AnsweredAt: &p.Since, Review: why}
				g := s.open(a, model.AgentBuild, in.RequestID, min(s.left(), s.run.Limits.TaskMicros))
				return model.NextAttemptResponse{Attempt: a, Agent: g, TaskToken: s.token()}, nil
			}
		}
		if len(s.HalfDone) > 0 {
			p := s.HalfDone[0]
			s.HalfDone = s.HalfDone[1:]
			a := s.begin(Task{Ref: p.Task, Title: "Title of " + p.Task, Repo: p.Repo})
			a.HeadSHA, a.PRNumber, a.Branch = p.HeadSHA, p.Number, p.Branch
			a.Earlier = &model.EarlierWork{Branch: p.Branch, HeadSHA: p.HeadSHA, PRNumber: p.Number, AnsweredAt: &p.Since}
			g := s.open(a, model.AgentBuild, in.RequestID, min(s.left(), s.run.Limits.TaskMicros))
			return model.NextAttemptResponse{Attempt: a, Agent: g, TaskToken: s.token()}, nil
		}
		if len(s.ready) == 0 {
			return none(model.NoAttemptNoneReady)
		}
		t := s.ready[0]
		s.ready = s.ready[1:]
		a := s.begin(t)
		g := s.open(a, model.AgentBuild, in.RequestID, min(s.left(), s.run.Limits.TaskMicros))
		return model.NextAttemptResponse{Attempt: a, Agent: g, TaskToken: s.token()}, nil
	})
}

func (s *Server) begin(t Task) *model.RunAttempt {
	now := s.Clock.Now()
	s.lastID++
	s.run.Attempts = append(s.run.Attempts, model.RunAttempt{
		ID: s.lastID, RunID: s.run.ID, Task: t.Ref, TaskTitle: model.Markdown(t.Title), State: model.AttemptWorking,
		Repo: t.Repo, Branch: Branch(t.Ref), StartedAt: now, UpdatedAt: now, Earlier: s.Earlier,
		MergeOrder: &model.MergeOrder{WaitsFor: []model.MergeWait{}},
	})
	return &s.run.Attempts[len(s.run.Attempts)-1]
}

// Branch is the branch of a task.
func Branch(ref string) string { return ref + "-the-task" }

func (s *Server) open(a *model.RunAttempt, why model.AgentPurpose, request string, reserve int64) *model.RunAgent {
	s.lastID++
	a.Agents = append(a.Agents, model.RunAgent{
		ID: s.lastID, AttemptID: a.ID, Purpose: why, ReservedMicros: reserve, StartedAt: s.Clock.Now(),
	})
	s.run.ReservedMicros += reserve
	s.requests[request] = s.lastID
	return &a.Agents[len(a.Agents)-1]
}

func (s *Server) agent(id int64) (*model.RunAttempt, *model.RunAgent) {
	for i := range s.run.Attempts {
		a := &s.run.Attempts[i]
		for j := range a.Agents {
			if a.Agents[j].ID == id {
				return a, &a.Agents[j]
			}
		}
	}
	return nil, nil
}

func openAgent(a *model.RunAttempt) *model.RunAgent {
	for i := range a.Agents {
		if a.Agents[i].EndedAt == nil {
			return &a.Agents[i]
		}
	}
	return nil
}

func (s *Server) attempt(id int64) (*model.RunAttempt, error) {
	i := slices.IndexFunc(s.run.Attempts, func(a model.RunAttempt) bool { return a.ID == id })
	if i < 0 {
		return nil, fmt.Errorf("attempt %d: not found", id)
	}
	return &s.run.Attempts[i], nil
}

// StartAgent is for runner.Server.
func (s *Server) StartAgent(_ context.Context, _, attemptID int64, in model.StartAgentInput) (model.StartAgentResponse, error) {
	return call(s, "server.StartAgent", in.Epoch, func() (out model.StartAgentResponse, err error) {
		a, err := s.attempt(attemptID)
		if err != nil {
			return out, err
		}
		if agent, ok := s.requests[in.RequestID]; ok {
			_, g := s.agent(agent)
			if g.EndedAt != nil {
				return model.StartAgentResponse{Agent: g}, nil
			}
			if why := s.noStart(); why != "" {
				return model.StartAgentResponse{Reason: why}, nil
			}
			return model.StartAgentResponse{Agent: g, TaskToken: s.token()}, nil
		}
		if why := s.noStart(); why != "" {
			return model.StartAgentResponse{Reason: why}, nil
		}
		used := a.SpentMicros - a.UnspentMicros
		switch {
		case a.EndedAt != nil, a.State == model.AttemptMerged, a.LeaseLost, openAgent(a) != nil,
			in.Purpose == model.AgentResume && a.Restarts >= s.run.Limits.MaxRestarts,
			in.Purpose == model.AgentRepair && a.Repairs >= s.run.Limits.MaxRepairs:
			return out, errConflict
		}
		open := 0
		for i := range s.run.Attempts {
			if openAgent(&s.run.Attempts[i]) != nil {
				open++
			}
		}
		if open >= s.run.Limits.MaxAgents {
			return model.StartAgentResponse{Reason: model.NoAttemptCapacity}, nil
		}
		reserve := min(s.left(), s.run.Limits.TaskMicros-used)
		if reserve < minLaunch {
			return model.StartAgentResponse{Reason: model.NoAttemptBudget}, nil
		}
		switch in.Purpose {
		case model.AgentResume:
			a.Restarts++
		case model.AgentRepair:
			a.Repairs++
		case model.AgentRebase:
		default:
			return out, fmt.Errorf("purpose %q is not allowed here", in.Purpose)
		}
		a.State, a.UpdatedAt = model.AttemptWorking, s.Clock.Now()
		return model.StartAgentResponse{Agent: s.open(a, in.Purpose, in.RequestID, reserve), TaskToken: s.token()}, nil
	})
}

// ReportAgent is for runner.Server.
func (s *Server) ReportAgent(_ context.Context, _, agentID int64, in model.ReportAgentInput) (model.RunAgent, error) {
	return call(s, "server.ReportAgent", in.Epoch, func() (model.RunAgent, error) {
		a, g := s.agent(agentID)
		if g == nil {
			return model.RunAgent{}, fmt.Errorf("agent %d: not found", agentID)
		}
		if g.EndedAt != nil {
			return *g, nil
		}
		if in.SpentMicros > g.ReservedMicros {
			s.problem("agent %d spent %d of %d", agentID, in.SpentMicros, g.ReservedMicros)
		}
		g.SpentMicros = max(g.SpentMicros, min(in.SpentMicros, g.ReservedMicros))
		if in.Outcome != "" {
			now := s.Clock.Now()
			g.Outcome, g.EndedAt = in.Outcome, &now
			if in.SpentUnknown {
				if ceiling := s.ceilings[g.ID]; ceiling > 0 {
					a.UnspentMicros += g.ReservedMicros - max(ceiling, g.SpentMicros)
				}
				g.ConfirmedMicros, g.SpentMicros = g.SpentMicros, g.ReservedMicros
			} else {
				g.ConfirmedMicros = g.SpentMicros
			}
			a.UnconfirmedMicros += g.SpentMicros - g.ConfirmedMicros
			s.run.UnconfirmedMicros += g.SpentMicros - g.ConfirmedMicros
			s.run.ReservedMicros -= g.ReservedMicros
			s.run.SpentMicros += g.SpentMicros
			a.SpentMicros += g.SpentMicros
		}
		return *g, nil
	})
}

func set[T comparable](dst, v *T, changed *bool) {
	if v != nil && *dst != *v {
		*dst, *changed = *v, true
	}
}

// UpdateAttempt is for runner.Server.
func (s *Server) UpdateAttempt(_ context.Context, _, attemptID int64, in model.UpdateAttemptInput) (model.RunAttempt, error) {
	return call(s, "server.UpdateAttempt", in.Epoch, func() (model.RunAttempt, error) {
		p, err := s.attempt(attemptID)
		if err != nil {
			return model.RunAttempt{}, err
		}
		if parks := in.State != nil && *in.State == model.AttemptParked; parks != (in.ParkReason != nil) {
			return *p, errors.New("a parked attempt needs a reason, and no other has one")
		}
		a, was, changed := *p, *p, false
		set(&a.State, in.State, &changed)
		set(&a.ParkReason, in.ParkReason, &changed)
		set(&a.HeadSHA, in.HeadSHA, &changed)
		set(&a.PRNumber, in.PRNumber, &changed)
		set(&a.MergeSHA, in.MergeSHA, &changed)
		set(&a.Reruns, in.Reruns, &changed)
		setNeeds(&a, was, in, &changed)
		if in.State != nil && *in.State == model.AttemptMerging && s.refuses(a) {
			return was, errConflict
		}
		if was.EndedAt != nil && changed {
			return a, errConflict
		}
		set(&a.Note, in.Note, &changed)
		set(&a.SavedAt, in.SavedAt, &changed)
		if !changed {
			return a, nil
		}
		final := a.State == model.AttemptLanded || a.State == model.AttemptParked
		if a.State != was.State {
			switch {
			case was.State == model.AttemptMerged && !final,
				a.State == model.AttemptMerging && a.Earlier != nil && a.Earlier.Review != "" && a.Earlier.PRNumber == a.PRNumber,
				a.State == model.AttemptMerging && (s.noStart() != "" || !s.run.Limits.MayMerge || a.LeaseLost || a.MergeOrder != nil && len(a.MergeOrder.WaitsFor) > 0),
				final && openAgent(&a) != nil:
				return a, errConflict
			}
		}
		a.UpdatedAt = s.Clock.Now()
		if final && a.EndedAt == nil {
			a.EndedAt = &a.UpdatedAt
			s.ended(a)
		}
		*p = a
		s.gates()
		a = *p
		return a, nil
	})
}

// EndRun is for runner.Server.
func (s *Server) EndRun(_ context.Context, _ int64, in model.EndRunInput) (model.Run, error) {
	return call(s, "server.EndRun", in.Epoch, func() (model.Run, error) {
		switch {
		case s.run.State != model.RunEnded:
			s.end(in.Reason, in.Note)
		case in.Note == "" || strings.Contains(s.run.EndNote, in.Note):
		case s.OldServer || s.Clock.Now().Sub(*s.run.EndedAt) > time.Hour:
			return s.run, errConflict
		default:
			s.run.EndNote = strings.TrimSpace(s.run.EndNote + " " + in.Note)
		}
		return s.run, nil
	})
}
