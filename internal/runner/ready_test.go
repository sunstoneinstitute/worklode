package runner_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/run"
	"github.com/sunstoneinstitute/worklode/internal/runner"
	"github.com/sunstoneinstitute/worklode/internal/runner/runnertest"
)

const draftsAllowed = `{"data":{"viewer":{"login":"` + ourApp + `"},"repository":{"planFeatures":{"draftPullRequests":true}}}}`

// readyHub answers everything Ready asks for.
func readyHub(t *testing.T) *hub {
	h := newHub(t)
	h.reply["GET "+repoPath+"/commits/"+mainSHA+"/check-runs"] = `{"check_runs":[]}`
	h.reply["GET "+repoPath+"/commits/"+mainSHA+"/statuses"] = `[]`
	h.reply["GET "+repoPath+"/commits/"+mainSHA+"/check-suites"] = `{"check_suites":[]}`
	h.reply["GET "+repoPath+"/actions/runs"] = `{"workflow_runs":[]}`
	h.reply["GET "+repoPath+"/deployments"] = `[]`
	h.reply["POST /graphql"] = draftsAllowed
	return h
}

// TestReadyNamesTheMissingPermission takes one permission away after the other.
func TestReadyNamesTheMissingPermission(t *testing.T) {
	const no = `{"message":"Resource not accessible by integration"}`
	if err := readyHub(t).client("dev").Ready(t.Context()); err != nil {
		t.Fatalf("with every permission: %v", err)
	}
	for path, want := range map[string]string{
		"/commits/" + mainSHA + "/check-runs": "Checks (read)",
		"/commits/" + mainSHA + "/statuses":   "Commit statuses (read)",
		"/actions/runs":                       "Actions (read and write)",
		"/deployments":                        "Deployments (read)",
		"/pulls":                              "Pull requests (read and write)",
		"/branches/main":                      "Contents (read and write)",
	} {
		h := readyHub(t)
		for _, what := range []string{"/check-runs", "/statuses", "/check-suites"} { // a hub that names no head
			h.reply["GET "+repoPath+"/commits/main"+what] = h.reply["GET "+repoPath+"/commits/"+mainSHA+what]
		}
		h.reply["GET "+repoPath+path], h.code["GET "+repoPath+path] = no, 403
		err := h.client("dev").Ready(t.Context())
		if !isRefused(err) || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "Resource not accessible") {
			t.Errorf("%s: %v, want %s", path, err, want)
		}
		if err != nil && strings.Count(err.Error(), "(read") != 1 {
			t.Errorf("%s: more than one is named: %v", path, err)
		}
	}
	h := readyHub(t)
	h.reply["GET "+repoPath+"/deployments"], h.code["GET "+repoPath+"/deployments"] = no, 403
	if err := h.client("").Ready(t.Context()); err != nil {
		t.Errorf("a repository that does not deploy: %v", err)
	}
	if err := h.deploysWith("dev", "deploy.yml").Ready(t.Context()); !isRefused(err) || !strings.Contains(err.Error(), "no workflow deploy.yml") {
		t.Errorf("a workflow that is not there: %v", err)
	}
	h.reply["GET "+repoPath+"/actions/workflows/deploy.yml/runs"] = `{"workflow_runs":[]}`
	if err := h.deploysWith("dev", "deploy.yml").Ready(t.Context()); err != nil {
		t.Errorf("a named workflow, without the right to read deployments: %v", err)
	}
	h.srv.Close()
	if err := h.client("").Ready(t.Context()); err == nil || isRefused(err) {
		t.Errorf("without GitHub: %v", err)
	}
}

