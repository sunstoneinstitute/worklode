// Reconciliation & setup-diagnosis endpoints (WL-SPEC-80): whoami for the CLI
// doctor, and the reconcile run itself.

package api

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/hooks"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/reconcile"
)

// whoami handles GET /api/v1/whoami: the calling actor's identity. Auth
// only, no admin gate — this is how the CLI (and lode doctor) asks whether a
// token is accepted and who it belongs to.
func (s *server) whoami(w http.ResponseWriter, r *http.Request) {
	sub := subjectFrom(r)
	groups := sub.Groups
	if groups == nil {
		groups = []string{}
	}
	writeJSON(w, http.StatusOK, model.WhoAmI{ID: sub.ActorID, Kind: sub.Kind, Name: sub.DisplayName, Admin: sub.HasRole(RoleAdmin), Groups: groups})
}

// parseSince resolves a --since value against now: an RFC 3339 timestamp is
// taken as-is; a Go duration ("720h") means now minus that duration.
func parseSince(s string, now time.Time) (*time.Time, error) {
	if s == "" {
		return nil, nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		u := t.UTC()
		return &u, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return nil, fmt.Errorf("since %q is neither RFC 3339 nor a Go duration", s)
	}
	u := now.Add(-d).UTC()
	return &u, nil
}

// reconcile handles POST /api/v1/reconcile: engine 1 (replay stored events)
// then engine 2 (poll GitHub — skipped when no App is configured).
// Synchronous by design: a scoped run is fast and the unscoped run is the
// scheduled case where waiting is acceptable (WL-REQ-297).
func (s *server) reconcile(w http.ResponseWriter, r *http.Request) {
	var req model.ReconcileInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	if req.Repo != "" && req.Task != "" {
		writeErr(w, http.StatusUnprocessableEntity, "repo and task are mutually exclusive")
		return
	}
	since, err := parseSince(req.Since, s.st.Now())
	if err != nil {
		writeErr(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	runID, err := randomExternalID()
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}

	resp := model.ReconcileResponse{RunID: runID, DryRun: req.DryRun}

	// Engine 1. --task cannot bound replay (an ignored event's task binding
	// is unknown before its apply runs), so a task-scoped run goes straight
	// to polling.
	if req.Task == "" {
		// resolveBranch is nil unless a GitHub App is configured — same
		// nil-guard the webhook handler uses (internal/hooks/github.go's
		// NewGitHubHandler), so a replayed release.published without an App
		// falls back to applyRelease's existing default instead of panicking
		// on a nil s.appAuth.
		var resolveBranch func(ctx context.Context, repo, branch string) (string, error)
		if s.appAuth != nil {
			resolveBranch = s.appAuth.BranchSHA
		}
		replay, err := hooks.Replay(r.Context(), s.st, hooks.ReplayOptions{
			Repo: req.Repo, Since: since, DryRun: req.DryRun,
			Log: s.log, ResolveBranch: resolveBranch, Metrics: s.hookMetrics,
		})
		if err != nil {
			s.mapStoreErr(w, err)
			return
		}
		resp.Replay = replay
	}

	// Engine 2. Polling asks GitHub directly, so it needs the App; without
	// it engine 1 still ran, and the response says which config gap kept
	// polling from happening rather than leaving poll silently null.
	if s.appAuth == nil {
		resp.PollSkipped = "github app auth not configured (LODE_GITHUB_APP_ID / LODE_GITHUB_APP_PRIVATE_KEY)"
	} else {
		poll, err := reconcile.Poll(r.Context(), s.st, s.appAuth, reconcile.Options{
			Repo: req.Repo, Task: req.Task, Since: since, DryRun: req.DryRun, RunID: runID,
			Log: s.log, Metrics: s.pollMetrics,
		})
		if err != nil {
			// Not a 500: engine 1 has already run, and outside a dry run it
			// has already written and marked events applied. Discarding the
			// response would leave the operator unable to tell what was
			// repaired or whether re-running is safe — so the poll failure
			// gets its own section, the way per-repo failures already get
			// PollResult.Errors.
			s.log.Error("reconcile poll failed", "run_id", runID, "repo", req.Repo, "task", req.Task, "err", err)
			resp.PollError = err.Error()
		} else {
			resp.Poll = poll
		}
	}

	writeJSON(w, http.StatusOK, resp)
}

// reconcileRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var reconcileRouteDocs = map[string]routeDoc{
	"GET /api/v1/whoami": {
		summary:   "Get the calling actor's identity",
		responses: map[int]any{http.StatusOK: model.WhoAmI{}},
	},
	"POST /api/v1/reconcile": {
		summary:   "Replay stored events and poll GitHub to reconcile state",
		request:   model.ReconcileInput{},
		responses: map[int]any{http.StatusOK: model.ReconcileResponse{}},
	},
}
