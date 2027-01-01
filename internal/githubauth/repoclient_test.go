package githubauth_test

import (
	"crypto/rand"
	"crypto/rsa"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/githubauth"
)

// newFakeGitHub serves the app-auth routes plus per-path canned JSON bodies.
func newFakeGitHub(t *testing.T, routes map[string]string) *githubauth.AppAuth {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/acme/app/installation":
			io.WriteString(w, `{"id": 42}`)
		case "/app/installations/42/access_tokens":
			io.WriteString(w, `{"token": "inst-token"}`)
		default:
			body, ok := routes[r.URL.Path]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				io.WriteString(w, `{"message":"not found"}`)
				return
			}
			io.WriteString(w, body)
		}
	}))
	t.Cleanup(srv.Close)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return &githubauth.AppAuth{AppID: "1", Key: key, BaseURL: srv.URL}
}

func TestRepoClientPR(t *testing.T) {
	app := newFakeGitHub(t, map[string]string{
		"/repos/acme/app/pulls/12": `{
			"number": 12, "title": "fix", "state": "closed", "merged": true,
			"body": "", "html_url": "u",
			"merge_commit_sha": "2222222222222222222222222222222222222222",
			"merged_at": "2026-07-20T10:00:00Z",
			"created_at": "2026-07-19T09:00:00Z",
			"head": {"ref": "lode/WL-1-fix", "sha": "1111111111111111111111111111111111111111"}
		}`,
	})
	rc, err := app.NewRepoClient(t.Context(), "acme/app")
	if err != nil {
		t.Fatalf("new repo client: %v", err)
	}
	pr, err := rc.PR(t.Context(), 12)
	if err != nil {
		t.Fatalf("PR: %v", err)
	}
	if !pr.Merged || pr.MergeCommitSHA == nil || *pr.MergeCommitSHA != "2222222222222222222222222222222222222222" {
		t.Fatalf("PR = %+v; want merged with a merge sha", pr)
	}
	if pr.HeadRef() != "lode/WL-1-fix" || pr.MergedAt == nil {
		t.Fatalf("PR = %+v; want head ref and merged_at", pr)
	}
}

func TestRepoClientDefaultBranch(t *testing.T) {
	app := newFakeGitHub(t, map[string]string{
		"/repos/acme/app": `{"default_branch": "main"}`,
	})
	rc, err := app.NewRepoClient(t.Context(), "acme/app")
	if err != nil {
		t.Fatalf("new repo client: %v", err)
	}
	branch, err := rc.DefaultBranch(t.Context())
	if err != nil || branch != "main" {
		t.Fatalf("DefaultBranch = %q, %v; want main", branch, err)
	}
}

func TestRepoClientCommitOnBranch(t *testing.T) {
	sha, off := "2222222222222222222222222222222222222222", "3333333333333333333333333333333333333333"
	app := newFakeGitHub(t, map[string]string{
		"/repos/acme/app/compare/" + sha + "...main": `{
			"status": "ahead",
			"base_commit": {"commit": {"committer": {"date": "2026-07-20T10:00:00Z"}}}
		}`,
		"/repos/acme/app/compare/" + off + "...main": `{"status": "diverged"}`,
	})
	rc, err := app.NewRepoClient(t.Context(), "acme/app")
	if err != nil {
		t.Fatalf("new repo client: %v", err)
	}
	on, committed, err := rc.CommitOnBranch(t.Context(), "main", sha)
	if err != nil || !on {
		t.Fatalf("CommitOnBranch(ancestor) = %v, %v; want true", on, err)
	}
	// The committer date rides along on the compare response; the poll
	// engine orders main_commits by it.
	if want := time.Date(2026, 7, 20, 10, 0, 0, 0, time.UTC); !committed.Equal(want) {
		t.Fatalf("CommitOnBranch date = %v; want %v", committed, want)
	}
	on, _, err = rc.CommitOnBranch(t.Context(), "main", off)
	if err != nil || on {
		t.Fatalf("CommitOnBranch(diverged) = %v, %v; want false", on, err)
	}
	// An unknown sha 404s: not on the branch, not an error.
	on, committed, err = rc.CommitOnBranch(t.Context(), "main", "4444444444444444444444444444444444444444")
	if err != nil || on || !committed.IsZero() {
		t.Fatalf("CommitOnBranch(unknown) = %v, %v, %v; want false, zero, nil", on, committed, err)
	}
}

func TestRepoClientReleases(t *testing.T) {
	app := newFakeGitHub(t, map[string]string{
		"/repos/acme/app/releases": `[
			{"tag_name": "v2", "target_commitish": "2222222222222222222222222222222222222222", "published_at": "2026-07-21T00:00:00Z"},
			{"tag_name": "v1", "target_commitish": "main", "published_at": "2026-07-01T00:00:00Z"}
		]`,
	})
	rc, err := app.NewRepoClient(t.Context(), "acme/app")
	if err != nil {
		t.Fatalf("new repo client: %v", err)
	}
	rels, err := rc.Releases(t.Context())
	if err != nil || len(rels) != 2 || rels[0].TagName != "v2" {
		t.Fatalf("Releases = %+v, %v; want 2 releases, v2 first", rels, err)
	}
}

