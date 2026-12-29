package store

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// openMarkStore seeds the empty projects p2 and g, g being the glossary
// project. p1 comes from openDocStore.
func openMarkStore(t *testing.T) *Store {
	t.Helper()
	s := openDocStore(t)
	WithGlossaryProject("g")(s)
	t.Cleanup(func() { termGlossary.Store(nil) })
	if _, err := s.db.ExecContext(context.Background(),
		`INSERT INTO projects (id, name, key) VALUES ('p2','P2','P2'), ('g','GL','GL')`); err != nil {
		t.Fatal(err)
	}
	return s
}

func addRule(t *testing.T, s *Store, project, kind, heading, body string) *model.Rule {
	t.Helper()
	r, err := s.AddRule(context.Background(), model.AddRuleInput{Project: project, Kind: kind,
		Heading: model.Markdown(heading), Body: model.Markdown(body)}, "stig")
	if err != nil {
		t.Fatalf("add %s %q: %v", project, heading, err)
	}
	return r
}

func reviseText(t *testing.T, s *Store, r *model.Rule, heading, body string) {
	t.Helper()
	if _, err := s.EditRule(context.Background(), r.ProjectKey, r.Number,
		model.EditRuleInput{Heading: model.Markdown(heading), Body: model.Markdown(body)}, "stig"); err != nil {
		t.Fatalf("edit %s: %v", r.Ref, err)
	}
}

// wantDeps checks r's outgoing specDependsOn edges, as "<ref> <source>".
func wantDeps(t *testing.T, s *Store, when string, r *model.Rule, want ...string) {
	t.Helper()
	full, err := s.GetRule(context.Background(), r.ProjectKey, r.Number)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range full.Edges {
		if e.Type == "specDependsOn" && e.From == full.Ref {
			got = append(got, e.To+" "+e.Source)
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("%s: %s depends on %v, want %v", when, r.Ref, got, want)
	}
}

func ruleTx(t *testing.T, s *Store, fn func(tx *sql.Tx, eventID int64) error) {
	t.Helper()
	if err := s.Tx(context.Background(), func(tx *sql.Tx) error { return fn(tx, txEventID(t, tx)) }); err != nil {
		t.Fatal(err)
	}
}

// TestTermEdgesFollowTheText: a mark gives a derived edge to the term's
// definition, an unmarked word or a mark in code gives none, and removing
// the mark removes the edge (WL-REQ-1640).
func TestTermEdgesFollowTheText(t *testing.T) {
	s := openMarkStore(t)
	reg := newStoreMetrics(prometheus.NewRegistry())
	termEdgeMetrics.Store(reg)
	t.Cleanup(func() { termEdgeMetrics.Store(nil) })
	task := addRule(t, s, "p1", "definition", "Task", "A [[task]] is a unit of work.")
	plan := addRule(t, s, "p1", "definition", "Plan", "Text.")
	wantDeps(t, s, "a definition marking itself", task)

	r := addRule(t, s, "p1", "requirement", "R", "A [[Task]] starts.")
	wantDeps(t, s, "[[Task]]", r, task.Ref+" derived")
	reviseText(t, s, r, "R", "Many [[task|tasks]] start.")
	wantDeps(t, s, "[[task|tasks]]", r, task.Ref+" derived")
	reviseText(t, s, r, "R", "Many [[Task|tasks]] start a [[Plan]].")
	wantDeps(t, s, "two marks", r, task.Ref+" derived", plan.Ref+" derived")
	reviseText(t, s, r, "R", "A task starts, as `[[Plan]]`.\n\n```\n[[Plan]]\n```")
	wantDeps(t, s, "a bare word and marks in code", r)

	if add, rm := testutil.ToFloat64(reg.ruleTermEdges.WithLabelValues("add")), testutil.ToFloat64(reg.ruleTermEdges.WithLabelValues("remove")); add != 2 || rm != 2 {
		t.Errorf("worklode_rule_term_edges_total add=%v remove=%v, want 2 and 2", add, rm)
	}
}

// TestTermEdgesFromAnEscapedTerm: a backslash escape in a mark's term is only
// its spelling (WL-REQ-1640, WL-REQ-1871). A write stores `[[done\_state]]`
// without the escape, and keeps the one in `[[A\*]]` beside other escapes.
func TestTermEdgesFromAnEscapedTerm(t *testing.T) {
	s := openMarkStore(t)
	state := addRule(t, s, "p1", "definition", "done_state", "Text.")
	r := addRule(t, s, "p1", "requirement", "R", `Set [[done\_state]].`)
	wantDeps(t, s, `[[done\_state]]`, r, state.Ref+" derived")
	star := addRule(t, s, "p1", "definition", "A*", "Text.")
	reviseText(t, s, r, "R", `Run [[A\*]], \*not\* B.`)
	if got, err := s.GetRule(context.Background(), r.ProjectKey, r.Number); err != nil || strings.TrimSpace(string(got.Body)) != `Run [[A\*]], \*not\* B.` {
		t.Fatalf("stored %q, %v", got.Body, err)
	}
	wantDeps(t, s, `[[A\*]]`, r, star.Ref+" derived")
	reviseText(t, s, r, "R", "Set [[done_state]]\\(x) and \\`[[A*]]\\`.")
	wantDeps(t, s, "escapes beside the marks", r, state.Ref+" derived", star.Ref+" derived")
}

// TestTermEdgesFromSpecText: the rules a spec write creates or edits get
// their term edges too.
func TestTermEdgesFromSpecText(t *testing.T) {
	s := openMarkStore(t)
	task := addRule(t, s, "p1", "definition", "Task", "Work.")
	d := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "t", CreatedBy: "stig",
		Body: "---\nstatus: draft\n---\n# T\n\n## 1. A {#sec-1}\n\nA [[Task]].\n"})
	a := &model.Rule{ProjectKey: "P1", Number: 2, Ref: "P1-REQ-2"}
	wantDeps(t, s, "created", a, task.Ref+" derived")
	ruleTx(t, s, func(tx *sql.Tx, eventID int64) error {
		_, err := UpdateDocBody(tx, s.Now(), d.ID, "# T\n\n## 1. A {#sec-1}\n\nA task.\n", 0, eventID)
		return err
	})
	wantDeps(t, s, "edited", a)
}

