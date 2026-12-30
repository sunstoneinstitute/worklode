package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/workflow"
)

// taskAddWorkflowFlag declares `lode task add --workflow` (WL-REQ-147).
func taskAddWorkflowFlag(cmd *cobra.Command, name *string) {
	cmd.Flags().StringVar(name, "workflow", "",
		"which of the project's workflows governs the task (default: the project's default; see lode project workflow)")
}

// taskEditWorkflowFlag declares `lode task edit --workflow` (WL-REQ-147).
func taskEditWorkflowFlag(cmd *cobra.Command, name *string) {
	cmd.Flags().StringVar(name, "workflow", "",
		"which of the project's workflows governs the task (see lode project workflow), or \"\" for the project's default; moves no task")
}

// newProjectWorkflowCmd is `lode project workflow <id>` (WL-REQ-151): the
// read-only view of a project's workflows and automations. A view never writes
// (L6); the paired write is `lode project set workflow`.
func newProjectWorkflowCmd() *cobra.Command {
	return &cobra.Command{
		Use:               "workflow <id>",
		Annotations:       remote(),
		ValidArgsFunction: projectKeyAt(0),
		Short:             "Show a project's workflows: the task states and steps it uses, and its automations",
		Long: "Show a project's workflows: the task states each one uses, the steps into the\n" +
			"optional states it allows, the workflow a task gets when it names none, and the\n" +
			"project's automations. A project that chose nothing runs the built-in workflow,\n" +
			"which has every state and every step.\n\n" +
			"With --json the output is a file `lode project set workflow` accepts as it is, so\n" +
			"a change starts from what is in force:\n\n" +
			"  lode project workflow <id> --json > workflows.json\n" +
			"  lode project set workflow <id> --file workflows.json --dry-run",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			resp, raw, err := c.GetProjectWorkflows(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.WorkflowsRender(cmd.OutOrStdout(), resp)
			return nil
		},
	}
}

// newProjectSetWorkflowCmd is `lode project set workflow <id> --file <json>`
// (WL-REQ-151): replace a project's workflows and automations. The file is
// checked here with the rules the server applies, so a mistake is named before
// any request and --dry-run needs none of its own.
func newProjectSetWorkflowCmd() *cobra.Command {
	var file string
	var dryRun bool
	cmd := &cobra.Command{
		Use:               "workflow <id>",
		Annotations:       remote(),
		ValidArgsFunction: projectKeyAt(0),
		Short:             "Replace a project's workflows and automations from a JSON file",
		Long:              setWorkflowHelp(),
		Args:              cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			text, err := readBodyFile(cmd, file)
			if err != nil {
				return err
			}
			pw, err := parseWorkflows(text)
			if err != nil {
				return fmt.Errorf("%s: %w; `lode project set workflow --help` lists the states and steps and shows two complete files", file, err)
			}
			c, err := newAPIClient(cmd)
			if err != nil {
				return err
			}
			if dryRun {
				change, err := previewWorkflows(cmd.Context(), c, args[0], pw)
				if err != nil {
					return err
				}
				if jsonOut(cmd) {
					return printJSON(cmd, change)
				}
				change.render(cmd.OutOrStdout())
				return nil
			}
			resp, raw, err := c.SetProjectWorkflows(cmd.Context(), args[0], pw)
			if err != nil {
				return err
			}
			if jsonOut(cmd) {
				printRaw(cmd, raw)
				return nil
			}
			cli.WorkflowsRender(cmd.OutOrStdout(), resp)
			return nil
		},
	}
	cmd.Flags().StringVar(&file, "file", "", "the JSON file holding the workflows (- for stdin) (required)")
	pathFlag(cmd, "file", true)
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "check the workflows and print what would change, with any warnings, and write nothing")
	cmd.MarkFlagRequired("file")
	return cmd
}

