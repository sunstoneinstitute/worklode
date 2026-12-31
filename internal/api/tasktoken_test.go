package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// mintTaskToken drives POST /api/v1/tasks/{id}/tokens and fails the test on
// anything but 201.
func mintTaskToken(t *testing.T, h http.Handler, token, taskID string, body any) model.TaskTokenResponse {
	t.Helper()
	rr := doReq(t, h, "POST", "/api/v1/tasks/"+taskID+"/tokens", token, body)
	if rr.Code != http.StatusCreated {
		t.Fatalf("mint task token status = %d, body %s", rr.Code, rr.Body.String())
	}
	var resp model.TaskTokenResponse
	decodeInto(t, rr, &resp)
	return resp
}

func TestMintTaskTokenDefaults(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	task := createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "T", "priority": "high", "kind": "feature"})
	id := task["id"].(string)

	resp := mintTaskToken(t, h, token, id, nil)
	if resp.Actor != "sandbox" {
		t.Fatalf("actor = %q, want sandbox (auto-provisioned default)", resp.Actor)
	}
	if resp.Task != id {
		t.Fatalf("task = %q, want %q", resp.Task, id)
	}
	if !strings.HasPrefix(resp.Token, "wl_") {
		t.Fatalf("token %q lacks wl_ prefix", resp.Token)
	}
	if resp.ExpiresAt.IsZero() {
		t.Fatal("expires_at is zero; want the lease-TTL default")
	}

	// The sandbox actor now exists, as a non-admin agent.
	a, err := st.GetActor(t.Context(), "sandbox")
	if err != nil {
		t.Fatalf("GetActor sandbox: %v", err)
	}
	if a.Kind != "agent" || a.Admin {
		t.Fatalf("sandbox actor kind=%q admin=%v; want agent, non-admin", a.Kind, a.Admin)
	}
}

func TestMintTaskTokenRefusals(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	task := createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "T", "priority": "high", "kind": "feature"})
	id := task["id"].(string)

	// Unknown task.
	if rr := doReq(t, h, "POST", "/api/v1/tasks/WL-9999/tokens", token, nil); rr.Code != http.StatusNotFound {
		t.Fatalf("unknown task: status = %d, want 404", rr.Code)
	}
	// Unknown actor.
	rr := doReq(t, h, "POST", "/api/v1/tasks/"+id+"/tokens", token, model.TaskTokenInput{Actor: "nobody"})
	if rr.Code != http.StatusNotFound {
		t.Fatalf("unknown actor: status = %d, want 404", rr.Code)
	}
	// TTL beyond the 24h cap.
	rr = doReq(t, h, "POST", "/api/v1/tasks/"+id+"/tokens", token, model.TaskTokenInput{TTLSeconds: 25 * 3600})
	if rr.Code != http.StatusUnprocessableEntity {
		t.Fatalf("over-long ttl: status = %d, want 422", rr.Code)
	}
}

// TestMintTaskTokenActors: a task token acts for its minter or for an agent.
func TestMintTaskTokenActors(t *testing.T) {
	t.Parallel()
	st, h, admin := newTestServer(t)
	createProject(t, st, "proj")
	tokens := map[string]string{
		"ana":  seedActor(t, st, "ana", "human", "Ana", false),
		"bot":  seedActor(t, st, "bot", "agent", "Bot", false),
		"root": seedActor(t, st, "root-human", "human", "Root", true),
	}
	seedActor(t, st, "bo", "human", "Bo", false)
	seedActor(t, st, "bot2", "agent", "Second bot", false)
	seedActor(t, st, "chief", "agent", "Chief bot", true)
	seedActor(t, st, "mill", "service", "Mill", false)
	id := createTaskViaAPI(t, h, admin, map[string]any{"project": "proj", "title": "T", "priority": "high", "kind": "feature"})["id"].(string)

	for _, tc := range []struct {
		caller, actor string
		want          int
	}{
		{"ana", "", http.StatusCreated},
		{"ana", "ana", http.StatusCreated},
		{"ana", "bot", http.StatusCreated},
		{"bot", "bot", http.StatusCreated},
		{"bot", "bot2", http.StatusCreated},
		{"root", "chief", http.StatusCreated},
		{"ana", "bo", http.StatusForbidden},
		{"ana", "root-human", http.StatusForbidden},
		{"ana", "mill", http.StatusForbidden},
		{"ana", "chief", http.StatusForbidden},
		{"bot", "ana", http.StatusForbidden},
		{"root", "ana", http.StatusForbidden},
	} {
		rr := doReq(t, h, "POST", "/api/v1/tasks/"+id+"/tokens", tokens[tc.caller], model.TaskTokenInput{Actor: tc.actor})
		if rr.Code != tc.want {
			t.Errorf("%s mints for %q = %d, want %d: %s", tc.caller, tc.actor, rr.Code, tc.want, rr.Body.String())
			continue
		}
		if tc.want == http.StatusForbidden && !strings.Contains(rr.Body.String(), "a task token acts for you or for an agent") {
			t.Errorf("%s mints for %q says %s", tc.caller, tc.actor, rr.Body.String())
		}
	}
}

