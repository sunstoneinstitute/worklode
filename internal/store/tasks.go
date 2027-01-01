package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/blobref"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/secrets"

	"github.com/sunstoneinstitute/worklode/internal/ns"
)

// TaskInput carries the fields for creating a new task. Draft creates the
// task in state "draft" (not claimable) instead of the default "ready".
// Concern is optional ("" means no concern); needs_decomposition is not a
// creation input — new tasks always start with the column default (false).
type TaskInput struct {
	ProjectID string
	Title     string
	Body      string
	Priority  string
	Kind      string
	Concern   string
	Secrets   []string
	CreatedBy string
	Draft     bool
	Skills    []string
	// Due is YYYY-MM-DD, or "" for none (WL-REQ-1796).
	Due string
	// PlanDoc is the plan document this task was minted from (0 = none).
	// Written only by AcceptDoc's plan branch (WL-REQ-172) — no other caller
	// sets it.
	PlanDoc int64
	// PlanTaskKey is the title of the ## Tasks declaration this task was
	// minted from — the declaration's identity, which a re-accept matches
	// against to mint only what has no row yet (WL-REQ-172). Required exactly
	// when PlanDoc is set (a CHECK constraint holds the pair together), and
	// written only by AcceptDoc's plan branch.
	//
	// It is stored rather than derived from Title because a minted task's
	// title is execution fact: editing it must not detach the task from its
	// declaration and have the next re-accept mint a duplicate.
	PlanTaskKey string
	// AboutDoc is the document this task is about (0 = none) — the review or
	// design task's reference to the document that triggered its minting
	// (WL-RULE-179). Distinct from PlanDoc.
	AboutDoc int64
	// AboutAnchor narrows AboutDoc to one section ("sec-3"), "" for the whole
	// document. Written by the escalation path (WL-REQ-171), which dedups on the
	// (AboutDoc, AboutAnchor) pair.
	AboutAnchor string
	// AboutRule and AboutRuleVersion name the rule version a review task
	// judges (WL-REQ-1929); both are 0 for none.
	AboutRule        int64
	AboutRuleVersion int
	// InformedBy is the event that caused this task to be minted (0 = none):
	// its prov:wasInformedBy relation (WL-REQ-109).
	InformedBy int64
}

// TaskFilter narrows ListTasks. Zero-valued fields do not filter. Parent
// selects the direct children of one task.
type TaskFilter struct {
	Project  string
	States   []string
	Priority string
	Kind     string
	Parent   string
	Assignee string
	// HasChildren narrows to containers — tasks with at least one childOf
	// child. Container-ness is inferred from the edges, so this is the only
	// selector for it; no kind declares one (WL-REQ-88).
	HasChildren bool
	// Milestone narrows to the tasks attached to this milestone and their
	// childOf descendants, which carry no milestone of their own.
	Milestone string
	// Repo narrows to the tasks of the project that owns this "owner/name"
	// repo. A repo maps to at most one project (project_repos.repo is
	// UNIQUE), so this is Project by another key — the one a client running
	// inside a checkout actually has.
	Repo string
	// UpdatedSince narrows to the tasks touched at or after this instant —
	// the incremental fetch a polling mirror makes with the highest
	// updated_at it has already seen. The zero value does not filter.
	UpdatedSince time.Time
	// PlanDoc narrows to the tasks minted from this plan document (0 = none)
	// — the query that is the plan's task set (WL-REQ-172).
	PlanDoc int64
	// AboutDoc narrows to the tasks that reference this document (0 = none)
	// — the review/design task set a document's lifecycle minted (WL-RULE-179).
	AboutDoc int64
	// Deleted switches the list from live tasks to tombstoned ones (WL-REQ-117).
	// It is a switch, not an addition: a list mixing the two invites acting on
	// a row that is not there. The zero value lists live tasks, which is what
	// every caller that predates the tombstone meant.
	Deleted bool
	// OmitBody reads every body as "", for lists that never show one
	// (WL-REQ-1846).
	OmitBody bool
}

// Edge is a typed, directed link between two tasks. "A buildDependsOn B" and
// "A specDependsOn B" mean A is blocked until B satisfies the edge (see
// edgeBlocks); "A deployDependsOn B" holds only the merge of A's work (see
// deploySatisfied); "A childOf B" makes B a container. Source says who wrote it:
// manual, plan or derived (WL-REQ-1901).
type Edge struct {
	FromTask string
	ToTask   string
	Type     string
	Source   string
}

// legalTransitions is the complete task state machine: draft → ready →
// in_progress → in_review → merged → deployed_dev → deployed_prod, with
// released as the terminal for release-based repos, backward moves
// in_progress → ready and in_review → in_progress, direct-to-main jumps
// ready|in_progress → merged, and abandoned reachable from every
// pre-merged state. completed (work done with no pull request, WL-REQ-1884)
// is reachable from ready, in_progress and in_review, and sits outside the
// delivery axis. Terminal-ish states are not strictly terminal: reopen
// returns to ready (a fresh claim is then required).
var legalTransitions = map[[2]string]bool{
	{"draft", "ready"}:                true,
	{"ready", "in_progress"}:          true,
	{"ready", "in_review"}:            true,
	{"in_progress", "in_review"}:      true,
	{"in_progress", "ready"}:          true,
	{"in_review", "in_progress"}:      true,
	{"ready", "merged"}:               true,
	{"in_progress", "merged"}:         true,
	{"in_review", "merged"}:           true,
	{"merged", "deployed_dev"}:        true,
	{"merged", "deployed_prod"}:       true,
	{"merged", "released"}:            true,
	{"deployed_dev", "deployed_prod"}: true,
	{"deployed_dev", "released"}:      true,
	{"draft", "abandoned"}:            true,
	{"ready", "abandoned"}:            true,
	{"in_progress", "abandoned"}:      true,
	{"in_review", "abandoned"}:        true,
	{"merged", "ready"}:               true,
	{"deployed_dev", "ready"}:         true,
	{"deployed_prod", "ready"}:        true,
	{"released", "ready"}:             true,
	{"abandoned", "ready"}:            true,
	{"ready", "completed"}:            true,
	{"in_progress", "completed"}:      true,
	{"in_review", "completed"}:        true,
	{"completed", "ready"}:            true,
}

// allStates returns every state the task machine can occupy, sorted. It is
// derived from legalTransitions rather than listed, so it cannot fall behind
// the machine; TestTaskStateShapeMatchesStateMachine pins ns/shapes.ttl's
// wl:taskState sh:in list against it.
func allStates() []string {
	seen := make(map[string]bool, 16)
	for pair := range legalTransitions {
		seen[pair[0]] = true
		seen[pair[1]] = true
	}
	return slices.Sorted(maps.Keys(seen))
}

// validTaskKinds mirrors the tasks.kind CHECK constraint (via ns.TaskKinds,
// the same source the API gate uses), so a store caller cannot write a kind
// Postgres would refuse with a raw constraint error (WL-101).
var validTaskKinds = ns.Set(ns.TaskKinds)

// containerForbiddenStates are the delivery states a task with children can
// never occupy. They are earned by observed deploy facts about a specific
// commit (WL-REQ-113) and a container has no commit of its own. Checked on
// both ends of a transition so `lode task set state merged` on a parent
// reports the roll-up rule instead of a from-state mismatch.
var containerForbiddenStates = map[string]bool{
	"in_review": true, "deployed_dev": true, "deployed_prod": true, "released": true,
}

// ManualTransition moves taskID to target from its current state for a manual
// caller. A task with children cannot be set to merged or completed by hand:
// the roll-up earns those states from its children (WL-REQ-90). The roll-up
// itself goes through Transition, which stays open to them.
func ManualTransition(tx *sql.Tx, now time.Time, taskID, target string, eventID int64) error {
	if err := RefuseStageTask(tx, taskID); err != nil {
		return err
	}
	cur, err := TaskState(tx, taskID)
	if err != nil {
		return err
	}
	if target == "merged" || target == "completed" {
		container, err := hasChildren(tx, taskID)
		if err != nil {
			return err
		}
		if container {
			return fmt.Errorf("task %s has children: its state follows them, so it cannot be set to %s by hand (close its children instead): %w",
				taskID, target, ErrBadTransition)
		}
	}
	return Transition(tx, now, taskID, cur, target, eventID)
}

// ValidDue reports whether s is empty or a real YYYY-MM-DD date (WL-REQ-1796).
func ValidDue(s string) error {
	if s == "" {
		return nil
	}
	if d, err := time.Parse("2006-01-02", s); err != nil || d.Format("2006-01-02") != s {
		return fmt.Errorf("due must be YYYY-MM-DD: %w", ErrInvalidInput)
	}
	return nil
}

