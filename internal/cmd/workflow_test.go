package cmd

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
	"github.com/sunstoneinstitute/worklode/internal/workflow"
)

const coreJSON = `"draft", "ready", "in_progress", "merged", "completed", "abandoned"`

// workflowProject is a server with project proj and a function running lode
// against it that fails the test on an error.
func workflowProject(t *testing.T) (*store.Store, *cli.Client, func(stdin string, args ...string) string) {
	t.Helper()
	st, c := testServer(t, api.Config{}, nil)
	setupProject(t, c)
	return st, c, func(stdin string, args ...string) string {
		t.Helper()
		out, err := runLodeIn(t, strings.NewReader(stdin), args...)
		if err != nil {
			t.Fatalf("lode %v: %v\n%s", args, err, out)
		}
		return out
	}
}

func helpExamples(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, block := range regexp.MustCompile(`(?ms)^  \{$.*?^  \}$`).FindAllString(newProjectSetWorkflowCmd().Long, -1) {
		out = append(out, strings.ReplaceAll(block, "\n  ", "\n"))
	}
	if len(out) != 2 {
		t.Fatalf("the help shows %d complete files, want a research and an automation one", len(out))
	}
	return out
}

// TestWorkflowHelpExamples: whoever copies an example out of the help has a
// file the server takes without a warning, and the automations in it can fire.
func TestWorkflowHelpExamples(t *testing.T) {
	_, _, lode := workflowProject(t)
	automations := 0
	for _, example := range helpExamples(t) {
		var pw model.ProjectWorkflows
		if err := json.Unmarshal([]byte(example), &pw); err != nil {
			t.Fatalf("%v\n%s", err, example)
		}
		if err := workflow.Validate(pw); err != nil {
			t.Errorf("%v\n%s", err, example)
		}
		automations += len(pw.Automations)
		for _, w := range pw.Workflows {
			if !workflow.Resolve(&pw, pw.Default).Legal("in_progress", "in_review") {
				t.Errorf("an example has an in_review no task reaches: %+v", w)
			}
		}
		if out := lode(example, "project", "set", "workflow", "proj", "--file", "-"); strings.Contains(out, "warning:") {
			t.Errorf("the example draws a warning:\n%s", out)
		}
	}
	if automations == 0 {
		t.Error("no example has an automation")
	}
}

// TestWorkflowHelpNamesEveryStateAndStep: the help is enough to write a file.
func TestWorkflowHelpNamesEveryStateAndStep(t *testing.T) {
	help := newProjectSetWorkflowCmd().Long
	for _, e := range workflow.Entries(workflow.BuiltinWorkflow()) {
		if !strings.Contains(help, e[0]+" -> "+e[1]) {
			t.Errorf("the help does not name the step %s -> %s", e[0], e[1])
		}
	}
	if !strings.Contains(help, strings.Join(workflow.CoreStates, ", ")) {
		t.Error("the help does not list the states every workflow has")
	}
}

// TestProjectWorkflowRoundTrip: what the read prints as JSON is a file the
// write takes and that changes nothing, for a project that chose nothing, one
// that chose, and one whose answer carries a warning (WL-REQ-151).
func TestProjectWorkflowRoundTrip(t *testing.T) {
	st, c, lode := workflowProject(t)
	read := func() string { return lode("", "project", "workflow", "proj", "--json") }
	stored := func() *model.ProjectWorkflows {
		t.Helper()
		pw, err := st.ProjectWorkflows(context.Background(), "proj")
		if err != nil {
			t.Fatal(err)
		}
		return pw
	}
	check := func(name string) {
		t.Helper()
		before, was := read(), stored()
		if out := lode(before, "project", "set", "workflow", "proj", "--file", "-", "--dry-run"); !strings.Contains(out, "changes nothing") {
			t.Errorf("%s: a dry run of the read says\n%s", name, out)
		}
		lode(before, "project", "set", "workflow", "proj", "--file", "-")
		if after := read(); after != before {
			t.Errorf("%s: read %s, wrote it back and read %s", name, before, after)
		}
		if is := stored(); !reflect.DeepEqual(is, was) {
			t.Errorf("%s: stored %+v, then %+v", name, was, is)
		}
	}

	check("nothing chosen")
	if stored() != nil {
		t.Error("writing back the built-in workflow opted the project in")
	}
	for _, example := range helpExamples(t) {
		lode(example, "project", "set", "workflow", "proj", "--file", "-")
		check("an example")
	}
	if _, _, err := c.AddRepo(t.Context(), "proj", "acme/app", "deployed_prod"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(), `"warnings"`) {
		t.Fatalf("no warning about the repo's done_state: %s", read())
	}
	check("with a warning")
}

