package workflow

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// Warnings names what Validate accepts and is probably a mistake: a project
// whose work cannot reach the state where its repos count it as done
// (WL-REQ-149), open tasks the workflows leave without a way there, and an
// automation that can never act or will do less than it seems to. The sentences
// are for whoever runs the project, who need not write code.
//
// pw is nil for a project that chose nothing. That one gets no warning, and
// neither does one whose object says what the built-in workflow already does.
// open holds the project's open tasks; only id, state and workflow are read.
func Warnings(pw *model.ProjectWorkflows, repos []model.RepoMapping, open []model.Task) []string {
	if pw == nil {
		return nil
	}
	if own := WithoutBuiltin(*pw); own.Default == DefaultName && len(own.Workflows) == 0 && len(own.Automations) == 0 {
		return nil
	}
	out := repoWarnings(*pw, repos)
	out = append(out, taskWarnings(*pw, repos, open)...)
	for i, a := range pw.Automations {
		if j := slices.IndexFunc(pw.Automations[:i], func(b model.Automation) bool { return shadows(b, a) }); j >= 0 {
			out = append(out, shadowed(pw.Automations[j], a))
			continue
		}
		governing := governingAny(*pw, a)
		for _, to := range Targets(a) {
			if !slices.ContainsFunc(governing, func(g Governing) bool {
				return g.enters(a.On.From, a.On.To) && g.Legal(a.On.To, to)
			}) {
				out = append(out, fmt.Sprintf(
					"automation %q can never move a task %s -> %s: no workflow it applies to lets a task enter %s and then make that move",
					a.Name, a.On.To, to, trigger(a.On)))
				continue
			}
			switch {
			case to == "in_progress" && a.On.To == "ready":
				out = append(out, fmt.Sprintf(
					"automation %q starts a task only when somebody is assigned to it: a ready task with no assignee stays ready",
					a.Name))
			case to == "in_progress":
				out = append(out, fmt.Sprintf(
					"automation %q moves a task to in_progress only when somebody is working on it: one that has no assignee and is not claimed stays %s",
					a.Name, a.On.To))
			}
		}
	}
	return out
}

// shadows reports whether first, which stands above a, ends every pass that a
// could act in. An automation without a prompt ends each pass it matches in,
// also when the workflow then refuses its move (WL-REQ-156). With a prompt the
// model may say no, and the pass goes on.
func shadows(first, a model.Automation) bool {
	wider := func(of, than []string) bool {
		return len(of) == 0 || len(than) > 0 && !slices.ContainsFunc(than, func(v string) bool { return !slices.Contains(of, v) })
	}
	var of, than model.AutomationWhen
	if first.When != nil {
		of = *first.When
	}
	if a.When != nil {
		than = *a.When
	}
	return first.Prompt == "" && len(Targets(first)) == 1 &&
		first.On.To == a.On.To &&
		(first.On.From == "" || first.On.From == a.On.From) &&
		(first.On.Actor == "" || first.On.Actor == a.On.Actor) &&
		wider(of.Kind, than.Kind) && wider(of.Workflow, than.Workflow)
}

func shadowed(first, a model.Automation) string {
	taken := "every task it could act on"
	if first.On.Actor == "" && (first.When == nil || len(first.When.Kind)+len(first.When.Workflow) == 0) {
		taken = "every task that enters " + trigger(first.On)
	}
	return fmt.Sprintf("%q never acts: %q above it already takes %s", a.Name, first.Name, taken)
}

// repoWarnings looks at the default workflow, which is what most tasks follow.
func repoWarnings(pw model.ProjectWorkflows, repos []model.RepoMapping) []string {
	w, ok := pw.Workflows[pw.Default]
	if !ok {
		return nil
	}
	var out []string
	g := Resolve(&pw, "")
	for _, r := range repos {
		switch {
		case !slices.Contains(w.States, r.DoneState):
			out = append(out, fmt.Sprintf(
				"repo %s is done at %s, which is not a state of the default workflow %q: work that lands there never counts as done",
				r.Repo, r.DoneState, pw.Default))
		case !g.reaches("ready", r.DoneState):
			out = append(out, fmt.Sprintf(
				"repo %s is done at %s, and no step of the default workflow %q leads there: work that lands there never counts as done",
				r.Repo, r.DoneState, pw.Default))
		case model.DeliveryRanks[r.DoneState] > model.DeliveryRanks["deployed_dev"] &&
			g.reaches("ready", "deployed_dev") && !g.reaches("deployed_dev", r.DoneState):
			out = append(out, fmt.Sprintf(
				"the default workflow %q lets a deployment move a task to deployed_dev but has no step from there to %s, where repo %s counts work as done: such a task stays open until somebody closes it",
				pw.Default, r.DoneState, r.Repo))
		}
	}
	return out
}