func dueArg(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// CreateTask allocates the next <KEY>-<n> id from the project's counter and
// inserts the task inside the given transaction. It is meant to be called
// from a RecordEvent apply callback with the store's clock as now, and
// appends a state_log row attributed to eventID.
func CreateTask(tx *sql.Tx, now time.Time, in TaskInput, eventID int64) (*model.Task, error) {
	in.Body = normalizeBody("task", in.Body)
	if in.Concern != "" && !ValidConcern(in.Concern) {
		return nil, fmt.Errorf("unknown concern %q: %w", in.Concern, ErrInvalidInput)
	}
	if err := lintUsabilityAlt(in.Concern, in.Body); err != nil {
		return nil, err
	}
	if err := ValidDue(in.Due); err != nil {
		return nil, err
	}
	// Before the id is allocated: a rejected input must not burn a task number.
	skills, err := normalizePins(in.Skills)
	if err != nil {
		return nil, fmt.Errorf("create task: %w", err)
	}

	var n int64
	var key string
	var closed bool
	if err := tx.QueryRow(
		`UPDATE projects SET next_task_num = next_task_num + 1
		 WHERE id = $1 RETURNING key, next_task_num - 1, closed_at IS NOT NULL`, in.ProjectID,
	).Scan(&key, &n, &closed); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("project %s: %w", in.ProjectID, ErrNotFound)
		}
		return nil, fmt.Errorf("allocate task id: %w", err)
	}
	if closed {
		return nil, ErrProjectClosed
	}
	id := fmt.Sprintf("%s-%d", key, n)

	state := "ready"
	if in.Draft {
		state = "draft"
	}
	ts := now.UTC().Truncate(time.Second)

	var createdBy sql.NullString
	if in.CreatedBy != "" {
		createdBy = sql.NullString{String: in.CreatedBy, Valid: true}
	}
	var concern sql.NullString
	if in.Concern != "" {
		concern = sql.NullString{String: in.Concern, Valid: true}
	}
	skillsJSON, err := json.Marshal(skills)
	if err != nil {
		return nil, fmt.Errorf("marshal task %s skills: %w", id, err)
	}
	secretsVal, err := secretsJSON(in.Secrets)
	if err != nil {
		return nil, err
	}
	secretNames := in.Secrets
	if secretNames == nil {
		secretNames = []string{}
	}
	_, err = tx.Exec(
		`INSERT INTO tasks (id, project_id, title, body, priority, kind, state, concern, created_by, created_at, updated_at, skills, secrets, plan_doc, plan_task_key, about_doc, about_anchor, due, informed_by, about_rule, about_rule_version)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12::jsonb, $13::jsonb, $14, $15, $16, $17, $18, $19, $20, $21)`,
		id, in.ProjectID, in.Title, in.Body, in.Priority, in.Kind, state, concern, createdBy, ts, ts,
		string(skillsJSON), string(secretsVal), nullID(in.PlanDoc), nullText(in.PlanTaskKey), nullID(in.AboutDoc),
		nullText(in.AboutAnchor), dueArg(in.Due), nullID(in.InformedBy),
		nullID(in.AboutRule), nullID(int64(in.AboutRuleVersion)),
	)
	if err != nil {
		if mapped := rallyUniqueConflict(err, id); mapped != err {
			return nil, mapped
		}
		return nil, fmt.Errorf("insert task %s: %w", id, err)
	}
	if err := LogChange(tx, "task", id, eventID,
		map[string]string{"field": "state", "new": state}); err != nil {
		return nil, err
	}
	if err := deriveNodeRefs(tx, "task", id, nil); err != nil {
		return nil, err
	}
	created := &model.Task{
		ID:          id,
		Project:     in.ProjectID,
		Title:       model.Markdown(in.Title),
		Body:        model.Markdown(in.Body),
		Priority:    in.Priority,
		Kind:        in.Kind,
		State:       state,
		Concern:     in.Concern,
		CreatedBy:   in.CreatedBy,
		CreatedAt:   ts,
		UpdatedAt:   ts,
		Skills:      skills,
		Secrets:     secretNames,
		PlanDoc:     in.PlanDoc,
		AboutDoc:    in.AboutDoc,
		AboutAnchor: in.AboutAnchor,
		Due:         in.Due,
		InformedBy:  in.InformedBy,
	}
	created.Branch = BranchFor(created)
	return created, nil
}

// Transition moves a task from one state to another inside the given
// transaction. The move must be in legalTransitions and the task's current
// state must equal from (otherwise ErrBadTransition; unknown task is
// ErrNotFound). A task with children is additionally barred from every
// delivery state (see containerForbiddenStates), since its state is driven
// entirely by its children. It bumps updated_at and appends a state_log row attributed to
// eventID. A task with a parent rolls that parent up in the same transaction
// (see resolveParent).
func Transition(tx *sql.Tx, now time.Time, taskID, from, to string, eventID int64) error {
	if !legalTransitions[[2]string{from, to}] {
		return fmt.Errorf("task %s: %s -> %s: %w", taskID, from, to, ErrBadTransition)
	}
	var current string
	err := tx.QueryRow(`SELECT state FROM tasks WHERE id = $1`, taskID).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("task %s: %w", taskID, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("get task %s state: %w", taskID, err)
	}
	return transitionKnown(tx, now, taskID, current, from, to, eventID)
}

// transitionKnown is Transition for a caller that already read the task's
// state in this transaction under FOR UPDATE: current is that read. Holding
// the row lock is what makes passing the value in equivalent to re-reading it
// — nothing else can move the task until the transaction ends — so a caller
// whose read was unlocked must call Transition and pay for the re-read.
//
// The from/current split is kept rather than collapsed: from is what the
// caller believes and current is what the row says, and the mismatch between
// them is the ErrBadTransition this function reports.
func transitionKnown(tx *sql.Tx, now time.Time, taskID, current, from, to string, eventID int64) error {
	// An idea in intake moves only by its gates and sign-offs. A lease taken
	// before that was so may still end.
	if from != "in_progress" || to != "ready" {
		if err := refuseIntakeTask(tx, taskID); err != nil {
			return err
		}
	}
	return applyTransition(tx, now, taskID, current, from, to, eventID)
}

// applyTransition is transitionKnown without the refusal of intake tasks. Only
// intake's own acts call it directly.
func applyTransition(tx *sql.Tx, now time.Time, taskID, current, from, to string, eventID int64) error {
	if !legalTransitions[[2]string{from, to}] {
		return fmt.Errorf("task %s: %s -> %s: %w", taskID, from, to, ErrBadTransition)
	}
	// Only a move touching a forbidden state pays for the children lookup.
	if containerForbiddenStates[from] || containerForbiddenStates[to] {
		container, err := hasChildren(tx, taskID)
		if err != nil {
			return err
		}
		if container {
			return fmt.Errorf("task %s has children: its state follows them, so it cannot move from %s to %s (close its children instead): %w",
				taskID, strings.ReplaceAll(from, "_", " "), strings.ReplaceAll(to, "_", " "), ErrBadTransition)
		}
	}
	if current != from {
		return fmt.Errorf("task %s is in state %s, not %s: %w", taskID, current, from, ErrBadTransition)
	}
	if to == "in_review" {
		if err := checkAuthoringReviewable(tx, taskID); err != nil {
			return err
		}
	}
	if to == "completed" {
		if err := checkNoPullRequests(tx, taskID); err != nil {
			return err
		}
	}

	_, err := tx.Exec(
		`UPDATE tasks SET state = $1, updated_at = $2 WHERE id = $3`,
		to, now.UTC(), taskID,
	)
	if err != nil {
		if mapped := rallyUniqueConflict(err, taskID); mapped != err {
			return mapped
		}
		return fmt.Errorf("update task %s state: %w", taskID, err)
	}
	if err := LogChange(tx, "task", taskID, eventID,
		map[string]string{"field": "state", "old": from, "new": to}); err != nil {
		return err
	}
	// A task reaches a landing state from in_review, in_progress or ready, so
	// the close keys on to alone (WL-REQ-1324).
	if to == "merged" || to == "abandoned" || to == "completed" {
		if err := closeTaskReview(tx, now, taskID, to, eventID); err != nil {
			return err
		}
	}
	if err := resolveParent(tx, now, taskID, eventID); err != nil {
		return err
	}
	if err := settlePlan(tx, now, taskID, eventID); err != nil {
		return err
	}
	// A recompute while the task was closed dropped the derived edges to it,
	// so a reopen puts them back (WL-REQ-1901).
	if to == "ready" && deliveredStateSet[from] {
		_, _, err = RecomputeDerivedDependencies(tx, now, eventID)
	}
	return err
}

// checkNoPullRequests refuses completing a task that has a pull request in any
// state: such a task is delivered by merging or abandoned (WL-REQ-1884).
func checkNoPullRequests(tx *sql.Tx, taskID string) error {
	rows, err := tx.Query(
		`SELECT repo, number FROM github_pull_requests WHERE task_id = $1 ORDER BY repo, number`, taskID)
	if err != nil {
		return fmt.Errorf("list pull requests of task %s: %w", taskID, err)
	}
	defer rows.Close()
	var refs []string
	for rows.Next() {
		var repo string
		var n int
		if err := rows.Scan(&repo, &n); err != nil {
			return fmt.Errorf("scan pull request of task %s: %w", taskID, err)
		}
		refs = append(refs, fmt.Sprintf("%s#%d", repo, n))
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("list pull requests of task %s: %w", taskID, err)
	}
	if len(refs) > 0 {
		return fmt.Errorf("task %s has pull requests (%s): merge or abandon it instead of completing: %w",
			taskID, strings.Join(refs, ", "), ErrBadTransition)
	}
	return nil
}

// TaskState returns the current state of a task inside the given transaction
// (ErrNotFound if the task does not exist). Use it when the from-state of a
// Transition must be read atomically with the transition itself.
func TaskState(tx *sql.Tx, taskID string) (string, error) {
	var state string
	err := tx.QueryRow(`SELECT state FROM tasks WHERE id = $1`, taskID).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("task %s: %w", taskID, ErrNotFound)
	}
	if err != nil {
		return "", fmt.Errorf("get task %s state: %w", taskID, err)
	}
	return state, nil
}

// validPriorities is the tasks.priority CHECK constraint, mirrored in Go so
// callers get a clean error instead of a raw constraint violation.
var validPriorities = ns.Set(model.TaskPriorities)

// validConcerns is the tasks.concern CHECK constraint, mirrored in Go so
// callers get a clean error instead of a raw constraint violation.
var validConcerns = ns.Set(model.TaskConcerns)

// ValidConcern reports whether s is one of the recognized task concerns.
func ValidConcern(s string) bool {
	return validConcerns[s]
}

// lintUsabilityAlt refuses a body embedding an image with no alt text at all
// (`![](…)`) on a task whose concern is usability -- WL-REQ-225 Q021.1. A
// basename-derived alt (`![shot.png](…)`, `lode task attach`'s default when
// `--alt` is not given) is a worse default than real alt text but a
// non-empty one, and stays an acceptable fallback; only true `![]()` trips
// this. Scoped to usability rather than every task: the check is meant to be
// annoying on the tasks where it earns its keep, not a body-wide rule.
func lintUsabilityAlt(concern, body string) error {
	if concern != "usability" || body == "" {
		return nil
	}
	if bad := blobref.EmptyAltImages(body); len(bad) > 0 {
		return fmt.Errorf(
			"body has %d image(s) with no alt text (usability tasks require it): %w",
			len(bad), ErrInvalidInput)
	}
	return nil
}

// secretsJSON marshals a secret-name list for the tasks.secrets jsonb column,
// validating every name. nil marshals as [].
func secretsJSON(names []string) ([]byte, error) {
	for _, n := range names {
		if !secrets.ValidName(n) {
			return nil, fmt.Errorf("invalid secret name %q: %w", n, ErrInvalidInput)
		}
	}
	if names == nil {
		names = []string{}
	}
	return json.Marshal(names)
}

