package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// renameRef runs RenameRef in its own event's transaction, the way the API
// does.
func renameRef(t *testing.T, s *Store, in model.RefRenameInput) (model.RefRenameResult, error) {
	t.Helper()
	var res model.RefRenameResult
	_, _, err := s.RecordDocEvent(t.Context(), "rename", "cli",
		fmt.Sprintf("rename-%d", docEventSeq.Add(1)), "ref.renamed", nil,
		func(tx *sql.Tx, eventID int64) error {
			var err error
			res, err = RenameRef(tx, s.Now(), in, eventID)
			return err
		})
	return res, err
}

func taskBody(t *testing.T, s *Store, id string) string {
	t.Helper()
	var body string
	if err := s.db.QueryRowContext(t.Context(), `SELECT coalesce(body, '') FROM tasks WHERE id = $1`, id).Scan(&body); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(body)
}

// TestRenameTask: a task's id changes, rows keyed by it follow, every
// citation is rewritten, the old id resolves to the new one and stays
// reserved, and renaming back releases it (WL-REQ-1945, WL-RULE-1946,
// WL-REQ-1947).
func TestRenameTask(t *testing.T) {
	s := openDocStore(t)
	ctx := t.Context()
	seedDocNoteTask(t, s, "P1-7")
	seedDocNoteTask(t, s, "P1-8")
	seedDocNoteTask(t, s, "P1-9")
	if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET body = 'Needs P1-7 and `+"`P1-7`"+`, not P1-70.' WHERE id = 'P1-8'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO task_edges (from_task, to_task, type, created_at) VALUES ('P1-8', 'P1-7', 'buildDependsOn', now())`); err != nil {
		t.Fatal(err)
	}
	r, err := s.AddRule(ctx, model.AddRuleInput{Project: "p1", Heading: "H", Body: "Done in P1-7."}, "stig")
	if err != nil {
		t.Fatal(err)
	}

	res, err := renameRef(t, s, model.RefRenameInput{From: "P1-7", To: "P1-50", Kind: "task"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Renames) != 1 || res.Renames[0].To != "P1-50" || len(res.Rewrites) < 2 {
		t.Errorf("result = %+v", res)
	}
	if got := taskBody(t, s, "P1-8"); got != "Needs P1-50 and `P1-50`, not P1-70." {
		t.Errorf("task body = %q", got)
	}
	var to string
	if err := s.db.QueryRowContext(ctx, `SELECT to_task FROM task_edges WHERE from_task = 'P1-8'`).Scan(&to); err != nil || to != "P1-50" {
		t.Errorf("edge = %q, %v", to, err)
	}
	rule, err := s.GetRule(ctx, "P1", r.Number)
	if err != nil || strings.TrimSpace(string(rule.Body)) != "Done in P1-50." {
		t.Errorf("rule = %+v, %v", rule, err)
	}
	got, err := s.GetTask(ctx, "P1-7")
	if err != nil || got.ID != "P1-50" {
		t.Errorf("GetTask(old) = %+v, %v", got, err)
	}
	var next int64
	if err := s.db.QueryRowContext(ctx, `SELECT next_task_num FROM projects WHERE id = 'p1'`).Scan(&next); err != nil || next != 51 {
		t.Errorf("counter = %d, %v", next, err)
	}
	if _, err := renameRef(t, s, model.RefRenameInput{From: "P1-9", To: "P1-7"}); !errors.Is(err, ErrRefTaken) {
		t.Errorf("rename onto a reserved ref: %v", err)
	}
	if _, err := renameRef(t, s, model.RefRenameInput{From: "P1-9", To: "P1-8"}); !errors.Is(err, ErrRefTaken) {
		t.Errorf("rename onto a live ref: %v", err)
	}
	if _, err := renameRef(t, s, model.RefRenameInput{From: "P1-50", To: "P1-7"}); err != nil {
		t.Errorf("rename back: %v", err)
	}
	if got := taskBody(t, s, "P1-8"); !strings.HasPrefix(got, "Needs P1-7 and `P1-7`") {
		t.Errorf("after rename back = %q", got)
	}
	if _, err := renameRef(t, s, model.RefRenameInput{From: "P1-7", To: "P1-51", Kind: "rule"}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("wrong kind: %v", err)
	}
}

// TestRenameTaskToProject: --project moves a task to another project under
// that project's next number.
func TestRenameTaskToProject(t *testing.T) {
	s := openDocStore(t)
	ctx := t.Context()
	if _, err := s.db.ExecContext(ctx, `INSERT INTO projects (id, name, key) VALUES ('p2','P2','P2')`); err != nil {
		t.Fatal(err)
	}
	seedDocNoteTask(t, s, "P1-7")
	res, err := renameRef(t, s, model.RefRenameInput{From: "P1-7", Project: "P2"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetTask(ctx, "P1-7")
	if err != nil || got.ID != res.Renames[0].To || got.Project != "p2" || !strings.HasPrefix(got.ID, "P2-") {
		t.Errorf("moved = %+v, %+v, %v", res, got, err)
	}
}

// TestRenameRule: a rule's number changes, its citations follow under
// either infix, and the old ref resolves to it.
func TestRenameRule(t *testing.T) {
	s := openDocStore(t)
	ctx := t.Context()
	a, err := s.AddRule(ctx, model.AddRuleInput{Project: "p1", Heading: "A", Body: "A."}, "stig")
	if err != nil {
		t.Fatal(err)
	}
	old := fmt.Sprintf("P1-REQ-%d", a.Number)
	b, err := s.AddRule(ctx, model.AddRuleInput{Project: "p1", Heading: "B", Body: model.Markdown(fmt.Sprintf("Needs %s and P1-RULE-%d.", old, a.Number))}, "stig")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := renameRef(t, s, model.RefRenameInput{From: old, To: "P1-REQ-100"}); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetRule(ctx, "P1", b.Number)
	if err != nil || strings.TrimSpace(string(got.Body)) != "Needs P1-REQ-100 and P1-REQ-100." {
		t.Errorf("citing rule = %q, %v", got.Body, err)
	}
	moved, err := s.GetRule(ctx, "P1", a.Number)
	if err != nil || moved.Number != 100 {
		t.Errorf("old ref = %+v, %v", moved, err)
	}
	c, err := s.AddRule(ctx, model.AddRuleInput{Project: "p1", Heading: "C", Body: "C."}, "stig")
	if err != nil || c.Number <= 100 {
		t.Errorf("next rule number = %d, %v", c.Number, err)
	}
}

// TestRenameUserStory: a user story's citations, written with either infix,
// follow its new number and end up with the US infix (WL-REQ-1642).
func TestRenameUserStory(t *testing.T) {
	s := openDocStore(t)
	ctx := t.Context()
	a, err := s.AddRule(ctx, model.AddRuleInput{Project: "p1", Heading: "A", Body: "A.", Kind: "userstory"}, "stig")
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.AddRule(ctx, model.AddRuleInput{Project: "p1", Heading: "B", Body: model.Markdown(fmt.Sprintf("Needs P1-US-%d and P1-RULE-%d.", a.Number, a.Number))}, "stig")
	if err != nil {
		t.Fatal(err)
	}
	res, err := renameRef(t, s, model.RefRenameInput{From: fmt.Sprintf("P1-RULE-%d", a.Number), To: "P1-US-100"})
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("P1-US-%d", a.Number); res.Renames[0].From != want || res.Renames[0].To != "P1-US-100" {
		t.Errorf("renamed %s to %s, want %s to P1-US-100", res.Renames[0].From, res.Renames[0].To, want)
	}
	got, err := s.GetRule(ctx, "P1", b.Number)
	if err != nil || strings.TrimSpace(string(got.Body)) != "Needs P1-US-100 and P1-US-100." {
		t.Errorf("citing rule = %q, %v", got.Body, err)
	}
}

// TestRenameDoc: a spec's number changes, a section citation keeps its
// fragment, and the old ref resolves to the spec.
func TestRenameDoc(t *testing.T) {
	s := openDocStore(t)
	ctx := t.Context()
	spec := mustAcceptedSpec(t, s, "025-renamed")
	seedDocNoteTask(t, s, "P1-1")
	if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET body = 'See P1-SPEC-25#sec-2.' WHERE id = 'P1-1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := renameRef(t, s, model.RefRenameInput{From: "P1-SPEC-25", To: "P1-SPEC-30"}); err != nil {
		t.Fatal(err)
	}
	if got := taskBody(t, s, "P1-1"); got != "See P1-SPEC-30#sec-2." {
		t.Errorf("task body = %q", got)
	}
	d, err := s.ResolveDocRef(ctx, "P1-SPEC-25")
	if err != nil || d.ID != spec.ID || d.Number != 30 {
		t.Errorf("old ref = %+v, %v", d, err)
	}
	if _, err := renameRef(t, s, model.RefRenameInput{From: "P1-SPEC-30", To: "P1-PLAN-3"}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("kind change: %v", err)
	}
}

// TestRenameDryRunWritesNothing: rolling the transaction back leaves the
// node and its citations as they were.
func TestRenameDryRunWritesNothing(t *testing.T) {
	s := openDocStore(t)
	seedDocNoteTask(t, s, "P1-7")
	errRollback := errors.New("rollback")
	var res model.RefRenameResult
	_, _, err := s.RecordDocEvent(t.Context(), "rename", "cli", "dry", "ref.renamed", nil,
		func(tx *sql.Tx, eventID int64) error {
			var err error
			if res, err = RenameRef(tx, s.Now(), model.RefRenameInput{From: "P1-7", To: "P1-8", DryRun: true}, eventID); err != nil {
				return err
			}
			return errRollback
		})
	if !errors.Is(err, errRollback) || res.Renames[0].To != "P1-8" {
		t.Fatalf("dry run = %+v, %v", res, err)
	}
	if _, err := s.GetTask(t.Context(), "P1-7"); err != nil {
		t.Errorf("task moved in a dry run: %v", err)
	}
}

// TestRenameSpecToProject: a spec moved to another project takes every rule
// it arranges, each renumbered there, and a citation of one follows it.
func TestRenameSpecToProject(t *testing.T) {
	s := openDocStore(t)
	ctx := t.Context()
	if _, err := s.db.ExecContext(ctx, `INSERT INTO projects (id, name, key) VALUES ('p2','P2','P2')`); err != nil {
		t.Fatal(err)
	}
	spec := mustAcceptedSpec(t, s, "025-moving")
	var ruleRef string
	if err := s.db.QueryRowContext(ctx, `SELECT 'P1-' || CASE WHEN r.kind IN ('requirement','catalogue') THEN 'REQ' ELSE 'RULE' END || '-' || r.number
	  FROM doc_rules a JOIN rules r ON r.id = a.rule_id WHERE a.doc_id = $1 ORDER BY a.position LIMIT 1`, spec.ID).Scan(&ruleRef); err != nil {
		t.Fatal(err)
	}
	seedDocNoteTask(t, s, "P1-1")
	if _, err := s.db.ExecContext(ctx, `UPDATE tasks SET body = $1 WHERE id = 'P1-1'`, "See "+ruleRef+"."); err != nil {
		t.Fatal(err)
	}
	res, err := renameRef(t, s, model.RefRenameInput{From: "P1-SPEC-25", Project: "P2"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Renames) < 2 || res.Renames[0].To != "P2-SPEC-1" {
		t.Fatalf("renames = %+v", res.Renames)
	}
	var movedTo string
	for _, r := range res.Renames {
		if r.From == ruleRef {
			movedTo = r.To
		}
	}
	if !strings.HasPrefix(movedTo, "P2-") || taskBody(t, s, "P1-1") != "See "+movedTo+"." {
		t.Errorf("rule %s moved to %q; task body %q", ruleRef, movedTo, taskBody(t, s, "P1-1"))
	}
	if _, err := renameRef(t, s, model.RefRenameInput{From: movedTo, Project: "P1"}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("moving an arranged rule alone: %v", err)
	}
}