// taskWarnings counts the open tasks that no pull request, deployment or
// release can bring to done any more. A task in a delivery state waits for a
// repo that counts work as done further on. Which of the project's repos it is
// the task does not say, so it is counted only when none of them can be reached.
// The built-in workflow is left out: it is what every task had before.
func taskWarnings(pw model.ProjectWorkflows, repos []model.RepoMapping, open []model.Task) []string {
	type group struct{ workflow, state string }
	stuck, off := map[group][]string{}, map[string][]string{}
	for _, t := range open {
		g := Resolve(&pw, t.Workflow)
		if g.Name == DefaultName {
			continue
		}
		if model.DeliveryRanks[t.State] > 0 {
			if ahead := doneAfter(repos, t.State); len(ahead) > 0 && !slices.ContainsFunc(ahead, func(done string) bool { return g.reaches(t.State, done) }) {
				k := group{g.Name, t.State}
				stuck[k] = append(stuck[k], t.ID)
			}
		} else if g.Name == t.Workflow && g.Name != pw.Default {
			off[g.Name] = append(off[g.Name], t.ID)
		}
	}
	var out []string
	keys := slices.SortedFunc(maps.Keys(stuck), func(a, b group) int {
		return cmp.Or(cmp.Compare(a.workflow, b.workflow), cmp.Compare(a.state, b.state))
	})
	for _, k := range keys {
		out = append(out, fmt.Sprintf(
			"%s at %s: workflow %q has no step from there to %s, so no deployment or release can close them any more. Close them by hand, or add the step",
			countTasks(stuck[k]), k.state, k.workflow, strings.Join(doneAfter(repos, k.state), " or ")))
	}
	for _, name := range slices.Sorted(maps.Keys(off)) {
		g := Resolve(&pw, name)
		for _, r := range repos {
			if !g.reaches("ready", r.DoneState) {
				out = append(out, fmt.Sprintf(
					"%s set to workflow %q, and no step of it leads to %s, where repo %s counts work as done: work on them that lands there never counts as done",
					countTasks(off[name]), name, r.DoneState, r.Repo))
			}
		}
	}
	return out
}

// doneAfter lists the states past state at which some repo counts work as done.
func doneAfter(repos []model.RepoMapping, state string) []string {
	var out []string
	for _, r := range repos {
		if model.DeliveryRanks[r.DoneState] > model.DeliveryRanks[state] {
			out = append(out, r.DoneState)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// countTasks says how many open tasks there are and names the first few.
func countTasks(ids []string) string {
	ids = slices.SortedFunc(slices.Values(ids), func(a, b string) int {
		return cmp.Or(cmp.Compare(len(a), len(b)), cmp.Compare(a, b))
	})
	const named = 5
	list := strings.Join(ids[:min(len(ids), named)], ", ")
	if len(ids) > named {
		list += ", ..."
	}
	if len(ids) == 1 {
		return "1 open task (" + list + ") is"
	}
	return fmt.Sprintf("%d open tasks (%s) are", len(ids), list)
}

// reaches reports whether g has steps from one state to the other that do not
// start the work over: every delivered state leads back to ready.
func (g Governing) reaches(from, to string) bool {
	seen := map[string]bool{from: true}
	for queue := []string{from}; len(queue) > 0; queue = queue[1:] {
		if queue[0] == to {
			return true
		}
		for _, next := range model.TaskStates {
			if next != "ready" && !seen[next] && g.Legal(queue[0], next) {
				seen[next] = true
				queue = append(queue, next)
			}
		}
	}
	return false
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
