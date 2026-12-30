package api

import (
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// TestActivitySummary is the derivation table the Activity card reads: one
// line per event kind, built from the allowlisted attributes alone. The event
// name is the row's own cell, so no summary repeats it — except for a kind this
// table does not model, where naming the event is the honest answer.
func TestActivitySummary(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	cases := []struct {
		name string
		row  model.TaskActivity
		want string
	}{
		{"tool result ok", model.TaskActivity{
			Event: "claude_code.tool_result",
			Attrs: model.ActivityAttrs{ToolName: "Bash", Success: &yes, DurationMS: 1234},
		}, "Bash ok 1.2s"},
		{"tool result failed names the error type", model.TaskActivity{
			Event: "claude_code.tool_result",
			Attrs: model.ActivityAttrs{ToolName: "Edit", Success: &no, DurationMS: 340, ErrorType: "string_not_found"},
		}, "Edit failed 340ms string_not_found"},
		{"tool result with no success recorded omits it", model.TaskActivity{
			Event: "claude_code.tool_result",
			Attrs: model.ActivityAttrs{ToolName: "Read"},
		}, "Read"},
		{"tool decision", model.TaskActivity{
			Event: "claude_code.tool_decision",
			Attrs: model.ActivityAttrs{ToolName: "Bash", DecisionType: "accept", DecisionSource: "config"},
		}, "Bash accept config"},
		{"api request", model.TaskActivity{
			Event: "claude_code.api_request",
			Attrs: model.ActivityAttrs{Model: "claude-opus-4", Attempt: 2},
		}, "claude-opus-4 attempt 2"},
		{"api request on the first attempt says nothing about it", model.TaskActivity{
			Event: "claude_code.api_request",
			Attrs: model.ActivityAttrs{Model: "claude-opus-4", Attempt: 1},
		}, "claude-opus-4"},
		{"api error", model.TaskActivity{
			Event: "claude_code.api_error",
			Attrs: model.ActivityAttrs{StatusCode: 529, Error: "overloaded", Attempt: 3},
		}, "529 overloaded attempt 3"},
		{"user prompt", model.TaskActivity{
			Event: "claude_code.user_prompt",
			Attrs: model.ActivityAttrs{PromptLength: 412, CommandName: "lode:work"},
		}, "412 chars lode:work"},
		{"assistant response", model.TaskActivity{
			Event: "claude_code.assistant_response",
			Attrs: model.ActivityAttrs{Model: "claude-opus-4", ResponseLength: 2048},
		}, "claude-opus-4 2048 chars"},
		{"an event this table does not model names itself", model.TaskActivity{
			Event: "claude_code.something_new",
		}, "claude_code.something_new"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := activitySummary(c.row); got != c.want {
				t.Fatalf("activitySummary = %q, want %q", got, c.want)
			}
		})
	}
}

func ciRunAt(workflow string, started time.Time) store.CIRun {
	return store.CIRun{Workflow: workflow, Status: "in_progress", StartedAt: started}
}

// ciRunDone builds a completed CIRun for one workflow with the given
// conclusion, started at the given time.
func ciRunDone(workflow, conclusion string, started time.Time) store.CIRun {
	return store.CIRun{Workflow: workflow, Status: "completed", Conclusion: strPtr(conclusion), StartedAt: started}
}

func TestPRCIState(t *testing.T) {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		runs []store.CIRun
		want string
	}{
		{"no runs", nil, ""},
		{"single run still queued", []store.CIRun{ciRunAt("ci", t0)}, "running"},
		{"single run completed success", []store.CIRun{ciRunDone("ci", "success", t0)}, "passed"},
		{"single run completed skipped", []store.CIRun{ciRunDone("ci", "skipped", t0)}, "passed"},
		{"single run completed neutral", []store.CIRun{ciRunDone("ci", "neutral", t0)}, "passed"},
		{"single run completed failure", []store.CIRun{ciRunDone("ci", "failure", t0)}, "failed"},
		{
			"two workflows both passed",
			[]store.CIRun{ciRunDone("build", "success", t0), ciRunDone("lint", "success", t0)},
			"passed",
		},
		{
			"two workflows, one still running beats the other's failure",
			[]store.CIRun{ciRunDone("build", "failure", t0), ciRunAt("lint", t0)},
			"running",
		},
		{
			"two workflows, one failed beats the other's success",
			[]store.CIRun{ciRunDone("build", "failure", t0), ciRunDone("lint", "success", t0)},
			"failed",
		},
		{
			// checkLabel/prCIState both roll up the newest run per workflow;
			// an older failure on the same workflow that has since passed
			// must not resurrect a "failed" verdict.
			"a rerun on the same workflow supersedes its earlier failure",
			[]store.CIRun{
				ciRunDone("build", "failure", t0),
				ciRunDone("build", "success", t0.Add(time.Hour)),
			},
			"passed",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := prCIState(tc.runs); got != tc.want {
				t.Errorf("prCIState(%v) = %q, want %q", tc.runs, got, tc.want)
			}
		})
	}
}

func strPtr(s string) *string { return &s }
