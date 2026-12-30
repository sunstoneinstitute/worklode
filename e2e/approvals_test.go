//go:build e2e

// approvals_test.go proves the approval lifecycle (spec 029 §7) over public
// surfaces only: signed GitHub deliveries open and resolve the requirement,
// the awaiting queue lists it, and the decide route refuses a request that
// carries no identity. Nothing here writes to the store directly.
package e2e

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/api"
	"github.com/sunstoneinstitute/worklode/internal/cli"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

func TestApprovalLifecycle(t *testing.T) {
	ctx := context.Background()

	st := store.OpenTestStore(t)
	handler, _, err := api.NewServer(st, api.Config{
		BootstrapToken:      bootstrapToken,
		GitHubWebhookSecret: githubSecret,
		// No login provider is configured, so an unidentified reader is let in
		// only because the deployment opted in. Deciding needs an identity
		// regardless — that is what step 2 below proves.
		WebOpen: true,
	})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	srv := httptest.NewServer(handler)
	defer srv.Close()

	admin := cli.NewClient(cli.Config{ServerURL: srv.URL, Token: bootstrapToken})
	if _, _, err := admin.CreateProject(ctx, model.CreateProjectInput{
		ID: "gov", Name: "Governed", Key: "GOV",
	}); err != nil {
		t.Fatalf("create project: %v", err)
	}
	if _, _, err := admin.AddRepo(ctx, "gov", repo, ""); err != nil {
		t.Fatalf("add repo: %v", err)
	}
	if _, _, err := admin.CreateActor(ctx, model.CreateActorInput{
		ID: "agent-a", Kind: "agent", DisplayName: "Agent A",
	}); err != nil {
		t.Fatalf("create actor: %v", err)
	}
	tok, _, err := admin.CreateToken(ctx, "agent-a", "e2e approvals", nil)
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	agent := cli.NewClient(cli.Config{ServerURL: srv.URL, Token: tok.Token})

	// The claim mints the branch the PR must carry: without that correlation
	// the ingest opens no approval at all.
	task, _, err := agent.CreateTask(ctx, model.CreateTaskInput{
		Project: "gov", Title: "Govern the merge", Priority: "high", Kind: "feature",
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	claim, _, err := agent.ClaimTask(ctx, task.ID, "e2e", 0)
	if err != nil {
		t.Fatalf("claim task: %v", err)
	}

	const prTitle = "Govern the merge"
	now := func() string { return time.Now().UTC().Format(time.RFC3339Nano) }

	// 1. A task-correlated PR opens → the requirement is a visible awaiting row.
	deliverGitHub(t, srv.URL, "pull_request", "e2e-approval-pr-opened", map[string]any{
		"action":     "opened",
		"repository": map[string]any{"full_name": repo},
		"pull_request": map[string]any{
			"number":     77,
			"title":      prTitle,
			"state":      "open",
			"html_url":   "https://github.com/" + repo + "/pull/77",
			"created_at": now(),
			"user":       map[string]any{"login": "author-ann"},
			"head":       map[string]any{"ref": claim.Branch, "sha": headSHA},
		},
	})

	awaiting := func() []model.AwaitingApproval {
		t.Helper()
		list, _, err := agent.ListApprovals(ctx, model.ApprovalListParams{})
		if err != nil {
			t.Fatalf("list approvals: %v", err)
		}
		return list.Approvals
	}
	rows := awaiting()
	if len(rows) != 1 || rows[0].Title != prTitle || rows[0].Task != task.ID || rows[0].SubjectRevision != headSHA {
		t.Fatalf("awaiting approvals = %+v, want the one PR %q", rows, prTitle)
	}

	// 2. A decision sent without a session or a token is refused, and the row
	// is still awaiting afterwards.
	if code, body := decideAs(t, srv.URL, "", rows[0].ID, "approve"); code != http.StatusForbidden {
		t.Fatalf("decide without a session: status = %d, want 403; body %s", code, body)
	}
	if after := awaiting(); len(after) != 1 || after[0].State != "awaiting" {
		t.Fatalf("after the refused decision: %+v, want the row still awaiting", after)
	}

	// 3. An approving review resolves the requirement, so the queue empties.
	deliverGitHub(t, srv.URL, "pull_request_review", "e2e-approval-review", map[string]any{
		"action":       "submitted",
		"repository":   map[string]any{"full_name": repo},
		"pull_request": map[string]any{"number": 77},
		"review": map[string]any{
			"user":         map[string]any{"login": "reviewer-bob"},
			"state":        "approved",
			"submitted_at": now(),
		},
	})

	if after := awaiting(); len(after) != 0 {
		t.Fatalf("after the approving review: %+v, want an empty queue", after)
	}
}
