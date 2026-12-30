package workflow_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/workflow"
)

func TestDecode(t *testing.T) {
	t.Parallel()
	want := model.ProjectWorkflows{
		Default: "ours",
		Workflows: map[string]model.Workflow{"ours": {
			Description: "d", States: []string{"ready", "merged"},
			Transitions: []model.WorkflowTransition{{"merged", "released"}},
		}},
		Automations: []model.Automation{{
			Name: "a", On: model.AutomationTrigger{To: "merged", From: "in_review", Actor: "ada"},
			When:   &model.AutomationWhen{Kind: []string{"bug"}, Workflow: []string{"ours"}},
			Prompt: "p", Then: model.AutomationThen{Choose: []string{"released", "completed"}},
		}},
	}
	raw, err := json.Marshal(model.ProjectWorkflowsResponse{ProjectWorkflows: want, Warnings: []string{"w"}})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := workflow.Decode(raw); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Decode(%s) = %+v, %v", raw, got, err)
	}
	// A null is an absent value, as encoding/json has it.
	got, err := workflow.Decode([]byte(`{"default": "default", "workflows": null, "automations": null}`))
	if err != nil || !reflect.DeepEqual(got, model.ProjectWorkflows{Default: "default"}) {
		t.Errorf("Decode with nulls = %+v, %v", got, err)
	}
}

func TestDecodeRefusals(t *testing.T) {
	t.Parallel()
	automation := func(a string) string { return `{"default": "default", "automations": [` + a + `]}` }
	for in, want := range map[string]string{
		``:                          `it is empty`,
		"{\n\"default\": \"x\",\n}": `not valid JSON, at line 3: `,
		`{"default": "x"`:           `not valid JSON: it ends before the object is closed`,
		`{"default": "x"} {}`:       `text follows the JSON object`,
		`{"default": "x"} x`:        `text follows the JSON object`,
		`[]`:                        `the JSON must look like {"default": `,
		`{"defualt": "x"}`:          `the JSON has no "defualt"; it takes "default", "workflows", "automations" and "warnings"`,
		`{"default": 1}`:            `"default" must be a string, such as "ours"`,
		`{"workflows": []}`:         `"workflows" must look like {"ours": {"states": [...]}}`,
		`{"workflows": {"w": 1}}`:   `workflow "w": a workflow must look like {"states": ["draft", "ready", ...]}`,
		`{"workflows": {"w": {"transition": []}}}`:                   `workflow "w": a workflow has no "transition"; it takes "description", "states" and "transitions"`,
		`{"workflows": {"w": {"description": []}}}`:                  `workflow "w": "description" must be a string`,
		`{"workflows": {"w": {"states": "ready"}}}`:                  `workflow "w": "states" must be a list of strings, such as ["draft"`,
		`{"workflows": {"w": {"transitions": "merged"}}}`:            `workflow "w": "transitions" must be a list of steps, such as [["merged", "released"]]`,
		`{"workflows": {"w": {"transitions": [["a", "b"], ["a"]]}}}`: `workflow "w": step 2 of "transitions" must be a pair of states, such as ["merged", "released"]`,
		`{"automations": {}}`:                                        `"automations" must be a list, such as [{"name": "ship"`,
		automation(`"x"`):                                            `automation 1: an automation must look like {"name": "ship"`,
		automation(`{"on": "merged"}`):                               `automation 1: "on" must look like {"to": "merged"}`,
		automation(`{"name": 7}`):                                    `automation 1: "name" must be a string`,
		automation(`{"name": "u", "prompt": 7}`):                     `automation "u": "prompt" must be a string`,
		automation(`{"name": "u", "if": {}}`):                        `automation "u": an automation has no "if"; it takes "name", "on", "when", "prompt" and "then"`,
		automation(`{"name": "u", "on": {"too": "merged"}}`):         `automation "u": "on" has no "too"; it takes "to", "from" and "actor"`,
		automation(`{"name": "u", "on": {"to": ["merged"]}}`):        `automation "u": in "on", "to" must be a string, such as "merged"`,
		automation(`{"name": "u", "on": {"from": 1}}`):               `automation "u": in "on", "from" must be a string`,
		automation(`{"name": "u", "on": {"actor": 1}}`):              `automation "u": in "on", "actor" must be a string`,
		automation(`{"name": "u", "when": {"priority": "high"}}`):    `automation "u": "when" has no "priority"; it can filter by "kind" and "workflow"`,
		automation(`{"name": "u", "when": {"kind": "bug"}}`):         `automation "u": in "when", "kind" must be a list of strings, such as ["bug"]`,
		automation(`{"name": "u", "when": {"workflow": [1]}}`):       `automation "u": in "when", "workflow" must be a list of strings`,
		automation(`{"name": "u", "then": "released"}`):              `automation "u": "then" must look like {"to": "released"}`,
		automation(`{"name": "u", "then": {"move": "released"}}`):    `automation "u": "then" has no "move"; it takes one of "to" and "choose"`,
		automation(`{"name": "u", "then": {"to": 1}}`):               `automation "u": in "then", "to" must be a string`,
		automation(`{"name": "u", "then": {"choose": "released"}}`):  `automation "u": in "then", "choose" must be a list of strings`,
		// Go's decoder merges a repeated key, so a check of the last would miss
		// the first.
		automation(`{"name": "u", "on": 1, "on": "merged"}`): `automation "u": "on" must look like`,
	} {
		_, err := workflow.Decode([]byte(in))
		if err == nil || !strings.HasPrefix(err.Error(), want) {
			t.Errorf("Decode(%s) = %v, want %s", in, err, want)
		}
	}
	if _, err := workflow.Decode([]byte(automation(`{"name": "u", "on": 1, "on": {"to": "merged"}}`))); err != nil {
		t.Errorf("the last of a repeated key is not the one taken: %v", err)
	}
}

