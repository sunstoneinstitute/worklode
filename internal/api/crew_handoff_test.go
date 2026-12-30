package api_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// These tests drive a lead handoff the way the Crew page does, from signed-in
// browser sessions (WL-REQ-1605).

// people is an investigation whose Crew can also sign in to the web app.
type people struct {
	*investigation
	cookies map[string]*http.Cookie
}

func newPeople(t *testing.T) *people {
	t.Helper()
	st, h, admin, iss := newOIDCServerWithAdmin(t)
	p := &people{investigation: buildInvestigation(t, st, h, admin, seedActor(t, st, "alice", "human", "Alice", true)),
		cookies: map[string]*http.Cookie{}}
	for id := range p.tokens {
		p.cookies[id] = loginSession(t, h, iss, id)
	}
	return p
}

// click sends what the web app sends when the signed-in person acts.
func (p *people) click(who, method, path string, body any) *httptest.ResponseRecorder {
	p.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		p.t.Fatal(err)
	}
	req := httptest.NewRequest(method, "/api/v1/projects/proj"+path, strings.NewReader(string(raw)))
	req.AddCookie(p.cookies[who])
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("X-Requested-With", "lode-web")
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	p.h.ServeHTTP(rr, req)
	return rr
}

func (p *people) clicked(status int, who, method, path string, body any, says ...string) string {
	p.t.Helper()
	rr := p.click(who, method, path, body)
	if rr.Code != status {
		p.t.Fatalf("%s: %s %s = %d, want %d: %s", who, method, path, rr.Code, status, rr.Body.String())
	}
	for _, s := range says {
		if !strings.Contains(rr.Body.String(), s) {
			p.t.Errorf("%s: %s %s says %s, want %q", who, method, path, rr.Body.String(), s)
		}
	}
	return rr.Body.String()
}

func (p *people) crewRole(actor, role string) {
	p.t.Helper()
	p.want(http.StatusCreated, "POST", "/participants", p.alice, map[string]any{"actor": actor, "role": role})
}

// TestOnlyTheCrewAsksForAHandoff: somebody outside the Crew cannot open the
// hand-over of the lead; the Crew and an administrator can.
func TestOnlyTheCrewAsksForAHandoff(t *testing.T) {
	t.Parallel()
	p := newInvestigation(t)
	otto := humanToken(t, p.st, "otto", "otto", nil)
	ask := model.RequestLeadHandoffInput{To: "dag"}
	p.refused(http.StatusForbidden, "POST", "/lead-handoff", otto, ask, "only somebody on this project's Crew can change it")
	p.want(http.StatusNotFound, "DELETE", "/lead-handoff", p.tokens["lena"], nil)
	p.want(http.StatusCreated, "POST", "/lead-handoff", p.tokens["mia"], ask)
	p.want(http.StatusNoContent, "DELETE", "/lead-handoff", p.tokens["mia"], nil)
	p.want(http.StatusCreated, "POST", "/lead-handoff", p.alice, ask)
}

