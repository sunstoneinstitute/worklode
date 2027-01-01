// Package hooks implements the webhook ingestion endpoints. Webhooks
// authenticate with HMAC signatures (not bearer tokens); every delivery is
// recorded as one idempotent event via store.RecordEvent, with the typed-table
// updates applied in the same transaction.
package hooks

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/githubauth"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/store"
)

// maxGitHubBody caps webhook request bodies at 5 MiB (GitHub's own delivery
// payload limit is well under this); larger bodies get 413.
const maxGitHubBody = 5 << 20

// branchResolveTimeout bounds the GitHub App round trips (installation
// lookup, token mint, ref lookup) resolveReleaseCommitish makes before
// RecordEvent opens its transaction. GitHub's own webhook delivery budget is
// about 10s; this leaves room for the rest of the handler and still turns a
// hung upstream into an ordinary "error" outcome and fallback rather than a
// stalled delivery.
const branchResolveTimeout = 4 * time.Second

type githubHandler struct {
	st          *store.Store
	ap          *applier
	secret      string
	log         *slog.Logger
	onSkillPush func(repo, branch string) bool
	metrics     *Metrics
}

// NewGitHubHandler returns the POST /hooks/github handler. It verifies the
// X-Hub-Signature-256 HMAC against secret, records each delivery exactly once
// (keyed by X-GitHub-Delivery), and applies the per-event effects. An empty
// secret makes the handler refuse all requests with 503 — a misconfigured
// server must not accept unauthenticated webhooks.
//
// onSkillPush, if non-nil, is consulted on every push event with the repo and
// target branch; a true result marks the event "push.skills" instead of
// running the normal apply path (see ServeHTTP). onSkillPush may be nil
// (tests); production always passes a closure that reports false when no
// skill sources are configured.
//
// appAuth, if non-nil, resolves a release's branch-name target_commitish to a
// commit sha (see resolveReleaseCommitish); nil disables resolution and the
// release falls back to main's head, as it did before this App integration.
//
// onRuleset, if non-nil, is called when a mapped repo's rulesets change
// (WL-REQ-1340). The event carries no fact worth storing — the merge-queue
// rule is read per branch from the rules API — so all it does is tell the
// server's refresh loop to look again.
func NewGitHubHandler(st *store.Store, secret string, log *slog.Logger, onSkillPush func(repo, branch string) bool, appAuth *githubauth.AppAuth, onRuleset func(), m *Metrics) http.Handler {
	var resolveBranch func(ctx context.Context, repo, branch string) (string, error)
	if appAuth != nil {
		resolveBranch = appAuth.BranchSHA
	}
	return newGitHubHandler(st, secret, log, onSkillPush, resolveBranch, onRuleset, m)
}

// newGitHubHandler is the common constructor: NewGitHubHandler derives
// resolveBranch from appAuth, and tests reach it directly (export_test.go) to
// stub branch resolution without a fake GitHub App server.
func newGitHubHandler(st *store.Store, secret string, log *slog.Logger, onSkillPush func(repo, branch string) bool, resolveBranch func(ctx context.Context, repo, branch string) (string, error), onRuleset func(), m *Metrics) *githubHandler {
	if log == nil {
		log = slog.Default()
	}
	return &githubHandler{
		st: st, secret: secret, log: log, onSkillPush: onSkillPush, metrics: m,
		ap: &applier{st: st, log: log, resolveBranch: resolveBranch, onRuleset: onRuleset, metrics: m},
	}
}

// envelope is the part of every GitHub webhook payload the router needs.
type envelope struct {
	Ref        string `json:"ref"`
	Action     string `json:"action"`
	Repository struct {
		FullName      string `json:"full_name"`
		DefaultBranch string `json:"default_branch"`
	} `json:"repository"`
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Default().Error("encode webhook response", "err", err)
	}
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, model.ErrorResponse{Error: msg})
}

// readSignedBody reads at most max bytes of r's body and returns them for
// signature verification, writing the 413/400 response itself and reporting
// ok=false when there is nothing to verify. It only reads: both handlers
// still call validSignature over the returned bytes as their very next step,
// before anything parses them.
func readSignedBody(w http.ResponseWriter, r *http.Request, max int64) (body []byte, ok bool) {
	r.Body = http.MaxBytesReader(w, r.Body, max)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeErr(w, http.StatusRequestEntityTooLarge, "request body too large")
			return nil, false
		}
		writeErr(w, http.StatusBadRequest, "read body")
		return nil, false
	}
	return body, true
}

