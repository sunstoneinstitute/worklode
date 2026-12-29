package api

import (
	"context"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/mdrender"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/ns"
	"github.com/sunstoneinstitute/worklode/internal/store"
	"github.com/sunstoneinstitute/worklode/internal/ui"
)

// TestTaskPageRendersCallout is the full-page-path regression for WL-417's
// callout styling: a task body with a GitHub alert renders, end to end
// through mdrender -> taskView -> ui.Task, as the pinned
// <aside class="callout callout-KIND"><p class="callout-title"> markup
// inside .prose, not a plain blockquote. taskView's md may be nil (renders
// afresh, see its doc comment), so this needs neither a store nor an HTTP
// server.
func TestTaskPageRendersCallout(t *testing.T) {
	t.Parallel()
	task := &model.Task{ID: "WL-1", Project: "proj", Title: "t", Body: "> [!WARNING]\n> Read this first."}
	view := taskView(nil, mdrender.ProjectKeys{}, task, ui.CockpitProject{}, false, nil, nil, nil)

	var b strings.Builder
	if err := ui.Task(view).Render(context.Background(), &b); err != nil {
		t.Fatalf("render Task: %v", err)
	}
	body := b.String()
	for _, want := range []string{
		`<aside class="callout callout-warning">`,
		`<p class="callout-title">Warning</p>`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("rendered task page missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "<blockquote>") {
		t.Fatalf("callout rendered as a plain blockquote too:\n%s", body)
	}
}

// TestTaskPageRendersDetailsAndMark is the same full-page-path regression as
// TestTaskPageRendersCallout, for WL-433's .prose details/summary styling: a
// task body with raw <details><summary> and <mark> HTML must still reach the
// rendered page after mdrender's sanitiser, pinning the allowlist and the
// stylesheet's subjects (.prose details, .prose summary, .prose mark)
// together so a future allowlist change that would orphan those rules fails
// this test instead of shipping silently.
func TestTaskPageRendersDetailsAndMark(t *testing.T) {
	t.Parallel()
	task := &model.Task{ID: "WL-1", Project: "proj", Title: "t", Body: "<details><summary>More</summary>hidden</details>\n\n<mark>hot</mark>"}
	view := taskView(nil, mdrender.ProjectKeys{}, task, ui.CockpitProject{}, false, nil, nil, nil)

	var b strings.Builder
	if err := ui.Task(view).Render(context.Background(), &b); err != nil {
		t.Fatalf("render Task: %v", err)
	}
	body := b.String()
	for _, want := range []string{
		`<details><summary>More</summary>hidden</details>`,
		`<mark>hot</mark>`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("rendered task page missing %q:\n%s", want, body)
		}
	}
}

// TestActivitySummary is the derivation table the Activity card reads (WL-SPEC-80
// §8.9): one line per event kind, built from the allowlisted attributes
// alone. The event name is the row's own cell, so no summary repeats it —
// except for a kind this table does not model, where naming the event is the
// honest answer.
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

// TestTaskViewDependsOnEdges: an out edge of any blocking type names a
// prerequisite (Blocked by), an in edge a dependent (Blocks), and a pair joined
// by several types is listed once with its kinds.
func TestTaskViewDependsOnEdges(t *testing.T) {
	task := &model.Task{ID: "WL-2"}
	var out, in []store.Edge
	for _, typ := range ns.BlockingEdges {
		out = append(out, store.Edge{FromTask: "WL-2", ToTask: "WL-1", Type: typ})
		in = append(in, store.Edge{FromTask: "WL-3", ToTask: "WL-2", Type: typ})
	}
	// A deploy edge alone holds only the merge, so neither list names it.
	out = append(out, store.Edge{FromTask: "WL-2", ToTask: "WL-4", Type: "deployDependsOn"})
	in = append(in, store.Edge{FromTask: "WL-5", ToTask: "WL-2", Type: "deployDependsOn"})
	v := taskView(nil, mdrender.ProjectKeys{}, task, ui.CockpitProject{}, true, nil, out, in)
	if want := []ui.TaskDependency{{ID: "WL-1", Kinds: []string{"build", "spec"}}}; !reflect.DeepEqual(v.BlockedBy, want) {
		t.Errorf("BlockedBy = %v, want %v", v.BlockedBy, want)
	}
	if want := []ui.TaskDependency{{ID: "WL-3", Kinds: []string{"build", "spec"}}}; !reflect.DeepEqual(v.Blocks, want) {
		t.Errorf("Blocks = %v, want %v", v.Blocks, want)
	}
	var b strings.Builder
	if err := ui.Task(v).Render(context.Background(), &b); err != nil {
		t.Fatalf("render Task: %v", err)
	}
	if want := `<a href="/tasks/WL-1">WL-1</a> <span class="muted">(build, spec)</span>`; !strings.Contains(b.String(), want) {
		t.Errorf("task page lacks %s", want)
	}
}

