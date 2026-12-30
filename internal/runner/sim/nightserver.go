package sim

import (
	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/runner"
)

// server is the run's API as one runner process reaches it: the real client
// and handlers, over the world's network, as the person who started the run.
func (n *night) server(proc *process) runner.Server {
	c := cli.NewClientWithTransport(cli.Config{ServerURL: "http://worklode.sim", Token: n.b.personToken}, &link{b: n.b, proc: proc})
	if n.mutant == NoFencing {
		return newUnfenced(c, n)
	}
	return c
}