// TestHandoffMovesTheLead: both leads accept in the browser, and from then on
// the stage and the close are the new lead's.
func TestHandoffMovesTheLead(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	p.enter(p.tokens["lena"], "research", "")

	// Nothing to accept yet.
	p.clicked(http.StatusNotFound, "dag", "POST", "/lead-handoff/accept", nil)
	p.clicked(http.StatusCreated, "lena", "POST", "/lead-handoff", model.RequestLeadHandoffInput{To: "dag"})

	// Asking moves nothing, and a token cannot consent for anybody.
	p.refused(http.StatusForbidden, "POST", "/stage", p.tokens["dag"], model.EnterStageInput{Stage: "report", Notes: "early"})
	for _, step := range []string{"accept", "authorize"} {
		p.want(http.StatusForbidden, "POST", "/lead-handoff/"+step, p.tokens["dag"], nil)
	}
	p.clicked(http.StatusUnprocessableEntity, "mia", "POST", "/lead-handoff/accept", nil, "lena", "dag")

	p.clicked(http.StatusOK, "dag", "POST", "/lead-handoff/accept", nil, `"state":"pending"`, `"incoming_accepted_at"`)
	p.clicked(http.StatusUnprocessableEntity, "dag", "POST", "/lead-handoff/accept", nil, "you already accepted")
	p.enter(p.tokens["lena"], "report", "we carry on with a gap") // still hers
	p.clicked(http.StatusOK, "lena", "POST", "/lead-handoff/accept", nil, `"state":"completed"`)
	if n := countEvents(t, p.st, "crew.lead_changed"); n != 1 {
		t.Errorf("crew.lead_changed events = %d, want 1", n)
	}
	if n := countEvents(t, p.st, "crew.lead_handoff_accepted"); n != 1 {
		t.Errorf("crew.lead_handoff_accepted events = %d, want 1", n)
	}

	// A deputy appointed since changes nothing for the one who handed over.
	p.deputize("mia")
	back := model.EnterStageInput{Stage: "research", Notes: "the gap matters after all"}
	p.refused(http.StatusForbidden, "POST", "/stage", p.tokens["lena"], back, "the lead is dag and the deputy is mia")
	p.refused(http.StatusForbidden, "POST", "/close", p.tokens["lena"], model.CloseProjectInput{Notes: "done"}, "dag")
	p.enter(p.tokens["dag"], "research", back.Notes)
	if at := p.stage(); at.Lead != "dag" {
		t.Fatalf("lead = %q, want dag", at.Lead)
	}
	// The one who leads cannot leave, the one who led can.
	p.refused(http.StatusUnprocessableEntity, "DELETE", "/participants/dag", p.alice, nil, "hand the lead off first")
	p.want(http.StatusNoContent, "DELETE", "/participants/lena", p.alice, nil)
	p.clicked(http.StatusNotFound, "lena", "POST", "/lead-handoff/accept", nil)
}

// TestHandoffWithoutTheOldLead: an editor and a science lead stand in for a
// lead who cannot accept, two different people, neither of them the next lead.
func TestHandoffWithoutTheOldLead(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	p.want(http.StatusCreated, "POST", "/participants", p.alice, map[string]any{"actor": "alice", "role": "engineer"})
	p.clicked(http.StatusCreated, "mia", "POST", "/lead-handoff", model.RequestLeadHandoffInput{To: "dag"})
	p.clicked(http.StatusUnprocessableEntity, "mia", "POST", "/lead-handoff/authorize", nil, "editor", "science lead")
	p.clicked(http.StatusUnprocessableEntity, "dag", "POST", "/lead-handoff/authorize", nil, "somebody else")

	p.crewRole("mia", "editor")
	p.crewRole("mia", "science-lead")
	p.crewRole("lena", "science-lead")
	// A Crew role alone is a label: the login has to carry the role too.
	p.clicked(http.StatusForbidden, "mia", "POST", "/lead-handoff/authorize", nil, "your login")
	p.exec("groups", func(tx *sql.Tx, _ int64) error {
		_, err := tx.Exec(`UPDATE actors SET groups = '["editors", "science-leads"]' WHERE id IN ('mia', 'lena')`)
		return err
	})
	p.clicked(http.StatusOK, "mia", "POST", "/lead-handoff/authorize", nil, `"editor_authorized_by":"mia"`)
	p.clicked(http.StatusUnprocessableEntity, "mia", "POST", "/lead-handoff/authorize", nil, "somebody else")
	p.clicked(http.StatusOK, "dag", "POST", "/lead-handoff/accept", nil, `"state":"pending"`)
	p.clicked(http.StatusOK, "lena", "POST", "/lead-handoff/authorize", nil, `"state":"completed"`)
	if at := p.stage(); at.Lead != "dag" {
		t.Fatalf("lead = %q, want dag", at.Lead)
	}
}

// TestBothLeadsAcceptAtOnce: whichever acceptance lands second completes the
// handoff, and the events say which one that was.
func TestBothLeadsAcceptAtOnce(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	p.clicked(http.StatusCreated, "lena", "POST", "/lead-handoff", model.RequestLeadHandoffInput{To: "dag"})
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i, who := range []string{"lena", "dag"} {
		wg.Go(func() { codes[i] = p.click(who, "POST", "/lead-handoff/accept", nil).Code })
	}
	wg.Wait()
	if codes[0] != http.StatusOK || codes[1] != http.StatusOK {
		t.Fatalf("accept = %v, want both 200", codes)
	}
	if at := p.stage(); at.Lead != "dag" {
		t.Fatalf("lead = %q, want dag", at.Lead)
	}
	if a, c := countEvents(t, p.st, "crew.lead_handoff_accepted"), countEvents(t, p.st, "crew.lead_changed"); a != 1 || c != 1 {
		t.Errorf("events accepted=%d changed=%d, want 1 and 1", a, c)
	}
}

