package workflow

import (
	"reflect"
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
		got := Warnings(tc.pw, repos)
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
		AutomationsAdded: []string{"five"}, AutomationsRemoved: []string{"four"},
		AutomationsChanged: []string{"three"}, AutomationsReordered: true,
	}
	if got := Compare(from, to); !reflect.DeepEqual(got, want) || got.Empty() {
		t.Errorf("Compare = %+v, want %+v", got, want)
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
