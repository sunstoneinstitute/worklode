// cockpit.go implements the project cockpit: GET /api/v1/projects/{id}/cockpit
// and its assembler. The cockpit is a projection, never a stored workflow field —
// selectMode is a pure function of declared facts, and assembleProjectCockpit
// builds its output fresh from existing store readers on every call (WL-SPEC-82).
// Work items, owner/delegate, evidence, blockers, repositories, and
// cost are all mapped directly from store.ListProjectWorkFacts (Task 3),
// (*store.Store).GetActor, ListRepos, and ProjectCost — no board adapter, no
// invented state. The active rally and the running agent sessions come from
// ActiveRally and OpenAgentSessionsForProject. Pinned focus and the next
// governed decision are the curated v0 cards backed by the project row
// (migration 0013); each stays nil until a lead sets it via PinProjectFocus /
// SetProjectNextDecision.
package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// --- lifecycle mode ------------------------------------------------------

type cockpitMode string

const (
	modeEditorialDecision cockpitMode = "editorial_decision"
	modeApprovedLaunch    cockpitMode = "approved_launch"
	modeOperations        cockpitMode = "operations"
)

// modeFacts are the declared lifecycle facts that govern which cockpit mode
// a project is in. A project can never be in two modes at once because
// selectMode is a total, pure function of these facts, not a stored,
// independently-editable field.
type modeFacts struct {
	IntakeCandidate    bool
	PromotedFromIntake bool
	EnteredResearch    bool
}

// selectMode derives the cockpit's lifecycle mode entirely from declared
// facts: an intake candidate is always in editorial decision; a project
// promoted from intake but not yet in research is an approved launch
// awaiting Enter Research; everything else — including every project that
// predates WL-SPEC-75 and WL-SPEC-82 — is ordinary operations. ?variant= query parameters
// never reach this function and must never change its result.
func selectMode(f modeFacts) cockpitMode {
	if f.IntakeCandidate {
		return modeEditorialDecision
	}
	if f.PromotedFromIntake && !f.EnteredResearch {
		return modeApprovedLaunch
	}
	return modeOperations
}

// modeFactsForProject reads the mode facts off what the backbone holds about
// the project's life: the idea it came from and the stages its lead entered.
// A project is never itself an intake candidate; the idea is. Query
// parameters are intentionally absent.
func modeFactsForProject(f *store.LifecycleFacts) modeFacts {
	return modeFacts{PromotedFromIntake: f.SeededBy != "", EnteredResearch: len(f.Decisions) > 0}
}

// --- evidence classification ------------------------------------------------

// evidenceCategory is one of the four evidence categories WL-SPEC-82 defines
// for every disclosed fact. Part 1 emits declared, user_reported, and
// observed only — it has no AI-produced recommendation, so evidenceRecommended
// is never assigned by stateEvidence, only reserved for a later part.
type evidenceCategory string

const (
	evidenceDeclared     evidenceCategory = "declared"
	evidenceUserReported evidenceCategory = "user_reported"
	evidenceObserved     evidenceCategory = "observed"
	evidenceRecommended  evidenceCategory = "recommended"
)

// evidenceLabels are the fixed display strings for each evidenceCategory,
// pinned by TestEvidenceCategoryLabel. Never derive a label by replacing
// underscores with spaces — evidenceUserReported hyphenates instead of
// spacing ("User-reported", not "User reported").
var evidenceLabels = map[evidenceCategory]string{
	evidenceDeclared:     "Declared",
	evidenceUserReported: "User-reported",
	evidenceObserved:     "Observed",
	evidenceRecommended:  "Recommended",
}

// Label returns c's fixed display text.
func (c evidenceCategory) Label() string {
	if l, ok := evidenceLabels[c]; ok {
		return l
	}
	return string(c)
}

