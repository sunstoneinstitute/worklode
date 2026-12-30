package sim

import (
	"context"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// unfenced is the server of the NoFencing mutant: it lets every runner in at
// once and takes a call under any epoch, and it lets a runner pay for an agent
// on a task where another runner's is still open. Each runner goes on
// believing the epoch it was given, and takes the other's agents for over.
//
// Letting a second runner in is not enough to have a task held twice: it finds
// the first one's agents, takes them for lost, and gives their tasks up.
type unfenced struct {
	runner.Server
	n    *night
	mine *int64 // the epoch this runner was given
	paid map[int64]bool
}

func newUnfenced(s runner.Server, n *night) runner.Server {
	return unfenced{s, n, new(int64), map[int64]bool{}}
}

// now is the epoch that the server takes.
func (u unfenced) now(ctx context.Context) int64 {
	r, err := u.n.b.person.Run(ctx, u.n.run)
	if err != nil {
		return 0
	}
	return r.Epoch
}

// believe shows the runner its own epoch and agents.
func (u unfenced) believe(r model.Run, err error) (model.Run, error) {
	if *u.mine != 0 {
		r.Epoch = *u.mine
	}
	for i := range r.Attempts {
		for j := range r.Attempts[i].Agents {
			if g := &r.Attempts[i].Agents[j]; g.EndedAt == nil && !u.paid[g.ID] {
				g.EndedAt, g.Outcome = &g.StartedAt, model.AgentCrashed
			}
		}
	}
	return r, err
}

func (u unfenced) Run(ctx context.Context, id int64) (model.Run, error) {
	return u.believe(u.Server.Run(ctx, id))
}

func (u unfenced) RunnerBeat(ctx context.Context, id int64, in model.RunnerInput) (model.Run, error) {
	cur, err := u.Server.Run(ctx, id)
	if err != nil {
		return cur, err
	}
	if in.Epoch != 0 {
		in.Epoch = cur.Epoch
	}
	if cur.Runner != "" {
		in.Runner = cur.Runner // the server takes it for the same runner after a restart
	}
	r, err := u.Server.RunnerBeat(ctx, id, in)
	if err == nil && in.Epoch == 0 {
		*u.mine = r.Epoch
	}
	return u.believe(r, err)
}

func (u unfenced) NextAttempt(ctx context.Context, id int64, in model.NextAttemptInput) (model.NextAttemptResponse, error) {
	in.Epoch = u.now(ctx)
	next, err := u.Server.NextAttempt(ctx, id, in)
	if next.Agent != nil {
		u.paid[next.Agent.ID] = true
	}
	return next, err
}

func (u unfenced) StartAgent(ctx context.Context, id, attempt int64, in model.StartAgentInput) (model.StartAgentResponse, error) {
	in.Epoch = u.now(ctx)
	r, err := u.Server.Run(ctx, id)
	if err != nil {
		return model.StartAgentResponse{}, err
	}
	for _, a := range r.Attempts {
		for _, g := range a.Agents {
			if a.ID != attempt || g.EndedAt != nil || u.paid[g.ID] {
				continue
			}
			if _, err := u.Server.ReportAgent(ctx, id, g.ID, model.ReportAgentInput{Epoch: in.Epoch, SpentMicros: g.SpentMicros, Outcome: model.AgentKilled}); err != nil {
				return model.StartAgentResponse{}, err
			}
		}
	}
	started, err := u.Server.StartAgent(ctx, id, attempt, in)
	if started.Agent != nil {
		u.paid[started.Agent.ID] = true
	}
	return started, err
}

func (u unfenced) ReportAgent(ctx context.Context, id, agent int64, in model.ReportAgentInput) (model.RunAgent, error) {
	in.Epoch = u.now(ctx)
	return u.Server.ReportAgent(ctx, id, agent, in)
}

func (u unfenced) UpdateAttempt(ctx context.Context, id, attempt int64, in model.UpdateAttemptInput) (model.RunAttempt, error) {
	in.Epoch = u.now(ctx)
	return u.Server.UpdateAttempt(ctx, id, attempt, in)
}

func (u unfenced) EndRun(ctx context.Context, id int64, in model.EndRunInput) (model.Run, error) {
	if in.Epoch != 0 {
		in.Epoch = u.now(ctx)
	}
	return u.believe(u.Server.EndRun(ctx, id, in))
}
