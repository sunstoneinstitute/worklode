package cmd

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// setupDocProgress stands up a stub backbone answering the progress route
// with p, plus a repo whose config scopes commands to project "proj". No
// store is involved: the derivation is tested in internal/progress, and what
// this file is about is the command's rendering and its --json passthrough.
func setupDocProgress(t *testing.T, p model.ProjectProgress) *string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(filepath.Join(repo, ".worklode"), 0o755); err != nil {
		t.Fatalf("mkdir repo config dir: %v", err)
	}
	cfg := "current_project = \"proj\"\nproject_key = \"WL\"\n"
	if err := os.WriteFile(filepath.Join(repo, ".worklode", "config.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatalf("write repo config: %v", err)
	}
	t.Chdir(repo)

	var asked string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/projects/{id}/progress", func(w http.ResponseWriter, r *http.Request) {
		asked = r.PathValue("id")
		if by := r.URL.Query().Get("by"); by != model.ProgressBySpec {
			asked += " by " + by
		}
		writeTestJSON(t, w, p)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	t.Setenv("LODE_SERVER", ts.URL)
	t.Setenv("LODE_TOKEN", "test-token")
	return &asked
}

// oneActiveSpec is a project whose single spec is under way: three sections
// built, one in progress, one bound — which is not owed and so is not counted
// (WL-REQ-1335).
func oneActiveSpec() model.ProjectProgress {
	return model.ProjectProgress{
		Project: "proj",
		Counts:  model.ProgressCounts{Active: 1},
		Bar: []model.ProgressSlice{
			{State: "built", Count: 3}, {State: "in_progress", Count: 1},
		},
		Groups: []model.ProgressGroup{
			{Key: "active", Specs: []model.ProgressSpec{{
				Doc: 66, Ref: "WL-SPEC-66", Title: "The project Progress page",
				Group:  "active",
				Next:   model.ProgressAct{Kind: "in_progress", Text: "2 open task(s) in WL-PLAN-9"},
				Counts: []model.ProgressSlice{{State: "your_turn", Count: 1}, {State: "idle", Count: 1}},
				Sections: []model.ProgressSection{
					{Anchor: "sec-1", State: "built"},
					{Anchor: "sec-2", State: "built"},
					{Anchor: "sec-3", State: "built"},
					{Anchor: "sec-4", State: "in_progress"},
					{Anchor: "sec-5", State: "bound"},
				},
			}}},
			{Key: "planning"}, {Key: "no_record"}, {Key: "built"},
		},
	}
}

// TestDocProgressTable is the human rendering: the group header, the spec's
// row with its state counts and next act, and no empty group heading. The
// project comes from the checkout's config, so nothing has to name it.
func TestDocProgressTable(t *testing.T) {
	asked := setupDocProgress(t, oneActiveSpec())

	out, err := runLode(t, "doc", "progress")
	if err != nil {
		t.Fatalf("doc progress: %v\noutput: %s", err, out)
	}
	if *asked != "proj" {
		t.Errorf("progress read for project %q, want proj", *asked)
	}
	if !strings.Contains(out, "Active · 1") {
		t.Errorf("output = %q, want the Active group header", out)
	}
	if !hasLine(out, "WL-SPEC-66", "The project Progress page",
		"built 3 · in progress 1", "2 open task(s) in WL-PLAN-9 · 1 your turn · 1 idle") {
		t.Errorf("output = %q, want one row for WL-SPEC-66", out)
	}
	// A group with no spec is not printed at all, heading included.
	if strings.Contains(out, "Needs planning") || strings.Contains(out, "No execution record") {
		t.Errorf("output = %q, want empty groups omitted", out)
	}
	// WL-REQ-339 forbids a completion percentage, so the table shows none.
	if strings.Contains(out, "%") {
		t.Errorf("output = %q, want no percentage anywhere", out)
	}
}

// TestDocProgressByUserStory: --by userstory asks for the user stories and
// prints them like specs, the requirements outside every one last. Any other
// value, and the flag beside a spec, are refused before anything is asked.
func TestDocProgressByUserStory(t *testing.T) {
	asked := setupDocProgress(t, model.ProjectProgress{Project: "proj", Groups: []model.ProgressGroup{
		{Key: "active"},
		{Key: "planning", UserStories: []model.ProgressUserStory{{
			Ref: "WL-US-7", Title: "Export", Next: model.ProgressAct{Kind: "unplanned", Text: "no requirement builds it"},
		}}},
		{Key: "no_user_story", UserStories: []model.ProgressUserStory{{
			Title: "Requirements outside every user story", Next: model.ProgressAct{Kind: "unplanned", Text: "1 requirement unplanned"},
			Sections: []model.ProgressSection{{Rule: "WL-REQ-4", State: "unplanned"}},
		}}},
	}})
	out, err := runLode(t, "doc", "progress", "--by", "userstory")
	if err != nil {
		t.Fatalf("doc progress --by userstory: %v\noutput: %s", err, out)
	}
	if *asked != "proj by userstory" {
		t.Errorf("asked for %q", *asked)
	}
	if !strings.Contains(out, "Needs planning · 1") || !hasLine(out, "WL-US-7", "Export", "-", "no requirement builds it") {
		t.Errorf("output = %q, want the user story under Needs planning", out)
	}
	if !strings.Contains(out, "No user story  (requirements no user story asks for)") || !hasLine(out, "-", "Requirements outside every user story", "unplanned 1", "1 requirement unplanned") {
		t.Errorf("output = %q, want the rest at the end", out)
	}

	*asked = ""
	for _, args := range [][]string{{"--by", "kind"}, {"--by", "userstory", "WL-SPEC-66"}} {
		if out, err := runLode(t, append([]string{"doc", "progress"}, args...)...); err == nil {
			t.Errorf("doc progress %v succeeded: %s", args, out)
		}
	}
	if *asked != "" {
		t.Errorf("a refused command asked for %q", *asked)
	}
}

