//go:build e2e

package e2e

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// fakeStatuses is a GitHub that installs the App everywhere and keeps the last
// status posted on each commit.
type fakeStatuses struct {
	mu   sync.Mutex
	last map[string]string // "repo@sha" to "state: description"
}

func (f *fakeStatuses) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasSuffix(r.URL.Path, "/installation"):
		json.NewEncoder(w).Encode(map[string]any{"id": 7})
	case r.URL.Path == "/app/installations/7/access_tokens":
		json.NewEncoder(w).Encode(map[string]any{"token": "ghs_test"})
	case r.Method == http.MethodPost && path.Base(path.Dir(r.URL.Path)) == "statuses":
		var st struct{ State, Context, Description string }
		if err := json.NewDecoder(r.Body).Decode(&st); err != nil || st.Context != "worklode/deploy-order" {
			w.WriteHeader(http.StatusUnprocessableEntity)
			return
		}
		repo := strings.TrimPrefix(path.Dir(path.Dir(r.URL.Path)), "/repos/")
		f.mu.Lock()
		f.last[repo+"@"+path.Base(r.URL.Path)] = st.State + ": " + st.Description
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
	default:
		http.NotFound(w, r)
	}
}

// wait blocks until the last status on commit starts with want.
func (f *fakeStatuses) wait(t *testing.T, when, commit, want string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		f.mu.Lock()
		got := f.last[commit]
		f.mu.Unlock()
		if strings.HasPrefix(got, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: status on %s = %q, want %q", when, commit, got, want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestMergeStatus drives signed webhooks through a deploy order (WL-REQ-1901):
// A's pull request opens and is pending while B, which has to be deployed first,
// is not there. B merging releases it in the same repo, and B being deployed
// releases it from another repo. A merge queue entry has its own status.
func TestMergeStatus(t *testing.T) {
	const infraRepo = "sunstoneinstitute/demo-infra"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	gh := &fakeStatuses{last: map[string]string{}}
	ghSrv := httptest.NewServer(gh)
	defer ghSrv.Close()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	st := store.OpenTestStore(t)
	handler, _, err := api.NewServer(st, api.Config{
		BootstrapToken:      bootstrapToken,
		WebOpen:             true,
		GitHubWebhookSecret: githubSecret,
		GitHubAppID:         "1",
		GitHubAppPrivateKey: string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})),
		GitHubAPIForTest:    ghSrv.URL,
		BackgroundCtx:       ctx,
		EventPoll:           20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()
	client := cli.NewClient(cli.Config{ServerURL: srv.URL, Token: bootstrapToken})

	// The infrastructure repo is another project's, so the edge crosses projects.
	for id, r := range map[string]string{"app": repo, "infra": infraRepo} {
		if _, _, err := client.CreateProject(ctx, model.CreateProjectInput{ID: id, Name: id, Key: strings.ToUpper(id)}); err != nil {
			t.Fatalf("create project: %v", err)
		}
		if _, _, err := client.AddRepo(ctx, id, r, ""); err != nil {
			t.Fatalf("add repo: %v", err)
		}
	}
	task := func(project, title string) string {
		t.Helper()
		created, _, err := client.CreateTask(ctx, model.CreateTaskInput{Project: project, Title: model.Markdown(title), Priority: "medium", Kind: "feature"})
		if err != nil {
			t.Fatalf("create task: %v", err)
		}
		return created.ID
	}
	edge := func(from, to string) {
		t.Helper()
		if _, err := client.Block(ctx, from, to, "deployDependsOn"); err != nil {
			t.Fatalf("add edge: %v", err)
		}
	}

	deliveries := 0
	deliver := func(event, repo string, payload map[string]any) {
		t.Helper()
		deliveries++
		payload["repository"] = map[string]any{"full_name": repo, "default_branch": "main"}
		deliverGitHub(t, srv.URL, event, fmt.Sprintf("e2e-merge-status-%d", deliveries), payload)
	}
	sha := func(name string) string { return fmt.Sprintf("%x%040d", name, 0)[:40] }
	pr := func(action, repo string, number int, taskID, head string) {
		t.Helper()
		state, merged := "open", false
		if action == "closed" {
			state, merged = "closed", true
		}
		deliver("pull_request", repo, map[string]any{"action": action, "pull_request": map[string]any{
			"number": number, "title": "PR", "state": state, "merged": merged,
			"merge_commit_sha": sha("merge-" + head),
			"created_at":       "2026-07-19T10:00:00Z",
			"updated_at":       time.Date(2026, 7, 19, 10, deliveries, 0, 0, time.UTC),
			"head":             map[string]any{"ref": taskID + "-x", "sha": sha(head)},
			"user":             map[string]any{"login": "someone"},
		}})
	}
	push := func(repo, head string) {
		t.Helper()
		deliver("push", repo, map[string]any{"ref": "refs/heads/main", "after": sha("merge-" + head),
			"commits": []map[string]any{{"id": sha("merge-" + head), "message": "Land it"}}})
	}
	deployed := func(repo, env, head string) {
		t.Helper()
		deliver("deployment_status", repo, map[string]any{
			"deployment_status": map[string]any{"state": "success"},
			"deployment":        map[string]any{"environment": env, "sha": sha("merge-" + head)}})
	}
	queued := func(action string, number int, head, base string) {
		t.Helper()
		deliver("merge_group", repo, map[string]any{"action": action, "merge_group": map[string]any{
			"head_sha": sha(head), "base_sha": sha(base), "base_ref": "refs/heads/main",
			"head_ref": fmt.Sprintf("refs/heads/gh-readonly-queue/main/pr-%d-%s", number, sha(base))}})
	}
	at := func(repo, name string) string { return repo + "@" + sha(name) }

	// Same repo: B merging releases A, and a new commit gets its own status.
	a, b := task("app", "Use the column"), task("app", "Add the column")
	edge(a, b)
	pr("opened", repo, 1, a, "a1")
	pr("opened", repo, 2, b, "b1")
	gh.wait(t, "opened", at(repo, "a1"), "pending: Waits for "+b)
	gh.wait(t, "no deploy edge", at(repo, "b1"), "success")
	pr("synchronize", repo, 1, a, "a2")
	gh.wait(t, "new commit", at(repo, "a2"), "pending: Waits for "+b)

	// In the queue, A behind B passes while A's own head still waits.
	queued("checks_requested", 2, "qb", "main")
	queued("checks_requested", 1, "qa", "qb")
	gh.wait(t, "queued behind B", at(repo, "qa"), "success")
	gh.wait(t, "head of a queued pull request", at(repo, "a2"), "pending")
	queued("destroyed", 1, "qa", "qb")
	queued("destroyed", 2, "qb", "main")
	queued("checks_requested", 1, "qa-alone", "main")
	gh.wait(t, "queued without B", at(repo, "qa-alone"), "pending: Waits for "+b)

	pr("closed", repo, 2, b, "b1")
	push(repo, "b1")
	gh.wait(t, "B merged", at(repo, "a2"), "success")
	gh.wait(t, "B merged, in the queue", at(repo, "qa-alone"), "success")

	// A pull request without a task passes, on its head and in the queue.
	pr("opened", repo, 9, "tidy", "n1")
	gh.wait(t, "no task", at(repo, "n1"), "success")
	queued("checks_requested", 9, "qn", "main")
	gh.wait(t, "no task, in the queue", at(repo, "qn"), "success")

	// Two repos: B merging is not enough where its repo deploys.
	seed := task("infra", "Earlier record")
	pr("opened", infraRepo, 1, seed, "s1")
	pr("closed", infraRepo, 1, seed, "s1")
	push(infraRepo, "s1")
	deployed(infraRepo, "prod", "s1")
	deployed(repo, "dev", "b1")
	c, d := task("app", "Serve the host"), task("infra", "Add the DNS record")
	edge(c, d)
	pr("opened", repo, 3, c, "c1")
	gh.wait(t, "opened, other repo", at(repo, "c1"), "pending: Waits for "+d)
	pr("opened", infraRepo, 2, d, "d1")
	pr("closed", infraRepo, 2, d, "d1")
	push(infraRepo, "d1")
	if got, _, err := client.GetTask(ctx, d); err != nil || got.State != "merged" {
		t.Fatalf("task %s = %q (%v), want merged", d, got.State, err)
	}
	// A new commit is judged after the merge, so this pending is not a leftover.
	pr("synchronize", repo, 3, c, "c2")
	gh.wait(t, "D merged, not deployed", at(repo, "c2"), "pending: Waits for "+d)
	deployed(infraRepo, "production", "d1")
	gh.wait(t, "D deployed", at(repo, "c2"), "success")

	// Merged against the order, a later environment gets a warning.
	e, f := task("app", "Read the bucket"), task("infra", "Add the bucket")
	edge(e, f)
	pr("opened", repo, 4, e, "e1")
	pr("closed", repo, 4, e, "e1")
	push(repo, "e1")
	deployed(repo, "dev", "e1")
	got, _, err := client.GetTask(ctx, e)
	if err != nil || len(got.DeployWarnings) != 1 || got.DeployWarnings[0].ID != f || got.DeployWarnings[0].Environment != "dev" {
		t.Fatalf("deploy warnings of %s = %+v (%v), want %s on dev", e, got.DeployWarnings, err, f)
	}
	if status, body := getPage(t, srv.URL+"/tasks/"+e); status != 200 || !strings.Contains(body, `On dev before <a href="/tasks/`+f+`">`) {
		t.Fatalf("task page of %s (%d) has no deploy order warning", e, status)
	}
}