// TestWorkflowUndo: the two commands the help and the review task give take a
// project back to the version before a change, down to having chosen nothing.
func TestWorkflowUndo(t *testing.T) {
	st, _, lode := workflowProject(t)
	lode(helpExamples(t)[0], "project", "set", "workflow", "proj", "--file", "-")
	first := lode("", "project", "workflow", "proj", "--json")
	lode(helpExamples(t)[1], "project", "set", "workflow", "proj", "--file", "-")
	var events []string
	rows, err := st.DBForTests().Query(`SELECT id::text FROM events WHERE type = $1 ORDER BY id`, store.TypeProjectWorkflowsSet)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		events = append(events, id)
	}
	undo := func(event string) {
		before := lode("", "project", "workflow", "proj", "--before", event, "--json")
		lode(before, "project", "set", "workflow", "proj", "--file", "-")
	}
	if out := lode("", "project", "workflow", "proj", "--before", events[0]); !strings.HasPrefix(out, "default (the project's default, built in)") {
		t.Errorf("before the first change the project reads as\n%s", out)
	}
	undo(events[1])
	if got := lode("", "project", "workflow", "proj", "--json"); got != first {
		t.Errorf("after undoing the second change: %s, want %s", got, first)
	}
	undo(events[0])
	if pw, err := st.ProjectWorkflows(t.Context(), "proj"); err != nil || pw != nil {
		t.Errorf("after undoing the first change the project stores %+v, %v; want nothing", pw, err)
	}
}

// TestWorkflowHelpSaysWhatSurprises: what an automation does not react to, how
// to undo a change, and who may set the default deliverables.
func TestWorkflowHelpSaysWhatSurprises(t *testing.T) {
	for _, tc := range []struct {
		help string
		want []string
	}{
		{newProjectSetWorkflowCmd().Long, []string{
			"automations cannot form a chain", "review verdict by itself sets off none", "--before <event> --json > before.json"}},
		{newProjectWorkflowCmd().Long, []string{"--before <event> --json > before.json", "--file before.json"}},
		{newProjectSetDefaultDeliverablesCmd().Long, []string{"needs an administrator", "lode task edit <task> --deliverable <ref>"}},
	} {
		for _, want := range tc.want {
			if !strings.Contains(tc.help, want) {
				t.Errorf("the help does not say %q:\n%s", want, tc.help)
			}
		}
	}
}

// TestSetWorkflowDryRun: a dry run says what the write would change, with the
// server's own warnings and refusals, and writes nothing.
func TestSetWorkflowDryRun(t *testing.T) {
	_, c, lode := workflowProject(t)
	if _, _, err := c.AddRepo(t.Context(), "proj", "acme/app", "deployed_prod"); err != nil {
		t.Fatal(err)
	}
	lode(`{"default": "a", "workflows": {
		"a": {"states": [`+coreJSON+`, "deployed_prod"]},
		"b": {"states": [`+coreJSON+`]}, "c": {"states": [`+coreJSON+`]}},
		"automations": [
			{"name": "x", "on": {"to": "merged"}, "then": {"to": "deployed_prod"}},
			{"name": "y", "on": {"to": "merged"}, "then": {"to": "ready"}},
			{"name": "z", "on": {"to": "completed"}, "then": {"to": "ready"}}]}`,
		"project", "set", "workflow", "proj", "--file", "-")
	stranded := createWorkflowTask(t, lode, "b") // b cannot reach deployed_prod
	before := lode("", "project", "workflow", "proj", "--json")

	next := `{"default": "d", "workflows": {
		"b": {"states": [` + coreJSON + `, "in_review"]}, "c": {"states": [` + coreJSON + `]},
		"d": {"states": [` + coreJSON + `]}},
		"automations": [
			{"name": "z", "on": {"to": "completed"}, "then": {"to": "ready"}},
			{"name": "y", "on": {"to": "merged"}, "then": {"to": "ready"}, "prompt": "It failed."},
			{"name": "w", "on": {"to": "merged"}, "then": {"to": "released"}}]}`
	path := filepath.Join(t.TempDir(), "w.json")
	if err := os.WriteFile(path, []byte(next), 0o600); err != nil {
		t.Fatal(err)
	}
	out := lode("", "project", "set", "workflow", "proj", "--file", path, "--dry-run")
	for _, want := range []string{
		"default workflow: a -> d\n", "workflows added: d\n", "workflows removed: a\n", "workflows changed: b\n",
		"automations added: w\n", "automations removed: x\n", "automations changed: y\n", "in another order",
		"nothing was written",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the dry run does not say %q:\n%s", want, out)
		}
	}
	var change workflowChange
	if err := json.Unmarshal([]byte(lode("", "project", "set", "workflow", "proj", "--file", path, "--dry-run", "--json")), &change); err != nil {
		t.Fatal(err)
	}
	if !change.DryRun || !change.Changes || !reflect.DeepEqual(change.WorkflowsAdded, []string{"d"}) {
		t.Errorf("--json = %+v", change)
	}
	if after := lode("", "project", "workflow", "proj", "--json"); after != before {
		t.Errorf("the dry run wrote: %s became %s", before, after)
	}

	// An open task of the workflow the file drops refuses both the same way.
	task := createWorkflowTask(t, lode, "a")
	args := []string{"project", "set", "workflow", "proj", "--file", path}
	_, dry := runLode(t, append(args, "--dry-run")...)
	_, wet := runLode(t, args...)
	for name, err := range map[string]error{"dry run": dry, "write": wet} {
		if err == nil || !strings.Contains(err.Error(), task+" (a)") || !strings.Contains(err.Error(), "lode task edit <id> --workflow") {
			t.Errorf("%s with an open task under a = %v", name, err)
		}
	}
	lode("", "task", "complete", task)
	lode("", append(args, "--dry-run")...)

	var resp model.ProjectWorkflowsResponse
	if err := json.Unmarshal([]byte(lode("", append(args, "--json")...)), &resp); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(resp.Warnings, "\n"), "1 open task ("+stranded+") is set to workflow \"b\"") {
		t.Errorf("warnings = %q, want one about %s", resp.Warnings, stranded)
	}
	if len(resp.Warnings) < 2 || !reflect.DeepEqual(resp.Warnings, change.Warnings) {
		t.Errorf("the write warns %q, the dry run warned %q", resp.Warnings, change.Warnings)
	}
}

