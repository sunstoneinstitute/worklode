package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// runRefusal is why an unattended run may not take the task aliased t, as a
// key of runRefusals, or NULL when it may. It is the one definition of what a
// run may pick up: the preview reads it for every ready task, and claiming
// evaluates it again under the task's row lock.
//
// $1 is the run's projects, $2 its kinds, $3 the tasks the person named, and
// $4 the run, 0 in a preview.
//
// Naming a task overrides three rules, all of which wait for a person to say
// so:
//   - A task an earlier run left to a person is not picked up again. What an
//     earlier run left for lack of money, because it was stopped, or for an
//     outage says nothing about the task, so the next run goes on with it.
//   - A task that a sandboxed agent filed is not picked up, or a misled agent
//     could give itself work. A person accepts it once: by naming it for a
//     run, this one or an earlier one, or by publishing it from draft. An
//     agent can do neither (requireTaskScope in internal/api).
//   - A task whose latest lease ended without its holder releasing, submitting
//     or blocking the task is not picked up: the holder may still have unsaved
//     work. A run's own leases do not count, since the runner saves the work.
//     A person lifts it by naming the task for a run, this one or one started
//     since, or by claiming and releasing it.
var runRefusal = `CASE
	WHEN t.deleted_at IS NOT NULL THEN 'deleted'
	WHEN EXISTS (SELECT 1 FROM run_attempts ra WHERE ra.task_id = t.id AND ra.run_id = $4) THEN 'tried'
	WHEN EXISTS (SELECT 1 FROM run_attempts ra WHERE ra.task_id = t.id AND ra.ended_at IS NULL) THEN 'held'
	WHEN t.state <> 'ready' THEN 'state'
	WHEN t.project_id <> ALL ($1::text[]) THEN 'project'
	WHEN t.kind <> ALL ($2::text[]) OR t.kind IN ('` + strings.Join(neverRunKinds, `', '`) + `') THEN 'kind'
	WHEN cardinality($3::text[]) > 0 AND t.id <> ALL ($3::text[]) THEN 'unnamed'
	WHEN t.created_by = '` + SandboxActor + `' AND t.id <> ALL ($3::text[])
	     AND NOT EXISTS (SELECT 1 FROM run_tasks rt WHERE rt.task_id = t.id)
	     AND NOT EXISTS (SELECT 1 FROM state_log sl WHERE sl.entity_kind = 'task' AND sl.entity_id = t.id
	                        AND sl.change->>'field' = 'state' AND sl.change->>'old' = 'draft'
	                        AND sl.change->>'new' = 'ready') THEN 'agent-filed'
	WHEN t.human_only THEN 'human-only'
	WHEN t.needs_decomposition THEN 'needs-decomposition'
	WHEN t.secrets <> '[]' THEN 'secrets'
	WHEN EXISTS (SELECT 1 FROM task_edges c JOIN tasks ct ON ct.id = c.from_task AND ct.deleted_at IS NULL
	              WHERE c.to_task = t.id AND c.type = 'childOf') THEN 'children'
	WHEN coalesce(t.assignee, '') <> '' THEN 'assigned'
	WHEN EXISTS (SELECT 1 FROM leases l WHERE l.task_id = t.id AND l.released_at IS NULL) THEN 'leased'
	WHEN EXISTS (SELECT 1 FROM decisions d WHERE d.task_id = t.id AND d.answer IS NULL) THEN 'decision'
	WHEN EXISTS (SELECT 1 FROM task_edges e WHERE e.from_task = t.id AND ` + blockedCondition + `)
	  OR (` + planBlockedCondition + `) THEN 'blocked'
	WHEN t.plan_doc IS NOT NULL AND NOT EXISTS (SELECT 1 FROM docs pd
	              WHERE pd.id = t.plan_doc AND pd.status = 'accepted' AND pd.deleted_at IS NULL) THEN 'plan'
	WHEN EXISTS (SELECT 1 FROM github_pull_requests p WHERE p.task_id = t.id AND p.state = 'open') THEN 'pull-request'
	WHEN t.id <> ALL ($3::text[]) AND EXISTS (SELECT 1 FROM run_attempts ra
	              WHERE ra.task_id = t.id AND ra.state = 'parked'
	                AND ra.park_reason NOT IN ('budget', 'stopped', 'outage')
	                AND NOT EXISTS (SELECT 1 FROM run_attempts later WHERE later.task_id = t.id AND later.id > ra.id)
	              ) THEN 'parked'
	WHEN t.id <> ALL ($3::text[]) AND EXISTS (SELECT 1 FROM leases l
	              WHERE l.task_id = t.id AND l.actor_id <> '` + SandboxActor + `'
	                AND NOT EXISTS (SELECT 1 FROM leases later WHERE later.task_id = t.id AND later.id > l.id)
	                AND NOT coalesce(l.released_by_holder, NOT EXISTS (SELECT 1 FROM events e
	                      WHERE e.source = 'system' AND e.external_id = 'lease-expired-' || l.id))
	                AND NOT EXISTS (SELECT 1 FROM run_tasks rt JOIN runs nr ON nr.id = rt.run_id
	                      WHERE rt.task_id = t.id AND nr.created_at >= l.released_at)
	              ) THEN 'unsaved'
	WHEN (SELECT count(*) FROM project_repos r WHERE r.project_id = t.project_id) <> 1 THEN 'repository'
END`