// researchWorkflowExample and automationWorkflowExample are the files the help
// shows. TestWorkflowHelpExamples runs both through the command.
const (
	researchWorkflowExample = `{
  "default": "research",
  "workflows": {
    "research": {
      "description": "reviewed, then finished; nothing is deployed",
      "states": ["draft", "ready", "in_progress", "in_review",
                 "merged", "completed", "abandoned"]
    },
    "dataset": {
      "description": "reviewed, merged, then released",
      "states": ["draft", "ready", "in_progress", "in_review",
                 "merged", "completed", "released", "abandoned"],
      "transitions": [["in_progress", "in_review"], ["merged", "released"]]
    }
  }
}`
	automationWorkflowExample = `{
  "default": "tool",
  "workflows": {
    "tool": {
      "description": "a command-line tool: every merge is a release",
      "states": ["draft", "ready", "in_progress", "in_review",
                 "merged", "completed", "released", "abandoned"]
    }
  },
  "automations": [
    {
      "name": "release-on-merge",
      "on": {"to": "merged"},
      "when": {"kind": ["feature", "bug", "chore"]},
      "then": {"to": "released"}
    }
  ]
}`
)

// setWorkflowHelp lists the states and steps from internal/workflow, so the
// help cannot name one the server refuses.
func setWorkflowHelp() string {
	entries := workflow.Entries(workflow.BuiltinWorkflow())
	var optional []string
	steps := map[string][]string{}
	for _, e := range entries {
		if steps[e[1]] == nil {
			optional = append(optional, e[1])
		}
		steps[e[1]] = append(steps[e[1]], e[0]+" -> "+e[1])
	}
	var table strings.Builder
	for _, s := range optional {
		fmt.Fprintf(&table, "  %-14s %s\n", s, strings.Join(steps[s], ", "))
	}
	return `Replace a project's workflows and automations with the ones in a JSON file.

A workflow says which states the tasks of a project use and which steps lead
into them. The file is the whole answer: a workflow or automation it leaves out
is gone. The change is in force at once, moves no task, and opens a review task
in the project. Start from what is in force:

  lode project workflow <id> --json > workflows.json
  lode project set workflow <id> --file workflows.json --dry-run
  lode project set workflow <id> --file workflows.json

A task whose state the new workflow leaves out stays where it is and can still
take every step that holds in all workflows. A workflow that an open task names
cannot be removed: give the task another with
` + "`lode task edit <id> --workflow <name>`" + `. A repo whose --done-state the default
workflow leaves out is a warning, and the file is written.

STATES

These are the only states there are. Every workflow lists these six:

  ` + strings.Join(workflow.CoreStates, ", ") + `

and adds any of these four, each entered only by the steps beside it:

` + table.String() + `
Every other step holds in every workflow and is never listed: publish, claim,
release, rework, merge, complete, abandon and reopen.

FILE

  default      the workflow of a task that names none (required). Write
               "default" for the built-in workflow, which has every state and
               step and cannot be redefined
  workflows    name -> workflow. A name is 1 to 40 characters of a-z, 0-9 and -
    description  one sentence (optional)
    states       the states the workflow uses, all six above included
    transitions  the steps into the added states, as ["from", "to"] pairs from
                 the table above (optional). Left out, every step between two
                 listed states is allowed. Given, it is the complete list, so
                 each added state needs a step here
  automations  moves Worklode makes by itself (optional). For each move of a
               task they are tried in order, and the first that matches acts
    name         as for a workflow, used once
    on           {"to": state} the task entered; "from" (a state) and "actor"
                 (an actor id) narrow it
    when         {"kind": [...], "workflow": [...]} (optional) narrows it to
                 tasks of these kinds or under these workflows
    then         {"to": state} to move the task to, one step on from the state
                 in "on", or {"choose": [2 to 5 states]} for a model to pick
    prompt       a condition in prose that a model judges (optional, required
                 with "choose"). It never matches on a server with no model

EXAMPLE: a research project, whose tasks end in review unless they make a
dataset (` + "`lode task edit <id> --workflow dataset`" + `)

` + indent(researchWorkflowExample) + `

EXAMPLE: a tool whose merged tasks count as released

` + indent(automationWorkflowExample)
}