func createWorkflowTask(t *testing.T, lode func(string, ...string) string, name string) string {
	t.Helper()
	var task model.Task
	if err := json.Unmarshal([]byte(lode("", "task", "add", "--project", "proj", "--title", "T", "--workflow", name, "--json")), &task); err != nil {
		t.Fatal(err)
	}
	return task.ID
}

// TestSetWorkflowRefusesFile: a bad file is named with the workflow, what is
// wrong and where the rules are, before any request.
func TestSetWorkflowRefusesFile(t *testing.T) {
	t.Setenv("LODE_SERVER", "http://127.0.0.1:1")
	for name, tc := range map[string]struct{ file, want string }{
		"empty":            {"", "not a workflow file: it is empty"},
		"not json":         {"states: []", "not a workflow file"},
		"two objects":      {`{"default": "default", "workflows": {}} {}`, "text follows"},
		"wrong shape":      {`{"default": "default", "automations": [{"on": "merged"}]}`, `automation 1: "on" must look like {"to": "merged"}`},
		"misspelt key":     {`{"default": "a", "workflows": {"a": {"states": [` + coreJSON + `], "transition": []}}}`, `"transition"`},
		"state missing":    {`{"default": "a", "workflows": {"a": {"states": ["draft", "ready"]}}}`, `workflow "a": state in_progress is missing`},
		"illegal step":     {`{"default": "a", "workflows": {"a": {"states": [` + coreJSON + `, "in_review"], "transitions": [["ready", "in_review"]]}}}`, `workflow "a": transition ready -> in_review`},
		"no way in":        {`{"default": "a", "workflows": {"a": {"states": [` + coreJSON + `, "in_review"], "transitions": []}}}`, `workflow "a": no transition leads to state in_review`},
		"unknown default":  {`{"default": "b", "workflows": {"a": {"states": [` + coreJSON + `]}}}`, `default "b"`},
		"automation: step": {`{"default": "default", "workflows": {}, "automations": [{"name": "x", "on": {"to": "ready"}, "then": {"to": "released"}}]}`, `automation "x": a task cannot move ready -> released`},
	} {
		for _, extra := range [][]string{nil, {"--dry-run"}} {
			args := append([]string{"project", "set", "workflow", "proj", "--file", "-"}, extra...)
			out, err := runLodeIn(t, strings.NewReader(tc.file), args...)
			if err == nil {
				t.Errorf("%s %v was accepted:\n%s", name, extra, out)
				continue
			}
			for _, want := range []string{tc.want, "lode project set workflow --help"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("%s %v: %q does not say %q", name, extra, err, want)
				}
			}
		}
	}
}

