package store

import (
	"slices"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// jumpSeed writes jump fixtures with raw SQL, so a test controls state, owner
// and creation time directly. at is minutes after a fixed epoch.
type jumpSeed struct {
	t *testing.T
	s *Store
}

func (j jumpSeed) exec(q string, args ...any) {
	j.t.Helper()
	if _, err := j.s.db.ExecContext(j.t.Context(), q, args...); err != nil {
		j.t.Fatalf("seed %s: %v", q, err)
	}
}

func jumpAt(min int) time.Time { return taskTestNow.Add(time.Duration(min) * time.Minute) }

func (j jumpSeed) project(key, name string) {
	j.exec(`INSERT INTO projects (id, name, key) VALUES (lower($1), $2, $1)`, key, name)
}

func (j jumpSeed) member(key, actor string, lead, deputy bool) {
	j.exec(`INSERT INTO project_participants (project_id, actor_id, role, is_lead, is_deputy, added_at)
	        VALUES (lower($1), $2, 'member', $3, $4, $5)`, key, actor, lead, deputy, jumpAt(0))
}

// task inserts <key>-<n>; assignee and createdBy may be "".
func (j jumpSeed) task(id, kind, state, assignee, createdBy string, at int) {
	j.exec(`INSERT INTO tasks (id, project_id, title, priority, kind, state, assignee, created_by, created_at, updated_at)
	        VALUES ($1, lower(split_part($1, '-', 1)), $1 || ' title', 'medium', $2, $3,
	                NULLIF($4, ''), NULLIF($5, ''), $6, $6)`,
		id, kind, state, assignee, createdBy, jumpAt(at))
}

func (j jumpSeed) doc(key, kind string, number int, status, owner string, at int) int64 {
	j.t.Helper()
	var id int64
	if err := j.s.db.QueryRowContext(j.t.Context(),
		`INSERT INTO docs (project_id, kind, number, slug, title, body, status, owner, created_at, updated_at)
		 VALUES (lower($1), $2, $3::int, $2 || $3::text, $2 || ' ' || $3::text, '', $4, NULLIF($5, ''), $6, $6)
		 RETURNING id`, key, kind, number, status, owner, jumpAt(at)).Scan(&id); err != nil {
		j.t.Fatalf("seed doc: %v", err)
	}
	return id
}

func (j jumpSeed) rule(key, kind string, number int, status string, at int) {
	j.exec(`WITH r AS (
	          INSERT INTO rules (project_id, number, kind, status, version, created_at, updated_at)
	          VALUES (lower($1), $3::int, $2, $4, 2, $5, $5) RETURNING id)
	        INSERT INTO rule_versions (rule_id, version, heading, body)
	        SELECT r.id, v, CASE v WHEN 2 THEN $2 || ' ' || $3::text ELSE 'old heading' END, ''
	          FROM r, generate_series(1, 2) v`, key, kind, number, status, jumpAt(at))
}

func jumpStore(t *testing.T) jumpSeed {
	t.Helper()
	j := jumpSeed{t: t, s: openTestStore(t)}
	j.exec(`INSERT INTO actors (id, kind) VALUES ('me', 'human'), ('other', 'human')`)
	return j
}

func jumpRefs(entries []model.JumpEntry) []string {
	refs := []string{}
	for _, e := range entries {
		refs = append(refs, e.Ref)
	}
	return refs
}

func (j jumpSeed) want(actor, q, stage string, refs ...string) []model.JumpEntry {
	j.t.Helper()
	gotStage, got, err := j.s.Jump(j.t.Context(), actor, q)
	if err != nil {
		j.t.Fatalf("Jump(%q): %v", q, err)
	}
	if gotStage != stage {
		j.t.Errorf("Jump(%q) stage = %q, want %q", q, gotStage, stage)
	}
	if got == nil {
		j.t.Errorf("Jump(%q) entries = nil, want empty", q)
	}
	if !slices.Equal(jumpRefs(got), append([]string{}, refs...)) {
		j.t.Errorf("Jump(%q) refs = %v, want %v", q, jumpRefs(got), refs)
	}
	return got
}

func TestJumpStages(t *testing.T) {
	t.Parallel()
	j := jumpStore(t)
	j.project("WA", "Alpha")
	j.project("WB", "Bravo")
	j.project("WC", "Crewed")
	j.project("WL", "Led")
	j.project("XY", "Elsewhere")
	j.member("WL", "me", true, false)
	j.member("WC", "me", false, false)
	j.task("WL-5", "feature", "ready", "", "", 1)
	j.task("WL-51", "bug", "ready", "", "", 2)
	j.task("WL-6", "feature", "ready", "", "", 3)
	j.doc("WL", "spec", 5, "accepted", "", 1)
	j.doc("WL", "plan", 7, "draft", "", 2)
	j.rule("WL", "requirement", 1, "accepted", 1)
	j.rule("WL", "invariant", 2, "draft", 2)
	j.rule("WL", "userstory", 3, "draft", 3)

	for _, tc := range []struct {
		q, stage string
		refs     []string
	}{
		{"", "project", []string{"WL", "WC", "WA", "WB", "XY"}},
		{"w", "project", []string{"WL", "WC", "WA", "WB"}},
		{"ZZ", "project", nil},
		{"%", "project", nil},
		{"wl-", "kind", []string{"REQ", "RULE", "US", "SPEC", "PLAN", "WL-6", "WL-51", "WL-5"}},
		{"WL-R", "kind", []string{"REQ", "RULE"}},
		{"WL-SP", "kind", []string{"SPEC"}},
		{"wl-u", "kind", []string{"US"}},
		{"WL-MILE", "kind", nil},
		{"ZZ-", "kind", nil},
		{" wl-5 ", "narrowed", []string{"WL-51", "WL-5"}},
		{"ZZ-5", "narrowed", nil},
		{"WL-SPEC-", "narrowed", []string{"WL-SPEC-5"}},
		{"wl-plan-7", "narrowed", []string{"WL-PLAN-7"}},
		{"WL-SPEC-9", "narrowed", nil},
		{"WL-REQ-", "narrowed", []string{"WL-REQ-1"}}, // never the invariant
		{"WL-RULE-", "narrowed", []string{"WL-RULE-2"}},
		{"wl-us-", "narrowed", []string{"WL-US-3"}},
		{"WL-MILE-", "none", nil},
		{"WL-5-", "none", nil},
		{"-5", "none", nil},
		{"WL-%", "none", nil},
	} {
		t.Run(tc.q, func(t *testing.T) {
			sub := j
			sub.t = t
			sub.want("me", tc.q, tc.stage, tc.refs...)
		})
	}

	entries := j.want("me", "WL", "project", "WL")
	if e := entries[0]; e != (model.JumpEntry{Ref: "WL", Title: "Led", Fill: "WL-"}) {
		t.Errorf("project entry = %+v", e)
	}
	entries = j.want("me", "WL-REQ", "kind", "REQ")
	if e := entries[0]; e != (model.JumpEntry{Ref: "REQ", Title: "Requirements", Fill: "WL-REQ-"}) {
		t.Errorf("infix entry = %+v", e)
	}
	entries = j.want("me", "WL-REQ-1", "narrowed", "WL-REQ-1")
	if e := entries[0]; e != (model.JumpEntry{Ref: "WL-REQ-1", State: "accepted", Title: "requirement 1"}) {
		t.Errorf("rule entry = %+v", e)
	}
	entries = j.want("me", "WL-6", "narrowed", "WL-6")
	if e := entries[0]; e != (model.JumpEntry{Ref: "WL-6", State: "ready", Title: "WL-6 title"}) {
		t.Errorf("task entry = %+v", e)
	}
}

// Tiers 5 to 7 are a property of the project, and a list holds one project, so
// within it they are one rank below tiers 1 to 4.
func TestJumpTaskTierOrder(t *testing.T) {
	t.Parallel()
	j := jumpStore(t)
	j.project("LD", "Led")
	j.member("LD", "me", false, true) // a deputy, so the rest rank in tier 5
	j.task("LD-11", "review", "ready", "me", "", 1)
	j.task("LD-12", "feature", "ready", "me", "", 2)
	j.task("LD-13", "feature", "in_progress", "other", "", 3)
	j.exec(`INSERT INTO leases (task_id, actor_id, worktree, acquired_at, expires_at)
	        VALUES ('LD-13', 'me', '/wt', $1, $1)`, jumpAt(3))
	j.task("LD-14", "feature", "ready", "", "me", 4)
	j.task("LD-15", "feature", "ready", "", "", 5) // blocks LD-14
	j.exec(`INSERT INTO task_edges (from_task, to_task, type, created_at) VALUES ('LD-14', 'LD-15', 'buildDependsOn', $1)`, jumpAt(5))
	j.task("LD-16", "feature", "ready", "", "me", 0) // owned, not blocked
	j.task("LD-17", "feature", "ready", "", "", 7)
	j.task("LD-18", "feature", "ready", "", "", 7) // same instant: higher number first

	j.want("me", "LD-1", "narrowed", "LD-11", "LD-12", "LD-13", "LD-14", "LD-18", "LD-17", "LD-15", "LD-16")
	j.want("", "LD-1", "narrowed", "LD-18", "LD-17", "LD-15", "LD-14", "LD-13", "LD-12", "LD-11", "LD-16")
}

func TestJumpDeputyProjectListsFirst(t *testing.T) {
	t.Parallel()
	j := jumpStore(t)
	j.project("AA", "Crewed")
	j.project("BB", "Deputised")
	j.member("AA", "me", false, false)
	j.member("BB", "me", false, true)
	j.want("me", "", "project", "BB", "AA")
}

func TestJumpDocTiers(t *testing.T) {
	t.Parallel()
	j := jumpStore(t)
	j.project("WL", "Led")
	reviewed := j.doc("WL", "spec", 1, "draft", "other", 1)
	j.exec(`INSERT INTO doc_reviewers (doc_id, actor_id, assigned_at) VALUES ($1, 'me', $2)`, reviewed, jumpAt(1))
	j.doc("WL", "spec", 2, "draft", "me", 2)
	j.doc("WL", "spec", 3, "draft", "", 3)
	j.doc("WL", "spec", 4, "draft", "", 4)

	j.want("me", "WL-SPEC-", "narrowed", "WL-SPEC-1", "WL-SPEC-2", "WL-SPEC-4", "WL-SPEC-3")
	j.want("", "WL-SPEC-", "narrowed", "WL-SPEC-4", "WL-SPEC-3", "WL-SPEC-2", "WL-SPEC-1")
}

func TestJumpHidesRetired(t *testing.T) {
	t.Parallel()
	j := jumpStore(t)
	j.project("WL", "Led")
	j.task("WL-1", "feature", "abandoned", "me", "", 1)
	j.task("WL-2", "bug", "ready", "me", "", 2)
	j.exec(`UPDATE tasks SET deleted_at = now() WHERE id = 'WL-2'`)
	gone := j.doc("WL", "spec", 1, "draft", "me", 1)
	j.exec(`UPDATE docs SET deleted_at = now() WHERE id = $1`, gone)
	j.doc("WL", "plan", 2, "withdrawn", "me", 2)
	j.rule("WL", "requirement", 1, "withdrawn", 1)
	j.rule("WL", "principle", 2, "withdrawn", 2)

	j.want("me", "WL-", "kind")
	for _, q := range []string{"WL-1", "WL-2", "WL-SPEC-", "WL-PLAN-", "WL-REQ-", "WL-RULE-"} {
		j.want("me", q, "narrowed")
	}
}

func TestJumpFiveTasksPreferEachKind(t *testing.T) {
	t.Parallel()
	j := jumpStore(t)
	j.project("WL", "Led")
	for i, kind := range []string{"feature", "bug", "chore", "design", "spike"} {
		j.task("WL-"+string(rune('1'+i)), kind, "ready", "", "", i)
	}
	j.task("WL-8", "feature", "ready", "", "", 8)
	j.task("WL-9", "feature", "ready", "", "", 9)
	// The newest of each kind, newest first; WL-1 and WL-8 are older features.
	j.want("me", "WL-", "kind", "WL-9", "WL-5", "WL-4", "WL-3", "WL-2")
}

func TestJumpLimit(t *testing.T) {
	t.Parallel()
	j := jumpStore(t)
	j.project("WL", "Led")
	j.exec(`INSERT INTO tasks (id, project_id, title, priority, kind, state, created_at, updated_at)
	        SELECT 'WL-' || n, 'wl', 't', 'medium', 'feature', 'ready', now(), now()
	          FROM generate_series(100, 130) n`)
	_, got, err := j.s.Jump(t.Context(), "me", "WL-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 20 || got[0].Ref != "WL-130" {
		t.Errorf("Jump(WL-1) = %d entries starting %v", len(got), jumpRefs(got))
	}
}
