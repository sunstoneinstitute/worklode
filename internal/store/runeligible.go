package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// nextRunGoesOn lists the reasons that say nothing about the task: the next run
// goes on with it unasked.
const nextRunGoesOn = `'budget', 'stopped', 'outage'`

// leftPullRequest finds the last attempt at the task aliased t, as la, when a
// run left it with a pull request in the project's repository.
const leftPullRequest = `SELECT 1 FROM run_attempts la JOIN project_repos lr ON lr.project_id = t.project_id AND lr.repo = la.repo
	WHERE la.task_id = t.id AND la.state = 'parked' AND la.pr_number > 0 AND la.head_sha <> ''
	  AND NOT EXISTS (SELECT 1 FROM run_attempts later WHERE later.task_id = t.id AND later.id > la.id)`

// leftWaiting is leftPullRequest for a finished change that only waited for
// another task to merge, or for its review.
const leftWaiting = leftPullRequest + ` AND la.park_reason = 'waits'`

// sentBackInWorklode is true for the task aliased t when a review sent it back,
// which moves it to in progress, while nobody works on it: what a run left is
// still the last that was done. Without a review gate no run goes by it.
const sentBackInWorklode = `t.state = 'in_progress' AND EXISTS (` + leftPullRequest + `)
	AND NOT EXISTS (SELECT 1 FROM leases l WHERE l.task_id = t.id AND l.released_at IS NULL)
	AND EXISTS (SELECT 1 FROM projects gp WHERE gp.id = t.project_id AND coalesce(gp.settings->>'review_gate', 'off') <> 'off')`

// runRefusal is why an unattended run may not take the task aliased t, as a
// key of runRefusals, or NULL when it may. It is the one definition of what a
// run may pick up: the preview reads it for every ready task, and claiming
// evaluates it again under the task's row lock.
//
// $1 is the run's projects, $2 its kinds, $3 the tasks the person named, $4 the
// run, 0 in a preview, $5 the tasks whose pull request a person sent back, and
// $6 whether the run may merge. $8 is the person whose subscription the run draws
// on, and empty for one that is paid per token. The row mo has the task's merge
// order, and st its state, in review for one that is sentBackInWorklode.
//
// A task in review is a run's only when the last thing that happened to it is
// that a run left its open pull request to a person, and the person has
// answered: by naming the task, or by requesting changes on GitHub or in
// Worklode. Whether somebody has pushed to it since, only GitHub knows: the
// runner looks. A finished change that only waited for another task or for its
// review needs no answer: a run that may merge takes it up as soon as no other
// task holds it.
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
//
// A subscription is for the work of the person it belongs to. A run on one takes
// only tasks that this person filed, was assigned before it started, or named.
// Anybody may assign a task to anybody, so one that is assigned later waits for
// the next run, whose preview shows it. It is the last rule but one, so that the
// preview counts what the run would else take. Paid per token, a run leaves
// every assigned task to the person who has it.
var runRefusal = `CASE
	WHEN t.deleted_at IS NOT NULL THEN 'deleted'
	WHEN EXISTS (SELECT 1 FROM run_attempts ra WHERE ra.task_id = t.id AND ra.run_id = $4) THEN 'tried'
	WHEN EXISTS (SELECT 1 FROM run_attempts ra WHERE ra.task_id = t.id AND ra.ended_at IS NULL) THEN 'held'
	WHEN st.state NOT IN ('ready', 'in_review') THEN 'state'
	WHEN t.state = 'in_review' AND NOT EXISTS (` + leftPullRequest + `) THEN 'not-a-runs'
	WHEN st.state = 'in_review' AND EXISTS (` + leftPullRequest + ` AND (la.park_reason = 'closed'
	         OR EXISTS (SELECT 1 FROM github_pull_requests p WHERE p.repo = la.repo AND p.number = la.pr_number
	                       AND p.state <> 'open'))) THEN 'closed'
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
	WHEN coalesce(t.assignee, '') NOT IN ('', $8) THEN 'assigned'
	WHEN EXISTS (SELECT 1 FROM leases l WHERE l.task_id = t.id AND l.released_at IS NULL) THEN 'leased'
	WHEN EXISTS (SELECT 1 FROM decisions d WHERE d.task_id = t.id AND d.answer IS NULL) THEN 'decision'
	WHEN EXISTS (SELECT 1 FROM task_edges e WHERE e.from_task = t.id AND ` + blockedCondition + `)
	  OR (` + planBlockedCondition + `) THEN 'blocked'
	WHEN t.plan_doc IS NOT NULL AND NOT EXISTS (SELECT 1 FROM docs pd
	              WHERE pd.id = t.plan_doc AND pd.status = 'accepted' AND pd.deleted_at IS NULL) THEN 'plan'
	WHEN EXISTS (SELECT 1 FROM github_pull_requests p WHERE p.task_id = t.id AND p.state = 'open'
	                AND NOT (st.state = 'in_review' AND EXISTS (` + leftPullRequest + `
	                             AND la.repo = p.repo AND la.pr_number = p.number))) THEN 'pull-request'
	WHEN st.state = 'in_review' AND t.id <> ALL ($3::text[]) AND t.id <> ALL ($5::text[])
	     AND NOT (t.state = 'in_review' AND $6 AND mo.waits_for = '[]' AND EXISTS (` + leftWaiting + `))
	     THEN CASE WHEN mo.waits_for <> '[]' AND EXISTS (` + leftWaiting + `) THEN 'waits' ELSE 'in-review' END
	WHEN t.state = 'ready' AND t.id <> ALL ($3::text[]) AND t.id <> ALL ($5::text[]) AND EXISTS (SELECT 1 FROM run_attempts ra
	              WHERE ra.task_id = t.id AND ra.state = 'parked'
	                AND ra.park_reason NOT IN (` + nextRunGoesOn + `)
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
	WHEN $8 <> '' AND t.id <> ALL ($3::text[]) AND coalesce(t.created_by, '') <> $8
	     AND (coalesce(t.assignee, '') <> $8 OR EXISTS (SELECT 1 FROM state_log sl JOIN runs r ON r.id = $4
	              WHERE sl.entity_kind = 'task' AND sl.entity_id = t.id AND sl.change->>'field' = 'assignee'
	                AND sl.change->>'new' = $8 AND sl.change->>'old' <> $8 AND sl.at > r.created_at)) THEN 'not-yours'
	WHEN (SELECT count(*) FROM project_repos r WHERE r.project_id = t.project_id) <> 1 THEN 'repository'
END`

