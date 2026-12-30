package workflow

import (
	"maps"
	"reflect"
	"slices"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// Diff is what differs between two versions of a project's workflows, by name:
// what the review task of WL-REQ-1617 lists.
type Diff struct {
	// Workflows are the workflows added, removed or redefined, sorted.
	Workflows []string
	// OldDefault and NewDefault are the two defaults, equal when it stands.
	OldDefault, NewDefault string
	AutomationsAdded       []string
	AutomationsRemoved     []string
	AutomationsChanged     []string
	// AutomationsReordered says the automations both versions have run in
	// another order, which the first-match rule makes a change of behaviour
	// (WL-REQ-1619).
	AutomationsReordered bool
}

// Empty reports whether the two versions say the same.
func (d Diff) Empty() bool {
	return len(d.Workflows) == 0 && d.OldDefault == d.NewDefault &&
		len(d.AutomationsAdded) == 0 && len(d.AutomationsRemoved) == 0 &&
		len(d.AutomationsChanged) == 0 && !d.AutomationsReordered
}

// Compare names what differs from one version of a project's workflows to the
// next. Both must have been decoded from JSON, so that an empty list and an
// absent one are the same value.
func Compare(from, to model.ProjectWorkflows) Diff {
	d := Diff{OldDefault: from.Default, NewDefault: to.Default}
	names := slices.AppendSeq(slices.Collect(maps.Keys(from.Workflows)), maps.Keys(to.Workflows))
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		a, inFrom := from.Workflows[name]
		b, inTo := to.Workflows[name]
		if inFrom != inTo || !reflect.DeepEqual(a, b) {
			d.Workflows = append(d.Workflows, name)
		}
	}
	old := byName(from.Automations)
	next := byName(to.Automations)
	var kept []string
	for _, a := range to.Automations {
		switch b, ok := old[a.Name]; {
		case !ok:
			d.AutomationsAdded = append(d.AutomationsAdded, a.Name)
		case !reflect.DeepEqual(a, b):
			d.AutomationsChanged = append(d.AutomationsChanged, a.Name)
		}
		if _, ok := old[a.Name]; ok {
			kept = append(kept, a.Name)
		}
	}
	var before []string
	for _, a := range from.Automations {
		if _, ok := next[a.Name]; ok {
			before = append(before, a.Name)
		} else {
			d.AutomationsRemoved = append(d.AutomationsRemoved, a.Name)
		}
	}
	d.AutomationsReordered = !slices.Equal(before, kept)
	return d
}

func byName(list []model.Automation) map[string]model.Automation {
	m := make(map[string]model.Automation, len(list))
	for _, a := range list {
		m[a.Name] = a
	}
	return m
}
