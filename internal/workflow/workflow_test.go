package workflow

import (
	"slices"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// beforeWorkflows is a literal copy of the static transition table every
// project ran before workflows existed. It is the promise that a project which
// chose nothing behaves as it did, so it is not derived from anything.
var beforeWorkflows = map[Edge]bool{
	{"draft", "ready"}:                true,
	{"ready", "in_progress"}:          true,
	{"ready", "in_review"}:            true,
	{"in_progress", "in_review"}:      true,
	{"in_progress", "ready"}:          true,
	{"in_review", "in_progress"}:      true,
	{"ready", "merged"}:               true,
	{"in_progress", "merged"}:         true,
	{"in_review", "merged"}:           true,
	{"merged", "deployed_dev"}:        true,
	{"merged", "deployed_prod"}:       true,
	{"merged", "released"}:            true,
	{"deployed_dev", "deployed_prod"}: true,
	{"deployed_dev", "released"}:      true,
	{"draft", "abandoned"}:            true,
	{"ready", "abandoned"}:            true,
	{"in_progress", "abandoned"}:      true,
	{"in_review", "abandoned"}:        true,
	{"merged", "ready"}:               true,
	{"deployed_dev", "ready"}:         true,
	{"deployed_prod", "ready"}:        true,
	{"released", "ready"}:             true,
	{"abandoned", "ready"}:            true,
	{"ready", "completed"}:            true,
	{"in_progress", "completed"}:      true,
	{"in_review", "completed"}:        true,
	{"completed", "ready"}:            true,
}

func eachPair(f func(from, to string)) {
	for _, from := range append([]string{"", "invented"}, model.TaskStates...) {
		for _, to := range append([]string{"", "invented"}, model.TaskStates...) {
			f(from, to)
		}
	}
}

func core(extra ...string) []string { return append(slices.Clone(CoreStates), extra...) }

func TestBuiltinIsTheTableBeforeWorkflows(t *testing.T) {
	t.Parallel()
	for name, g := range map[string]Governing{
		"Builtin":              Builtin(),
		"nil project":          Resolve(nil, ""),
		"nil project override": Resolve(nil, "gone"),
	} {
		if g.Name != DefaultName {
			t.Errorf("%s is named %q, want %q", name, g.Name, DefaultName)
		}
		eachPair(func(from, to string) {
			if got, want := g.Legal(from, to), beforeWorkflows[Edge{from, to}]; got != want {
				t.Errorf("%s: %s -> %s legal = %v, want %v", name, from, to, got, want)
			}
		})
	}
	eachPair(func(from, to string) {
		if got, want := Known(from, to), beforeWorkflows[Edge{from, to}]; got != want {
			t.Errorf("Known(%s, %s) = %v, want %v", from, to, got, want)
		}
	})
}

// TestCoreEdgesLeadToCoreStates is the invariant of WL-REQ-143: a task can
// always leave its state along a core edge, and only a declared entry leads
// into an optional state.
func TestCoreEdgesLeadToCoreStates(t *testing.T) {
	t.Parallel()
	for _, from := range model.TaskStates {
		exit := false
		for _, to := range model.TaskStates {
			if CoreEdge(from, to) {
				exit = true
				if !IsCoreState(to) {
					t.Errorf("core edge %s -> %s enters an optional state", from, to)
				}
			}
			if EntryEdge(from, to) && IsCoreState(to) {
				t.Errorf("entry %s -> %s enters a core state", from, to)
			}
			if CoreEdge(from, to) && EntryEdge(from, to) {
				t.Errorf("%s -> %s is both core and declared", from, to)
			}
		}
		if !exit {
			t.Errorf("no core edge leaves %s", from)
		}
	}
}

func TestEntries(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		w    model.Workflow
		want []Edge
	}{
		"core only": {model.Workflow{States: core()}, nil},
		"implied among declared states": {
			model.Workflow{States: core("deployed_dev", "released")},
			[]Edge{{"merged", "deployed_dev"}, {"merged", "released"}, {"deployed_dev", "released"}},
		},
		"listed is the complete list": {
			model.Workflow{States: core("deployed_dev", "released"), Transitions: []Edge{{"merged", "released"}}},
			[]Edge{{"merged", "released"}},
		},
		"ready -> in_review is never implied": {
			model.Workflow{States: slices.Clone(model.TaskStates)}, entryTable,
		},
	} {
		if got := Entries(tc.w); !slices.Equal(got, tc.want) {
			t.Errorf("%s: Entries = %v, want %v", name, got, tc.want)
		}
	}
}

func TestResolve(t *testing.T) {
	t.Parallel()
	pw := &model.ProjectWorkflows{
		Default:   "service",
		Workflows: map[string]model.Workflow{"service": {States: core("in_review")}, "dataset": {States: core("released")}},
	}
	builtinDefault := &model.ProjectWorkflows{Default: DefaultName, Workflows: pw.Workflows}
	for _, tc := range []struct {
		pw             *model.ProjectWorkflows
		override, want string
	}{
		{pw, "", "service"},
		{pw, "dataset", "dataset"},
		{pw, "default", DefaultName},
		{pw, "removed", "service"},
		{builtinDefault, "", DefaultName},
		{builtinDefault, "removed", DefaultName},
		{builtinDefault, "service", "service"},
	} {
		if got := Resolve(tc.pw, tc.override).Name; got != tc.want {
			t.Errorf("Resolve(default %s, override %q) = %q, want %q", tc.pw.Default, tc.override, got, tc.want)
		}
	}
	dataset := Resolve(pw, "dataset")
	for _, e := range []Edge{{"in_progress", "in_review"}, {"ready", "in_review"}, {"merged", "deployed_dev"}} {
		if dataset.Legal(e[0], e[1]) {
			t.Errorf("dataset allows %v, which it does not declare", e)
		}
	}
	if !dataset.Legal("merged", "released") || !dataset.Legal("in_review", "merged") {
		t.Error("dataset refuses its own entry or a core exit from a state it does not have")
	}
}