// validSignature reports whether header is a well-formed
// "sha256=<hex>" HMAC-SHA256 of body under secret (constant-time compare).
func validSignature(secret string, body []byte, header string) bool {
	sigHex, ok := strings.CutPrefix(header, "sha256=")
	if !ok {
		return false
	}
	sig, err := hex.DecodeString(sigHex)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(sig, mac.Sum(nil))
}

func (h *githubHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Every exit records exactly one delivery; result stays "error" unless a
	// branch below sets it, so new early returns default to error, not silence.
	result := "error"
	defer func() {
		h.metrics.event("github", eventLabel(r.Header.Get("X-GitHub-Event")), result)
	}()

	if h.secret == "" {
		writeErr(w, http.StatusServiceUnavailable, "github webhook secret not configured")
		return
	}

	// The signature covers the exact request bytes: read the raw body first
	// (capped at maxGitHubBody), verify, and only then parse.
	body, ok := readSignedBody(w, r, maxGitHubBody)
	if !ok {
		return
	}
	if !validSignature(h.secret, body, r.Header.Get("X-Hub-Signature-256")) {
		result = "rejected"
		writeErr(w, http.StatusUnauthorized, "invalid signature")
		return
	}

	event := r.Header.Get("X-GitHub-Event")
	delivery := r.Header.Get("X-GitHub-Delivery")
	if event == "" || delivery == "" {
		writeErr(w, http.StatusBadRequest, "missing X-GitHub-Event or X-GitHub-Delivery header")
		return
	}

	var env envelope
	if err := json.Unmarshal(body, &env); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON payload")
		return
	}

	typ := event
	if env.Action != "" {
		typ = event + "." + env.Action
	}

	// A push to a configured skill source triggers a sync instead of the
	// normal apply path, whether or not its repo also maps to a project.
	skillPush := false
	if event == "push" && h.onSkillPush != nil {
		if branch, ok := strings.CutPrefix(env.Ref, "refs/heads/"); ok &&
			h.onSkillPush(env.Repository.FullName, branch) {
			skillPush = true
		}
	}

	// Resolve the repo → project mapping before recording, so an unmapped
	// repo's event is stored with a ".ignored" type and an empty apply. Only
	// the existence of the mapping matters here; the handlers work from the
	// repo name.
	ignored := false
	if repo := env.Repository.FullName; repo != "" {
		_, err := h.st.ProjectForRepo(r.Context(), repo)
		if errors.Is(err, store.ErrNotFound) {
			ignored = true
		} else if err != nil {
			h.log.Error("github webhook: project lookup", "repo", repo, "err", err)
			writeErr(w, http.StatusInternalServerError, "internal error")
			return
		}
	}

	// A release's target_commitish is often a branch name. Resolving it needs
	// a GitHub API call, which must not happen inside the apply callback —
	// that runs in an open transaction. Resolve here and pass the sha in; a
	// failure (including a timeout, bounded well under GitHub's own webhook
	// delivery budget) degrades to the existing main-head fallback and never
	// fails the delivery.
	resolvedCommitish := ""
	if event == "release" && env.Action == "published" && !ignored {
		ctx, cancel := context.WithTimeout(r.Context(), branchResolveTimeout)
		resolvedCommitish = h.ap.resolveReleaseCommitish(ctx, env.Repository.FullName, body)
		cancel()
	}

	var apply func(tx *sql.Tx, eventID int64) error
	switch {
	case skillPush:
		typ = "push.skills"
		// The skill sync handled this delivery already; there is no
		// typed-table apply to run, but the event is done, not awaiting
		// replay, so it still gets the marker.
		apply = markApplied(h.st, nil)
	case ignored:
		typ += ".ignored"
	default:
		// Mapped-repo deliveries always get an apply — at minimum the
		// applied_at marker — so a nil-routed event (unknown type, unhandled
		// action) is recorded as done rather than awaiting replay.
		apply = markApplied(h.st, h.ap.applyFunc(event, env, body, resolvedCommitish))
	}

	// RecordEventThenApply, not RecordEvent: the row commits before the
	// apply runs, so a failed apply leaves the delivery recorded with
	// applied_at NULL — repairable by the replay engine or a manual
	// redelivery — instead of vanishing with the rollback. GitHub does not
	// redeliver on its own, so the 500 below is a signal, not a retry
	// (WL-247).
	_, inserted, err := h.st.RecordEventThenApply(r.Context(), "github", delivery, typ, body, apply)
	if err != nil {
		var applyFailed *store.ApplyFailedError
		if errors.As(err, &applyFailed) {
			result = "apply_failed"
			h.log.Error("github webhook: recorded, apply failed (awaiting replay)",
				"event", event, "delivery", delivery, "event_id", applyFailed.EventID, "err", err)
		} else {
			h.log.Error("github webhook: record", "event", event, "delivery", delivery, "err", err)
		}
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	// A redelivery acks "duplicate" whatever it would otherwise have been,
	// and a skill push acks "ok" even from a repo no project maps.
	status := "ok"
	result = "ok"
	switch {
	case !inserted:
		status = "duplicate"
	case ignored && !skillPush:
		result, status = "ignored", "ignored"
	}
	writeJSON(w, http.StatusOK, model.WebhookAck{Status: status})
}

