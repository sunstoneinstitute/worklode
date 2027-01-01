package store

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// wantRuleFlags checks the accepted flags of rule P1-n's versions, oldest
// first ("yn" is v1 accepted, v2 not), in both reads that carry them.
func wantRuleFlags(t *testing.T, s *Store, n int64, act, want string) {
	t.Helper()
	ctx := context.Background()
	vs, err := s.ListRuleVersions(ctx, "P1", n)
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(vs)
	got, last := "", 0
	for _, v := range vs {
		one, err := s.GetRuleVersion(ctx, "P1", n, v.Version)
		if err != nil {
			t.Fatal(err)
		}
		if one.Accepted != v.Accepted {
			t.Errorf("%s: v%d accepted = %v on its own, %v in the list", act, v.Version, one.Accepted, v.Accepted)
		}
		got += flag(v.Accepted)
		if v.Accepted {
			last = v.Version
		}
	}
	if got != want {
		t.Errorf("%s: rule flags = %q, want %q", act, got, want)
	}
	if n, err := s.LastAcceptedRuleVersion(ctx, ruleID(t, s, "P1", n)); err != nil || n != last {
		t.Errorf("%s: last accepted = v%d, %v; want v%d", act, n, err, last)
	}
}

// wantDocFlags is wantRuleFlags for a document.
func wantDocFlags(t *testing.T, s *Store, id int64, act, want string) {
	t.Helper()
	ctx := context.Background()
	vs, err := s.ListDocVersions(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(vs)
	got, last := "", 0
	for _, v := range vs {
		one, err := s.GetDocVersion(ctx, id, v.Version)
		if err != nil {
			t.Fatal(err)
		}
		if one.Accepted != v.Accepted {
			t.Errorf("%s: v%d accepted = %v on its own, %v in the list", act, v.Version, one.Accepted, v.Accepted)
		}
		got += flag(v.Accepted)
		if v.Accepted {
			last = v.Version
		}
	}
	if got != want {
		t.Errorf("%s: doc flags = %q, want %q", act, got, want)
	}
	if n, err := s.LastAcceptedDocVersion(ctx, id); err != nil || n != last {
		t.Errorf("%s: last accepted = v%d, %v; want v%d", act, n, err, last)
	}
}

func flag(b bool) string {
	if b {
		return "y"
	}
	return "n"
}

// TestRuleVersionAccepted reads the flag back after every write of a rule that
// sets, carries or leaves it (WL-REQ-1909).
func TestRuleVersionAccepted(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	ctx := context.Background()
	add := func(heading, body, kind string) {
		t.Helper()
		if _, err := s.AddRule(ctx, model.AddRuleInput{Project: "p1", Heading: model.Markdown(heading), Body: model.Markdown(body), Kind: kind}, "stig"); err != nil {
			t.Fatal(err)
		}
	}
	edit := func(body string) {
		t.Helper()
		if err := editRule(t, s, "P1", 2, model.EditRuleInput{Heading: "Names", Body: model.Markdown(body)}, "stig"); err != nil {
			t.Fatal(err)
		}
	}
	accept := func() {
		t.Helper()
		if _, err := s.AcceptRule(ctx, "P1", 2, model.AcceptRuleInput{}, "stig"); err != nil {
			t.Fatal(err)
		}
	}
	add("Target", "T.", "invariant")
	add("Names", "Names P1-REQ-1.", "")
	wantRuleFlags(t, s, 2, "first draft", "n")
	edit("Still names P1-REQ-1.")
	wantRuleFlags(t, s, 2, "draft rewritten in place", "n")
	accept()
	wantRuleFlags(t, s, 2, "accepted", "y")
	// The ref's infix is stale, so normalizing writes a version.
	if changed, _, err := normalizeNode(t, s, "rule", strconv.FormatInt(ruleID(t, s, "P1", 2), 10)); err != nil || !changed {
		t.Fatalf("normalize: changed %v, %v", changed, err)
	}
	wantRuleFlags(t, s, 2, "normalized while accepted", "yy")
	edit("Changed.")
	wantRuleFlags(t, s, 2, "edited", "yyn")
	edit("Changed again.")
	wantRuleFlags(t, s, 2, "edited again", "yyn")
	accept()
	wantRuleFlags(t, s, 2, "accepted again", "yyy")
	edit("Third text.")
	if _, err := s.SupersedeRules(ctx, "p1", "stig", model.SupersedeInput{Entries: []model.SupersedeEntry{{Old: "P1-REQ-2"}}}); err != nil {
		t.Fatal(err)
	}
	wantRuleFlags(t, s, 2, "withdrawn", "yyyn")
}

// TestDocVersionAccepted is TestRuleVersionAccepted for a spec and the rules it
// arranges.
func TestDocVersionAccepted(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	ctx := context.Background()
	seedDocNoteTask(t, s, "P1-8")
	d := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "a", Body: ruleDocV1, CreatedBy: "stig"})
	wantDocFlags(t, s, d.ID, "first draft", "n")
	if _, err := updateDocBody(t, s, d.ID, strings.Replace(ruleDocV1, "Intro.", "Intro names https://lode.example/P1-8.", 1)); err != nil {
		t.Fatal(err)
	}
	wantDocFlags(t, s, d.ID, "draft edited", "nn")
	if _, _, err := acceptDoc(t, s, d.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	wantDocFlags(t, s, d.ID, "accepted", "ny")
	wantRuleFlags(t, s, 3, "accepted with its spec", "y")
	if changed, _, err := normalizeNode(t, s, "doc", strconv.FormatInt(d.ID, 10)); err != nil || !changed {
		t.Fatalf("normalize: changed %v, %v", changed, err)
	}
	wantDocFlags(t, s, d.ID, "normalized", "nyy")

	setRuleOwner(t, s, "P1", 3, "stig")
	if err := editRule(t, s, "P1", 3, model.EditRuleInput{Heading: "Two", Body: "C changed."}, "stig"); err != nil {
		t.Fatal(err)
	}
	wantDocFlags(t, s, d.ID, "its rule drafted", "nyy")
	if _, err := s.AcceptRule(ctx, "P1", 3, model.AcceptRuleInput{}, "stig"); err != nil {
		t.Fatal(err)
	}
	wantDocFlags(t, s, d.ID, "its rule accepted", "nyyy")

	cur, err := s.GetDoc(ctx, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := reviseDoc(t, s, d.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	revised := strings.Replace(string(cur.Body), "C changed.", "C landed.", 1)
	if err := updateRevision(t, s, d.ID, revised); err != nil {
		t.Fatal(err)
	}
	wantDocFlags(t, s, d.ID, "revision open", "nyyy")
	if _, err := acceptRevision(t, s, d.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	wantDocFlags(t, s, d.ID, "revision landed", "nyyyy")
	wantRuleFlags(t, s, 3, "accepted with the revision", "yyy")

	if _, _, err := patchDoc(t, s, DocPatchInput{
		ID: d.ID, Body: strings.Replace(revised, "C landed.", "C patched.", 1), Note: "wording", ActorID: "stig",
	}); err != nil {
		t.Fatal(err)
	}
	wantDocFlags(t, s, d.ID, "amended in place", "nyyyyy")

	made := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "b", CreatedBy: "stig", Status: "accepted",
		Body: "# B\n\n## 1. Own {#sec-1}\n\nX.\n"})
	wantDocFlags(t, s, made.ID, "created accepted", "y")
}

// TestPlanVersionAccepted is TestDocVersionAccepted for a plan, which is edited
// in place whatever its status.
func TestPlanVersionAccepted(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	mustAcceptedSpec(t, s, "025-documents-in-the-backbone")
	plan := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "plan", Slug: "plan", Body: planMintBody, CreatedBy: "stig"})
	link := func(to string) {
		t.Helper()
		if err := linkDocEdge(t, s, plan.ID, model.DocEdgeInput{Type: "covers", To: to}); err != nil {
			t.Fatal(err)
		}
	}
	accept := func() {
		t.Helper()
		if _, _, err := acceptDoc(t, s, plan.ID, "stig"); err != nil {
			t.Fatal(err)
		}
	}
	link("P1-REQ-1")
	wantDocFlags(t, s, plan.ID, "edge on a draft", "nn")
	accept()
	wantDocFlags(t, s, plan.ID, "accepted", "ny")
	link("P1-REQ-2")
	wantDocFlags(t, s, plan.ID, "edge on an accepted plan", "nyy")
	if _, err := updateDocBody(t, s, plan.ID, strings.Replace(planMintBody, "Do the first thing.", "Do the first thing well.", 1)); err != nil {
		t.Fatal(err)
	}
	wantDocFlags(t, s, plan.ID, "edited after its accept", "nyyn")
	link("P1-REQ-3")
	wantDocFlags(t, s, plan.ID, "edge after the edit", "nyynn")
	accept()
	wantDocFlags(t, s, plan.ID, "re-accepted", "nyyny")
}