// TestTermEdgesResolution: the project's own definition wins over the
// instance glossary's, and other projects' definitions never match
// (WL-REQ-1368).
func TestTermEdgesResolution(t *testing.T) {
	s := openMarkStore(t)
	inst := addRule(t, s, "g", "definition", "Task", "Instance.")
	r1 := addRule(t, s, "p1", "requirement", "R", "A [[Task]].")
	r2 := addRule(t, s, "p2", "requirement", "R", "A [[Task]].")
	wantDeps(t, s, "instance only", r1, inst.Ref+" derived")

	own := addRule(t, s, "p1", "definition", "Task", "Ours.")
	wantDeps(t, s, "own definition added", r1, own.Ref+" derived")
	wantDeps(t, s, "own definition added", r2, inst.Ref+" derived")

	reviseText(t, s, own, "Job", "Ours.")
	wantDeps(t, s, "own definition renamed", r1, inst.Ref+" derived")
	reviseText(t, s, own, "Task", "Ours.")
	wantDeps(t, s, "own definition renamed back", r1, own.Ref+" derived")

	ruleTx(t, s, func(tx *sql.Tx, eventID int64) error {
		return SetRuleStatus(tx, s.Now(), ruleID(t, s, "P1", own.Number), "withdrawn", eventID)
	})
	wantDeps(t, s, "own definition withdrawn", r1, inst.Ref+" derived")

	if err := setKind(t, s, "GL", inst.Number, "requirement"); err != nil {
		t.Fatal(err)
	}
	wantDeps(t, s, "instance definition changes kind", r1)
	wantDeps(t, s, "instance definition changes kind", r2)
	if err := setKind(t, s, "GL", inst.Number, "definition"); err != nil {
		t.Fatal(err)
	}
	wantDeps(t, s, "instance definition back, every project", r1, "GL-RULE-1 derived")
	wantDeps(t, s, "instance definition back, every project", r2, "GL-RULE-1 derived")
}

// TestTermEdgesManualWins: a manual specDependsOn to a definition is never
// added to, removed or turned derived, and an architect may write one over a
// derived edge.
func TestTermEdgesManualWins(t *testing.T) {
	s := openMarkStore(t)
	task := addRule(t, s, "p1", "definition", "Task", "Work.")
	r := addRule(t, s, "p1", "requirement", "R", "A task.")
	link := func(from *model.Rule) {
		ruleTx(t, s, func(tx *sql.Tx, eventID int64) error {
			return LinkRules(tx, ruleID(t, s, "P1", from.Number), ruleID(t, s, "P1", task.Number), "specDependsOn", eventID)
		})
	}
	link(r)
	reviseText(t, s, r, "R", "A [[Task]].")
	wantDeps(t, s, "marked", r, task.Ref+" manual")
	reviseText(t, s, r, "R", "A task again.")
	wantDeps(t, s, "mark removed", r, task.Ref+" manual")

	r2 := addRule(t, s, "p1", "requirement", "R2", "A [[Task]].")
	wantDeps(t, s, "derived", r2, task.Ref+" derived")
	link(r2)
	wantDeps(t, s, "linked by hand", r2, task.Ref+" manual")
}

// TestTermEdgesSkipRefined: a rule gets no term edge to a definition it
// already reaches over refines, at any distance.
func TestTermEdgesSkipRefined(t *testing.T) {
	s := openMarkStore(t)
	task := addRule(t, s, "p1", "definition", "Task", "Work.")
	mid := addRule(t, s, "p1", "requirement", "Mid", "x")
	r := addRule(t, s, "p1", "requirement", "R", "x")
	for _, e := range [][2]int64{{mid.Number, task.Number}, {r.Number, mid.Number}} {
		ruleTx(t, s, func(tx *sql.Tx, eventID int64) error {
			return LinkRules(tx, ruleID(t, s, "P1", e[0]), ruleID(t, s, "P1", e[1]), "refines", eventID)
		})
	}
	reviseText(t, s, r, "R", "A [[Task]].")
	wantDeps(t, s, "refines a refiner of the definition", r)
}

// TestTermEdgesFollowAMove: a definition moved to another project stops
// resolving in the old one and starts in the new one.
func TestTermEdgesFollowAMove(t *testing.T) {
	s := openMarkStore(t)
	task := addRule(t, s, "p1", "definition", "Task", "Work.")
	r1 := addRule(t, s, "p1", "requirement", "R", "A [[Task]].")
	r2 := addRule(t, s, "p2", "requirement", "R", "A [[Task]].")
	wantDeps(t, s, "before", r1, task.Ref+" derived")
	if _, err := renameRef(t, s, model.RefRenameInput{From: task.Ref, To: "P2-RULE-9"}); err != nil {
		t.Fatal(err)
	}
	wantDeps(t, s, "moved away", r1)
	wantDeps(t, s, "moved in", r2, "P2-RULE-9 derived")
}