// TestTaskPageListsInformedBy: the Edges card names the event that minted the
// task, by id and type, and says none for a task no event minted.
func TestTaskPageListsInformedBy(t *testing.T) {
	t.Parallel()
	render := func(task *model.Task, typ string) string {
		view := taskView(nil, mdrender.ProjectKeys{}, task, ui.CockpitProject{}, false, nil, nil, nil)
		view.InformedByType = typ
		var b strings.Builder
		if err := ui.Task(view).Render(context.Background(), &b); err != nil {
			t.Fatalf("render Task: %v", err)
		}
		return b.String()
	}
	html := render(&model.Task{ID: "WL-1", Project: "proj", Title: "t", InformedBy: 5764458}, "wl:DocumentAccepted")
	if !regexp.MustCompile(`Informed by:\s*event 5764458 <span class="muted">\(wl:DocumentAccepted\)</span>`).MatchString(html) {
		t.Errorf("task page lacks the informed-by row:\n%s", html)
	}
	html = render(&model.Task{ID: "WL-2", Project: "proj", Title: "t"}, "")
	if !regexp.MustCompile(`Informed by:\s*<span class="muted">none</span>`).MatchString(html) {
		t.Error("an unminted task's informed-by row does not say none")
	}
}

// TestTaskPageListsGoverningRules: the Edges card names each governing rule
// with its link, and marks a link made against an older rule version.
func TestTaskPageListsGoverningRules(t *testing.T) {
	t.Parallel()
	task := &model.Task{ID: "WL-1", Project: "proj", Title: "t"}
	view := taskView(nil, mdrender.ProjectKeys{}, task, ui.CockpitProject{}, false, nil, nil, nil)
	view.GovernedBy = []model.TaskGovernance{
		{Rule: "WL-REQ-12", RuleVersion: 1, Current: 3, Heading: "Leases", Source: "plan", URL: "/projects/proj/rule/12"},
		{Rule: "WL-RULE-46", RuleVersion: 2, Current: 2, Heading: "One actor per person", Source: "invariant", URL: "/projects/proj/rule/46"},
	}
	var b strings.Builder
	if err := ui.Task(view).Render(context.Background(), &b); err != nil {
		t.Fatalf("render Task: %v", err)
	}
	html := b.String()
	for _, want := range []string{`href="/projects/proj/rule/12"`, ">WL-REQ-12<", "(v1, rule now v3)", `href="/projects/proj/rule/46"`, ">WL-RULE-46<"} {
		if !strings.Contains(html, want) {
			t.Errorf("task page lacks %q", want)
		}
	}
	if strings.Contains(html, "rule now v2") {
		t.Error("a current link is marked as behind")
	}
}

// TestDocEdgeRowsCoversRule pins that a covers edge to a rule names the rule:
// unarranged, it has no far document and rendered with an empty label.
func TestDocEdgeRowsCoversRule(t *testing.T) {
	rows := docEdgeRows([]model.DocEdge{
		{Type: "covers", ToRule: "WL-REQ-1862"},
		{Type: "covers", ToRule: "WL-REQ-1824", ToDoc: 88, ToKey: "WL", ToSlug: "mcp", ToKind: "spec", ToNumber: 88, ToAnchor: "sec-4"},
	}, mdrender.ProjectKeys{})
	if rows[0].Label != "WL-REQ-1862" || rows[0].URL != "/WL-REQ-1862" {
		t.Errorf("unarranged rule: got %q %q", rows[0].Label, rows[0].URL)
	}
	if !strings.HasPrefix(rows[1].Label, "WL-REQ-1824 (") || !strings.Contains(rows[1].Label, "#sec-4") || rows[1].URL != "/WL-REQ-1824" {
		t.Errorf("arranged rule: got %q %q", rows[1].Label, rows[1].URL)
	}
}
