package workflow

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/ns"
)

const (
	maxAutomations = 50
	maxPromptRunes = 2000
	maxChoices     = 5
)

var nameRE = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)

// Validate checks a project's workflows and automations against WL-REQ-149 and
// WL-REQ-1620. The error names the workflow or automation and what is wrong
// with it. What needs the database (open tasks naming a removed workflow) is
// the store's.
//
// An entry named default is refused as a redefinition (WL-REQ-145) unless it is
// the built-in workflow word for word: that is what a read answers for a
// project that chose nothing (WL-REQ-151), and writing a read back has to work.
// WithoutBuiltin then drops it.
func Validate(pw model.ProjectWorkflows) error {
	for _, name := range slices.Sorted(maps.Keys(pw.Workflows)) {
		if err := validateWorkflow(name, pw.Workflows[name]); err != nil {
			return fmt.Errorf("workflow %q: %w", name, err)
		}
	}
	if pw.Default == "" {
		return fmt.Errorf("default is required; write %q to keep the built-in workflow", DefaultName)
	}
	if !namesWorkflow(pw, pw.Default) {
		return fmt.Errorf("default %q names no workflow of this project", pw.Default)
	}
	if len(pw.Automations) > maxAutomations {
		return fmt.Errorf("%d automations, at most %d are allowed", len(pw.Automations), maxAutomations)
	}
	seen := map[string]bool{}
	for _, a := range pw.Automations {
		if err := validateAutomation(pw, a); err != nil {
			return fmt.Errorf("automation %q: %w", a.Name, err)
		}
		if seen[a.Name] {
			return fmt.Errorf("automation %q: the name is used twice", a.Name)
		}
		seen[a.Name] = true
	}
	return nil
}

func namesWorkflow(pw model.ProjectWorkflows, name string) bool {
	_, ok := pw.Workflows[name]
	return ok || name == DefaultName
}

// isBuiltin reports whether w is BuiltinWorkflow, its states in any order.
func isBuiltin(w model.Workflow) bool {
	return w.Description == "" && w.Transitions == nil &&
		slices.Equal(slices.Sorted(slices.Values(w.States)), slices.Sorted(slices.Values(model.TaskStates)))
}

// WithoutBuiltin returns a valid pw without its restated built-in workflow, the
// form that is stored.
func WithoutBuiltin(pw model.ProjectWorkflows) model.ProjectWorkflows {
	named := make(map[string]model.Workflow, len(pw.Workflows))
	for name, w := range pw.Workflows {
		if name != DefaultName {
			named[name] = w
		}
	}
	pw.Workflows = named
	return pw
}

// StillNamedError refuses a write that drops a workflow the open tasks in tasks
// name, each written "WL-1 (dataset)" (WL-REQ-149). The store and a dry run of
// the CLI share it, so both say the same.
func StillNamedError(tasks []string) error {
	return fmt.Errorf("open tasks still name a workflow this removes: %s; keep it, or give each task another with `lode task edit <id> --workflow <name>` (\"\" for the project's default)",
		strings.Join(tasks, ", "))
}

func checkName(name string) error {
	if !nameRE.MatchString(name) {
		return fmt.Errorf("a name is 1 to 40 characters of a-z, 0-9 and -")
	}
	return nil
}

// checkText refuses the one character a jsonb column cannot hold.
func checkText(field, s string) error {
	if strings.ContainsRune(s, 0) {
		return fmt.Errorf("the %s holds a NUL character", field)
	}
	return nil
}

func validateWorkflow(name string, w model.Workflow) error {
	if err := checkName(name); err != nil {
		return err
	}
	if name == DefaultName {
		if isBuiltin(w) {
			return nil
		}
		return fmt.Errorf("the name is reserved for the built-in workflow")
	}
	if err := checkText("description", w.Description); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, s := range w.States {
		if !IsState(s) {
			return fmt.Errorf("%q is not a task state (one of %s)", s, strings.Join(model.TaskStates, ", "))
		}
		if seen[s] {
			return fmt.Errorf("state %s is listed twice", s)
		}
		seen[s] = true
	}
	for _, s := range CoreStates {
		if !seen[s] {
			return fmt.Errorf("state %s is missing; every workflow has %s", s, strings.Join(CoreStates, ", "))
		}
	}
	for _, e := range w.Transitions {
		switch {
		case CoreEdge(e[0], e[1]):
			return fmt.Errorf("transition %s -> %s holds in every workflow and is not listed", e[0], e[1])
		case !EntryEdge(e[0], e[1]):
			return fmt.Errorf("transition %s -> %s is not one a workflow may declare", e[0], e[1])
		case !seen[e[0]] || !seen[e[1]]:
			return fmt.Errorf("transition %s -> %s names a state the workflow does not list", e[0], e[1])
		}
	}
	entries := Entries(w)
	for _, s := range w.States {
		if !IsCoreState(s) && !slices.ContainsFunc(entries, func(e Edge) bool { return e[1] == s }) {
			return fmt.Errorf("no transition leads to state %s", s)
		}
	}
	return nil
}

func validateAutomation(pw model.ProjectWorkflows, a model.Automation) error {
	if err := checkName(a.Name); err != nil {
		return err
	}
	if a.On.To == "" {
		return fmt.Errorf("on.to is required")
	}
	for _, s := range []string{a.On.To, a.On.From} {
		if s != "" && !IsState(s) {
			return fmt.Errorf("%q is not a task state", s)
		}
	}
	if a.When != nil {
		for _, k := range a.When.Kind {
			if !slices.Contains(ns.TaskKinds, k) {
				return fmt.Errorf("%q is not a task kind", k)
			}
		}
		for _, w := range a.When.Workflow {
			if !namesWorkflow(pw, w) {
				return fmt.Errorf("when.workflow %q names no workflow of this project", w)
			}
		}
	}
	if err := checkText("on.actor", a.On.Actor); err != nil {
		return err
	}
	if err := checkText("prompt", a.Prompt); err != nil {
		return err
	}
	if utf8.RuneCountInString(a.Prompt) > maxPromptRunes {
		return fmt.Errorf("the prompt is over %d characters", maxPromptRunes)
	}
	if a.Prompt != "" && strings.TrimSpace(a.Prompt) == "" {
		return fmt.Errorf("the prompt is blank")
	}
	if (a.Then.To != "") == (a.Then.Choose != nil) {
		return fmt.Errorf("then has exactly one of to and choose")
	}
	targets := Targets(a)
	if a.Then.Choose != nil {
		switch n := len(targets); {
		case n > maxChoices || n == 0:
			return fmt.Errorf("then.choose lists %d states, 2 to %d are allowed", n, maxChoices)
		case n == 1 && a.Prompt == "":
			return fmt.Errorf("then.choose with one state needs a prompt")
		case n > 1 && a.Prompt == "":
			return fmt.Errorf("then.choose needs a prompt to choose by")
		}
	}
	for i, to := range targets {
		switch {
		case !IsState(to):
			return fmt.Errorf("%q is not a task state", to)
		case slices.Contains(targets[:i], to):
			return fmt.Errorf("then.choose lists %s twice", to)
		case !CoreEdge(a.On.To, to) && !EntryEdge(a.On.To, to):
			return fmt.Errorf("a task cannot move %s -> %s in any workflow", a.On.To, to)
		}
	}
	return nil
}

// Targets returns the states an automation may move a task to.
func Targets(a model.Automation) []string {
	if a.Then.Choose != nil {
		return a.Then.Choose
	}
	return []string{a.Then.To}
}