// handledEvents are the GitHub event names applyFunc routes. It is the single
// source of truth: applyFunc switches over these names, and the repo-add
// subscription check compares an installation's subscriptions against them, so
// adding one more event cannot leave the check behind.
var handledEvents = []string{
	"push", "pull_request", "deployment_status",
	"pull_request_review", "workflow_run", "release", "registry_package",
	"merge_group", "repository_ruleset", "check_run", "check_suite",
}

// HandledEvents returns the event names this handler routes.
func HandledEvents() []string {
	return slices.Clone(handledEvents)
}

// eventLabel bounds the metric's event label to the handled GitHub events;
// anything else (including an empty header) is "other".
func eventLabel(event string) string {
	if slices.Contains(handledEvents, event) {
		return event
	}
	return "other"
}

func (a *applier) applyPullRequest(tx *sql.Tx, eventID int64, repo, action string, body []byte) error {
	var p struct {
		PullRequest struct {
			Number         int64      `json:"number"`
			Title          string     `json:"title"`
			State          string     `json:"state"`
			Merged         bool       `json:"merged"`
			Body           string     `json:"body"`
			HTMLURL        string     `json:"html_url"`
			CreatedAt      time.Time  `json:"created_at"`
			UpdatedAt      time.Time  `json:"updated_at"`
			MergedAt       *time.Time `json:"merged_at"`
			MergeCommitSHA *string    `json:"merge_commit_sha"`
			Head           struct {
				Ref string `json:"ref"`
				SHA string `json:"sha"`
			} `json:"head"`
			Base struct {
				Ref  string `json:"ref"`
				Repo struct {
					DefaultBranch string `json:"default_branch"`
				} `json:"repo"`
			} `json:"base"`
			Draft bool `json:"draft"`
			User  struct {
				Login string `json:"login"`
			} `json:"user"`
			RequestedReviewers []struct {
				Login string `json:"login"`
			} `json:"requested_reviewers"`
		} `json:"pull_request"`
		// Only the review_requested action carries this; it names the one
		// reviewer this delivery added.
		RequestedReviewer struct {
			Login string `json:"login"`
		} `json:"requested_reviewer"`
		// Reason is why the dequeued action took it out of the merge queue.
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return fmt.Errorf("parse pull_request payload: %w", err)
	}
	gh := p.PullRequest
	now := a.st.Now()

	state := "open"
	if gh.State == "closed" {
		state = "closed"
		if gh.Merged {
			state = "merged"
		}
	}
	openedAt := gh.CreatedAt
	if openedAt.IsZero() {
		openedAt = now
	}
	var mergedAt *time.Time
	if gh.MergedAt != nil && !gh.MergedAt.IsZero() {
		mergedAt = gh.MergedAt
	}

	pr, fresh, err := store.UpsertPR(tx, store.PullRequest{
		Repo:      repo,
		Number:    gh.Number,
		Title:     gh.Title,
		State:     state,
		HeadRef:   gh.Head.Ref,
		HeadSHA:   gh.Head.SHA,
		MergeSHA:  gh.MergeCommitSHA,
		URL:       gh.HTMLURL,
		OpenedAt:  openedAt,
		MergedAt:  mergedAt,
		UpdatedAt: gh.UpdatedAt,
		Author:    gh.User.Login,
		BaseRef:   gh.Base.Ref,
		Draft:     gh.Draft,
	}, gh.Body)
	if err != nil {
		return err
	}

	// A closed PR is out of the merge queue either way (merged or not,
	// correlated to a task or not), so this clears unconditionally rather
	// than living inside the merged/task-correlated branch below.
	if action == "closed" || action == "dequeued" && fresh {
		if err := store.SetPRQueued(tx, repo, gh.Number, nil); err != nil {
			return err
		}
	}
	// The push that brings the commit is a delivery of its own, and can be lost.
	if action == "closed" && gh.Merged && gh.Base.Ref != "" && gh.Base.Ref == gh.Base.Repo.DefaultBranch {
		if err := store.AwaitPush(tx, now, repo, gh.Number); err != nil {
			return err
		}
	}
	// What becomes of a landing Worklode asked for (WL-REQ-1777). A delivery older
	// than one that came before says nothing about now.
	if dropped, says := landingDropped(action, p.Reason); says && fresh {
		if err := store.DropLanding(tx, repo, gh.Number, gh.Head.SHA, dropped); err != nil {
			return err
		}
	}

	if pr.TaskID == nil {
		return nil
	}
	taskID := *pr.TaskID

	// The delivery body is GitHub's, and names no worklode task; the
	// correlation only exists once UpsertPR has run. Recording it on the
	// event is what lets a reader name the task without re-joining
	// (WL-REQ-1339).
	if err := store.MergeEventPayload(tx, eventID, map[string]any{"task": taskID}); err != nil {
		return err
	}

	// The lifecycle effects below stay unconditional even when UpsertPR's
	// non-regression guard rejected the fact columns: they are order-safe on
	// their own (Transition guards on the from-state, ResolveDelivery derives
	// from the stored facts), and a replayed stale pull_request.opened still
	// legitimately moves an in_progress task to in_review.

	// in_review is not a delivery milestone, so it transitions here; every
	// delivery state is decided by store.ResolveDelivery from recorded facts.
	switch {
	case action == "opened" || action == "ready_for_review":
		// A PR on a claimed task means the work went to review. Any other
		// task state (ready, merged, ...) is left alone — a correlation must
		// never fail the delivery.
		taskState, err := store.TaskState(tx, taskID)
		if err != nil {
			return err
		}
		if taskState == "in_progress" {
			if err := store.Transition(tx, now, taskID, "in_progress", "in_review", eventID); err != nil {
				return err
			}
		}
		logins := make([]string, 0, len(gh.RequestedReviewers))
		for _, r := range gh.RequestedReviewers {
			logins = append(logins, r.Login)
		}
		return a.openApproval(tx, now, repo, gh.Number, gh.Head.SHA, logins)
	case action == "review_requested":
		return a.reopenApproval(tx, repo, gh.Number, p.RequestedReviewer.Login)
	case action == "synchronize":
		// A push to the PR branch designates the new head as the governed
		// revision (WL-REQ-118). An open row rebinds; a decided PR gets a
		// visibly unreviewed candidate row. Correlation never fails the
		// delivery — but that guard already ran above (pr.TaskID != nil);
		// once past it, a DesignateRevision error is a genuine store
		// failure, not a correlation miss, so it propagates like every
		// other write in this switch.
		outcome, impacts, err := store.DesignateRevision(tx, now, "pr",
			store.PREntityID(repo, gh.Number), gh.Head.SHA)
		if err != nil {
			return err
		}
		switch outcome {
		case store.RevisionRebind:
			a.metrics.approvalIngest("rebound")
		case store.RevisionCandidate:
			a.metrics.approvalIngest("candidate")
		}
		// One per impact review the designation opened on a dependent
		// (WL-REQ-124), so the fan-out is visible separately from the designation
		// that caused it.
		for range impacts {
			a.metrics.approvalIngest("impact_opened")
		}
		return nil
	case action == "closed" && gh.Merged:
		// The lease is deliberately left alone: it says a worktree is
		// occupied, which a merge does not change (WL-REQ-94).
		// Record the PR's shas as task commits; the resolver advances the
		// task once (and if) they appear on main via a push event, or once
		// TakeLostPushes takes that for lost.
		shas := []string{gh.Head.SHA}
		if gh.MergeCommitSHA != nil {
			shas = append(shas, *gh.MergeCommitSHA)
		}
		for _, sha := range shas {
			if sha == "" {
				continue
			}
			if err := store.InsertTaskCommit(tx, store.TaskCommit{
				TaskID: taskID, Repo: repo, SHA: sha, Source: "pr", SeenAt: now,
			}); err != nil {
				return err
			}
		}
		// The moved flag is discarded: this event already names its one task
		// in the payload (MergeEventPayload above), so a frame for it does
		// not depend on the delivery outcome.
		_, err := store.ResolveDelivery(tx, now, taskID, repo, eventID)
		return err
	}
	return nil
}

