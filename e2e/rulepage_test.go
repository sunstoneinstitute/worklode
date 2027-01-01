//go:build e2e

// rulepage_test.go drives a rule's page over public surfaces only: its
// address is the SPA shell with a real 404 and the ref redirect in front, and
// the session reads and accepts the rule over /api/v1 as the page does
// (WL-REQ-1756). A definition's term page works the same way.
package e2e

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/oidc/oidctest"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

func TestWebAppRulePage(t *testing.T) {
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

	call(http.MethodPost, "/api/v1/rules", `{"project":"web","kind":"requirement","heading":"First","body":"See WEB-REQ-1."}`, http.StatusCreated, nil)
	call(http.MethodPost, "/api/v1/rules/WEB-REQ-1/accept", `{}`, http.StatusOK, nil)
	call(http.MethodPut, "/api/v1/rules/WEB-REQ-1", `{"heading":"Second","body":"Changed."}`, http.StatusOK, nil)

	// The page and its version page, and the ref that leads to them.
	call(http.MethodGet, "/projects/web/rule/1", "", http.StatusOK, nil)
	call(http.MethodGet, "/projects/web/rule/1/1", "", http.StatusOK, nil)
	if loc := call(http.MethodGet, "/rules/WEB-REQ-1", "", http.StatusFound, nil).Get("Location"); loc != "/projects/web/rule/1" {
		t.Errorf("/rules/WEB-REQ-1 leads to %q", loc)
	}

	// The page lists both versions and opens the first.
	var versions []model.RuleVersion
	call(http.MethodGet, "/api/v1/rules/WEB-REQ-1/versions", "", http.StatusOK, &versions)
	if len(versions) != 2 || versions[1].Heading != "First" || versions[0].Accepted || !versions[1].Accepted {
		t.Fatalf("versions = %+v, want the second, then the first accepted", versions)
	}
	var first model.RuleVersionDetail
	call(http.MethodGet, "/api/v1/rules/WEB-REQ-1/versions/1?as=blocks&reading=true", "", http.StatusOK, &first)
	if len(first.Blocks) != 1 || len(first.Blocks[0].Content) != 3 || first.Blocks[0].Content[1].Href != "/rules/WEB-REQ-1" {
		t.Errorf("version 1's blocks = %+v, want its reference linked", first.Blocks)
	}

	// Its owner may accept the draft, and then there is nothing to accept.
	var rule model.RuleDetail
	call(http.MethodGet, "/api/v1/rules/WEB-REQ-1?as=blocks&reading=true", "", http.StatusOK, &rule)
	if rule.Status != "draft" || rule.Accept == nil || !rule.Accept.Allowed || !rule.Accept.Substantive {
		t.Fatalf("draft = %s, accept %+v; want its owner allowed, also as substantive", rule.Status, rule.Accept)
	}
	// The page compares the draft with this version (WL-REQ-1912)
	if rule.LastAcceptedVersion != 1 {
		t.Errorf("last accepted version = %d, want 1", rule.LastAcceptedVersion)
	}
	call(http.MethodPost, "/api/v1/rules/WEB-REQ-1/accept", `{"substantive":true}`, http.StatusOK, nil)
	rule = model.RuleDetail{}
	call(http.MethodGet, "/api/v1/rules/WEB-REQ-1", "", http.StatusOK, &rule)
	if rule.Status != "accepted" || rule.Accept != nil || rule.LastAcceptedVersion != 2 {
		t.Errorf("after accepting: %s, accept %+v, last accepted version %d", rule.Status, rule.Accept, rule.LastAcceptedVersion)
	}

	// A definition is also its term's page, and an unknown term is a real 404 (WL-REQ-1368).
	call(http.MethodPost, "/api/v1/rules", `{"project":"web","kind":"definition","heading":"Sample jar","body":"A jar, see WEB-REQ-1."}`, http.StatusCreated, nil)
	call(http.MethodGet, "/projects/web/term/sample-jar", "", http.StatusOK, nil)
	call(http.MethodGet, "/projects/web/term/no-such-term", "", http.StatusNotFound, nil)
	var term model.TermDetail
	call(http.MethodGet, "/api/v1/projects/web/terms/sample-jar?as=blocks&reading=true", "", http.StatusOK, &term)
	if term.Rule.Ref != "WEB-RULE-2" || term.Instance || len(term.Blocks) != 1 {
		t.Errorf("term = %+v, want the definition's own text", term)
	}
}
