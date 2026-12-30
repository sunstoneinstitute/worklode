package automations

import (
	"reflect"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func auto(name string, on model.AutomationTrigger, when *model.AutomationWhen, prompt string, then model.AutomationThen) model.Automation {
	return model.Automation{Name: name, On: on, When: when, Prompt: prompt, Then: then}
}

var (
	merged   = model.AutomationTrigger{To: "merged"}
	released = model.AutomationThen{To: "released"}
	someEv   = Event{Task: "WL-1", From: "in_review", To: "merged", Actor: "ada", EventID: 7}
	someTask = Facts{ID: "WL-1", Title: "Ship it", Kind: "feature", State: "merged", Workflow: "dataset", Body: "the body"}
)

func TestEvaluateFilters(t *testing.T) {
	for _, tc := range []struct {
		name string
		on   model.AutomationTrigger
		when *model.AutomationWhen
		want bool
	}{
		{"to", merged, nil, true},
		{"other to", model.AutomationTrigger{To: "completed"}, nil, false},
		{"from", model.AutomationTrigger{To: "merged", From: "in_review"}, nil, true},
		{"other from", model.AutomationTrigger{To: "merged", From: "ready"}, nil, false},
		{"actor", model.AutomationTrigger{To: "merged", Actor: "ada"}, nil, true},
		{"other actor", model.AutomationTrigger{To: "merged", Actor: "bob"}, nil, false},
		{"empty when", merged, &model.AutomationWhen{}, true},
		{"kind", merged, &model.AutomationWhen{Kind: []string{"bug", "feature"}}, true},
		{"other kind", merged, &model.AutomationWhen{Kind: []string{"bug"}}, false},
		{"workflow", merged, &model.AutomationWhen{Workflow: []string{"dataset"}}, true},
		{"other workflow", merged, &model.AutomationWhen{Workflow: []string{"default"}}, false},
		{"kind holds, workflow does not", merged, &model.AutomationWhen{Kind: []string{"feature"}, Workflow: []string{"default"}}, false},
		{"workflow holds, kind does not", merged, &model.AutomationWhen{Kind: []string{"bug"}, Workflow: []string{"dataset"}}, false},
		{"everything holds", model.AutomationTrigger{To: "merged", From: "in_review", Actor: "ada"},
			&model.AutomationWhen{Kind: []string{"feature"}, Workflow: []string{"dataset"}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Evaluate([]model.Automation{auto("a", tc.on, tc.when, "", released)}, someEv, someTask)
			if (len(got) == 1) != tc.want {
				t.Fatalf("Evaluate = %+v, want held = %v", got, tc.want)
			}
		})
	}
}

// An event without an actor satisfies no actor filter.
func TestEvaluateActorlessEvent(t *testing.T) {
	ev := someEv
	ev.Actor = ""
	if got := Evaluate([]model.Automation{auto("a", model.AutomationTrigger{To: "merged", Actor: "ada"}, nil, "", released)}, ev, someTask); got != nil {
		t.Fatalf("Evaluate = %+v, want nothing", got)
	}
}

func TestEvaluateOrderAndSteps(t *testing.T) {
	list := []model.Automation{
		auto("other-trigger", model.AutomationTrigger{To: "ready"}, nil, "", released),
		auto("confirm", merged, nil, "Is it a dataset?", released),
		auto("confirm-choose", merged, nil, "Sure?", model.AutomationThen{Choose: []string{"deployed_dev"}}),
		auto("first", merged, nil, "", released),
		auto("pick", merged, nil, "Which?", model.AutomationThen{Choose: []string{"deployed_dev", "released"}}),
		auto("second", merged, nil, "", model.AutomationThen{To: "deployed_prod"}),
	}
	steps := Evaluate(list, someEv, someTask)
	type row struct {
		name, target string
		matched      bool
		answer       AnswerKind
		targets      []string
	}
	var got []row
	for _, s := range steps {
		if s.Matched == (s.Ask != nil) {
			t.Fatalf("step %s: exactly one of Matched and Ask must be set: %+v", s.Automation.Name, s)
		}
		r := row{name: s.Automation.Name, target: s.Target, matched: s.Matched}
		if s.Ask != nil {
			r.answer, r.targets = s.Ask.Answer, s.Ask.Targets
			if s.Ask.Frame != Frame(s.Automation, someTask, someEv) {
				t.Errorf("step %s: the frame is not Frame's", s.Automation.Name)
			}
		}
		got = append(got, r)
	}
	want := []row{
		{name: "confirm", answer: AnswerMatch, targets: []string{"released"}},
		{name: "confirm-choose", answer: AnswerMatch, targets: []string{"deployed_dev"}},
		{name: "first", matched: true, target: "released"},
		{name: "pick", answer: AnswerChoice, targets: []string{"deployed_dev", "released"}},
		{name: "second", matched: true, target: "deployed_prod"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("steps:\n got %+v\nwant %+v", got, want)
	}
}

// Validation refuses these, so one that got stored anyway must not fire.
func TestEvaluateNeverMatchesWithoutADecidedTarget(t *testing.T) {
	for _, then := range []model.AutomationThen{
		{Choose: []string{"deployed_dev", "released"}},
		{Choose: []string{}},
	} {
		if got := Evaluate([]model.Automation{auto("a", merged, nil, "", then)}, someEv, someTask); got != nil {
			t.Errorf("then %+v without a prompt: Evaluate = %+v, want nothing", then, got)
		}
	}
	if got := Evaluate([]model.Automation{auto("a", merged, nil, "p", model.AutomationThen{Choose: []string{}})}, someEv, someTask); got != nil {
		t.Errorf("a prompt with no target: Evaluate = %+v, want nothing", got)
	}
}