func indent(s string) string {
	return "  " + strings.ReplaceAll(s, "\n", "\n  ")
}

// parseWorkflows reads and checks a workflow file. It takes what
// `lode project workflow --json` prints, warnings included, and refuses an
// unknown key: a misspelt "transitions" would otherwise allow every step.
func parseWorkflows(text string) (model.ProjectWorkflows, error) {
	var in model.ProjectWorkflowsResponse
	dec := json.NewDecoder(strings.NewReader(text))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		if errors.Is(err, io.EOF) {
			return model.ProjectWorkflows{}, errors.New("the file is empty")
		}
		return model.ProjectWorkflows{}, fmt.Errorf("not a workflow file: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return model.ProjectWorkflows{}, errors.New("not a workflow file: text follows the JSON object")
	}
	return in.ProjectWorkflows, workflow.Validate(in.ProjectWorkflows)
}

// workflowChange is what a dry run found, and its --json form. It never
// crosses the API.
type workflowChange struct {
	Project              string   `json:"project"`
	DryRun               bool     `json:"dry_run"`
	Changes              bool     `json:"changes"`
	DefaultFrom          string   `json:"default_from"`
	DefaultTo            string   `json:"default_to"`
	WorkflowsAdded       []string `json:"workflows_added"`
	WorkflowsRemoved     []string `json:"workflows_removed"`
	WorkflowsChanged     []string `json:"workflows_changed"`
	AutomationsAdded     []string `json:"automations_added"`
	AutomationsRemoved   []string `json:"automations_removed"`
	AutomationsChanged   []string `json:"automations_changed"`
	AutomationsReordered bool     `json:"automations_reordered"`
	Warnings             []string `json:"warnings"`
}

// previewWorkflows compares pw, already valid, with what the project runs. It
// answers the way the write would: a workflow that an open task names cannot
// go, and the warnings are the ones the server would return.
func previewWorkflows(ctx context.Context, c *cli.Client, project string, pw model.ProjectWorkflows) (workflowChange, error) {
	resp, _, err := c.GetProjectWorkflows(ctx, project)
	if err != nil {
		return workflowChange{}, err
	}
	from := workflow.WithoutBuiltin(resp.ProjectWorkflows)
	// Through JSON as the store does, where an empty list is an absent one.
	raw, err := json.Marshal(workflow.WithoutBuiltin(pw))
	if err != nil {
		return workflowChange{}, err
	}
	var to model.ProjectWorkflows
	if err := json.Unmarshal(raw, &to); err != nil {
		return workflowChange{}, err
	}

	d := workflow.Compare(from, to)
	out := workflowChange{
		Project: project, DryRun: true, Changes: !d.Empty(),
		DefaultFrom: d.OldDefault, DefaultTo: d.NewDefault,
		WorkflowsAdded: []string{}, WorkflowsRemoved: []string{}, WorkflowsChanged: []string{},
		AutomationsAdded:     orEmpty(d.AutomationsAdded),
		AutomationsRemoved:   orEmpty(d.AutomationsRemoved),
		AutomationsChanged:   orEmpty(d.AutomationsChanged),
		AutomationsReordered: d.AutomationsReordered,
	}
	for _, name := range d.Workflows {
		_, before := from.Workflows[name]
		_, after := to.Workflows[name]
		switch {
		case !before:
			out.WorkflowsAdded = append(out.WorkflowsAdded, name)
		case !after:
			out.WorkflowsRemoved = append(out.WorkflowsRemoved, name)
		default:
			out.WorkflowsChanged = append(out.WorkflowsChanged, name)
		}
	}
	if len(out.WorkflowsRemoved) > 0 {
		tasks, _, err := c.ListTasks(ctx, model.TaskListParams{Project: project})
		if err != nil {
			return workflowChange{}, err
		}
		var named []string
		for _, t := range tasks.Tasks {
			if !t.Closed && slices.Contains(out.WorkflowsRemoved, t.Workflow) {
				named = append(named, fmt.Sprintf("%s (%s)", t.ID, t.Workflow))
			}
		}
		if len(named) > 0 {
			return workflowChange{}, workflow.StillNamedError(named)
		}
	}
	p, err := c.GetProject(ctx, project)
	if err != nil {
		return workflowChange{}, err
	}
	out.Warnings = orEmpty(workflow.Warnings(&to, p.Repos))
	return out, nil
}