// stateEvidence classifies the evidence behind a task's current state (or
// any other fact backed by an optional event): no event at all is a
// declared fact (the tracker's own state, asserted rather than witnessed);
// an event from an external system of record (github, flux, watcher, or the
// server's own system source) is observed; a cli-sourced lease event is
// observed too (the lease machinery enforces it, not a human's say-so),
// while any other cli-sourced event is user-reported (someone typed a
// command); anything else defaults to declared.
func stateEvidence(source, eventType string, hasEvent bool) evidenceCategory {
	if !hasEvent {
		return evidenceDeclared
	}
	switch source {
	case "github", "flux", "watcher", "system":
		return evidenceObserved
	case "cli":
		if strings.HasPrefix(eventType, "lease.") {
			return evidenceObserved
		}
		return evidenceUserReported
	default:
		return evidenceDeclared
	}
}

// operationsModeBasis is the evidence basis of a project that never had a
// life as an investigation.
var operationsModeBasis = model.EvidenceSummary{
	Category: "declared",
	Summary:  "Existing Worklode project; no intake lifecycle facts are present",
}

// modeBasis names the facts the mode was derived from: the approved idea, the
// latest stage decision, or the close.
func modeBasis(f *store.LifecycleFacts) model.EvidenceSummary {
	const day = "2 January 2006"
	var said string
	switch n := len(f.Decisions); {
	case !f.ClosedAt.IsZero():
		said = "Closed by " + f.ClosedBy + " on " + f.ClosedAt.Format(day)
	case n > 0:
		said = "In " + store.StageName(f.Decisions[n-1].Stage) + " by the project lead's decision of " + f.Decisions[n-1].DecidedAt.Format(day)
	case f.SeededBy != "":
		said = "Approved from the idea " + f.SeededBy + "; Research is not entered yet"
	default:
		return operationsModeBasis
	}
	return model.EvidenceSummary{Category: "declared", Summary: said}
}

// costWindow is how far back Cost looks from "now": 30 days, inclusive of
// today. Fixed rather than caller-controlled — the cockpit is a snapshot,
// not a report generator (that stays behind the existing bounded
// GET /api/v1/projects/{id}?from=&to= query parameters).
const costWindow = 30 * 24 * time.Hour

// --- assembly --------------------------------------------------------------