// runRefusals words each key of runRefusal for the person reading a preview.
var runRefusals = map[string]string{
	"deleted":             "it is deleted",
	"tried":               "this run has already worked on it",
	"held":                "a run is working on it",
	"state":               "it is not ready",
	"not-a-runs":          "it is in review, and no run opened its pull request",
	"closed":              "its pull request is closed; to start again, abandon and reopen the task",
	"in-review":           "its pull request waits for a person",
	"waits":               "it is finished and waits for another task to merge",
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
	"not-yours":           "a run on your Claude plan takes only what you filed, what was assigned to you before it started, and what you name",
	"repository":          "its project does not have exactly one repository",
}

// runCandidate is a task with the reason a run may not take it, "" when it may.
type runCandidate struct {
	Task    model.Task
	Refusal string
	// Waits are the tasks that hold the merge, never the work (WL-REQ-1901).
	Waits []model.MergeWait
}

// why words the refusal for a person.
func (c runCandidate) why() string {
	why := runRefusals[c.Refusal]
	switch c.Refusal {
	case "state":
		why += ": it is " + c.Task.State
	case "kind":
		why += ": " + c.Task.Kind
	}
	return why
}

// runTaskColumns leaves the body out: neither a preview nor a claim shows it.
var runTaskColumns = strings.Replace(taskColumnsT, " t.body,", " NULL::text,", 1)

// runTakes is what decides which tasks a run may take: its id, 0 in a preview,
// who starts it, its limits, and the tasks a person has sent back.
type runTakes struct {
	run      int64
	starter  string
	limits   model.RunLimits
	sentBack []string
}

// takesOf is what decides which tasks this run may take.
func takesOf(r *model.Run, sentBack ...string) runTakes {
	return runTakes{run: r.ID, starter: r.AuthorizedBy, limits: r.Limits, sentBack: sentBack}
}