// beforeVersionAccepted is a store at the migration before version-accepted, a
// func that runs a statement on it, and one that applies that migration.
func beforeVersionAccepted(t *testing.T) (*Store, func(q string, args ...any), func()) {
	t.Helper()
	s := OpenUnmigratedTestStore(t)
	entries, err := os.ReadDir(MigrationsDirForTests())
	if err != nil {
		t.Fatal(err)
	}
	version := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), "version-accepted.up.sql") {
			if _, err := fmt.Sscanf(e.Name(), "%04d_", &version); err != nil {
				t.Fatal(err)
			}
		}
	}
	through := func(n int) {
		t.Helper()
		if err := s.Migrate(migrationsThrough(t, n)); err != nil {
			t.Fatalf("migrate through %d: %v", n, err)
		}
	}
	through(version - 1)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.DBForTests().Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	return s, exec, func() { t.Helper(); through(version) }
}

// TestVersionAcceptedMigrationUnloggedWithdrawal: a rule whose withdrawal
// state_log does not hold is accepted where an accepted spec showed its newest
// version, or a rule.accepted event followed it, and nowhere else (WL-REQ-1909).
func TestVersionAcceptedMigrationUnloggedWithdrawal(t *testing.T) {
	t.Parallel()
	s, exec, migrate := beforeVersionAccepted(t)
	exec(`INSERT INTO projects (id, name, key) VALUES ('p1', 'P1', 'P1')`)
	at := func(minute int) string { return fmt.Sprintf("2026-10-01T10:%02d:00Z", minute) }
	event := func(id int, typ, payload, when string) {
		t.Helper()
		exec(`INSERT INTO events (id, source, external_id, type, payload, received_at) OVERRIDING SYSTEM VALUE
		      VALUES ($1::bigint, 'cli', $1::bigint::text, $2, $3, $4::timestamptz + interval '400 milliseconds')`, id, typ, payload, when)
	}
	// Spec 1 is accepted in minute 10 as its version 2 and is now at version 4.
	// Spec 2 never left draft. Spec 3 is withdrawn, which only an accepted one is.
	for id, d := range map[int]struct {
		status  string
		version int
	}{1: {"accepted", 4}, 2: {"draft", 1}, 3: {"withdrawn", 1}} {
		exec(`INSERT INTO docs (id, project_id, kind, number, slug, title, body, status, version, created_at, updated_at)
		      OVERRIDING SYSTEM VALUE VALUES ($1::bigint, 'p1', 'spec', $1::bigint, $2, 'D', '', $3, $4, $5::timestamptz, $6::timestamptz)`,
			id, fmt.Sprintf("d%d", id), d.status, d.version, at(0), at(40))
	}
	for v, minute := range []int{5, 10, 20} {
		exec(`INSERT INTO doc_versions (doc_id, version, body, title, created_at) VALUES (1, $1, '', 'D', $2::timestamptz)`, v+1, at(minute))
	}
	event(1, "doc.accept", `{}`, at(10))
	exec(`INSERT INTO state_log (entity_kind, entity_id, change, event_id, at) VALUES ('doc', '1', '{"field":"status","old":"draft","new":"accepted"}', 1, $1::timestamptz + interval '1 second')`, at(10))
	event(2, "rule.accepted", `{"rule":"P1-RULE-9"}`, at(30))
	event(3, "rule.accepted", `{"rule":"P1-RULE-10"}`, at(2))

	type shown struct{ doc, docVersion, version int } // docVersion 0 is the arrangement now
	rules := []struct {
		name, status, changes string
		written               int
		shown                 []shown
		want                  string
	}{
		{"shown in the version accepted", "withdrawn", "e", 1, []shown{{1, 1, 1}, {1, 2, 1}}, "y"},
		{"landed in a later version", "superseded", "ee", 15, []shown{{1, 2, 1}, {1, 3, 2}}, "yy"},
		{"shown now", "withdrawn", "e", 25, []shown{{1, 0, 1}}, "y"},
		{"shown in a withdrawn spec", "withdrawn", "e", 1, []shown{{3, 0, 1}}, "y"},
		{"shown, then normalized", "withdrawn", "en", 1, []shown{{1, 2, 1}}, "yy"},
		{"dropped before the accept", "withdrawn", "e", 1, []shown{{1, 1, 1}}, "n"},
		{"shown in a draft only", "withdrawn", "e", 1, []shown{{2, 0, 1}}, "n"},
		{"a newer draft the spec did not show", "withdrawn", "ee", 15, []shown{{1, 2, 1}, {1, 0, 1}}, "yn"},
		// Rules 9 and 10 are the ones the rule.accepted events name.
		{"accepted on its own", "withdrawn", "e", 1, nil, "y"},
		{"an accept before its newest version", "withdrawn", "ee", 5, nil, "yn"},
		{"in no spec", "withdrawn", "e", 1, nil, "n"},
	}
	for i, r := range rules {
		exec(`INSERT INTO rules (id, project_id, number, status, version) VALUES ($1, 'p1', $1, $2, $3)`, i+1, r.status, len(r.changes))
		for v, c := range r.changes {
			exec(`INSERT INTO rule_versions (rule_id, version, heading, body, created_at, change)
			      VALUES ($1, $2, 'H', '', $3::timestamptz, CASE $4 WHEN 'n' THEN 'normalize' ELSE 'edit' END)`, i+1, v+1, at(r.written), string(c))
		}
		for _, a := range r.shown {
			if a.docVersion == 0 {
				exec(`INSERT INTO doc_rules (doc_id, position, rule_id, rule_version, depth) VALUES ($1, $2::bigint, $2::bigint, $3, 2)`, a.doc, i+1, a.version)
			} else {
				exec(`INSERT INTO doc_rule_versions (doc_id, version, position, rule_id, rule_version, depth) VALUES ($1, $2, $3::bigint, $3::bigint, $4, 2)`, a.doc, a.docVersion, i+1, a.version)
			}
		}
	}
	migrate()
	for i, r := range rules {
		var got string
		if err := s.DBForTests().QueryRow(
			`SELECT string_agg(CASE WHEN accepted THEN 'y' ELSE 'n' END, '' ORDER BY version) FROM rule_versions WHERE rule_id = $1`, i+1).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != r.want {
			t.Errorf("%s: %q, want %q", r.name, got, r.want)
		}
	}
}

