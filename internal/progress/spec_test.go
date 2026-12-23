package progress

import (
	"reflect"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestDeriveSpec is WL-REQ-1963 over typed facts: plans in blockedBy order
// even when the blocked plan has the lower id, tasks in plan order with their
// reason, PR and blocker, sections with their rule, and counts per reason.
func TestDeriveSpec(t *testing.T) {
	in := Input{
		Project: "proj",
		Specs: []Spec{{
			Doc: 1, Ref: "WL-SPEC-1", Title: "Spec", Status: "accepted",
			Sections: []Section{
				{Anchor: "sec-1", Heading: "One", Rule: "WL-REQ-10"},
				{Anchor: "sec-2", Heading: "Two", Rule: "WL-REQ-11"},
			},
		}},
		Plans: []Plan{
			{Doc: 2, Ref: "WL-PLAN-2", Status: "accepted", BlockedBy: []string{"WL-PLAN-3"},
				Covers: []Cover{{Spec: 1, Anchor: "sec-1"}},
				Tasks: []Task{
					{ID: "WL-5", State: "ready", Stall: "blocked", BlockedBy: "WL-4"},
					{ID: "WL-6", State: "ready", Stall: "your_turn", BlockedBy: "WL-4"},
				}},
			{Doc: 3, Ref: "WL-PLAN-3", Status: "accepted",
				Covers: []Cover{{Spec: 1, Anchor: "sec-1"}},
				Tasks: []Task{
					{ID: "WL-3", State: "merged"},
					{ID: "WL-4", State: "in_review", Stall: "failing",
						Merge: &model.ProgressMerge{Repo: "o/r", Number: 7}},
				}},
			{Doc: 4, Ref: "WL-PLAN-4", Status: "draft", Owner: "ann",
				Covers: []Cover{{Spec: 1, Anchor: "sec-1"}}},
			{Doc: 5, Ref: "WL-PLAN-5", Status: "accepted",
				Covers: []Cover{{Spec: 9, Anchor: "sec-1"}},
				Tasks:  []Task{{ID: "WL-9", State: "ready", Stall: "idle"}}},
		},
	}

	sp, ok := DeriveSpec(in, 1, "ann")
	if !ok {
		t.Fatal("DeriveSpec found no spec 1")
	}
	if sp.Ref != "WL-SPEC-1" || sp.Status != "accepted" || sp.Next.Kind != "in_progress" {
		t.Errorf("spec = %+v", sp)
	}

	var order []string
	for _, p := range sp.Plans {
		order = append(order, p.Ref)
	}
	if want := []string{"WL-PLAN-3", "WL-PLAN-2", "WL-PLAN-4"}; !reflect.DeepEqual(order, want) {
		t.Errorf("plan order = %v, want %v", order, want)
	}
	if got := sp.Plans[1].BlockedBy; !reflect.DeepEqual(got, []string{"WL-PLAN-3"}) {
		t.Errorf("WL-PLAN-2 blocked by %v, want [WL-PLAN-3]", got)
	}

	wantTasks := []model.ProgressTask{
		{ID: "WL-3", State: "merged", Class: "landed"},
		{ID: "WL-4", State: "in_review", Class: "active", Stall: "failing", PR: 7,
			Merge: &model.ProgressMerge{Repo: "o/r", Number: 7}},
	}
	if !reflect.DeepEqual(sp.Plans[0].Tasks, wantTasks) {
		t.Errorf("WL-PLAN-3 tasks = %+v, want %+v", sp.Plans[0].Tasks, wantTasks)
	}
	// The blocker is named only when the reason is blocked.
	if b := sp.Plans[1].Tasks; b[0].BlockedBy != "WL-4" || b[1].BlockedBy != "" {
		t.Errorf("WL-PLAN-2 tasks = %+v, want WL-5 blocked by WL-4 and WL-6 with no blocker", b)
	}

	if got := sp.Sections; len(got) != 2 || got[0].Rule != "WL-REQ-10" || got[1].State != "unplanned" {
		t.Errorf("sections = %+v", got)
	}

	wantCounts := []model.ProgressSlice{
		{State: "your_turn", Count: 1}, {State: "accept", Count: 1}, {State: "failing", Count: 1},
		{State: "blocked", Count: 1}, {State: "unplanned", Count: 1},
	}
	if !reflect.DeepEqual(sp.Counts, wantCounts) {
		t.Errorf("counts = %+v, want %+v", sp.Counts, wantCounts)
	}

	// Another subject owns no draft plan, so it has nothing to accept.
	if other, _ := DeriveSpec(in, 1, "bob"); other.Counts[1].State == "accept" {
		t.Errorf("bob's counts = %+v, want no accept item", other.Counts)
	}
	if _, ok := DeriveSpec(in, 99, "ann"); ok {
		t.Error("DeriveSpec found spec 99, which the input does not hold")
	}
}

// TestBlockedByOrderCycle: a cycle cannot be ordered, so its plans keep their
// id order after everything that could be.
func TestBlockedByOrderCycle(t *testing.T) {
	plans := []model.ProgressPlan{
		{Ref: "A", BlockedBy: []string{"B"}},
		{Ref: "B", BlockedBy: []string{"A"}},
		{Ref: "C"},
	}
	var got []string
	for _, p := range blockedByOrder(plans) {
		got = append(got, p.Ref)
	}
	if want := []string{"C", "A", "B"}; !reflect.DeepEqual(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}

// TestDeriveRowCounts: each spec row counts its covering plans' open tasks
// per reason, and only tasks: the Progress page row carries neither accept
// nor unplanned items (WL-REQ-1962). A spec with no open task has no counts.
func TestDeriveRowCounts(t *testing.T) {
	in := Input{
		Specs: []Spec{
			{Doc: 1, Ref: "WL-SPEC-1", Sections: []Section{{Anchor: "sec-1"}, {Anchor: "sec-2"}}},
			{Doc: 2, Ref: "WL-SPEC-2", Sections: []Section{{Anchor: "sec-1"}}},
		},
		Plans: []Plan{
			{Doc: 3, Ref: "WL-PLAN-3", Status: "accepted", Covers: []Cover{{Spec: 1, Anchor: "sec-1"}},
				Tasks: []Task{
					{ID: "WL-4", State: "ready", Stall: "idle"},
					{ID: "WL-5", State: "merged"},
					{ID: "WL-6", State: "ready", Stall: "your_turn"},
				}},
			{Doc: 7, Ref: "WL-PLAN-7", Status: "draft", Owner: "ann", Covers: []Cover{{Spec: 1, Anchor: "sec-1"}}},
			{Doc: 8, Ref: "WL-PLAN-8", Status: "accepted", Covers: []Cover{{Spec: 2, Anchor: "sec-1"}},
				Tasks: []Task{{ID: "WL-9", State: "merged"}}},
		},
	}
	counts := map[string][]model.ProgressSlice{}
	for _, g := range Derive(in).Groups {
		for _, s := range g.Specs {
			counts[s.Ref] = s.Counts
		}
	}
	want := []model.ProgressSlice{{State: "your_turn", Count: 1}, {State: "idle", Count: 1}}
	if got := counts["WL-SPEC-1"]; !reflect.DeepEqual(got, want) {
		t.Errorf("WL-SPEC-1 counts = %+v, want %+v", got, want)
	}
	if got := counts["WL-SPEC-2"]; got != nil {
		t.Errorf("WL-SPEC-2 counts = %+v, want none", got)
	}
}
