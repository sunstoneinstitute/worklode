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
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// TestReviewChangeReads reads a change review's diff and blob from the
// repository that has base_ref, and names what is missing when it cannot.
func TestReviewChangeReads(t *testing.T) {
	t.Parallel()
	const sha = "0123456789abcdef0123456789abcdef01234567"
	routes := map[string]string{
		"/repos/acme/c-app/installation":          `{"id":7}`,
		"/repos/acme/a-infra/installation":        `{"id":7}`,
		"/app/installations/7/access_tokens":      `{"token":"ghs_test"}`,
		"/repos/acme/c-app":                       `{"default_branch":"main"}`,
		"/repos/acme/a-infra":                     `{"default_branch":"main"}`,
		"/repos/acme/c-app/compare/main..." + sha: "diff --git a/f.go b/f.go\n",
		"/repos/acme/c-app/contents/f.go":         `{"type":"file","sha":"b10b"}`,
	}
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := routes[r.URL.Path]
		switch {
		case strings.HasSuffix(r.URL.Path, "/broken.go"):
			w.WriteHeader(http.StatusInternalServerError)
		case !ok:
			http.NotFound(w, r)
		default:
			io.WriteString(w, body)
		}
	}))
	t.Cleanup(gh.Close)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	reg := prometheus.NewRegistry()
	st, h, token := newTestServerWithConfig(t, api.Config{WebOpen: true, Metrics: reg,
		GitHubAppID: "1", GitHubAPIForTest: gh.URL,
		GitHubAppPrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))})
	createProject(t, st, "proj")
	docActor(t, st, "a")
	id := createTaskViaAPI(t, h, token, map[string]any{"project": "proj", "title": "t", "priority": "low", "kind": "feature"})["id"].(string)
	if rr := doReq(t, h, "POST", "/api/v1/tasks/"+id+"/reviewers", token, model.SetTaskReviewersInput{Reviewers: []string{"a"}}); rr.Code != http.StatusOK {
		t.Fatalf("set reviewers = %d, body %s", rr.Code, rr.Body.String())
	}
	rr := doReq(t, h, "POST", "/api/v1/reviews", token, model.OpenReviewInput{Task: id, BaseRef: sha, AllowReady: true})
	if rr.Code != http.StatusCreated {
		t.Fatalf("open = %d, body %s", rr.Code, rr.Body.String())
	}
	var rev model.Review
	decodeInto(t, rr, &rev)
	base := fmt.Sprintf("/api/v1/reviews/%d", rev.ID)
	refused := func(h http.Handler, path string, code int, want string) {
		t.Helper()
		if rr := doReq(t, h, "GET", path, token, nil); rr.Code != code || !strings.Contains(rr.Body.String(), want) {
			t.Errorf("GET %s = %d %s, want %d naming %q", path, rr.Code, rr.Body.String(), code, want)
		}
	}
	refused(h, base+"/diff", http.StatusNotFound, "no pull request")

	// Three repositories carry the task and only the last has base_ref. Its
	// pull request has moved on, so no head names it.
	for n, repo := range []string{"acme/a-infra", "acme/b-uninstalled", "acme/c-app"} {
		pr := store.PullRequest{Repo: repo, Number: int64(n + 1), Title: "PR", State: "open", HeadRef: id + "-x",
			HeadSHA: strings.Repeat("f", 40), OpenedAt: time.Now(), UpdatedAt: time.Now()}
		if err := st.Tx(t.Context(), func(tx *sql.Tx) error {
			_, _, err := store.UpsertPR(tx, pr, "")
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	var diff model.ReviewDiff
	rr = doReq(t, h, "GET", base+"/diff", token, nil)
	if decodeInto(t, rr, &diff); rr.Code != http.StatusOK || diff.Repo != "acme/c-app" || diff.Diff != "diff --git a/f.go b/f.go\n" {
		t.Errorf("diff = %d %+v", rr.Code, diff)
	}
	var blob model.ReviewBlob
	rr = doReq(t, h, "GET", base+"/blob?path=f.go", token, nil)
	if decodeInto(t, rr, &blob); rr.Code != http.StatusOK || blob.Repo != "acme/c-app" || blob.SHA != "b10b" {
		t.Errorf("blob = %d %+v", rr.Code, blob)
	}
	for _, op := range []string{"review_diff", "review_blob"} {
		if got := sampleOf(t, reg, "worklode_github_calls_total", "op", op); got != 3 {
			t.Errorf("github calls %s = %v, want one per repository tried", op, got)
		}
	}
	refused(h, base+"/blob?path=gone.go", http.StatusNotFound, "gone.go")
	refused(h, base+"/blob?path=broken.go", http.StatusBadGateway, "github could not be read")
	refused(h, base+"/blob", http.StatusBadRequest, "path is required")

	// A document review has no change, and a server without the App cannot read one.
	spec := createDocViaAPI(t, h, token, model.CreateDocInput{Project: "proj", Kind: "spec", Number: 31, Slug: "031-review", Body: reviewSpecBody})
	setReviewers(t, h, token, spec.ID, []string{"a"})
	var docRev model.Review
	decodeInto(t, doReq(t, h, "POST", "/api/v1/reviews", token, model.OpenReviewInput{Doc: spec.ID}), &docRev)
	refused(h, fmt.Sprintf("/api/v1/reviews/%d/diff", docRev.ID), http.StatusUnprocessableEntity, "is of a doc")
	bare, _, err := api.NewServer(st, api.Config{WebOpen: true})
	if err != nil {
		t.Fatal(err)
	}
	refused(bare, base+"/diff", http.StatusServiceUnavailable, "no GitHub App")
}
