package workflow

import (
	"fmt"
	"maps"
	"slices"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// Warnings names what Validate accepts and is probably a mistake: a repo whose
// done_state the project's default workflow does not have (WL-REQ-149), so a
// task landing there never counts as done, and an automation no workflow of the
// project lets fire. pw is nil for a project that chose nothing.
func Warnings(pw *model.ProjectWorkflows, repos []model.RepoMapping) []string {
	if pw == nil {
		return nil
	}
	var out []string
	if w, ok := pw.Workflows[pw.Default]; ok {
		for _, r := range repos {
			if !slices.Contains(w.States, r.DoneState) {
				out = append(out, fmt.Sprintf(
					"repo %s is done at %s, which is not a state of the default workflow %q: work that lands there never counts as done",
					r.Repo, r.DoneState, pw.Default))
			}
		}
	}
	for _, a := range pw.Automations {
		governing := governingAny(*pw, a)
		for _, to := range Targets(a) {
			if !slices.ContainsFunc(governing, func(g Governing) bool {
				return g.enters(a.On.From, a.On.To) && g.Legal(a.On.To, to)
			}) {
				out = append(out, fmt.Sprintf(
					"automation %q can never move a task %s -> %s: no workflow it applies to lets a task enter %s and then make that move",
					a.Name, a.On.To, to, trigger(a.On)))
			}
		}
	}
	return out
}

// governingAny lists the workflows that may govern a task the automation looks
// at: the ones its when.workflow names, else every workflow of the project. The
// built-in one counts when it is the project's default or is named; a task can
// always choose it, which would make the warning say nothing.
func governingAny(pw model.ProjectWorkflows, a model.Automation) []Governing {
	names := slices.Sorted(maps.Keys(pw.Workflows))
	if pw.Default == DefaultName {
		names = append(names, DefaultName)
	}
	if a.When != nil && len(a.When.Workflow) > 0 {
		names = a.When.Workflow
	}
	out := make([]Governing, 0, len(names))
	for _, name := range names {
		out = append(out, Resolve(&pw, name))
	}
	return out
}

// enters reports whether a task under g can enter to, from the state from when
// it is not "".
func (g Governing) enters(from, to string) bool {
	if from != "" {
		return g.Legal(from, to)
	}
	return slices.ContainsFunc(model.TaskStates, func(s string) bool { return g.Legal(s, to) })
}

func trigger(on model.AutomationTrigger) string {
	if on.From == "" {
		return on.To
	}
	return fmt.Sprintf("%s from %s", on.To, on.From)
}
