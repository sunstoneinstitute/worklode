package reviewer

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// A ChatGPT plan includes OpenAI's models through Codex, as a Claude plan does
// through Claude Code. Codex is made for working in a repository: it has a shell
// that can read the whole disk, and it follows the instructions it finds in the
// tree. Here the tree is written by the change's author. So Codex runs in an empty
// directory without its shell, and reads the tree through the same file tools that
// an API model gets.

// codexPrefix before a model of apiModels runs it through Codex.
const codexPrefix = "codex:"

// TreeFlag of `lode review serve` is the directory that ServeTree reads.
const TreeFlag = "tree-tools"

// codexOff are the features of Codex that could reach past the file tools, or that
// bring in something the reviewer did not ask for.
var codexOff = []string{"shell_tool", "unified_exec", "shell_snapshot", "view_image", "image_generation",
	"apps", "plugins", "remote_plugin", "hooks", "memories", "multi_agent", "goals", "tool_suggest", "sleep_tool",
	"browser_use", "browser_use_external", "computer_use", "in_app_browser",
	"skill_mcp_dependency_install", "workspace_dependencies"}

// codexArgs is the command line that keeps Codex to its task. home is the
// directory of its instructions and its answer's schema.
func codexArgs(model string, o Options, home string, treeTools []string) ([]string, error) {
	args := []string{"exec", "--json", "--ephemeral", "--skip-git-repo-check",
		"--ignore-user-config", "--ignore-rules", "--no-subagents", "--no-read-memories",
		"--web-search", "disabled", "--sandbox", "read-only",
		"--model", model, "--effort", o.Effort,
		"--output-schema", filepath.Join(home, "schema.json")}
	for _, f := range codexOff {
		args = append(args, "--disable", f)
	}
	for _, kv := range []struct {
		key   string
		value any
	}{
		{"model_instructions_file", filepath.Join(home, "system.md")},
		{"project_doc_max_bytes", 0},
		{"approval_policy", "never"},
		{"analytics.enabled", false},
		{"mcp_servers.tree.command", treeTools[0]},
		{"mcp_servers.tree.args", treeTools[1:]},
		{"mcp_servers.tree.required", true},
		{"mcp_servers.tree.default_tools_approval_mode", "approve"},
	} {
		// JSON's strings, numbers and lists of strings are TOML too.
		v, err := json.Marshal(kv.value)
		if err != nil {
			return nil, err
		}
		args = append(args, "--config", kv.key+"="+string(v))
	}
	return append(args, "-"), nil
}

// runCodex is runAgent for a model that Codex runs.
func runCodex(ctx context.Context, model string, o Options, dir, system, prompt, schema string) (ans answer, err error) {
	m, ok := apiModels[model]
	if !ok {
		return answer{}, fmt.Errorf("the price of %q is not known, so its use cannot be counted", model)
	}
	var want schemaNode
	if err := json.Unmarshal([]byte(schema), &want); err != nil {
		return answer{}, fmt.Errorf("read the answer schema: %w", err)
	}
	strict, err := strictSchema([]byte(schema))
	if err != nil {
		return answer{}, err
	}
	home, err := os.MkdirTemp("", "lode-codex-")
	if err != nil {
		return answer{}, err
	}
	defer os.RemoveAll(home)
	empty := filepath.Join(home, "empty")
	if err := errors.Join(os.Mkdir(empty, 0o700), os.WriteFile(filepath.Join(home, "system.md"), []byte(system), 0o600),
		os.WriteFile(filepath.Join(home, "schema.json"), strict, 0o600)); err != nil {
		return answer{}, err
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return answer{}, err
	}
	serve := slices.Clone(o.TreeTools)
	if len(serve) == 0 {
		self, err := os.Executable()
		if err != nil {
			return answer{}, err
		}
		serve = []string{self, "review", "serve", "--" + TreeFlag}
	}
	args, err := codexArgs(model, o, home, append(serve, dir))
	if err != nil {
		return answer{}, err
	}
	cmd := exec.CommandContext(ctx, o.CodexBin, args...)
	cmd.Dir, cmd.Env = empty, agentEnv(os.Environ(), "CODEX_")
	cmd.Stdin = strings.NewReader("The repository is not in your working directory. Read it with the tools of the server `tree`, with paths from the repository's root.\n\n" + prompt)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	runErr := cmd.Run()
	if cmd.Process == nil {
		return answer{}, fmt.Errorf("start Codex: %w", runErr)
	}
	ans.cost = unknownCost
	last, u, failed := readCodex(out.Bytes())
	if u != (usage{}) {
		// Codex sums up the whole run, so a request above longFrom is not seen. It
		// shortens the conversation before one gets that long.
		m.longFrom = 0
		ans.cost = m.cost(u)
	}
	switch {
	case ctx.Err() != nil:
		return ans, fmt.Errorf("the reviewer agent did not finish: %w", ctx.Err())
	case failed != "":
		if u == (usage{}) {
			ans.cost = 0 // refused before it began, such as by a used-up plan
		}
		return ans, fmt.Errorf("the reviewer agent failed: %s", tail(failed))
	case runErr != nil:
		return ans, fmt.Errorf("the reviewer agent failed: %w: %s", runErr, tail(errOut.String()))
	}
	if err := want.check("", []byte(last)); err != nil {
		return ans, fmt.Errorf("the reviewer agent gave no usable answer: %w", err)
	}
	ans.output = json.RawMessage(last)
	return ans, nil
}