// mergeGroupHeadRef extracts the PR number from a merge_group's head_ref,
// shaped refs/heads/gh-readonly-queue/<base>/pr-<number>-<base sha>. The base
// branch name may itself contain slashes, so the match anchors on the
// trailing "pr-<digits>-<hex>" segment instead of splitting on "/".
var mergeGroupHeadRef = regexp.MustCompile(`/pr-(\d+)-[0-9a-f]+$`)

// landingDropped is why GitHub no longer lands a pull request after action, "" when
// it does. says is false for an action that is not about that. A pull request that
// leaves the merge queue because it merged was not dropped.
func landingDropped(action, reason string) (dropped string, says bool) {
	switch action {
	case "auto_merge_disabled":
		return store.LandingDisarmed, true
	case "auto_merge_enabled", "enqueued":
		return "", true
	case "dequeued":
		return cmp.Or(reason, store.LandingDropUnknown), reason != "MERGE" && reason != "ALREADY_MERGED"
	}
	return "", false
}

// applyMergeGroup sets or clears github_pull_requests.queued_at for the PR named in
// the merge_group's head_ref (WL-REQ-1340): checks_requested marks the PR
// queued as of now, destroyed clears it. The queue entry itself is recorded for
// the merge status its commit needs (WL-REQ-1901). action is caller-guaranteed to be
// one of those two (applyFunc filters). A head_ref that does not match the
// expected shape names no PR to update; that is logged and treated as a
// no-op, not a delivery failure — a correlation must never fail the
// delivery. The task the PR carries is recorded on the event, as
// applyPullRequest does.
func (a *applier) applyMergeGroup(tx *sql.Tx, eventID int64, repo, action string, body []byte) error {
	var p struct {
		MergeGroup struct {
			HeadRef string `json:"head_ref"`
			HeadSHA string `json:"head_sha"`
			BaseSHA string `json:"base_sha"`
		} `json:"merge_group"`
		Reason string `json:"reason"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return fmt.Errorf("parse merge_group payload: %w", err)
	}
	m := mergeGroupHeadRef.FindStringSubmatch(p.MergeGroup.HeadRef)
	if m == nil {
		a.log.Warn("merge_group: unparsed head_ref", "repo", repo, "head_ref", p.MergeGroup.HeadRef)
		return nil
	}
	number, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return nil // unreachable: the regexp only captures digits
	}
	now := a.st.Now()
	var at *time.Time
	if action == "checks_requested" {
		at = &now
	}
	if p.MergeGroup.HeadSHA != "" {
		if err := store.RecordMergeGroup(tx, store.MergeGroup{
			Repo: repo, HeadSHA: p.MergeGroup.HeadSHA, BaseSHA: p.MergeGroup.BaseSHA, PRNumber: number,
		}, now, action == "destroyed"); err != nil {
			return err
		}
	}
	// An entry is invalidated when one ahead of it leaves the queue. Its pull
	// request stays, and gets a new entry.
	if p.Reason != "invalidated" {
		if err := store.SetPRQueued(tx, repo, number, at); err != nil {
			return err
		}
	}
	// The delivery names a queue entry, not a task; the correlation lives on
	// the PR row. Recording it on the event is what lets the Progress page's
	// stream resolve this to a task and refresh its position line
	// (WL-REQ-1339) without re-joining.
	taskID, err := store.PRTaskID(tx, repo, number)
	if err != nil {
		return err
	}
	if taskID == "" {
		return nil
	}
	return store.MergeEventPayload(tx, eventID, map[string]any{"task": taskID})
}

func (a *applier) applyReview(tx *sql.Tx, repo string, body []byte) error {
	var p struct {
		PullRequest struct {
			Number int64 `json:"number"`
		} `json:"pull_request"`
		Review struct {
			User struct {
				Login string `json:"login"`
				Type  string `json:"type"`
			} `json:"user"`
			State       string    `json:"state"`
			SubmittedAt time.Time `json:"submitted_at"`
		} `json:"review"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return fmt.Errorf("parse pull_request_review payload: %w", err)
	}
	state := strings.ToLower(p.Review.State)
	switch state {
	case "approved", "changes_requested", "commented", "dismissed":
	default:
		state = "commented"
	}
	submittedAt := p.Review.SubmittedAt
	if submittedAt.IsZero() {
		submittedAt = a.st.Now()
	}
	var writer *bool // the delivery does not say who may write (api.syncReviews)
	if t := p.Review.User.Type; t != "" && t != "User" {
		writer = new(false) // an App
	}
	if err := store.UpsertReview(tx, store.Review{
		Repo:        repo,
		PRNumber:    p.PullRequest.Number,
		Reviewer:    p.Review.User.Login,
		State:       state,
		SubmittedAt: submittedAt,
		Writer:      writer,
	}); err != nil {
		return err
	}
	return a.resolveApprovalForReview(tx, repo, p.PullRequest.Number,
		state, p.Review.User.Login, submittedAt)
}