// checkKindRetag checks both kinds' mutability and the target kind's
// permissions against the task's existing state. The row lock serializes
// retags with claims, decomposition, and other retags.
func checkKindRetag(tx *sql.Tx, id, kind string) error {
	policy, err := taskKindPolicy(kind)
	if err != nil {
		return err
	}
	var current string
	if err := tx.QueryRow(`SELECT kind FROM tasks WHERE id = $1 FOR UPDATE`, id).Scan(&current); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("task %s: %w", id, ErrNotFound)
		}
		return fmt.Errorf("lock task %s: %w", id, err)
	}
	previous, err := taskKindPolicy(current)
	if err != nil {
		return err
	}
	if current == kind {
		return nil
	}
	if !previous.KindMutable || !policy.KindMutable {
		fixed := current
		if !policy.KindMutable {
			fixed = kind
		}
		return fmt.Errorf("kind %s is fixed when the task is created: create a new task instead of retyping this one: %w", fixed, ErrInvalidInput)
	}
	if !policy.AllowsChildren {
		container, err := hasChildren(tx, id)
		if err != nil {
			return err
		}
		if container {
			return fmt.Errorf("task %s has children, which a %s cannot: %w", id, kind, ErrInvalidInput)
		}
	}
	if !policy.Claimable {
		lease, err := activeLeaseTx(tx, id)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		if err == nil {
			return fmt.Errorf("task %s is held by %s in %s and a %s is never claimed; release it first: %w", id, lease.ActorID, lease.Worktree, kind, ErrInvalidInput)
		}
	}
	// Rally membership comes only from dependency edges; plan ordering must not
	// introduce a second set. PlanMintable governs creation, not retagging.
	if policy.AllowsDecisions && policy.CanBlock && kind != ns.TaskKindRally {
		return nil
	}
	var decisions, blocks int
	var planned bool
	if err := tx.QueryRow(
		`SELECT (SELECT count(*) FROM decisions WHERE task_id = $1),
          (SELECT count(DISTINCT from_task) FROM task_edges WHERE to_task = $1 AND type IN `+dependencyTypes+`),
          COALESCE((SELECT plan_doc IS NOT NULL FROM tasks WHERE id = $1), false)`,
		id).Scan(&decisions, &blocks, &planned); err != nil {
		return fmt.Errorf("kind retag checks for %s: %w", id, err)
	}
	if kind == ns.TaskKindRally && planned {
		return fmt.Errorf("task %s was minted from a plan, which a rally cannot be (a plan orders its blockers, and a rally's members are its dependency edges): %w", id, ErrInvalidInput)
	}
	if !policy.AllowsDecisions && decisions > 0 {
		return fmt.Errorf("task %s carries %d decision row(s), which a %s cannot: %w", id, decisions, kind, ErrInvalidInput)
	}
	if !policy.CanBlock && blocks > 0 {
		return fmt.Errorf("task %s blocks %d task(s), which a %s cannot: %w", id, blocks, kind, ErrInvalidInput)
	}
	return nil
}

// UpdateTaskFields updates the non-nil fields of a task inside the given
// transaction and bumps updated_at. Returns ErrNotFound if the task does not
// exist. A nil field is left unchanged; all-nil is a no-op (existence is
// still checked). concern follows special clearing rules: "" or "none" clears
// it to NULL; any other value must be a valid concern. A blank title is
// rejected, mirroring CreateTask: every task keeps a title for its whole life.
// secretNames, when non-nil, replaces the whole tasks.secrets list.
// humanOnly, when non-nil, sets or clears the flag that keeps a task out of
// the ranked ready set (readyCandidates) without blocking a claim by id. kind,
// when non-nil, retags the task (WL-101) — validated against validKinds
// here as well as at the API gate, so no store caller can write a kind the
// CHECK constraint would refuse with a raw error. milestone, when non-nil,
// follows concern's clearing rule ("" or "none" clears it to NULL); any
// other value must name a milestone in the task's own project (WL-REQ-120) — a
// cross-project attach and an unknown milestone are both ErrInvalidInput,
// checked inside this transaction against the task's current project.
//
// An idea in intake is ErrProcess: its title and body are the idea's, so they
// change there. A system rewrite of one uses writeTaskFields.
func UpdateTaskFields(tx *sql.Tx, now time.Time, id string, title, body *model.Markdown, priority, concern *string, secretNames *[]string, needsDecomposition, humanOnly *bool, kind, milestone, due *string) error {
	if err := RefuseStageTask(tx, id); err != nil {
		return err
	}
	if err := refuseIntakeTask(tx, id); err != nil {
		return err
	}
	return writeTaskFields(tx, now, id, title, body, priority, concern, secretNames, needsDecomposition, humanOnly, kind, milestone, due)
}

func writeTaskFields(tx *sql.Tx, now time.Time, id string, title, body *model.Markdown, priority, concern *string, secretNames *[]string, needsDecomposition, humanOnly *bool, kind, milestone, due *string) error {
	if body != nil {
		n := model.Markdown(normalizeBody("task", string(*body)))
		body = &n
	}
	if due != nil {
		if err := ValidDue(*due); err != nil {
			return err
		}
	}
	if title != nil && strings.TrimSpace(string(*title)) == "" {
		return fmt.Errorf("title must not be blank: %w", ErrInvalidInput)
	}
	if priority != nil && !validPriorities[*priority] {
		return fmt.Errorf("unknown priority %q: %w", *priority, ErrInvalidInput)
	}
	if concern != nil && *concern != "" && *concern != "none" && !ValidConcern(*concern) {
		return fmt.Errorf("unknown concern %q: %w", *concern, ErrInvalidInput)
	}
	if kind != nil {
		if !validTaskKinds[*kind] {
			return fmt.Errorf("unknown kind %q: %w", *kind, ErrInvalidInput)
		}
		if err := checkKindRetag(tx, id, *kind); err != nil {
			return err
		}
	}
	if milestone != nil && *milestone != "" && *milestone != "none" {
		var milestoneProject string
		if err := tx.QueryRow(`SELECT project_id FROM milestones WHERE id = $1`, *milestone).
			Scan(&milestoneProject); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("unknown milestone %s: %w", *milestone, ErrInvalidInput)
			}
			return fmt.Errorf("look up milestone %s: %w", *milestone, err)
		}
		var taskProject string
		if err := tx.QueryRow(`SELECT project_id FROM tasks WHERE id = $1`, id).
			Scan(&taskProject); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("task %s: %w", id, ErrNotFound)
			}
			return fmt.Errorf("look up task %s project: %w", id, err)
		}
		if milestoneProject != taskProject {
			return fmt.Errorf("cross-project milestone %s (%s) for task %s (%s): %w",
				*milestone, milestoneProject, id, taskProject, ErrInvalidInput)
		}
	}
	if body != nil {
		// The lint depends on the task's concern, and this call may be
		// touching only the body -- concern nil means "leave unchanged", not
		// "no concern" -- so an edit that doesn't also set concern has to
		// read the current one to know whether it applies.
		effConcern := ""
		if concern != nil {
			effConcern = *concern
		} else {
			if err := tx.QueryRow(`SELECT COALESCE(concern, '') FROM tasks WHERE id = $1`, id).
				Scan(&effConcern); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return fmt.Errorf("task %s: %w", id, ErrNotFound)
				}
				return fmt.Errorf("get task %s concern: %w", id, err)
			}
		}
		if err := lintUsabilityAlt(effConcern, string(*body)); err != nil {
			return err
		}
	}
	var sets []string
	var args []any
	set := func(column string, value any) {
		args = append(args, value)
		sets = append(sets, fmt.Sprintf("%s = $%d", column, len(args)))
	}
	if title != nil {
		set("title", *title)
	}
	if body != nil {
		set("body", *body)
	}
	if priority != nil {
		set("priority", *priority)
	}
	if concern != nil {
		if *concern == "" || *concern == "none" {
			set("concern", sql.NullString{})
		} else {
			set("concern", sql.NullString{String: *concern, Valid: true})
		}
	}
	if secretNames != nil {
		val, err := secretsJSON(*secretNames)
		if err != nil {
			return err
		}
		set("secrets", val)
	}
	if needsDecomposition != nil {
		set("needs_decomposition", *needsDecomposition)
	}
	if humanOnly != nil {
		set("human_only", *humanOnly)
	}
	if due != nil {
		set("due", dueArg(*due))
	}
	if kind != nil {
		set("kind", *kind)
	}
	if milestone != nil {
		if *milestone == "" || *milestone == "none" {
			set("milestone_id", sql.NullString{})
		} else {
			set("milestone_id", sql.NullString{String: *milestone, Valid: true})
		}
	}
	set("updated_at", now.UTC())
	args = append(args, id)
	derive := func() error { return nil }
	if title != nil || body != nil {
		var err error
		if derive, err = refsBefore(tx, "task", id); err != nil {
			return err
		}
	}

	res, err := tx.Exec(
		fmt.Sprintf(`UPDATE tasks SET %s WHERE id = $%d`, strings.Join(sets, `, `), len(args)),
		args...)
	if err != nil {
		if mapped := rallyUniqueConflict(err, id); mapped != err {
			return mapped
		}
		return fmt.Errorf("update task %s: %w", id, err)
	}
	if err := requireOneAffected(res, "update task "+id,
		fmt.Errorf("task %s: %w", id, ErrNotFound)); err != nil {
		return err
	}
	return derive()
}

// taskColumns is the SELECT list scanTask expects, in order. skills,
// secrets, plan_doc and about_doc are last so positional scans elsewhere are
// unaffected by their addition. skills and secrets are "jsonb NOT NULL
// DEFAULT '[]'" (see migrations 0007 and 0024), so a bare cast is enough — no
// coalesce needed; plan_doc and about_doc are nullable bigints (migrations
// 0027 and 0028), scanned into sql.NullInt64. The three tombstone columns
// (migration 0034) are all-null or all-set together, human_only (migration
// 0060), milestone_id (migration 0062) and about_anchor (migration 0078) and due (migration 0108) and
// informed_by are
// last for the same append-only reason.
// prefixedTaskColumns below requires each entry to be comma-free.
const taskColumns = `id, project_id, title, body, priority, kind, state, concern, assignee, needs_decomposition, created_by, created_at, updated_at, skills::text, secrets::text, plan_doc, about_doc, deleted_at, deleted_by, delete_justification, human_only, milestone_id, about_anchor, due::text, informed_by`

