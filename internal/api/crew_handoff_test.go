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
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/oidc/oidctest"
)

// These tests drive a lead handoff the way the Crew page does, from signed-in
// browser sessions (WL-REQ-1605).

// people is an investigation whose Crew can also sign in to the web app.
type people struct {
	*investigation
	iss     *oidctest.Issuer
	cookies map[string]*http.Cookie
}

func newPeople(t *testing.T) *people {
	t.Helper()
	st, h, admin, iss := newOIDCServerWithAdmin(t)
	p := &people{investigation: buildInvestigation(t, st, h, admin, seedActor(t, st, "alice", "human", "Alice", true)),
		iss: iss, cookies: map[string]*http.Cookie{}}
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

// joins signs somebody new in and puts them on the Crew.
func (p *people) joins(actor, role string) {
	p.t.Helper()
	p.cookies[actor] = loginSession(p.t, p.h, p.iss, actor)
	p.crewRole(actor, role)
}

// roster is the Crew as who sees it on the page.
func (p *people) roster(who string) (r model.ParticipantListResponse) {
	p.t.Helper()
	if err := json.Unmarshal([]byte(p.clicked(http.StatusOK, who, "GET", "/participants", nil)), &r); err != nil {
		p.t.Fatal(err)
	}
	return r
}

// read is the answer to the handoff that is up on the page now.
func (p *people) read() model.LeadHandoffStepInput {
	p.t.Helper()
	h := p.roster("lena").LeadHandoff
	if h == nil {
		p.t.Fatal("no handoff is pending")
	}
	return model.LeadHandoffStepInput{Handoff: h.ID}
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
	p.clicked(http.StatusNotFound, "dag", "POST", "/lead-handoff/accept", model.LeadHandoffStepInput{Handoff: 1})
	p.clicked(http.StatusCreated, "lena", "POST", "/lead-handoff", model.RequestLeadHandoffInput{To: "dag"})

	read := p.read()

	// Asking moves nothing, and a token cannot consent for anybody.
	p.refused(http.StatusForbidden, "POST", "/stage", p.tokens["dag"], model.EnterStageInput{Stage: "report", Notes: "early"})
	for _, step := range []string{"accept", "authorize"} {
		p.want(http.StatusForbidden, "POST", "/lead-handoff/"+step, p.tokens["dag"], read)
	}
	p.clicked(http.StatusUnprocessableEntity, "mia", "POST", "/lead-handoff/accept", read, "lena", "dag")

	p.clicked(http.StatusOK, "dag", "POST", "/lead-handoff/accept", read, `"state":"pending"`, `"incoming_accepted_at"`)
	p.clicked(http.StatusUnprocessableEntity, "dag", "POST", "/lead-handoff/accept", read, "you already accepted")
	p.enter(p.tokens["lena"], "report", "we carry on with a gap") // still hers
	p.clicked(http.StatusOK, "lena", "POST", "/lead-handoff/accept", read, `"state":"completed"`)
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
	p.clicked(http.StatusConflict, "lena", "POST", "/lead-handoff/accept", read, "the lead has already changed")
}

// TestHandoffWithoutTheOldLead: an editor and a science lead stand in for a
// lead who cannot accept, two different people, neither of them the next lead.
func TestHandoffWithoutTheOldLead(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	p.want(http.StatusCreated, "POST", "/participants", p.alice, map[string]any{"actor": "alice", "role": "engineer"})
	p.clicked(http.StatusCreated, "mia", "POST", "/lead-handoff", model.RequestLeadHandoffInput{To: "dag"})
	read := p.read()
	p.clicked(http.StatusUnprocessableEntity, "mia", "POST", "/lead-handoff/authorize", read, "editor", "science lead")
	p.clicked(http.StatusUnprocessableEntity, "dag", "POST", "/lead-handoff/authorize", read, "somebody else")

	p.crewRole("mia", "editor")
	p.crewRole("mia", "science-lead")
	p.crewRole("lena", "science-lead")
	p.joins("sara", "science-lead")
	// A Crew role alone is a label: the login has to carry the role too.
	p.clicked(http.StatusForbidden, "mia", "POST", "/lead-handoff/authorize", read, "your login")
	p.exec("groups", func(tx *sql.Tx, _ int64) error {
		_, err := tx.Exec(`UPDATE actors SET groups = '["editors", "science-leads"]' WHERE id IN ('mia', 'lena', 'sara')`)
		return err
	})
	p.clicked(http.StatusUnprocessableEntity, "lena", "POST", "/lead-handoff/authorize", read, "accept the handoff instead")
	p.clicked(http.StatusOK, "mia", "POST", "/lead-handoff/authorize", read, `"editor_authorized_by":"mia"`)
	p.clicked(http.StatusUnprocessableEntity, "mia", "POST", "/lead-handoff/authorize", read, "somebody else")
	p.clicked(http.StatusOK, "dag", "POST", "/lead-handoff/accept", read, `"state":"pending"`)
	p.clicked(http.StatusOK, "sara", "POST", "/lead-handoff/authorize", read, `"state":"completed"`)
	if at := p.stage(); at.Lead != "dag" {
		t.Fatalf("lead = %q, want dag", at.Lead)
	}
}

// TestHandoffToSomebodyWhoLeft: once the next lead has left the Crew, the page
// and both routes say who that is, by name, and the lead stays.
func TestHandoffToSomebodyWhoLeft(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	if err := p.st.UpsertHumanActor(t.Context(), "dag", "Dag Lie", false, "", "", nil); err != nil {
		t.Fatal(err)
	}
	const left = "Dag Lie is not on this project's Crew; somebody may have removed them already. "
	ask := model.RequestLeadHandoffInput{To: "dag"}
	p.clicked(http.StatusCreated, "lena", "POST", "/lead-handoff", ask)
	read := p.read()
	p.clicked(http.StatusOK, "dag", "POST", "/lead-handoff/accept", read, `"state":"pending"`)
	p.want(http.StatusNoContent, "DELETE", "/participants/dag", p.alice, nil)

	const says = left + "Cancel this handoff and start a new one"
	if h := p.roster("lena").LeadHandoff; h.Accept == nil || h.Accept.Allowed || h.Accept.Reason != says {
		t.Errorf("the page offers %+v, want %q", h.Accept, says)
	}
	p.clicked(http.StatusUnprocessableEntity, "lena", "POST", "/lead-handoff/accept", read, says)
	if at := p.stage(); at.Lead != "lena" {
		t.Errorf("lead = %q, want lena", at.Lead)
	}
	p.clicked(http.StatusNoContent, "lena", "DELETE", "/lead-handoff", nil)
	p.clicked(http.StatusUnprocessableEntity, "lena", "POST", "/lead-handoff", ask, left+"Add them to the Crew first")
}

// TestHandoffAnsweredAsRead: an answer counts for the handoff its giver read,
// never for one that replaced it since.
func TestHandoffAnsweredAsRead(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	accept := func(status int, read model.LeadHandoffStepInput, says string) {
		t.Helper()
		p.clicked(status, "lena", "POST", "/lead-handoff/accept", read, says)
	}
	p.clicked(http.StatusCreated, "lena", "POST", "/lead-handoff", model.RequestLeadHandoffInput{To: "dag"})
	old := p.read()
	accept(http.StatusUnprocessableEntity, model.LeadHandoffStepInput{}, "the id of the handoff you read")
	accept(http.StatusNotFound, model.LeadHandoffStepInput{Handoff: old.Handoff + 100}, "not found")
	p.clicked(http.StatusNoContent, "dag", "DELETE", "/lead-handoff", nil)
	accept(http.StatusConflict, old, "was cancelled")
	p.clicked(http.StatusCreated, "mia", "POST", "/lead-handoff", model.RequestLeadHandoffInput{To: "mia"})
	accept(http.StatusConflict, old, "another one is under way")
	if h := p.roster("lena").LeadHandoff; h.To != "mia" || h.OutgoingAcceptedAt != nil {
		t.Fatalf("handoff = %+v, want the one to mia with no answer", h)
	}
	accept(http.StatusOK, p.read(), `"outgoing_accepted_at"`)
}

// TestHandoffOffersWhatItTakes: the roster tells each person which step they
// may take now, in the words the step itself would refuse them with.
func TestHandoffOffersWhatItTakes(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	p.joins("sara", "science-lead")
	p.crewRole("mia", "editor")
	p.exec("groups", func(tx *sql.Tx, _ int64) error {
		_, err := tx.Exec(`UPDATE actors SET groups = '["editors", "science-leads"]' WHERE id = 'mia'`)
		return err
	})
	p.clicked(http.StatusCreated, "lena", "POST", "/lead-handoff", model.RequestLeadHandoffInput{To: "dag"})
	read := p.read()
	agree := func(who string) {
		t.Helper()
		h := p.roster(who).LeadHandoff
		for step, offer := range map[string]*model.LeadHandoffAct{"accept": h.Accept, "authorize": h.Authorize} {
			if offer == nil {
				t.Fatalf("%s is not told whether they may %s", who, step)
			}
			if offer.Allowed {
				if offer.Reason != "" {
					t.Errorf("%s may %s, and is told %q", who, step, offer.Reason)
				}
				continue
			}
			rr := p.click(who, "POST", "/lead-handoff/"+step, read)
			var refused model.ErrorResponse
			if err := json.Unmarshal(rr.Body.Bytes(), &refused); err != nil {
				t.Fatal(err)
			}
			if rr.Code < 400 || refused.Error != offer.Reason {
				t.Errorf("%s: %s = %d %q, the page says %q", who, step, rr.Code, refused.Error, offer.Reason)
			}
		}
	}
	allowed := func(who string, accept, authorize bool) {
		t.Helper()
		if h := p.roster(who).LeadHandoff; h.Accept.Allowed != accept || h.Authorize.Allowed != authorize {
			t.Errorf("%s may accept %+v, authorize %+v; want %t, %t", who, *h.Accept, *h.Authorize, accept, authorize)
		}
	}
	everyone := func() {
		t.Helper()
		for _, who := range []string{"lena", "dag", "mia", "sara"} {
			agree(who)
		}
	}
	allowed("lena", true, false)
	allowed("dag", true, false)
	allowed("mia", false, true)
	allowed("sara", false, false) // a Crew role without the login group
	everyone()
	p.clicked(http.StatusOK, "mia", "POST", "/lead-handoff/authorize", read)
	allowed("mia", false, false)
	everyone()
	p.clicked(http.StatusOK, "lena", "POST", "/lead-handoff/accept", read)
	allowed("lena", false, false)
	everyone()

	// A token cannot answer, and is told so.
	var viaToken model.ParticipantListResponse
	if err := json.Unmarshal([]byte(p.want(http.StatusOK, "GET", "/participants", p.tokens["dag"], nil)), &viaToken); err != nil {
		t.Fatal(err)
	}
	if h := viaToken.LeadHandoff; h.Accept.Allowed || !strings.Contains(h.Accept.Reason, "sign in to the web app") {
		t.Errorf("a token may accept: %+v", *h.Accept)
	}

	// Somebody who left cannot be made lead, and the page says so first.
	p.clicked(http.StatusNoContent, "lena", "DELETE", "/lead-handoff", nil)
	p.clicked(http.StatusCreated, "lena", "POST", "/lead-handoff", model.RequestLeadHandoffInput{To: "dag"})
	read = p.read()
	p.clicked(http.StatusOK, "dag", "POST", "/lead-handoff/accept", read)
	p.exec("left", func(tx *sql.Tx, _ int64) error {
		_, err := tx.Exec(`DELETE FROM project_participants WHERE project_id = 'proj' AND actor_id = 'dag'`)
		return err
	})
	allowed("lena", false, false)
	agree("lena")
}

// TestBothLeadsAcceptAtOnce: whichever acceptance lands second completes the
// handoff, and the events say which one that was.
func TestBothLeadsAcceptAtOnce(t *testing.T) {
	t.Parallel()
	p := newPeople(t)
	p.clicked(http.StatusCreated, "lena", "POST", "/lead-handoff", model.RequestLeadHandoffInput{To: "dag"})
	read := p.read()
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i, who := range []string{"lena", "dag"} {
		wg.Go(func() { codes[i] = p.click(who, "POST", "/lead-handoff/accept", read).Code })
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
	read := p.read()
	p.clicked(http.StatusOK, "dag", "POST", "/lead-handoff/accept", read)
	var wg sync.WaitGroup
	var stage, accept int
	wg.Go(func() {
		stage = p.do("POST", "/stage", p.tokens["lena"], model.EnterStageInput{Stage: "research"}).Code
	})
	wg.Go(func() { accept = p.click("lena", "POST", "/lead-handoff/accept", read).Code })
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
	read := p.read()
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
		{"POST", "/lead-handoff/accept", read},
		{"POST", "/lead-handoff/authorize", read},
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

// TestHandoffEndsUnderAStep: a step on a handoff that somebody else finishes
// or cancels while the step is on its way is told so, as one is that comes
// later, and moves nothing.
func TestHandoffEndsUnderAStep(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ state, method, step, says string }{
		{"completed", "POST", "/accept", "this handoff is finished: the lead has already changed"},
		{"cancelled", "POST", "/accept", "this handoff was cancelled, so the lead stays as it was"},
		{"cancelled", "POST", "/authorize", "this handoff was cancelled, so the lead stays as it was"},
		{"completed", "DELETE", "", "this handoff is finished: the lead has already changed"},
	} {
		t.Run(c.state+c.step, func(t *testing.T) {
			t.Parallel()
			p := newPeople(t)
			p.want(http.StatusCreated, "POST", "/lead-handoff", p.tokens["lena"], model.RequestLeadHandoffInput{To: "dag"})
			read := p.read()
			other, err := p.st.DBForTests().BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Rollback() //nolint:errcheck // committed below
			for _, q := range []string{`SELECT 1 FROM projects WHERE id = 'proj' FOR UPDATE`, `UPDATE crew_lead_handoffs SET state = '` + c.state + `'`} {
				if _, err := other.Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			answer := make(chan *httptest.ResponseRecorder, 1)
			go func() { answer <- p.click("lena", c.method, "/lead-handoff"+c.step, read) }()
			select {
			case rr := <-answer:
				t.Fatalf("the step did not wait: %d %s", rr.Code, rr.Body)
			case <-time.After(300 * time.Millisecond):
			}
			if err := other.Commit(); err != nil {
				t.Fatal(err)
			}
			if rr := <-answer; rr.Code != http.StatusConflict || !strings.Contains(rr.Body.String(), c.says) {
				t.Errorf("the step = %d %s, want 409 and %q", rr.Code, rr.Body, c.says)
			}
		})
	}
}