// prLane is the lane a PR-review approval lives in. The GitHub ingest is not
// a flow rule, so it writes and reads the no-lane row; WL-REQ-118's named lanes
// belong to flows that mint their own.
const prLane = ""

// openApproval materializes WL-REQ-118's "a missing approval is a visible
// awaiting row" for a task-correlated PR, bound to the head sha it governs.
// required_actor is best effort: the first requested reviewer that maps to an
// actor, NULL when none does. A redelivery conflicts on (kind, id, revision)
// and writes nothing.
//
// A PR that already has an open row gets no second one: the requirement
// stands regardless of revision, and one review resolves it however far the
// head has moved since. A second row would be left unclearable.
func (a *applier) openApproval(tx *sql.Tx, now time.Time, repo string, number int64, headSHA string, reviewerLogins []string) error {
	entityID := store.PREntityID(repo, number)
	switch _, err := store.OpenApprovalForLane(tx, "pr", entityID, prLane); {
	case err == nil:
		return nil
	case !errors.Is(err, store.ErrNotFound):
		return err
	}
	requiredActor, err := firstKnownActor(tx, reviewerLogins)
	if err != nil {
		return err
	}
	if _, err := store.InsertAwaitingApproval(tx, now, "pr",
		entityID, headSHA, prLane, nil, requiredActor, nil); err != nil {
		return err
	}
	a.metrics.approvalIngest("opened")
	return nil
}

