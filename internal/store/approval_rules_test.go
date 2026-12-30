package store_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

func TestDecisionState(t *testing.T) {
	t.Parallel()
	cases := []struct {
		decision, state string
		ok              bool
	}{
		{"approve", "approved", true},
		{"request_changes", "changes_requested", true},
		{"reject", "rejected", true},
		{"approved", "", false}, // states are not decisions
		{"", "", false},
	}
	for _, c := range cases {
		state, ok := store.DecisionState(c.decision)
		if state != c.state || ok != c.ok {
			t.Errorf("DecisionState(%q) = %q,%v; want %q,%v",
				c.decision, state, ok, c.state, c.ok)
		}
	}
}

func TestQualifiedForRole(t *testing.T) {
	t.Parallel()
	role := func(s string) *string { return &s }

	cases := []struct {
		name     string
		required *string
		groups   []string
		want     bool
	}{
		{"nil requirement qualifies everyone", nil, nil, true},
		{"empty requirement qualifies everyone", role(""), nil, true},
		{"member of required group", role("reviewers"), []string{"reviewers"}, true},
		{"non-member of required group", role("reviewers"), []string{"other"}, false},
		{"empty groups do not qualify", role("reviewers"), []string{}, false},
	}
	for _, c := range cases {
		if got := store.QualifiedForRole(c.required, c.groups); got != c.want {
			t.Errorf("%s: QualifiedForRole(%v, %v) = %v, want %v",
				c.name, c.required, c.groups, got, c.want)
		}
	}
}

func TestIsSelfApproval(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name            string
		author, decider string
		want            bool
	}{
		{"equal logins", "octocat", "octocat", true},
		{"case-differing equal logins", "OctoCat", "octocat", true},
		{"different logins", "octocat", "hubot", false},
		{"empty author", "", "octocat", false},
		{"empty decider", "octocat", "", false},
		{"both empty", "", "", false},
	}
	for _, c := range cases {
		if got := store.IsSelfApproval(c.author, c.decider); got != c.want {
			t.Errorf("%s: IsSelfApproval(%q, %q) = %v, want %v",
				c.name, c.author, c.decider, got, c.want)
		}
	}
}