// taskColumnsT is taskColumns under the `t` alias, for the queries that join
// tasks against another table.
var taskColumnsT = qualifyColumns(taskColumns, "t")

// taskColumnsNoBody is taskColumns with body read as NULL, so a list that
// shows no body does not ship them out of Postgres (WL-REQ-1846).
var taskColumnsNoBody = strings.Replace(taskColumns, ", body,", ", NULL::text AS body,", 1)

type rowScanner interface {
	Scan(dest ...any) error
}

func scanTask(row rowScanner) (*model.Task, error) {
	var t model.Task
	var body, createdBy, concern, assignee sql.NullString
	var skillsJSON, secretsCol string
	var planDoc, aboutDoc, informedBy sql.NullInt64
	var deletedAt sql.NullTime
	var deletedBy, justification sql.NullString
	var milestone, aboutAnchor, due sql.NullString
	if err := row.Scan(&t.ID, &t.Project, &t.Title, &body, &t.Priority, &t.Kind,
		&t.State, &concern, &assignee, &t.NeedsDecomposition, &createdBy, &t.CreatedAt, &t.UpdatedAt, &skillsJSON, &secretsCol, &planDoc, &aboutDoc,
		&deletedAt, &deletedBy, &justification, &t.HumanOnly, &milestone, &aboutAnchor, &due, &informedBy); err != nil {
		return nil, err
	}
	t.Tombstone = tombstoneFrom(deletedAt, deletedBy, justification)
	t.PlanDoc = planDoc.Int64
	t.AboutDoc = aboutDoc.Int64
	t.AboutAnchor = aboutAnchor.String
	t.InformedBy = informedBy.Int64
	t.Due = due.String
	t.Body = model.Markdown(body.String)
	t.Concern = concern.String
	t.Assignee = assignee.String
	t.Milestone = milestone.String
	t.CreatedBy = createdBy.String
	t.CreatedAt = t.CreatedAt.UTC()
	t.UpdatedAt = t.UpdatedAt.UTC()
	if err := json.Unmarshal([]byte(skillsJSON), &t.Skills); err != nil {
		return nil, fmt.Errorf("unmarshal task %s skills: %w", t.ID, err)
	}
	if t.Skills == nil {
		t.Skills = []string{}
	}
	if err := json.Unmarshal([]byte(secretsCol), &t.Secrets); err != nil {
		return nil, fmt.Errorf("unmarshal task %s secrets: %w", t.ID, err)
	}
	if t.Secrets == nil {
		t.Secrets = []string{}
	}
	// Branch is derived, not stored: the server owns LODE_BRANCH_TEMPLATE and
	// is the authority on branch names (WL-REQ-267). Filling it here means every
	// path that reads a task serves the same name.
	t.Branch = BranchFor(&t)
	return &t, nil
}

// maxTaskPins caps a task's pinned skill list. Every pin is inlined whole
// into every brief for that task, so an unbounded list crowds out the task
// itself; 20 is far above any real pin set.
const maxTaskPins = 20

// normalizePins cleans a pinned-skill list: trim, drop blanks, dedupe keeping
// first-occurrence order. Both write paths use it — storing pins verbatim on
// create produced "pinned skill not found" warnings for whitespace and for
// the empty string in every brief the task ever served. Over the cap is an
// error rather than a silent truncation: a caller must not be told its pins
// were stored when some were dropped.
func normalizePins(skills []string) ([]string, error) {
	clean := make([]string, 0, len(skills))
	seen := map[string]bool{}
	for _, sk := range skills {
		sk = strings.TrimSpace(sk)
		if sk == "" || seen[sk] {
			continue
		}
		seen[sk] = true
		clean = append(clean, sk)
	}
	if len(clean) > maxTaskPins {
		return nil, fmt.Errorf("%d pinned skills exceeds the maximum of %d: %w",
			len(clean), maxTaskPins, ErrInvalidInput)
	}
	return clean, nil
}

// SetTaskSkills replaces the task's pinned skill names inside the given
// transaction and bumps updated_at, matching UpdateTaskFields and Transition.
// nil normalizes to an empty pin list rather than a SQL NULL — SkillsByNames
// reads the column with jsonb_array_elements_text, which errors on a JSON
// null. See normalizePins for the cleaning rules. Returns ErrNotFound if the
// task does not exist.
func SetTaskSkills(tx *sql.Tx, now time.Time, id string, skills []string) error {
	clean, err := normalizePins(skills)
	if err != nil {
		return fmt.Errorf("set task skills %s: %w", id, err)
	}
	b, err := json.Marshal(clean)
	if err != nil {
		return fmt.Errorf("set task skills %s: %w", id, err)
	}
	res, err := tx.Exec(`UPDATE tasks SET skills = $2::jsonb, updated_at = $3 WHERE id = $1`,
		id, string(b), now.UTC())
	if err != nil {
		return fmt.Errorf("set task skills %s: %w", id, err)
	}
	return requireOneAffected(res, "set task skills "+id,
		fmt.Errorf("task %s: %w", id, ErrNotFound))
}

// SetTaskPlan links task id to the plan document it executed:
// `lode task edit --plan` retrofitting a plan onto a task that was not
// minted from it. plan_task_key is set to the task's current title, the same
// value AcceptDoc's mint records for a task minted straight from a plan's
// `## Tasks` declaration (migration 0043) — there is no declaration behind
// this link, so the title is the only identity there is to key it on.
//
// Idempotent when the task already carries this planDoc. Refuses (all
// ErrInvalidInput) a task already linked to a different plan document, a
// planDoc that does not name a plan, or one in a different project than the
// task's own; ErrNotFound if the task does not exist.
func SetTaskPlan(tx *sql.Tx, now time.Time, taskID string, planDoc int64, eventID int64) error {
	var taskProject, title string
	var curPlanDoc sql.NullInt64
	if err := tx.QueryRow(`SELECT project_id, title, plan_doc FROM tasks WHERE id = $1`, taskID).
		Scan(&taskProject, &title, &curPlanDoc); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("task %s: %w", taskID, ErrNotFound)
		}
		return fmt.Errorf("look up task %s: %w", taskID, err)
	}
	if curPlanDoc.Valid {
		if curPlanDoc.Int64 == planDoc {
			return nil
		}
		return fmt.Errorf("task %s already carries plan doc %d: %w", taskID, curPlanDoc.Int64, ErrInvalidInput)
	}

	var docProject, docKind string
	if err := tx.QueryRow(`SELECT project_id, kind FROM docs WHERE id = $1`, planDoc).
		Scan(&docProject, &docKind); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("unknown document %d: %w", planDoc, ErrInvalidInput)
		}
		return fmt.Errorf("look up document %d: %w", planDoc, err)
	}
	if docKind != "plan" {
		return fmt.Errorf("document %d is a %s, not a plan: %w", planDoc, docKind, ErrInvalidInput)
	}
	if docProject != taskProject {
		return fmt.Errorf("cross-project plan %d (%s) for task %s (%s): %w",
			planDoc, docProject, taskID, taskProject, ErrInvalidInput)
	}

	if _, err := tx.Exec(`UPDATE tasks SET plan_doc = $1, plan_task_key = $2, updated_at = $3 WHERE id = $4`,
		planDoc, title, now.UTC(), taskID); err != nil {
		if isUniqueViolationOn(err, "tasks_plan_task_key") {
			return fmt.Errorf("plan %d already has a task titled %q: %w", planDoc, title, ErrInvalidInput)
		}
		return fmt.Errorf("set plan for task %s: %w", taskID, err)
	}
	return LogChange(tx, "task", taskID, eventID, map[string]any{"field": "plan_doc", "new": planDoc})
}

// SlugifyTitle turns a task title into a branch-name slug: lowercase, every
// run of non-alphanumeric (ASCII) characters becomes a single '-', leading and
// trailing '-' are trimmed, at most 40 characters, and "task" if nothing
// remains. Non-ASCII letters are treated as separators so slugs are always safe
// git branch components. It is the single source of truth for the branch
// naming convention (see BranchFor); the api package re-exports it.
func SlugifyTitle(title string) string {
	var b strings.Builder
	pendingDash := false
	for _, r := range strings.ToLower(title) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			if pendingDash && b.Len() > 0 {
				b.WriteByte('-')
			}
			pendingDash = false
			b.WriteRune(r)
		} else {
			pendingDash = true
		}
	}
	s := b.String()
	if len(s) > 40 {
		s = strings.TrimRight(s[:40], "-")
	}
	if s == "" {
		return "task"
	}
	return s
}

// GetTask looks up a task by id. Returns ErrNotFound if it does not exist.
func (s *Store) GetTask(ctx context.Context, id string) (*model.Task, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+taskColumns+` FROM tasks WHERE id = $1`, id)
	t, err := scanTask(row)
	if errors.Is(err, sql.ErrNoRows) {
		if to, ok := s.renamedTo(ctx, "task", id); ok {
			return s.GetTask(ctx, to)
		}
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get task %s: %w", id, err)
	}
	closed, err := s.ClosedTaskIDs(ctx, []string{id})
	if err != nil {
		return nil, fmt.Errorf("closed for task %s: %w", id, err)
	}
	t.Closed = closed[id]
	return t, nil
}

// taskListOrder renders the ORDER BY every task listing shares, over the
// given table alias: priority first (critical first), then the same order as
// model.CompareTaskIDs — key lexically, then the numeric suffix, so WL-9
// precedes WL-10 — but done in the database. Shared so a second listing (the
// tree's children) cannot order its rows differently from ListTasks. Pinned
// to model.CompareTaskIDs by TestListTasksOrderMatchesModelCompareTaskIDs and
// TestChildrenOfOrderMatchesModelCompareTaskIDs (WL-REQ-307 S3).
//
// WL-REQ-307 S4: this is the default order and tiebreak, never a ranking. `task
// critical-path` orders by the 005 ranking instead; `task list` and `task
// board` (this function) order by priority first, id second.
func taskListOrder(alias string) string {
	return ` ORDER BY CASE ` + alias + `.priority
	         WHEN 'critical' THEN 0
	         WHEN 'high' THEN 1
	         WHEN 'medium' THEN 2
	         ELSE 3
	       END, split_part(` + alias + `.id, '-', 1), CAST(split_part(` + alias + `.id, '-', 2) AS INTEGER)`
}

