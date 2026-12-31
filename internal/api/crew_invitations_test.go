package api_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// crewAPI is a project with ada as lead and bob on the Crew.
type crewAPI struct {
	t        *testing.T
	st       *store.Store
	h, admin http.Handler
	token    string
}

func newCrewAPI(t *testing.T) *crewAPI {
	t.Helper()
	st, h, admin, token := newTestServerWithAdmin(t)
	createProject(t, st, "proj")
	createProject(t, st, "other")
	seedCrewActors(t, st, "ada", "bob", "eva")
	c := &crewAPI{t: t, st: st, h: h, admin: admin, token: token}
	c.want(http.StatusCreated, "POST", "proj/participants", map[string]any{"actor": "ada", "role": "editor", "lead": true})
	c.want(http.StatusCreated, "POST", "proj/participants", map[string]any{"actor": "bob", "role": "reporter"})
	return c
}

func (c *crewAPI) want(status int, method, path string, body any, says ...string) string {
	c.t.Helper()
	rr := doReq(c.t, c.h, method, "/api/v1/projects/"+path, c.token, body)
	if rr.Code != status {
		c.t.Fatalf("%s %s = %d, want %d: %s", method, path, rr.Code, status, rr.Body.String())
	}
	for _, s := range says {
		if !strings.Contains(rr.Body.String(), s) {
			c.t.Errorf("%s %s says %s, want %q", method, path, rr.Body.String(), s)
		}
	}
	return rr.Body.String()
}

func (c *crewAPI) roster() model.ParticipantListResponse {
	c.t.Helper()
	var out model.ParticipantListResponse
	if err := json.Unmarshal([]byte(c.want(http.StatusOK, "GET", "proj/participants", nil)), &out); err != nil {
		c.t.Fatal(err)
	}
	return out
}

