package store

import (
	"fmt"
	"testing"
)

// TestTaskAboutRuleMigration: a minted rule-version review moves from the spec
// it was linked to onto the rule and version its title names; a hand-written
// task with the same title shape keeps its link (WL-REQ-1929).
func TestTaskAboutRuleMigration(t *testing.T) {
	t.Parallel()
	s := OpenUnmigratedTestStore(t)
	version := migrationVersion(t, "task-about-rule.up.sql")
	if err := s.Migrate(migrationsThrough(t, version-1)); err != nil {
		t.Fatalf("migrate through %d: %v", version-1, err)
	}
	db := s.DBForTests()
	var doc, rule int64
	if _, err := db.Exec(`INSERT INTO projects (id, name, key) VALUES ('pa', 'PA', 'PA')`); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`INSERT INTO docs (project_id, kind, number, slug, title, body, created_at, updated_at)
		VALUES ('pa', 'spec', 1, 's', 'S', '', now(), now()) RETURNING id`).Scan(&doc); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`INSERT INTO rules (project_id, number) VALUES ('pa', 7) RETURNING id`).Scan(&rule); err != nil {
		t.Fatal(err)
	}
	for id, body := range map[string]string{
		"PA-1": "Version 3 of PA-REQ-7 was accepted and is substantive (judged, WL-REQ-171).",
		"PA-2": "Read it.",
	} {
		if _, err := db.Exec(`INSERT INTO tasks (id, project_id, title, body, priority, kind, state, about_doc, created_at, updated_at)
			VALUES ($1, 'pa', 'Review PA-REQ-7 v3', $2, 'medium', 'review', 'ready', $3, now(), now())`, id, body, doc); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Migrate(MigrationsDirForTests()); err != nil {
		t.Fatalf("migrate up: %v", err)
	}
	for id, want := range map[string]string{
		"PA-1": fmt.Sprintf("0/%d/3", rule),
		"PA-2": fmt.Sprintf("%d/0/0", doc),
	} {
		var got string
		if err := db.QueryRow(`SELECT coalesce(about_doc, 0) || '/' || coalesce(about_rule, 0) || '/' || coalesce(about_rule_version, 0)
			FROM tasks WHERE id = $1`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s doc/rule/version = %s, want %s", id, got, want)
		}
	}
}