// TestTaskWorkflowFlags: --workflow sets and clears a task's own workflow, and
// a task that has none reads as it always did (WL-REQ-147).
func TestTaskWorkflowFlags(t *testing.T) {
	_, _, lode := workflowProject(t)
	plain := createWorkflowTask(t, lode, "")
	show := func(id string) string { return lode("", "task", "show", id) + lode("", "task", "brief", id) }
	if out := show(plain); strings.Contains(out, "workflow") {
		t.Errorf("a task with no workflow of its own names one:\n%s", out)
	}

	lode(`{"default": "default", "workflows": {"data": {"states": [`+coreJSON+`]}}}`,
		"project", "set", "workflow", "proj", "--file", "-")
	own := createWorkflowTask(t, lode, "data")
	if out := show(own); strings.Count(out, "workflow: data (set on this task)") != 2 {
		t.Errorf("task show and task brief do not both name the workflow:\n%s", out)
	}
	if out := lode("", "task", "show", own, "--status"); strings.Contains(out, "workflow") {
		t.Errorf("--status prints more than its header:\n%s", out)
	}
	lode("", "task", "edit", own, "--priority", "low")
	if out := show(own); !strings.Contains(out, "workflow: data") {
		t.Errorf("an unrelated edit dropped the workflow:\n%s", out)
	}
	lode("", "task", "edit", own, "--workflow", "")
	if out := show(own); strings.Contains(out, "workflow:") {
		t.Errorf("--workflow \"\" left the workflow:\n%s", out)
	}
	lode("", "task", "edit", plain, "--workflow", "data")
	if out := show(plain); !strings.Contains(out, "workflow: data") {
		t.Errorf("--workflow set nothing:\n%s", out)
	}

	for _, args := range [][]string{
		{"task", "edit", own, "--workflow", "nope"},
		{"task", "add", "--project", "proj", "--title", "T", "--workflow", "nope"},
	} {
		_, err := runLode(t, args...)
		if err == nil || !strings.Contains(err.Error(), `no workflow "nope"`) || !strings.Contains(err.Error(), "`lode project workflow proj`") {
			t.Errorf("lode %v = %v, want a refusal that says where to look", args, err)
		}
	}
}

// TestUndeclaredStepSaysWhatToDo: a move the task's workflow lacks is refused
// with the workflow, the step and the next command. A refusal the workflow has
// no part in comes back as the server wrote it.
func TestUndeclaredStepSaysWhatToDo(t *testing.T) {
	st, _, lode := workflowProject(t)
	lode(`{"default": "bare", "workflows": {
		"bare": {"states": [`+coreJSON+`]}, "reviewed": {"states": [`+coreJSON+`, "in_review"]}}}`,
		"project", "set", "workflow", "proj", "--file", "-")
	refusal := func(args ...string) string {
		t.Helper()
		out, err := runLode(t, args...)
		if err == nil {
			t.Fatalf("lode %v was accepted:\n%s", args, out)
		}
		return err.Error()
	}
	says := func(got string, wants ...string) {
		t.Helper()
		for _, want := range wants {
			if !strings.Contains(got, want) {
				t.Errorf("%q does not say %q", got, want)
			}
		}
	}

	bare := createWorkflowTask(t, lode, "")
	lode("", "task", "set", "state", "merged", bare)
	says(refusal("task", "set", "state", "deployed_dev", bare),
		`workflow "bare" has no step merged -> deployed_dev`, "`lode project workflow proj`", "lode task edit "+bare+" --workflow")

	if err := st.CreateActor(context.Background(), "rae", "human", "Rae", false); err != nil {
		t.Fatal(err)
	}
	lode("", "project", "crew", "add", "proj", "alice")
	sha := strings.Repeat("a", 40)
	open := []string{"review", "add", "--base-ref", sha, "--reason", "r", "--allow-ready"}
	ready := createWorkflowTask(t, lode, "reviewed")
	lode("", "task", "set", "reviewers", "rae", ready)
	says(refusal(append(open, ready)...), `workflow "reviewed" has no step ready -> in_review`, "lode task start "+ready)
	lode("", "task", "start", ready)
	lode("", append(open, ready)...)

	started := createWorkflowTask(t, lode, "bare")
	lode("", "task", "set", "reviewers", "rae", started)
	lode("", "task", "start", started)
	says(refusal(append(open, started)...), `workflow "bare" has no step in_progress -> in_review`, "lode task edit "+started+" --workflow")

	if got := refusal("task", "set", "state", "deployed_dev", started); strings.Contains(got, "workflow") {
		t.Errorf("in_progress -> deployed_dev is legal nowhere, but the refusal blames the workflow: %s", got)
	}
}
