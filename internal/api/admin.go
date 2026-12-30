package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/hooks"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/ns"
	"github.com/sunstoneinstitute/worklode/internal/refkind"
	"github.com/sunstoneinstitute/worklode/internal/repourl"
	"github.com/sunstoneinstitute/worklode/internal/store"
	"github.com/sunstoneinstitute/worklode/internal/workflow"
)

// validActorKinds is the actors.kind CHECK constraint, mirrored in Go so
// callers get a clean 422 instead of a raw constraint violation.
var validActorKinds = ns.Set(model.ActorKinds)

// projectKeyRe mirrors the projects_key_format CHECK constraint, so callers
// get a clean 422 instead of a raw constraint violation.
var projectKeyRe = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}$`)

// --- projects ---------------------------------------------------------

// toProjectJSON builds the wire form of a project, normalizing nil repo and
// focus slices to empty arrays so they serialize as [] rather than null.
func toProjectJSON(p *store.Project, repos []model.RepoMapping) model.Project {
	rs := make([]model.RepoMapping, 0, len(repos))
	rs = append(rs, repos...)
	focus := p.Focus
	if focus == nil {
		focus = []string{}
	}
	labels := p.Labels
	if labels == nil {
		labels = map[string]string{}
	}
	settings := p.Settings
	if settings == nil {
		settings = map[string]json.RawMessage{}
	}
	defaultDeliverables := p.DefaultDeliverables
	if defaultDeliverables == nil {
		defaultDeliverables = []string{}
	}
	return model.Project{
		ID: p.ID, Name: p.Name, Key: p.Key, Repos: rs, Focus: focus,
		DefaultDeliverables: defaultDeliverables,
		ApprovalFlowName:    p.ApprovalFlowName, ApprovalFlowRev: p.ApprovalFlowRev,
		Labels: labels, Horizon: p.Horizon, Settings: settings,
	}
}

// createProject handles POST /api/v1/projects.
func (s *server) createProject(w http.ResponseWriter, r *http.Request) {
	var req model.CreateProjectInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	if strings.TrimSpace(req.ID) == "" {
		writeErr(w, http.StatusUnprocessableEntity, "id is required")
		return
	}
	if strings.TrimSpace(req.Name) == "" {
		writeErr(w, http.StatusUnprocessableEntity, "name is required")
		return
	}
	if !projectKeyRe.MatchString(req.Key) {
		writeErr(w, http.StatusUnprocessableEntity,
			"key must be an uppercase code matching ^[A-Z][A-Z0-9]{1,9}$")
		return
	}
	// projects_key_format refuses the same keys; this is the clean 422.
	if reserved := refkind.ReservedKeys(); slices.Contains(reserved, req.Key) {
		writeErr(w, http.StatusUnprocessableEntity, fmt.Sprintf(
			"key %s is reserved: %s are ref types, not project keys (WL-REQ-1654)",
			req.Key, strings.Join(reserved, ", ")))
		return
	}
	horizon := req.Horizon
	if horizon == "" {
		horizon = "standing" // schema default (migration 0074)
	}
	if !store.ValidHorizon(horizon) {
		writeErr(w, http.StatusUnprocessableEntity,
			"invalid horizon: must be bounded or standing")
		return
	}
	if err := s.st.CreateProject(r.Context(), req.ID, req.Name, req.Key); err != nil {
		s.mapStoreErr(w, err)
		return
	}
	// Labels/horizon are optional metadata (WL-REQ-119) layered on after the
	// schema-default insert, only when the caller supplied either.
	if req.Labels != nil || req.Horizon != "" {
		err := s.st.Tx(r.Context(), func(tx *sql.Tx) error {
			return store.SetProjectMetadata(tx, req.ID, req.Labels, horizon)
		})
		if err != nil {
			s.mapStoreErr(w, err)
			return
		}
	}
	writeJSON(w, http.StatusCreated, toProjectJSON(
		&store.Project{ID: req.ID, Name: req.Name, Key: req.Key,
			Labels: req.Labels, Horizon: horizon,
			DefaultDeliverables: []string{model.DoneManual}}, nil))
}

// listProjects handles GET /api/v1/projects: every project with its mapped repos.
func (s *server) listProjects(w http.ResponseWriter, r *http.Request) {
	ps, err := s.st.ListProjects(r.Context())
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	ids := make([]string, 0, len(ps))
	for _, p := range ps {
		ids = append(ids, p.ID)
	}
	// One query for every project's repos: ListRepos per row would be an N+1
	// on a request that already listed the projects.
	reposByProject, err := s.st.ListReposForProjects(r.Context(), ids)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	resp := model.ProjectListResponse{Projects: make([]model.Project, 0, len(ps))}
	for _, p := range ps {
		resp.Projects = append(resp.Projects, toProjectJSON(&p, reposByProject[p.ID]))
	}
	writeJSON(w, http.StatusOK, resp)
}

// toTokenCountsJSON builds the wire form of a token breakdown, shared by the
// daily rows and the window totals.
func toTokenCountsJSON(t store.TokenCounts) model.TokenCounts {
	return model.TokenCounts{
		InputTokens:        t.Input,
		CacheWrite5mTokens: t.CacheWrite5m,
		CacheWrite1hTokens: t.CacheWrite1h,
		CacheReadTokens:    t.CacheRead,
		OutputTokens:       t.Output,
	}
}

// toCostReportJSON builds the wire form of a cost window, normalizing nil
// slices to empty arrays so days and totals never serialize as null. Shared
// by a project's cost and a task's.
func toCostReportJSON(pc *store.CostReport) model.CostReport {
	out := model.CostReport{
		Days:   make([]model.CostDay, 0, len(pc.Days)),
		Totals: make([]model.CostTotals, 0, len(pc.Totals)),
	}
	for _, d := range pc.Days {
		out.Days = append(out.Days, model.CostDay{
			Day:            d.Day.Format(time.DateOnly),
			Currency:       d.Currency,
			TokenCounts:    toTokenCountsJSON(d.Tokens),
			CostAmount:     d.Cost,
			UnpricedTokens: d.UnpricedTokens,
			Overhead: model.CostOverhead{
				TokenCounts:    toTokenCountsJSON(d.OverheadTokens),
				CostAmount:     d.OverheadCost,
				UnpricedTokens: d.OverheadUnpricedTokens,
			},
		})
	}
	for _, t := range pc.Totals {
		out.Totals = append(out.Totals, model.CostTotals{
			Currency:       t.Currency,
			TokenCounts:    toTokenCountsJSON(t.Tokens),
			CostAmount:     t.Cost,
			UnpricedTokens: t.UnpricedTokens,
			Overhead: model.CostOverhead{
				TokenCounts:    toTokenCountsJSON(t.OverheadTokens),
				CostAmount:     t.OverheadCost,
				UnpricedTokens: t.OverheadUnpricedTokens,
			},
		})
	}
	return out
}

// parseDay parses one optional YYYY-MM-DD value from a params struct, for
// project detail (getProject) and task cost (getTaskCost). An empty value
// yields the zero time, which ProjectCost reads as unbounded on that side.
func parseDay(name, v string) (time.Time, error) {
	if v == "" {
		return time.Time{}, nil
	}
	day, err := time.Parse(time.DateOnly, v)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid %s %q: want YYYY-MM-DD", name, v)
	}
	return day, nil
}

// getProject handles GET /api/v1/projects/{id}: one project with its repos
// and its accounted cost. Read-only, so unlike the project mutations it is
// not admin-gated. Optional from and to (YYYY-MM-DD) bound the cost window,
// inclusive on both ends; either may be omitted for unbounded.
func (s *server) getProject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var params model.ProjectDetailParams
	if err := readQuery(r, &params); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	from, err := parseDay("from", params.From)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	to, err := parseDay("to", params.To)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}

	p, err := s.st.GetProject(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	repos, err := s.st.ListRepos(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	cost, err := s.st.ProjectCost(r.Context(), id, from, to)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, model.ProjectDetail{
		Project: toProjectJSON(p, repos),
		Cost:    toCostReportJSON(cost),
	})
}

// resolveProjectByRemote handles GET /api/v1/projects/resolve?remote=<url>:
// the repo → project mapping the CLI needs to scope commands to the repo it
// is run from. The URL is normalized here rather than in the CLI so a
// normalization fix ships without a client upgrade.
func (s *server) resolveProjectByRemote(w http.ResponseWriter, r *http.Request) {
	var params model.ProjectResolveParams
	if err := readQuery(r, &params); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	repo, err := repourl.Normalize(params.Remote)
	if err != nil {
		writeErr(w, http.StatusUnprocessableEntity, err.Error())
		return
	}
	p, err := s.st.ProjectForRepo(r.Context(), repo)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	repos, err := s.st.ListRepos(r.Context(), p.ID)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toProjectJSON(p, repos))
}

// derefString returns *p, or "" when p is nil — for optional string body
// fields that default to empty when the caller omits them.
func derefString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// patchProject handles PATCH /api/v1/projects/{id}: updates any subset of the
// ranking focus (store.SetProjectFocus), the curated pinned-focus card
// (store.PinProjectFocus), and the curated next-decision card
// (store.SetProjectNextDecision), and the default done declaration
// (store.SetProjectDefaultDeliverables) in one call. Admin-gated like the other
// project mutations, since focus affects claim-next ordering for everyone.
func (s *server) patchProject(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req model.PatchProjectInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	// FocusNote and DecisionTitle are the triggers for their cards; the guard
	// counts them (and the fields with no companions) so a body with no trigger field is a clean 422.
	if req.Focus == nil && req.FocusNote == nil && req.DecisionTitle == nil && req.DefaultDeliverables == nil {
		writeErr(w, http.StatusUnprocessableEntity, "no fields to update")
		return
	}
	if req.Focus != nil {
		if err := s.st.SetProjectFocus(r.Context(), id, *req.Focus); err != nil {
			s.mapStoreErr(w, err)
			return
		}
	}
	if req.FocusNote != nil {
		if err := s.st.PinProjectFocus(r.Context(), id, *req.FocusNote,
			derefString(req.FocusPinnedBy), s.st.Now()); err != nil {
			s.mapStoreErr(w, err)
			return
		}
	}
	if req.DecisionTitle != nil {
		if err := s.st.SetProjectNextDecision(r.Context(), id, *req.DecisionTitle,
			derefString(req.DecisionAccountable), derefString(req.DecisionReadiness)); err != nil {
			s.mapStoreErr(w, err)
			return
		}
	}

	if req.DefaultDeliverables != nil {
		if err := s.st.SetProjectDefaultDeliverables(r.Context(), id, *req.DefaultDeliverables); err != nil {
			s.mapStoreErr(w, err)
			return
		}
	}

	p, err := s.st.GetProject(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	repos, err := s.st.ListRepos(r.Context(), id)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toProjectJSON(p, repos))
}

// addRepo handles POST /api/v1/projects/{id}/repos.
func (s *server) addRepo(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req model.AddRepoInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	if strings.TrimSpace(req.Repo) == "" {
		writeErr(w, http.StatusUnprocessableEntity, "repo is required")
		return
	}
	// Validated before the insert so a bad done_state does not leave the repo
	// mapped with the wrong terminal state.
	if req.DoneState != "" && !store.ValidDoneState(req.DoneState) {
		writeErr(w, http.StatusUnprocessableEntity, doneStateErrMsg)
		return
	}
	if _, err := s.st.GetProject(r.Context(), id); err != nil {
		s.mapStoreErr(w, err)
		return
	}
	if err := s.st.AddRepo(r.Context(), id, req.Repo); err != nil {
		s.observeRepoMapping("add", repoMappingOutcome(err))
		s.mapStoreErr(w, err)
		return
	}
	s.observeRepoMapping("add", "ok")
	// A newly mapped repo's branch rules are unknown until something reads
	// them; WL-REQ-1340 wants that at mapping time, not a day later.
	s.kickBranchRules()
	doneState := store.DefaultDoneState
	var warnings []string
	switch {
	case req.DoneState != "":
		if err := s.st.SetRepoDoneState(r.Context(), req.Repo, req.DoneState); err != nil {
			s.mapStoreErr(w, err)
			return
		}
		doneState = req.DoneState
		warnings = s.subscriptionWarnings(r.Context())
	case s.appAuth != nil:
		// Done-state discovery and the subscription check are independent
		// GitHub round trips, each bounded by discoveryTimeout; run them
		// concurrently so a slow GitHub costs one timeout, not two.
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			doneState = s.discoverDoneState(r.Context(), req.Repo)
		}()
		go func() {
			defer wg.Done()
			warnings = s.subscriptionWarnings(r.Context())
		}()
		wg.Wait()
	}
	warnings = append(warnings, s.doneStateWarnings(r.Context(), id, req.Repo, doneState)...)
	writeJSON(w, http.StatusCreated, model.AddRepoResult{
		ProjectID: id, Repo: req.Repo, DoneState: doneState, Warnings: warnings,
	})
}

// doneStateWarnings says when the project's default workflow cannot bring work
// to the done state repo was just given (WL-REQ-152). A project that chose no
// workflow has none. The write already happened, so a failed read is logged.
func (s *server) doneStateWarnings(ctx context.Context, project, repo, doneState string) []string {
	pw, err := s.st.ProjectWorkflows(ctx, project)
	if err != nil {
		s.log.Error("read workflows for a repo's done state", "project", project, "repo", repo, "err", err)
		return nil
	}
	if pw == nil {
		return nil
	}
	// Without the automations: their warnings are not about this repo.
	return workflow.Warnings(&model.ProjectWorkflows{Default: pw.Default, Workflows: pw.Workflows},
		[]model.RepoMapping{{Repo: repo, DoneState: doneState}}, nil)
}

// subscriptionWarnings names the events the webhook handler routes that this
// installation is not subscribed to. Like done-state discovery it never gates
// the mapping: the repo is already mapped, and a GitHub failure must not fail
// the request — so any error yields no warnings.
func (s *server) subscriptionWarnings(ctx context.Context) []string {
	if s.appAuth == nil {
		return nil
	}
	sctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	subscribed, err := s.appAuth.SubscribedEvents(sctx)
	if err != nil {
		s.log.Warn("check app event subscriptions", "err", err)
		return nil
	}
	have := make(map[string]bool, len(subscribed))
	for _, e := range subscribed {
		have[e] = true
	}
	var missing []string
	for _, e := range hooks.HandledEvents() {
		if !have[e] {
			missing = append(missing, e)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return []string{"github app is not subscribed to: " + strings.Join(missing, ", ") +
		" — those webhooks will never arrive"}
}

// discoveryTimeout bounds the GitHub round trips addRepo makes; the mapping is
// already committed, so a slow GitHub must not hold the response.
const discoveryTimeout = 5 * time.Second

// discoverDoneState seeds a freshly mapped repo's terminal delivery state from
// its GitHub environments and releases, and returns what is now stored.
// Discovery never gates the mapping (delivery-lifecycle design spec): any
// failure is logged and leaves the repo at the schema default.
func (s *server) discoverDoneState(ctx context.Context, repo string) string {
	dctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	state, err := s.appAuth.DiscoverDoneState(dctx, repo)
	if err != nil {
		s.log.Warn("discover repo done_state", "repo", repo, "err", err)
		return store.DefaultDoneState
	}
	if err := s.st.SetRepoDoneState(ctx, repo, state); err != nil {
		s.log.Warn("store discovered done_state", "repo", repo, "state", state, "err", err)
		return store.DefaultDoneState
	}
	return state
}

// doneStateErrMsg is the 422 message for an unusable done_state value.
const doneStateErrMsg = "invalid done_state: must be merged, deployed_prod, or released"

// patchRepo handles PATCH /api/v1/repos/{owner}/{name}: currently only
// done_state is settable. It answers 204, as it did before there was anything to
// warn about, and 200 with a body only when there is.
func (s *server) patchRepo(w http.ResponseWriter, r *http.Request) {
	repo := r.PathValue("owner") + "/" + r.PathValue("name")
	var req model.SetRepoDoneStateInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	if req.DoneState == "" {
		writeErr(w, http.StatusUnprocessableEntity, "done_state is required")
		return
	}
	if err := s.st.SetRepoDoneState(r.Context(), repo, req.DoneState); err != nil {
		s.observeRepoMapping("edit", repoMappingOutcome(err))
		s.mapStoreErr(w, err)
		return
	}
	s.observeRepoMapping("edit", "ok")
	var warnings []string
	if p, err := s.st.ProjectForRepo(r.Context(), repo); err != nil {
		s.log.Error("find the project of an edited repo", "repo", repo, "err", err)
	} else {
		warnings = s.doneStateWarnings(r.Context(), p.ID, repo, req.DoneState)
	}
	if len(warnings) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, model.SetRepoDoneStateResult{Repo: repo, DoneState: req.DoneState, Warnings: warnings})
}

// removeRepo handles DELETE /api/v1/repos/{owner}/{name}: unmap the repo from
// its project. Only the mapping goes — the repo's tasks, documents and
// ingestion history keep the project they were filed under, and future
// webhook traffic for the repo simply stops resolving to one. This is not
// `delete` in the WL-REQ-117 sense; nothing is tombstoned. 204 on success,
// 404 when the repo is not mapped.
func (s *server) removeRepo(w http.ResponseWriter, r *http.Request) {
	repo := r.PathValue("owner") + "/" + r.PathValue("name")
	if err := s.st.RemoveRepo(r.Context(), repo); err != nil {
		s.observeRepoMapping("remove", repoMappingOutcome(err))
		s.mapStoreErr(w, err)
		return
	}
	s.observeRepoMapping("remove", "ok")
	w.WriteHeader(http.StatusNoContent)
}

// --- actors and tokens --------------------------------------------------

// createActor handles POST /api/v1/actors.
func (s *server) createActor(w http.ResponseWriter, r *http.Request) {
	var req model.CreateActorInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	if strings.TrimSpace(req.ID) == "" {
		writeErr(w, http.StatusUnprocessableEntity, "id is required")
		return
	}
	if !validActorKinds[req.Kind] {
		writeErr(w, http.StatusUnprocessableEntity, "invalid kind: must be human, agent, or service")
		return
	}
	if err := s.st.CreateActor(r.Context(), req.ID, req.Kind, req.DisplayName, req.Admin); err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, model.Actor{
		ID: req.ID, Kind: req.Kind, DisplayName: req.DisplayName, Admin: req.Admin,
	})
}

// createToken handles POST /api/v1/actors/{id}/tokens. The plaintext token
// is returned exactly once; only its hash is stored (see Store.CreateToken).
func (s *server) createToken(w http.ResponseWriter, r *http.Request) {
	actorID := r.PathValue("id")
	var req model.CreateTokenInput
	if err := readOptionalJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	if _, err := s.st.GetActor(r.Context(), actorID); err != nil {
		s.mapStoreErr(w, err)
		return
	}

	var expiresAt *time.Time
	if req.ExpiresAt != nil && *req.ExpiresAt != "" {
		t, err := time.Parse(time.RFC3339, *req.ExpiresAt)
		if err != nil {
			writeErr(w, http.StatusUnprocessableEntity, "invalid expires_at: must be RFC3339")
			return
		}
		expiresAt = &t
	}

	plaintext, err := s.st.CreateToken(r.Context(), actorID, req.Description, expiresAt)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, model.TokenResponse{Token: plaintext})
}

// revokeToken handles DELETE /api/v1/tokens: revoke by plaintext or hash.
func (s *server) revokeToken(w http.ResponseWriter, r *http.Request) {
	var req model.RevokeTokenInput
	if err := readJSON(w, r, &req); err != nil {
		writeBodyErr(w, err)
		return
	}
	if strings.TrimSpace(req.Token) == "" {
		writeErr(w, http.StatusUnprocessableEntity, "token is required")
		return
	}
	if err := s.st.RevokeToken(r.Context(), req.Token); err != nil {
		s.mapStoreErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- board ---------------------------------------------------------------

// workBuckets is the per-project bucketing of work facts behind Home's card
// counts, keyed by model.DisplayState; done tasks bucket nowhere. Order within
// each bucket matches the input order.
type workBuckets struct {
	InProgress, InReview, Ready, Blocked []store.ProjectWorkFact
}

// bucketWorkFacts buckets one project's facts for Home's card counts.
func bucketWorkFacts(facts []store.ProjectWorkFact) workBuckets {
	var b workBuckets
	for _, f := range facts {
		switch model.DisplayState(f.Task.State, f.Blocked()) {
		case "in_progress":
			b.InProgress = append(b.InProgress, f)
		case "in_review":
			b.InReview = append(b.InReview, f)
		case "blocked":
			b.Blocked = append(b.Blocked, f)
		case "ready":
			b.Ready = append(b.Ready, f)
		}
	}
	return b
}

// lastActivity returns the newest Task.UpdatedAt across facts (all states,
// done included), or the zero time for an empty slice.
func lastActivity(facts []store.ProjectWorkFact) time.Time {
	var newest time.Time
	for _, f := range facts {
		if f.Task.UpdatedAt.After(newest) {
			newest = f.Task.UpdatedAt
		}
	}
	return newest
}

// adminRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var adminRouteDocs = map[string]routeDoc{
	"POST /api/v1/projects": {
		summary:   "Create a project",
		request:   model.CreateProjectInput{},
		responses: map[int]any{http.StatusCreated: model.Project{}},
	},
	"GET /api/v1/projects": {
		summary:   "List every project with its mapped repos",
		responses: map[int]any{http.StatusOK: model.ProjectListResponse{}},
	},
	"GET /api/v1/projects/resolve": {
		summary:   "Resolve the project mapped to a repo remote URL",
		responses: map[int]any{http.StatusOK: model.Project{}},
		params:    model.ProjectResolveParams{},
	},
	"GET /api/v1/projects/{id}": {
		summary:   "Get a project with its repos and accounted cost",
		responses: map[int]any{http.StatusOK: model.ProjectDetail{}},
		params:    model.ProjectDetailParams{},
	},
	"PATCH /api/v1/projects/{id}": {
		summary:   "Update a project's focus, pinned note, or next decision",
		request:   model.PatchProjectInput{},
		responses: map[int]any{http.StatusOK: model.Project{}},
	},
	"POST /api/v1/projects/{id}/repos": {
		summary:   "Map a repo to a project",
		request:   model.AddRepoInput{},
		responses: map[int]any{http.StatusCreated: model.AddRepoResult{}},
	},
	"PATCH /api/v1/repos/{owner}/{name}": {
		summary:   "Set a mapped repo's done state",
		request:   model.SetRepoDoneStateInput{},
		responses: map[int]any{http.StatusNoContent: nil, http.StatusOK: model.SetRepoDoneStateResult{}},
	},
	"DELETE /api/v1/repos/{owner}/{name}": {
		summary:   "Unmap a repo from its project",
		responses: map[int]any{http.StatusNoContent: nil},
	},
	"POST /api/v1/actors": {
		summary:   "Create an actor",
		request:   model.CreateActorInput{},
		responses: map[int]any{http.StatusCreated: model.Actor{}},
	},
	"POST /api/v1/actors/{id}/tokens": {
		summary:   "Mint a token for an actor",
		request:   model.CreateTokenInput{},
		responses: map[int]any{http.StatusCreated: model.TokenResponse{}},
	},
	"DELETE /api/v1/tokens": {
		summary:   "Revoke a token by plaintext or hash",
		request:   model.RevokeTokenInput{},
		responses: map[int]any{http.StatusNoContent: nil},
	},
}