// ListTasks returns tasks matching the filter, ordered by priority (critical
// first), then by task id in model.CompareTaskIDs order (key lexically,
// suffix numerically, so WL-9 precedes WL-10).
func (s *Store) ListTasks(ctx context.Context, f TaskFilter) ([]model.Task, error) {
	cols := taskColumns
	if f.OmitBody {
		cols = taskColumnsNoBody
	}
	q := `SELECT ` + cols + ` FROM tasks`
	var conds []string
	var args sqlArgs
	// WL-REQ-117: a tombstoned task is out of every list by default.
	if f.Deleted {
		conds = append(conds, `deleted_at IS NOT NULL`)
	} else {
		conds = append(conds, `deleted_at IS NULL`)
	}
	if f.Project != "" {
		conds = append(conds, `project_id = `+args.next(f.Project))
	}
	if len(f.States) > 0 {
		conds = append(conds, `state = ANY(`+args.next(f.States)+`)`)
	}
	if f.Priority != "" {
		conds = append(conds, `priority = `+args.next(f.Priority))
	}
	if f.Kind != "" {
		conds = append(conds, `kind = `+args.next(f.Kind))
	}
	if f.PlanDoc != 0 {
		conds = append(conds, `plan_doc = `+args.next(f.PlanDoc))
	}
	if f.AboutDoc != 0 {
		conds = append(conds, `about_doc = `+args.next(f.AboutDoc))
	}
	if f.Assignee != "" {
		conds = append(conds, `assignee = `+args.next(f.Assignee))
	}
	if f.Parent != "" {
		conds = append(conds, `EXISTS (SELECT 1 FROM task_edges e
		          WHERE e.from_task = tasks.id AND e.to_task = `+args.next(f.Parent)+` AND e.type = 'childOf')`)
	}
	if f.Milestone != "" {
		conds = append(conds, `id IN (WITH RECURSIVE m(id) AS (
		              SELECT id FROM tasks WHERE milestone_id = `+args.next(f.Milestone)+`
		            UNION
		              SELECT e.from_task FROM task_edges e JOIN m ON e.to_task = m.id AND e.type = 'childOf'
		          ) SELECT id FROM m)`)
	}
	if f.HasChildren {
		// Only live children make a container, exactly as hasChildren reads
		// it (WL-REQ-117) — otherwise a task whose only children are tombstoned
		// would list as a container the claim path treats as an ordinary task.
		conds = append(conds, `EXISTS (SELECT 1 FROM task_edges c
		                              JOIN tasks ct ON ct.id = c.from_task AND ct.deleted_at IS NULL
		                              WHERE c.to_task = tasks.id AND c.type = 'childOf')`)
	}
	if f.Repo != "" {
		conds = append(conds, `EXISTS (SELECT 1 FROM project_repos pr
		          WHERE pr.repo = `+args.next(f.Repo)+` AND pr.project_id = tasks.project_id)`)
	}
	if !f.UpdatedSince.IsZero() {
		// >=, never >: the caller sends the highest updated_at it has seen and
		// re-receives that boundary row, which is cheap and idempotent. With >
		// a second write landing in the same clock tick as the watermark would
		// never be handed out again — a silently lost update.
		conds = append(conds, `updated_at >= `+args.next(f.UpdatedSince.UTC()))
	}
	if len(conds) > 0 {
		q += ` WHERE ` + strings.Join(conds, ` AND `)
	}
	q += taskListOrder("tasks")

	rows, err := s.db.QueryContext(ctx, q, args.vals...)
	if err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
	}
	out, err := collectRows(rows, "list tasks", byValue(scanTask))
	if err != nil {
		return nil, err
	}
	// A second query, not folded into taskColumns: taskClosed's rendered
	// subqueries bind ch/tc/mc/pr, which would collide with every other query
	// sharing that column list. collectRows has already closed the cursor, so
	// this does not hold that connection open while it runs.
	ids := make([]string, len(out))
	for i, t := range out {
		ids[i] = t.ID
	}
	closed, err := s.ClosedTaskIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("list tasks: %w", err)
	}
	for i := range out {
		out[i].Closed = closed[out[i].ID]
	}
	return out, nil
}