// runRefusals words each key of runRefusal for the person reading a preview.
var runRefusals = map[string]string{
	"deleted":             "it is deleted",
	"tried":               "this run has already worked on it",
	"held":                "a run is working on it",
	"state":               "it is not ready",
	"project":             "its project is not part of the run",
	"kind":                "the run does not take tasks of its kind",
	"unnamed":             "it is not one of the named tasks",
	"agent-filed":         "an agent filed it and no person has accepted it; name it to let a run take it",
	"human-only":          "only a person may do it",
	"needs-decomposition": "it must be split into smaller tasks first",
	"secrets":             "it needs a secret, and a run never gives an agent one",
	"children":            "the work is in its subtasks",
	"assigned":            "it is assigned to a person",
	"leased":              "somebody is working on it",
	"decision":            "it waits for a decision",
	"blocked":             "other work must be finished first",
	"plan":                "its plan is not accepted",
	"pull-request":        "it has an open pull request",
	"parked":              "an earlier run left it to a person; name it to try again",
	"unsaved":             "somebody lost its lease without releasing it and may have unsaved work; ask them, then name it",
	"repository":          "its project does not have exactly one repository",
}

// runCandidate is a task with the reason a run may not take it, "" when it may.
type runCandidate struct {
	Task    model.Task
	Refusal string
}

// runTaskColumns leaves the body out: neither a preview nor a claim shows it.
var runTaskColumns = strings.Replace(taskColumnsT, " t.body,", " NULL::text,", 1)

// runCandidates reads the tasks a run may consider, each with its refusal:
// the ones the person named, whatever their state, or else every ready task
// of the run's projects. A non-empty only narrows it to one task.
func runCandidates(ctx context.Context, q rowsQueryer, runID int64, l model.RunLimits, only string) ([]runCandidate, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT `+runTaskColumns+`, coalesce(`+runRefusal+`, '')
		   FROM tasks t
		  WHERE t.deleted_at IS NULL AND t.project_id = ANY ($1::text[])
		    AND CASE WHEN cardinality($3::text[]) > 0 THEN t.id = ANY ($3::text[]) ELSE t.state = 'ready' END
		    AND ($5 = '' OR t.id = $5)
		  ORDER BY t.created_at, t.id`,
		l.Projects, l.Kinds, nonNil(l.Tasks), runID, only)
	if err != nil {
		return nil, fmt.Errorf("run candidates: %w", err)
	}
	return collectRows(rows, "run candidates", func(r rowScanner) (runCandidate, error) {
		var c runCandidate
		t, err := scanTask(appendScan{r, []any{&c.Refusal}})
		if err != nil {
			return c, err
		}
		c.Task = *t
		return c, nil
	})
}

// eligibleForRun returns the tasks the run may take, best first, in the order
// `lode work next` hands them out.
func eligibleForRun(ctx context.Context, q rowsQueryer, runID int64, l model.RunLimits) ([]model.Task, error) {
	cands, err := runCandidates(ctx, q, runID, l, "")
	if err != nil {
		return nil, err
	}
	var ok []model.Task
	for _, c := range cands {
		if c.Refusal == "" {
			ok = append(ok, c.Task)
		}
	}
	ranked, _, err := rankCandidates(ctx, q, ok, false)
	return ranked, err
}

// lockForRun locks a task and reports whether the run may still take it. Every
// change to a task's own row waits for the lock, so what it returns holds
// until tx ends.
func lockForRun(ctx context.Context, tx *sql.Tx, runID int64, l model.RunLimits, taskID string) (*model.Task, error) {
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM tasks WHERE id = $1 FOR UPDATE`, taskID); err != nil {
		return nil, fmt.Errorf("lock task %s: %w", taskID, err)
	}
	cands, err := runCandidates(ctx, tx, runID, l, taskID)
	if err != nil || len(cands) == 0 || cands[0].Refusal != "" {
		return nil, err
	}
	return &cands[0].Task, nil
}

// PreviewRun says what a run with these limits would start with, and why each
// other ready or named task was left out (WL-REQ-1346). It writes nothing.
func (s *Store) PreviewRun(ctx context.Context, l model.RunLimits) (*model.RunPreview, error) {
	l, err := s.runScope(ctx, l)
	if err != nil {
		return nil, err
	}
	cands, err := runCandidates(ctx, s.db, 0, l, "")
	if err != nil {
		return nil, err
	}
	out := &model.RunPreview{Left: []model.RunLeftOut{}}
	var ok []model.Task
	for _, c := range cands {
		if c.Refusal == "" {
			ok = append(ok, c.Task)
			continue
		}
		reason := runRefusals[c.Refusal]
		switch c.Refusal {
		case "state":
			reason += ": it is " + c.Task.State
		case "kind":
			reason += ": " + c.Task.Kind
		}
		out.Left = append(out.Left, model.RunLeftOut{Task: c.Task.ID, Reason: reason})
	}
	ranked, _, err := rankCandidates(ctx, s.db, ok, false)
	if err != nil {
		return nil, err
	}
	out.Eligible = nonNil(ranked)
	return out, nil
}
