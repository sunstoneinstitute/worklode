package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// leftBehind is draftedSpecs with what an older server left: rules 1 and 2 are
// accepted at version 2, rule 2 is withdrawn since, rule 1 has a newer draft, and
// yet accepted spec b and draft spec c show them at version 1. Accepted spec a is
// up to date. ada leads the project.
func leftBehind(t *testing.T) (s *Store, a, b, c int64) {
	t.Helper()
	s, a, b = draftedSpecs(t)
	c = specArranging(t, s, "c", "P1-REQ-1")
	for n := range int64(2) {
		if _, err := s.AcceptRule(t.Context(), "P1", n+1, model.AcceptRuleInput{}, "stig"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := supersede(t, s, false, entry("P1-REQ-2")); err != nil {
		t.Fatal(err)
	}
	draftRule(t, s, 1, "Later.")
	dropBehind(t, s, b, c)
	if err := addParticipant(t, s, "p1", "ada", "editor", true, "stig"); err != nil {
		t.Fatal(err)
	}
	return s, a, b, c
}

// dropBehind puts shared rules 1 and 2 back to version 1 in the specs ids.
func dropBehind(t *testing.T, s *Store, ids ...int64) {
	t.Helper()
	if _, err := s.db.Exec(
		`UPDATE doc_rules dr SET rule_version = 1 FROM rules r
		  WHERE r.id = dr.rule_id AND r.number IN (1, 2) AND dr.doc_id = ANY($1)`, ids); err != nil {
		t.Fatal(err)
	}
}

func docsBehindNow(t *testing.T, s *Store) *model.DocSync {
	t.Helper()
	got, err := s.DocsBehind(t.Context(), "p1")
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// lasting is everything a sync must leave alone, as one text.
func lasting(t *testing.T, s *Store) string {
	t.Helper()
	var out string
	if err := s.db.QueryRow(
		`SELECT concat_ws(E'\n',
		   (SELECT json_agg(a ORDER BY a.id) FROM approvals a),
		   (SELECT json_agg(x ORDER BY x.id) FROM tasks x),
		   (SELECT json_agg(r ORDER BY r.id) FROM rules r),
		   (SELECT json_agg(v ORDER BY v.rule_id, v.version) FROM rule_versions v),
		   (SELECT json_agg(p ORDER BY p.id) FROM docs p WHERE p.kind = 'plan'))`).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// syncEvents reads the table: ListEvents leaves out what is newer than any
// transaction another test still has open.
func syncEvents(t *testing.T, s *Store) []Event {
	t.Helper()
	rows, err := s.db.Query(`SELECT id, payload FROM events WHERE type = 'doc.synced' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	events, err := collectRows(rows, "doc.synced events", func(r rowScanner) (e Event, err error) {
		return e, r.Scan(&e.ID, &e.Payload)
	})
	if err != nil {
		t.Fatal(err)
	}
	return events
}

// TestSyncDocs: what the list names is what the apply moves, drafts and rules
// withdrawn since included. An accepted spec moves by a new version and the one
// before keeps its text. Approvals, plans and tasks stay as they were, one event
// says who did it, and a second run does nothing (WL-REQ-1298).
func TestSyncDocs(t *testing.T) {
	t.Parallel()
	s, a, b, c := leftBehind(t)
	gone := specArranging(t, s, "gone", "P1-REQ-1")
	dropBehind(t, s, gone)
	if err := deleteDoc(t, s, gone, "stig", "noise"); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateProject(t.Context(), "p0", "Other", "P0"); err != nil {
		t.Fatal(err)
	}
	elsewhere := specArranging(t, s, "elsewhere", "P1-REQ-1")
	if _, err := s.db.Exec(`UPDATE docs SET project_id = 'p0' WHERE id = $1`, elsewhere); err != nil {
		t.Fatal(err)
	}
	dropBehind(t, s, elsewhere)
	plan := mustCreateDoc(t, s, DocInput{Project: "p1", Kind: "plan", Slug: "plan", CreatedBy: "stig",
		Body: strings.Replace(governedPlanBody, "P1-SPEC-1#sec-1, P1-SPEC-1#sec-1.1", "P1-REQ-1", 1)})
	if _, _, err := acceptDoc(t, s, plan.ID, "stig"); err != nil {
		t.Fatal(err)
	}
	// One reviewer of b approved the version it has, the other still has to.
	seedDocsActor(t, s, "bo")
	assignDocReviewers(t, s, b, []string{"ada", "bo"})
	version := docVersions(t, s, b)[0]
	requestApproval(t, s, b, version)
	decideLane(t, s, b, "ada", "approve")
	shown, err := s.GetDoc(t.Context(), b)
	if err != nil {
		t.Fatal(err)
	}
	old, other := docBody(t, s, b), docBody(t, s, a)
	kept := lasting(t, s)

	want := []model.DocSyncSpec{
		{Doc: b, Ref: "P1-SPEC-2", Status: "accepted", Version: version, Rules: []model.DocSyncRule{
			{Section: "2", Rule: "P1-REQ-1", Status: "draft", Shown: 1, Accepted: 2},
			{Section: "3", Rule: "P1-REQ-2", Status: "withdrawn", Shown: 1, Accepted: 2}}},
		{Doc: c, Ref: "P1-SPEC-3", Status: "draft", Version: 2, Rules: []model.DocSyncRule{
			{Section: "2", Rule: "P1-REQ-1", Status: "draft", Shown: 1, Accepted: 2}}},
	}
	list := docsBehindNow(t, s)
	if !reflect.DeepEqual(list, &model.DocSync{Project: "p1", Specs: want}) {
		t.Fatalf("listed %+v, want %+v", list, want)
	}
	if got := docBody(t, s, b); got != old || len(syncEvents(t, s)) != 0 {
		t.Fatalf("listing changed the spec to\n%s", got)
	}

	moved, err := s.SyncDocs(t.Context(), "p1", "ada", false)
	if err != nil {
		t.Fatal(err)
	}
	want[0].NewVersion, want[1].NewVersion = version+1, 2
	if !reflect.DeepEqual(moved, &model.DocSync{Project: "p1", Applied: true, Specs: want}) {
		t.Errorf("moved %+v, want %+v", moved, want)
	}
	for _, id := range []int64{b, c} {
		body := docBody(t, s, id)
		if !strings.Contains(body, "\nDraft 1.\n") || strings.Contains(body, "\nA.\n") || strings.Contains(body, "Later.") {
			t.Errorf("doc %d must show the accepted text of rule 1:\n%s", id, body)
		}
	}
	if body := docBody(t, s, b); !strings.Contains(body, "\nDraft 2.\n") {
		t.Errorf("the spec must show the accepted text of the withdrawn rule:\n%s", body)
	}
	if got := docVersions(t, s, b, c); !reflect.DeepEqual(got, []int{version + 1, 2}) {
		t.Errorf("versions of b and c = %v, want %d and 2", got, version+1)
	}
	if got := docBody(t, s, a); got != other {
		t.Errorf("the spec that was up to date changed to\n%s", got)
	}
	before, err := s.GetDocVersion(t.Context(), b, version)
	if err != nil {
		t.Fatal(err)
	}
	if string(before.Body) != string(shown.Body) {
		t.Errorf("version %d shows\n%s\nwant\n%s", version, before.Body, shown.Body)
	}
	var accepted bool
	if err := s.db.QueryRow(`SELECT version_accepted FROM docs WHERE id = $1`, b).Scan(&accepted); err != nil || !accepted {
		t.Errorf("the new version counts as accepted = %v, %v, want true", accepted, err)
	}
	rows, err := s.db.Query(`SELECT position FROM doc_sections WHERE doc_id = $1 AND last_revised_in = $2 ORDER BY position`, b, version+1)
	if err != nil {
		t.Fatal(err)
	}
	if revised, err := scanColumn[int64](rows, "revised sections"); err != nil || !reflect.DeepEqual(revised, []int64{1, 2}) {
		t.Errorf("sections revised in the new version = %v, %v, want 1 and 2", revised, err)
	}
	if got := lasting(t, s); got != kept {
		t.Errorf("approvals, tasks, rules or plans changed from\n%s\nto\n%s", kept, got)
	}

	events := syncEvents(t, s)
	if len(events) != 1 {
		t.Fatalf("%d doc.synced events, want 1", len(events))
	}
	var payload struct {
		Project, Actor string
		Specs          []model.DocSyncSpec
	}
	if err := json.Unmarshal(events[0].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Project != "p1" || payload.Actor != "ada" || !reflect.DeepEqual(payload.Specs, want) {
		t.Errorf("event payload = %s, want ada, p1 and %+v", events[0].Payload, want)
	}
	// The graph projection follows a document's changes (DirtyProjects).
	var logged int
	if err := s.db.QueryRow(`SELECT count(DISTINCT entity_id) FROM state_log WHERE entity_kind = 'doc' AND event_id = $1 AND entity_id IN ($2, $3)`,
		events[0].ID, fmt.Sprint(b), fmt.Sprint(c)).Scan(&logged); err != nil || logged != 2 {
		t.Errorf("specs with a logged change = %d, %v, want 2", logged, err)
	}

	again, err := s.SyncDocs(t.Context(), "p1", "ada", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Specs) != 0 || len(docsBehindNow(t, s).Specs) != 0 || len(syncEvents(t, s)) != 1 || docVersions(t, s, b)[0] != version+1 {
		t.Errorf("a second run moved %+v, with %d events", again.Specs, len(syncEvents(t, s)))
	}
	if got := testutil.ToFloat64(s.metrics.docOps.WithLabelValues("sync", "ok")); got != 2 {
		t.Errorf(`docOps{op=sync,outcome=ok} = %v, want 2`, got)
	}
	// The open approval of the version before can still be given.
	decideLane(t, s, b, "bo", "approve")
}

// TestSyncDocsNeedsTheLead: the lead, the deputy and an administrator may move the
// specs. Anybody else is told who may, and nothing moves.
func TestSyncDocsNeedsTheLead(t *testing.T) {
	t.Parallel()
	s, _, b, _ := leftBehind(t)
	version := docVersions(t, s, b)[0]
	seedDocsActor(t, s, "bo")
	seedDocsActor(t, s, "eve")
	if err := s.Tx(t.Context(), func(tx *sql.Tx) error {
		if err := AddParticipant(tx, s.Now(), "p1", "eve", "editor", false, false, "stig", testEvent(t, tx)); err != nil {
			return err
		}
		return AddParticipant(tx, s.Now(), "p1", "bo", "editor", false, true, "stig", testEvent(t, tx))
	}); err != nil {
		t.Fatal(err)
	}
	refused := func(actor, want string) {
		t.Helper()
		_, err := s.SyncDocs(t.Context(), "p1", actor, false)
		if !errors.Is(err, ErrForbidden) || err.Error() != want {
			t.Errorf("sync by %q = %v, want %q", actor, err, want)
		}
	}
	for _, actor := range []string{"eve", ""} {
		refused(actor, "only the project's lead or deputy or an administrator can move its specs to the newest accepted rules; ask ada or bo")
	}
	if _, err := s.db.Exec(`UPDATE project_participants SET is_lead = false, is_deputy = false`); err != nil {
		t.Fatal(err)
	}
	refused("ada", "only the project's lead or an administrator can move its specs to the newest accepted rules, and this project has no lead")
	if got := docVersions(t, s, b)[0]; got != version || len(syncEvents(t, s)) != 0 {
		t.Errorf("a refused sync moved the spec to version %d", got)
	}
	if _, err := s.db.Exec(`UPDATE project_participants SET is_deputy = true WHERE actor_id = 'bo'`); err != nil {
		t.Fatal(err)
	}
	for _, as := range []struct {
		actor string
		admin bool
		moves int
	}{{"bo", false, 2}, {"stig", true, 1}} {
		dropBehind(t, s, b)
		if got, err := s.SyncDocs(t.Context(), "p1", as.actor, as.admin); err != nil || len(got.Specs) != as.moves {
			t.Errorf("sync by %s = %+v, %v, want %d specs moved", as.actor, got, err, as.moves)
		}
	}
	if _, err := s.SyncDocs(t.Context(), "nowhere", "ada", true); !errors.Is(err, ErrNotFound) {
		t.Errorf("sync of an unknown project = %v, want ErrNotFound", err)
	}
}

// TestSyncDocsLeavesAClosedProject: the specs of a closed project keep the text
// they had. The list says that it is closed and names none.
func TestSyncDocsLeavesAClosedProject(t *testing.T) {
	t.Parallel()
	s, _, b, _ := leftBehind(t)
	before := docBody(t, s, b)
	if _, err := s.db.Exec(`UPDATE projects SET closed_at = now(), closed_by = 'ada'`); err != nil {
		t.Fatal(err)
	}
	if got := docsBehindNow(t, s); !reflect.DeepEqual(got, &model.DocSync{Project: "p1", Closed: true, Specs: []model.DocSyncSpec{}}) {
		t.Errorf("listed %+v, want a closed project and no spec", got)
	}
	if _, err := s.SyncDocs(t.Context(), "p1", "ada", true); !errors.Is(err, ErrProjectClosed) {
		t.Errorf("sync = %v, want ErrProjectClosed", err)
	}
	if got := docBody(t, s, b); got != before {
		t.Errorf("the spec moved to\n%s", got)
	}
}

// TestSyncDocsUnderAnOpenRevision: a candidate opened on the older text shows the
// newer text of the rules it leaves alone before and after the sync, and lands on
// the moved spec. One that reworded the older text of such a rule is refused, as
// it was before: landing it would take the accepted text back (WL-REQ-1300).
func TestSyncDocsUnderAnOpenRevision(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, old, new string
		lands          bool
	}{
		{"own text", "\nX.\n", "\nX, reworded.\n", true},
		{"the older text of a rule", "\nA.\n", "\nA, reworded.\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, _, b, _ := leftBehind(t)
			if err := reviseDoc(t, s, b, "stig"); err != nil {
				t.Fatal(err)
			}
			if err := updateRevision(t, s, b, strings.Replace(editableBody(t, s, b), tc.old, tc.new, 1)); err != nil {
				t.Fatal(err)
			}
			candidate, err := s.RevisionText(t.Context(), b)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(candidate, tc.new) || strings.Contains(candidate, "\nDraft 1.\n") != tc.lands {
				t.Fatalf("before the sync the candidate reads\n%s", candidate)
			}
			if _, err := s.SyncDocs(t.Context(), "p1", "ada", false); err != nil {
				t.Fatal(err)
			}
			if got, err := s.RevisionText(t.Context(), b); err != nil || got != candidate {
				t.Errorf("the sync changed the candidate to\n%s\n%v, want\n%s", got, err, candidate)
			}
			synced := docVersions(t, s, b)[0]
			_, err = acceptRevision(t, s, b, "stig")
			if !tc.lands {
				if !errors.Is(err, ErrInvalidInput) || !strings.Contains(err.Error(), "P1-REQ-1, changed since the candidate copied it") {
					t.Errorf("landing = %v, want it to name the rule that changed", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := docVersions(t, s, b)[0]; got != synced+1 {
				t.Errorf("landed as version %d, want %d", got, synced+1)
			}
			// Landing accepts the newer draft of rule 1 with it (WL-REQ-1296).
			if body := docBody(t, s, b); !strings.Contains(body, tc.new) || !strings.Contains(body, "\nLater.\n") || !strings.Contains(body, "\nDraft 2.\n") {
				t.Errorf("landed as\n%s", body)
			}
			if got := docsBehindNow(t, s).Specs; len(got) != 0 {
				t.Errorf("behind after landing: %+v", got)
			}
		})
	}
}

// TestSyncDocsWhileARuleIsAccepted: an accept that commits while the sync waits for
// the same specs is not undone, and a spec it moved is moved only for what is left.
func TestSyncDocsWhileARuleIsAccepted(t *testing.T) {
	t.Parallel()
	s, _, b, c := leftBehind(t)
	version := docVersions(t, s, b)[0]
	accept := mustBegin(t, s)
	id := ruleID(t, s, "P1", 1)
	if err := lockDocsThenRules(accept, 0, id); err != nil {
		t.Fatal(err)
	}
	rd, err := readRuleDraft(accept, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := acceptRuleDraft(accept, rd, testEvent(t, accept)); err != nil {
		t.Fatal(err)
	}
	if _, err := moveSpecsToAcceptedRules(accept, []int64{id}, 0, "edit"); err != nil {
		t.Fatal(err)
	}
	var moved *model.DocSync
	done := make(chan error, 1)
	go func() {
		var err error
		moved, err = s.SyncDocs(t.Context(), "p1", "ada", false)
		done <- err
	}()
	waitForBlockedBackends(t, s, 1)
	if err := accept.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// Rule 1 went to version 3 with the accept. Only rule 2 is left to move.
	if want := []model.DocSyncSpec{{Doc: b, Ref: "P1-SPEC-2", Status: "accepted", Version: version + 1, NewVersion: version + 2,
		Rules: []model.DocSyncRule{{Section: "3", Rule: "P1-REQ-2", Status: "withdrawn", Shown: 1, Accepted: 2}}}}; !reflect.DeepEqual(moved.Specs, want) {
		t.Errorf("moved %+v, want %+v", moved.Specs, want)
	}
	for _, id := range []int64{b, c} {
		if body := docBody(t, s, id); !strings.Contains(body, "\nLater.\n") {
			t.Errorf("doc %d lost the text accepted meanwhile:\n%s", id, body)
		}
	}
}
