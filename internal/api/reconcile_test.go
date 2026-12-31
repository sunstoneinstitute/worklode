package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

func TestWhoami(t *testing.T) {
	t.Parallel()
	_, h, token := newTestServer(t)

	rec := doReq(t, h, http.MethodGet, "/api/v1/whoami", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("whoami: %d %s", rec.Code, rec.Body.String())
	}
	var got struct {
		ID    string `json:"id"`
		Kind  string `json:"kind"`
		Name  string `json:"name"`
		Admin bool   `json:"admin"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.ID == "" || got.Kind == "" || got.Name == "" || !got.Admin {
		t.Fatalf("whoami = %+v; want the bootstrap admin actor", got)
	}
}

func TestWhoamiRequiresAuth(t *testing.T) {
	t.Parallel()
	// A closed instance: WL-1115 gives a non-bearer /api/v1 request the open
	// subject on a WebOpen instance, which this test must not get.
	_, h, _ := newTestServerWithConfig(t, api.Config{})
	if rec := doReq(t, h, http.MethodGet, "/api/v1/whoami", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no token: %d; want 401", rec.Code)
	}
}

// TestWhoamiNonAdmin: permWhoAmI is granted to {RoleUser, RoleAdmin}, not
// admin-only — a non-admin token must still get 200 with admin: false, not
// 403.
func TestWhoamiNonAdmin(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	nonAdmin := makeNonAdminToken(t, st, h, token)

	rec := doReq(t, h, http.MethodGet, "/api/v1/whoami", nonAdmin, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("whoami: %d %s", rec.Code, rec.Body.String())
	}
	var got struct {
		ID    string `json:"id"`
		Kind  string `json:"kind"`
		Admin bool   `json:"admin"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.ID != "dev" || got.Kind != "human" || got.Admin {
		t.Fatalf("whoami = %+v; want the non-admin dev actor with admin: false", got)
	}
}

func TestReconcileReplaysIgnoredEvents(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	// Delivery recorded before mapping...
	seedGitHubEvent(t, st, "d-1", "issues.opened.ignored", `{
		"action": "opened",
		"repository": {"full_name": "acme/app"},
		"issue": {"number": 7, "title": "late", "state": "open", "html_url": "u"}
	}`)
	// ...then the repo is mapped.
	mapRepo(t, h, token, "demo", "WL", "acme/app")

	rec := doReq(t, h, http.MethodPost, "/api/v1/reconcile", token, map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("reconcile: %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		RunID  string `json:"run_id"`
		DryRun bool   `json:"dry_run"`
		Replay struct {
			Candidates int `json:"candidates"`
			Replayed   int `json:"replayed"`
		} `json:"replay"`
		PollSkipped string `json:"poll_skipped"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.RunID == "" || resp.Replay.Replayed != 1 {
		t.Fatalf("response = %+v; want a run id and 1 replayed", resp)
	}
	if resp.PollSkipped == "" {
		t.Fatalf("poll_skipped empty; want the no-github-app explanation")
	}
}

func TestReconcileValidation(t *testing.T) {
	t.Parallel()
	_, h, token := newTestServer(t)
	cases := []struct {
		name string
		body map[string]any
		want int
	}{
		{"repo and task together", map[string]any{"repo": "a/b", "task": "WL-1"}, http.StatusUnprocessableEntity},
		{"bad since", map[string]any{"since": "yesterday-ish"}, http.StatusUnprocessableEntity},
		{"duration since", map[string]any{"since": "720h", "dry_run": true}, http.StatusOK},
		{"rfc3339 since", map[string]any{"since": "2026-07-01T00:00:00Z", "dry_run": true}, http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if rec := doReq(t, h, http.MethodPost, "/api/v1/reconcile", token, tc.body); rec.Code != tc.want {
				t.Fatalf("%s: %d %s; want %d", tc.name, rec.Code, rec.Body.String(), tc.want)
			}
		})
	}
}

func TestReconcileRequiresAdmin(t *testing.T) {
	t.Parallel()
	st, h, token := newTestServer(t)
	nonAdmin := makeNonAdminToken(t, st, h, token)
	if rec := doReq(t, h, http.MethodPost, "/api/v1/reconcile", nonAdmin, map[string]any{}); rec.Code != http.StatusForbidden {
		t.Fatalf("non-admin: %d; want 403", rec.Code)
	}
}

// TestReconcilePollSkippedWithoutApp: with no GitHub App configured the
// endpoint still runs replay and says why polling did not happen. The poll
// behavior itself is covered in internal/reconcile; this asserts the wiring
// branch only.
func TestReconcilePollSkippedWithoutApp(t *testing.T) {
	t.Parallel()
	_, h, token := newTestServer(t)
	rec := doReq(t, h, http.MethodPost, "/api/v1/reconcile", token, map[string]any{"dry_run": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("reconcile: %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Replay      json.RawMessage `json:"replay"`
		Poll        json.RawMessage `json:"poll"`
		PollSkipped string          `json:"poll_skipped"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if string(resp.Poll) != "null" || resp.PollSkipped == "" {
		t.Fatalf("poll = %s, skipped = %q; want null + an explanation", resp.Poll, resp.PollSkipped)
	}
	// The skip must not take engine 1 down with it.
	if len(resp.Replay) == 0 || string(resp.Replay) == "null" {
		t.Fatalf("replay = %s; want engine 1 to have run anyway", resp.Replay)
	}
	// The reason names the config gap, not an unimplemented feature.
	if !strings.Contains(resp.PollSkipped, "github app") {
		t.Fatalf("poll_skipped = %q; want the missing GitHub App named", resp.PollSkipped)
	}
}

// seedGitHubEvent records one github event with a nil apply (applied_at NULL).
func seedGitHubEvent(t *testing.T, st *store.Store, externalID, typ, payload string) {
	t.Helper()
	if _, _, err := st.RecordEvent(context.Background(), "github", externalID, typ,
		[]byte(payload), nil); err != nil {
		t.Fatalf("seed event %s: %v", externalID, err)
	}
}

// makeNonAdminToken creates a non-admin actor and mints a token for it via
// the admin API.
func makeNonAdminToken(t *testing.T, st *store.Store, h http.Handler, adminToken string) string {
	t.Helper()
	rec := doReq(t, h, http.MethodPost, "/api/v1/actors", adminToken,
		map[string]any{"id": "dev", "kind": "human", "display_name": "Dev", "admin": false})
	if rec.Code >= 300 {
		t.Fatalf("create actor: %d %s", rec.Code, rec.Body.String())
	}
	rec = doReq(t, h, http.MethodPost, "/api/v1/actors/dev/tokens", adminToken,
		map[string]any{"description": "test"})
	if rec.Code >= 300 {
		t.Fatalf("create token: %d %s", rec.Code, rec.Body.String())
	}
	var tok struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &tok); err != nil || tok.Token == "" {
		t.Fatalf("decode token: %v (%s)", err, rec.Body.String())
	}
	return tok.Token
}

// TestWhoamiGroups: the caller's groups come back as an approval's
// required_role names them, and as an empty list, never null, when there are
// none.
func TestWhoamiGroups(t *testing.T) {
	t.Parallel()
	st, h, admin := newTestServer(t)
	marit := humanToken(t, st, "marit", "", []string{"editors"})
	for _, tc := range []struct{ token, want string }{
		{marit, `"groups":["editors"]`},
		{makeNonAdminToken(t, st, h, admin), `"groups":[]`},
	} {
		rec := doReq(t, h, http.MethodGet, "/api/v1/whoami", tc.token, nil)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), tc.want) {
			t.Errorf("whoami = %d %s; want %s", rec.Code, rec.Body.String(), tc.want)
		}
	}
}