// TestReadyWantsDrafts refuses a repository where nothing would keep a half-done
// change from being merged.
func TestReadyWantsDrafts(t *testing.T) {
	for what, answer := range map[string]string{
		"allows no draft pull requests": strings.Replace(draftsAllowed, "true", "false", 1),
		"draft pull requests, which a run needs: github: status 422: Resource not accessible": `{"errors":[{"message":"Resource not accessible by integration"}]}`,
		"who the runner is: GitHub names nobody":                                              strings.Replace(draftsAllowed, ourApp, "", 1),
	} {
		h := readyHub(t)
		h.extra = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/graphql" || strings.Contains(h.sent["POST /graphql"], "viewer") && strings.HasPrefix(answer, `{"errors`) {
				return false
			}
			_, _ = io.WriteString(w, answer)
			return true
		}
		if err := h.client("").Ready(t.Context()); !isRefused(err) || !strings.Contains(err.Error(), what) {
			t.Errorf("%s: %v", what, err)
		}
	}
}

// TestReadyKnowsWhatAnAppMayWrite finds out before the first push.
func TestReadyKnowsWhatAnAppMayWrite(t *testing.T) {
	all := map[string]string{"contents": "write", "pull_requests": "write", "actions": "write", "checks": "read", "statuses": "read", "deployments": "read"}
	for name, level := range map[string]string{"": "", "contents": "read", "pull_requests": "read", "actions": "read", "checks": ""} {
		granted := map[string]string{}
		for k, v := range all {
			granted[k] = v
		}
		if name != "" {
			granted[name] = level
		}
		h := readyHub(t)
		g, err := runner.NewGitHub(runner.GitHubConfig{
			Repository: "o/r", Token: runner.FixedToken(ghToken), BaseURL: h.srv.URL, Environment: "dev",
			Granted: func(context.Context) (map[string]string, error) { return granted, nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{"contents": "Contents", "pull_requests": "Pull requests", "actions": "Actions", "checks": "Checks"}[name]
		if err := g.Ready(t.Context()); (err != nil) != (name != "") || (err != nil && !strings.Contains(err.Error(), want)) {
			t.Errorf("without %q: %v", name, err)
		}
	}
}

// pickyHub is a GitHub that a permission is missing on.
type pickyHub struct {
	oddHub
	ready func() error
	asked int
}

func (h *pickyHub) Ready(context.Context) error {
	h.asked++
	if h.ready == nil {
		return nil
	}
	return h.ready()
}

var errForbidden = &runner.RefusedError{What: "GET /repos/o/r/commits/1/check-runs", Err: errors.New("status 403: Resource not accessible by integration")}

// TestNoNightWithoutPermission ends a start that GitHub has refused, before a
// task is taken. A GitHub that is away for a moment ends nothing.
func TestNoNightWithoutPermission(t *testing.T) {
	limits := runnertest.Limits()
	limits.MaxAgents = 4
	n := newNight(t, limits, good, "WL-1", "WL-2", "WL-3", "WL-4", "WL-5", "WL-6")
	hub := &pickyHub{oddHub: oddHub{Hub: n.hub}, ready: func() error { return errAway }}
	n.cfg.GitHub = hub
	n.start()
	n.minutes(10)
	if got := n.server.Record(); len(got.Attempts) != 0 || got.State != model.RunActive {
		t.Errorf("while GitHub is away it took %d tasks, and the run is %s", len(got.Attempts), got.State)
	}
	if hub.asked < 2 || hub.asked > 6 {
		t.Errorf("GitHub was asked %d times in 10 minutes", hub.asked)
	}
	hub.ready = func() error { return errForbidden }
	if err := n.goOn(10, func() bool { return false }); err == nil || !strings.Contains(err.Error(), "Resource not accessible") {
		t.Errorf("the start did not end: %v\n%s", err, n.story())
	}
	if got := n.server.Record(); len(got.Attempts) != 0 || got.State != model.RunActive {
		t.Errorf("it took %d tasks, and the run is %s", len(got.Attempts), got.State)
	}
	hub.ready, hub.asked = nil, 0
	n.play()
	if len(n.hub.Merges()) != 6 || hub.asked != 1 {
		t.Errorf("with the permission %d of 6 merged, and GitHub was asked %d times\n%s", len(n.hub.Merges()), hub.asked, n.story())
	}
}

// TestPermissionGoneWhileAgentsRun is a runner that starts again. What is under
// way goes on, and nothing new begins.
func TestPermissionGoneWhileAgentsRun(t *testing.T) {
	n := newNight(t, runnertest.Limits(), good, "WL-1", "WL-2", "WL-3")
	n.start()
	n.minutes(2)
	n.cfg.GitHub = &pickyHub{oddHub: oddHub{Hub: n.hub}, ready: func() error { return errForbidden }}
	n.start()
	n.until(func() bool { return n.attempt("WL-1").EndedAt != nil && n.attempt("WL-2").EndedAt != nil })
	if got := n.server.Record(); len(got.Attempts) != 2 || len(n.hub.Merges()) != 2 {
		t.Errorf("it took %d tasks and merged %d\n%s", len(got.Attempts), len(n.hub.Merges()), n.story())
	}
	if !n.said("Resource not accessible") {
		t.Errorf("nobody is told:\n%s", n.story())
	}
}

// TestPullRequestGitHubDoesNotShow takes a permission away in the middle of a
// night of six tasks.
func TestPullRequestGitHubDoesNotShow(t *testing.T) {
	n := newNight(t, runnertest.Limits(), good, "WL-1", "WL-2", "WL-3", "WL-4", "WL-5", "WL-6")
	n.ends(6 * time.Hour)
	hidden := true
	n.cfg.GitHub = &oddHub{Hub: n.hub, pull: func(string, *run.PullRequest) error {
		if hidden {
			return errForbidden
		}
		return nil
	}}
	n.start()
	n.minutes(90)
	got := n.server.Record()
	if len(got.Attempts) != 3 { // the third was taken before GitHub was asked about the first
		t.Errorf("%d tasks were begun while GitHub showed none of their pull requests\n%s", len(got.Attempts), n.story())
	}
	for _, a := range got.Attempts {
		if a.EndedAt != nil || !strings.Contains(a.Note, "Resource not accessible by integration") {
			t.Errorf("%s is %s with the note %q", a.Task, a.State, a.Note)
		}
	}
	hidden = false
	n.until(func() bool { return n.server.Record().State == model.RunEnded })
	if len(n.hub.Merges()) != 6 {
		t.Errorf("%d of 6 merged once GitHub showed them\n%s", len(n.hub.Merges()), n.story())
	}
	if a := n.attempt("WL-1"); a.Note != "" {
		t.Errorf("the note is still %q", a.Note)
	}
}

// TestPullRequestNeverShown has the run end before a person looks.
func TestPullRequestNeverShown(t *testing.T) {
	n := one(t, nil, good)
	n.ends(3 * time.Hour)
	n.cfg.GitHub = &oddHub{Hub: n.hub, pull: func(string, *run.PullRequest) error { return errForbidden }}
	n.play()
	if a := n.attempt("WL-1"); a.State != model.AttemptParked || !strings.Contains(a.Note, "Resource not accessible by integration") {
		t.Errorf("%s with the note %q", a.State, a.Note)
	}
}