// TestDocProgressJSON is the agent's read: --json echoes the response body
// rather than a re-encoding of the rendered table.
func TestDocProgressJSON(t *testing.T) {
	setupDocProgress(t, oneActiveSpec())

	out, err := runLode(t, "doc", "progress", "--json")
	if err != nil {
		t.Fatalf("doc progress --json: %v\noutput: %s", err, out)
	}
	for _, want := range []string{`"project":"proj"`, `"ref":"WL-SPEC-66"`, `"state":"bound"`} {
		if !strings.Contains(strings.ReplaceAll(out, " ", ""), want) {
			t.Errorf("--json output = %q, want it to carry %s", out, want)
		}
	}
}

// setupSpecProgress is setupDocProgress for one spec: the stub resolves
// WL-SPEC-66 to doc 66 and answers its progress route with sp. Any other ref
// is a 404.
func setupSpecProgress(t *testing.T, sp model.SpecProgress) {
	t.Helper()
	setupDocProgress(t, model.ProjectProgress{})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/docs/resolve", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("ref") != "WL-SPEC-66" {
			w.WriteHeader(http.StatusNotFound)
			writeTestJSON(t, w, model.ErrorResponse{Error: "not found"})
			return
		}
		writeTestJSON(t, w, model.Doc{ID: 66, Kind: "spec"})
	})
	mux.HandleFunc("GET /api/v1/docs/66/progress", func(w http.ResponseWriter, r *http.Request) {
		writeTestJSON(t, w, sp)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	t.Setenv("LODE_SERVER", ts.URL)
}

// twoPlanSpec is a spec whose second plan waits on its first. The first plan
// has a landed task, a failing one and one the reader may not see.
func twoPlanSpec() model.SpecProgress {
	return model.SpecProgress{
		Doc: 66, Ref: "WL-SPEC-66", Title: "The project Progress page", Status: "accepted",
		Next:     model.ProgressAct{Kind: "in_progress", Text: "3 open task(s) in WL-PLAN-9, WL-PLAN-10"},
		Sections: []model.ProgressSection{{Anchor: "sec-1", Rule: "WL-REQ-1", State: "in_progress"}},
		Plans: []model.ProgressPlan{
			{Ref: "WL-PLAN-9", Title: "First plan", State: "in_progress", Landed: 1, Open: 2, Tasks: []model.ProgressTask{
				{ID: "WL-1", Title: "Landed one", Class: "landed"},
				{ID: "WL-2", Title: "Failing one", Class: "active", Stall: "failing", PR: 12},
			}},
			{Ref: "WL-PLAN-10", Title: "Second plan", State: "not_started", BlockedBy: []string{"WL-PLAN-9"}, Open: 1,
				Tasks: []model.ProgressTask{{ID: "WL-4", Title: "Waits", Class: "unstarted", Stall: "your_turn"}}},
		},
		Counts: []model.ProgressSlice{{State: "your_turn", Count: 1}, {State: "failing", Count: 1}, {State: "idle", Count: 1}},
	}
}

// TestDocProgressSpec is the human form of one spec: one line per plan with
// its tasks indented, reasons in words, and the withheld task counted.
func TestDocProgressSpec(t *testing.T) {
	setupSpecProgress(t, twoPlanSpec())

	out, err := runLode(t, "doc", "progress", "WL-SPEC-66")
	if err != nil {
		t.Fatalf("doc progress WL-SPEC-66: %v\noutput: %s", err, out)
	}
	for _, line := range [][]string{
		{"1 your turn · 1 failing · 1 idle"},
		{"WL-PLAN-9", "First plan", "in progress"},
		{"WL-1", "Landed one", "landed"},
		{"WL-2", "Failing one", "failing", "PR #12"},
		{"1 more task(s) you may not read"},
		{"WL-PLAN-10", "Second plan", "not started", "blocked by WL-PLAN-9"},
		{"WL-4", "Waits", "your turn"},
	} {
		if !hasLine(out, line...) {
			t.Errorf("output = %q, want a line %q", out, line)
		}
	}
	if strings.Index(out, "WL-PLAN-9") > strings.Index(out, "WL-PLAN-10") {
		t.Errorf("output = %q, want WL-PLAN-9 before WL-PLAN-10", out)
	}
	if !strings.Contains(out, "\n  WL-2") {
		t.Errorf("output = %q, want tasks indented under their plan", out)
	}
}

// TestDocProgressSpecJSON echoes the response body.
func TestDocProgressSpecJSON(t *testing.T) {
	setupSpecProgress(t, twoPlanSpec())

	out, err := runLode(t, "doc", "progress", "WL-SPEC-66", "--json")
	if err != nil {
		t.Fatalf("doc progress --json: %v\noutput: %s", err, out)
	}
	for _, want := range []string{`"ref":"WL-SPEC-66"`, `"stall":"failing"`, `"pr":12`, `"blocked_by":["WL-PLAN-9"]`, `"rule":"WL-REQ-1"`} {
		if !strings.Contains(strings.ReplaceAll(out, " ", ""), want) {
			t.Errorf("--json output = %q, want it to carry %s", out, want)
		}
	}
}

// TestDocProgressSpecUnknownRef exits non-zero on a ref that names nothing.
func TestDocProgressSpecUnknownRef(t *testing.T) {
	setupSpecProgress(t, twoPlanSpec())

	if out, err := runLode(t, "doc", "progress", "WL-SPEC-404"); err == nil {
		t.Fatalf("doc progress WL-SPEC-404 succeeded, want an error; output: %s", out)
	}
}