// assembleProjectCockpit builds the cockpit projection for one project,
// fresh on every call from GetProject, ListProjectWorkFacts, ListRepos, and
// ProjectCost. Returns store.ErrNotFound (via GetProject) when the project
// does not exist.
func (s *server) assembleProjectCockpit(ctx context.Context, id string) (*model.CockpitProjection, error) {
	p, err := s.st.GetProject(ctx, id)
	if err != nil {
		return nil, err
	}
	life, err := s.st.ProjectLifecycleFacts(ctx, id)
	if err != nil {
		return nil, err
	}
	facts, err := s.st.ListProjectWorkFacts(ctx, id)
	if err != nil {
		return nil, err
	}
	repos, err := s.st.ListRepos(ctx, id)
	if err != nil {
		return nil, err
	}
	now := s.st.Now()
	cost, err := s.st.ProjectCost(ctx, id, now.Add(-costWindow), now)
	if err != nil {
		return nil, err
	}

	// actors caches actor lookups for the lifetime of this one projection —
	// a project's work commonly repeats the same owner/delegate across many
	// tasks, and this keeps each distinct actor to one GetActor round trip.
	actors := map[string]*store.Actor{}
	resolveActor := func(actorID string) (*store.Actor, error) {
		if actorID == "" {
			return nil, nil
		}
		if a, ok := actors[actorID]; ok {
			return a, nil
		}
		a, err := s.st.GetActor(ctx, actorID)
		if err != nil {
			return nil, err
		}
		actors[actorID] = a
		return a, nil
	}

	work := model.CockpitWork{
		InProgress: []model.CockpitWorkItem{}, InReview: []model.CockpitWorkItem{},
		Ready: []model.CockpitWorkItem{}, Blocked: []model.CockpitWorkItem{},
	}

	// The bucket a fact lands in is the only thing that varies here; mapping
	// it and its error plumbing are the same in all four cases.
	for _, f := range facts {
		var bucket *[]model.CockpitWorkItem
		blocked := false
		switch model.DisplayState(f.Task.State, f.Blocked()) {
		case "in_progress":
			bucket = &work.InProgress
		case "in_review":
			bucket = &work.InReview
		case "blocked":
			bucket, blocked = &work.Blocked, true
		case "ready":
			bucket = &work.Ready
		default:
			continue
		}
		item, err := mapWorkItem(f, blocked, resolveActor)
		if err != nil {
			return nil, err
		}
		*bucket = append(*bucket, item)
	}
	// SecondaryConcerns is ranked by root cause (det-v1, WL-187/WL-280), not
	// emitted in ListProjectWorkFacts' own order — see cockpit_rank.go.
	secondary, rootCauseCalls := rankSecondaryConcerns(facts, now)
	s.observeCockpitRootCauses(rootCauseCalls)

	focus := p.Focus
	if focus == nil {
		focus = []string{}
	}

	pinnedFocus, err := buildPinnedFocus(p, resolveActor)
	if err != nil {
		return nil, err
	}
	decision, err := buildNextDecision(p, resolveActor)
	if err != nil {
		return nil, err
	}
	rally, err := s.cockpitRally(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	sessions, err := s.cockpitAgentSessions(ctx, p.ID, resolveActor)
	if err != nil {
		return nil, err
	}

	return &model.CockpitProjection{
		CanonicalURL: "/projects/" + p.ID,
		Project:      model.CockpitProject{ID: p.ID, Name: p.Name, Key: p.Key},
		Mode: model.CockpitMode{
			Name:  string(selectMode(modeFactsForProject(life))),
			Basis: modeBasis(life),
		},
		Stage:             life.View(),
		Rally:             rally,
		PinnedFocus:       pinnedFocus,
		RankingFocus:      focus,
		NextDecision:      decision,
		Work:              work,
		AgentSessions:     sessions,
		SecondaryConcerns: secondary,
		Repositories:      toCockpitRepositories(repos),
		Cost:              toCostReportJSON(cost),
	}, nil
}

// cockpitRally reads projectID's active rally (WL-REQ-99), nil when it has
// none: a draft rally steers nothing and is not shown.
func (s *server) cockpitRally(ctx context.Context, projectID string) (*model.CockpitRally, error) {
	rally, err := s.st.ActiveRally(ctx, projectID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	total, err := s.st.RallyMemberCount(ctx, rally.ID)
	if err != nil {
		return nil, err
	}
	tree, err := s.st.BlockerTree(ctx, rally.ID)
	if err != nil {
		return nil, err
	}
	return buildCockpitRally(rally, total, tree), nil
}

// buildCockpitRally maps a rally, its direct member count and its open-blocker
// tree. The tree's depth-1 nodes are those same members still open, so Done is
// what is left of the count. A member joined to the rally by two kinds of
// dependency has a node per edge and is one member. The subtraction stays
// non-negative because a rally carries no plan_doc, so no plan's task enters
// the tree, and because both readers skip deleted tasks.
func buildCockpitRally(rally *model.Task, total int, tree model.BlockerTree) *model.CockpitRally {
	open := []model.CockpitRallyMember{}
	seen := map[string]bool{}
	for _, b := range tree.Blockers {
		if b.Depth != 1 || seen[b.ID] {
			continue
		}
		seen[b.ID] = true
		open = append(open, model.CockpitRallyMember{ID: b.ID, Title: b.Title, URL: "/tasks/" + b.ID})
	}
	return &model.CockpitRally{
		ID:    rally.ID,
		Title: string(rally.Title),
		URL:   "/tasks/" + rally.ID,
		Done:  total - len(open),
		Total: total,
		Open:  open,
	}
}

// cockpitAgentSessions reads the agent sessions running on projectID's tasks,
// most recently seen first.
func (s *server) cockpitAgentSessions(ctx context.Context, projectID string, resolveActor func(string) (*store.Actor, error)) ([]model.CockpitAgentSession, error) {
	rows, err := s.st.OpenAgentSessionsForProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	out := make([]model.CockpitAgentSession, 0, len(rows))
	for _, r := range rows {
		actor, err := resolveActorSummary(r.ActorID, resolveActor)
		if err != nil {
			return nil, err
		}
		out = append(out, model.CockpitAgentSession{
			Task:         r.TaskID,
			TaskTitle:    r.TaskTitle,
			TaskURL:      "/tasks/" + r.TaskID,
			Actor:        actor,
			Agent:        r.Agent,
			AgentVersion: r.AgentVersion,
			StartedAt:    r.StartedAt,
			LastSeenAt:   r.LastSeenAt,
		})
	}
	return out, nil
}

// buildPinnedFocus maps the project's curated "Pinned focus" card (migration
// 0013): nil when no note is set, otherwise the note plus the resolved pinner.
// Only a real actor-lookup error propagates — an unknown pinner falls back to
// its raw string and never fails the whole cockpit (see curatedActorSummary).
func buildPinnedFocus(p *store.Project, resolveActor func(string) (*store.Actor, error)) (*model.Focus, error) {
	if p.FocusNote == "" {
		return nil, nil
	}
	by, err := curatedActorSummary(p.FocusPinnedBy, resolveActor)
	if err != nil {
		return nil, err
	}
	return &model.Focus{
		Note:     p.FocusNote,
		PinnedBy: by,
		PinnedAt: p.FocusPinnedAt,
	}, nil
}

// curatedActorSummary resolves the person a curated card names (who pinned the
// focus, who is accountable for the next decision), which may be an actor id
// or a plain display name seeded before that person had an actor row.
// A resolved actor yields its id and display name; a non-empty value that
// resolves to no actor falls back to the raw value as the name (so a seeded
// name still shows); an empty value yields nil. store.ErrNotFound is the "no
// such actor" signal and takes the fallback path — only some other lookup
// error propagates, so an unknown person never fails the whole cockpit.
func curatedActorSummary(person string, resolveActor func(string) (*store.Actor, error)) (*model.ActorSummary, error) {
	if person == "" {
		return nil, nil
	}
	a, err := resolveActor(person)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return &model.ActorSummary{Name: person}, nil
		}
		return nil, err
	}
	if a == nil {
		return &model.ActorSummary{Name: person}, nil
	}
	return &model.ActorSummary{ID: a.ID, Name: displayNameOrID(a)}, nil
}

