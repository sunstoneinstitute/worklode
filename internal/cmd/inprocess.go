package cmd

import (
	"context"
	"io"

	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/cli"
)

// inProcess is what a caller running the command tree in its own process,
// such as the MCP lode tool (WL-REQ-1862), hands every command of one run.
type inProcess struct {
	client  *cli.Client
	project string
	key     string
}

type inProcessKey struct{}

// WithClient returns a context under which a lode command run calls the
// server through c and acts in project, its current project, whose task-id
// key is key ("WL"). None of them comes from a config file, environment
// variable or keychain. An empty project means no current project: the run
// does not fall back to a git remote.
//
// The run is also not a terminal: the pager stays off and no command prompts
// on standard input. Colour and terminal-width detection follow the command's
// output writer, which is never a terminal when it is a buffer.
func WithClient(ctx context.Context, c *cli.Client, project, key string) context.Context {
	return context.WithValue(ctx, inProcessKey{}, inProcess{client: c, project: project, key: key})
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
	return cli.Config{ServerURL: in.client.ServerURL(), CurrentProject: in.project, ProjectKey: in.key}
}

// notTerminal reports whether cmd runs under WithClient, so it must never
// page its output or prompt for an answer.
func notTerminal(cmd *cobra.Command) bool {
	_, ok := inProcessFrom(cmd)
	return ok
}

// RunRemote runs one lode command line for a caller on another machine, the
// MCP lode tool's caller (WL-REQ-1862), under WithClient(ctx, c, project,
// key). It builds its own tree, so no flag value carries from one run to the
// next and concurrent runs share nothing. stdin is the command's standard
// input.
//
// A command that needs the caller's machine, or a flag naming a path on it,
// does not run: the error is a *cli.RemoteError. Every error is reported on
// stderr as the lode binary reports it, and code and class are its WL-REQ-1965
// exit code and failure class. Success is code 0, class "ok".
func RunRemote(ctx context.Context, c *cli.Client, project, key string, args []string, stdin io.Reader, stdout, stderr io.Writer) (code int, class string, err error) {
	root := remoteRoot()
	root.PersistentPreRunE = gateRemote
	if args == nil {
		args = []string{} // cobra reads os.Args when the args are nil
	}
	root.SetArgs(args)
	root.SetIn(stdin)
	stdout, stderr = cli.Printable(stdout), cli.Printable(stderr)
	root.SetOut(stdout)
	root.SetErr(stderr)
	ran := false
	markRun(root, &ran)
	cmd, err := root.ExecuteContextC(WithClient(ctx, c, project, key))
	if err == nil {
		return 0, "ok", nil
	}
	class, code = report(cmd, args, err, ran, stderr)
	return code, class, err
}

// CommandPath is the path below lode of the command args name, such as
// "task gap", or "unknown" when they name none. Paths come from the tree, so
// the MCP lode tool's metric label stays bounded (WL-REQ-1865).
func CommandPath(args []string) string {
	root := remoteRoot()
	c, _, err := root.Find(args)
	if err != nil || c == root {
		return "unknown"
	}
	return commandPath(c)
}

// remoteRoot is the tree with cobra's help command built and marked remote:
// it prints from the tree, as --help does.
func remoteRoot() *cobra.Command {
	root := newRootCmd()
	root.InitDefaultHelpCmd()
	if h, _, err := root.Find([]string{"help"}); err == nil && h != root {
		h.Annotations = remote()
	}
	return root
}