// taskProjects reads the project of each named task inside the given
// transaction, in one round trip. Ids that name no row are simply absent from
// the result — the caller decides what a missing endpoint means.
func taskProjects(tx *sql.Tx, ids ...string) (map[string]string, error) {
	rows, err := tx.Query(`SELECT id, project_id FROM tasks WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("check tasks %s: %w", strings.Join(ids, ", "), err)
	}
	defer rows.Close()
	out := make(map[string]string, len(ids))
	for rows.Next() {
		var id, project string
		if err := rows.Scan(&id, &project); err != nil {
			return nil, fmt.Errorf("scan task project: %w", err)
		}
		out[id] = project
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("check tasks %s: %w", strings.Join(ids, ", "), err)
	}
	return out, nil
}

// storedTaskEdgeTypes is the task_edges.type CHECK, generated from the
// ontology (WL-REQ-1655).
var storedTaskEdgeTypes = ns.Set(ns.DeclaredEdges("task_edges"))

// dependencyTypes is ns.DependencyEdges as an SQL IN list. Every query over the
// dependency relation renders it, so the writes and all their readers agree on
// what a dependency is.
var dependencyTypes = `('` + strings.Join(ns.DependencyEdges, `','`) + `')`

// blockingTypes is ns.BlockingEdges as an SQL IN list, for the readers that
// must agree with edgeBlocks: a deployDependsOn edge never blocks a claim
// (WL-REQ-1901).
var blockingTypes = `('` + strings.Join(ns.BlockingEdges, `','`) + `')`

// edgeSources is the task_edges.source CHECK (WL-REQ-1901).
var edgeSources = ns.Set([]string{"manual", "plan", "derived"})

// AddEdge inserts a typed edge from source (manual, plan or derived) between
// two existing tasks inside the given transaction. Self-edges are rejected for
// every type. A childOf edge must also satisfy the spec-004 hierarchy
// invariants (see checkHierarchy): one project, one parent per task, no cycle,
// and at most maxHierarchyDepth edges. A dependency is stored as
// specDependsOn, buildDependsOn or deployDependsOn, never as the family
// dependsOn (WL-REQ-1901) or its inverse blocks (WL-REQ-1655). It may not end at a rally: a rally's own
// prerequisites are its membership, and nothing depends on it in turn; nor may
// it close a loop of dependencies of any kind, which would deadlock every task
// on it (ErrCycle). followUpTo and duplicateOf are unchecked beyond their
// partial unique indexes: both are cross-project by design and nothing walks
// either transitively. A missing endpoint returns ErrNotFound. Appends a
// state_log row for both endpoints, attributed to eventID, so a cross-project
// edge dirties both projects.
//
// A childOf edge and a manual or plan dependency recompute the derived
// dependencies: the new wait can put a derived edge on a loop (WL-REQ-1901).
func AddEdge(tx *sql.Tx, now time.Time, fromTask, toTask, typ, source string, eventID int64) error {
	if err := insertEdge(tx, now, fromTask, toTask, typ, source, eventID); err != nil {
		return err
	}
	if typ != "childOf" && (!ns.IsDependency(typ) || source == "derived") {
		return nil
	}
	_, _, err := RecomputeDerivedDependencies(tx, now, eventID)
	return err
}

// insertEdge is AddEdge without the recompute, for a caller that recomputes once
// after its last edge or whose edges cannot close a loop.
func insertEdge(tx *sql.Tx, now time.Time, fromTask, toTask, typ, source string, eventID int64) error {
	if !storedTaskEdgeTypes[typ] {
		return fmt.Errorf("unknown edge type %q: %w", typ, ErrInvalidInput)
	}
	if typ == "dependsOn" {
		return fmt.Errorf("dependsOn is not stored, use specDependsOn, buildDependsOn or deployDependsOn (WL-REQ-1901): %w", ErrInvalidInput)
	}
	if !edgeSources[source] {
		return fmt.Errorf("unknown edge source %q: %w", source, ErrInvalidInput)
	}
	if fromTask == toTask {
		return fmt.Errorf("self-edge %s %s %s not allowed: %w", fromTask, typ, toTask, ErrInvalidInput)
	}
	// Both endpoints in one round trip: Decompose and acceptPlanDoc call
	// AddEdge once per child, so a per-endpoint query costs two round trips
	// per edge. A missing row is still reported fromTask-first, which is the
	// order the per-endpoint loop reported in.
	project, err := taskProjects(tx, fromTask, toTask)
	if err != nil {
		return err
	}
	for _, id := range []string{fromTask, toTask} {
		if _, ok := project[id]; !ok {
			return fmt.Errorf("task %s: %w", id, ErrNotFound)
		}
	}
	// An idea in intake has no parts, belongs to nothing and waits for nobody.
	// Other work may wait for it.
	intakeEnds := []string{fromTask}
	if typ == "childOf" {
		intakeEnds = append(intakeEnds, toTask)
	}
	if err := refuseIntakeTask(tx, intakeEnds...); err != nil {
		return err
	}
	if typ == "childOf" {
		if err := checkHierarchy(tx, fromTask, toTask, project); err != nil {
			return err
		}
	}
	if ns.IsDependency(typ) {
		// A rally is only ever the from_task of a dependency: its own
		// dependency rows are its membership. Letting something depend on
		// one would make finishing that thing wait on a goal nobody works.
		var toKind string
		if err := tx.QueryRow(`SELECT kind FROM tasks WHERE id = $1`, toTask).Scan(&toKind); err != nil {
			return fmt.Errorf("kind of %s: %w", toTask, err)
		}
		policy, err := taskKindPolicy(toKind)
		if err != nil {
			return err
		}
		if !policy.CanBlock {
			return fmt.Errorf("task %s is a %s and cannot block another task: %w", toTask, toKind, ErrInvalidInput)
		}
		// A dependency loop is a deadlock whatever kinds it mixes: every task
		// on it waits for the next one and none can ever be worked. The readers
		// already survive a stored cycle, but only the write closing it can
		// refuse it.
		reaches, err := reachesViaEdge(tx, toTask, fromTask, ns.DependencyEdges...)
		if err != nil {
			return err
		}
		if reaches {
			return fmt.Errorf("edge %s %s %s: %w", fromTask, typ, toTask, ErrCycle)
		}
	}
	if _, err := tx.Exec(
		`INSERT INTO task_edges (from_task, to_task, type, source, created_at) VALUES ($1, $2, $3, $4, $5)`,
		fromTask, toTask, typ, source, now.UTC(),
	); err != nil {
		// The partial unique index is the backstop for a second parent racing
		// checkHierarchy's read; both report the same shape.
		if isUniqueViolationOn(err, "task_edges_single_parent") {
			return fmt.Errorf("task %s already has a parent: %w", fromTask, ErrEdgeExists)
		}
		if isUniqueViolationOn(err, "task_edges_single_origin") {
			return fmt.Errorf("task %s is already a follow-up to another task: %w",
				fromTask, ErrEdgeExists)
		}
		if isUniqueViolationOn(err, "task_edges_single_canonical") {
			return fmt.Errorf("task %s is already a duplicate of another task: %w",
				fromTask, ErrEdgeExists)
		}
		if isUniqueViolation(err) {
			return fmt.Errorf("edge %s %s %s: %w", fromTask, typ, toTask, ErrEdgeExists)
		}
		return fmt.Errorf("insert edge %s %s %s: %w", fromTask, typ, toTask, err)
	}
	return logTaskEdge(tx, "add", Edge{FromTask: fromTask, ToTask: toTask, Type: typ, Source: source}, eventID)
}

// logTaskEdge logs an edge write (op add or remove) on both endpoints.
func logTaskEdge(tx *sql.Tx, op string, e Edge, eventID int64) error {
	change := map[string]string{"field": "edge", "op": op, "type": e.Type,
		"from": e.FromTask, "to": e.ToTask, "source": e.Source}
	if err := LogChange(tx, "task", e.FromTask, eventID, change); err != nil {
		return err
	}
	return LogChange(tx, "task", e.ToTask, eventID, change)
}

// reachesViaEdge reports whether target is reachable from start by following
// edges of the given types in the from_task -> to_task direction. The visited set
// keeps the walk terminating even if the stored graph already contains a
// cycle. Used to refuse the edge that would close one: for childOf that
// direction is child -> parent, for a dependency it is dependent -> prerequisite.
func reachesViaEdge(tx *sql.Tx, start, target string, types ...string) (bool, error) {
	visited := map[string]bool{start: true}
	frontier := []string{start}
	for len(frontier) > 0 {
		cur := frontier[0]
		frontier = frontier[1:]

		rows, err := tx.Query(
			`SELECT to_task FROM task_edges WHERE from_task = $1 AND type = ANY($2)`, cur, types)
		if err != nil {
			return false, fmt.Errorf("walk %v edges out of %s: %w", types, cur, err)
		}
		var parents []string
		for rows.Next() {
			var p string
			if err := rows.Scan(&p); err != nil {
				rows.Close()
				return false, fmt.Errorf("scan %v edge out of %s: %w", types, cur, err)
			}
			parents = append(parents, p)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return false, fmt.Errorf("walk %v edges out of %s: %w", types, cur, err)
		}
		rows.Close()

		for _, p := range parents {
			if p == target {
				return true, nil
			}
			if !visited[p] {
				visited[p] = true
				frontier = append(frontier, p)
			}
		}
	}
	return false, nil
}

// RemoveEdge deletes the edge of exactly type typ inside the given
// transaction; a dependsOn row stored before WL-REQ-1901 is removed by that
// name. Returns ErrNotFound if the edge does not exist. Appends a state_log row
// for both endpoints, attributed to eventID, matching AddEdge.
func RemoveEdge(tx *sql.Tx, fromTask, toTask, typ string, eventID int64) error {
	var source string
	err := tx.QueryRow(
		`DELETE FROM task_edges WHERE from_task = $1 AND to_task = $2 AND type = $3 RETURNING source`,
		fromTask, toTask, typ,
	).Scan(&source)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("delete edge %s %s %s: %w", fromTask, typ, toTask, err)
	}
	return logTaskEdge(tx, "remove", Edge{FromTask: fromTask, ToTask: toTask, Type: typ, Source: source}, eventID)
}

// ListEdges returns the edges leaving taskID (out) and pointing at it (in).
func (s *Store) ListEdges(ctx context.Context, taskID string) (out, in []Edge, err error) {
	list := func(where string) ([]Edge, error) {
		rows, err := s.db.QueryContext(ctx,
			`SELECT from_task, to_task, type, source FROM task_edges WHERE `+where+` ORDER BY from_task, to_task, type`,
			taskID)
		if err != nil {
			return nil, fmt.Errorf("list edges for %s: %w", taskID, err)
		}
		defer rows.Close()
		var edges []Edge
		for rows.Next() {
			var e Edge
			if err := rows.Scan(&e.FromTask, &e.ToTask, &e.Type, &e.Source); err != nil {
				return nil, fmt.Errorf("scan edge: %w", err)
			}
			edges = append(edges, e)
		}
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("list edges for %s: %w", taskID, err)
		}
		return edges, nil
	}
	if out, err = list(`from_task = $1`); err != nil {
		return nil, nil, err
	}
	if in, err = list(`to_task = $1`); err != nil {
		return nil, nil, err
	}
	return out, in, nil
}

// TaskLinks returns the title and state of every task in ids, by id. A
// tombstoned task is included and marked: an edge to one is still stored.
func (s *Store) TaskLinks(ctx context.Context, ids []string) (map[string]model.TaskLink, error) {
	out := make(map[string]model.TaskLink, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, title, state, deleted_at IS NOT NULL FROM tasks WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("task links: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var l model.TaskLink
		if err := rows.Scan(&l.ID, &l.Title, &l.State, &l.Deleted); err != nil {
			return nil, fmt.Errorf("scan task link: %w", err)
		}
		out[l.ID] = l
	}
	return out, rows.Err()
}

// AllDependsOnEdges returns every edge of the dependsOn family as stored
// (FromTask is the dependent, ToTask its prerequisite), ordered by from_task,
// to_task then type, for the overview's critical-path join: the DAG spans
// backbone dependency edges plus KG requires edges, and the deriver needs the
// whole edge set at once rather than one task's edges via ListEdges.
//
// Both ends are filtered to live tasks (WL-REQ-117). Soft delete leaves the
// task_edges rows in place, so without the joins a deleted task would enter
// the critical path and inflate a live task's depth — and the same surface
// reads BlockingFanOut, which does filter, so the two must agree.
func (s *Store) AllDependsOnEdges(ctx context.Context) ([]Edge, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT e.from_task, e.to_task, e.type, e.source FROM task_edges e
		   JOIN tasks f ON f.id = e.from_task AND f.deleted_at IS NULL
		   JOIN tasks b ON b.id = e.to_task   AND b.deleted_at IS NULL
		  WHERE e.type IN `+dependencyTypes+` ORDER BY e.from_task, e.to_task, e.type`)
	if err != nil {
		return nil, fmt.Errorf("all dependsOn edges: %w", err)
	}
	return collectRows(rows, "all dependsOn edges", func(r rowScanner) (Edge, error) {
		var e Edge
		err := r.Scan(&e.FromTask, &e.ToTask, &e.Type, &e.Source)
		return e, err
	})
}

// TaskEdges is one task's edges, in the same split ListEdges returns.
type TaskEdges struct {
	Out []Edge
	In  []Edge
}