// runCandidates reads the tasks a run may consider, each with its refusal:
// the ones the person named, whatever their state, or else every task of the
// run's projects that is ready, was sent back or was left finished. A non-empty
// only narrows it to one task.
func runCandidates(ctx context.Context, q rowsQueryer, r runTakes, only string) ([]runCandidate, error) {
	owner := ""
	if r.limits.OnPlan {
		owner = r.starter
	}
	rows, err := q.QueryContext(ctx,
		`SELECT `+runTaskColumns+`, coalesce(`+runRefusal+`, ''), mo.waits_for
		   FROM tasks t
		  CROSS JOIN LATERAL (SELECT min(r.repo) AS repo FROM project_repos r WHERE r.project_id = t.project_id) tr
		  CROSS JOIN LATERAL (SELECT `+mergeOrder("t.id", "tr.repo", "false")+` -> 'waits_for' AS waits_for) mo
		  CROSS JOIN LATERAL (SELECT CASE WHEN `+sentBackInWorklode+` THEN 'in_review' ELSE t.state END AS state) st
		  WHERE t.deleted_at IS NULL AND t.project_id = ANY ($1::text[])
		    AND CASE WHEN cardinality($3::text[]) > 0 THEN t.id = ANY ($3::text[])
		             ELSE t.state = 'ready' OR t.id = ANY ($5::text[]) OR t.state = 'in_review' AND EXISTS (`+leftWaiting+`) END
		    AND ($7 = '' OR t.id = $7)
		  ORDER BY t.created_at, t.id`,
		r.limits.Projects, r.limits.Kinds, nonNil(r.limits.Tasks), r.run, nonNil(r.sentBack), r.limits.MayMerge, only, owner)
	if err != nil {
		return nil, fmt.Errorf("run candidates: %w", err)
	}
	return collectRows(rows, "run candidates", func(r rowScanner) (runCandidate, error) {
		var c runCandidate
		var waits []byte
		t, err := scanTask(appendScan{r, []any{&c.Refusal, &waits}})
		if err != nil {
			return c, err
		}
		c.Task = *t
		return c, json.Unmarshal(waits, &c.Waits)
	})
}

// eligibleForRun returns the tasks the run may take, best first: those with a
// pull request to go on with, then the rest, each in the order `lode work next`
// hands them out, except that a prerequisite comes before what waits for it to
// merge.
func eligibleForRun(ctx context.Context, q rowsQueryer, r runTakes) ([]model.Task, error) {
	cands, err := runCandidates(ctx, q, r, "")
	if err != nil {
		return nil, err
	}
	return rankForRun(ctx, q, cands)
}

// rankForRun orders those of cands that the run may take.
func rankForRun(ctx context.Context, q rowsQueryer, cands []runCandidate) ([]model.Task, error) {
	var ok []model.Task
	waits := map[string][]model.MergeWait{}
	for _, c := range cands {
		if c.Refusal == "" {
			ok = append(ok, c.Task)
			waits[c.Task.ID] = c.Waits
		}
	}
	ranked, _, err := rankCandidates(ctx, q, ok, false)
	if err != nil {
		return nil, err
	}
	var goOn, rest []model.Task
	placed := map[string]bool{}
	// place appends t after the tasks of its own priority that hold its merge.
	var place func(t model.Task)
	place = func(t model.Task) {
		if placed[t.ID] {
			return
		}
		placed[t.ID] = true
		for _, w := range waits[t.ID] {
			if i := slices.IndexFunc(ranked, func(r model.Task) bool { return r.ID == w.Task }); i >= 0 && ranked[i].Priority == t.Priority {
				place(ranked[i])
			}
		}
		if t.State != "ready" {
			goOn = append(goOn, t)
		} else {
			rest = append(rest, t)
		}
	}
	for _, t := range ranked {
		place(t)
	}
	return append(goOn, rest...), nil
}

