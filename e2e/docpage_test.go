//go:build e2e

// docpage_test.go drives a document's page over public surfaces only: its
// address is the SPA shell with real redirects and 404s in front, and the
// session reads, accepts and publishes over /api/v1 as the page does
// (WL-REQ-1757).
package e2e

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/oidc/oidctest"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

func TestWebAppDocumentPage(t *testing.T) {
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
	if _, _, err := admin.CreateProject(ctx, model.CreateProjectInput{ID: "web", Name: "Web Project", Key: "WEB"}); err != nil {
		t.Fatalf("create project: %v", err)
	}
	session := webSession(t, srv.URL, iss, "alice")

	// call is a request as the app sends it, want its status.
	call := func(method, path, body string, want int, into any) http.Header {
		t.Helper()
		req, err := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatalf("build %s %s: %v", method, path, err)
		}
		req.Header.Set("Cookie", "wl_session="+session)
		if method != http.MethodGet {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("X-Requested-With", "lode-web")
			req.Header.Set("Sec-Fetch-Site", "same-origin")
		}
		resp, err := noRedirect.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != want {
			t.Fatalf("%s %s = %d, want %d (body %.300s)", method, path, resp.StatusCode, want, b)
		}
		if resp.StatusCode == http.StatusOK && !strings.HasPrefix(path, "/api/") && !isAppShell(string(b)) {
			t.Fatalf("%s is not the web app's shell: %.300s", path, b)
		}
		if into != nil {
			if err := json.Unmarshal(b, into); err != nil {
				t.Fatalf("decode %s: %v", path, err)
			}
		}
		return resp.Header
	}
	create := func(kind, slug, body string) {
		t.Helper()
		b, err := json.Marshal(model.CreateDocInput{Project: "web", Kind: kind, Number: 1, Slug: slug, Body: model.Markdown(body)})
		if err != nil {
			t.Fatalf("encode %s: %v", slug, err)
		}
		call(http.MethodPost, "/api/v1/docs", string(b), http.StatusCreated, nil)
	}
	create("spec", "rules", "# Rules\n\n## 1. First {#sec-1}\n\nSee WEB-PLAN-1.\n")
	create("plan", "work", "# Work\n\n## Tasks\n\n### Task 1 — Do it\n\n```yaml\nkind: chore\n```\n\nThe work.\n")

	// The page, its version page and its editor are the app; a wrong kind,
	// the row id and the ref lead to the page.
	for _, path := range []string{"/projects/web/spec/1", "/projects/web/spec/1/1", "/projects/web/plan/1", "/projects/web/plan/1/edit"} {
		call(http.MethodGet, path, "", http.StatusOK, nil)
	}
	call(http.MethodGet, "/projects/web/spec/9", "", http.StatusNotFound, nil)
	call(http.MethodGet, "/projects/web/spec/1/9", "", http.StatusNotFound, nil)

	var page model.DocPage
	read := func(kind string) {
		t.Helper()
		page = model.DocPage{}
		call(http.MethodGet, "/api/v1/docs/page?project=web&number=1&kind="+kind, "", http.StatusOK, &page)
	}
	read("spec")
	if len(page.Text.Sections) != 1 || page.Text.Sections[0].Anchor != "sec-1" {
		t.Fatalf("spec text = %+v, want its one section", page.Text)
	}
	if loc := call(http.MethodGet, "/docs/WEB-SPEC-1", "", http.StatusFound, nil).Get("Location"); loc != page.Path {
		t.Errorf("/docs/WEB-SPEC-1 leads to %q, want %q", loc, page.Path)
	}

	// Its owner accepts the plan, then publishes a draft task added to it.
	read("plan")
	if page.Accept == nil || !page.Accept.Allowed || page.Publish != nil {
		t.Fatalf("draft plan: accept %+v, publish %+v; want its owner to accept first", page.Accept, page.Publish)
	}
	plan := strconv.FormatInt(page.ID, 10)
	call(http.MethodPost, "/api/v1/docs/"+plan+"/accept", `{}`, http.StatusOK, nil)
	var draft model.Task
	call(http.MethodPost, "/api/v1/tasks", `{"project":"web","title":"Later","kind":"chore","priority":"low","draft":true}`, http.StatusCreated, &draft)
	call(http.MethodPatch, "/api/v1/tasks/"+draft.ID, `{"plan":"WEB-PLAN-1"}`, http.StatusOK, nil)
	read("plan")
	if page.Status != "accepted" || page.Accept != nil || page.Publish == nil || !page.Publish.Allowed || len(page.Publish.Tasks) != 1 {
		t.Fatalf("accepted plan: %s, accept %+v, publish %+v; want one task to publish", page.Status, page.Accept, page.Publish)
	}
	if task := page.Text.Sections[1].Task; task == "" || task == draft.ID {
		t.Errorf("the plan's own task shows as %q, want the one accepting minted", task)
	}
	call(http.MethodPost, "/api/v1/projects/web/tasks/publish", `{"plan":`+plan+`}`, http.StatusOK, nil)
	read("plan")
	if page.Publish != nil {
		t.Errorf("published plan still offers %+v", page.Publish)
	}
	call(http.MethodGet, "/api/v1/tasks/"+draft.ID, "", http.StatusOK, &draft)
	if draft.State != "ready" {
		t.Errorf("task %s is %s after publishing, want ready", draft.ID, draft.State)
	}
}