// TestHandoffRacesStageAct: a stage act and the acceptance that ends the
// actor's lead take turns, so the old lead's act counts only if it came first.
func TestHandoffRacesStageAct(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	p.clicked(http.StatusCreated, "lena", "POST", "/lead-handoff", model.RequestLeadHandoffInput{To: "dag"})
	p.clicked(http.StatusOK, "dag", "POST", "/lead-handoff/accept", nil)
	var wg sync.WaitGroup
	var stage, accept int
	wg.Go(func() {
		stage = p.do("POST", "/stage", p.tokens["lena"], model.EnterStageInput{Stage: "research"}).Code
	})
	wg.Go(func() { accept = p.click("lena", "POST", "/lead-handoff/accept", nil).Code })
	wg.Wait()
	if accept != http.StatusOK || (stage != http.StatusOK && stage != http.StatusForbidden) {
		t.Fatalf("accept = %d, stage = %d", accept, stage)
	}
	if at := p.stage(); (at.Stage == "research") != (stage == http.StatusOK) || at.Lead != "dag" {
		t.Fatalf("stage act = %d, project = %+v", stage, at)
	}
}

// TestClosedProjectKeepsItsCrew: after the close nobody joins, leaves, is
// invited, or takes the lead, and everything stays readable.
func TestClosedProjectKeepsItsCrew(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	var inv model.CrewInvitation
	if err := json.Unmarshal([]byte(p.want(http.StatusCreated, "POST", "/invitations", p.alice,
		model.InviteCrewInput{DisplayName: "Dr. Eva Ng", Role: "domain-expert"})), &inv); err != nil {
		t.Fatal(err)
	}
	task := p.task("Check the wells")
	if rr := doReq(t, p.h, "POST", "/api/v1/tasks/"+task+"/assign", p.alice, map[string]any{"assignee": "mia"}); rr.Code != http.StatusOK {
		t.Fatalf("assign = %d: %s", rr.Code, rr.Body.String())
	}
	p.clicked(http.StatusCreated, "lena", "POST", "/lead-handoff", model.RequestLeadHandoffInput{To: "dag"})
	p.close()
	link := fmt.Sprintf("/invitations/%d", inv.ID)

	for _, act := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/participants", map[string]any{"actor": "alice"}},
		{"DELETE", "/participants/dag", nil},
		{"POST", "/invitations", model.InviteCrewInput{DisplayName: "Late Guest"}},
		{"POST", link + "/link", model.LinkInvitationInput{Actor: "alice"}},
		{"DELETE", link, nil},
		{"POST", "/lead-handoff", model.RequestLeadHandoffInput{To: "mia"}},
		{"DELETE", "/lead-handoff", nil},
		{"POST", "/lead-handoff/accept", nil},
		{"POST", "/lead-handoff/authorize", nil},
	} {
		p.clicked(http.StatusConflict, "lena", act.method, act.path, act.body, "this project is closed")
	}

	var roster model.ParticipantListResponse
	if err := json.Unmarshal([]byte(p.want(http.StatusOK, "GET", "/participants", p.alice, nil)), &roster); err != nil {
		t.Fatal(err)
	}
	if len(roster.Participants) != 3 || !roster.Participants[0].Lead || roster.LeadHandoff != nil || len(roster.Invitations) != 1 {
		t.Fatalf("roster after the close = %+v", roster)
	}
	var credits model.ContributorListResponse
	if err := json.Unmarshal([]byte(p.want(http.StatusOK, "GET", "/contributors", p.alice, nil)), &credits); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range credits.Contributors {
		found = found || c.Actor == "mia" && c.Tasks == 1
	}
	if !found {
		t.Fatalf("contributors after the close = %+v, want mia with one task", credits.Contributors)
	}
	history := p.want(http.StatusOK, "GET", "/crew-history", p.alice, nil)
	for _, says := range []string{"lena closed the project", "lena cancelled the handoff of the lead from lena to dag",
		"lena asked to hand the lead from lena to dag", "Alice invited Dr. Eva Ng (domain-expert)", "added lena (member) as the lead"} {
		if !strings.Contains(history, says) {
			t.Errorf("history %s does not say %q", history, says)
		}
	}
}