func TestOnNewRevision(t *testing.T) {
	t.Parallel()
	open := &store.Approval{State: "awaiting", SubjectRevision: "aaa111"}
	cases := []struct {
		name         string
		open         *store.Approval
		hasDecided   bool
		boundAlready bool
		want         store.RevisionOutcome
	}{
		{"already bound is a noop", open, true, true, store.RevisionNoop},
		{"open row rebinds", open, false, false, store.RevisionRebind},
		{"open row rebinds even with decided history", open, true, false, store.RevisionRebind},
		{"decided only mints a candidate", nil, true, false, store.RevisionCandidate},
		{"no history is a noop", nil, false, false, store.RevisionNoop},
	}
	for _, c := range cases {
		if got := store.OnNewRevision(c.open, c.hasDecided, c.boundAlready); got != c.want {
			t.Errorf("%s: OnNewRevision = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestCheckDecision covers every rule on who may decide an approval, and the
// order they are asked in.
func TestCheckDecision(t *testing.T) {
	t.Parallel()
	role, note := "science-leads", model.Markdown("the change does not reach us")
	mine := store.DecisionFacts{Author: "Dana", Decider: "dana"}
	with := func(f store.DecisionFacts, set func(*store.DecisionFacts)) store.DecisionFacts {
		set(&f)
		return f
	}
	for _, c := range []struct {
		name       string
		row        store.Approval
		facts      store.DecisionFacts
		groups     []string
		human      bool
		want       error
		selfReview bool
	}{
		{name: "open row", row: store.Approval{State: "awaiting", SubjectRevision: "1"}},
		{name: "changes requested is still open", row: store.Approval{State: "changes_requested", SubjectRevision: "1"}},
		{name: "approved", row: store.Approval{State: "approved", SubjectRevision: "1"}, want: store.ErrApprovalResolved},
		{name: "rejected", row: store.Approval{State: "rejected", SubjectRevision: "1"}, want: store.ErrApprovalResolved},
		{name: "no revision", row: store.Approval{State: "awaiting"}, want: store.ErrNoRevision},
		{name: "role not held", row: store.Approval{State: "awaiting", SubjectRevision: "1", RequiredRole: &role},
			groups: []string{"user"}, want: store.ErrNotQualified},
		{name: "role held", row: store.Approval{State: "awaiting", SubjectRevision: "1", RequiredRole: &role},
			groups: []string{role}},
		{name: "impact, never approved it", row: store.Approval{State: "awaiting", SubjectRevision: "1", ReviewKind: "impact"},
			want: store.ErrNotPriorApprover},
		{name: "impact, before the note", row: store.Approval{State: "awaiting", SubjectRevision: "1", ReviewKind: "impact"},
			facts: with(mine, func(f *store.DecisionFacts) { f.PriorApprover = true }), want: store.ErrProcess},
		{name: "impact, prior approver who is also the author",
			row:   store.Approval{State: "awaiting", SubjectRevision: "1", ReviewKind: "impact", Note: &note},
			facts: with(mine, func(f *store.DecisionFacts) { f.PriorApprover = true })},
		{name: "own work", row: store.Approval{State: "awaiting", SubjectRevision: "1", EntityKind: "doc"},
			facts: mine, human: true, want: store.ErrSelfApproval},
		{name: "own plan", row: store.Approval{State: "awaiting", SubjectRevision: "1", EntityKind: "doc"},
			facts: with(mine, func(f *store.DecisionFacts) { f.Plan = true })},
		{name: "own work under a self-review flow", row: store.Approval{State: "awaiting", SubjectRevision: "1", EntityKind: "doc"},
			facts: with(mine, func(f *store.DecisionFacts) { f.FlowSelfReview = true }), selfReview: true},
		{name: "somebody else under a self-review flow", row: store.Approval{State: "awaiting", SubjectRevision: "1", EntityKind: "doc"},
			facts: store.DecisionFacts{Author: "erin", Decider: "dana", FlowSelfReview: true}},
		{name: "own pull request, human session, no lease", row: store.Approval{State: "awaiting", SubjectRevision: "1", EntityKind: "pr"},
			facts: mine, human: true, selfReview: true},
		{name: "own pull request, human session, lease held", row: store.Approval{State: "awaiting", SubjectRevision: "1", EntityKind: "pr"},
			facts: with(mine, func(f *store.DecisionFacts) { f.HoldsLease = true }), human: true, want: store.ErrSelfApproval},
		{name: "own pull request, agent", row: store.Approval{State: "awaiting", SubjectRevision: "1", EntityKind: "pr"},
			facts: mine, want: store.ErrSelfApproval},
	} {
		selfReview, err := store.CheckDecision(&c.row, c.facts, c.groups, c.human)
		if !errors.Is(err, c.want) || selfReview != c.selfReview {
			t.Errorf("%s: CheckDecision = %v, %v; want %v, %v", c.name, selfReview, err, c.selfReview, c.want)
		}
	}
}

func TestImpactDecisionEffect(t *testing.T) {
	t.Parallel()
	cases := []struct {
		state string
		want  store.ImpactEffect
	}{
		{"approved", store.ImpactConfirm},
		{"changes_requested", store.ImpactReopen},
		{"rejected", store.ImpactReopen},
	}
	for _, c := range cases {
		if got := store.ImpactDecisionEffect(c.state); got != c.want {
			t.Errorf("ImpactDecisionEffect(%q) = %v, want %v", c.state, got, c.want)
		}
	}
}

func TestMatchFlowOnLabels(t *testing.T) {
	story := model.ApprovalFlow{Name: "story", Rev: "1",
		Match: map[string]string{"kind": "sunstone-story"}}
	byName := model.ApprovalFlow{Name: "custom", Rev: "1"} // empty match
	cases := []struct {
		labels map[string]string
		want   string // "" = no match
	}{
		{map[string]string{"kind": "sunstone-story"}, "story"},
		{map[string]string{"kind": "sunstone-story", "horizon": "bounded"}, "story"},
		{map[string]string{"kind": "engineering"}, ""},
		{nil, ""},
	}
	for _, c := range cases {
		got := store.MatchFlow([]model.ApprovalFlow{story, byName}, c.labels)
		name := ""
		if got != nil {
			name = got.Name
		}
		if name != c.want {
			t.Errorf("MatchFlow(%v) = %q, want %q", c.labels, name, c.want)
		}
	}
}

func TestMatchFlowSpecificity(t *testing.T) {
	t.Parallel()
	broad := model.ApprovalFlow{Name: "broad", Rev: "1",
		Match: map[string]string{"kind": "sunstone-story"}}
	narrow := model.ApprovalFlow{Name: "narrow", Rev: "1",
		Match: map[string]string{"kind": "sunstone-story", "horizon": "bounded"}}
	labels := map[string]string{"kind": "sunstone-story", "horizon": "bounded", "extra": "x"}

	// The two-pair match beats the one-pair match, regardless of slice order.
	got := store.MatchFlow([]model.ApprovalFlow{broad, narrow}, labels)
	if got == nil || got.Name != "narrow" {
		t.Errorf("MatchFlow(broad, narrow) = %v, want narrow", got)
	}
	got = store.MatchFlow([]model.ApprovalFlow{narrow, broad}, labels)
	if got == nil || got.Name != "narrow" {
		t.Errorf("MatchFlow(narrow, broad) = %v, want narrow", got)
	}
}

func TestMatchFlowTiesBreakOnName(t *testing.T) {
	t.Parallel()
	zebra := model.ApprovalFlow{Name: "zebra", Rev: "1",
		Match: map[string]string{"kind": "sunstone-story"}}
	apple := model.ApprovalFlow{Name: "apple", Rev: "1",
		Match: map[string]string{"kind": "sunstone-story"}}
	labels := map[string]string{"kind": "sunstone-story"}

	// Equal specificity, slice order reversed either way: name order wins.
	got := store.MatchFlow([]model.ApprovalFlow{zebra, apple}, labels)
	if got == nil || got.Name != "apple" {
		t.Errorf("MatchFlow(zebra, apple) = %v, want apple", got)
	}
	got = store.MatchFlow([]model.ApprovalFlow{apple, zebra}, labels)
	if got == nil || got.Name != "apple" {
		t.Errorf("MatchFlow(apple, zebra) = %v, want apple", got)
	}
}

func TestRequirementsForEntityAgainstShippedStoryFlow(t *testing.T) {
	t.Parallel()
	flows, err := api.LoadApprovalFlows("")
	if err != nil {
		t.Fatal(err)
	}
	var story model.ApprovalFlow
	for _, f := range flows {
		if f.Name == "story" {
			story = f
		}
	}
	if story.Name == "" {
		t.Fatal("shipped flows do not include story")
	}

	cases := []struct {
		entityKind, name string
		wantLanes        []string
	}{
		{"deliverable", "Methodology", []string{"methodology/science-lead", "methodology/domain-expert"}},
		{"deliverable", "Scientific report", []string{"report/buddy", "report/expert", "report/journalist"}},
		{"deliverable", "Reproducible analysis", []string{"analysis/peer"}},
		{"deliverable", "Interview notes", nil},
		{"task", "anything", nil},
	}
	for _, c := range cases {
		got := store.RequirementsForEntity(story, c.entityKind, c.name)
		gotLanes := make([]string, len(got))
		for i, r := range got {
			gotLanes[i] = r.Lane
		}
		if !equalUnordered(gotLanes, c.wantLanes) {
			t.Errorf("RequirementsForEntity(story, %q, %q) lanes = %v, want %v",
				c.entityKind, c.name, gotLanes, c.wantLanes)
		}
	}

	// Case-insensitive target match.
	got := store.RequirementsForEntity(story, "deliverable", "METHODOLOGY")
	if len(got) != 2 {
		t.Errorf("case-insensitive target match: got %d lanes, want 2", len(got))
	}
}

func equalUnordered(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[string]int, len(a))
	for _, s := range a {
		seen[s]++
	}
	for _, s := range b {
		seen[s]--
	}
	for _, n := range seen {
		if n != 0 {
			return false
		}
	}
	return true
}

func TestFlowEntityKindsAreApprovalEntityKinds(t *testing.T) {
	t.Parallel()
	for _, k := range store.FlowEntityKinds {
		if !slices.Contains(model.ApprovalEntityKinds, k) {
			t.Errorf("FlowEntityKinds has %q, not in model.ApprovalEntityKinds %v", k, model.ApprovalEntityKinds)
		}
	}
}

// TestValidateFlowMilestones covers what a promoted project starts with.
func TestValidateFlowMilestones(t *testing.T) {
	t.Parallel()
	d := func(name, stage string, on ...string) model.FlowDeliverable {
		return model.FlowDeliverable{Name: name, Stage: stage, BuiltOn: on}
	}
	cases := []struct {
		name string
		ds   []model.FlowDeliverable
		want string // part of the refusal, "" when the flow is fine
	}{
		{"a chain, in any order and case", []model.FlowDeliverable{d("C", "story", "b", "A"), d("B", "report", "a"), d("A", "research")}, ""},
		{"no name", []model.FlowDeliverable{d(" ", "research")}, "no name"},
		{"no stage", []model.FlowDeliverable{d("A", "")}, "stage"},
		{"unknown stage", []model.FlowDeliverable{d("A", "draft")}, "stage"},
		{"one name twice", []model.FlowDeliverable{d("A", "research"), d("a", "research")}, "twice"},
		{"built on nothing we know", []model.FlowDeliverable{d("A", "research", "Z")}, "does not declare"},
		{"built on itself", []model.FlowDeliverable{d("A", "research", "a")}, "built on itself"},
		{"a cycle", []model.FlowDeliverable{d("A", "research", "C"), d("B", "research", "A"), d("C", "research", "B")}, "built on itself"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// One milestone each: built_on reaches across milestones.
			f := model.ApprovalFlow{Name: "x", Rev: "1"}
			for _, one := range c.ds {
				f.Milestones = append(f.Milestones, model.FlowMilestone{Title: "M", Deliverables: []model.FlowDeliverable{one}})
			}
			err := store.ValidateFlow(f)
			if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
				t.Errorf("ValidateFlow() = %v, want %q", err, c.want)
			}
		})
	}
	if err := store.ValidateFlow(model.ApprovalFlow{Name: "x", Rev: "1", Milestones: []model.FlowMilestone{{}}}); err == nil {
		t.Error("a milestone without a title is accepted")
	}
}

func TestValidateFlowRefusals(t *testing.T) {
	t.Parallel()
	valid := func() model.ApprovalFlow {
		return model.ApprovalFlow{
			Name: "x", Rev: "1",
			Requirements: []model.ApprovalRequirement{
				{Lane: "a", EntityKind: "task", Role: "r"},
			},
		}
	}
	cases := []struct {
		name    string
		mutate  func(model.ApprovalFlow) model.ApprovalFlow
		wantErr bool
	}{
		{"valid flow", func(f model.ApprovalFlow) model.ApprovalFlow { return f }, false},
		{"no name", func(f model.ApprovalFlow) model.ApprovalFlow { f.Name = ""; return f }, true},
		{"no rev", func(f model.ApprovalFlow) model.ApprovalFlow { f.Rev = ""; return f }, true},
		{"no lane", func(f model.ApprovalFlow) model.ApprovalFlow {
			f.Requirements[0].Lane = ""
			return f
		}, true},
		{"duplicate lane", func(f model.ApprovalFlow) model.ApprovalFlow {
			f.Requirements = append(f.Requirements, model.ApprovalRequirement{
				Lane: "a", EntityKind: "task", Role: "r2",
			})
			return f
		}, true},
		{"unknown entity kind", func(f model.ApprovalFlow) model.ApprovalFlow {
			f.Requirements[0].EntityKind = "milestone"
			return f
		}, true},
		{"pr entity kind refused", func(f model.ApprovalFlow) model.ApprovalFlow {
			f.Requirements[0].EntityKind = "pr"
			return f
		}, true},
		{"no role", func(f model.ApprovalFlow) model.ApprovalFlow {
			f.Requirements[0].Role = ""
			return f
		}, true},
		{"full commit hashes", func(f model.ApprovalFlow) model.ApprovalFlow {
			f.Requirements[0].Revision = "commit"
			return f
		}, false},
		{"unknown revision kind", func(f model.ApprovalFlow) model.ApprovalFlow {
			f.Requirements[0].Revision = "tag"
			return f
		}, true},
		{"self-review of a flow kind", func(f model.ApprovalFlow) model.ApprovalFlow {
			f.SelfReview = []string{"doc"}
			return f
		}, false},
		{"self-review of an unknown kind", func(f model.ApprovalFlow) model.ApprovalFlow {
			f.SelfReview = []string{"pr"}
			return f
		}, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := store.ValidateFlow(c.mutate(valid()))
			if (err != nil) != c.wantErr {
				t.Errorf("ValidateFlow() error = %v, wantErr %v", err, c.wantErr)
			}
		})
	}
}