// TestInvitationAPI follows an invited expert from the invitation to the Crew,
// and a second one whose invitation is taken back.
func TestInvitationAPI(t *testing.T) {
	t.Parallel()
	c := newCrewAPI(t)
	var eva, late model.CrewInvitation
	for body, into := range map[model.InviteCrewInput]*model.CrewInvitation{
		{DisplayName: " Dr. Eva Ng ", Email: "eva@example.org", Role: "domain-expert"}: &eva,
		{DisplayName: "Late Guest"}: &late,
	} {
		if err := json.Unmarshal([]byte(c.want(http.StatusCreated, "POST", "proj/invitations", body)), into); err != nil {
			t.Fatal(err)
		}
	}
	if eva.ID == 0 || eva.DisplayName != "Dr. Eva Ng" || eva.Role != "domain-expert" || eva.InvitedBy != "alice" ||
		eva.LinkedActor != "" || eva.LinkedAt != nil || late.Role != "member" {
		t.Fatalf("invitations = %+v, %+v", eva, late)
	}
	// An invited person is no Crew member yet: no work, no lead.
	if got := c.roster(); len(got.Participants) != 2 || len(got.Invitations) != 2 {
		t.Fatalf("roster = %+v", got)
	}
	c.want(http.StatusUnprocessableEntity, "POST", "proj/lead-handoff", model.RequestLeadHandoffInput{To: "eva"}, "Add them to the Crew first")

	path := fmt.Sprintf("proj/invitations/%d", eva.ID)
	for _, refusal := range []struct {
		status       int
		method, path string
		body         any
		says         string
	}{
		{http.StatusUnprocessableEntity, "POST", "proj/invitations", model.InviteCrewInput{DisplayName: " "}, "name is missing"},
		{http.StatusUnprocessableEntity, "POST", "proj/invitations", model.InviteCrewInput{DisplayName: "X", Role: "king"}, "is not a role"},
		{http.StatusUnprocessableEntity, "POST", "proj/invitations", model.InviteCrewInput{DisplayName: "Eva again", Email: "eva@example.org"}, "already invited"},
		{http.StatusNotFound, "POST", "nosuch/invitations", model.InviteCrewInput{DisplayName: "X"}, ""},
		{http.StatusNotFound, "POST", strings.Replace(path, "proj", "other", 1) + "/link", model.LinkInvitationInput{Actor: "eva"}, ""},
		{http.StatusNotFound, "DELETE", strings.Replace(path, "proj", "other", 1), nil, ""},
		{http.StatusBadRequest, "DELETE", "proj/invitations/eva", nil, "positive integer"},
		{http.StatusUnprocessableEntity, "POST", path + "/link", model.LinkInvitationInput{}, "actor is required"},
		{http.StatusNotFound, "POST", path + "/link", model.LinkInvitationInput{Actor: "nosuch"}, ""},
	} {
		c.want(refusal.status, refusal.method, refusal.path, refusal.body, refusal.says)
	}

	c.want(http.StatusOK, "POST", path+"/link", model.LinkInvitationInput{Actor: "eva"}, `"actor":"eva"`, "domain-expert")
	c.want(http.StatusUnprocessableEntity, "POST", path+"/link", model.LinkInvitationInput{Actor: "bob"}, "already joined")
	c.want(http.StatusUnprocessableEntity, "DELETE", path, nil, "already joined")
	c.want(http.StatusNoContent, "DELETE", fmt.Sprintf("proj/invitations/%d", late.ID), nil)
	got := c.roster()
	if len(got.Participants) != 3 || len(got.Invitations) != 1 || got.Invitations[0].LinkedActor != "eva" || got.Invitations[0].LinkedAt == nil {
		t.Fatalf("roster after linking = %+v", got)
	}

	for typ, want := range map[string]int{"crew.invited": 2, "crew.invite_linked": 1, "crew.invite_withdrawn": 1} {
		for _, ev := range storeEventsOfType(t, c.st, typ, want) {
			var payload struct {
				Project    string
				Invitation int64
			}
			if err := json.Unmarshal(ev.Payload, &payload); err != nil || payload.Project != "proj" || payload.Invitation == 0 {
				t.Errorf("%s payload = %s (%v), want its project and invitation", typ, ev.Payload, err)
			}
			if strings.Contains(string(ev.Payload), "eva@example.org") {
				t.Errorf("%s payload carries the address: %s", typ, ev.Payload)
			}
		}
	}
	metrics := doReq(t, c.admin, "GET", "/metrics", "", nil).Body.String()
	for _, line := range []string{
		`{action="invite",outcome="ok",surface="api"} 2`, `{action="invite",outcome="rejected",surface="api"} 4`,
		`{action="link",outcome="ok",surface="api"} 1`, `{action="link",outcome="rejected",surface="api"} 4`,
		`{action="withdraw",outcome="ok",surface="api"} 1`, `{action="withdraw",outcome="rejected",surface="api"} 3`,
		`{action="invite",outcome="error",surface="api"} 0`,
	} {
		if !strings.Contains(metrics, "worklode_crew_changes_total"+line) {
			t.Errorf("metrics lack worklode_crew_changes_total%s", line)
		}
	}
}

