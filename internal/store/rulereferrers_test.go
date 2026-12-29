package store

import (
	"database/sql"
	"errors"
	"reflect"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestRuleReferrers covers WL-REQ-1974: every kind of link to a rule is one
// entry per edge, and exactly the entries that WL-REQ-1665 counts are marked.
func TestRuleReferrers(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	ctx := t.Context()
	doc := func(kind string, number int, slug, body, status string) *model.Doc {
		t.Helper()
		d := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: kind, Number: number, Slug: slug, Body: body, CreatedBy: "stig"})
		if status != "draft" {
			setDocStatus(t, s, d.ID, status)
		}
		return d
	}
	task := func(in TaskInput, state string) string {
		t.Helper()
		in.ProjectID, in.Priority, in.Kind, in.CreatedBy = "p1", "medium", "feature", "stig"
		if in.Body == "" {
			in.Body = "body"
		}
		tk := createTask(t, s, taskTestNow, in)
		walkTo(t, s, tk.ID, state)
		return tk.ID
	}

	// 025-a's sec-1, sec-2 and sec-2.1 are rules 1-3, 026-b's rule is 4,
	// 027-c's 5 and 032-m's 6.
	specA := doc("spec", 25, "025-a", specBody, "accepted")
	doc("spec", 26, "026-b", referrerSpecBody("025-a", "sec-2"), "accepted")
	doc("spec", 27, "027-c", referrerSpecBody("025-a", "sec-2"), "draft")
	doc("spec", 32, "032-m", "---\nstatus: draft\n---\n\n# Mentions\n\nSee P1-REQ-2.\n\n## 1. Prose {#sec-1}\n\nAs P1-REQ-2 and again P1-REQ-2 say.\n", "draft")
	plan := doc("plan", 30, "030-p", referrerPlanBody("025-a", "sec-2"), "accepted")
	doc("plan", 31, "031-q", "---\nstatus: draft\ncovers:\n  - 025-a.md#sec-1\ndefers:\n  - spec: 025-a.md#sec-2\n    to: 030-p.md\n---\n\n# Deferring plan\n\n## Tasks\n\n### Task 1 — Do it\n\nBody.\n", "draft")

	claimed := task(TaskInput{Title: "claimed", PlanDoc: plan.ID, PlanTaskKey: "Task 1"}, "in_progress")
	task(TaskInput{Title: "delivered", PlanDoc: plan.ID, PlanTaskKey: "Task 2"}, "merged")
	governed := task(TaskInput{Title: "governed"}, "ready")
	aboutRule := task(TaskInput{Title: "about the rule", AboutRule: ruleID(t, s, "P1", 2), AboutRuleVersion: 1}, "ready")
	aboutSection := task(TaskInput{Title: "about its section", AboutDoc: specA.ID, AboutAnchor: "sec-2"}, "ready")
	mention := task(TaskInput{Title: "mentions P1-REQ-2", Body: "Change P1-REQ-2."}, "ready")
	deleted := task(TaskInput{Title: "deleted", Body: "Change P1-REQ-2."}, "ready")

	if err := s.Tx(ctx, func(tx *sql.Tx) error {
		ev := txEventID(t, tx)
		for _, e := range []struct {
			from, to int64
			typ      string
		}{{4, 2, "amends"}, {5, 2, "refines"}, {2, 6, "conflictsWith"}, {2, 1, "refines"}} {
			if err := LinkRules(tx, ruleID(t, s, "P1", e.from), ruleID(t, s, "P1", e.to), e.typ, ev); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`UPDATE tasks SET deleted_at = now() WHERE id = $1`, deleted); err != nil {
			return err
		}
		for _, id := range []string{claimed, governed} {
			if err := Govern(tx, id, ruleID(t, s, "P1", 2), "manual", false, ev); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	got, err := s.RuleReferrers(ctx, "P1", 2)
	if err != nil {
		t.Fatal(err)
	}
	want := []model.RuleReferrer{
		{Kind: "doc", Ref: "P1-PLAN-30", Edge: "covers", Title: "Covering plan", Status: "accepted"},
		{Kind: "doc", Ref: "P1-PLAN-31", Edge: "defers", Title: "Deferring plan", Status: "draft"},
		{Kind: "doc", Ref: "P1-SPEC-25", Edge: "arranges", Title: string(specA.Title), Status: "accepted"},
		{Kind: "doc", Ref: "P1-SPEC-26", Edge: "requires", Title: "Referring spec", Status: "accepted", Substantive: true},
		{Kind: "doc", Ref: "P1-SPEC-27", Edge: "requires", Title: "Referring spec", Status: "draft"},
		{Kind: "doc", Ref: "P1-SPEC-32", Edge: "references", Title: "Mentions", Status: "draft"},
		{Kind: "rule", Ref: "P1-REQ-4", Edge: "amends", Title: "Scope", Status: "draft", Substantive: true},
		{Kind: "rule", Ref: "P1-REQ-5", Edge: "refines", Title: "Scope", Status: "draft"},
		{Kind: "rule", Ref: "P1-REQ-6", Edge: "conflictsWith", Title: "Prose", Status: "draft"},
		{Kind: "rule", Ref: "P1-REQ-6", Edge: "references", Title: "Prose", Status: "draft"},
		{Kind: "task", Ref: claimed, Edge: "covers", Title: "claimed", Status: "in_progress", Substantive: true},
		{Kind: "task", Ref: claimed, Edge: "governedBy", Title: "claimed", Status: "in_progress"},
		{Kind: "task", Ref: governed, Edge: "governedBy", Title: "governed", Status: "ready"},
		{Kind: "task", Ref: aboutRule, Edge: "about", Title: "about the rule", Status: "ready"},
		{Kind: "task", Ref: aboutSection, Edge: "about", Title: "about its section", Status: "ready"},
		{Kind: "task", Ref: mention, Edge: "references", Title: "mentions P1-REQ-2", Status: "ready"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("RuleReferrers:\n got %+v\nwant %+v", got, want)
	}

	// The gate and the list agree on every rule: P1-REQ-3 has only its plan's
	// claimed task, P1-REQ-4 and later have nothing that counts.
	for n := int64(1); n <= 6; n++ {
		refs, err := s.RuleReferrers(ctx, "P1", n)
		if err != nil {
			t.Fatal(err)
		}
		marked := false
		for _, r := range refs {
			marked = marked || r.Substantive
		}
		var gate string
		if err := s.Tx(ctx, func(tx *sql.Tx) (err error) {
			gate, err = ruleGate(tx, ruleID(t, s, "P1", n), 1, false)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if marked != (gate == "referrer") || marked != (n == 2 || n == 3) {
			t.Errorf("P1-REQ-%d: marked = %v, gate = %q", n, marked, gate)
		}
	}

	if _, err := s.RuleReferrers(ctx, "P1", 99); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown rule: got %v, want ErrNotFound", err)
	}
}
