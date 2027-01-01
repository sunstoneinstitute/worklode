package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// wantAuthors checks who wrote each version of rule P1-n, oldest first.
func wantAuthors(t *testing.T, s *Store, n int64, act string, want ...string) {
	t.Helper()
	vs, err := s.ListRuleVersions(context.Background(), "P1", n)
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(vs)
	var got []string
	for _, v := range vs {
		got = append(got, strings.Join(v.Authors, " "))
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s: authors = %q, want %q", act, got, want)
	}
}

// TestRuleVersionAuthors: each write to a draft adds its actor once, an
// accepted version keeps its list, and the next draft starts its own
// (WL-REQ-1924).
func TestRuleVersionAuthors(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	ctx := context.Background()
	add := func(in model.AddRuleInput, actor string) {
		t.Helper()
		in.Project = "p1"
		if _, err := s.AddRule(ctx, in, actor); err != nil {
			t.Fatal(err)
		}
	}
	edit := func(body, actor string) {
		t.Helper()
		if err := editRule(t, s, "P1", 2, model.EditRuleInput{Heading: "Names", Body: model.Markdown(body)}, actor); err != nil {
			t.Fatal(err)
		}
	}
	accept := func() {
		t.Helper()
		if _, err := s.AcceptRule(ctx, "P1", 2, model.AcceptRuleInput{}, "stig"); err != nil {
			t.Fatal(err)
		}
	}
	add(model.AddRuleInput{Heading: "Target", Body: "T.", Kind: "invariant"}, "stig")
	add(model.AddRuleInput{Heading: "Names", Body: "Names P1-REQ-1."}, "stig")
	wantAuthors(t, s, 2, "added", "stig")
	edit("Still names P1-REQ-1.", "ada")
	edit("Names P1-REQ-1 once more.", "stig")
	wantAuthors(t, s, 2, "rewritten", "stig ada")
	edit("Names P1-REQ-1 once more.", "elif")
	wantAuthors(t, s, 2, "saved unchanged", "stig ada")
	accept()
	wantAuthors(t, s, 2, "accepted", "stig ada")
	// The ref's infix is stale, so normalizing writes a version.
	if changed, _, err := normalizeNode(t, s, "rule", strconv.FormatInt(ruleID(t, s, "P1", 2), 10)); err != nil || !changed {
		t.Fatalf("normalize: changed %v, %v", changed, err)
	}
	wantAuthors(t, s, 2, "normalized", "stig ada", "stig ada")
	edit("Changed.", "ada")
	wantAuthors(t, s, 2, "edited", "stig ada", "stig ada", "ada")
	accept()
	wantAuthors(t, s, 2, "accepted again", "stig ada", "stig ada", "ada")

	// A write through the document that arranges the rule counts the same.
	payload, err := EventPayload(map[string]any{"actor": "ada"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RecordDocEvent(ctx, "create", "cli", "authors-doc", "doc.created", payload, func(tx *sql.Tx, eventID int64) error {
		_, err := CreateDoc(tx, s.Now(), DocInput{Project: "p1", Kind: "spec", Slug: "t", Body: ruleDocV1, CreatedBy: "ada"}, eventID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	wantAuthors(t, s, 3, "created with its document", "ada")
}

// TestRuleVersionAuthorsMigration: a draft written before the column gets its
// authors from its add and edit events since the rule was last accepted, by
// its own accept or a document's, under any ref the rule has had.
func TestRuleVersionAuthorsMigration(t *testing.T) {
	t.Parallel()
	s := OpenUnmigratedTestStore(t)
	entries, err := os.ReadDir(MigrationsDirForTests())
	if err != nil {
		t.Fatal(err)
	}
	version := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), "rule-version-authors.up.sql") {
			if _, err := fmt.Sscanf(e.Name(), "%04d_", &version); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := s.Migrate(migrationsThrough(t, version-1)); err != nil {
		t.Fatalf("migrate through %d: %v", version-1, err)
	}
	db := s.DBForTests()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	exec(`INSERT INTO projects (id, name, key) VALUES ('p1', 'P1', 'P1')`)
	rules := []struct {
		status   string
		versions int
		want     string
	}{
		1: {"draft", 1, "{ada,bob}"},
		2: {"draft", 2, "{cy,ada}"},
		3: {"draft", 2, "{bob}"},
		4: {"accepted", 1, "{}"},
		5: {"draft", 1, "{}"},
		6: {"draft", 1, "{ada}"},
	}
	for n, r := range rules {
		if n == 0 {
			continue
		}
		exec(`INSERT INTO rules (id, project_id, number, status, version) VALUES ($1, 'p1', $1, $2, $3)`, n, r.status, r.versions)
		for v := range r.versions {
			exec(`INSERT INTO rule_versions (rule_id, version, heading, body) VALUES ($1, $2, 'H', '')`, n, v+1)
		}
	}
	exec(`INSERT INTO ref_aliases (old_ref, to_kind, to_id) VALUES ('OLD-RULE-9', 'rule', '6')`)
	events := []struct{ typ, rule, actor string }{
		{"rule.added", "P1-REQ-1", "ada"},
		{"rule.edited", "P1-RULE-1", "bob"},
		{"rule.edited", "P1-RULE-1", "ada"},
		{"rule.added", "P1-REQ-2", "bob"},
		{"rule.accepted", "P1-RULE-2", "bob"},
		{"rule.edited", "P1-RULE-2", "cy"},
		{"rule.edited", "P1-RULE-2", "ada"},
		{"rule.added", "P1-REQ-3", "ada"},
		{"doc.accepted", "", "ada"}, // accepts rule 3 with its document
		{"rule.edited", "P1-RULE-3", "bob"},
		{"rule.added", "P1-REQ-4", "ada"},
		{"rule.accepted", "P1-RULE-4", "ada"},
		{"rule.updated", "P1-REQ-5", "ada"}, // its owner or tags, not its text
		{"rule.edited", "OLD-RULE-9", "ada"},
		{"rule.edited", "GONE-RULE-1", "ada"},
	}
	for i, e := range events {
		exec(`INSERT INTO events (id, source, external_id, type, payload, received_at)
		      OVERRIDING SYSTEM VALUE VALUES ($1, 'cli', $1::bigint::text, $2, jsonb_build_object('rule', $3::text, 'actor', $4::text), now())`,
			i+1, e.typ, e.rule, e.actor)
		if e.typ == "doc.accepted" {
			exec(`INSERT INTO state_log (entity_kind, entity_id, change, event_id, at)
			      VALUES ('rule', '3', '{"field": "rule_status", "old": "draft", "new": "accepted"}', $1, now())`, i+1)
		}
	}

	if err := s.Migrate(migrationsThrough(t, version)); err != nil {
		t.Fatalf("migrate to %d: %v", version, err)
	}
	for n, r := range rules {
		if n == 0 {
			continue
		}
		var newest, others string
		if err := db.QueryRow(
			`SELECT (SELECT authors::text FROM rule_versions WHERE rule_id = $1 AND version = $2),
			        coalesce((SELECT string_agg(authors::text, '') FROM rule_versions WHERE rule_id = $1 AND version < $2 AND authors <> '{}'), '')`,
			n, r.versions).Scan(&newest, &others); err != nil {
			t.Fatal(err)
		}
		if newest != r.want || others != "" {
			t.Errorf("rule %d: authors %s, older versions %q; want %s and none", n, newest, others, r.want)
		}
	}
}
