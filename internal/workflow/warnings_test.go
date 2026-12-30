package workflow

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func TestWarnings(t *testing.T) {
	t.Parallel()
	repos := []model.RepoMapping{{Repo: "acme/app", DoneState: "deployed_prod"}, {Repo: "acme/lib", DoneState: "merged"}}
	pw := func(def string, automations ...model.Automation) *model.ProjectWorkflows {
		return &model.ProjectWorkflows{Default: def, Automations: automations, Workflows: map[string]model.Workflow{
			"bare": {States: core()}, "dataset": {States: core("released")},
		}}
	}
	release := model.Automation{Name: "release", On: model.AutomationTrigger{To: "merged"}, Then: model.AutomationThen{To: "released"}}
	bareRelease := release
	bareRelease.When = &model.AutomationWhen{Workflow: []string{"bare"}}
	prod := model.Automation{Name: "prod", On: model.AutomationTrigger{To: "merged"}, Then: model.AutomationThen{To: "deployed_prod"}}
	prodByName := prod
	prodByName.When = &model.AutomationWhen{Workflow: []string{DefaultName}}
	fromReview := model.Automation{Name: "rework", On: model.AutomationTrigger{To: "in_review"}, Then: model.AutomationThen{To: "in_progress"}}
	choice := model.Automation{Name: "pick", On: model.AutomationTrigger{To: "merged"}, Prompt: "?", Then: choose("released", "deployed_dev")}
	impossible := model.Automation{Name: "from", On: model.AutomationTrigger{To: "merged", From: "draft"}, Then: model.AutomationThen{To: "ready"}}

	for name, tc := range map[string]struct {
		pw   *model.ProjectWorkflows
		want []string // one substring per warning, in order
	}{
		"nothing chosen":          {nil, nil},
		"built-in default":        {pw(DefaultName, release, prod), nil},
		"done_state not a state":  {pw("bare"), []string{"acme/app is done at deployed_prod"}},
		"edge some workflow has":  {pw("bare", release), []string{"acme/app"}},
		"edge no workflow has":    {pw("bare", prod), []string{"acme/app", `"prod" can never move a task merged -> deployed_prod`}},
		"narrowed to one without": {pw(DefaultName, bareRelease), []string{`"release" can never move`}},
		"narrowed to built-in":    {pw("bare", prodByName), []string{"acme/app"}},
		"trigger never entered":   {pw("bare", fromReview), []string{"acme/app", `"rework" can never move a task in_review -> in_progress`}},
		"one choice of two":       {pw("bare", choice), []string{"acme/app", "merged -> deployed_dev"}},
		"from can never lead":     {pw(DefaultName, impossible), []string{"merged from draft"}},
	} {
		got := Warnings(tc.pw, repos, nil)
		if len(got) != len(tc.want) {
			t.Errorf("%s: warnings = %q, want %d", name, got, len(tc.want))
			continue
		}
		for i, w := range tc.want {
			if !strings.Contains(got[i], w) {
				t.Errorf("%s: warning %q does not say %q", name, got[i], w)
			}
		}
	}
}