// ListEdgesForTasks returns the edges touching each of ids, keyed by task id,
// in one query. The bulk form of ListEdges: a list endpoint that reported
// edges by calling ListEdges per row would issue one query per task. Tasks
// with no edges are absent from the map; ids is empty-safe.
//
// Ordering within each slice matches ListEdges (from_task, to_task, type) so
// callers see the same sequence whichever reader they used.
func (s *Store) ListEdgesForTasks(ctx context.Context, ids []string) (map[string]TaskEdges, error) {
	m := map[string]TaskEdges{}
	if len(ids) == 0 {
		return m, nil
	}

	inSet := make(map[string]bool, len(ids))
	for _, id := range ids {
		inSet[id] = true
	}

	rows, err := s.db.QueryContext(ctx,
		`SELECT from_task, to_task, type, source FROM task_edges WHERE from_task = ANY($1) OR to_task = ANY($1) ORDER BY from_task, to_task, type`,
		ids)
	if err != nil {
		return nil, fmt.Errorf("list edges for tasks: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var e Edge
		if err := rows.Scan(&e.FromTask, &e.ToTask, &e.Type, &e.Source); err != nil {
			return nil, fmt.Errorf("scan edge: %w", err)
		}
		if inSet[e.FromTask] {
			te := m[e.FromTask]
			te.Out = append(te.Out, e)
			m[e.FromTask] = te
		}
		if inSet[e.ToTask] {
			te := m[e.ToTask]
			te.In = append(te.In, e)
			m[e.ToTask] = te
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list edges for tasks: %w", err)
	}
	return m, nil
}

// deliveryRanks is model.DeliveryRanks, the axis taskClosed and
// progress.TaskClass both compare on.
var deliveryRanks = model.DeliveryRanks

// deliveredStateSet is every ranked state plus abandoned and completed (neither
// is a delivery state, so neither is ranked): the states in which
// a task has no work left for anyone to own, whatever repo it belongs to. It
// answers the state-only question assign.go asks. It is *not* the blocking
// predicate — that is per repo, see taskClosed.
var deliveredStateSet = func() map[string]bool {
	m := map[string]bool{"abandoned": true, "completed": true}
	for st := range deliveryRanks {
		m[st] = true
	}
	return m
}()

// deliveryRankArms is deliveryRank's WHEN list. Only the scrutinee varies
// between call sites, so the arms are rendered once.
var deliveryRankArms = func() string {
	var b strings.Builder
	for _, st := range slices.Sorted(maps.Keys(deliveryRanks)) {
		fmt.Fprintf(&b, " WHEN '%s' THEN %d", st, deliveryRanks[st])
	}
	return b.String()
}()

// deliveryRank renders the SQL rank of a state expression. A task's state and
// a repo's done_state both map through the same CASE, so the two are directly
// comparable. Anything before merged ranks 0, below every done_state.
func deliveryRank(expr string) string {
	return "(CASE " + expr + deliveryRankArms + " ELSE 0 END)"
}

// taskClosed renders the "no longer blocks its dependents" predicate for the
// tasks row aliased as alias. Per WL-REQ-87 the closed set is per repo,
// not one fixed tuple of states: a task is closed when it is abandoned or
// completed (neither has a delivery to wait for), or
// when its state is at or past the done_state of every repo its work *landed*
// in. The same merged task is closed where done_state = 'merged' and still
// open where the repo gates on 'released'.
//
// Landed, not merely attributed: a task branch's pushes each write a
// task_commits row whether or not that work ever reaches the default branch
// (internal/hooks/push.go), so the repo set is the one LandedMainID reads —
// task_commits joined to main_commits. Without the join, an abandoned approach
// pushed to a branch in some other repo would gate the task on that repo's
// done_state forever, and ResolveDelivery — which walks the same join — could
// never advance it.
//
// A repo the task landed in that no project maps takes DefaultDoneState,
// matching RepoDoneState: an unconfigured repo must not block forever.
//
// A task with children is the one state-fixed case (WL-REQ-90): it has no commit of
// its own, cannot advance past merged, and so is closed at merged in every
// repo. It is checked explicitly rather than left to "a container has no
// commits", since AddEdge can give children to a task that already landed some.
// A task with no landed commit at all — marked merged by hand — has no repo to
// gate on and closes at merged too. Only *live* children make a container: a
// tombstoned child does not count.
//
// Deleted is deliberately *not* folded in here. The tombstone is orthogonal to
// state (WL-REQ-117), and this predicate is what ClosedTaskIDs answers `Closed`
// with on the wire: a tombstoned draft is a hidden draft, not a closed one.
// Each caller that means "live and open" adds `deleted_at IS NULL` itself —
// edgeBlocks, planUnfinished, the open-blocker queries, OpenTaskForDoc —
// and the roll-up queries filter their children before they get here.
//
// The rendered subqueries bind `ch`, `cht`, `tc`, `mc` and `pr`; an enclosing
// query must not reuse those aliases.
func taskClosed(alias string) string {
	state := alias + ".state"
	return `(` + state + ` IN ('abandoned','completed') OR (` + deliveryRank(state) + ` > 0
	     AND (EXISTS (SELECT 1 FROM task_edges ch
	                  JOIN tasks cht ON cht.id = ch.from_task AND cht.deleted_at IS NULL
	                  WHERE ch.to_task = ` + alias + `.id AND ch.type = 'childOf')
	          OR NOT EXISTS (SELECT 1 FROM task_commits tc
	                         JOIN main_commits mc ON mc.repo = tc.repo AND mc.sha = tc.sha
	                         LEFT JOIN project_repos pr ON pr.repo = tc.repo
	                         WHERE tc.task_id = ` + alias + `.id
	                           AND ` + deliveryRank(state) + ` <
	                               ` + deliveryRank(`COALESCE(pr.done_state, '`+DefaultDoneState+`')`) + `))))`
}

// specSatisfied renders "a specDependsOn edge to the tasks row aliased as alias
// no longer blocks" (WL-REQ-1901): the task is closed, so a design task that
// closes when its document is submitted satisfies it.
func specSatisfied(alias string) string { return taskClosed(alias) }

// buildSatisfied renders the same for a buildDependsOn edge (WL-REQ-1901): the
// task is closed, or it merged and every commit attributed to it is on its
// repo's main, whatever the repo's done_state still waits for. A branch push
// that never landed leaves only the closed arm. It binds `btc` and `bmc` on top
// of the aliases taskClosed binds.
func buildSatisfied(alias string) string {
	return `(` + taskClosed(alias) + `
	     OR (` + deliveryRank(alias+".state") + ` >= ` + deliveryRank("'merged'") + `
	         AND NOT EXISTS (SELECT 1 FROM task_commits btc
	                         WHERE btc.task_id = ` + alias + `.id
	                           AND NOT EXISTS (SELECT 1 FROM main_commits bmc
	                                           WHERE bmc.repo = btc.repo AND bmc.sha = btc.sha))))`
}

// deploySatisfied renders the same for a deployDependsOn edge whose dependent
// merges into repo, an SQL expression (WL-REQ-1901). It gates that merge and
// never a claim, so edgeBlocks does not read it. The prerequisite and every
// live childOf descendant has to pass, except that a completed or abandoned
// task passes together with everything below it. Any other task passes when:
//
//   - It has merged and has a landed commit. Without one nothing says whether
//     its work is deployed. A task with live children skips this test, because
//     its state and its work are theirs (WL-REQ-90).
//   - None of its pull requests is open, and each merged one is on main: the
//     merge can be recorded before the push that lands it. One merged into
//     another branch holds the edge. One whose commits a reopen cleared does not.
//   - In every other repo its work landed in, the confirmed frontier covers it
//     in the environment merging into repo deploys to.
//
// That environment is found this way:
//
//   - A repo's environments are its env_deploys rows, whether or not one has
//     confirmed a deploy yet. A repo with no row deploys nowhere, so merged is
//     enough.
//   - A merge deploys to dev where repo has it, else to prod, which a repo with
//     dev reaches by promotion.
//   - Where the prerequisite's repo has no such environment, or repo itself
//     deploys nowhere or is NULL, the frontier of every environment the
//     prerequisite's repo has must cover it.
//
// OFFSET 0 on the pull request and frontier tests keeps Postgres from planning
// them as hashed subplans, which it would rebuild for every pair of tasks a
// query compares.
//
// It binds `dw`, `dch`, `dct`, `dpr`, `dpc`, `dtc`, `dmc`, `ded` and `deo`.
func deploySatisfied(alias, repo string) string {
	return deploySatisfiedIn(alias, repo, mergeEnvironment(repo), "'{}'::integer[]")
}

// mergeEnvironment renders the environment a merge into repo deploys to, or
// NULL when repo deploys nowhere.
func mergeEnvironment(repo string) string {
	// 'dev' sorts before 'prod', the only two values env_deploys allows.
	return `(SELECT min(environment) FROM env_deploys WHERE repo = ` + repo + `)`
}

// deployCovers holds when the confirmed frontier of the env_deploys row alias
// covers the main commit mainID. It is confirmedFrontierFrom's rule.
func deployCovers(alias, mainID string) string {
	return `((` + alias + `.gh_main_id >= ` + mainID + `
	         AND (NOT ` + alias + `.flux_seen OR ` + alias + `.flux_main_id >= ` + mainID + `)) IS TRUE)`
}

// deploySatisfiedIn is deploySatisfied for the environment target instead of the
// one a merge into repo deploys to. ahead is an integer array of pull requests of
// repo that count as merged, for a merge queue entry that contains them.
func deploySatisfiedIn(alias, repo, target, ahead string) string {
	isAhead := `((dpr.repo = ` + repo + ` AND dpr.number = ANY(` + ahead + `)) IS TRUE)`
	children := `task_edges dch JOIN tasks dct ON dct.id = dch.from_task AND dct.deleted_at IS NULL`
	landed := `SELECT 1 FROM task_commits dtc
	           JOIN main_commits dmc ON dmc.repo = dtc.repo AND dmc.sha = dtc.sha`
	return `(NOT EXISTS (
	  WITH RECURSIVE dw(id, state) AS (
	    SELECT ` + alias + `.id, ` + alias + `.state
	    UNION
	    SELECT dct.id, dct.state
	      FROM dw JOIN (` + children + `) ON dch.to_task = dw.id AND dch.type = 'childOf'
	     WHERE dw.state NOT IN ('abandoned','completed'))
	  SELECT 1 FROM dw
	   WHERE dw.state NOT IN ('abandoned','completed')
	     AND ((NOT EXISTS (SELECT 1 FROM ` + children + `
	                        WHERE dch.to_task = dw.id AND dch.type = 'childOf')
	           AND (` + deliveryRank("dw.state") + ` < ` + deliveryRank("'merged'") + `
	                OR NOT EXISTS (` + landed + ` WHERE dtc.task_id = dw.id))
	           AND NOT EXISTS (SELECT 1 FROM github_pull_requests dpr
	                            WHERE dpr.task_id = dw.id AND ` + isAhead + ` OFFSET 0))
	          OR EXISTS (SELECT 1 FROM github_pull_requests dpr
	                      WHERE dpr.task_id = dw.id AND dpr.state = 'open' AND NOT ` + isAhead + ` OFFSET 0)
	          OR EXISTS (SELECT 1 FROM github_pull_requests dpr
	                      JOIN task_commits dpc ON dpc.task_id = dpr.task_id AND dpc.repo = dpr.repo
	                                           AND dpc.sha = COALESCE(dpr.merge_sha, dpr.head_sha)
	                      WHERE dpr.task_id = dw.id AND dpr.state = 'merged' AND NOT ` + isAhead + `
	                        AND NOT EXISTS (SELECT 1 FROM main_commits dmc
	                                         WHERE dmc.repo = dpc.repo AND dmc.sha = dpc.sha) OFFSET 0)
	          OR EXISTS (` + landed + `
	                     JOIN env_deploys ded ON ded.repo = dtc.repo
	                     WHERE dtc.task_id = dw.id
	                       AND dtc.repo IS DISTINCT FROM ` + repo + `
	                       AND (ded.environment = ` + target + `
	                            OR NOT EXISTS (SELECT 1 FROM env_deploys deo
	                                           WHERE deo.repo = dtc.repo AND deo.environment = ` + target + `))
	                       AND NOT ` + deployCovers("ded", "dmc.id") + `
	                     OFFSET 0))))`
}

// edgeBlocks holds when the task_edges row `e` is a dependency its
// prerequisite, the tasks row `b`, does not satisfy yet. Every reader that asks
// whether an edge blocks renders it, so none can disagree with the claim gate.
// The prerequisite must be live: a deleted blocker stops blocking without its
// edge being retracted (WL-REQ-117), which is why the filter sits here and not
// in taskClosed. A stored dependsOn row reads as buildDependsOn, and a
// deployDependsOn row never blocks.
var edgeBlocks = `(b.deleted_at IS NULL
	 AND ((e.type = 'specDependsOn' AND NOT ` + specSatisfied("b") + `)
	      OR (e.type IN ('dependsOn','buildDependsOn') AND NOT ` + buildSatisfied("b") + `)))`

// mergeTargets selects, as `repo`, the repos that the unmerged work of the
// task_edges row `e`'s dependent merges into: those of its open pull requests.
// A task that has not merged and has none open yet merges into its project's
// repo, or into NULL, unknown, when the project does not have exactly one. A
// task with nothing left to merge, a rally included, has no row. It binds
// `mpr`, `mt` and `mp`.
var mergeTargets = `
	SELECT mpr.repo FROM github_pull_requests mpr
	 WHERE mpr.task_id = e.from_task AND mpr.state = 'open'
	UNION
	SELECT CASE WHEN count(*) = 1 THEN min(mp.repo) END
	  FROM tasks mt LEFT JOIN project_repos mp ON mp.project_id = mt.project_id
	 WHERE mt.id = e.from_task AND mt.kind <> 'rally'
	   AND mt.state NOT IN ('abandoned','completed')
	   AND ` + deliveryRank("mt.state") + ` < ` + deliveryRank("'merged'") + `
	   AND NOT EXISTS (SELECT 1 FROM github_pull_requests mpr
	                   WHERE mpr.task_id = mt.id AND mpr.state = 'open')
	 GROUP BY mt.id`

// deployHolds holds when the task_edges row `e` is a deployDependsOn edge its
// prerequisite, the live tasks row `b`, does not satisfy for some repo the
// dependent still has to merge into. It holds that merge and never a claim, so
// only readers that list dependencies render it (WL-REQ-1901).
var deployHolds = `(e.type = 'deployDependsOn' AND b.deleted_at IS NULL
	 AND EXISTS (SELECT 1 FROM (` + mergeTargets + `) mr
	              WHERE NOT ` + deploySatisfied("b", "mr.repo") + `))`

// dependencyKind selects the kind of the task_edges row `e`: its type, with a
// stored dependsOn row read as buildDependsOn (WL-REQ-1901).
const dependencyKind = `CASE e.type WHEN 'dependsOn' THEN 'buildDependsOn' ELSE e.type END`

// planOnlyBlocks holds when no blocking edge joins the tasks rows `dep` and
// `b`. The plan-ordering half of a blocker list renders it, so a blocker that
// also has an edge is named by that edge alone.
var planOnlyBlocks = `NOT EXISTS (SELECT 1 FROM task_edges e
	                 WHERE e.from_task = dep.id AND e.to_task = b.id AND ` + edgeBlocks + `)`

// blockedCondition is edgeBlocks for a query that has only the edge `e`.
var blockedCondition = `EXISTS (SELECT 1 FROM tasks b
	             WHERE b.id = e.to_task AND ` + edgeBlocks + `)`

// planUnfinished renders "the plan document aliased as alias still has work
// outstanding" (WL-REQ-172): any open task in its set, or a set not yet minted
// because the document is still draft (read literally, the empty set would count as
// finished, but an unminted set is unfinished).
//
// An accepted plan carrying a declaration that has no row yet (WL-REQ-172)
// counts as finished once its minted tasks close. That is the same limit
// NeedsExecution documents: the declaration is in the body, and this predicate
// reads rows. Re-accepting the plan mints it and the gate closes again.
//
// "Open" is taskClosed's complement, the test a specDependsOn edge waits on.
// It binds `bt` on top of the aliases taskClosed binds.
// Every surface that reports plan-to-plan blocking renders this one predicate
// — planBlockedCondition for the gate, the blocking-plan queries for the
// cockpit and the brief — so no surface can disagree with Claim.
//
// A tombstoned plan holds nothing: it is out of the picture entirely. Its
// tasks are filtered the same way — a deleted task is not outstanding work,
// even though taskClosed alone would still call it open.
func planUnfinished(alias string) string {
	return `(` + alias + `.deleted_at IS NULL
	     AND (` + alias + `.status = 'draft'
	          OR EXISTS (SELECT 1 FROM tasks bt
	                     WHERE bt.plan_doc = ` + alias + `.id
	                       AND bt.deleted_at IS NULL
	                       AND NOT ` + taskClosed("bt") + `)))`
}

// planBlockedCondition holds a task while its plan is ordered after another
// plan whose work is unfinished (WL-REQ-172): a document-level blockedBy edge
// between the two plan documents, evaluated over the blocking plan through
// planUnfinished.
//
// It binds `de` and `bd` on top of the aliases planUnfinished binds; the
// enclosing query must alias the task row as `t`.
var planBlockedCondition = `t.plan_doc IS NOT NULL AND EXISTS (
	 SELECT 1 FROM doc_edges de
	  JOIN docs bd ON bd.id = de.to_doc
	  WHERE de.type = 'blockedBy' AND de.from_doc = t.plan_doc
	    AND ` + planUnfinished("bd") + `)`

// BlockedTaskIDs returns the ids of tasks that have at least one dependency
// edge its prerequisite does not satisfy (edgeBlocks), plus the tasks a
// plan-to-plan ordering edge holds. It answers the same question
// IsBlocked answers per task, so the two must name the same set: a task shown
// as pickable that Claim then refuses is worse than no badge at all.
func (s *Store) BlockedTaskIDs(ctx context.Context) (map[string]bool, error) {
	return s.blockedTaskIDs(ctx, "", "")
}

// BlockedAmong is BlockedTaskIDs for the tasks in ids alone. A caller that
// names its tasks uses it: the whole set costs a look at every open edge of the
// instance, this one only at the edges of ids.
func (s *Store) BlockedAmong(ctx context.Context, ids []string) (map[string]bool, error) {
	if len(ids) == 0 {
		return map[string]bool{}, nil
	}
	return s.blockedTaskIDs(ctx, "e.from_task = ANY($1) AND ", "t.id = ANY($1) AND ", ids)
}

// blockedTaskIDs reads the blocked tasks, narrowed by a condition on the edge
// `e` for those an edge blocks and one on the task `t` for those a plan does.
func (s *Store) blockedTaskIDs(ctx context.Context, ofEdge, ofTask string, args ...any) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT e.from_task FROM task_edges e
		   JOIN tasks d ON d.id = e.from_task AND d.deleted_at IS NULL
		  WHERE `+ofEdge+blockedCondition+`
		 UNION
		 SELECT t.id FROM tasks t WHERE `+ofTask+`t.deleted_at IS NULL AND `+planBlockedCondition, args...)
	if err != nil {
		return nil, fmt.Errorf("blocked task ids: %w", err)
	}
	defer rows.Close()

	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan blocked task id: %w", err)
		}
		out[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("blocked task ids: %w", err)
	}
	return out, nil
}

// ClosedTaskIDs reports, for the given task ids, which are closed by the
// per-repo predicate in taskClosed (WL-REQ-87; see also WL-REQ-186, which
// requires closure be the server's answer since a client cannot evaluate a
// predicate over other repos' done_state and landed-commit facts). An empty
// ids returns an empty map without touching the database. A tombstoned id is
// answered on its state like any other: the tombstone is orthogonal to state
// (WL-REQ-117), so a deleted draft answers Closed false and a deleted merged task
// answers what its repos say. What stops a deleted task blocking or holding a
// plan open is the live filter at those queries, not this verdict.
func (s *Store) ClosedTaskIDs(ctx context.Context, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT t.id FROM tasks t WHERE t.id = ANY($1) AND `+taskClosed("t"), ids)
	if err != nil {
		return nil, fmt.Errorf("closed task ids: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan closed task id: %w", err)
		}
		out[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("closed task ids: %w", err)
	}
	return out, nil
}

