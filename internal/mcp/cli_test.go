package mcp_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// cliCount reads worklode_mcp_cli_commands_total for command and outcome.
func (f *fixture) cliCount(t *testing.T, command, outcome string) float64 {
	t.Helper()
	mfs, err := f.reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() != "worklode_mcp_cli_commands_total" {
			continue
		}
		for _, m := range mf.GetMetric() {
			labels := map[string]string{}
			for _, l := range m.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}
			if labels["command"] == command && labels["outcome"] == outcome {
				return m.GetCounter().GetValue()
			}
		}
	}
	return 0
}

func lode(t *testing.T, cs *sdk.ClientSession, project, stdin string, args ...string) *sdk.CallToolResult {
	t.Helper()
	in := map[string]any{"args": args}
	if project != "" {
		in["project"] = project
	}
	if stdin != "" {
		in["stdin"] = stdin
	}
	return call(t, cs, "lode", in)
}

func TestLodeTool(t *testing.T) {
	f := newFixture(t)
	cs := f.connect(t, f.alice, oldProtocol, nil)
	h := handleOf(t, call(t, cs, "project_use", map[string]any{"project": "WL", "confirmed": true}))

	// args and stdin: the body comes from stdin, the project from the handle.
	res := lode(t, cs, h, "Body from stdin.", "task", "add", "--title", "From the CLI", "--body-file", "-", "--json")
	if res.IsError || len(res.Content) != 3 || text(res, 2) != "exit code 0" {
		t.Fatalf("task add = %+v", res.Content)
	}
	var task struct{ ID, Project, Body string }
	if err := json.Unmarshal([]byte(text(res, 0)), &task); err != nil {
		t.Fatalf("task add stdout %q: %v", text(res, 0), err)
	}
	if task.Project != "worklode" || strings.TrimSpace(task.Body) != "Body from stdin." {
		t.Fatalf("task = %+v", task)
	}

	// A full ref needs no handle; a bare number expands through the handle.
	if res = lode(t, cs, "", "", "show", task.ID); res.IsError || !strings.Contains(text(res, 0), "From the CLI") {
		t.Fatalf("show %s = %+v", task.ID, res.Content)
	}
	if res = lode(t, cs, h, "", "task", "show", strings.TrimPrefix(task.ID, "WL-")); res.IsError || !strings.Contains(text(res, 0), "From the CLI") {
		t.Fatalf("task show <number> = %+v", res.Content)
	}

	// --help prints as in a terminal.
	if res = lode(t, cs, "", "", "task", "gap", "--help"); res.IsError || !strings.Contains(text(res, 0), "Usage:") {
		t.Fatalf("task gap --help = %+v", res.Content)
	}

	// A local command is refused, a path flag is invalid; neither runs.
	if res = lode(t, cs, h, "", "work", "next"); !res.IsError || !strings.Contains(text(res, 1), "lode work next needs the lode binary on the caller's machine") {
		t.Fatalf("work next = %+v", res.Content)
	}
	if res = lode(t, cs, h, "", "task", "add", "--title", "t", "--body-file", "/etc/passwd"); !res.IsError || !strings.Contains(text(res, 1), "--body-file names a file") {
		t.Fatalf("--body-file /etc/passwd = %+v", res.Content)
	}

	// A non-zero exit is an error result carrying stdout, stderr and the code.
	res = lode(t, cs, "", "", "show", "WL-99999")
	if !res.IsError || len(res.Content) != 3 || text(res, 2) != "exit code 5 (not_found)" || text(res, 1) == "" {
		t.Fatalf("show WL-99999 = %+v", res.Content)
	}

	// The project rules (WL-REQ-1828).
	assertConfirm(t, lode(t, cs, h, "", "task", "list", "--project", "rollout"), "RO")
	assertConfirm(t, lode(t, cs, "WL", "", "task", "list"), "WL")
	assertConfirm(t, lode(t, cs, "", "", "task", "show", "1"), "")

	for _, c := range []struct {
		command, outcome string
		want             float64
	}{
		{"task add", "ok", 1}, {"show", "ok", 1}, {"task show", "ok", 1}, {"task gap", "ok", 1},
		{"work next", "refused", 1}, {"task add", "invalid", 1}, {"show", "not_found", 1},
		{"task list", "confirm_project", 2}, {"task show", "project_required", 1},
	} {
		if got := f.cliCount(t, c.command, c.outcome); got != c.want {
			t.Errorf("worklode_mcp_cli_commands_total{command=%q,outcome=%q} = %v, want %v", c.command, c.outcome, got, c.want)
		}
	}
	if got := f.count(t, "lode", "refused"); got != 1 {
		t.Errorf("worklode_mcp_tool_calls_total{tool=lode,outcome=refused} = %v, want 1", got)
	}
}

// TestLodeToolConcurrent runs lode calls at once, each with its own stdin, and
// checks each result carries only its own input (run under -race).
func TestLodeToolConcurrent(t *testing.T) {
	f := newFixture(t)
	cs := f.connect(t, f.alice, oldProtocol, nil)
	h := handleOf(t, call(t, cs, "project_use", map[string]any{"project": "WL", "confirmed": true}))
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			body := fmt.Sprintf("concurrent body %d", i)
			res, err := cs.CallTool(t.Context(), &sdk.CallToolParams{Name: "lode", Arguments: map[string]any{
				"project": h, "stdin": body, "args": []string{"task", "add", "--title", body, "--body-file", "-", "--json"},
			}})
			if err != nil || res.IsError {
				t.Errorf("call %d: %v %+v", i, err, res)
				return
			}
			var task struct{ Title, Body string }
			if err := json.Unmarshal([]byte(text(res, 0)), &task); err != nil || task.Title != body || strings.TrimSpace(task.Body) != body {
				t.Errorf("call %d got %+v (%v)", i, task, err)
			}
		}()
	}
	wg.Wait()
}
