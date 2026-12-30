package store

import (
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// doneStore holds project cow with COW-DEL-1 and COW-DEL-2 and project ukr with
// UKR-DEL-1.
func doneStore(t *testing.T) *Store {
	t.Helper()
	s := deliverableStore(t)
	if err := s.CreateProject(t.Context(), "ukr", "Ukraine", "UKR"); err != nil {
		t.Fatal(err)
	}
	for _, in := range []DeliverableInput{
		{ProjectID: "cow", Name: "Casualty dataset", Description: "Cleaned counts,\n2022 to 2024", URL: "https://example.org/data"},
		{ProjectID: "cow", Name: "Report"},
		{ProjectID: "ukr", Name: "Other"},
	} {
		if _, err := createDeliverable(s, in); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func doneTask(t *testing.T, s *Store, project string) string {
	t.Helper()
	return createTask(t, s, s.Now(), TaskInput{ProjectID: project, Title: "A task", Priority: "medium", Kind: "feature"}).ID
}

func setDone(t *testing.T, s *Store, task string, refs []string) error {
	t.Helper()
	_, _, err := s.RecordEvent(t.Context(), "cli", nextExt(t), "task.updated", nil,
		func(tx *sql.Tx, eventID int64) error {
			return SetTaskDeliverables(tx, s.Now(), task, refs, eventID)
		})
	return err
}

func projectDefault(t *testing.T, s *Store, id string) []string {
	t.Helper()
	p, err := s.GetProject(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return p.DefaultDeliverables
}

// TestDoneDeclarationsMigration: the backfill gives merge to a project with a
// repo and manual to one without, every existing task inherits, nothing else on
// the rows moves, and the migration goes down and up again (WL-REQ-132).
func TestDoneDeclarationsMigration(t *testing.T) {
	t.Parallel()
	s := OpenUnmigratedTestStore(t)
	version := migrationVersion(t, "done-declarations.up.sql")
	if err := s.Migrate(migrationsThrough(t, version-1)); err != nil {
		t.Fatalf("migrate through %d: %v", version-1, err)
	}
	db := s.DBForTests()
	exec := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO projects (id, name, key) VALUES ('code', 'Code', 'CODE'), ('paper', 'Paper', 'PAPER')`)
	exec(`INSERT INTO project_repos (project_id, repo) VALUES ('code', 'acme/a'), ('code', 'acme/b')`)
	exec(`INSERT INTO tasks (id, project_id, title, priority, kind, state, created_at, updated_at)
	      VALUES ('CODE-1', 'code', 'T', 'medium', 'feature', 'ready', now(), now())`)
	row := func(table, drop string) string {
		t.Helper()
		var got string
		if err := db.QueryRow(`SELECT jsonb_agg(to_jsonb(x) - '` + drop + `' ORDER BY id)::text FROM ` + table + ` x`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	projects, tasks := row("projects", ""), row("tasks", "")

	migrateTo(t, s, uint(version))
	check := func() {
		t.Helper()
		if got := projectDefault(t, s, "code"); !reflect.DeepEqual(got, []string{"merge"}) {
			t.Errorf("project with repos = %v, want [merge]", got)
		}
		if got := projectDefault(t, s, "paper"); !reflect.DeepEqual(got, []string{"manual"}) {
			t.Errorf("project without repos = %v, want [manual]", got)
		}
		var inherits bool
		if err := db.QueryRow(`SELECT deliverables IS NULL FROM tasks WHERE id = 'CODE-1'`).Scan(&inherits); err != nil || !inherits {
			t.Errorf("existing task inherits = %v, %v", inherits, err)
		}
	}
	check()
	if got := row("projects", "default_deliverables"); got != projects {
		t.Errorf("projects changed beyond the new column:\n%s\n%s", projects, got)
	}
	if got := row("tasks", "deliverables"); got != tasks {
		t.Errorf("tasks changed beyond the new column:\n%s\n%s", tasks, got)
	}

	migrateTo(t, s, uint(version-1))
	if got := row("projects", ""); got != projects {
		t.Errorf("projects after down = %s, want %s", got, projects)
	}
	migrateTo(t, s, uint(version))
	check()
}

// TestProjectDefaultFollowsFirstRepo: a project starts closed by hand and turns
// to merge with its first repo; a default somebody chose is left alone
// (WL-REQ-132).
func TestProjectDefaultFollowsFirstRepo(t *testing.T) {
	t.Parallel()
	s := doneStore(t)
	ctx := t.Context()
	if got := projectDefault(t, s, "cow"); !reflect.DeepEqual(got, []string{"manual"}) {
		t.Fatalf("new project = %v, want [manual]", got)
	}
	if err := s.AddRepo(ctx, "cow", "acme/cow"); err != nil {
		t.Fatal(err)
	}
	if got := projectDefault(t, s, "cow"); !reflect.DeepEqual(got, []string{"merge"}) {
		t.Fatalf("after the first repo = %v, want [merge]", got)
	}
	// Back to manual by hand: a second repo does not undo that.
	if err := s.SetProjectDefaultDeliverables(ctx, "cow", []string{"manual"}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddRepo(ctx, "cow", "acme/cow2"); err != nil {
		t.Fatal(err)
	}
	if got := projectDefault(t, s, "cow"); !reflect.DeepEqual(got, []string{"manual"}) {
		t.Errorf("after a second repo = %v, want the chosen [manual]", got)
	}

	for _, chosen := range [][]string{{"UKR-DEL-1"}, {}} {
		if err := s.SetProjectDefaultDeliverables(ctx, "ukr", chosen); err != nil {
			t.Fatal(err)
		}
		if err := s.AddRepo(ctx, "ukr", "acme/ukr"); err != nil {
			t.Fatal(err)
		}
		if got := projectDefault(t, s, "ukr"); !reflect.DeepEqual(got, chosen) {
			t.Errorf("chosen default after a repo = %v, want %v", got, chosen)
		}
		if err := s.RemoveRepo(ctx, "acme/ukr"); err != nil {
			t.Fatal(err)
		}
	}

	// A refused mapping changes nothing.
	if err := s.CreateProject(ctx, "third", "Third", "THI"); err != nil {
		t.Fatal(err)
	}
	if err := s.AddRepo(ctx, "third", "acme/cow"); !errors.Is(err, ErrRepoTaken) {
		t.Errorf("AddRepo of a taken repo = %v, want ErrRepoTaken", err)
	}
	if got := projectDefault(t, s, "third"); !reflect.DeepEqual(got, []string{"manual"}) {
		t.Errorf("after a refused repo = %v, want [manual]", got)
	}
}

// TestValidDoneRefs: merge, manual and the project's own deliverables are the
// whole vocabulary (WL-REQ-133), and a refusal names the entry.
func TestValidDoneRefs(t *testing.T) {
	t.Parallel()
	s := doneStore(t)
	check := func(refs ...string) error {
		return s.Tx(t.Context(), func(tx *sql.Tx) error { return ValidDoneRefs(tx, "cow", refs) })
	}
	for _, ok := range [][]string{nil, {}, {"merge"}, {"manual"}, {"COW-DEL-1"}, {"COW-DEL-2", "merge", "manual", "COW-DEL-1"}} {
		if err := check(ok...); err != nil {
			t.Errorf("%v refused: %v", ok, err)
		}
	}
	for _, tc := range []struct {
		refs []string
		bad  string
	}{
		{[]string{"merge", "review"}, `"review"`},
		{[]string{"Merge"}, `"Merge"`},
		{[]string{""}, `""`},
		{[]string{" merge"}, `" merge"`},
		{[]string{"cow-del-1"}, `"cow-del-1"`},
		{[]string{"COW-DEL-999"}, `"COW-DEL-999"`},
		{[]string{"COW-1"}, `"COW-1"`},
		{[]string{"COW-DEL-1", "UKR-DEL-1"}, "UKR-DEL-1"},
		{[]string{"merge", "merge"}, `"merge"`},
		{[]string{"COW-DEL-1", "COW-DEL-1"}, `"COW-DEL-1"`},
	} {
		err := check(tc.refs...)
		if !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), tc.bad) {
			t.Errorf("%q = %v, want ErrInvalidInput naming %s", tc.refs, err, tc.bad)
		}
	}
}

// TestEffectiveDeclaration: a task's own list replaces the project's and is
// never merged with it, and an empty list is an answer, not a gap (WL-REQ-131).
func TestEffectiveDeclaration(t *testing.T) {
	t.Parallel()
	s := doneStore(t)
	ctx := t.Context()
	task := doneTask(t, s, "cow")
	if err := s.SetProjectDefaultDeliverables(ctx, "cow", []string{"merge", "COW-DEL-2"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ own, want []string }{
		{nil, []string{"merge", "COW-DEL-2"}},
		{[]string{}, []string{}},
		{[]string{"COW-DEL-1"}, []string{"COW-DEL-1"}},
		{[]string{"manual", "COW-DEL-1", "merge"}, []string{"manual", "COW-DEL-1", "merge"}},
		{nil, []string{"merge", "COW-DEL-2"}},
	} {
		if err := setDone(t, s, task, tc.own); err != nil {
			t.Fatal(err)
		}
		got, err := s.EffectiveDeclaration(ctx, task)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("own %#v: effective = %#v, %v, want %#v", tc.own, got, err, tc.want)
		}
		stored, err := s.GetTask(ctx, task)
		if err != nil || !reflect.DeepEqual(stored.Deliverables, tc.own) {
			t.Errorf("own %#v: task reads %#v, %v", tc.own, stored.Deliverables, err)
		}
	}
	if err := setDone(t, s, task, []string{"UKR-DEL-1"}); !errors.Is(err, ErrInvalidInput) {
		t.Errorf("another project's deliverable = %v, want ErrInvalidInput", err)
	}
	if err := setDone(t, s, "COW-999", nil); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown task = %v, want ErrNotFound", err)
	}
	if err := s.SetProjectDefaultDeliverables(ctx, "nope", []string{"review"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown project = %v, want ErrNotFound", err)
	}
	if _, err := s.EffectiveDeclaration(ctx, "COW-999"); !errors.Is(err, ErrNotFound) {
		t.Errorf("EffectiveDeclaration of an unknown task = %v, want ErrNotFound", err)
	}
}

// TestBriefDefinitionOfDone: the brief carries the effective declaration in
// prose, one line per reference, and in structured form (WL-REQ-134).
func TestBriefDefinitionOfDone(t *testing.T) {
	t.Parallel()
	s := doneStore(t)
	ctx := t.Context()
	task := doneTask(t, s, "cow")
	brief := func() (string, []model.BriefDeliverable) {
		t.Helper()
		b, err := s.Brief(ctx, task, BriefOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if b.DefinitionOfDone == nil {
			return "<nil>", b.Deliverables
		}
		return *b.DefinitionOfDone, b.Deliverables
	}

	if prose, refs := brief(); prose != doneManualText || !reflect.DeepEqual(refs, []model.BriefDeliverable{{Ref: "manual", Kind: "manual"}}) {
		t.Errorf("no repo: %q %+v", prose, refs)
	}
	if err := s.AddRepo(ctx, "cow", "acme/cow"); err != nil {
		t.Fatal(err)
	}
	if prose, refs := brief(); prose != doneMergeText || !reflect.DeepEqual(refs, []model.BriefDeliverable{{Ref: "merge", Kind: "merge"}}) {
		t.Errorf("with a repo: %q %+v", prose, refs)
	}
	if err := setDone(t, s, task, []string{}); err != nil {
		t.Fatal(err)
	}
	if prose, refs := brief(); prose != "<nil>" || refs == nil || len(refs) != 0 {
		t.Errorf("explicitly empty: %q %#v, want null and an empty list", prose, refs)
	}

	if _, _, err := s.RecordEvent(ctx, "cli", nextExt(t), "deliverable.reported", nil, func(tx *sql.Tx, eventID int64) error {
		return ReportDeliverableState(tx, eventID, s.Now(), "COW-DEL-1", "published", "cli", "stig", "")
	}); err != nil {
		t.Fatal(err)
	}
	if err := setDone(t, s, task, []string{"COW-DEL-2", "COW-DEL-1", "merge"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM deliverables WHERE id = 'COW-DEL-2'`); err != nil {
		t.Fatal(err)
	}
	prose, refs := brief()
	want := []model.BriefDeliverable{
		{Ref: "COW-DEL-2", Kind: "deliverable"},
		{Ref: "COW-DEL-1", Kind: "deliverable", Name: "Casualty dataset", Description: "Cleaned counts,\n2022 to 2024",
			URL: "https://example.org/data", ReportedState: "published", ReportedProvenance: "user_reported"},
		{Ref: "merge", Kind: "merge"},
	}
	if !reflect.DeepEqual(refs, want) {
		t.Errorf("deliverables = %+v\nwant %+v", refs, want)
	}
	wantProse := "The deliverable COW-DEL-2 was deleted, so nothing says what this part of the task should produce.\n" +
		"Casualty dataset (deliverable COW-DEL-1) is delivered: Cleaned counts, 2022 to 2024 (https://example.org/data)\n" +
		doneMergeText
	if prose != wantProse {
		t.Errorf("definition of done =\n%s\nwant\n%s", prose, wantProse)
	}
}

// TestRenameDoneRefs: a renamed deliverable is renamed in every declaration, and
// a move that would leave a declaration naming another project's deliverable is
// refused (WL-REQ-133, WL-REQ-1945).
func TestRenameDoneRefs(t *testing.T) {
	t.Parallel()
	s := doneStore(t)
	ctx := t.Context()
	task, plain := doneTask(t, s, "cow"), doneTask(t, s, "cow")
	if err := setDone(t, s, task, []string{"merge", "COW-DEL-1"}); err != nil {
		t.Fatal(err)
	}
	if err := setDone(t, s, plain, []string{"manual"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetProjectDefaultDeliverables(ctx, "cow", []string{"COW-DEL-1", "COW-DEL-2"}); err != nil {
		t.Fatal(err)
	}
	if _, err := renameRef(t, s, model.RefRenameInput{From: "COW-DEL-1", To: "COW-DEL-9"}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.EffectiveDeclaration(ctx, task); err != nil || !reflect.DeepEqual(got, []string{"merge", "COW-DEL-9"}) {
		t.Errorf("task after rename = %v, %v", got, err)
	}
	if got := projectDefault(t, s, "cow"); !reflect.DeepEqual(got, []string{"COW-DEL-9", "COW-DEL-2"}) {
		t.Errorf("project after rename = %v", got)
	}

	refused := func(from, want string) {
		t.Helper()
		_, err := renameRef(t, s, model.RefRenameInput{From: from, Project: "UKR"})
		if !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), want) {
			t.Errorf("move of %s = %v, want ErrInvalidInput saying %q", from, err, want)
		}
	}
	refused("COW-DEL-9", "default deliverables")
	if err := s.SetProjectDefaultDeliverables(ctx, "cow", []string{"merge"}); err != nil {
		t.Fatal(err)
	}
	refused("COW-DEL-9", "closes 1 task")
	refused(task, "COW-DEL-9")
	if _, err := renameRef(t, s, model.RefRenameInput{From: "COW-DEL-2", Project: "UKR"}); err != nil {
		t.Errorf("move of an undeclared deliverable: %v", err)
	}
	if _, err := renameRef(t, s, model.RefRenameInput{From: plain, Project: "UKR"}); err != nil {
		t.Errorf("move of a task that names no deliverable: %v", err)
	}
}