// TestCrewHistoryAPI: the history tells members, invitations and handoffs in
// sentences, newest first, and says when Worklode acted for somebody.
func TestCrewHistoryAPI(t *testing.T) {
	t.Parallel()
	c := newCrewAPI(t)
	c.want(http.StatusNotFound, "GET", "nosuch/crew-history", nil)
	c.want(http.StatusOK, "GET", "other/crew-history", nil, `"history":[]`)

	var inv model.CrewInvitation
	if err := json.Unmarshal([]byte(c.want(http.StatusCreated, "POST", "proj/invitations",
		model.InviteCrewInput{DisplayName: "Dr. Eva Ng", Role: "domain-expert"})), &inv); err != nil {
		t.Fatal(err)
	}
	c.want(http.StatusOK, "POST", fmt.Sprintf("proj/invitations/%d/link", inv.ID), model.LinkInvitationInput{Actor: "eva"})
	c.want(http.StatusCreated, "POST", "proj/lead-handoff", model.RequestLeadHandoffInput{To: "bob"})
	if _, _, err := c.st.RecordEvent(t.Context(), "watcher", "auto-1", "crew.member_removed", nil, func(tx *sql.Tx, eventID int64) error {
		return store.RemoveParticipant(tx, c.st.Now(), "proj", "eva", "ada", eventID)
	}); err != nil {
		t.Fatal(err)
	}

	var got model.CrewHistoryResponse
	if err := json.Unmarshal([]byte(c.want(http.StatusOK, "GET", "proj/crew-history", nil)), &got); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"Worklode, on behalf of Ada Person, removed Eva Person (domain-expert)",
		"Alice asked to hand the lead from Ada Person to Bob Person",
		"Alice added Eva Person (domain-expert), who had been invited",
		"Alice invited Dr. Eva Ng (domain-expert)",
		"Alice added Bob Person (reporter)",
		"Alice added Ada Person (editor) as the lead",
	}
	if len(got.History) != len(want) {
		t.Fatalf("history = %+v, want %d lines", got.History, len(want))
	}
	for i, h := range got.History {
		if h.Text != want[i] || h.Event == 0 || h.At.IsZero() {
			t.Errorf("history[%d] = %+v, want %q", i, h, want[i])
		}
	}
}

// TestContributorsAPI: whoever was ever given a task is credited, whoever has
// it now, and a Crew member without a task is not.
func TestContributorsAPI(t *testing.T) {
	t.Parallel()
	c := newCrewAPI(t)
	c.want(http.StatusNotFound, "GET", "nosuch/contributors", nil)
	c.want(http.StatusOK, "GET", "proj/contributors", nil, `"contributors":[]`)
	c.want(http.StatusCreated, "POST", "proj/participants", map[string]any{"actor": "eva"})
	id := seedCrewTask(t, c.h, c.token, "proj", "bob", "Read the permits")
	seedCrewTask(t, c.h, c.token, "proj", "eva", "Map the wells")
	if rr := doReq(t, c.h, "POST", "/api/v1/tasks/"+id+"/assign", c.token, map[string]any{"assignee": "eva"}); rr.Code != http.StatusOK {
		t.Fatalf("reassign = %d: %s", rr.Code, rr.Body.String())
	}
	var got model.ContributorListResponse
	if err := json.Unmarshal([]byte(c.want(http.StatusOK, "GET", "proj/contributors", nil)), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Contributors) != 2 || got.Contributors[0].Actor != "eva" || got.Contributors[0].Tasks != 2 ||
		got.Contributors[1].Actor != "bob" || got.Contributors[1].Tasks != 1 {
		t.Fatalf("contributors = %+v", got.Contributors)
	}
}

// TestRemovalNamesEverySignOffOwed: a member whose sign-off something waits
// for by name stays on the Crew until that is settled, whatever it is.
func TestRemovalNamesEverySignOffOwed(t *testing.T) {
	t.Parallel()
	c := newCrewAPI(t)
	piece := createDeliverableNamed(t, c.h, c.token, "proj", "Water map")
	task, _ := createTaskViaAPI(t, c.h, c.token, map[string]any{
		"project": "proj", "title": "Check the wells", "priority": "medium", "kind": "feature"})["id"].(string)
	bob := "bob"
	for kind, id := range map[string]string{"deliverable": piece, "task": task} {
		seedEvent(t, c.st, "ask-"+kind, func(tx *sql.Tx, _ int64) error {
			_, err := store.InsertAwaitingApproval(tx, c.st.Now(), kind, id, "r1", "", nil, &bob, nil)
			return err
		})
	}
	c.want(http.StatusUnprocessableEntity, "DELETE", "proj/participants/bob", nil,
		"Water map "+piece+" (review, awaiting)", "Check the wells "+task+" (review, awaiting)")
	seedEvent(t, c.st, "settle", func(tx *sql.Tx, _ int64) error {
		_, err := tx.Exec(`UPDATE approvals SET state = 'approved' WHERE required_actor = 'bob'`)
		return err
	})
	c.want(http.StatusNoContent, "DELETE", "proj/participants/bob", nil)
}