// readCodex reads the events of `codex exec --json`: the last message, what the
// run used, and why it failed, if it did.
func readCodex(events []byte) (last string, u usage, failed string) {
	lines := bufio.NewScanner(bytes.NewReader(events))
	lines.Buffer(nil, len(events)+1)
	for lines.Scan() {
		var e struct {
			Type    string `json:"type"`
			Message string `json:"message"`
			Error   struct {
				Message string `json:"message"`
			} `json:"error"`
			Item struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"item"`
			Usage struct {
				Input  int `json:"input_tokens"`
				Cached int `json:"cached_input_tokens"`
				Write  int `json:"cache_write_input_tokens"`
				Output int `json:"output_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(lines.Bytes(), &e) != nil {
			continue
		}
		switch e.Type {
		case "item.completed":
			if e.Item.Type == "agent_message" {
				last = e.Item.Text
			}
		case "turn.completed":
			u.input, u.cached = u.input+e.Usage.Input, u.cached+e.Usage.Cached
			u.cacheWrite, u.output = u.cacheWrite+e.Usage.Write, u.output+e.Usage.Output
			failed = "" // an error before it was only a lost connection
		case "turn.failed":
			failed = e.Error.Message
		case "error":
			failed = e.Message
		}
	}
	return last, u, failed
}

// strictSchema is schema as OpenAI takes it for an answer: every field is required
// and no other is allowed.
func strictSchema(schema []byte) ([]byte, error) {
	var v any
	if err := json.Unmarshal(schema, &v); err != nil {
		return nil, fmt.Errorf("read the answer schema: %w", err)
	}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			if props, ok := v["properties"].(map[string]any); ok && v["type"] == "object" {
				names := make([]string, 0, len(props))
				for name := range props {
					names = append(names, name)
				}
				slices.Sort(names)
				v["required"], v["additionalProperties"] = names, false
			}
			for _, sub := range v {
				walk(sub)
			}
		case []any:
			for _, sub := range v {
				walk(sub)
			}
		}
	}
	walk(v)
	return json.Marshal(v)
}

// ServeTree offers the file tools for dir over the Model Context Protocol, on
// standard input and output. Codex starts it.
func ServeTree(ctx context.Context, dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open the tree: %w", err)
	}
	defer root.Close()
	return treeServer(root).Run(ctx, &mcp.StdioTransport{})
}

func treeServer(root *os.Root) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "tree", Version: "1"}, nil)
	closed := false
	for _, t := range treeTools {
		s.AddTool(&mcp.Tool{Name: t.Name, Description: t.Description, InputSchema: t.Parameters,
			Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &closed}},
			func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				text := callTreeTool(root, t.Name, req.Params.Arguments)
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}, nil
			})
	}
	return s
}