// lockForRun locks a task and reports whether the run may still take it. Every
// change to a task's own row waits for the lock, so what it returns holds
// until tx ends.
func lockForRun(ctx context.Context, tx *sql.Tx, r runTakes, taskID string) (*model.Task, error) {
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM tasks WHERE id = $1 FOR UPDATE`, taskID); err != nil {
		return nil, fmt.Errorf("lock task %s: %w", taskID, err)
	}
	cands, err := runCandidates(ctx, tx, r, taskID)
	if err != nil || len(cands) == 0 || cands[0].Refusal != "" {
		return nil, err
	}
	return &cands[0].Task, nil
}

// leftUnmerged finds the attempts l that left a pull request of task t to a
// person, which is the last a run did with the task, and which nobody has said
// is merged. $1 is the projects.
const leftUnmerged = ` FROM run_attempts l JOIN tasks t ON t.id = l.task_id
	WHERE t.project_id = ANY ($1) AND t.deleted_at IS NULL AND t.state IN ('in_review', 'in_progress')
	  AND l.state = 'parked' AND l.pr_number > 0 AND l.head_sha <> '' AND l.merge_sha = ''
	  AND NOT EXISTS (SELECT 1 FROM run_attempts later WHERE later.task_id = l.task_id AND later.id > l.id) `

// maxPullRequests is how many of them a runner is asked to look at. Each costs
// it requests to GitHub every few minutes.
const maxPullRequests = 50

// runPullRequests lists the pull requests that runs left to a person, and says
// which of them this run may go on with once the person has answered on GitHub.
// A run that is narrowed to named tasks needs no answer there. Where there are
// too many, those come first that the run may go on with, then those whose
// merge another task waits for, then the newest.
//
// Its reads have many small parts, and Postgres takes seconds to compile them once
// it expects many rows: a runner's beat took 15 seconds with 6,000 attempts. So the
// rest of the transaction goes without.
func runPullRequests(ctx context.Context, tx *sql.Tx, run *model.Run) ([]model.RunPullRequest, error) {
	if run.State != model.RunActive {
		return nil, nil
	}
	if _, err := tx.ExecContext(ctx, `SET LOCAL jit = off`); err != nil {
		return nil, fmt.Errorf("read the pull requests that runs left: %w", err)
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT l.task_id, l.repo, l.pr_number, l.branch, l.head_sha, greatest(
		          (SELECT e.answered_at FROM (SELECT l.task_id, l.id + 1 AS id) a, LATERAL (`+earlierWork+`) e),
		          (SELECT max(f.started_at) FROM run_attempts f WHERE f.task_id = l.task_id
		              AND f.park_reason NOT IN (`+nextRunGoesOn+`))),
		        EXISTS (WITH RECURSIVE up(id) AS (SELECT l.task_id
		                    UNION SELECT k.to_task FROM up JOIN task_edges k ON k.from_task = up.id AND k.type = 'childOf')
		                SELECT 1 FROM up JOIN task_edges k ON k.to_task = up.id AND k.type = 'deployDependsOn')`+leftUnmerged+`ORDER BY l.id DESC`,
		run.Limits.Projects)
	if err != nil {
		return nil, fmt.Errorf("pull requests that runs left: %w", err)
	}
	holds := map[string]bool{}
	left, err := collectRows(rows, "pull requests that runs left", func(r rowScanner) (p model.RunPullRequest, err error) {
		var h bool
		err = r.Scan(&p.Task, &p.Repo, &p.Number, &p.Branch, &p.HeadSHA, &p.Since, &h)
		holds[p.Task] = h
		p.Since = p.Since.UTC()
		return p, err
	})
	if err != nil || len(left) == 0 {
		return nil, err
	}
	if len(run.Limits.Tasks) == 0 {
		// Which of them the run could take is what runRefusal says of them if
		// every one was sent back.
		all := takesOf(run)
		for _, p := range left {
			all.sentBack = append(all.sentBack, p.Task)
		}
		cands, err := runCandidates(ctx, tx, all, "")
		if err != nil {
			return nil, err
		}
		for i, p := range left {
			left[i].GoOn = slices.ContainsFunc(cands, func(c runCandidate) bool { return c.Task.ID == p.Task && c.Refusal == "" })
		}
	}
	rank := func(p model.RunPullRequest) int {
		switch {
		case p.GoOn:
			return 0
		case holds[p.Task]:
			return 1
		}
		return 2
	}
	slices.SortStableFunc(left, func(a, b model.RunPullRequest) int { return rank(a) - rank(b) })
	return left[:min(len(left), maxPullRequests)], nil
}