// TestWarningsAboutDone: ways a project's work can stop short of done, and how
// many open tasks that strands.
func TestWarningsAboutDone(t *testing.T) {
	t.Parallel()
	flow := func(edges ...Edge) model.Workflow {
		w := model.Workflow{States: core(), Transitions: append([]Edge{}, edges...)}
		for _, e := range edges {
			if !slices.Contains(w.States, e[1]) {
				w.States = append(w.States, e[1])
			}
		}
		return w
	}
	full := flow(Edge{"merged", "deployed_dev"}, Edge{"deployed_dev", "deployed_prod"})
	trap := flow(Edge{"merged", "deployed_dev"}, Edge{"merged", "deployed_prod"})
	noStep := flow()
	noStep.States = append(noStep.States, "deployed_prod")
	bare := flow()
	pw := func(def string) *model.ProjectWorkflows {
		return &model.ProjectWorkflows{Default: def, Workflows: map[string]model.Workflow{
			"full": full, "trap": trap, "nostep": noStep, "bare": bare}}
	}
	prod := []model.RepoMapping{{Repo: "acme/app", DoneState: "deployed_prod"}, {Repo: "acme/lib", DoneState: "merged"}}
	at := func(state, name string, ids ...string) (out []model.Task) {
		for _, id := range ids {
			out = append(out, model.Task{ID: id, State: state, Workflow: name})
		}
		return out
	}
	implied := &model.ProjectWorkflows{Default: DefaultName, Workflows: map[string]model.Workflow{DefaultName: BuiltinWorkflow()}}

	for name, tc := range map[string]struct {
		pw    *model.ProjectWorkflows
		repos []model.RepoMapping
		open  []model.Task
		want  []string // one per warning: substrings joined by |
	}{
		"nothing chosen":      {nil, prod, at("merged", "gone", "A-1"), nil},
		"the implied object":  {implied, prod, at("merged", "gone", "A-1"), nil},
		"every step there":    {pw("full"), prod, append(at("merged", "", "A-1"), at("deployed_dev", "", "A-2")...), nil},
		"dev is a dead end":   {pw("trap"), prod, nil, []string{`"trap" lets a deployment move a task to deployed_dev|no step from there to deployed_prod|acme/app`}},
		"dev is far enough":   {pw("trap"), prod[1:], at("deployed_dev", "", "A-1"), nil},
		"no step to done":     {pw("nostep"), prod, nil, []string{`no step of the default workflow "nostep" leads there`}},
		"stranded by default": {pw("trap"), prod, at("deployed_dev", "", "A-10", "A-9"), []string{"lets a deployment", `2 open tasks (A-9, A-10) are at deployed_dev: workflow "trap" has no step from there to deployed_prod`}},
		"stranded at merged": {pw("bare"), prod, at("merged", "", "A-1", "A-2", "A-3", "A-4", "A-5", "A-6"),
			[]string{"acme/app is done at", "6 open tasks (A-1, A-2, A-3, A-4, A-5, ...) are at merged"}},
		"stranded by its own":     {pw("full"), prod, at("merged", "bare", "A-1"), []string{`1 open task (A-1) is at merged: workflow "bare"`}},
		"not yet delivered":       {pw("bare"), prod, at("ready", "", "A-1"), []string{"acme/app is done at"}},
		"own cannot reach done":   {pw("full"), prod, at("ready", "bare", "A-1"), []string{`1 open task (A-1) is set to workflow "bare"|deployed_prod|acme/app`}},
		"own is the built-in one": {pw("bare"), prod[1:], at("deployed_dev", DefaultName, "A-1"), nil},
		"own reaches it":          {pw("full"), prod, at("in_progress", "trap", "A-1"), nil},
		"one repo in reach":       {pw("full"), append([]model.RepoMapping{{Repo: "acme/tool", DoneState: "released"}}, prod...), at("merged", "", "A-1"), []string{"acme/tool"}},
	} {
		got := Warnings(tc.pw, tc.repos, tc.open)
		if len(got) != len(tc.want) {
			t.Errorf("%s: warnings = %q, want %d", name, got, len(tc.want))
			continue
		}
		for i, want := range tc.want {
			for _, w := range strings.Split(want, "|") {
				if !strings.Contains(got[i], w) {
					t.Errorf("%s: warning %q does not say %q", name, got[i], w)
				}
			}
		}
	}
}

func TestWarnsOfStartingUnassigned(t *testing.T) {
	t.Parallel()
	start := model.Automation{Name: "go", On: model.AutomationTrigger{To: "ready"}, Then: model.AutomationThen{To: "in_progress"}}
	rework := model.Automation{Name: "rework", On: model.AutomationTrigger{To: "in_review"}, Then: model.AutomationThen{To: "in_progress"}}
	got := Warnings(&model.ProjectWorkflows{Default: DefaultName, Automations: []model.Automation{start, rework}}, nil, nil)
	if len(got) != 1 || !strings.Contains(got[0], `"go" starts a task only when somebody is assigned`) {
		t.Errorf("warnings = %q, want one about go", got)
	}
}

func TestCompare(t *testing.T) {
	t.Parallel()
	a := func(name, to string) model.Automation {
		return model.Automation{Name: name, On: model.AutomationTrigger{To: "merged"}, Then: model.AutomationThen{To: to}}
	}
	from := model.ProjectWorkflows{Default: DefaultName, Workflows: map[string]model.Workflow{
		"same": {States: core()}, "gone": {States: core()}, "edited": {States: core()},
	}, Automations: []model.Automation{a("one", "ready"), a("two", "ready"), a("three", "ready"), a("four", "ready")}}
	to := model.ProjectWorkflows{Default: "new", Workflows: map[string]model.Workflow{
		"same": {States: core()}, "new": {States: core()}, "edited": {States: core("released")},
	}, Automations: []model.Automation{a("two", "ready"), a("one", "ready"), a("three", "released"), a("five", "ready")}}

	want := Diff{
		Workflows: []string{"edited", "gone", "new"}, OldDefault: DefaultName, NewDefault: "new",
		WorkflowsAdded: []string{"new"}, WorkflowsRemoved: []string{"gone"}, WorkflowsRedefined: []string{"edited"},
		AutomationsAdded: []string{"five"}, AutomationsRemoved: []string{"four"},
		AutomationsChanged: []string{"three"}, AutomationsReordered: true,
	}
	got := Compare(from, to)
	if !reflect.DeepEqual(got, want) || got.Empty() {
		t.Errorf("Compare = %#v, want %#v", got, want)
	}
	const says = `added workflow "new", removed workflow "gone", changed workflow "edited", made "new" the default instead of "default", ` +
		`added automation "five", removed automation "four", changed automation "three", changed the order of the automations`
	if got.String() != says {
		t.Errorf("the change reads %s, want %s", got, says)
	}
	if got := Compare(from, from); !got.Empty() {
		t.Errorf("Compare of a version with itself = %+v, want empty", got)
	}
	reordered := from
	reordered.Automations = []model.Automation{from.Automations[1], from.Automations[0], from.Automations[2], from.Automations[3]}
	if got := Compare(from, reordered); got.Empty() || len(got.AutomationsChanged) > 0 {
		t.Errorf("Compare of a reordering = %+v, want only the order", got)
	}
}
