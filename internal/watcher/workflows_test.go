package watcher_test

import (
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/store"
	"github.com/sunstoneinstitute/worklode/internal/watcher"
	"github.com/sunstoneinstitute/worklode/internal/workflow"
)

// TestEvaluateWorkflowsSet covers review-on-workflow-change (WL-REQ-1617): one
// review per accepted change, naming what changed, unless one is already open.
func TestEvaluateWorkflowsSet(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change workflow.Diff
		open   string
		want   []string // lines of the body; nil = no mint
	}{
		{name: "nothing changed", change: workflow.Diff{OldDefault: "default", NewDefault: "default"}},
		{
			name:   "workflows and default",
			change: workflow.Diff{Workflows: []string{"dataset", "tooling"}, OldDefault: "default", NewDefault: "dataset"},
			want: []string{
				"- Workflows changed: dataset, tooling", "- Default workflow: dataset, was default", "- Automations: none",
			},
		},
		{
			name: "automations only",
			change: workflow.Diff{
				OldDefault: "default", NewDefault: "default",
				AutomationsAdded: []string{"a", "b"}, AutomationsRemoved: []string{"c"}, AutomationsChanged: []string{"d"},
				AutomationsReordered: true,
			},
			want: []string{
				"- Workflows changed: none", "- Automations: added a, b; removed c; changed d; order changed",
			},
		},
		{name: "review open", change: workflow.Diff{
			Workflows: []string{"dataset"}, WorkflowsAdded: []string{"dataset"}, AutomationsRemoved: []string{"r"},
		}, open: "WL-9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := watcher.Evaluate(watcher.Input{
				EventID: 7, EventType: store.TypeProjectWorkflowsSet, Project: "proj", Actor: "ada",
				WorkflowChange: tc.change, OpenReviewTask: tc.open, OpenReviewChange: 5,
			})
			switch {
			case tc.open != "":
				if len(got) != 1 || !got[0].Suppressed || got[0].NoteTask != tc.open {
					t.Fatalf("Evaluate() = %+v, want suppressed and noted on %s", got, tc.open)
				}
				if want := `ada changed the workflow again: added workflow "dataset", removed automation "r" (event 7)`; got[0].Note != want {
					t.Errorf("the note says %q, want %q", got[0].Note, want)
				}
			case tc.want == nil:
				if got != nil {
					t.Fatalf("Evaluate() = %+v, want nothing", got)
				}
			default:
				if len(got) != 1 || got[0].TaskKind != "review" || got[0].Title != "Review workflow change on proj" {
					t.Fatalf("Evaluate() = %+v, want one review of proj", got)
				}
				for _, line := range append(tc.want, "ada changed the workflows of project proj. The change is already in force.",
					"    lode project workflow proj --before 7 --json > before.json",
					"    lode project set workflow proj --file before.json") {
					if !strings.Contains(got[0].Body, line+"\n") {
						t.Errorf("body lacks the line %q:\n%s", line, got[0].Body)
					}
				}
				if tc.change.OldDefault == tc.change.NewDefault && strings.Contains(got[0].Body, "Default workflow") {
					t.Errorf("body names an unchanged default:\n%s", got[0].Body)
				}
			}
		})
	}
}

// TestWorkflowChangeReplayed: a second delivery of the change an open review was
// minted for is not noted on it as a further change.
func TestWorkflowChangeReplayed(t *testing.T) {
	got := watcher.Evaluate(watcher.Input{
		EventID: 7, EventType: store.TypeProjectWorkflowsSet, Project: "proj", Actor: "ada",
		WorkflowChange: workflow.Diff{Workflows: []string{"dataset"}}, OpenReviewTask: "WL-9", OpenReviewChange: 7,
	})
	if len(got) != 1 || !got[0].Suppressed || got[0].NoteTask != "" || got[0].Note != "" {
		t.Errorf("Evaluate() = %+v, want suppressed with nothing noted", got)
	}
}
