package plan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// tool is one thing an agent can do in its sandbox. docker/worker/tools.py does
// it; the text here is what the agent knows of it.
type tool struct{ name, says, schema string }

var agentTools = []tool{
	{"run", "Run a command with bash in the task's worktree. Each command starts in a new shell. It ends after timeout_seconds (900 unless you say otherwise, 3600 at most). Set background for a server or a long command, and look at it with the tool output.",
		`"command":{"type":"string"},"timeout_seconds":{"type":"integer"},"background":{"type":"boolean"}|command`},
	{"output", "Show what a command in the background has printed since you last looked, and whether it still runs. command is the number that run gave you.",
		`"command":{"type":"integer"},"wait_seconds":{"type":"integer","description":"wait up to this long for it to end"},"stop":{"type":"boolean","description":"end it"}|command`},
	{"read", "Read a text file, with line numbers.",
		`"path":{"type":"string"},"offset":{"type":"integer","description":"the first line"},"limit":{"type":"integer","description":"how many lines, 2000 at most"}|path`},
	{"write", "Write a whole file. It replaces the one that is there.",
		`"path":{"type":"string"},"content":{"type":"string"}|path,content`},
	{"edit", "Replace text in a file. old must match exactly, without line numbers, and be there once, unless all is set.",
		`"path":{"type":"string"},"old":{"type":"string"},"new":{"type":"string"},"all":{"type":"boolean"}|path,old,new`},
	{"search", "Search the contents of files with a regular expression. Files that git ignores are left out.",
		`"pattern":{"type":"string"},"path":{"type":"string","description":"a file or directory"},"glob":{"type":"string","description":"only files like *.go or web/**/*.ts"},"ignore_case":{"type":"boolean"},"files_only":{"type":"boolean"},"context":{"type":"integer","description":"lines around each hit"},"limit":{"type":"integer"}|pattern`},
	{"find", "Find files by their name or path, like *.go or web/**/*.ts. Files that git ignores are left out.",
		`"pattern":{"type":"string"},"path":{"type":"string","description":"a directory"}|pattern`},
}

func (t tool) input() json.RawMessage {
	props, required, _ := strings.Cut(t.schema, "|")
	names, _ := json.Marshal(strings.Split(required, ","))
	return json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{` + props + `},"required":` + string(names) + `}`)
}

// toolNames are the tools as the program names them.
func toolNames() []string {
	var names []string
	for _, t := range agentTools {
		names = append(names, "mcp__"+serverName+"__"+t.name)
	}
	return names
}

const (
	// maxAnswer is how much of a sandbox's answer is read. tools.py never sends
	// as much, and what does not is not tools.py.
	maxAnswer = 1 << 20
	// maxShown is how much of it the agent gets, in characters.
	maxShown = 60_000
	// toolWithin is longer than any command may run.
	toolWithin = 65 * time.Minute
)

// Serve offers the agent's tools as an MCP server on in and out until in ends.
// Each call starts argv, the command of a launcher that reaches the sandbox. The
// server itself reads no file and knows no login.
func Serve(ctx context.Context, argv, env []string, in io.ReadCloser, out io.WriteCloser) error {
	if len(argv) == 0 {
		return errors.New("the command that reaches the sandbox is missing")
	}
	s := mcp.NewServer(&mcp.Implementation{Name: serverName, Version: "1"}, nil)
	for _, t := range agentTools {
		s.AddTool(&mcp.Tool{Name: t.name, Description: t.says, InputSchema: t.input()}, func(ctx context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			ctx, cancel := context.WithTimeout(ctx, toolWithin)
			defer cancel()
			request, err := json.Marshal(map[string]any{"tool": t.name, "input": r.Params.Arguments})
			if err != nil {
				return nil, err
			}
			answer, err := callTools(ctx, argv, env, request)
			if err != nil {
				answer = toolAnswer{Error: "The sandbox did not answer: " + err.Error()}
			}
			text := answer.Text
			if answer.Error != "" {
				text = answer.Error
			}
			return &mcp.CallToolResult{IsError: answer.Error != "", Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
		})
	}
	return s.Run(ctx, &mcp.IOTransport{Reader: in, Writer: out})
}

type toolAnswer struct {
	Text  string `json:"text"`
	Error string `json:"error"`
}

// callTools hands a request to a sandbox. Whatever comes back was made by an
// agent's machine: it is read as one JSON object of a limited size, and only
// its text is used. A longer one ends the call.
func callTools(given context.Context, argv, env []string, request []byte) (toolAnswer, error) {
	ctx, giveUp := context.WithCancel(given)
	defer giveUp()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // the launcher's own command
	cmd.Env = env
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return toolAnswer{}, err
	}
	// The end of its input is how a call is given up: then the command that runs
	// in the sandbox ends too.
	cmd.Cancel, cmd.WaitDelay = stdin.Close, 10*time.Second
	out, said := limited{max: maxAnswer, full: giveUp}, limited{max: maxAnswer, full: giveUp}
	cmd.Stdout, cmd.Stderr = &out, &said
	if err := cmd.Start(); err != nil {
		return toolAnswer{}, err
	}
	_, werr := stdin.Write(append(request, '\n'))
	err = cmd.Wait()
	stdin.Close()
	if given.Err() != nil {
		return toolAnswer{}, given.Err()
	}
	if out.over || said.over {
		return toolAnswer{}, fmt.Errorf("its answer is longer than %d bytes", maxAnswer)
	}
	var a *toolAnswer
	if jerr := json.Unmarshal(bytes.TrimSpace(out.b), &a); jerr != nil || a == nil {
		if err = errors.Join(err, werr); err == nil {
			err = errors.New("its answer cannot be read")
		}
		if s := clip(string(said.b[max(0, len(said.b)-4000):])); s != "" {
			err = fmt.Errorf("%w: %s", err, s)
		}
		return toolAnswer{}, err
	}
	a.Text, a.Error = shown(a.Text), shown(a.Error)
	return *a, nil
}

// shown is what an agent sees of an answer.
func shown(s string) string {
	s = printable(s)
	if utf8.RuneCountInString(s) > maxShown {
		return string([]rune(s)[:maxShown]) + "\n[The rest is left out.]"
	}
	return s
}

// limited keeps what is written to it, up to max bytes. With more it takes
// nothing at all any more, and calls full.
type limited struct {
	b    []byte
	max  int
	full func()
	over bool
}

func (l *limited) Write(b []byte) (int, error) {
	if l.over || len(l.b)+len(b) > l.max {
		l.over = true
		l.full()
		return 0, errTooLong // the other side finds its output closed
	}
	l.b = append(l.b, b...)
	return len(b), nil
}

var errTooLong = errors.New("too long")
