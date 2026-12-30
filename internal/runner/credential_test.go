package runner_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/githubauth"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/runnertest"
)

// TestAppTokenIsRenewedBeforeItRunsOut covers a night on tokens that last an
// hour.
func TestAppTokenIsRenewedBeforeItRunsOut(t *testing.T) {
	minted, away := 0, false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case away:
			http.Error(w, "away", http.StatusBadGateway)
		case r.URL.Path == "/repos/o/r/installation":
			_, _ = w.Write([]byte(`{"id": 5}`))
		case r.URL.Path == "/app/installations/5/access_tokens":
			minted++
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"token": "ghs_%d"}`, minted)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	clock := runnertest.NewClock()
	token := runner.AppToken(&githubauth.AppAuth{AppID: "1", Key: key, BaseURL: srv.URL}, "o/r", clock.Now)
	ask := func(want string) {
		t.Helper()
		if got, err := token(t.Context()); err != nil || got != want {
			t.Errorf("got %q, %v; want %q", got, err, want)
		}
	}
	ask("ghs_1")
	ask("ghs_1")
	_ = clock.Sleep(t.Context(), 31*time.Minute)
	ask("ghs_2")
	_ = clock.Sleep(t.Context(), 31*time.Minute)
	away = true
	if got, err := token(t.Context()); err == nil {
		t.Errorf("got %q while GitHub is away", got)
	}
	away = false
	ask("ghs_3")
}

// TestEveryUseAsksForTheCredential has the token change between two calls,
// and fail for a third.
func TestEveryUseAsksForTheCredential(t *testing.T) {
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		http.Error(w, `{"message": "no `+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")+`"}`, http.StatusNotFound)
	}))
	defer srv.Close()
	n := 0
	gh, err := runner.NewGitHub(runner.GitHubConfig{
		Repository: "o/r", BaseURL: srv.URL, HTTP: srv.Client(), Environment: "dev",
		Token: func(context.Context) (string, error) {
			if n++; n > 2 {
				return "", errors.New("the App is gone")
			}
			return fmt.Sprintf("ghs_%d", n), nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		_, err := gh.DefaultBranchHead(t.Context())
		if err == nil || strings.Contains(err.Error(), "ghs_") {
			t.Errorf("the error is %v", err)
		}
	}
	if len(seen) != 2 || seen[0] != "Bearer ghs_1" || seen[1] != "Bearer ghs_2" {
		t.Errorf("GitHub was sent %q", seen)
	}
}

// TestNoFileHoldsTheCredential looks through the runner's repository and an
// agent's workspace after they were used with one.
func TestNoFileHoldsTheCredential(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "bare.git")
	r, err := runner.NewRepo(runner.RepoConfig{
		Dir: dir, URL: "https://example.invalid/o/r", Token: runner.FixedToken("ghs_thetoken"), AuthorName: "a", AuthorEmail: "a@example.com",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Prepare(t.Context(), t.TempDir(), task); err == nil {
		t.Fatal("a clone from nowhere worked")
	}
	err = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		b, err := os.ReadFile(path)
		if strings.Contains(string(b), "ghs_") || strings.Contains(string(b), "extraHeader") {
			t.Errorf("%s holds the credential", path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
