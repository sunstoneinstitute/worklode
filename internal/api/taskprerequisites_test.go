package api

import (
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// prereqFixture is WL-1's blocker tree as store.BlockerTree returns it: WL-2
// and WL-3 are direct, WL-2 also reaches WL-1 through WL-3 (direct plus
// indirect), WL-4 is shared by WL-2 and WL-3, WL-4 and WL-5 depend on each
// other (a cycle), and WL-6 is the one task with nothing under it.
func prereqFixture() model.BlockerTree {
	return model.BlockerTree{
		Root: "WL-1",
		Blockers: []model.BlockerNode{
			{ID: "WL-2", Title: "Two", State: "ready", Via: "WL-1", Depth: 1},
			{ID: "WL-3", Title: "Three", State: "in_progress", Via: "WL-1", Depth: 1},
			{ID: "WL-2", Title: "Two", State: "ready", Via: "WL-3", Depth: 2},
			{ID: "WL-4", Title: "Four, a shared prerequisite with a long title", State: "ready", Via: "WL-2", Depth: 2},
			{ID: "WL-4", Title: "Four, a shared prerequisite with a long title", State: "ready", Via: "WL-3", Depth: 2},
			{ID: "WL-5", Title: "Five", State: "ready", Via: "WL-4", Depth: 3},
			{ID: "WL-4", Title: "Four, a shared prerequisite with a long title", State: "ready", Via: "WL-5", Depth: 4, Cycle: true},
			{ID: "WL-6", Title: "Six", State: "ready", Via: "WL-5", Depth: 4},
		},
		BlockingPlans: []model.DocRef{
			{ID: 7, Slug: "draft-plan", Title: "A draft plan with no tasks", Status: "draft"},
			{ID: 7, Slug: "draft-plan", Title: "A draft plan with no tasks", Status: "draft"},
		},
	}
}

// flatten walks the tree depth-first, counting full cards and references.
func flatten(nodes []model.PrerequisiteNode, full map[string]model.PrerequisiteNode, refs *[]model.PrerequisiteNode) {
	for _, n := range nodes {
		if n.Ref {
			*refs = append(*refs, n)
			continue
		}
		full[n.ID] = n
		flatten(n.Children, full, refs)
	}
}

func TestPrerequisitesView(t *testing.T) {
	v := taskPrerequisites(prereqFixture())
	if v.Remaining != 5 || v.Direct != 2 {
		t.Errorf("remaining, direct = %d, %d; want 5, 2", v.Remaining, v.Direct)
	}
	if v.Levels != 4 || v.Below != 5 {
		t.Errorf("target levels, below = %d, %d; want 4, 5", v.Levels, v.Below)
	}
	if !slices.Equal(v.Candidates, []string{"WL-6"}) {
		t.Errorf("candidates = %v; want [WL-6]", v.Candidates)
	}
	if !slices.Equal(v.Cycle, []string{"WL-4", "WL-5"}) {
		t.Errorf("cycle = %v; want [WL-4 WL-5]", v.Cycle)
	}
	if len(v.Plans) != 1 || v.Plans[0].Ref != "draft-plan" {
		t.Errorf("plans = %+v; want one, named by its slug", v.Plans)
	}

	// The default view is the target's direct prerequisites.
	if len(v.Tree) != 2 || v.Tree[0].ID != "WL-2" || v.Tree[1].ID != "WL-3" {
		t.Fatalf("top level = %+v; want WL-2, WL-3", v.Tree)
	}
	full := map[string]model.PrerequisiteNode{}
	var refs []model.PrerequisiteNode
	flatten(v.Tree, full, &refs)
	if len(full) != 5 {
		t.Errorf("full cards = %d; want each of the 5 tasks once", len(full))
	}
	// A ready task with an open blocker shows as blocked; other states and
	// unblocked tasks keep their stored state.
	for id, want := range map[string]string{"WL-2": "blocked", "WL-3": "in_progress", "WL-4": "blocked", "WL-6": "ready"} {
		if got := full[id].State; got != want {
			t.Errorf("%s state = %q; want %q", id, got, want)
		}
	}
	for id, want := range map[string][2]int{"WL-2": {3, 3}, "WL-3": {3, 4}, "WL-4": {2, 2}, "WL-5": {1, 2}, "WL-6": {0, 0}} {
		if n := full[id]; n.Levels != want[0] || n.Below != want[1] {
			t.Errorf("%s levels, below = %d, %d; want %d, %d", id, n.Levels, n.Below, want[0], want[1])
		}
	}
	// WL-4 is drawn at its shallowest position, under WL-2.
	if kids := full["WL-2"].Children; len(kids) != 1 || kids[0].ID != "WL-4" || kids[0].Ref {
		t.Errorf("WL-2 children = %+v; want WL-4 in full", kids)
	}
	// WL-3 holds the direct-plus-indirect WL-2 and the shared WL-4 as
	// references; WL-5's edge back to WL-4 is the one that closes the cycle.
	var got []string
	for _, r := range refs {
		got = append(got, fmt.Sprintf("%s cycle=%v", r.ID, r.Cycle))
	}
	slices.Sort(got)
	if want := []string{"WL-2 cycle=false", "WL-4 cycle=false", "WL-4 cycle=true"}; !slices.Equal(got, want) {
		t.Errorf("refs = %v; want %v", got, want)
	}
	if len(v.List) != 5 || v.List[0].ID != "WL-2" {
		t.Errorf("list = %+v; want 5 rows, nearest first", v.List)
	}
}

// TestPrerequisitesViewMergedCandidate: a merged prerequisite that still holds
// the merge is listed, and is not offered as work to start.
func TestPrerequisitesViewMergedCandidate(t *testing.T) {
	v := taskPrerequisites(model.BlockerTree{Root: "WL-1", Blockers: []model.BlockerNode{
		{ID: "WL-2", State: "merged", Via: "WL-1", Depth: 1, Kind: "deployDependsOn"},
		{ID: "WL-3", State: "deployed_dev", Via: "WL-1", Depth: 1, Kind: "deployDependsOn"},
		{ID: "WL-4", State: "ready", Via: "WL-1", Depth: 1, Kind: "deployDependsOn"},
	}})
	if !slices.Equal(v.Candidates, []string{"WL-4"}) || len(v.List) != 3 || len(v.MergeHeldBy) != 3 {
		t.Errorf("candidates = %v, list = %+v, held by %v; want only WL-4 to start and all three listed", v.Candidates, v.List, v.MergeHeldBy)
	}
}

// TestPrerequisitesViewKinds: a card and its list row name the kinds of the
// edge that puts the task there, both when two edges join the pair, and none
// for a task held by plan ordering.
func TestPrerequisitesViewKinds(t *testing.T) {
	v := taskPrerequisites(model.BlockerTree{Root: "WL-1", Blockers: []model.BlockerNode{
		{ID: "WL-2", Via: "WL-1", Depth: 1, Kind: "buildDependsOn"},
		{ID: "WL-2", Via: "WL-1", Depth: 1, Kind: "specDependsOn"},
		{ID: "WL-3", Via: "WL-1", Depth: 1},
		{ID: "WL-3", Via: "WL-2", Depth: 2, Kind: "specDependsOn"},
	}})
	if v.Remaining != 2 || v.Direct != 2 || len(v.Tree) != 2 {
		t.Fatalf("view = %+v, want two direct prerequisites, each drawn once", v)
	}
	if got := v.Tree[0].Kinds; got != "build, spec" {
		t.Errorf("WL-2 card kinds = %q, want build, spec", got)
	}
	if got := v.Tree[1].Kinds; got != "" {
		t.Errorf("WL-3 card kinds = %q, want none", got)
	}
	if kids := v.Tree[0].Children; len(kids) != 1 || !kids[0].Ref || kids[0].Kinds != "spec" {
		t.Errorf("WL-2 children = %+v, want a spec reference to WL-3", kids)
	}
	if want := []string{"WL-1", "WL-2 (spec)"}; !slices.Equal(v.List[1].NeededBy, want) {
		t.Errorf("WL-3 needed by %v, want %v", v.List[1].NeededBy, want)
	}
}

// TestPrerequisitesViewNamesTheTargetOnALoop: the reference that leads back to
// the task itself carries its title and state, as every other reference does,
// also when the task depends on itself directly.
func TestPrerequisitesViewNamesTheTargetOnALoop(t *testing.T) {
	v := taskPrerequisites(model.BlockerTree{Root: "WL-1", Blockers: []model.BlockerNode{
		{ID: "WL-1", Title: "First", State: "ready", Via: "WL-1", Depth: 1, Cycle: true, Kind: "buildDependsOn"},
		{ID: "WL-2", Title: "Second", State: "ready", Via: "WL-1", Depth: 1, Kind: "specDependsOn"},
		{ID: "WL-1", Title: "First", State: "ready", Via: "WL-2", Depth: 2, Cycle: true, Kind: "specDependsOn"},
	}})
	back := model.PrerequisiteNode{ID: "WL-1", Title: "First", State: "blocked", Kinds: "build", Ref: true, Cycle: true}
	if len(v.Tree) != 2 || !reflect.DeepEqual(v.Tree[0], back) {
		t.Fatalf("tree = %+v, want the task's own reference %+v first", v.Tree, back)
	}
	back.Kinds = "spec"
	if kids := v.Tree[1].Children; len(kids) != 1 || !reflect.DeepEqual(kids[0], back) {
		t.Errorf("WL-2 children = %+v, want %+v", kids, back)
	}
}

func TestPrerequisitesViewEmpty(t *testing.T) {
	if v := taskPrerequisites(model.BlockerTree{Root: "WL-1"}); v != nil {
		t.Errorf("no blockers: got %+v, want nil", v)
	}
	v := taskPrerequisites(model.BlockerTree{Root: "WL-1", BlockingPlans: []model.DocRef{{ID: 1, Slug: "p"}}})
	if v == nil || len(v.Plans) != 1 || len(v.Tree) != 0 {
		t.Errorf("plan only: got %+v, want one plan card and no tree", v)
	}
}

// A task that depends back on the target shows the target as a cycle
// reference and does not count it as a prerequisite.
func TestPrerequisitesViewCycleThroughTarget(t *testing.T) {
	v := taskPrerequisites(model.BlockerTree{Root: "WL-1", Blockers: []model.BlockerNode{
		{ID: "WL-2", Via: "WL-1", Depth: 1},
		{ID: "WL-1", Via: "WL-2", Depth: 2, Cycle: true},
	}})
	if v.Remaining != 1 || len(v.Tree) != 1 || v.Tree[0].Below != 0 {
		t.Fatalf("got %+v", v)
	}
	if kids := v.Tree[0].Children; len(kids) != 1 || kids[0].ID != "WL-1" || !kids[0].Ref || !kids[0].Cycle {
		t.Errorf("WL-2 children = %+v; want a cycle reference to WL-1", kids)
	}
}

func TestPrerequisitesViewCapsTheTree(t *testing.T) {
	tree := model.BlockerTree{Root: "WL-1"}
	for i := range prereqMaxCards + 5 {
		tree.Blockers = append(tree.Blockers, model.BlockerNode{ID: fmt.Sprintf("WL-%d", i+2), Via: "WL-1", Depth: 1})
	}
	v := taskPrerequisites(tree)
	if v.Hidden != 5 || len(v.Tree) != prereqMaxCards || len(v.List) != prereqMaxCards+5 {
		t.Errorf("hidden, tree, list = %d, %d, %d", v.Hidden, len(v.Tree), len(v.List))
	}
}