// The open pull requests are read page by page, and the ones at a commit leave out
// those that only contain it.
func TestRepoClientOpenPRs(t *testing.T) {
	page := func(n int) string {
		prs := make([]string, n)
		for i := range prs {
			prs[i] = fmt.Sprintf(`{"number":%d,"state":"open","draft":true,"node_id":"PR_x","auto_merge":null,"base":{"ref":"main"},"head":{"sha":"c0ffee"}}`, i+1)
		}
		return "[" + strings.Join(prs, ",") + "]"
	}
	rc, rec := newRepoFileClient(t, map[string]func(http.ResponseWriter, *http.Request){
		"/repos/acme/app/pulls": func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("page") == "1" {
				io.WriteString(w, page(100))
			} else {
				io.WriteString(w, page(3))
			}
		},
		"/repos/acme/app/commits/c0ffee/pulls": func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `[{"number":1,"state":"open","head":{"sha":"c0ffee"},"auto_merge":{"merge_method":"squash"}},
				{"number":2,"state":"open","head":{"sha":"other"}},{"number":3,"state":"closed","head":{"sha":"c0ffee"}}]`)
		},
		"/repos/acme/app/git/matching-refs/heads/gh-readonly-queue/": func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, `[{"ref":"refs/heads/gh-readonly-queue/main/pr-7-ba5e","object":{"sha":"9ueue","type":"commit"}}]`)
		},
	})
	prs, err := rc.OpenPRs(t.Context())
	if err != nil || len(prs) != 103 {
		t.Fatalf("OpenPRs = %d, %v, want 103", len(prs), err)
	}
	if q := rec.last().query; q.Get("state") != "open" || q.Get("page") != "2" {
		t.Errorf("last query = %v", q)
	}
	if pr := prs[0]; !pr.Draft || pr.Base.Ref != "main" || pr.NodeID != "PR_x" || pr.AutoMergeArmed() || !strings.Contains(string(pr.Raw), `"node_id"`) {
		t.Errorf("pull request = %+v", pr)
	}
	at, err := rc.OpenPRsAt(t.Context(), "c0ffee")
	if err != nil || len(at) != 1 || at[0].Number != 1 || !at[0].AutoMergeArmed() {
		t.Errorf("OpenPRsAt = %+v, %v, want #1 alone, armed", at, err)
	}
	refs, err := rc.QueueRefs(t.Context())
	if err != nil || len(refs) != 1 || refs[0].SHA != "9ueue" || !strings.HasSuffix(refs[0].Ref, "/pr-7-ba5e") {
		t.Errorf("QueueRefs = %+v, %v", refs, err)
	}
}

// TestRepoClientReviews: every page of them, or an error.
func TestRepoClientReviews(t *testing.T) {
	one := `{"user": {"login": "ann", "type": "User"}, "state": "CHANGES_REQUESTED", "submitted_at": "2026-12-01T10:00:00Z"}`
	app := newFakeGitHub(t, map[string]string{
		"/repos/acme/app/pulls/12/reviews": "[" + one + "]",
		"/repos/acme/app/pulls/13/reviews": "[" + strings.Repeat(one+",", 99) + one + "]", // each page is full
	})
	rc, err := app.NewRepoClient(t.Context(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	got, err := rc.Reviews(t.Context(), 12)
	if err != nil || len(got) != 1 || got[0].User.Login != "ann" || got[0].User.Type != "User" ||
		got[0].State != "CHANGES_REQUESTED" || got[0].SubmittedAt.IsZero() {
		t.Errorf("Reviews = %+v, %v", got, err)
	}
	for _, n := range []int64{13, 14} {
		if got, err := rc.Reviews(t.Context(), n); err == nil {
			t.Errorf("Reviews of #%d = %d, want an error", n, len(got))
		}
	}
}

// TestRepoClientMayWrite: who GitHub does not know there may not, and an answer
// without the permission is an error.
func TestRepoClientMayWrite(t *testing.T) {
	routes := map[string]string{"odd": `{}`}
	want := map[string]bool{"admin": true, "write": true, "read": false, "none": false}
	for may := range want {
		routes[may] = `{"permission": "` + may + `"}`
	}
	paths := map[string]string{}
	for login, body := range routes {
		paths["/repos/acme/app/collaborators/"+login+"/permission"] = body
	}
	rc, err := newFakeGitHub(t, paths).NewRepoClient(t.Context(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	want["nobody"] = false
	for login, want := range want {
		if got, err := rc.MayWrite(t.Context(), login); got != want || err != nil {
			t.Errorf("MayWrite(%s) = %v, %v, want %v", login, got, err, want)
		}
	}
	if got, err := rc.MayWrite(t.Context(), "odd"); got || err == nil {
		t.Errorf("MayWrite(odd) = %v, %v, want an error", got, err)
	}
}
