// Package workflow holds the rules of WL-SPEC-76 section 8 as pure functions:
// the state vocabulary, the core edges, the entry table, which workflow
// governs a task, and what a stored object must satisfy. It has no store, HTTP
// or clock, so internal/store guards transitions with it and cmd/lode, which
// may not import internal/store, validates a file with the same code.
package workflow

import (
	"slices"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// DefaultName is the reserved name of the built-in workflow (WL-REQ-145).
const DefaultName = "default"

// Edge is one directed move between two states.
type Edge = model.WorkflowTransition

// CoreStates are the states every workflow declares (WL-REQ-143).
var CoreStates = []string{"draft", "ready", "in_progress", "merged", "completed", "abandoned"}

// coreEdges are legal in every workflow, whatever it declares (WL-REQ-143).
var coreEdges = map[Edge]bool{
	{"draft", "ready"}:           true,
	{"ready", "in_progress"}:     true,
	{"in_progress", "ready"}:     true,
	{"in_review", "in_progress"}: true,

	{"ready", "merged"}:       true,
	{"in_progress", "merged"}: true,
	{"in_review", "merged"}:   true,

	{"ready", "completed"}:       true,
	{"in_progress", "completed"}: true,
	{"in_review", "completed"}:   true,

	{"draft", "abandoned"}:       true,
	{"ready", "abandoned"}:       true,
	{"in_progress", "abandoned"}: true,
	{"in_review", "abandoned"}:   true,

	{"merged", "ready"}:        true,
	{"completed", "ready"}:     true,
	{"deployed_dev", "ready"}:  true,
	{"deployed_prod", "ready"}: true,
	{"released", "ready"}:      true,
	{"abandoned", "ready"}:     true,
}

// entryTable is every entry into an optional state a workflow may declare
// (WL-REQ-144).
var entryTable = []Edge{
	{"in_progress", "in_review"},
	{"merged", "deployed_dev"},
	{"merged", "deployed_prod"},
	{"deployed_dev", "deployed_prod"},
	{"merged", "released"},
	{"deployed_dev", "released"},
}

// builtinOnly is legal in the built-in workflow alone: `lode review add
// --allow-ready` opens a change review over a ready task (WL-REQ-84,
// WL-REQ-1324). WL-REQ-144 leaves it out of the entries a project may declare.
var builtinOnly = Edge{"ready", "in_review"}

// IsState reports whether s is in the global state vocabulary (WL-RULE-142).
func IsState(s string) bool { return slices.Contains(model.TaskStates, s) }

// IsCoreState reports whether s is mandatory in every workflow.
func IsCoreState(s string) bool { return slices.Contains(CoreStates, s) }

// CoreEdge reports whether from -> to is legal in every workflow.
func CoreEdge(from, to string) bool { return coreEdges[Edge{from, to}] }

// EntryEdge reports whether from -> to is an entry a workflow may declare.
func EntryEdge(from, to string) bool { return slices.Contains(entryTable, Edge{from, to}) }

// Governing is the workflow that governs one task.
type Governing struct {
	Name    string
	entries []Edge
}

// Builtin returns the workflow every project runs until it chooses its own.
func Builtin() Governing {
	return Governing{Name: DefaultName, entries: append(slices.Clone(entryTable), builtinOnly)}
}

// Resolve names the workflow governing a task (WL-REQ-147): the task's own
// override when it names one that exists, else the project's default, else the
// built-in. pw is nil for a project that chose nothing.
func Resolve(pw *model.ProjectWorkflows, taskWorkflow string) Governing {
	if pw == nil {
		return Builtin()
	}
	for _, name := range []string{taskWorkflow, pw.Default} {
		if name == DefaultName {
			return Builtin()
		}
		if w, ok := pw.Workflows[name]; ok {
			return Governing{Name: name, entries: Entries(w)}
		}
	}
	return Builtin()
}

// Declares reports whether from -> to is an entry this workflow declares.
func (g Governing) Declares(from, to string) bool {
	return slices.Contains(g.entries, Edge{from, to})
}

// Legal is the membership half of the guard (WL-REQ-146).
func (g Governing) Legal(from, to string) bool {
	return CoreEdge(from, to) || g.Declares(from, to)
}

// Known reports whether from -> to is legal in some workflow, which is what
// tells an undeclared move from an impossible one.
func Known(from, to string) bool {
	return CoreEdge(from, to) || EntryEdge(from, to) || Edge{from, to} == builtinOnly
}

// Entries returns the entries w declares: its own list when it has one, else
// every table entry among its states (WL-REQ-144).
func Entries(w model.Workflow) []Edge {
	if w.Transitions != nil {
		return slices.Clone(w.Transitions)
	}
	var out []Edge
	for _, e := range entryTable {
		if slices.Contains(w.States, e[0]) && slices.Contains(w.States, e[1]) {
			out = append(out, e)
		}
	}
	return out
}

// BuiltinWorkflow is the built-in default in its stored form, for a reader of
// a project that chose nothing (WL-REQ-151).
func BuiltinWorkflow() model.Workflow {
	return model.Workflow{States: slices.Clone(model.TaskStates)}
}