// TestVersionAcceptedMigration runs the fill over histories written before the
// flag existed.
func TestVersionAcceptedMigration(t *testing.T) {
	t.Parallel()
	s, exec, migrate := beforeVersionAccepted(t)
	db := s.DBForTests()
	exec(`INSERT INTO projects (id, name, key) VALUES ('p1', 'P1', 'P1')`)
	// changes is each version's change, oldest first: e(dit) or n(ormalize).
	// logged is the state_log line of the rule's withdrawal: on the rule, or on
	// a document by the rule's ref, as older lines are.
	type entry struct{ kind, id, change string }
	left := func(rule, old, new string) string {
		return fmt.Sprintf(`{"field":"rule_status","rule":%q,"old":%q,"new":%q}`, rule, old, new)
	}
	rules := []struct {
		status, changes, want string
		logged                entry
	}{
		{"accepted", "eee", "yyy", entry{}},
		{"draft", "e", "n", entry{}},
		{"draft", "eee", "yyn", entry{}},
		{"draft", "en", "nn", entry{}},
		{"draft", "een", "ynn", entry{}},
		{"draft", "ene", "yyn", entry{}},
		{"accepted", "een", "yyy", entry{}},
		// Withdrawn while its newest version was a draft.
		{"withdrawn", "ee", "yn", entry{"rule", "8", left("P1-REQ-8", "draft", "withdrawn")}},
		{"superseded", "e", "n", entry{}},
		{"withdrawn", "e", "y", entry{"rule", "10", left("P1-REQ-10", "accepted", "withdrawn")}},
		{"withdrawn", "een", "yyy", entry{"rule", "11", left("P1-REQ-11", "accepted", "withdrawn")}},
		{"superseded", "ee", "yy", entry{"rule", "12", left("P1-RULE-12", "accepted", "superseded")}},
		{"withdrawn", "e", "y", entry{"doc", "1", left("P1-REQ-13", "accepted", "withdrawn")}},
		{"withdrawn", "e", "y", entry{"doc", "1", left("OLD-RULE-3", "accepted", "withdrawn")}}, // since renamed
		// Some other rule's withdrawal, and an accept.
		{"withdrawn", "e", "n", entry{"doc", "1", left("P2-REQ-15", "accepted", "withdrawn")}},
		{"withdrawn", "e", "n", entry{"rule", "16", left("P1-REQ-16", "draft", "accepted")}},
	}
	exec(`INSERT INTO ref_aliases (old_ref, to_kind, to_id) VALUES ('OLD-RULE-3', 'rule', '14')`)
	exec(`INSERT INTO events (id, source, external_id, type, payload, received_at) OVERRIDING SYSTEM VALUE VALUES (1, 'cli', 'x', 'rules.superseded', '{}', now())`)
	log := func(e entry) {
		t.Helper()
		if e.kind != "" {
			exec(`INSERT INTO state_log (entity_kind, entity_id, change, event_id, at) VALUES ($1, $2, $3, 1, now())`, e.kind, e.id, e.change)
		}
	}
	for i, r := range rules {
		log(r.logged)
		exec(`INSERT INTO rules (id, project_id, number, status, version) VALUES ($1, 'p1', $1, $2, $3)`, i+1, r.status, len(r.changes))
		for v, c := range r.changes {
			exec(`INSERT INTO rule_versions (rule_id, version, heading, body, change)
			      VALUES ($1, $2, 'H', '', CASE $3 WHEN 'n' THEN 'normalize' ELSE 'edit' END)`, i+1, v+1, string(c))
		}
	}
	docs := []struct {
		kind, status string
		want         string
	}{
		{"spec", "draft", "nn"}, {"spec", "accepted", "ny"}, {"spec", "withdrawn", "ny"},
		{"plan", "stale", "ny"}, {"plan", "executed", "ny"},
		// The first of these was superseded as a draft.
		{"plan", "superseded", "nn"}, {"spec", "superseded", "ny"},
		// Edited after its accept: the fill cannot tell, and says accepted.
		{"plan", "accepted", "ny"},
	}
	log(entry{"doc", "6", `{"field":"status","new":"superseded"}`})
	log(entry{"doc", "7", `{"field":"status","old":"draft","new":"accepted"}`})
	log(entry{"doc", "7", `{"field":"status","new":"superseded"}`})
	for i, d := range docs {
		exec(`INSERT INTO docs (id, project_id, kind, number, slug, title, body, status, version, created_at, updated_at)
		      OVERRIDING SYSTEM VALUE VALUES ($1, 'p1', $2, $5, $4, 'D', '', $3, 2, now(), now())`, i+1, d.kind, d.status, fmt.Sprintf("d%d", i+1), i+1)
		exec(`INSERT INTO doc_versions (doc_id, version, body, title, created_at) VALUES ($1, 1, '', 'D', now())`, i+1)
	}

	migrate()
	flags := func(q string, id int) (out string) {
		t.Helper()
		if err := db.QueryRow(q, id).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	for i, r := range rules {
		if got := flags(`SELECT string_agg(CASE WHEN accepted THEN 'y' ELSE 'n' END, '' ORDER BY version) FROM rule_versions WHERE rule_id = $1`, i+1); got != r.want {
			t.Errorf("%s rule with versions %s: %q, want %q", r.status, r.changes, got, r.want)
		}
	}
	for i, d := range docs {
		if got := flags(`SELECT (SELECT CASE WHEN accepted THEN 'y' ELSE 'n' END FROM doc_versions WHERE doc_id = docs.id)
		                        || CASE WHEN version_accepted THEN 'y' ELSE 'n' END FROM docs WHERE id = $1`, i+1); got != d.want {
			t.Errorf("%s %s: %q, want %q", d.status, d.kind, got, d.want)
		}
	}
}
