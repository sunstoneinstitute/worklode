package store

import "testing"

// TestUsageEffortMigration: a row written before the column has no effort, and
// going down folds rows that differ in effort alone without losing tokens or
// cost (WL-REQ-279).
func TestUsageEffortMigration(t *testing.T) {
	t.Parallel()
	s := OpenUnmigratedTestStore(t)
	version := migrationVersion(t, "_usage-effort.up.sql")
	if err := s.Migrate(migrationsThrough(t, version-1)); err != nil {
		t.Fatalf("migrate through %d: %v", version-1, err)
	}
	db := s.DBForTests()
	if _, err := db.Exec(`
		INSERT INTO projects (id, name, key) VALUES ('p', 'P', 'PA');
		INSERT INTO project_overhead_usage (project_id, agent, external_session_id, usage_day, model, output_tokens, cost_amount)
		VALUES ('p', 'claude-code', 's', '2026-12-01', 'm', 5, 0.5), ('p', 'claude-code', 's', '2026-12-01', 'unpriced', 7, NULL)`); err != nil {
		t.Fatal(err)
	}
	migrateTo(t, s, uint(version))
	if _, err := db.Exec(`
		INSERT INTO project_overhead_usage (project_id, agent, external_session_id, usage_day, model, effort, output_tokens, cost_amount)
		VALUES ('p', 'claude-code', 's', '2026-12-01', 'm', 'high', 10, 1), ('p', 'claude-code', 's', '2026-12-01', 'unpriced', 'high', 1, NULL)`); err != nil {
		t.Fatalf("effort is not part of the key: %v", err)
	}
	migrateTo(t, s, uint(version-1))

	rows, err := db.Query(`SELECT model || ' ' || output_tokens || ' ' || COALESCE(cost_amount::text, 'null')
		FROM project_overhead_usage ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	got := collectRowsT(t, rows)
	if len(got) != 2 || got[0] != "m 15 1.500000" || got[1] != "unpriced 8 null" {
		t.Fatalf("folded rows = %q", got)
	}
}