// TestMintTaskTokenDefaultIsAnAgent: a person whose id is the default agent's
// name is no agent.
func TestMintTaskTokenDefaultIsAnAgent(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	seedActor(t, st, "sandbox", "human", "Sandra Box", false)
	id := createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "T", "priority": "high", "kind": "feature"})["id"].(string)
	if rr := doReq(t, h, "POST", "/api/v1/tasks/"+id+"/tokens", token, nil); rr.Code != http.StatusForbidden {
		t.Fatalf("mint for a person called sandbox = %d, want 403: %s", rr.Code, rr.Body.String())
	}
}

// TestTaskTokenScope is the WL-REQ-48 narrowing: a task-scoped token reaches
// its own task's routes and the unbound worker surface, and nothing else.
func TestTaskTokenScope(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	createProject(t, st, "proj")
	mine := createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Mine", "priority": "high", "kind": "feature"})["id"].(string)
	other := createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "Other", "priority": "high", "kind": "feature"})["id"].(string)
	scoped := mintTaskToken(t, h, token, mine, nil).Token

	// Bound route, matching task: allowed.
	if rr := doReq(t, h, "GET", "/api/v1/tasks/"+mine, scoped, nil); rr.Code != http.StatusOK {
		t.Fatalf("own task read: status = %d, body %s", rr.Code, rr.Body.String())
	}
	// Bound route, another task: refused.
	rr := doReq(t, h, "GET", "/api/v1/tasks/"+other, scoped, nil)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("other task read: status = %d, want 403", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), "scoped to task "+mine) {
		t.Fatalf("refusal body %q does not name the bound task", rr.Body.String())
	}
	// Unmarked route (mint another task token): refused even for its own task.
	if rr := doReq(t, h, "POST", "/api/v1/tasks/"+mine+"/tokens", scoped, nil); rr.Code != http.StatusForbidden {
		t.Fatalf("mint via task token: status = %d, want 403", rr.Code)
	}
	// Unmarked admin route: refused before permission is even weighed.
	if rr := doReq(t, h, "POST", "/api/v1/actors/sandbox/tokens", scoped, nil); rr.Code != http.StatusForbidden {
		t.Fatalf("actor token mint via task token: status = %d, want 403", rr.Code)
	}
	// Steering instructions are operator writes onto a task: a task-scoped
	// token must not message its own task, bound route or not.
	if rr := doReq(t, h, "POST", "/api/v1/tasks/"+mine+"/instructions", scoped, model.InstructionInput{Body: "do X"}); rr.Code != http.StatusForbidden {
		t.Fatalf("instruction enqueue via task token: status = %d, want 403", rr.Code)
	}
	// Claim is guarded, not guardedAny: a task-scoped token must not drain
	// instructions queued for other tasks the same actor also leases.
	if rr := doReq(t, h, "POST", "/api/v1/instructions/claim", scoped, nil); rr.Code != http.StatusForbidden {
		t.Fatalf("instruction claim via task token: status = %d, want 403", rr.Code)
	}
	// Unbound worker surface (taskScopeAny): allowed.
	if rr := doReq(t, h, "GET", "/api/v1/tasks?project=proj", scoped, nil); rr.Code != http.StatusOK {
		t.Fatalf("task list: status = %d, body %s", rr.Code, rr.Body.String())
	}
	if rr := doReq(t, h, "GET", "/api/v1/whoami", scoped, nil); rr.Code != http.StatusOK {
		t.Fatalf("whoami: status = %d, body %s", rr.Code, rr.Body.String())
	}
	_ = st
}

func TestTaskTokenMetric(t *testing.T) {
	t.Parallel()
	st, main, admin, token := newTestServerWithAdmin(t)
	createProject(t, st, "proj")
	id := createTaskViaAPI(t, main, token, map[string]any{"project": "proj", "title": "T", "priority": "high", "kind": "feature"})["id"].(string)
	mintTaskToken(t, main, token, id, nil)

	rr := doReq(t, admin, "GET", "/metrics", "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("metrics status = %d", rr.Code)
	}
	if !strings.Contains(rr.Body.String(), `worklode_task_tokens_total{outcome="ok"} 1`) {
		t.Fatal("worklode_task_tokens_total ok=1 not found in /metrics")
	}
}