func (c workflowChange) render(w io.Writer) {
	if !c.Changes {
		fmt.Fprintf(w, "the file is valid and changes nothing in project %s\n", c.Project)
	} else {
		fmt.Fprintf(w, "the file is valid; in project %s it would change:\n", c.Project)
		if c.DefaultFrom != c.DefaultTo {
			fmt.Fprintf(w, "  default workflow: %s -> %s\n", c.DefaultFrom, c.DefaultTo)
		}
		for _, line := range []struct {
			what  string
			names []string
		}{
			{"workflows added", c.WorkflowsAdded},
			{"workflows removed", c.WorkflowsRemoved},
			{"workflows changed", c.WorkflowsChanged},
			{"automations added", c.AutomationsAdded},
			{"automations removed", c.AutomationsRemoved},
			{"automations changed", c.AutomationsChanged},
		} {
			if len(line.names) > 0 {
				fmt.Fprintf(w, "  %s: %s\n", line.what, strings.Join(line.names, ", "))
			}
		}
		if c.AutomationsReordered {
			fmt.Fprintln(w, "  automations: tried in another order")
		}
	}
	for _, warning := range c.Warnings {
		fmt.Fprintf(w, "warning: %s\n", warning)
	}
	fmt.Fprintln(w, "nothing was written")
}

// undeclaredStep reports whether err refused moving taskID into state to
// because the workflow governing the task has no such step, with the task and
// that workflow. Any doubt answers false, and the server's refusal stands as it
// came.
func undeclaredStep(ctx context.Context, c *cli.Client, taskID, to string, err error) (model.TaskDetail, workflow.Governing, bool) {
	var refused *cli.ClientError
	if !errors.As(err, &refused) || refused.Status != http.StatusUnprocessableEntity {
		return model.TaskDetail{}, workflow.Governing{}, false
	}
	t, _, getErr := c.GetTask(ctx, taskID)
	if getErr != nil {
		return model.TaskDetail{}, workflow.Governing{}, false
	}
	pw, _, getErr := c.GetProjectWorkflows(ctx, t.Project)
	if getErr != nil {
		return model.TaskDetail{}, workflow.Governing{}, false
	}
	g := workflow.Resolve(&pw.ProjectWorkflows, t.Workflow)
	return t, g, workflow.Known(t.State, to) && !g.Legal(t.State, to)
}

// explainUndeclaredStep adds to a refused move what to do about it, when the
// task's workflow is what refused it (WL-REQ-146). It returns any other error
// unchanged.
func explainUndeclaredStep(ctx context.Context, c *cli.Client, taskID, to string, err error) error {
	t, g, ok := undeclaredStep(ctx, c, taskID, to, err)
	if !ok {
		return err
	}
	if t.State == "ready" && g.Declares("in_progress", to) {
		return fmt.Errorf("workflow %q has no step ready -> %s: claim %s or start it with `lode task start %s`, then try again: %w",
			g.Name, to, t.ID, t.ID, err)
	}
	return fmt.Errorf("workflow %q has no step %s -> %s: `lode project workflow %s` lists the steps it has, and `lode task edit %s --workflow <name>` puts the task under another: %w",
		g.Name, t.State, to, t.Project, t.ID, err)
}
