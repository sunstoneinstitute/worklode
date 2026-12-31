package sim

import (
	"cmp"
	"fmt"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/run"
)

// The GitHub events the server learns from, in the shape internal/hooks reads.
// They arrive at once and never get lost: a fault on the network is about the
// controller's calls, not GitHub's.

func (h *Hub) stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func (h *Hub) repository() map[string]any {
	return map[string]any{"full_name": repoName, "default_branch": mainBranch}
}

func (h *Hub) webhookPR(pr *PullRequest, action string) {
	state := "open"
	if pr.state != "open" {
		state = "closed"
	}
	payload := map[string]any{
		"number": pr.number, "title": pr.title, "state": state, "draft": pr.draft, "merged": pr.state == "merged",
		"html_url":   fmt.Sprintf("https://github.com/%s/pull/%d", repoName, pr.number),
		"created_at": h.stamp(pr.updated), "updated_at": h.stamp(h.w.now),
		"head": map[string]any{"ref": pr.branch, "sha": pr.head},
		"base": map[string]any{"ref": cmp.Or(pr.base, mainBranch), "sha": h.heads[mainBranch]},
	}
	if pr.state == "merged" {
		payload["merge_commit_sha"], payload["merged_at"] = pr.mergeSHA, h.stamp(h.w.now)
	}
	h.w.ctl.webhook("pull_request", map[string]any{
		"action": action, "number": pr.number, "repository": h.repository(), "pull_request": payload,
	})
}

func (h *Hub) webhookPush(sha string, pr *PullRequest) {
	message := "A colleague's change"
	if pr != nil {
		message = fmt.Sprintf("%s (#%d)", pr.title, pr.number)
	}
	commit := map[string]any{"id": sha, "message": message, "timestamp": h.stamp(h.w.now)}
	h.w.ctl.webhook("push", map[string]any{
		"ref": "refs/heads/" + mainBranch, "after": sha, "repository": h.repository(),
		"commits": []any{commit}, "head_commit": commit,
	})
}

func (h *Hub) webhookRun(s *suite, green bool) {
	conclusion := "failure"
	if green {
		conclusion = "success"
	}
	h.w.ctl.webhook("workflow_run", map[string]any{
		"action": "completed", "repository": h.repository(),
		"workflow_run": map[string]any{
			"id": s.id, "name": "CI", "head_sha": s.sha, "status": "completed", "conclusion": conclusion,
			"html_url":       fmt.Sprintf("https://github.com/%s/actions/runs/%d", repoName, s.id),
			"run_started_at": h.stamp(h.w.now), "updated_at": h.stamp(h.w.now),
		},
	})
}

func (h *Hub) webhookDeploy(l *landing) {
	state := "success"
	if l.deploy == run.DeployFailed {
		state = "failure"
	}
	h.w.ctl.webhook("deployment_status", map[string]any{
		"action": "created", "repository": h.repository(),
		"deployment":        map[string]any{"environment": "dev", "sha": l.sha},
		"deployment_status": map[string]any{"state": state, "created_at": h.stamp(h.w.now)},
	})
}
