package api_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"database/sql"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// TestReviewGateRoutes: reading a gated change pull request by pull request, and
// who may decide it over HTTP (WL-REQ-1777, WL-RULE-1321).
func TestReviewGateRoutes(t *testing.T) {
	t.Parallel()
	shaA, shaB := strings.Repeat("a", 40), strings.Repeat("b", 40)
	var headA atomic.Value
	headA.Store(shaA)
	var filesDown, tooLarge atomic.Bool
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pr := func(n int, sha string) string {
			return fmt.Sprintf(`{"number":%d,"state":"open","changed_files":1,"head":{"ref":"x","sha":%q},"base":{"ref":"main"}}`, n, sha)
		}
		switch r.URL.Path {
		case "/repos/acme/a/installation", "/repos/acme/b/installation":
			io.WriteString(w, `{"id":7}`)
		case "/app/installations/7/access_tokens":
			io.WriteString(w, `{"token":"ghs_test"}`)
		case "/repos/acme/a/pulls/1":
			io.WriteString(w, pr(1, headA.Load().(string)))
		case "/repos/acme/b/pulls/2":
			io.WriteString(w, pr(2, shaB))
		case "/repos/acme/a/pulls/1/files":
			if filesDown.Load() {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			io.WriteString(w, `[{"filename":"docs/a.md","status":"modified"}]`)
		case "/repos/acme/b/pulls/2/files":
			io.WriteString(w, `[{"filename":"deploy/base/migrations/NEW-x.up.sql","status":"added"}]`)
		case "/repos/acme/a/compare/main..." + shaA:
			if tooLarge.Load() {
				w.WriteHeader(http.StatusNotAcceptable)
				return
			}
			io.WriteString(w, "diff of a")
		case "/repos/acme/b/compare/release..." + shaB:
			io.WriteString(w, "diff of b")
		case "/repos/acme/b/contents/f.go":
			fmt.Fprintf(w, `{"type":"file","sha":"blob at %s"}`, r.URL.Query().Get("ref"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(gh.Close)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	reg := prometheus.NewRegistry()
	st, h, token := newTestServerWithConfig(t, api.Config{WebOpen: true, Metrics: reg, GitHubAppID: "1", GitHubAPIForTest: gh.URL,
		GitHubAppPrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))})
	createProject(t, st, "proj")
	kim := docActor(t, st, "kim")
	bot := seedActor(t, st, "bot", "agent", "bot", false)
	mcp, err := st.CreateToken(t.Context(), "kim", store.MCPTokenDescription, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{"acme/a", "acme/b"} {
		if err := st.AddRepo(t.Context(), "proj", repo); err != nil {
			t.Fatal(err)
		}
	}
	patch := func(settings map[string]any, code int) {
		t.Helper()
		if rr := doReq(t, h, "PATCH", "/api/v1/projects/proj/settings", token, settings); rr.Code != code {
			t.Fatalf("set %v = %d %s, want %d", settings, rr.Code, rr.Body.String(), code)
		}
	}
	patch(map[string]any{"review_agent": "kim"}, http.StatusUnprocessableEntity)
	patch(map[string]any{"review_gate": "always"}, http.StatusUnprocessableEntity)
	patch(map[string]any{"review_gate": "enforce", "review_agent": "bot"}, http.StatusOK)

	task := createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "t", "priority": "low", "kind": "feature"})["id"].(string)
	put := func(repo string, n int64, sha, base string) {
		t.Helper()
		if err := st.Tx(t.Context(), func(tx *sql.Tx) error {
			_, _, err := store.UpsertPR(tx, store.PullRequest{Repo: repo, Number: n, State: "open", HeadRef: task + "-x",
				HeadSHA: sha, BaseRef: base, UpdatedAt: time.Now()}, "")
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	put("acme/a", 1, shaA, "main")
	put("acme/b", 2, shaB, "release")
	if rr := doReq(t, h, "POST", "/api/v1/tasks/"+task+"/reviewers", token, model.SetTaskReviewersInput{Reviewers: []string{"kim"}}); rr.Code != http.StatusOK {
		t.Fatalf("set reviewers = %d %s", rr.Code, rr.Body.String())
	}
	var rev model.Review
	rr := doReq(t, h, "POST", "/api/v1/reviews", token, model.OpenReviewInput{Task: task, BaseRef: shaA, AllowReady: true})
	if decodeInto(t, rr, &rev); rr.Code != http.StatusCreated || len(rev.Pulls) != 2 || rev.Gate == nil || rev.Gate.State != "missing" {
		t.Fatalf("open = %d %+v", rr.Code, rev)
	}
	base := fmt.Sprintf("/api/v1/reviews/%d", rev.ID)
	want := func(method, path, tok string, body any, code int, text string) {
		t.Helper()
		if rr := doReq(t, h, method, base+path, tok, body); rr.Code != code || !strings.Contains(rr.Body.String(), text) {
			t.Errorf("%s %s = %d %s, want %d with %q", method, path, rr.Code, rr.Body.String(), code, text)
		}
	}

	want("GET", "/diff?repo=acme/a&number=1", kim, nil, http.StatusOK, `"diff of a"`)
	want("GET", "/diff?repo=acme/b&number=2", kim, nil, http.StatusOK, shaB)
	want("GET", "/blob?repo=acme/b&number=2&path=f.go", kim, nil, http.StatusOK, "blob at "+shaB)
	want("GET", "/diff?repo=acme/b", kim, nil, http.StatusBadRequest, "together")
	want("GET", "/blob?number=2&path=f.go", kim, nil, http.StatusBadRequest, "together")
	want("GET", "/diff?repo=acme/a&number=2", kim, nil, http.StatusNotFound, "acme/a#2")
	want("GET", "/diff?repo=other/repo&number=1", kim, nil, http.StatusNotFound, "other/repo#1")
	tooLarge.Store(true)
	want("GET", "/diff?repo=acme/a&number=1", kim, nil, http.StatusRequestEntityTooLarge, "too large")
	put("acme/b", 2, shaB, "main")

	round := func(verdict, client string, sha string) model.ReviewRoundInput {
		return model.ReviewRoundInput{Verdict: verdict, Client: client, Heads: []model.ReviewHead{
			{Repo: "acme/a", Number: 1, HeadSHA: sha, BaseRef: "main"}, {Repo: "acme/b", Number: 2, HeadSHA: shaB, BaseRef: "main"}}}
	}
	refused := func(reason string, n float64) {
		t.Helper()
		if got := sampleWith(t, reg, "worklode_review_rounds_refused_total", map[string]string{"reason": reason}); got != n {
			t.Errorf("worklode_review_rounds_refused_total{%s} = %v, want %v", reason, got, n)
		}
	}
	want("POST", "/rounds", bot, round("approved", "agent", shaB), http.StatusConflict, "")
	refused("heads", 1)
	headA.Store(shaB) // GitHub has a push Worklode has not heard of
	want("POST", "/rounds", bot, round("approved", "agent", shaA), http.StatusConflict, "another head")
	refused("heads", 2)
	headA.Store(shaA)
	filesDown.Store(true)
	want("POST", "/rounds", bot, round("approved", "agent", shaA), http.StatusBadGateway, "github could not be read")
	refused("files", 1)
	filesDown.Store(false)

	// A person's MCP token is an agent's hand, and so is a client that says so.
	want("POST", "/rounds", mcp, round("approved", "web", shaA), http.StatusForbidden, "")
	want("POST", "/rounds", kim, round("approved", "agent", shaA), http.StatusForbidden, "")
	refused("reviewer", 2)
	want("POST", "/rounds", bot, round("approved", "agent", shaA), http.StatusCreated, "a database migration")
	var got model.Review
	if decodeInto(t, doReq(t, h, "GET", base, kim, nil), &got); got.Gate.State != "needs_person" || got.State != "open" {
		t.Errorf("after the agent approved: %+v", got.Gate)
	}
	for tok, waits := range map[string]bool{kim: true, bot: false, mcp: false} {
		var list []model.Review
		rr := doReq(t, h, "GET", "/api/v1/reviews?waiting=true&open=true", tok, nil)
		if decodeInto(t, rr, &list); rr.Code != http.StatusOK || (len(list) == 1) != waits {
			t.Errorf("waiting = %d %s, want listed = %v", rr.Code, rr.Body.String(), waits)
		}
	}
	want("POST", "/rounds", kim, round("approved", "web", shaA), http.StatusCreated, `"approved"`)

	// Why it has not merged is in the review and in the list.
	next := time.Now().Add(time.Hour)
	if err := st.SettleLanding(t.Context(), store.GateLanding{Repo: "acme/a", Number: 1, HeadSHA: shaA, BaseRef: "main"},
		"merge", "refused", "It has merge conflicts", &next); err != nil {
		t.Fatal(err)
	}
	want("GET", "", kim, nil, http.StatusOK, `"landing":"It has merge conflicts"`)
	if rr := doReq(t, h, "GET", "/api/v1/reviews?open=true", kim, nil); strings.Count(rr.Body.String(), `"landing":`) != 1 {
		t.Errorf("list = %d %s, want one landing", rr.Code, rr.Body.String())
	}
}