// reopenApproval handles WL-REQ-118's re-request edge: asking for review again
// puts a changes_requested row back in the awaiting queue, and fills in the
// reviewer the open delivery could not resolve. Any other state is a no-op.
func (a *applier) reopenApproval(tx *sql.Tx, repo string, number int64, reviewerLogin string) error {
	ap, err := store.OpenApprovalForLane(tx, "pr", store.PREntityID(repo, number), prLane)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if ap.RequiredActor == nil && reviewerLogin != "" {
		actorID, err := store.ActorIDForGitHubLogin(tx, reviewerLogin)
		if err != nil {
			return err
		}
		if actorID != "" {
			if err := store.SetRequiredActor(tx, ap.ID, actorID); err != nil {
				return err
			}
		}
	}
	if ap.State != "changes_requested" {
		return nil
	}
	if err := store.ReopenApproval(tx, ap.ID); err != nil {
		return err
	}
	a.metrics.approvalIngest("reopened")
	return nil
}

// resolveApprovalForReview closes the open approval a review decides. Only
// approved and changes_requested decide anything: a commented review leaves
// the row awaiting in the table, so a late real review can still resolve it
// (WL-REQ-118). Once the PR itself closes, WL-663's approvalPROpen hides that
// still-awaiting row from every display reader — tasks carry no review
// requirement by default (WL-REQ-118), so a closed PR with no review was never
// a bypassed gate, just nothing left to act on. resolving_actor is NULL when
// the reviewer maps to no actor. A PR with no open row, or none correlated
// to a task, is a no-op — a correlation must never fail the delivery.
func (a *applier) resolveApprovalForReview(tx *sql.Tx, repo string, number int64, reviewState, reviewerLogin string, at time.Time) error {
	if reviewState != "approved" && reviewState != "changes_requested" {
		return nil
	}
	pr, err := store.GetPRTx(tx, repo, number)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if pr.TaskID == nil {
		return nil
	}
	ap, err := store.OpenApprovalForLane(tx, "pr", store.PREntityID(repo, number), prLane)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var resolvingActor *string
	actorID, err := store.ActorIDForGitHubLogin(tx, reviewerLogin)
	if err != nil {
		return err
	}
	if actorID != "" {
		resolvingActor = &actorID
	}
	if err := store.ResolveApproval(tx, ap.ID, reviewState, resolvingActor, at); err != nil {
		return err
	}
	a.metrics.approvalIngest("resolved")
	return nil
}

// firstKnownActor returns the actor id of the first login that maps to one,
// nil when none does.
func firstKnownActor(tx *sql.Tx, logins []string) (*string, error) {
	for _, login := range logins {
		if login == "" {
			continue
		}
		actorID, err := store.ActorIDForGitHubLogin(tx, login)
		if err != nil {
			return nil, err
		}
		if actorID != "" {
			return &actorID, nil
		}
	}
	return nil, nil
}