// A refusal repeats enough of a name to find it and no more.
func TestRefusalsCutLongNames(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 10_000)
	core := []string{"draft", "ready", "in_progress", "merged", "completed", "abandoned"}
	auto := func(edit func(*model.Automation)) model.ProjectWorkflows {
		a := model.Automation{Name: "a", On: model.AutomationTrigger{To: "merged"}, Then: model.AutomationThen{To: "completed"}}
		edit(&a)
		return model.ProjectWorkflows{Default: "default", Automations: []model.Automation{a}}
	}
	for name, pw := range map[string]model.ProjectWorkflows{
		"workflow": {Default: "default", Workflows: map[string]model.Workflow{long: {}}},
		"default":  {Default: long},
		"state":    {Default: "w", Workflows: map[string]model.Workflow{"w": {States: []string{long}}}},
		"transition": {Default: "w", Workflows: map[string]model.Workflow{"w": {
			States: core, Transitions: []model.WorkflowTransition{{long, "merged"}}}}},
		"automation": auto(func(a *model.Automation) { a.Name = long }),
		"on":         auto(func(a *model.Automation) { a.On.To = long }),
		"kind":       auto(func(a *model.Automation) { a.When = &model.AutomationWhen{Kind: []string{long}} }),
		"when":       auto(func(a *model.Automation) { a.When = &model.AutomationWhen{Workflow: []string{long}} }),
		"then":       auto(func(a *model.Automation) { a.Then.To = long }),
	} {
		if err := workflow.Validate(pw); err == nil || len(err.Error()) > 300 || !strings.Contains(err.Error(), `xxxxx..."`) {
			t.Errorf("%s: %.400v", name, err)
		}
	}
	if _, err := workflow.Decode([]byte(`{"` + long + `": 1}`)); err == nil || len(err.Error()) > 300 {
		t.Errorf("unknown key: %.400v", err)
	}
	if err := workflow.Validate(auto(func(a *model.Automation) { a.Name = "" })); err == nil || !strings.HasPrefix(err.Error(), "automation 1: ") {
		t.Errorf("an automation without a name is not named by its place: %v", err)
	}
}