// buildNextDecision maps the project's curated "Next decision" card (migration
// 0013): nil when no title is set, otherwise the title, who is accountable,
// and the readiness note. Subject/Actions/Evidence stay at their zero values —
// the curated v0 card carries none.
func buildNextDecision(p *store.Project, resolveActor func(string) (*store.Actor, error)) (*model.CockpitDecision, error) {
	if p.DecisionTitle == "" {
		return nil, nil
	}
	accountable, err := curatedActorSummary(p.DecisionAccountable, resolveActor)
	if err != nil {
		return nil, err
	}
	return &model.CockpitDecision{
		Title:            p.DecisionTitle,
		Accountable:      p.DecisionAccountable,
		AccountableActor: accountable,
		Readiness:        p.DecisionReadiness,
	}, nil
}

// mapWorkItem builds one cockpit work item from a project work fact. blocked
// is the bucket's fixed value the caller has already determined (true only
// for a ready task something holds — an open blocker task or an unfinished
// plan ordered before its own; see assembleProjectCockpit's switch), so no
// further lookup happens here.
//
// owner comes only from Task.Assignee: human ownership recorded through
// /assign or /start, independent of any lease. delegate comes only from an
// unreleased lease (f.Lease, already filtered by ListProjectWorkFacts to
// released_at IS NULL) whose holder is an agent actor — a human or service
// lease is real, technical evidence of who is touching the task, but is
// never surfaced as a delegate or Crew member (WL-REQ-343).
func mapWorkItem(f store.ProjectWorkFact, blocked bool, resolveActor func(string) (*store.Actor, error)) (model.CockpitWorkItem, error) {
	t := f.Task

	owner, err := resolveActorSummary(t.Assignee, resolveActor)
	if err != nil {
		return model.CockpitWorkItem{}, err
	}

	var delegate *model.ActorSummary
	if f.Lease != nil {
		leaseActor, err := resolveActor(f.Lease.ActorID)
		if err != nil {
			return model.CockpitWorkItem{}, err
		}
		if leaseActor != nil && leaseActor.Kind == "agent" {
			delegate = &model.ActorSummary{ID: leaseActor.ID, Name: displayNameOrID(leaseActor)}
		}
	}

	return model.CockpitWorkItem{
		ID:             t.ID,
		Title:          string(t.Title),
		Priority:       t.Priority,
		State:          t.State,
		Blocked:        blocked,
		URL:            "/tasks/" + t.ID,
		Owner:          owner,
		Delegate:       delegate,
		StatusEvidence: workItemEvidence(t.State, f.StateEvent),
	}, nil
}