func (a *applier) applyWorkflowRun(tx *sql.Tx, eventID int64, repo string, body []byte) error {
	var p struct {
		WorkflowRun struct {
			Name         string    `json:"name"`
			HeadSHA      string    `json:"head_sha"`
			HeadBranch   string    `json:"head_branch"`
			PullRequests []ghPRRef `json:"pull_requests"`
			Status       string    `json:"status"`
			Conclusion   *string   `json:"conclusion"`
			HTMLURL      string    `json:"html_url"`
			RunStartedAt time.Time `json:"run_started_at"`
			UpdatedAt    time.Time `json:"updated_at"`
		} `json:"workflow_run"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return fmt.Errorf("parse workflow_run payload: %w", err)
	}
	run := p.WorkflowRun
	startedAt := run.RunStartedAt
	if startedAt.IsZero() {
		startedAt = a.st.Now()
	}
	var completedAt *time.Time
	if run.Status == "completed" && !run.UpdatedAt.IsZero() {
		completedAt = &run.UpdatedAt
	}
	if err := store.UpsertCIRun(tx, store.CIRun{
		Repo:        repo,
		HeadSHA:     run.HeadSHA,
		Workflow:    run.Name,
		Status:      run.Status,
		Conclusion:  run.Conclusion,
		URL:         run.HTMLURL,
		StartedAt:   startedAt,
		CompletedAt: completedAt,
		UpdatedAt:   run.UpdatedAt,
	}); err != nil {
		return err
	}
	return nameCITasks(tx, eventID, repo, run.HeadBranch, run.HeadSHA, run.PullRequests)
}

// ghPRRef is the {number} stub GitHub lists in a CI payload's pull_requests.
type ghPRRef struct {
	Number int64 `json:"number"`
}

// applyCheck names the task(s) a check_run or check_suite delivery is about
// on its event (WL-REQ-1339). There is no typed table: workflow_run
// already carries the run-level facts.
func (a *applier) applyCheck(tx *sql.Tx, eventID int64, repo, event string, body []byte) error {
	type check struct {
		HeadSHA      string    `json:"head_sha"`
		HeadBranch   string    `json:"head_branch"`
		PullRequests []ghPRRef `json:"pull_requests"`
		CheckSuite   struct {
			HeadBranch string `json:"head_branch"`
		} `json:"check_suite"`
	}
	var p struct {
		CheckRun   check `json:"check_run"`
		CheckSuite check `json:"check_suite"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return fmt.Errorf("parse %s payload: %w", event, err)
	}
	c := p.CheckSuite
	if event == "check_run" {
		c = p.CheckRun
		c.HeadBranch = c.CheckSuite.HeadBranch
	}
	return nameCITasks(tx, eventID, repo, c.HeadBranch, c.HeadSHA, c.PullRequests)
}

// nameCITasks records on a CI event the tasks its PRs and head branch
// correlate to. A merge-queue branch names its PR; any other branch is read
// with the task branch template. Only when neither names a task does the head
// sha decide, and there one attributed task is required — several means the
// correlation is ambiguous. One task is written as "task", several as "tasks".
func nameCITasks(tx *sql.Tx, eventID int64, repo, branch, sha string, prs []ghPRRef) error {
	numbers := make([]int64, 0, len(prs)+1)
	for _, pr := range prs {
		numbers = append(numbers, pr.Number)
	}
	var tasks []string
	if m := mergeGroupHeadRef.FindStringSubmatch(branch); m != nil {
		if n, err := strconv.ParseInt(m[1], 10, 64); err == nil {
			numbers = append(numbers, n)
		}
	} else if branch != "" {
		id, err := store.TaskIDForRef(tx, branch)
		if err != nil {
			return err
		}
		if id != "" {
			tasks = append(tasks, id)
		}
	}
	for _, n := range numbers {
		id, err := store.PRTaskID(tx, repo, n)
		if err != nil {
			return err
		}
		if id != "" && !slices.Contains(tasks, id) {
			tasks = append(tasks, id)
		}
	}
	if len(tasks) == 0 && sha != "" {
		bySHA, err := store.TaskIDsForSHA(tx, repo, sha)
		if err != nil {
			return err
		}
		if len(bySHA) == 1 {
			tasks = bySHA
		}
	}
	switch len(tasks) {
	case 0:
		return nil
	case 1:
		return store.MergeEventPayload(tx, eventID, map[string]any{"task": tasks[0]})
	}
	slices.Sort(tasks)
	return store.MergeEventPayload(tx, eventID, map[string]any{"tasks": tasks})
}

