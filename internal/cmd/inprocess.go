package cmd

import (
	"context"

	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/cli"
)

// inProcess is what a caller running the command tree in its own process,
// such as the MCP lode tool (WL-REQ-1862), hands every command of one run.
type inProcess struct {
	client  *cli.Client
	project string
}

type inProcessKey struct{}

// WithClient returns a context under which a lode command run calls the
// server through c and acts in project, its current project. Neither comes
// from a config file, environment variable or keychain. An empty project
// means no current project: the run does not fall back to a git remote.
//
// The run is also not a terminal: the pager stays off and no command prompts
// on standard input. Colour and terminal-width detection follow the command's
// output writer, which is never a terminal when it is a buffer.
func WithClient(ctx context.Context, c *cli.Client, project string) context.Context {
	return context.WithValue(ctx, inProcessKey{}, inProcess{client: c, project: project})
}

// inProcessFrom returns the values WithClient put in cmd's context.
func inProcessFrom(cmd *cobra.Command) (inProcess, bool) {
	if cmd == nil {
		return inProcess{}, false
	}
	return inProcessFromContext(cmd.Context())
}

func inProcessFromContext(ctx context.Context) (inProcess, bool) {
	if ctx == nil {
		return inProcess{}, false
	}
	in, ok := ctx.Value(inProcessKey{}).(inProcess)
	return in, ok
}

// config is the client config an injected run's commands read.
func (in inProcess) config() cli.Config {
	return cli.Config{ServerURL: in.client.ServerURL(), CurrentProject: in.project}
}

// notTerminal reports whether cmd runs under WithClient, so it must never
// page its output or prompt for an answer.
func notTerminal(cmd *cobra.Command) bool {
	_, ok := inProcessFrom(cmd)
	return ok
}
