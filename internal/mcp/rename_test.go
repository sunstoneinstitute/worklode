package mcp_test

import (
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestRenameTool: a dry run changes nothing; a rename moves the task,
// rewrites a citation and keeps the old id resolving; a taken ref is a
// conflict and a missing target invalid (WL-REQ-1945).
func TestRenameTool(t *testing.T) {
	f := newFixture(t)
	cs := f.connect(t, f.alice, oldProtocol, nil)
	h := handleOf(t, call(t, cs, "project_use", map[string]any{"project": "WL", "confirmed": true}))
	api := f.client(f.alice)
	ctx := t.Context()

	target, _, err := api.CreateTask(ctx, model.CreateTaskInput{Project: "worklode", Title: "Target", Priority: "high", Kind: "feature"})
	if err != nil {
		t.Fatal(err)
	}
	src, _, err := api.CreateTask(ctx, model.CreateTaskInput{Project: "worklode", Title: "Source", Priority: "high", Kind: "feature",
		Body: model.Markdown("Needs " + target.ID + " first.")})
	if err != nil {
		t.Fatal(err)
	}
	body := func() string {
		t.Helper()
		got, _, err := api.GetTask(ctx, src.ID)
		if err != nil {
			t.Fatal(err)
		}
		return string(got.Body)
	}

	res := call(t, cs, "rename", map[string]any{"project": h, "ref": target.ID, "to": "WL-40", "dry_run": true})
	if res.IsError || !strings.HasPrefix(text(res, 0), "Would rename "+target.ID+" to WL-40, rewriting 1 citations.") {
		t.Fatalf("dry run = %q", text(res, 0))
	}
	if !strings.Contains(body(), "Needs "+target.ID+" first.") {
		t.Fatalf("a dry run wrote: %q", body())
	}

	// A spoken ref resolves against the handle's project.
	res = call(t, cs, "rename", map[string]any{"project": h, "ref": "task " + strings.TrimPrefix(target.ID, "WL-"), "to": "WL-40"})
	if res.IsError || !strings.HasPrefix(text(res, 0), "Renamed "+target.ID+" to WL-40") {
		t.Fatalf("rename = %q", text(res, 0))
	}
	if got := body(); !strings.Contains(got, "Needs WL-40 first.") {
		t.Errorf("citation = %q", got)
	}
	if got, _, err := api.GetTask(ctx, target.ID); err != nil || got.ID != "WL-40" {
		t.Errorf("old id resolves to %+v, %v", got, err)
	}

	if res = call(t, cs, "rename", map[string]any{"project": h, "ref": src.ID, "to": "WL-40"}); !res.IsError {
		t.Fatalf("taken ref = %q", text(res, 0))
	}
	if n := f.count(t, "rename", "conflict"); n != 1 {
		t.Errorf("conflict count = %v", n)
	}
	if res = call(t, cs, "rename", map[string]any{"project": h, "ref": src.ID}); !res.IsError {
		t.Fatalf("no target = %q", text(res, 0))
	}
	if n := f.count(t, "rename", "invalid"); n != 1 {
		t.Errorf("invalid count = %v", n)
	}
}