func (a *applier) applyRelease(tx *sql.Tx, eventID int64, repo string, body []byte, resolvedCommitish string) error {
	var p struct {
		Release struct {
			TagName         string    `json:"tag_name"`
			TargetCommitish string    `json:"target_commitish"`
			PublishedAt     time.Time `json:"published_at"`
		} `json:"release"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return fmt.Errorf("parse release payload: %w", err)
	}
	now := a.st.Now()
	publishedAt := p.Release.PublishedAt
	if publishedAt.IsZero() {
		publishedAt = now
	}

	// Resolve the release frontier first, so the artifact can be attributed
	// to a real commit. Prefer the tagged commit itself, so a backport tag
	// covers only what it actually contains. A pre-resolved sha (ServeHTTP
	// turned a branch name into a commit) takes precedence; otherwise use the
	// payload's own commitish, which may itself already be a sha. Neither may
	// resolve, in which case the release covers main's head as of this
	// webhook's arrival, which is right for release-on-merge.
	commitish := resolvedCommitish
	if commitish == "" {
		commitish = p.Release.TargetCommitish
	}
	frontier, err := store.MainIDForSHA(tx, repo, commitish)
	if err != nil {
		return err
	}
	if frontier == nil {
		if frontier, err = store.LatestMainID(tx, repo); err != nil {
			return err
		}
	}

	// The artifact's source_sha must be a commit, never a branch name: a
	// branch name can never match a Flux revision, so the artifact would be
	// permanently uncorrelatable. A resolved commit is used directly even when
	// it has not landed on main — a release branch's tip commonly hasn't, and a
	// backport tag's commit may predate the repo's onboarding. That commit is
	// either the one ServeHTTP resolved from a branch name, or the payload's
	// own commitish when it already was a sha. Otherwise the sha comes from the
	// frontier's main commit, or is left empty when neither resolved.
	sourceSHA := resolvedCommitish
	if sourceSHA == "" && isCommitSHA(p.Release.TargetCommitish) {
		sourceSHA = p.Release.TargetCommitish
	}
	if sourceSHA == "" && frontier != nil {
		if sourceSHA, err = store.MainSHAForID(tx, *frontier); err != nil {
			return err
		}
	}
	if _, err := store.CreateArtifact(tx, store.Artifact{
		Kind:      "git_tag",
		Name:      repo,
		Version:   p.Release.TagName,
		Repo:      repo,
		SourceSHA: sourceSHA,
		BuiltAt:   p.Release.PublishedAt,
	}); err != nil {
		return err
	}

	if frontier == nil {
		return nil
	}
	if err := store.SetReleaseFrontier(tx, repo, p.Release.TagName, *frontier, publishedAt); err != nil {
		return err
	}
	return resolveTasksBelow(tx, now, repo, *frontier, eventID)
}

// applyRegistryPackage mints a docker_image artifact from a container push.
// The artifact is keyed by (image name, tag) so FindArtifactByImage and the
// Flux digest correlation can both reach it; a version with no container tag
// has no key to store under and is recorded as an event only.
func (a *applier) applyRegistryPackage(tx *sql.Tx, repo string, body []byte) error {
	var p struct {
		RegistryPackage struct {
			Name           string `json:"name"`
			PackageType    string `json:"package_type"`
			PackageVersion struct {
				Version           string    `json:"version"`
				TargetCommitish   string    `json:"target_commitish"`
				CreatedAt         time.Time `json:"created_at"`
				PackageURL        string    `json:"package_url"`
				ContainerMetadata struct {
					Tag struct {
						Name   string `json:"name"`
						Digest string `json:"digest"`
					} `json:"tag"`
				} `json:"container_metadata"`
			} `json:"package_version"`
		} `json:"registry_package"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return fmt.Errorf("parse registry_package payload: %w", err)
	}
	pkg := p.RegistryPackage
	if !strings.EqualFold(pkg.PackageType, "CONTAINER") &&
		!strings.EqualFold(pkg.PackageType, "docker") {
		return nil
	}
	tag := pkg.PackageVersion.ContainerMetadata.Tag.Name
	if tag == "" {
		// An untagged push (digest-only) has no artifact key. Recording the
		// event is the whole effect; a later tagged push carries the same
		// digest.
		return nil
	}

	// The image name must match what a Kubernetes image reference says, so
	// splitImage's (name, tag) split lines up: prefer package_url, which is
	// the registry-qualified name. Without it, reconstruct the GHCR name —
	// registry_package container deliveries come from GHCR — because the bare
	// package name never matches a "ghcr.io/owner/name" image reference.
	name := pkg.PackageVersion.PackageURL
	if name == "" {
		owner, _, _ := strings.Cut(repo, "/")
		name = "ghcr.io/" + owner + "/" + pkg.Name
	}
	digest := pkg.PackageVersion.ContainerMetadata.Tag.Digest
	if digest == "" {
		digest = pkg.PackageVersion.Version
	}
	var digestPtr *string
	if strings.HasPrefix(digest, "sha256:") {
		digestPtr = &digest
	}
	builtAt := pkg.PackageVersion.CreatedAt
	if builtAt.IsZero() {
		builtAt = a.st.Now()
	}

	_, err := store.CreateArtifact(tx, store.Artifact{
		Kind:      "docker_image",
		Name:      name,
		Version:   tag,
		Digest:    digestPtr,
		Repo:      repo,
		SourceSHA: pkg.PackageVersion.TargetCommitish,
		BuiltAt:   builtAt,
	})
	return err
}
