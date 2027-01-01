package reviewer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/secrets"
)

// answer is the agent's structured output and what it cost.
type answer struct {
	output json.RawMessage
	cost   float64
}

// agentArgs is the command line that keeps the agent to its task. The tree it
// reads comes from the change under review, so nothing in the tree may
// configure it: no settings files, no hooks, no MCP servers, no commands. It
// has file-reading tools only, and in print mode a read outside the tree needs
// a permission nobody is there to give.
func agentArgs(o Options, system, schema string) []string {
	return []string{"-p",
		"--model", o.Model,
		"--effort", o.Effort,
		"--tools", "Read,Grep,Glob",
		"--setting-sources", "",
		"--strict-mcp-config",
		"--disable-slash-commands",
		"--no-session-persistence",
		"--permission-mode", "default",
		"--output-format", "json",
		"--json-schema", schema,
		"--system-prompt", system,
	}
}

// agentEnv drops every credential but the agent's own, whose names start with one
// of own.
func agentEnv(environ []string, own ...string) []string {
	var out []string
	for _, kv := range environ {
		name, _, _ := strings.Cut(kv, "=")
		if slices.ContainsFunc(own, func(p string) bool { return strings.HasPrefix(name, p) }) || !secrets.CredentialShaped(name) {
			out = append(out, kv)
		}
	}
	return out
}

// unknownCost is what an agent that died without naming its cost counts as, in
// dollars. It is above what one usually takes, so that one that keeps dying
// still reaches a spending limit.
const unknownCost = 2

// runAgent runs one agent turn in dir and returns its structured answer.
func runAgent(ctx context.Context, o Options, dir, system, prompt, schema string) (ans answer, err error) {
	ans.cost = unknownCost
	defer func() {
		if o.Spent != nil {
			o.Spent(ans.cost)
		}
	}()
	if name, ok := strings.CutPrefix(o.Model, codexPrefix); ok {
		return runCodex(ctx, name, o, dir, system, prompt, schema)
	}
	if m, ok := apiModels[o.Model]; ok {
		return runAPI(ctx, m, o, dir, system, prompt, schema)
	}
	cmd := exec.CommandContext(ctx, o.Bin, agentArgs(o, system, schema)...)
	cmd.Dir, cmd.Env = dir, agentEnv(os.Environ(), "ANTHROPIC_", "CLAUDE")
	cmd.Stdin = strings.NewReader(prompt)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	runErr := cmd.Run()
	if cmd.Process == nil {
		ans.cost = 0
		return ans, fmt.Errorf("start the reviewer agent: %w", runErr)
	}
	if err := ctx.Err(); err != nil {
		return ans, fmt.Errorf("the reviewer agent did not finish: %w", err)
	}
	var res struct {
		IsError bool            `json:"is_error"`
		Result  string          `json:"result"`
		Output  json.RawMessage `json:"structured_output"`
		Cost    float64         `json:"total_cost_usd"`
	}
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		return ans, fmt.Errorf("the reviewer agent gave no answer: %w: %s", errors.Join(runErr, err), tail(errOut.String()+out.String()))
	}
	if res.IsError || runErr != nil || len(res.Output) == 0 || string(res.Output) == "null" {
		return answer{cost: res.Cost}, fmt.Errorf("the reviewer agent failed: %s", tail(res.Result+errOut.String()))
	}
	return answer{output: res.Output, cost: res.Cost}, nil
}

// tail is the end of s, for an error message.
func tail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 400 {
		s = "..." + s[len(s)-400:]
	}
	return s
}
