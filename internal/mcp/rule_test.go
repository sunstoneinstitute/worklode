package mcp_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func TestRuleTools(t *testing.T) {
	f := newFixture(t)
	cs := f.connect(t, f.alice, oldProtocol, nil)
	h := handleOf(t, call(t, cs, "project_use", map[string]any{"project": "WL", "confirmed": true}))
	api := f.client(f.alice)
	ctx := t.Context()

	add := func(heading, kind string) string {
		t.Helper()
		res := call(t, cs, "rule_add", map[string]any{"project": h, "heading": heading, "body": "Body of " + heading + ".", "kind": kind})
		if res.IsError || !strings.HasPrefix(text(res, 0), "Added the draft") {
			t.Fatalf("rule_add = %+v", res.Content)
		}
		return strings.TrimSuffix(strings.Fields(text(res, 0))[4], ":")
	}
	a := add("First rule", "")
	b := add("Second rule", "invariants")
	c := add("Third rule", "principle")
	if got, _, err := api.GetRule(ctx, b); err != nil || got.Kind != "invariant" || got.Status != "draft" {
		t.Fatalf("added = %+v, %v", got, err)
	}
	if res := call(t, cs, "rule_add", map[string]any{"project": h, "heading": "x", "body": "y", "kind": "bug"}); !res.IsError {
		t.Fatalf("rule_add bug = %+v", res.Content)
	}
	// A user story is a rule kind, and capability is none (WL-REQ-1642).
	res := call(t, cs, "rule_add", map[string]any{"project": h, "heading": "Sign in", "body": "y", "kind": "userstory"})
	if res.IsError || text(res, 0) != "Added the draft user story WL-US-4: Sign in." {
		t.Errorf("rule_add userstory = %+v", res.Content)
	}
	if res = call(t, cs, "show", map[string]any{"project": h, "ref": "user story four"}); res.IsError || text(res, 0) != "WL-US-4 is the draft user story Sign in." {
		t.Errorf("show user story four = %+v", res.Content)
	}
	if res = call(t, cs, "rule_add", map[string]any{"project": h, "heading": "x", "body": "y", "kind": "capability"}); !res.IsError || !strings.Contains(text(res, 0), "userstory") {
		t.Errorf("rule_add capability = %+v, want a refusal listing the kinds", res.Content)
	}

	res = call(t, cs, "rule_list", map[string]any{"project": h})
	if res.IsError || !strings.Contains(text(res, 1), "Second rule") {
		t.Fatalf("rule_list = %+v", res.Content)
	}

	// Edit keeps the heading when only the body is given.
	res = call(t, cs, "rule_edit", map[string]any{"project": h, "id": a, "body": "New body."})
	if res.IsError {
		t.Fatalf("rule_edit = %+v", res.Content)
	}
	if got, _, _ := api.GetRule(ctx, a); got.Heading != "First rule" || !strings.Contains(string(got.Body), "New body.") {
		t.Fatalf("edited = %+v", got)
	}

	// Link, then unlink.
	for _, rel := range []string{"specDependsOn", "deployDependsOn"} {
		for _, remove := range []bool{false, true} {
			want := !remove
			res = call(t, cs, "rule_link", map[string]any{"project": h, "id": a, "rel": rel, "target": b, "remove": remove})
			if res.IsError {
				t.Fatalf("rule_link %s remove=%v: %q", rel, remove, text(res, 0))
			}
			got, _, _ := api.GetRule(ctx, a)
			linked := slices.ContainsFunc(got.Edges, func(e model.RuleEdge) bool { return e.Type == rel && e.From == a && e.To == b })
			if linked != want {
				t.Fatalf("%s after remove=%v, linked = %v", rel, remove, linked)
			}
		}
	}
	if res = call(t, cs, "rule_link", map[string]any{"project": h, "id": a, "rel": "bogus", "target": b}); !res.IsError {
		t.Fatalf("bogus rel = %+v", res.Content)
	}
	if n := f.count(t, "rule_link", "invalid"); n != 1 {
		t.Fatalf("invalid count = %v", n)
	}

	// Supersede withdraws the old rule.
	res = call(t, cs, "rule_supersede", map[string]any{"project": h, "map": b + " -> " + c + "\n"})
	if res.IsError {
		t.Fatalf("rule_supersede = %+v", res.Content)
	}
	if got, _, _ := api.GetRule(ctx, b); got.Status == "draft" {
		t.Fatalf("superseded rule = %+v", got)
	}

	// A list leaves the withdrawn rule out until status asks for it (WL-REQ-1824).
	for status, want := range map[string]bool{"": false, "withdrawn": true, "all": true} {
		res = call(t, cs, "rule_list", map[string]any{"project": h, "status": status})
		if res.IsError || strings.Contains(text(res, 1), "Second rule") != want {
			t.Errorf("rule_list status %q: shows withdrawn = %v, want %v", status, !want, want)
		}
	}
}
