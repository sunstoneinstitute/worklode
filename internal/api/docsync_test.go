package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// TestSyncDocsAPI: everybody may list the specs an older server left behind. A
// plain member is refused the move with who may do it. The lead's move is one line
// on the project's Activity page (WL-REQ-1298).
func TestSyncDocsAPI(t *testing.T) {
	t.Parallel()
	st, h, admin := newTestServer(t)
	projID := seedProjectWithKey(t, st, "WL")
	spec := createDocViaAPI(t, h, admin, model.CreateDocInput{Project: projID, Kind: "spec", Slug: "t", Body: ruleDocV1})
	send := func(method, path string, body any) {
		t.Helper()
		if rr := doReq(t, h, method, path, admin, body); rr.Code != http.StatusOK && rr.Code != http.StatusCreated {
			t.Fatalf("%s %s = %d %s", method, path, rr.Code, rr.Body)
		}
	}
	send(http.MethodPost, docPath(spec.ID, "/accept"), nil)
	send(http.MethodPut, "/api/v1/rules/WL-REQ-1", model.EditRuleInput{Heading: "One", Body: "Newer."})
	send(http.MethodPost, "/api/v1/rules/WL-REQ-1/accept", model.AcceptRuleInput{})
	db := st.DBForTests()
	if _, err := db.Exec(`UPDATE doc_rules SET rule_version = 1`); err != nil {
		t.Fatal(err)
	}
	lead, member := seedActor(t, st, "lea", "human", "Lea", false), seedActor(t, st, "mo", "human", "Mo", false)
	if _, err := db.Exec(`INSERT INTO project_participants (project_id, actor_id, role, is_lead, added_at) VALUES ($1, 'lea', 'editor', true, now()), ($1, 'mo', 'editor', false, now())`, projID); err != nil {
		t.Fatal(err)
	}

	path := "/api/v1/projects/" + projID + "/docs/sync"
	var list, moved model.DocSync
	rr := doReq(t, h, http.MethodGet, path, member, nil)
	decodeInto(t, rr, &list)
	if rr.Code != http.StatusOK || list.Applied || len(list.Specs) != 1 || list.Specs[0].Ref != "WL-SPEC-1" {
		t.Errorf("list = %d %+v", rr.Code, list)
	}
	if rr := doReq(t, h, http.MethodPost, path, member, nil); rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "lead or deputy or an administrator can move its specs") || !strings.Contains(rr.Body.String(), "ask Lea") {
		t.Errorf("move by a member = %d %s", rr.Code, rr.Body)
	}
	if rr := doReq(t, h, http.MethodGet, "/api/v1/projects/nope/docs/sync", lead, nil); rr.Code != http.StatusNotFound {
		t.Errorf("unknown project = %d", rr.Code)
	}
	rr = doReq(t, h, http.MethodPost, path, lead, nil)
	decodeInto(t, rr, &moved)
	if rr.Code != http.StatusOK || !moved.Applied || len(moved.Specs) != 1 || moved.Specs[0].NewVersion != list.Specs[0].Version+1 {
		t.Errorf("move = %d %+v", rr.Code, moved)
	}
	// Created, accepted, rule edited, rule accepted, moved.
	entries := awaitActivity(t, h, member, projID, "?kind=documents", 5).Entries
	want := "Lea moved WL-SPEC-1 to the newest accepted text of its rules"
	if len(entries) != 5 || sentence(entries[0]) != want {
		t.Errorf("activity = %+v, want 5 entries, the newest %q", entries, want)
	}
}