// IsBlocked reports whether taskID has an unsatisfied dependency edge
// (edgeBlocks), or sits in a plan another plan is ordered before
// (planBlockedCondition). It runs inside the given transaction so lease claims
// can check it atomically.
func IsBlocked(tx *sql.Tx, taskID string) (bool, error) {
	return blockedByEdgeOrPlan(context.Background(), tx, taskID)
}

// IsTaskBlocked is IsBlocked outside a transaction, for the read paths that
// need the answer for one live task. Prefer it over BlockedTaskIDs whenever the
// caller reads a single id: this is two indexed EXISTS, that one materialises
// every blocked id in the tracker. BlockedAmong is for several ids, or one that
// may be deleted.
func (s *Store) IsTaskBlocked(ctx context.Context, taskID string) (bool, error) {
	return blockedByEdgeOrPlan(ctx, s.db, taskID)
}

// blockedByEdgeOrPlan is the shared predicate. The plan arm reads the task row through a
// one-row subquery because the condition is written against a `t`-aliased row
// — the same text readyCandidates renders, so the claim path and the ready set
// cannot disagree about what is pickable.
func blockedByEdgeOrPlan(ctx context.Context, q queryer, taskID string) (bool, error) {
	var blocked bool
	err := q.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM task_edges e WHERE e.from_task = $1 AND `+blockedCondition+`)
		     OR EXISTS (SELECT 1 FROM tasks t WHERE t.id = $1 AND `+planBlockedCondition+`)`,
		taskID,
	).Scan(&blocked)
	if err != nil {
		return false, fmt.Errorf("is blocked %s: %w", taskID, err)
	}
	return blocked, nil
}

// OpenTaskForDoc returns the id of an open task of the given kind that
// references doc, or "" — the suppression guard of WL-RULE-179,
// computed rather than stored (WL-RULE-162). Open means live and taskClosed's
// complement, the same notion the ready set and the blocks predicate share, so
// this guard cannot disagree with either about what "still open" means. A
// tombstoned task suppresses nothing (WL-REQ-117): the lifecycle should mint the
// replacement the operator deleted the old one to make room for.
func (s *Store) OpenTaskForDoc(ctx context.Context, docID int64, kind string) (string, error) {
	return openTaskForDoc(ctx, s.db, docID, kind)
}

// openTaskForDoc is OpenTaskForDoc's query against any queryer — s.db for
// the ordinary ctx-scoped read, or a caller's own *sql.Tx when the check
// must run inside a transaction that also locks the document (replan.go's
// mintReplanTask does exactly that, to serialize the check against its own
// mint rather than racing a concurrent one).
func openTaskForDoc(ctx context.Context, q queryer, docID int64, kind string) (string, error) {
	var id string
	err := q.QueryRowContext(ctx,
		`SELECT id FROM tasks
		  WHERE about_doc = $1 AND kind = $2 AND deleted_at IS NULL
		    AND NOT `+taskClosed("tasks")+`
		  ORDER BY created_at, id LIMIT 1`, docID, kind,
	).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("open task for doc %d kind %s: %w", docID, kind, err)
	}
	return id, nil
}
