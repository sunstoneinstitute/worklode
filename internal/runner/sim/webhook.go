package sim

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/run"
)

// The GitHub events the server learns from, in the shape internal/hooks reads.
// They arrive at once and never get lost: a fault on the network is about the
// controller's calls, not GitHub's.

// stamp is a time as GitHub writes it: in whole seconds, where that matters.
func (h *Hub) stamp(t time.Time) string {
	if h.w.gate != nil {
		return t.UTC().Format(time.RFC3339)
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func (h *Hub) repository() map[string]any {
	return map[string]any{"full_name": repoName, "default_branch": mainBranch}
}

// webhookPR tells what happened to a pull request. The rest are names and values that
// this action has besides.
func (h *Hub) webhookPR(pr *PullRequest, action string, rest ...string) {
	payload := map[string]any{"action": action, "number": pr.number, "repository": h.repository(), "pull_request": h.pullObject(pr)}
	for i := 0; i+1 < len(rest); i += 2 {
		payload[rest[i]] = rest[i+1]
	}
	h.w.ctl.webhook("pull_request", payload)
}

// webhookReview tells the last thing that somebody said of a pull request, where the
// server listens to that.
func (h *Hub) webhookReview(pr *PullRequest) {
	if h.w.gate == nil || h.w.gate.mutant == NoReviews {
		return
	}
	action := "submitted"
	all := pr.reviews()
	last := all[len(all)-1]
	if s := pr.said[len(pr.said)-1]; s.state == saidDismissed {
		action = "dismissed"
		last = all[max(0, slices.IndexFunc(all, func(r said) bool { return r.by == s.by && r.state == saidDismissed }))]
	}
	h.w.ctl.webhook("pull_request_review", map[string]any{
		"action": action, "number": pr.number, "repository": h.repository(), "pull_request": h.pullObject(pr), "review": h.reviewObject(last),
	})
}

// reviews are the reviews of a pull request as GitHub keeps them: one that is
// dismissed stays the one it was, and only its state changes.
func (pr *PullRequest) reviews() []said {
	var out []said
	for _, s := range pr.said {
		if s.state != saidDismissed {
			out = append(out, s)
			continue
		}
		for i, r := range slices.Backward(out) {
			if r.by == s.by && r.state == saidChanges {
				out[i].state = saidDismissed
				break
			}
		}
	}
	return out
}

func (h *Hub) reviewObject(s said) map[string]any {
	return map[string]any{
		"user": map[string]any{"login": s.by, "type": "User"}, "state": strings.ToLower(s.state), "body": s.text,
		"submitted_at": s.at.UTC().Format(time.RFC3339), // whole seconds
	}
}

// pullObject is a pull request as GitHub describes one, in a delivery and to who asks.
func (h *Hub) pullObject(pr *PullRequest) map[string]any {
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
	if h.w.gate != nil {
		payload["created_at"], payload["updated_at"], payload["body"] = h.stamp(pr.opened), h.stamp(pr.updated), pr.body
		payload["user"] = map[string]any{"login": cmp.Or(pr.opener, "the-run")}
		payload["base"].(map[string]any)["repo"] = map[string]any{"default_branch": mainBranch}
		if pr.state == "merged" {
			payload["merged_at"] = h.stamp(pr.updated)
		}
	}
	return payload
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
