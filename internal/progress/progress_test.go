package progress

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

func TestPlanState(t *testing.T) {
	landed := Task{State: "merged"}
	unstarted := Task{State: "ready"}
	active := Task{State: "in_progress"}
	cases := []struct {
		name, status string
		tasks        []Task
		want         string
	}{
		{"draft", "draft", []Task{landed}, "draft"},
		{"superseded is built", "superseded", nil, "built"},
		{"executed is built", "executed", []Task{landed, unstarted}, "built"},
		{"accepted, all landed", "accepted", []Task{landed, landed}, "built"},
		{"accepted, one unstarted", "accepted", []Task{landed, unstarted}, "in_progress"},
		{"accepted, active only", "accepted", []Task{active}, "in_progress"},
		{"accepted, none moved", "accepted", []Task{unstarted, unstarted}, "not_started"},
		{"accepted, no tasks", "accepted", nil, "no_record"},
		{"stale counts as accepted", "stale", []Task{landed, unstarted}, "in_progress"},
		{"abandoned ignored", "accepted", []Task{landed, {State: "abandoned"}}, "built"},
		{"only abandoned is no record", "accepted", []Task{{State: "abandoned"}}, "no_record"},
		{"merged short of the repo's done_state is active", "accepted",
			[]Task{{State: "merged", DoneState: "deployed_prod"}}, "in_progress"},
		{"merged in a merged repo is landed", "accepted",
			[]Task{{State: "merged", DoneState: "merged"}}, "built"},
	}
	for _, c := range cases {
		if got := PlanState(c.status, c.tasks); got != c.want {
			t.Errorf("%s: PlanState = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestTaskClassPartitionsTaskStates pins every state's class under every
// done_state, including none (WL-REQ-1335). The classes plus abandoned
// partition model.TaskStates for each done_state, and a new state fails the
// build until someone names its class.
func TestTaskClassPartitionsTaskStates(t *testing.T) {
	early := map[string]string{
		"draft": "unstarted", "ready": "unstarted",
		"in_progress": "active", "in_review": "active",
		"completed": "landed", "abandoned": "abandoned",
	}
	landedFromMerged := map[string]string{
		"merged": "landed", "deployed_dev": "landed", "deployed_prod": "landed", "released": "landed",
	}
	landedAtTerminal := map[string]string{
		"merged": "active", "deployed_dev": "active", "deployed_prod": "landed", "released": "landed",
	}
	for doneState, delivery := range map[string]map[string]string{
		"": landedFromMerged, "merged": landedFromMerged,
		"deployed_prod": landedAtTerminal, "released": landedAtTerminal,
	} {
		want := maps.Clone(early)
		maps.Copy(want, delivery)
		if len(want) != len(model.TaskStates) {
			t.Fatalf("table has %d states, model.TaskStates has %d: name the new state's class", len(want), len(model.TaskStates))
		}
		for _, st := range model.TaskStates {
			got := TaskClass(st, doneState)
			if !slices.Contains([]string{"landed", "active", "unstarted", "abandoned"}, got) {
				t.Errorf("TaskClass(%q, %q) = %q, outside the partition", st, doneState, got)
			}
			if got != want[st] {
				t.Errorf("TaskClass(%q, %q) = %q, want %q", st, doneState, got, want[st])
			}
		}
	}
}

// TestSectionState covers §1.2's table, plus the rule the table's rows
// do not spell out on their own.
func TestSectionState(t *testing.T) {
	cases := []struct {
		name      string
		covers    []CoverState
		wantState string
	}{
		{
			"built: best covering plan is built",
			[]CoverState{{Cover: Cover{}, State: "built"}},
			"built",
		},
		{
			"in_progress: best covering plan is in_progress",
			[]CoverState{{Cover: Cover{}, State: "in_progress"}},
			"in_progress",
		},
		{
			"not_started: best covering plan is not_started",
			[]CoverState{{Cover: Cover{}, State: "not_started"}},
			"not_started",
		},
		{
			"no_record: best covering plan is no_record",
			[]CoverState{{Cover: Cover{}, State: "no_record"}},
			"no_record",
		},
		{
			"draft: every covering plan is draft",
			[]CoverState{
				{Cover: Cover{}, State: "draft"},
				{Cover: Cover{}, State: "draft"},
			},
			"draft",
		},
		{
			"unplanned: no plan covers the requirement",
			nil,
			"unplanned",
		},
		{
			"draft beside built is built",
			[]CoverState{
				{Cover: Cover{}, State: "draft"},
				{Cover: Cover{}, State: "built"},
			},
			"built",
		},
	}
	for _, c := range cases {
		if state := SectionState(c.covers); state != c.wantState {
			t.Errorf("%s: SectionState = %q, want %q", c.name, state, c.wantState)
		}
	}
}

// findGroup returns the specs of the named group ("active" | "planning" |
// "no_record" | "built"), failing the test if the group is missing — Derive
// always emits all four, in §1.3 order.
func findGroup(t *testing.T, pp model.ProjectProgress, key string) []model.ProgressSpec {
	t.Helper()
	for _, g := range pp.Groups {
		if g.Key == key {
			return g.Specs
		}
	}
	t.Fatalf("no group %q in %+v", key, pp.Groups)
	return nil
}

// TestGroupAndNextAct drives Derive end to end, one scenario per group
// condition and per next-act rule (§1.3), checking that a spec lands in the
// expected group with the expected act text.
func TestGroupAndNextAct(t *testing.T) {
	cases := []struct {
		name      string
		in        Input
		wantGroup string
		wantKind  string
		wantText  string
		wantPlans []string
	}{
		{
			name: "one open plan: active group, open-task act",
			in: Input{
				Specs: []Spec{{Doc: 1, Ref: "WL-SPEC-1", Sections: []Section{{Anchor: "sec-1"}}}},
				Plans: []Plan{{
					Doc: 1, Ref: "WL-PLAN-1", Status: "accepted",
					Covers: []Cover{{Spec: 1, Anchor: "sec-1"}},
					Tasks:  []Task{{State: "merged"}, {State: "ready"}},
				}},
			},
			wantGroup: "active", wantKind: "in_progress",
			wantText: "1 open task in WL-PLAN-1", wantPlans: []string{"WL-PLAN-1"},
		},
		{
			name: "five open plans: active group, act names all five",
			in: Input{
				Specs: []Spec{{Doc: 2, Ref: "WL-SPEC-2", Sections: []Section{
					{Anchor: "sec-1"}, {Anchor: "sec-2"}, {Anchor: "sec-3"}, {Anchor: "sec-4"}, {Anchor: "sec-5"},
				}}},
				Plans: []Plan{
					{Doc: 10, Ref: "WL-PLAN-10", Status: "accepted", Covers: []Cover{{Spec: 2, Anchor: "sec-1"}}, Tasks: []Task{{State: "ready"}, {State: "ready"}}},
					{Doc: 11, Ref: "WL-PLAN-11", Status: "accepted", Covers: []Cover{{Spec: 2, Anchor: "sec-2"}}, Tasks: []Task{{State: "ready"}, {State: "ready"}}},
					{Doc: 12, Ref: "WL-PLAN-12", Status: "accepted", Covers: []Cover{{Spec: 2, Anchor: "sec-3"}}, Tasks: []Task{{State: "ready"}, {State: "ready"}}},
					{Doc: 13, Ref: "WL-PLAN-13", Status: "accepted", Covers: []Cover{{Spec: 2, Anchor: "sec-4"}}, Tasks: []Task{{State: "ready"}, {State: "ready"}}},
					{Doc: 14, Ref: "WL-PLAN-14", Status: "accepted", Covers: []Cover{{Spec: 2, Anchor: "sec-5"}}, Tasks: []Task{{State: "ready"}, {State: "ready"}}},
				},
			},
			wantGroup: "active", wantKind: "in_progress",
			wantText:  "10 open tasks in WL-PLAN-10, WL-PLAN-11, WL-PLAN-12, WL-PLAN-13, WL-PLAN-14",
			wantPlans: []string{"WL-PLAN-10", "WL-PLAN-11", "WL-PLAN-12", "WL-PLAN-13", "WL-PLAN-14"},
		},
		{
			name: "two draft plans: planning group, accept act names both",
			in: Input{
				Specs: []Spec{{Doc: 3, Ref: "WL-SPEC-3", Sections: []Section{{Anchor: "sec-1"}, {Anchor: "sec-2"}}}},
				Plans: []Plan{
					{Doc: 20, Ref: "WL-PLAN-20", Status: "draft", Covers: []Cover{{Spec: 3, Anchor: "sec-1"}}},
					{Doc: 21, Ref: "WL-PLAN-21", Status: "draft", Covers: []Cover{{Spec: 3, Anchor: "sec-2"}}},
				},
			},
			wantGroup: "planning", wantKind: "draft",
			wantText: "accept WL-PLAN-20, WL-PLAN-21", wantPlans: []string{"WL-PLAN-20", "WL-PLAN-21"},
		},
		{
			name: "no plan at all: planning group, unplanned act",
			in: Input{
				Specs: []Spec{{Doc: 4, Ref: "WL-SPEC-4", Sections: []Section{{Anchor: "sec-1"}}}},
			},
			wantGroup: "planning", wantKind: "unplanned",
			wantText: "1 requirement unplanned",
		},
		{
			name: "accepted plan with no minted tasks: no_record group and act",
			in: Input{
				Specs: []Spec{{Doc: 5, Ref: "WL-SPEC-5", Sections: []Section{{Anchor: "sec-1"}}}},
				Plans: []Plan{{
					Doc: 30, Ref: "WL-PLAN-30", Status: "accepted",
					Covers: []Cover{{Spec: 5, Anchor: "sec-1"}},
				}},
			},
			wantGroup: "no_record", wantKind: "no_record",
			wantText: "no execution record for WL-PLAN-30", wantPlans: []string{"WL-PLAN-30"},
		},
		{
			name: "everything landed: built group, nothing outstanding",
			in: Input{
				Specs: []Spec{{Doc: 6, Ref: "WL-SPEC-6", Sections: []Section{{Anchor: "sec-1"}}}},
				Plans: []Plan{{
					Doc: 40, Ref: "WL-PLAN-40", Status: "accepted",
					Covers: []Cover{{Spec: 6, Anchor: "sec-1"}},
					Tasks:  []Task{{State: "merged"}},
				}},
			},
			wantGroup: "built", wantKind: "none",
			wantText: "nothing outstanding",
		},
		{
			name: "no requirement: a group of its own, never built",
			in: Input{
				Specs: []Spec{{Doc: 7, Ref: "WL-SPEC-7"}},
			},
			wantGroup: NoRequirements, wantKind: "none",
			wantText: "no requirements",
		},
		{
			name: "sections but no rule yet: to plan, and counted nowhere",
			in: Input{
				Specs: []Spec{{Doc: 7, Ref: "WL-SPEC-7", NoRuleSections: 3}},
			},
			wantGroup: NoRequirements, wantKind: "unplanned",
			wantText: "3 sections unplanned",
		},
		{
			name: "no requirement but an open plan, for a catalogue: active, by the act",
			in: Input{
				Specs: []Spec{{Doc: 8, Ref: "WL-SPEC-8"}},
				Plans: []Plan{{
					Doc: 50, Ref: "WL-PLAN-50", Status: "accepted",
					Covers: []Cover{{Spec: 8, Anchor: "sec-catalogue"}},
					Tasks:  []Task{{State: "ready"}},
				}},
			},
			wantGroup: "active", wantKind: "in_progress",
			wantText: "1 open task in WL-PLAN-50", wantPlans: []string{"WL-PLAN-50"},
		},
		{
			name: "every requirement built and a draft plan for a catalogue: planning, not built",
			in: Input{
				Specs: []Spec{{Doc: 9, Ref: "WL-SPEC-9", Sections: []Section{{Anchor: "sec-1"}}}},
				Plans: []Plan{
					{Doc: 60, Ref: "WL-PLAN-60", Status: "accepted", Covers: []Cover{{Spec: 9, Anchor: "sec-1"}}, Tasks: []Task{{State: "merged"}}},
					{Doc: 61, Ref: "WL-PLAN-61", Status: "draft", Covers: []Cover{{Spec: 9, Anchor: "sec-catalogue"}}},
				},
			},
			wantGroup: "planning", wantKind: "draft",
			wantText: "accept WL-PLAN-61", wantPlans: []string{"WL-PLAN-61"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pp := Derive(c.in)
			specs := findGroup(t, pp, c.wantGroup)
			if len(specs) != 1 {
				t.Fatalf("group %q has %d specs, want 1: %+v", c.wantGroup, len(specs), specs)
			}
			got := specs[0].Next
			if got.Kind != c.wantKind || got.Text != c.wantText || !reflect.DeepEqual(got.Plans, plansOrNil(c.wantPlans)) {
				t.Errorf("Next = %+v, want {Kind:%q Text:%q Plans:%v}", got, c.wantKind, c.wantText, c.wantPlans)
			}
		})
	}
}

// plansOrNil normalizes an empty want-slice to nil, matching how Derive
// leaves ProgressAct.Plans unset when a rule names no plan.
func plansOrNil(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return s
}

// TestDeriveBar checks the bar: fixed state order, a state with no
// requirement omitted rather than rendered as a zero-count slice, and a
// requirement two specs arrange counted once.
func TestDeriveBar(t *testing.T) {
	in := Input{
		Specs: []Spec{{
			Doc: 1, Ref: "WL-SPEC-1",
			Sections: []Section{
				{Anchor: "built-1", Rule: "WL-REQ-1"}, {Anchor: "built-2", Rule: "WL-REQ-2"},
				{Anchor: "in-progress-1", Rule: "WL-REQ-3"}, {Anchor: "not-started-1", Rule: "WL-REQ-4"},
				{Anchor: "no-record-1", Rule: "WL-REQ-5"}, {Anchor: "unplanned-1", Rule: "WL-REQ-6"},
			},
		}, {
			Doc: 2, Ref: "WL-SPEC-2",
			Sections: []Section{{Anchor: "again", Rule: "WL-REQ-1"}},
		}},
		Plans: []Plan{
			{Doc: 1, Ref: "WL-PLAN-1", Status: "accepted", Tasks: []Task{{State: "merged"}}, Covers: []Cover{
				{Spec: 1, Anchor: "built-1"},
				{Spec: 1, Anchor: "built-2"},
				{Spec: 2, Anchor: "again"},
			}},
			{Doc: 2, Ref: "WL-PLAN-2", Status: "accepted", Tasks: []Task{{State: "merged"}, {State: "ready"}}, Covers: []Cover{
				{Spec: 1, Anchor: "in-progress-1"},
			}},
			{Doc: 3, Ref: "WL-PLAN-3", Status: "accepted", Tasks: []Task{{State: "ready"}}, Covers: []Cover{
				{Spec: 1, Anchor: "not-started-1"},
			}},
			{Doc: 4, Ref: "WL-PLAN-4", Status: "accepted", Covers: []Cover{
				{Spec: 1, Anchor: "no-record-1"},
			}},
		},
	}
	pp := Derive(in)
	want := []model.ProgressSlice{
		{State: "built", Count: 2},
		{State: "in_progress", Count: 1},
		{State: "not_started", Count: 1},
		{State: "no_record", Count: 1},
		{State: "unplanned", Count: 1},
	}
	if !reflect.DeepEqual(pp.Bar, want) {
		t.Errorf("Bar = %+v, want %+v", pp.Bar, want)
	}
}

// TestDeriveSort checks that specs within a group sort by Updated,
// descending, regardless of input order.
func TestDeriveSort(t *testing.T) {
	t0 := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	in := Input{
		Specs: []Spec{
			{Doc: 1, Ref: "A", Updated: t0},
			{Doc: 2, Ref: "B", Updated: t0.Add(48 * time.Hour)},
			{Doc: 3, Ref: "C", Updated: t0.Add(24 * time.Hour)},
		},
	}
	pp := Derive(in)
	specs := findGroup(t, pp, NoRequirements)
	var got []string
	for _, s := range specs {
		got = append(got, s.Ref)
	}
	want := []string{"B", "C", "A"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("group order = %v, want %v", got, want)
	}
}

// TestDeriveWithdrawnAndStale: a withdrawn plan covers nothing; a stale plan
// counts as accepted (WL-REQ-1335).
func TestDeriveWithdrawnAndStale(t *testing.T) {
	in := Input{
		Specs: []Spec{{Doc: 1, Ref: "WL-SPEC-1", Sections: []Section{{Anchor: "a", Rule: "WL-REQ-1"}, {Anchor: "b", Rule: "WL-REQ-2"}}}},
		Plans: []Plan{
			{Doc: 1, Ref: "WL-PLAN-1", Status: "withdrawn", Tasks: []Task{{State: "merged"}}, Covers: []Cover{{Spec: 1, Anchor: "a"}}},
			{Doc: 2, Ref: "WL-PLAN-2", Status: "stale", Tasks: []Task{{State: "merged"}}, Covers: []Cover{{Spec: 1, Anchor: "b"}}},
		},
	}
	want := []model.ProgressSlice{{State: "built", Count: 1}, {State: "unplanned", Count: 1}}
	if got := Derive(in).Bar; !reflect.DeepEqual(got, want) {
		t.Errorf("Bar = %+v, want %+v", got, want)
	}
}

// TestDeriveCountsNoRequirements: a spec without a requirement is listed last
// and is in none of the four counts.
func TestDeriveCountsNoRequirements(t *testing.T) {
	out := Derive(Input{Specs: []Spec{
		{Doc: 1, Ref: "WL-SPEC-1"},
		{Doc: 2, Ref: "WL-SPEC-2", Sections: []Section{{Anchor: "sec-1", Rule: "WL-REQ-1"}}},
	}})
	if got := out.Groups[len(out.Groups)-1]; got.Key != NoRequirements || len(got.Specs) != 1 || got.Specs[0].Ref != "WL-SPEC-1" {
		t.Errorf("last group = %+v, want WL-SPEC-1 without requirements", got)
	}
	if want := (model.ProgressCounts{Planning: 1}); out.Counts != want {
		t.Errorf("counts = %+v, want %+v", out.Counts, want)
	}
}

// TestDeriveByUserStory is WL-REQ-1844: a row per user story by the rules a
// spec's row follows, over the requirements that refine it. One without a
// requirement needs planning. Requirements outside every user story are one
// last row that no count includes, and the bar counts a requirement once.
func TestDeriveByUserStory(t *testing.T) {
	req := func(n int) Section {
		return Section{Rule: fmt.Sprintf("WL-REQ-%d", n), Heading: fmt.Sprintf("Requirement %d", n)}
	}
	out := DeriveByUserStory(Input{
		Project: "p1",
		UserStories: []UserStory{
			{Ref: "WL-US-1", Title: "Sign in", Requirements: []Section{req(4), req(5)}},
			{Ref: "WL-US-2", Title: "Export"},
			{Ref: "WL-US-3", Title: "Search", Requirements: []Section{req(5)}},
			{Ref: "WL-US-6", Title: "Print", Requirements: []Section{req(8)}},
		},
		NoUserStory: []Section{req(7)},
		Plans: []Plan{
			// Two specs arrange WL-REQ-5, so the plan's one edge is read twice.
			{Doc: 1, Ref: "WL-PLAN-1", Status: "accepted", Tasks: []Task{{State: "merged"}}, Covers: []Cover{
				{Spec: 10, Anchor: "sec-1", Rule: "WL-REQ-5"}, {Spec: 11, Anchor: "sec-9", Rule: "WL-REQ-5"},
			}},
			// No spec arranges WL-REQ-8.
			{Doc: 2, Ref: "WL-PLAN-2", Status: "accepted", Tasks: []Task{{State: "ready", Stall: "idle"}}, Covers: []Cover{{Rule: "WL-REQ-8"}}},
			{Doc: 3, Ref: "WL-PLAN-3", Status: "accepted", Tasks: []Task{{State: "ready"}}, Covers: []Cover{{Spec: 10, Anchor: "sec-2", Rule: "WL-REQ-99"}}},
		},
	})

	var got []string
	for _, g := range out.Groups {
		if g.Specs != nil {
			t.Errorf("group %s has specs", g.Key)
		}
		for _, us := range g.UserStories {
			line := g.Key + " " + us.Group + " " + us.Ref + ": " + us.Next.Text
			for _, s := range us.Sections {
				line += fmt.Sprintf(" | %s %s %v", s.Rule, s.State, s.Plans)
			}
			for _, p := range us.Plans {
				line += " + " + p.Ref
			}
			got = append(got, line)
		}
	}
	want := []string{
		"active active WL-US-6: 1 open task in WL-PLAN-2 | WL-REQ-8 not_started [WL-PLAN-2] + WL-PLAN-2",
		"planning planning WL-US-1: 1 requirement unplanned | WL-REQ-4 unplanned [] | WL-REQ-5 built [WL-PLAN-1] + WL-PLAN-1",
		"planning planning WL-US-2: no requirement builds it",
		"built built WL-US-3: nothing outstanding | WL-REQ-5 built [WL-PLAN-1] + WL-PLAN-1",
		"no_user_story no_user_story : 1 requirement unplanned | WL-REQ-7 unplanned []",
	}
	if !slices.Equal(got, want) {
		t.Errorf("rows =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if want := (model.ProgressCounts{Active: 1, Planning: 2, Built: 1}); out.Counts != want {
		t.Errorf("counts = %+v, want %+v", out.Counts, want)
	}
	if want := []model.ProgressSlice{{State: "built", Count: 1}, {State: "not_started", Count: 1}, {State: "unplanned", Count: 2}}; !reflect.DeepEqual(out.Bar, want) {
		t.Errorf("bar = %+v, want %+v", out.Bar, want)
	}
}
