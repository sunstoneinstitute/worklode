package workflow

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func one(name string, w model.Workflow) model.ProjectWorkflows {
	return model.ProjectWorkflows{Default: DefaultName, Workflows: map[string]model.Workflow{name: w}}
}

// refuses fails unless pw is refused with an error holding every want.
func refuses(t *testing.T, name string, pw model.ProjectWorkflows, want ...string) {
	t.Helper()
	err := Validate(pw)
	if err == nil {
		t.Errorf("%s: accepted, want a refusal naming %q", name, want)
		return
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("%s: error %q does not say %q", name, err, w)
		}
	}
}

func TestValidateAcceptsWorkflows(t *testing.T) {
	t.Parallel()
	for name, pw := range map[string]model.ProjectWorkflows{
		"no workflows":     {Default: DefaultName},
		"core only":        one("bare", model.Workflow{States: core()}),
		"empty list":       one("bare", model.Workflow{States: core(), Transitions: []Edge{}}),
		"implied entries":  one("service", model.Workflow{States: core("in_review", "deployed_prod")}),
		"listed entries":   one("dataset", model.Workflow{States: core("in_review", "released"), Transitions: []Edge{{"in_progress", "in_review"}, {"merged", "released"}}}),
		"prod through dev": one("dev", model.Workflow{States: core("deployed_dev", "deployed_prod"), Transitions: []Edge{{"merged", "deployed_dev"}, {"deployed_dev", "deployed_prod"}}}),
		"named default":    {Default: "bare", Workflows: map[string]model.Workflow{"bare": {States: core()}}},
		"40 characters":    one(strings.Repeat("a", 40), model.Workflow{States: core()}),
		"built-in restated": {Default: DefaultName,
			Workflows: map[string]model.Workflow{DefaultName: BuiltinWorkflow()}},
	} {
		if err := Validate(pw); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestValidateRefusesWorkflows(t *testing.T) {
	t.Parallel()
	const w = `workflow "w"`
	for name, tc := range map[string]struct {
		w    model.Workflow
		want string
	}{
		"unknown state":            {model.Workflow{States: core("shipped")}, `"shipped" is not a task state`},
		"duplicate state":          {model.Workflow{States: core("ready")}, "ready is listed twice"},
		"no states":                {model.Workflow{}, "draft is missing"},
		"core edge listed":         {model.Workflow{States: core(), Transitions: []Edge{{"draft", "ready"}}}, "holds in every workflow"},
		"edge outside the table":   {model.Workflow{States: core("deployed_prod"), Transitions: []Edge{{"ready", "deployed_prod"}}}, "not one a workflow may declare"},
		"prod to released":         {model.Workflow{States: core("deployed_prod", "released"), Transitions: []Edge{{"deployed_prod", "released"}}}, "not one a workflow may declare"},
		"ready to in_review":       {model.Workflow{States: core("in_review"), Transitions: []Edge{{"ready", "in_review"}}}, "not one a workflow may declare"},
		"edge to undeclared state": {model.Workflow{States: core(), Transitions: []Edge{{"merged", "released"}}}, "names a state the workflow does not list"},
		"edge from undeclared":     {model.Workflow{States: core("released"), Transitions: []Edge{{"deployed_dev", "released"}}}, "names a state the workflow does not list"},
		"state without an entry":   {model.Workflow{States: core("in_review", "released"), Transitions: []Edge{{"merged", "released"}}}, "no transition leads to state in_review"},
		"empty list, optional":     {model.Workflow{States: core("released"), Transitions: []Edge{}}, "no transition leads to state released"},
	} {
		refuses(t, name, one("w", tc.w), w, tc.want)
	}
	for _, missing := range CoreStates {
		states := slices.DeleteFunc(core(), func(s string) bool { return s == missing })
		refuses(t, "without "+missing, one("w", model.Workflow{States: states}), w, missing+" is missing")
	}
	for _, name := range []string{"", "Service", "a b", "a_b", "é", strings.Repeat("a", 41), "a\n"} {
		refuses(t, "name "+name, one(name, model.Workflow{States: core()}), fmt.Sprintf("workflow %q", name), "1 to 40 characters")
	}
	redefined := BuiltinWorkflow()
	redefined.Description = "ours"
	for name, w := range map[string]model.Workflow{
		"described": redefined, "narrowed": {States: core()},
		"listed": {States: BuiltinWorkflow().States, Transitions: slices.Clone(entryTable)},
	} {
		refuses(t, "default "+name, one(DefaultName, w), "reserved for the built-in")
	}
	refuses(t, "NUL", one("w", model.Workflow{States: core(), Description: "a\x00"}), w, "NUL character")
	refuses(t, "no default", model.ProjectWorkflows{}, "default is required")
	refuses(t, "unknown default", model.ProjectWorkflows{Default: "gone"}, `default "gone" names no workflow`)
}

func auto(edit func(*model.Automation)) model.ProjectWorkflows {
	a := model.Automation{
		Name: "x",
		On:   model.AutomationTrigger{To: "merged"},
		Then: model.AutomationThen{To: "released"},
	}
	edit(&a)
	pw := one("service", model.Workflow{States: core("released")})
	pw.Automations = []model.Automation{a}
	return pw
}

func choose(states ...string) model.AutomationThen { return model.AutomationThen{Choose: states} }

func TestValidateAcceptsAutomations(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(*model.Automation){
		"structured": func(*model.Automation) {},
		"core edge":  func(a *model.Automation) { a.Then.To = "ready" },
		"filters": func(a *model.Automation) {
			a.When = &model.AutomationWhen{Kind: []string{"bug"}, Workflow: []string{"service", DefaultName}}
		},
		"from and actor":   func(a *model.Automation) { a.On.From, a.On.Actor = "in_review", "ann" },
		"prompt":           func(a *model.Automation) { a.Prompt = strings.Repeat("é", maxPromptRunes) },
		"confirmed choice": func(a *model.Automation) { a.Prompt, a.Then = "ok?", choose("released") },
		"choice":           func(a *model.Automation) { a.Prompt, a.Then = "which?", choose("released", "deployed_prod") },
	} {
		if err := Validate(auto(edit)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	only := auto(func(*model.Automation) {})
	only.Workflows = nil
	if err := Validate(only); err != nil {
		t.Errorf("automations without workflows: %v", err)
	}
}

func TestValidateRefusesAutomations(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		edit func(*model.Automation)
		want string
	}{
		"no trigger":         {func(a *model.Automation) { a.On.To = "" }, "on.to is required"},
		"unknown on.to":      {func(a *model.Automation) { a.On.To = "shipped" }, `"shipped" is not a task state`},
		"unknown on.from":    {func(a *model.Automation) { a.On.From = "shipped" }, `"shipped" is not a task state`},
		"unknown target":     {func(a *model.Automation) { a.Then.To = "shipped" }, `"shipped" is not a task state`},
		"unknown kind":       {func(a *model.Automation) { a.When = &model.AutomationWhen{Kind: []string{"wish"}} }, `"wish" is not a task kind`},
		"unknown workflow":   {func(a *model.Automation) { a.When = &model.AutomationWhen{Workflow: []string{"gone"}} }, `"gone" names no workflow`},
		"illegal edge":       {func(a *model.Automation) { a.On.To, a.Then.To = "ready", "deployed_prod" }, "cannot move ready -> deployed_prod"},
		"built-in only edge": {func(a *model.Automation) { a.On.To, a.Then.To = "ready", "in_review" }, "cannot move ready -> in_review"},
		"no target":          {func(a *model.Automation) { a.Then = model.AutomationThen{} }, "exactly one of to and choose"},
		"both targets":       {func(a *model.Automation) { a.Then.Choose = []string{"ready"} }, "exactly one of to and choose"},
		"choice, no prompt":  {func(a *model.Automation) { a.Then = choose("released", "ready") }, "needs a prompt"},
		"one, no prompt":     {func(a *model.Automation) { a.Then = choose("released") }, "needs a prompt"},
		"blank prompt":       {func(a *model.Automation) { a.Prompt = " \n" }, "prompt is blank"},
		"long prompt":        {func(a *model.Automation) { a.Prompt = strings.Repeat("é", maxPromptRunes+1) }, "over 2000 characters"},
		"NUL prompt":         {func(a *model.Automation) { a.Prompt = "a\x00" }, "NUL character"},
		"NUL actor":          {func(a *model.Automation) { a.On.Actor = "a\x00" }, "NUL character"},
		"empty choice":       {func(a *model.Automation) { a.Prompt, a.Then = "?", model.AutomationThen{Choose: []string{}} }, "lists 0 states"},
		"six choices":        {func(a *model.Automation) { a.Prompt, a.Then = "?", choose("a", "b", "c", "d", "e", "f") }, "lists 6 states"},
		"repeated choice":    {func(a *model.Automation) { a.Prompt, a.Then = "?", choose("ready", "ready") }, "lists ready twice"},
	} {
		refuses(t, name, auto(tc.edit), `automation "x"`, tc.want)
	}
	refuses(t, "name", auto(func(a *model.Automation) { a.Name = "Release It" }), `automation "Release It"`, "1 to 40 characters")

	twice := auto(func(*model.Automation) {})
	twice.Automations = append(twice.Automations, twice.Automations[0])
	refuses(t, "same name", twice, `automation "x"`, "used twice")

	many := auto(func(*model.Automation) {})
	many.Automations = nil
	for i := range maxAutomations + 1 {
		a := auto(func(a *model.Automation) { a.Name = fmt.Sprintf("a-%d", i) }).Automations[0]
		many.Automations = append(many.Automations, a)
	}
	refuses(t, "too many", many, "51 automations, at most 50")
	many.Automations = many.Automations[:maxAutomations]
	if err := Validate(many); err != nil {
		t.Errorf("50 automations: %v", err)
	}
}

func TestWithoutBuiltinDropsOnlyTheRestatedDefault(t *testing.T) {
	t.Parallel()
	pw := model.ProjectWorkflows{Default: "a", Workflows: map[string]model.Workflow{
		DefaultName: BuiltinWorkflow(), "a": {States: core()},
	}}
	got := WithoutBuiltin(pw)
	if _, ok := got.Workflows[DefaultName]; ok || len(got.Workflows) != 1 || got.Default != "a" {
		t.Errorf("WithoutBuiltin = %+v, want workflow a alone", got)
	}
	if len(pw.Workflows) != 2 {
		t.Error("WithoutBuiltin changed its argument")
	}
}
