package store

import (
	"database/sql"
	"testing"
)

// TestDropDocStalenessMigration: a plan the staleness sweep once emitted a
// doc.stale event for can still be marked stale by a rule change (WL-REQ-1664).
func TestDropDocStalenessMigration(t *testing.T) {
	t.Parallel()
	s := OpenUnmigratedTestStore(t)
	version := migrationVersion(t, "drop-doc-staleness.up.sql")
	if err := s.Migrate(migrationsThrough(t, version-1)); err != nil {
		t.Fatalf("migrate through %d: %v", version-1, err)
	}
	db := s.DBForTests()
	var plan int64
	if _, err := db.Exec(`INSERT INTO projects (id, name, key) VALUES ('pa', 'PA', 'PA')`); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`INSERT INTO docs (project_id, kind, number, slug, title, body, status, created_at, updated_at)
		VALUES ('pa', 'plan', 1, 'pl', 'Pl', '', 'accepted', now(), now()) RETURNING id`).Scan(&plan); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO events (source, external_id, type, payload, received_at)
		VALUES ('system', $1, 'doc.stale', '{"cause":"clock"}', now())`, StaleExternalID("pl", 1)); err != nil {
		t.Fatal(err)
	}
	migrateTo(t, s, 0)
	migrateTo(t, s, uint(version-1))
	migrateTo(t, s, 0)

	if err := s.Tx(t.Context(), func(tx *sql.Tx) error {
		n, err := MarkPlansStale(tx, s.Now(), []int64{plan}, "rule_withdrawn", "PA-REQ-1", nil, 0)
		if n != 1 {
			t.Errorf("marked = %d plans, want 1", n)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
