//go:build e2e

// jump_test.go drives the jump box's completion route (WL-REQ-1246) with a
// web session, and follows a returned entry to its page.
package e2e

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/oidc/oidctest"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

func TestJumpBoxCompletion(t *testing.T) {
	ctx := t.Context()
	iss := oidctest.NewIssuer(t)
	handler, _, err := api.NewServer(store.OpenTestStore(t), api.Config{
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
	if _, _, err := admin.CreateProject(ctx, model.CreateProjectInput{ID: "web", Name: "Web Project", Key: "WEB"}); err != nil {
		t.Fatalf("create project: %v", err)
	}
	if status := postJSON(t, srv.URL+"/api/v1/tasks", bootstrapToken,
		map[string]any{"project": "web", "title": "Find me", "priority": "medium", "kind": "feature"}, nil); status != http.StatusCreated {
		t.Fatalf("create task: status %d", status)
	}

	session := webSession(t, srv.URL, iss, "alice")
	get := func(path string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(&http.Cookie{Name: "wl_session", Value: session})
		resp, err := noRedirect.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp, string(body)
	}

	resp, body := get("/api/v1/jump?q=WEB-")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("jump = %d, body %s", resp.StatusCode, body)
	}
	var got model.JumpResponse
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("decode: %v (body %s)", err, body)
	}
	if len(got.Entries) != 1 || got.Entries[0].Title != "Find me" {
		t.Fatalf("entries = %+v, want the one task", got.Entries)
	}

	resp, body = get("/" + got.Entries[0].Ref)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") == "" {
		t.Errorf("GET /%s = %d Location %q, want a redirect (body %s)",
			got.Entries[0].Ref, resp.StatusCode, resp.Header.Get("Location"), body)
	}
}
