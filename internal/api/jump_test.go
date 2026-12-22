package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sunstoneinstitute/worklode/internal/api"
)

// GET /api/v1/jump (WL-REQ-1246): the bearer token and the open subject read
// it, entries is never null, and both outcomes are counted.
func TestJump(t *testing.T) {
	t.Parallel()
	st, h, admin, token := newTestServerWithAdmin(t)
	if err := st.CreateProject(t.Context(), "web", "Web app", "WEB"); err != nil {
		t.Fatal(err)
	}

	for _, tok := range []string{token, ""} {
		rr := doReq(t, h, "GET", "/api/v1/jump?q=we", tok, nil)
		want := `{"entries":[{"ref":"WEB","title":"Web app","fill":"WEB-"}]}`
		if rr.Code != http.StatusOK || strings.TrimSpace(rr.Body.String()) != want {
			t.Errorf("token %q: %d %s, want 200 %s", tok, rr.Code, rr.Body.String(), want)
		}
	}
	rr := doReq(t, h, "GET", "/api/v1/jump?q=ZZ", token, nil)
	if got := strings.TrimSpace(rr.Body.String()); rr.Code != http.StatusOK || got != `{"entries":[]}` {
		t.Errorf("no match: %d %s, want 200 with an empty list", rr.Code, got)
	}

	scrape := doReq(t, admin, "GET", "/metrics", "", nil).Body.String()
	for _, want := range []string{
		`worklode_jump_completions_total{outcome="ok",stage="project"} 2`,
		`worklode_jump_completions_total{outcome="empty",stage="project"} 1`,
		`worklode_jump_completions_total{outcome="error",stage="narrowed"} 0`,
	} {
		if !strings.Contains(scrape, want) {
			t.Errorf("metrics missing %q", want)
		}
	}
}

func TestJumpNeedsACredential(t *testing.T) {
	t.Parallel()
	_, h, _ := newTestServerWithConfig(t, api.Config{})
	if rr := doReq(t, h, "GET", "/api/v1/jump?q=", "", nil); rr.Code != http.StatusUnauthorized {
		t.Errorf("no credential: %d %s, want 401", rr.Code, rr.Body.String())
	}
}
