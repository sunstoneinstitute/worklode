//go:build e2e

// crew_test.go proves the whole Crew journey (spec 029 §6.1, WL-REQ-343)
// end to end, through public surfaces only: the bearer-token API and the
// read-only web UI. It never calls a store writer directly.
package e2e

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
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
// reassigned away, and prove the lead cannot be removed without a handoff,
// which a token can ask for and cancel but never accept.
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

	// --- Step 6: the lead is not removed without a handoff -------------------------------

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

	// --- Step 7: an invited expert joins, and the handoff waits for consent --

	inv, _, err := admin.InviteToCrew(ctx, "crewproj", model.InviteCrewInput{DisplayName: "Dr. Eva Ng", Role: "domain-expert"})
	if err != nil {
		t.Fatalf("invite: %v", err)
	}
	if _, _, err := admin.CreateActor(ctx, model.CreateActorInput{ID: "eva", Kind: "human", DisplayName: "Eva Ng"}); err != nil {
		t.Fatalf("create actor eva: %v", err)
	}
	if _, _, err := admin.LinkCrewInvitation(ctx, "crewproj", strconv.FormatInt(inv.ID, 10), "eva"); err != nil {
		t.Fatalf("link the invitation: %v", err)
	}
	if _, _, err := admin.RequestLeadHandoff(ctx, "crewproj", "eva"); err != nil {
		t.Fatalf("request the handoff: %v", err)
	}
	call := func(method, path string, want int) string {
		t.Helper()
		req, err := http.NewRequest(method, srv.URL+"/api/v1/projects/crewproj"+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+bootstrapToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want {
			t.Fatalf("%s %s = %d, want %d: %s (%v)", method, path, resp.StatusCode, want, body, err)
		}
		return string(body)
	}
	call("POST", "/lead-handoff/accept", http.StatusForbidden)
	call("POST", "/lead-handoff/authorize", http.StatusForbidden)
	history := call("GET", "/crew-history", http.StatusOK)
	for _, line := range []string{"asked to hand the lead from Lucy Lead to Eva Ng", "added Eva Ng (domain-expert), who had been invited",
		"invited Dr. Eva Ng (domain-expert)", "removed Mo Member (member)", "added Lucy Lead (editor) as the lead"} {
		if !strings.Contains(history, line) {
			t.Errorf("crew history lacks %q: %s", line, history)
		}
	}
	if body := call("GET", "/contributors", http.StatusOK); !strings.Contains(body, `"actor":"mo"`) {
		t.Errorf("contributors = %s, want mo, who had a task before leaving", body)
	}
	crew, _, err = admin.ListCrew(ctx, "crewproj")
	if err != nil {
		t.Fatal(err)
	}
	if !findCrewMember(t, crew, "lucy").Lead {
		t.Fatalf("crew = %+v, want lucy leading until both accept", crew)
	}
}