// recordMergedByHand records that a person merged a pull request which a run
// had left to them, as the merge of the attempt that left it. That frees what
// waits for its task, and takes it off the reports. The runner has looked at
// GitHub, which this server may not be able to do. What the server can tell is
// that a run left the pull request, in a project of the run that says so, and
// what GitHub itself has told it of the pull request, if anything. When one of
// these says otherwise, nothing happens.
func (s *Store) recordMergedByHand(ctx context.Context, runID, epoch int64, m model.MergedPullRequest) (err error) {
	outcome := "refused"
	defer func() { s.metrics.runStart("merged_by_hand", outcome, err) }()
	if !gitSHA.MatchString(m.MergeSHA) {
		return nil
	}
	return s.recordRunEvent(ctx, "cli", "run.merged_by_hand", runID, nil, func(tx *sql.Tx, eventID int64) error {
		run, err := lockRunFor(tx, runID, epoch)
		if err != nil {
			return err
		}
		var left, id int64
		err = tx.QueryRowContext(ctx, `SELECT l.run_id, l.id`+leftUnmerged+`AND l.repo = $2 AND l.pr_number = $3
			AND NOT EXISTS (SELECT 1 FROM github_pull_requests p
			                 WHERE p.repo = l.repo AND p.number = l.pr_number AND p.state <> 'merged')`,
			run.Limits.Projects, m.Repo, m.Number).Scan(&left, &id)
		if errors.Is(err, sql.ErrNoRows) {
			return errRunUnchanged
		}
		if err != nil {
			return fmt.Errorf("find who left %s#%d: %w", m.Repo, m.Number, err)
		}
		a, err := lockAttempt(tx, left, id)
		if err != nil {
			return err
		}
		if a.MergeSHA != "" {
			return errRunUnchanged
		}
		a.MergeSHA = m.MergeSHA
		if _, err := tx.ExecContext(ctx, `UPDATE run_attempts SET merge_sha = $2 WHERE id = $1`, a.ID, a.MergeSHA); err != nil {
			return fmt.Errorf("record the merge of %s#%d: %w", m.Repo, m.Number, err)
		}
		var state string
		if err := tx.QueryRowContext(ctx, `SELECT state FROM tasks WHERE id = $1 FOR UPDATE`, a.Task).Scan(&state); err != nil {
			return fmt.Errorf("lock task %s: %w", a.Task, err)
		}
		if err := moveAttemptTask(tx, s.nowFn(), a, state, eventID); err != nil {
			return err
		}
		outcome = "ok"
		return MergeEventPayload(tx, eventID, map[string]any{"task": a.Task, "attempt": a.ID, "left_by_run": left,
			"repo": a.Repo, "pr_number": a.PRNumber, "merge_sha": a.MergeSHA})
	})
}

// sentBack returns those of open that the runner has seen a person send back:
// the head is where a run left it, and no attempt has dealt with the request.
func sentBack(open []model.RunPullRequest, seen []model.SentBack) map[string]model.SentBack {
	out := map[string]model.SentBack{}
	for _, p := range open {
		for _, b := range seen {
			if p.GoOn && b.Repo == p.Repo && b.Number == p.Number && b.HeadSHA == p.HeadSHA && b.By != "" && b.At.After(p.Since) {
				out[p.Task] = b
			}
		}
	}
	return out
}

// PreviewRun says what a run with these limits would start with if actorID
// started it, and why each other ready or named task was left out
// (WL-REQ-1346). It writes nothing.
func (s *Store) PreviewRun(ctx context.Context, actorID string, l model.RunLimits) (*model.RunPreview, error) {
	l, err := s.runScope(ctx, l)
	if err != nil {
		return nil, err
	}
	if l.OnPlan && actorID == "" {
		return nil, &FieldError{"on_plan", "sign in first: a run on a Claude plan takes only its starter's tasks"}
	}
	// Nobody says here whether the run may merge. A preview that names a task too
	// many is better than one that leaves out what the run then does.
	l.MayMerge = true
	cands, err := runCandidates(ctx, s.db, runTakes{starter: actorID, limits: l}, "")
	if err != nil {
		return nil, err
	}
	out := &model.RunPreview{Left: []model.RunLeftOut{}, WaitsFor: map[string][]model.MergeWait{}}
	for _, c := range cands {
		if c.Refusal == "" {
			if len(c.Waits) > 0 {
				out.WaitsFor[c.Task.ID] = c.Waits
			}
			continue
		}
		out.Left = append(out.Left, model.RunLeftOut{Task: c.Task.ID, Reason: c.why()})
	}
	ranked, err := rankForRun(ctx, s.db, cands)
	if err != nil {
		return nil, err
	}
	out.Eligible = nonNil(ranked)
	return out, nil
}
