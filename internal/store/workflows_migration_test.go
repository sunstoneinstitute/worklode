package store

import (
	"os"
	"path/filepath"
	"testing"
)

// migrationSQL reads one side of the migration with the given slug, whatever
// number it has got.
func migrationSQL(t *testing.T, slug, side string) string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(MigrationsDirForTests(), "*"+slug+"."+side+".sql"))
	if err != nil || len(files) != 1 {
		t.Fatalf("migration %s.%s: %v, %v", slug, side, files, err)
	}
	b, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestWorkflowMigrationsHoldOneTable: a migration that waits for one busy table
// must not keep the other locked, or one long read of tasks stops every page
// that reads projects.
func TestWorkflowMigrationsHoldOneTable(t *testing.T) {
	t.Parallel()
	for _, slug := range []string{"done-declarations", "project-workflows"} {
		for busy, other := range map[string]string{"tasks": "projects", "projects": "tasks"} {
			t.Run(slug+" "+busy, func(t *testing.T) {
				t.Parallel()
				s := OpenTestStore(t)
				for _, side := range []string{"down", "up"} {
					reader, err := s.db.BeginTx(t.Context(), nil)
					if err != nil {
						t.Fatal(err)
					}
					defer reader.Rollback()
					if _, err := reader.Exec(`LOCK TABLE ` + busy + ` IN ACCESS SHARE MODE`); err != nil {
						t.Fatal(err)
					}
					done := make(chan error, 1)
					go func() { _, err := s.db.Exec(migrationSQL(t, slug, side)); done <- err }()
					waitForBlockedBackend(t, s)
					if _, err := s.db.Exec(`SET lock_timeout = '500ms'; SELECT count(*) FROM ` + other + `; RESET lock_timeout`); err != nil {
						t.Errorf("%s waits for %s and holds %s: %v", side, busy, other, err)
					}
					reader.Rollback()
					if err := <-done; err != nil {
						t.Fatalf("%s: %v", side, err)
					}
				}
			})
		}
	}
}

// TestWorkflowMigrationDownFreesRetention: a server from before workflows runs
// no workflow-automations subscriber, and the sweep keeps every event a
// subscriber has not acknowledged.
func TestWorkflowMigrationDownFreesRetention(t *testing.T) {
	t.Parallel()
	s := OpenTestStore(t)
	for _, name := range []string{"doc-lifecycle", "workflow-automations"} {
		if err := s.EnsureEventSubscriber(t.Context(), name); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(migrationSQL(t, "project-workflows", "down")); err != nil {
		t.Fatal(err)
	}
	var left string
	if err := s.db.QueryRow(`SELECT string_agg(name, ' ') FROM event_subscribers`).Scan(&left); err != nil || left != "doc-lifecycle" {
		t.Errorf("subscribers left = %q (%v), want doc-lifecycle", left, err)
	}
}
