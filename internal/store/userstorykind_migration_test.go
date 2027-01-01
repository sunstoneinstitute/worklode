package store

import "testing"

// TestUserStoryKindMigration: every capability becomes a userstory that keeps
// its number, status, version, text and edges, no other rule changes, and the
// old kind is refused. The down puts capability back (WL-REQ-1642).
func TestUserStoryKindMigration(t *testing.T) {
	t.Parallel()
	s := OpenUnmigratedTestStore(t)
	version := migrationVersion(t, "userstory-rule-kind.up.sql")
	if err := s.Migrate(migrationsThrough(t, version-1)); err != nil {
		t.Fatalf("migrate through %d: %v", version-1, err)
	}
	db := s.DBForTests()
	if _, err := db.Exec(`INSERT INTO projects (id, name, key) VALUES ('pa', 'PA', 'PA')`); err != nil {
		t.Fatal(err)
	}
	insert := func(number int, kind string) error {
		_, err := db.Exec(`WITH r AS (
			  INSERT INTO rules (project_id, number, kind, status, version) VALUES ('pa', $1, $2, 'accepted', 2) RETURNING id)
			INSERT INTO rule_versions (rule_id, version, heading, body)
			SELECT r.id, v, 'H' || v, 'Refines PA-RULE-1.' FROM r, generate_series(1, 2) v`, number, kind)
		return err
	}
	for number, kind := range map[int]string{1: "capability", 2: "requirement", 3: "principle", 4: "capability"} {
		if err := insert(number, kind); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO rule_edges (from_rule, to_rule, type, source)
		SELECT f.id, t.id, 'refines', 'manual' FROM rules f, rules t WHERE f.number IN (2, 4) AND t.number = 1`); err != nil {
		t.Fatal(err)
	}
	kinds := func() string {
		t.Helper()
		var got string
		if err := db.QueryRow(`SELECT string_agg(number || '=' || kind, ' ' ORDER BY number) FROM rules`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	// Everything about the rules except their kind.
	rest := func() string {
		t.Helper()
		var got string
		if err := db.QueryRow(`SELECT (SELECT json_agg(to_jsonb(r) - 'kind' ORDER BY r.id)::text FROM rules r)
			|| (SELECT json_agg(v ORDER BY v.rule_id, v.version)::text FROM rule_versions v)
			|| (SELECT json_agg(e ORDER BY e.from_rule)::text FROM rule_edges e)`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	const before, after = "1=capability 2=requirement 3=principle 4=capability", "1=userstory 2=requirement 3=principle 4=userstory"
	want := rest()

	migrateTo(t, s, uint(version))
	if got := kinds(); got != after {
		t.Errorf("up: kinds = %q, want %q", got, after)
	}
	if got := rest(); got != want {
		t.Errorf("up changed more than the kind:\n%s\nwant\n%s", got, want)
	}
	if err := insert(5, "capability"); err == nil {
		t.Error("up: a capability is still accepted")
	}

	migrateTo(t, s, uint(version-1))
	if got := kinds(); got != before {
		t.Errorf("down: kinds = %q, want %q", got, before)
	}
	if got := rest(); got != want {
		t.Errorf("down changed more than the kind:\n%s\nwant\n%s", got, want)
	}
	if err := insert(5, "userstory"); err == nil {
		t.Error("down: a userstory is still accepted")
	}
}
