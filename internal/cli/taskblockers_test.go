package cli_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestBlockerTreeRender checks the two things the flat-to-nested rebuild can
// get wrong: a deeper node must indent under its Via and not under the root,
// and a node marked Cycle must not be expanded (its child is itself, so
// expanding it never terminates). WL-2 holds WL-1 by two edges, so it has a
// line each and is expanded once; WL-3 is held by plan ordering, which has no
// kind or source to print.
func TestBlockerTreeRender(t *testing.T) {
	var buf bytes.Buffer
	cli.BlockerTreeRender(&buf, model.BlockerTree{
		Root: "WL-1",
		Blockers: []model.BlockerNode{
			{ID: "WL-2", Title: "near", State: "ready", Via: "WL-1", Depth: 1, Kind: "buildDependsOn", Source: "plan"},
			{ID: "WL-2", Title: "near", State: "ready", Via: "WL-1", Depth: 1, Kind: "specDependsOn", Source: "manual"},
			{ID: "WL-3", Title: "far", State: "blocked", Via: "WL-2", Depth: 2},
			{ID: "WL-2", Title: "near", State: "ready", Via: "WL-3", Depth: 3, Cycle: true, Kind: "buildDependsOn", Source: "derived"},
		},
		BlockingPlans: []model.DocRef{{Slug: "a-plan", Title: "A plan", Status: "draft"}},
	})
	got := buf.String()

	want := []string{
		"WL-1 is blocked by:",
		"  WL-2  near  (ready)  build, plan",
		"  WL-2  near  (ready)  spec, manual",
		"    WL-3  far  (blocked)",
		"      WL-2  near  (ready)  build, derived  (cycle)",
		"and by plans:",
		"  a-plan  A plan  (draft)",
	}
	if lines := strings.Split(strings.TrimRight(got, "\n"), "\n"); len(lines) != len(want) {
		t.Fatalf("got %d lines, want %d:\n%s", len(lines), len(want), got)
	}
	for _, line := range want {
		if !strings.Contains(got, line+"\n") {
			t.Fatalf("missing line %q in:\n%s", line, got)
		}
	}

	// Only a deploy edge holds WL-1: it is not called blocked. WL-3, which
	// blocks WL-2, does not change that.
	buf.Reset()
	cli.BlockerTreeRender(&buf, model.BlockerTree{Root: "WL-1", Blockers: []model.BlockerNode{
		{ID: "WL-2", Title: "schema", State: "ready", Via: "WL-1", Depth: 1, Kind: "deployDependsOn", Source: "manual"},
		{ID: "WL-3", Title: "far", State: "ready", Via: "WL-2", Depth: 2, Kind: "buildDependsOn", Source: "plan"},
	}})
	if got, want := buf.String(), "WL-1 is not blocked, but its merge is held by:\n  WL-2  schema  (ready)  deploy, manual, holds the merge\n    WL-3  far  (ready)  build, plan\n"; got != want {
		t.Fatalf("deploy tree =\n%s\nwant\n%s", got, want)
	}

	// A draft plan blocks WL-1 and a deploy edge holds its merge.
	buf.Reset()
	cli.BlockerTreeRender(&buf, model.BlockerTree{Root: "WL-1", Blockers: []model.BlockerNode{
		{ID: "WL-2", Title: "schema", State: "ready", Via: "WL-1", Depth: 1, Kind: "deployDependsOn", Source: "manual"},
	}, BlockingPlans: []model.DocRef{{Slug: "a-plan", Title: "A plan", Status: "draft"}}})
	if got, want := buf.String(), "the merge of WL-1 is held by:\n  WL-2  schema  (ready)  deploy, manual, holds the merge\nand it is blocked by plans:\n  a-plan  A plan  (draft)\n"; got != want {
		t.Fatalf("deploy and plan tree =\n%s\nwant\n%s", got, want)
	}

	buf.Reset()
	cli.BlockerTreeRender(&buf, model.BlockerTree{Root: "WL-9"})
	if got := buf.String(); got != "nothing is blocking WL-9\n" {
		t.Fatalf("empty tree = %q", got)
	}
}

func TestBlockerForestRender(t *testing.T) {
	var buf bytes.Buffer
	cli.BlockerForestRender(&buf, model.BlockerForest{Trees: []model.BlockerTree{
		{Root: "WL-1", Blockers: []model.BlockerNode{
			{ID: "WL-2", Title: "one", State: "ready", Via: "WL-1", Depth: 1}}},
		{Root: "WL-5", Blockers: []model.BlockerNode{
			{ID: "WL-6", Title: "two", State: "ready", Via: "WL-5", Depth: 1}}},
	}})
	want := "WL-1 is blocked by:\n  WL-2  one  (ready)\n\nWL-5 is blocked by:\n  WL-6  two  (ready)\n"
	if got := buf.String(); got != want {
		t.Fatalf("forest =\n%q\nwant\n%q", got, want)
	}

	buf.Reset()
	cli.BlockerForestRender(&buf, model.BlockerForest{})
	if got := buf.String(); got != "nothing is blocked\n" {
		t.Fatalf("empty forest = %q", got)
	}
}
