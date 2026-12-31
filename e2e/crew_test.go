//go:build e2e

// crew_test.go proves the whole Crew journey (spec 029 §6.1, WL-REQ-343)
// end to end, through public surfaces only: the bearer-token API and, for the
// answers to a lead handoff (WL-REQ-1605), the web app's session. It never
// calls a store writer directly.
package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/oidc/oidctest"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// findCrewMember returns the member with the given actor id in members, or
// fails the test.
func findCrewMember(t *testing.T, members []model.CrewMember, actor string) model.CrewMember {
	t.Helper()
	for _, m := range members {
		if m.Actor == actor {
			return m
		}
	}
	t.Fatalf("crew member %s not found in %+v", actor, members)
	return model.CrewMember{}
}

// crewHasMember reports whether members contains actor.
func crewHasMember(members []model.CrewMember, actor string) bool {
	for _, m := range members {
		if m.Actor == actor {
			return true
		}
	}
	return false
}

// TestCrewLifecycle proves the Crew journey end to end: add a lead and a
// member through the public API, see both on the JSON roster, prove the
// removal guard refuses while the member owns open work (naming the task), then prove it succeeds once the work is
// reassigned away, and prove the lead can never be removed at all: the lead
// moves by a handoff, which TestLeadHandoff proves.
func TestCrewLifecycle(t *testing.T) {
	ctx := context.Background()

	st := store.OpenTestStore(t)
	handler, _, err := api.NewServer(st, api.Config{
		BootstrapToken:      bootstrapToken,
		GitHubWebhookSecret: githubSecret,
	})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()

	admin := cli.NewClient(cli.Config{ServerURL: srv.URL, Token: bootstrapToken})

	// --- Step 1: project, two actors, both added to the Crew ---------------

	if _, _, err := admin.CreateProject(ctx, model.CreateProjectInput{
		ID: "crewproj", Name: "Crew Proj", Key: "CRW",
	}); err != nil {
		t.Fatalf("create project: %v", err)
	}

	if _, _, err := admin.CreateActor(ctx, model.CreateActorInput{
		ID: "lucy", Kind: "human", DisplayName: "Lucy Lead",
	}); err != nil {
		t.Fatalf("create actor lucy: %v", err)
	}
	if _, _, err := admin.CreateActor(ctx, model.CreateActorInput{
		ID: "mo", Kind: "human", DisplayName: "Mo Member",
	}); err != nil {
		t.Fatalf("create actor mo: %v", err)
	}

	if _, _, err := admin.AddCrewMember(ctx, "crewproj", "lucy", "editor", true, false); err != nil {
		t.Fatalf("add lucy as lead: %v", err)
	}
	if _, _, err := admin.AddCrewMember(ctx, "crewproj", "mo", "member", false, false); err != nil {
		t.Fatalf("add mo as member: %v", err)
	}

	// --- Step 2: the participants API contract ------------------------------

	crew, _, err := admin.ListCrew(ctx, "crewproj")
	if err != nil {
		t.Fatalf("list crew: %v", err)
	}
	if len(crew) != 2 {
		t.Fatalf("crew = %+v, want exactly 2 members", crew)
	}
	lucy := findCrewMember(t, crew, "lucy")
	if !lucy.Lead {
		t.Fatalf("lucy.Lead = %v, want true", lucy.Lead)
	}
	if len(lucy.Roles) != 1 || lucy.Roles[0] != "editor" {
		t.Fatalf("lucy.Roles = %+v, want [editor]", lucy.Roles)
	}
	mo := findCrewMember(t, crew, "mo")
	if mo.Lead {
		t.Fatalf("mo.Lead = %v, want false", mo.Lead)
	}
	if len(mo.Roles) != 1 || mo.Roles[0] != "member" {
		t.Fatalf("mo.Roles = %+v, want [member]", mo.Roles)
	}

	// --- Step 4: removal refused while the member owns open work ------------

	task, _, err := admin.CreateTask(ctx, model.CreateTaskInput{
		Project: "crewproj", Title: "Write the onboarding doc", Priority: "medium", Kind: "feature",
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	if _, _, err := admin.AssignTask(ctx, task.ID, "mo"); err != nil {
		t.Fatalf("assign task to mo: %v", err)
	}

	_, err = admin.RemoveCrewMember(ctx, "crewproj", "mo")
	if err == nil {
		t.Fatal("remove mo while she owns an open task: want error, got success")
	}
	var clientErr *cli.ClientError
	if !errors.As(err, &clientErr) {
		t.Fatalf("remove mo: error = %v (%T), want a *cli.ClientError", err, err)
	}
	if clientErr.Status != http.StatusUnprocessableEntity {
		t.Fatalf("remove mo: status = %d, want 422", clientErr.Status)
	}
	if !strings.Contains(clientErr.Msg, task.ID) {
		t.Fatalf("remove mo: error body = %q, want it to name the open task %s", clientErr.Msg, task.ID)
	}

	// --- Step 5: unassign, then removal succeeds -----------------------------

	if _, _, err := admin.UnassignTask(ctx, task.ID); err != nil {
		t.Fatalf("unassign task: %v", err)
	}
	if _, err := admin.RemoveCrewMember(ctx, "crewproj", "mo"); err != nil {
		t.Fatalf("remove mo after unassign: %v", err)
	}

	crew, _, err = admin.ListCrew(ctx, "crewproj")
	if err != nil {
		t.Fatalf("list crew after removing mo: %v", err)
	}
	if crewHasMember(crew, "mo") {
		t.Fatalf("crew = %+v, want mo gone", crew)
	}
	if !crewHasMember(crew, "lucy") {
		t.Fatalf("crew = %+v, want lucy still present", crew)
	}

	// --- Step 5b: a deputy is added, shown as acting-lead --------------------

	if _, _, err := admin.CreateActor(ctx, model.CreateActorInput{
		ID: "deb", Kind: "human", DisplayName: "Deb Deputy",
	}); err != nil {
		t.Fatalf("create actor deb: %v", err)
	}
	if _, _, err := admin.AddCrewMember(ctx, "crewproj", "deb", "member", false, true); err != nil {
		t.Fatalf("add deb as deputy: %v", err)
	}
	crew, _, err = admin.ListCrew(ctx, "crewproj")
	if err != nil {
		t.Fatalf("list crew after adding deb: %v", err)
	}
	deb := findCrewMember(t, crew, "deb")
	if !slices.Contains(deb.Roles, "acting-lead") {
		t.Fatalf("deb.Roles = %+v, want acting-lead present", deb.Roles)
	}

	// Lead and deputy together is refused by the store, independent of the
	// CLI's own --lead/--deputy mutual exclusion.
	_, _, err = admin.AddCrewMember(ctx, "crewproj", "mo", "editor", true, true)
	if err == nil {
		t.Fatal("add mo as lead and deputy: want error, got success")
	}
	if !errors.As(err, &clientErr) {
		t.Fatalf("add mo as lead and deputy: error = %v (%T), want a *cli.ClientError", err, err)
	}
	if clientErr.Status != http.StatusUnprocessableEntity {
		t.Fatalf("add mo as lead and deputy: status = %d, want 422", clientErr.Status)
	}

	// --- Step 6: the lead can never be removed -------------------------------

	_, err = admin.RemoveCrewMember(ctx, "crewproj", "lucy")
	if err == nil {
		t.Fatal("remove the lead: want error, got success")
	}
	if !errors.As(err, &clientErr) {
		t.Fatalf("remove the lead: error = %v (%T), want a *cli.ClientError", err, err)
	}
	if clientErr.Status != http.StatusUnprocessableEntity {
		t.Fatalf("remove the lead: status = %d, want 422", clientErr.Status)
	}
}

// TestLeadHandoff proves the two ways a project's lead moves (WL-REQ-1605):
// both leads accept, and an editor and a science lead stand in for a lead who
// does not answer. Asking takes a token or a session; answering takes a
// session, and names the handoff the person was shown.
func TestLeadHandoff(t *testing.T) {
	ctx := context.Background()

	st := store.OpenTestStore(t)
	iss := oidctest.NewIssuer(t)
	handler, _, err := api.NewServer(st, api.Config{
		BootstrapToken: bootstrapToken,
		OIDCIssuer:     iss.URL(),
		OIDCClientID:   iss.ClientID,
		PublicURL:      "http://localhost:8080",
		SessionSecret:  "e2e-session-secret",
	})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()

	admin := cli.NewClient(cli.Config{ServerURL: srv.URL, Token: bootstrapToken})
	if _, _, err := admin.CreateProject(ctx, model.CreateProjectInput{
		ID: "handoff", Name: "Handoff", Key: "HO",
	}); err != nil {
		t.Fatalf("create project: %v", err)
	}
	sessions := map[string]string{}
	for actor, role := range map[string]string{
		"lucy": "engineer", "mo": "engineer", "eddie": "editor", "sci": "science-lead",
	} {
		sessions[actor] = webSession(t, srv.URL, iss, actor)
		if _, _, err := admin.AddCrewMember(ctx, "handoff", actor, role, actor == "lucy", false); err != nil {
			t.Fatalf("add %s: %v", actor, err)
		}
	}

	participants := srv.URL + "/api/v1/projects/handoff/participants"
	shownTo := func(actor string) model.LeadHandoff {
		t.Helper()
		status, body := getPageAs(t, participants, sessions[actor])
		var roster model.ParticipantListResponse
		if err := json.Unmarshal([]byte(body), &roster); err != nil || status != http.StatusOK || roster.LeadHandoff == nil {
			t.Fatalf("roster as %s: status %d, want a pending handoff on it; body %s", actor, status, body)
		}
		return *roster.LeadHandoff
	}
	answer := func(actor, step string, handoff int64, header http.Header) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/projects/handoff/lead-handoff/"+step,
			bytes.NewReader(mustJSON(t, model.LeadHandoffStepInput{Handoff: handoff})))
		if err != nil {
			t.Fatal(err)
		}
		req.Header = header.Clone()
		req.Header.Set("Content-Type", "application/json")
		if actor != "" {
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			req.Header.Set("X-Requested-With", "lode-web")
			req.AddCookie(&http.Cookie{Name: "wl_session", Value: sessions[actor]})
		}
		resp, err := noRedirect.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}
	take := func(actor, step string, handoff int64, wantState string) {
		t.Helper()
		status, body := answer(actor, step, handoff, http.Header{})
		var got model.LeadHandoff
		if err := json.Unmarshal([]byte(body), &got); err != nil || status != http.StatusOK || got.State != wantState {
			t.Fatalf("%s as %s: status %d, body %s; want 200 and state %q", step, actor, status, body, wantState)
		}
	}
	wantLead := func(actor string) {
		t.Helper()
		members, _, err := admin.ListCrew(ctx, "handoff")
		if err != nil {
			t.Fatalf("list crew: %v", err)
		}
		for _, m := range members {
			if m.Lead != (m.Actor == actor) {
				t.Fatalf("lead of %s = %v, want %s to be the only lead", m.Actor, m.Lead, actor)
			}
		}
	}

	// 1. Lucy hands over to Mo. The lead stays hers until both have accepted.
	first, _, err := admin.RequestLeadHandoff(ctx, "handoff", "mo")
	if err != nil {
		t.Fatalf("request the handoff: %v", err)
	}
	token := http.Header{"Authorization": {"Bearer " + bootstrapToken}}
	if status, body := answer("", "accept", first.ID, token); status != http.StatusForbidden {
		t.Errorf("accept with a token: status %d, body %s; want 403", status, body)
	}
	if offer := shownTo("eddie"); offer.Accept.Allowed || offer.Accept.Reason == "" || !offer.Authorize.Allowed {
		t.Errorf("offers to the editor = %+v, %+v; want authorize, and a reason why not accept", offer.Accept, offer.Authorize)
	}
	take("lucy", "accept", shownTo("lucy").ID, "pending")
	wantLead("lucy")
	if offer := shownTo("mo").Accept; !offer.Allowed || !offer.Completes {
		t.Errorf("offer to the next lead = %+v, want one that completes the handoff", offer)
	}
	take("mo", "accept", first.ID, "completed")
	wantLead("mo")

	// 2. Mo is asked to hand it back, and does not answer. An editor and a
	// science lead stand in for him.
	second, _, err := admin.RequestLeadHandoff(ctx, "handoff", "lucy")
	if err != nil {
		t.Fatalf("request the second handoff: %v", err)
	}
	if status, body := answer("lucy", "accept", first.ID, http.Header{}); status != http.StatusConflict {
		t.Errorf("accept the handoff that is over: status %d, body %s; want 409", status, body)
	}
	take("lucy", "accept", second.ID, "pending")
	take("eddie", "authorize", second.ID, "pending")
	wantLead("mo")
	take("sci", "authorize", second.ID, "completed")
	wantLead("lucy")

	// 3. The log has every act, and says when the lead moved.
	for typ, want := range map[string]int{
		"crew.lead_handoff_requested": 2, "crew.lead_handoff_accepted": 2,
		"crew.lead_handoff_authorized": 1, "crew.lead_changed": 2,
	} {
		if got := pollEventListE2E(t, ctx, admin, model.EventListParams{Type: typ}, want); len(got) != want {
			t.Errorf("%d %s events, want %d", len(got), typ, want)
		}
	}
}