// workItemEvidence describes the evidence behind a work item's current
// state: a declared fact (the tracker's own state, no witnessing event) when
// the task has never transitioned, otherwise the exact source, type, event
// id, and time of the event that produced it — stateEvidence's classifying
// inputs are always retained in the human-readable summary, not thrown away.
func workItemEvidence(state string, ev *store.EventFact) model.EvidenceSummary {
	if ev == nil {
		cat := evidenceDeclared
		return model.EvidenceSummary{
			Category: string(cat),
			Summary:  fmt.Sprintf("%s: task state is %s (no recorded event)", cat.Label(), state),
		}
	}
	cat := stateEvidence(ev.Source, ev.Type, true)
	return model.EvidenceSummary{
		Category: string(cat),
		Summary: fmt.Sprintf("%s: %s event %q (id %d) at %s set state to %s",
			cat.Label(), ev.Source, ev.Type, ev.ID, ev.At.UTC().Format(time.RFC3339), state),
	}
}

// resolveActorSummary resolves id through resolveActor and, if found, builds
// a model.ActorSummary with its display name (falling back to the id when the
// actor has none). Returns nil, nil for an empty id or an actor that does
// not resolve.
func resolveActorSummary(id string, resolveActor func(string) (*store.Actor, error)) (*model.ActorSummary, error) {
	a, err := resolveActor(id)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, nil
	}
	return &model.ActorSummary{ID: a.ID, Name: displayNameOrID(a)}, nil
}

// displayNameOrID returns a's display name, falling back to its id when the
// display name is empty (e.g. a service actor created without one).
func displayNameOrID(a *store.Actor) string {
	if a.DisplayName != "" {
		return a.DisplayName
	}
	return a.ID
}

// toCockpitRepositories adapts mapped repos into cockpit repository facts:
// a project_repos row is a declared fact (someone mapped the repo and its
// done_state; no event backs it), never observed or recommended.
func toCockpitRepositories(repos []model.RepoMapping) []model.Repository {
	out := make([]model.Repository, 0, len(repos))
	for _, m := range repos {
		out = append(out, model.Repository{
			Repo:      m.Repo,
			DoneState: m.DoneState,
			StatusEvidence: model.EvidenceSummary{
				Category: string(evidenceDeclared),
				Summary:  fmt.Sprintf("Repo mapping declares done_state %s", m.DoneState),
			},
		})
	}
	return out
}

// --- HTTP handler ------------------------------------------------------

// projectCockpit handles GET /api/v1/projects/{id}/cockpit: the project
// cockpit projection (see assembleProjectCockpit) and the documents in it that
// wait for the caller (WL-REQ-1998).
func (s *server) projectCockpit(w http.ResponseWriter, r *http.Request) {
	proj, err := s.assembleProjectCockpit(r.Context(), r.PathValue("id"))
	if err == nil {
		var rows []model.AwaitingApproval
		// The whole queue, as Home reads it: it leaves out a closed project,
		// where nobody can decide any more, and a project's own list does not.
		if rows, err = s.waitingOnCaller(r, model.ApprovalListParams{EntityKind: "doc"}); err == nil {
			rows = slices.DeleteFunc(rows, func(a model.AwaitingApproval) bool { return a.Project != proj.Project.ID })
			proj.WaitingDocuments, err = s.waitingDocuments(r.Context(), rows)
		}
	}
	s.observeCockpitProjection(err)
	if err != nil {
		s.mapStoreErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, proj)
}

// cockpitRouteDocs documents the routes this file's handlers serve; see routeDoc in openapi.go.
var cockpitRouteDocs = map[string]routeDoc{
	"GET /api/v1/projects/{id}/cockpit": {
		summary:   "Get a project's cockpit projection",
		responses: map[int]any{http.StatusOK: model.CockpitProjection{}},
	},
}
