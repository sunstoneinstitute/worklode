package mcp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sunstoneinstitute/worklode/internal/cli"
)

// LodeCLI is the lode command tree the lode tool runs: internal/cmd's
// RunRemote and CommandPath. Run returns the WL-REQ-1965 exit code and class. lode-server passes it in. This package cannot
// import internal/cmd, because internal/cmd's tests import internal/api, which
// imports this package.
type LodeCLI struct {
	Run         func(ctx context.Context, c *cli.Client, project, key string, args []string, stdin io.Reader, stdout, stderr io.Writer) (code int, class string, err error)
	CommandPath func(args []string) string
}

type lodeArgs struct {
	Args    []string `json:"args"`
	Stdin   string   `json:"stdin"`
	Project string   `json:"project"`
}

// addCLITools adds the lode tool when Config.Lode is set.
func (s *server) addCLITools() {
	if s.cfg.Lode.Run == nil {
		return
	}
	s.addTool("lode", "Run one lode CLI command on the server and return what it printed: standard output, then standard error, then the exit code and its failure class, e.g. `exit code 3 (unauthenticated)`. "+
		"args is the command line after `lode`, one item per shell word, e.g. [\"task\", \"show\", \"WL-12\"]. "+
		"Pass --help to read a command's flags, and --json for structured output. "+
		"A file flag (--file, --body-file, --map) reads stdin when given \"-\"; any other path answers invalid. "+
		"A command that needs your own machine, such as install or work next, answers refused.",
		`{"type":"object","properties":{`+
			`"args":{"type":"array","items":{"type":"string"},"description":"The command line after lode, one item per shell word."},`+
			`"stdin":{"type":"string","description":"Text the command reads as standard input."},`+
			projectProp+`},"required":["args"]}`,
		s.lode)
}

// lode is the lode tool (WL-REQ-1862): it runs one command of the lode
// binary's tree in process, through the caller's in-process client
// (WL-RULE-1823), in the project of the call's handle.
func (s *server) lode(ctx context.Context, c *cli.Client, req *mcp.CallToolRequest) (res *mcp.CallToolResult, err error) {
	command := "unknown"
	defer func() { s.cfg.Metrics.cliCommand(command, outcomeOf(err)) }()
	a, err := argsOf[lodeArgs](req)
	if err != nil {
		return nil, err
	}
	command = s.cfg.Lode.CommandPath(a.Args)

	var project, key string
	if a.Project != "" {
		if key, err = s.requireProject(ctx, c, a.Project, ""); err != nil {
			return nil, err
		}
		ps, err := listProjects(ctx, c)
		if err != nil {
			return nil, err
		}
		p, _ := exactProject(key, ps)
		project = p.ID
	}

	var out, errOut bytes.Buffer
	code, class, runErr := s.cfg.Lode.Run(ctx, c, project, key, a.Args, strings.NewReader(a.Stdin), &out, &errOut)
	var re *cli.RemoteError
	switch {
	case runErr == nil:
		return cliResult(out.String(), errOut.String(), code, class), nil
	case errors.As(runErr, &re) && re.Kind == cli.RemoteRefused:
		return nil, &toolError{outcome: outcomeRefused, msg: re.Msg, res: cliResult(out.String(), errOut.String(), code, class)}
	case errors.As(runErr, &re) && re.Kind == cli.RemoteInvalid:
		return nil, &toolError{outcome: outcomeInvalid, msg: re.Msg, res: cliResult(out.String(), errOut.String(), code, class)}
	case errors.As(runErr, &re) && re.Kind == cli.RemoteOtherProject:
		ps, err := listProjects(ctx, c)
		if err != nil {
			return nil, err
		}
		return nil, confirmError(outcomeConfirmProject,
			fmt.Sprintf("The project %s is not confirmed for this conversation.", re.Project), matchProjects(re.Project, ps))
	case errors.Is(runErr, cli.ErrNoProject):
		ps, err := listProjects(ctx, c)
		if err != nil {
			return nil, err
		}
		return nil, confirmError(outcomeProjectRequired,
			"This command needs a Worklode project confirmed with project_use first.", projectCandidates(ps))
	}
	outcome := outcomeError
	var ce *cli.ClientError
	if errors.As(runErr, &ce) {
		outcome = statusOutcome(ce.Status)
	}
	return nil, &toolError{outcome: outcome, msg: runErr.Error(), res: cliResult(out.String(), errOut.String(), code, class)}
}

// cliResult is the lode tool's result: standard output, standard error, then
// the exit code, each in its own block (WL-REQ-1862). A failure's last block
// names its WL-REQ-1965 class, and structuredContent carries both.
func cliResult(stdout, stderr string, code int, class string) *mcp.CallToolResult {
	last := fmt.Sprintf("exit code %d", code)
	if code != 0 {
		last += " (" + class + ")"
	}
	return &mcp.CallToolResult{
		Content: []mcp.Content{
			&mcp.TextContent{Text: stdout},
			&mcp.TextContent{Text: stderr},
			&mcp.TextContent{Text: last},
		},
		StructuredContent: map[string]any{"exit_code": code, "class": class},
	}
}
