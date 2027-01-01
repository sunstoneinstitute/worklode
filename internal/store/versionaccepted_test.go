package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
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

// TestRuleVersionAcceptedByOlderServer: a server from before the flag may accept
// a rule while the new one takes over. The rule's status then says what the flag
// does not, and keeps saying it once the rule is edited or withdrawn.
func TestRuleVersionAcceptedByOlderServer(t *testing.T) {
	t.Parallel()
	s, a, b := draftedSpecs(t)
	if err := reviseDoc(t, s, b, "stig"); err != nil {
		t.Fatal(err)
	}
	for n := int64(1); n <= 2; n++ {
		if _, err := s.AcceptRule(t.Context(), "P1", n, model.AcceptRuleInput{}, "stig"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`UPDATE rule_versions SET accepted = false WHERE version = 2`); err != nil {
		t.Fatal(err)
	}
	wantRuleFlags(t, s, 1, "accepted", "yy")

	// Landing a revision opened before keeps the accepted text.
	if _, err := acceptRevision(t, s, b, "stig"); err != nil {
		t.Fatal(err)
	}
	draftRule(t, s, 1, "Later.")
	wantRuleFlags(t, s, 1, "edited", "yyn")
	for _, id := range []int64{a, b} {
		if body := docBody(t, s, id); !strings.Contains(body, "\nDraft 1.\n") || !strings.Contains(body, "\nDraft 2.\n") {
			t.Errorf("doc %d must show the accepted texts:\n%s", id, body)
		}
	}
	if _, err := s.AcceptRule(t.Context(), "P1", 1, model.AcceptRuleInput{}, "stig"); err != nil {
		t.Fatal(err)
	}
	wantRuleFlags(t, s, 1, "accepted again", "yyy")
	if _, err := supersede(t, s, false, entry("P1-REQ-2")); err != nil {
		t.Fatal(err)
	}
	wantRuleFlags(t, s, 2, "withdrawn", "yy")
}

// TestRuleVersionAcceptedUnrecorded: both reads of a rule version tell one that
// was not accepted from one nothing recorded that of.
func TestRuleVersionAcceptedUnrecorded(t *testing.T) {
	t.Parallel()
	s := openDocStore(t)
	ctx := context.Background()
	mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "spec", Slug: "a", Body: ruleDocV1, CreatedBy: "stig"})
	for _, want := range []bool{false, true} {
		if _, err := s.db.Exec(`UPDATE rule_versions SET accepted_unrecorded = $2 WHERE rule_id = $1`, ruleID(t, s, "P1", 3), want); err != nil {
			t.Fatal(err)
		}
		vs, err := s.ListRuleVersions(ctx, "P1", 3)
		if err != nil {
			t.Fatal(err)
		}
		one, err := s.GetRuleVersion(ctx, "P1", 3, 1)
		if err != nil {
			t.Fatal(err)
		}
		if vs[0].Accepted || one.Accepted || vs[0].AcceptedUnrecorded != want || one.AcceptedUnrecorded != want {
			t.Errorf("unrecorded = %v in the list, %v on its own, want %v", vs[0].AcceptedUnrecorded, one.AcceptedUnrecorded, want)
		}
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

// migrationNumber is the number the migration slug has in the test migrations.
func migrationNumber(t *testing.T, slug string) int {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(MigrationsDirForTests(), "*_"+slug+".up.sql"))
	if err != nil || len(files) != 1 {
		t.Fatalf("migration %s: %v, %v", slug, files, err)
	}
	var n int
	if _, err := fmt.Sscanf(filepath.Base(files[0]), "%04d_", &n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestVersionAcceptedMigration runs the fill over histories written before the
// flag existed.
func TestVersionAcceptedMigration(t *testing.T) {
	t.Parallel()
	s := OpenUnmigratedTestStore(t)
	version := migrationNumber(t, "version-accepted")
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

	if err := s.Migrate(migrationsThrough(t, version)); err != nil {
		t.Fatalf("migrate to %d: %v", version, err)
	}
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

// TestRetiredRuleAcceptsMigration: a database where version-accepted ran, and left
// out the versions of rules whose withdrawal state_log does not hold. The
// migration flags those something else proves accepted, marks the rest as not
// recorded, and leaves alone the ones known to be drafts and every live rule
// (WL-REQ-1909).
func TestRetiredRuleAcceptsMigration(t *testing.T) {
	t.Parallel()
	s := OpenUnmigratedTestStore(t)
	db := s.DBForTests()
	migrate := func(n int) {
		t.Helper()
		if err := s.Migrate(migrationsThrough(t, n)); err != nil {
			t.Fatalf("migrate through %d: %v", n, err)
		}
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	at := func(minute int) string { return fmt.Sprintf("2026-10-01T10:%02d:00Z", minute) }
	events := 0
	// event is an event in a minute, which the clock of the writes shows 400 ms late.
	event := func(typ, payload string, minute int) int {
		t.Helper()
		events++
		exec(`INSERT INTO events (id, source, external_id, type, payload, received_at) OVERRIDING SYSTEM VALUE
		      VALUES ($1::bigint, 'cli', $1::bigint::text, $2, $3, $4::timestamptz + interval '400 milliseconds')`, events, typ, payload, at(minute))
		return events
	}
	log := func(kind, id, change string, event int) {
		t.Helper()
		exec(`INSERT INTO state_log (entity_kind, entity_id, change, event_id, at) SELECT $1, $2, $3, id, received_at FROM events WHERE id = $4`, kind, id, change, event)
	}

	migrate(migrationNumber(t, "version-accepted") - 1)
	exec(`INSERT INTO projects (id, name, key) VALUES ('p1', 'P1', 'P1')`)
	// Spec 1 is accepted in minute 10 as its version 2, and its version 4 was last
	// written in minute 40. Spec 2 never left draft. Spec 3 was accepted in minute
	// 10 as its only version and withdrawn in minute 45. Plan 4 is no spec.
	for id, d := range map[int]struct {
		kind, status    string
		version, minute int
		accepted        int // the version its accept event names, 0 when that names none
	}{
		1: {"spec", "accepted", 4, 40, 2}, 2: {"spec", "draft", 1, 5, 0}, 3: {"spec", "withdrawn", 1, 45, 1}, 4: {"plan", "accepted", 1, 10, 1},
		// These were written twice in the second of their accept: 5 before it, 6 by
		// an accept from before events named the version, 7 and 9 while they were
		// accepted, and 8 after it was created as accepted.
		5: {"spec", "accepted", 3, 40, 2}, 6: {"spec", "accepted", 4, 40, 0}, 7: {"spec", "accepted", 3, 40, 1}, 8: {"spec", "accepted", 3, 40, 0}, 9: {"spec", "accepted", 2, 10, 1},
	} {
		exec(`INSERT INTO docs (id, project_id, kind, number, slug, title, body, status, version, created_at, updated_at)
		      OVERRIDING SYSTEM VALUE VALUES ($1::bigint, 'p1', $2, $1::bigint, $3, 'D', '', $4, $5, $6::timestamptz, $7::timestamptz)`,
			id, d.kind, fmt.Sprintf("d%d", id), d.status, d.version, at(0), at(d.minute))
		switch {
		case d.status == "draft":
		case id == 8:
			log("doc", "8", `{"field":"status","new":"accepted"}`, event("doc.create", `{}`, 10))
		default:
			e := event("wl:DocumentAccepted", `{}`, 10)
			if d.accepted > 0 {
				exec(`UPDATE events SET external_id = $2 WHERE id = $1`, e, fmt.Sprintf("wl:DocumentAccepted:https://x.test/p1/doc/%d:%d", id, d.accepted))
			}
			log("doc", strconv.Itoa(id), `{"field":"status","old":"draft","new":"accepted"}`, e)
		}
	}
	// Version 3 of spec 1 landed as a revision, version 4 came from a rule.
	landed := event("doc.accept", `{}`, 20)
	log("doc", "1", `{"field":"version","old":"2","new":"3"}`, landed)
	for id, minutes := range map[int][]int{1: {5, 10, 20}, 5: {10, 10}, 6: {10, 10, 20}, 7: {10, 10}, 8: {10, 10}, 9: {10}} {
		for v, minute := range minutes {
			exec(`INSERT INTO doc_versions (doc_id, version, body, title, created_at) VALUES ($1, $2, '', 'D', $3::timestamptz)`, id, v+1, at(minute))
		}
	}

	type shown struct{ doc, docVersion, version int } // docVersion 0 is the arrangement now
	rules := []struct {
		name, status, changes string  // changes is each version's: e(dit) or n(ormalize)
		written               int     // the minute of the newest version
		shown                 []shown // where specs show it
		withdrawn             int     // the minute of its rule.superseded event, 0 for none
		want                  string  // y(es), n(o) or ? for not recorded, oldest first
	}{
		{"shown in the version accepted", "withdrawn", "e", 1, []shown{{1, 1, 1}, {1, 2, 1}}, 30, "y"},
		{"landed in a later version", "withdrawn", "ee", 15, []shown{{1, 2, 1}, {1, 3, 2}}, 30, "yy"},
		{"shown now, in a version written before", "withdrawn", "e", 35, []shown{{1, 0, 1}}, 50, "y"},
		{"shown now, in a version written since", "withdrawn", "e", 15, []shown{{1, 0, 1}}, 30, "?"},
		{"shown in the only accepted version", "withdrawn", "e", 1, []shown{{3, 0, 1}}, 30, "y"},
		{"dropped in the second of the accept", "withdrawn", "e", 1, []shown{{5, 1, 1}}, 30, "?"},
		{"shown in the version accepted in that second", "withdrawn", "e", 1, []shown{{5, 2, 1}}, 30, "y"},
		{"shown in one of two that may be the one accepted", "withdrawn", "e", 1, []shown{{6, 1, 1}, {6, 2, 1}, {7, 1, 1}, {9, 1, 1}}, 30, "?"},
		{"shown after an accept that names no version", "withdrawn", "e", 1, []shown{{6, 3, 1}}, 30, "y"},
		{"shown in a spec created as accepted", "withdrawn", "e", 1, []shown{{8, 1, 1}}, 30, "y"},
		// An accept put the newest draft of each rule into force, but until
		// WL-REQ-1924 the spec went on showing the version before.
		{"accepted with a spec that showed the one before", "withdrawn", "ee", 8, []shown{{1, 2, 1}}, 30, "yy"},
		{"landed in a spec that showed the one before", "withdrawn", "ee", 15, []shown{{1, 3, 1}}, 30, "yy"},
		{"accepted with a spec that still shows the one before", "withdrawn", "ee", 8, []shown{{3, 0, 1}}, 30, "yy"},
		{"normalized", "withdrawn", "en", 1, nil, 30, "yy"},
		{"dropped before the accept", "withdrawn", "e", 1, []shown{{1, 1, 1}}, 30, "?"},
		{"withdrawn before the accept", "withdrawn", "e", 1, []shown{{1, 2, 1}, {1, 3, 1}, {3, 0, 1}}, 30, "?"},
		{"withdrawn in a minute nothing stored tells", "withdrawn", "e", 1, []shown{{1, 2, 1}}, 0, "?"},
		{"shown in a draft only", "withdrawn", "e", 1, []shown{{2, 0, 1}}, 30, "?"},
		{"a newer draft the spec did not show", "withdrawn", "ee", 25, []shown{{1, 3, 1}, {1, 0, 1}}, 50, "y?"},
		{"accepted on its own", "superseded", "e", 1, nil, 0, "y"},
		{"accepted on its own, under an old ref", "withdrawn", "e", 1, nil, 30, "y"},
		{"accepted before its newest version", "withdrawn", "ee", 5, nil, 0, "y?"},
		{"withdrawn as a draft", "withdrawn", "ee", 1, nil, 30, "yn"},
		{"withdrawn as a draft, by an old line", "withdrawn", "e", 1, nil, 30, "n"},
		{"live draft", "draft", "ee", 1, []shown{{1, 0, 1}}, 0, "yn"},
		{"live", "accepted", "ee", 1, nil, 0, "yy"},
	}
	number := map[string]int{}
	for i, r := range rules {
		n := i + 1
		number[r.name] = n
		exec(`INSERT INTO rules (id, project_id, number, status, version) VALUES ($1, 'p1', $1, $2, $3)`, n, r.status, len(r.changes))
		for v, c := range r.changes {
			exec(`INSERT INTO rule_versions (rule_id, version, heading, body, created_at, change)
			      VALUES ($1, $2, 'H', '', $3::timestamptz, CASE $4 WHEN 'n' THEN 'normalize' ELSE 'edit' END)`, n, v+1, at(r.written), string(c))
		}
		for _, a := range r.shown {
			if a.docVersion == 0 {
				exec(`INSERT INTO doc_rules (doc_id, position, rule_id, rule_version, depth) VALUES ($1, $2::bigint, $2::bigint, $3, 2)`, a.doc, n, a.version)
			} else {
				exec(`INSERT INTO doc_rule_versions (doc_id, version, position, rule_id, rule_version, depth) VALUES ($1, $2, $3::bigint, $3::bigint, $4, 2)`, a.doc, a.docVersion, n, a.version)
			}
		}
		if r.withdrawn > 0 {
			// The map was applied again later, which changes nothing.
			for _, minute := range []int{r.withdrawn, 55} {
				event("rule.superseded", fmt.Sprintf(`{"resolved":[{"old":"P2-REQ-1","new":[]},{"old":"P1-RULE-%d","new":["P1-REQ-900"]}]}`, n), minute)
			}
		}
	}
	// The withdrawal of a rule from before rules had their name, and an event that
	// lists no rules.
	event("clause.superseded", fmt.Sprintf(`{"resolved":[{"old":"P1-CL-%d","new":[]}]}`, number["withdrawn before the accept"]), 7)
	event("rule.superseded", `{"entries":[],"resolved":null}`, 7)
	accepted := func(ref string, minute int) { event("rule.accepted", fmt.Sprintf(`{"rule":%q}`, ref), minute) }
	accepted(fmt.Sprintf("P1-REQ-%d", number["accepted on its own"]), 2)
	accepted("OLD-REQ-3", 2)
	exec(`INSERT INTO ref_aliases (old_ref, to_kind, to_id) VALUES ('OLD-RULE-3', 'rule', $1)`, strconv.Itoa(number["accepted on its own, under an old ref"]))
	accepted(fmt.Sprintf("P1-RULE-%d", number["accepted before its newest version"]), 2)
	draft := number["withdrawn as a draft"]
	log("rule", strconv.Itoa(draft), fmt.Sprintf(`{"field":"rule_status","rule":"P1-RULE-%d","old":"draft","new":"withdrawn"}`, draft), 1)
	draft = number["withdrawn as a draft, by an old line"]
	log("doc", "1", fmt.Sprintf(`{"field":"rule_status","rule":"P1-RULE-%d","old":"draft","new":"withdrawn"}`, draft), 1)

	version := migrationNumber(t, "retired-rule-accepts")
	migrate(version - 1)
	// Written since by the code that keeps the flag: one rule withdrawn after its
	// accept, one before.
	for i, accepted := range []bool{true, false} {
		n := 100 + i
		old := map[bool]string{true: "accepted", false: "draft"}[accepted]
		exec(`INSERT INTO rules (id, project_id, number, status) VALUES ($1, 'p1', $1, 'withdrawn')`, n)
		exec(`INSERT INTO rule_versions (rule_id, version, heading, body, accepted) VALUES ($1, 1, 'H', '', $2)`, n, accepted)
		log("rule", strconv.Itoa(n), fmt.Sprintf(`{"field":"rule_status","rule":"P1-RULE-%d","old":%q,"new":"withdrawn"}`, n, old), 1)
	}
	// Written since by a server from before the flag: a version accepted, and one
	// accepted and then withdrawn. Rule 103 was withdrawn as a draft and came back
	// by an edit, so its version 2 was never accepted.
	exec(`INSERT INTO rules (id, project_id, number, status, version) VALUES (102, 'p1', 102, 'accepted', 2), (103, 'p1', 103, 'draft', 3), (104, 'p1', 104, 'withdrawn', 2)`)
	exec(`INSERT INTO rule_versions (rule_id, version, heading, body, accepted)
	      VALUES (102, 1, 'H', '', true), (102, 2, 'H', '', false), (103, 1, 'H', '', true), (103, 2, 'H', '', false), (103, 3, 'H', '', false),
	             (104, 1, 'H', '', true), (104, 2, 'H', '', false)`)
	log("rule", "104", `{"field":"rule_status","rule":"P1-RULE-104","old":"accepted","new":"withdrawn"}`, 1)

	flags := func(rule int) (out string) {
		t.Helper()
		if err := db.QueryRow(
			`SELECT string_agg(CASE WHEN accepted AND NOT accepted_unrecorded THEN 'y' WHEN accepted THEN '!'
			                        WHEN accepted_unrecorded THEN '?' ELSE 'n' END, '' ORDER BY version)
			   FROM rule_versions WHERE rule_id = $1`, rule).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	check := func(when string) {
		t.Helper()
		for i, r := range rules {
			if got := flags(i + 1); got != r.want {
				t.Errorf("%s: %s: %q, want %q", when, r.name, got, r.want)
			}
		}
		if got := flags(100) + flags(101); got != "yn" {
			t.Errorf("%s: withdrawn since version-accepted: %q, want yn", when, got)
		}
		if got := flags(102) + " " + flags(103) + " " + flags(104); got != "yy ynn yy" {
			t.Errorf("%s: written since by an older server: %q, want yy ynn yy", when, got)
		}
	}
	migrate(version)
	check("up")
	for _, direction := range []string{"down", "up"} {
		files, err := filepath.Glob(filepath.Join(MigrationsDirForTests(), "*_retired-rule-accepts."+direction+".sql"))
		if err != nil || len(files) != 1 {
			t.Fatal(files, err)
		}
		sql, err := os.ReadFile(files[0])
		if err != nil {
			t.Fatal(err)
		}
		exec(string(sql))
	}
	check("down and up again")
}
