// progress.go is the single bulk read behind WL-SPEC-85's progress view: one
// project's specs, their requirements, the plans covering them, the tasks those
// plans minted, and where each open task sits. Every step is one query over
// the whole project — a per-document round trip here would be a query per
// spec on a corpus that only grows.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/progress"
)

// deliveredRankStates is the SQL "IN (...)" literal list of every state in
// deliveryRanks (tasks.go), sorted. Built from the map the way
// openWorkExcludedStates is built from deliveredStateSet.
var deliveredRankStates = func() string {
	states := slices.Sorted(maps.Keys(deliveryRanks))
	quoted := make([]string, len(states))
	for i, st := range states {
		quoted[i] = "'" + st + "'"
	}
	return strings.Join(quoted, ", ")
}()

// ProjectProgress reads every fact progress.Derive needs about projectID.
// Deleted documents and tasks are out; a covers or requires edge pointing
// outside this backbone is kept only where it can be rendered (requires) and
// dropped where it cannot be resolved to a section (covers).
//
// specs narrows the read to those spec ids and the plans that cover at
// least one of them — the row/summary fragments (WL-REQ-1339) ask for
// one spec at a time rather than the whole project. Every downstream read
// (sections, planning tasks, edges, tasks) then scopes itself to the docs
// progressDocs actually returned, so the narrowing holds all the way down
// instead of only at the first query. An empty specs reads the whole
// project, as ProjectProgress always did.
//
// subject is the actor reading: each open task's stall reason is computed for
// them (WL-REQ-1962). An empty subject has no turn on anything.
func (s *Store) ProjectProgress(ctx context.Context, projectID, subject string, specs []int64) (progress.Input, error) {
	in := progress.Input{Project: projectID}

	specDocs, plans, err := s.progressDocs(ctx, projectID, specs)
	if err != nil {
		return progress.Input{}, err
	}
	if err := s.progressSections(ctx, projectID, specDocs); err != nil {
		return progress.Input{}, err
	}
	if err := s.progressPlanningTasks(ctx, projectID, specDocs); err != nil {
		return progress.Input{}, err
	}
	for _, id := range slices.Sorted(maps.Keys(specDocs)) {
		in.Specs = append(in.Specs, *specDocs[id])
	}
	return s.progressWork(ctx, in, subject, plans)
}

// progressWork completes in with plans, what each covers and requires, their
// tasks, and the project's rallies: the part of the read that is the same
// whatever the rows are.
func (s *Store) progressWork(ctx context.Context, in progress.Input, subject string, plans map[int64]*progress.Plan) (progress.Input, error) {
	projectID := in.Project
	if err := s.progressEdges(ctx, projectID, plans); err != nil {
		return progress.Input{}, err
	}
	if err := s.progressPlanBlockers(ctx, plans); err != nil {
		return progress.Input{}, err
	}
	tasks, err := s.progressTasks(ctx, projectID, plans)
	if err != nil {
		return progress.Input{}, err
	}
	if err := s.progressDoneStates(ctx, tasks); err != nil {
		return progress.Input{}, err
	}
	if err := s.progressPositions(ctx, projectID, subject, tasks, plans); err != nil {
		return progress.Input{}, err
	}
	for _, pt := range tasks {
		if plan := plans[pt.plan]; plan != nil {
			plan.Tasks = append(plan.Tasks, pt.task)
		}
	}
	rally, err := s.progressRally(ctx, projectID)
	if err != nil {
		return progress.Input{}, err
	}
	draft, err := s.DraftRallyBand(ctx, projectID)
	if err != nil {
		return progress.Input{}, err
	}

	in.Rally, in.Draft = rally, draft
	for _, id := range slices.Sorted(maps.Keys(plans)) {
		in.Plans = append(in.Plans, *plans[id])
	}
	return in, nil
}

// progressDocs reads the project's live specs and plans, rendering each ref
// through model.Doc.FormatRef — the same formatter cli.DocRef uses. When
// specs is non-empty, only those spec ids and the plans that cover at least
// one of them are read (WL-REQ-1339's fragment case); an empty specs
// reads every live spec and plan of the project, as this always did.
func (s *Store) progressDocs(ctx context.Context, projectID string, specs []int64) (
	specDocs map[int64]*progress.Spec, plans map[int64]*progress.Plan, err error) {

	specDocs, err = s.progressSpecDocs(ctx, projectID, specs)
	if err != nil {
		return nil, nil, err
	}
	plans, err = s.progressPlanDocs(ctx, projectID, specs)
	if err != nil {
		return nil, nil, err
	}
	return specDocs, plans, nil
}

// progressSpecDocs reads the project's live specs (WL-REQ-1334), or just those
// named by specs when it is non-empty.
func (s *Store) progressSpecDocs(ctx context.Context, projectID string, specs []int64) (map[int64]*progress.Spec, error) {
	query := `
SELECT d.id, coalesce(d.number, 0), d.title, d.status, d.updated_at,
       coalesce(p.key, ''), coalesce(d.owner, ''),
       CASE WHEN EXISTS (SELECT 1 FROM doc_rules x WHERE x.doc_id = d.id AND x.rule_id IS NOT NULL) THEN 0
            ELSE (SELECT count(*) FROM doc_sections sec WHERE sec.doc_id = d.id) END
  FROM docs d
  JOIN projects p ON p.id = d.project_id
 WHERE d.project_id = $1 AND d.kind = 'spec' AND d.deleted_at IS NULL
   AND d.status IN ('draft', 'accepted', 'executed', 'stale')`
	args := []any{projectID}
	if len(specs) > 0 {
		query += " AND d.id = ANY($2)"
		args = append(args, specs)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("progress specs of %s: %w", projectID, err)
	}
	defer rows.Close()

	out := map[int64]*progress.Spec{}
	for rows.Next() {
		var d model.Doc
		var status, owner string
		var noRuleSections int
		if err := rows.Scan(&d.ID, &d.Number, &d.Title, &status, &d.UpdatedAt,
			&d.ProjectKey, &owner, &noRuleSections); err != nil {
			return nil, fmt.Errorf("scan progress spec: %w", err)
		}
		d.Kind = "spec"
		out[d.ID] = &progress.Spec{
			Doc: d.ID, Ref: d.FormatRef(), Title: string(d.Title), Updated: d.UpdatedAt,
			Status: status, Owner: owner, NoRuleSections: noRuleSections,
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("progress specs of %s: %w", projectID, err)
	}
	return out, nil
}

// progressPlanDocs reads the project's live plans (withdrawn ones cover
// nothing, WL-REQ-1335), or — when specs is
// non-empty — only the ones with a covers edge into at least one of them.
// A plan covering none of the requested specs contributes nothing to their
// derivation (progress.Derive matches covers by spec id), so leaving it out
// changes nothing about the fragment's answer.
func (s *Store) progressPlanDocs(ctx context.Context, projectID string, specs []int64) (map[int64]*progress.Plan, error) {
	query := `
SELECT d.id, coalesce(d.number, 0), d.title, d.status, coalesce(p.key, ''), coalesce(d.owner, '')
  FROM docs d
  JOIN projects p ON p.id = d.project_id
 WHERE d.project_id = $1 AND d.kind = 'plan' AND d.deleted_at IS NULL
   AND d.status <> 'withdrawn'`
	args := []any{projectID}
	if len(specs) > 0 {
		query += ` AND EXISTS (
  SELECT 1 FROM covered_sections cs
   WHERE cs.plan_id = d.id AND cs.doc_id = ANY($2))`
		args = append(args, specs)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("progress plans of %s: %w", projectID, err)
	}
	defer rows.Close()

	out := map[int64]*progress.Plan{}
	for rows.Next() {
		var d model.Doc
		var status, owner string
		if err := rows.Scan(&d.ID, &d.Number, &d.Title, &status, &d.ProjectKey, &owner); err != nil {
			return nil, fmt.Errorf("scan progress plan: %w", err)
		}
		d.Kind = "plan"
		out[d.ID] = &progress.Plan{
			Doc: d.ID, Ref: d.FormatRef(), Title: string(d.Title), Status: status, Owner: owner,
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("progress plans of %s: %w", projectID, err)
	}
	return out, nil
}

// liveRequirement is the SQL condition that rules row r is what the Progress
// page counts: a requirement that is neither superseded nor withdrawn.
func liveRequirement(r string) string {
	return r + ".kind = '" + designdoc.RuleKindRequirement + "' AND " + r + ".status IN ('draft', 'accepted')"
}

// progressSections attaches the sections of each spec that arrange a live
// requirement, in document order. Nothing else in a spec is work a plan builds
// once: not a heading or template text such as "Non-goals", and no rule of
// another kind. Scoped to specs' own keys, not the whole project, so a caller
// that already narrowed progressDocs to one spec reads only that spec's.
func (s *Store) progressSections(ctx context.Context, projectID string, specs map[int64]*progress.Spec) error {
	ids := slices.Collect(maps.Keys(specs))
	if len(ids) == 0 {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT sec.doc_id, sec.anchor, sec.heading, sec.depth, `+ruleRefSQL("rp", "r")+`
  FROM doc_sections sec
  JOIN docs d ON d.id = sec.doc_id
  JOIN doc_rules dr ON dr.doc_id = sec.doc_id AND dr.position = sec.position
  JOIN rules r ON r.id = dr.rule_id AND `+liveRequirement("r")+`
  JOIN projects rp ON rp.id = r.project_id
 WHERE d.project_id = $1 AND d.kind = 'spec' AND d.deleted_at IS NULL
   AND d.id = ANY($2)
 ORDER BY sec.doc_id, sec.position`, projectID, ids)
	if err != nil {
		return fmt.Errorf("progress sections of %s: %w", projectID, err)
	}
	defer rows.Close()

	for rows.Next() {
		var docID int64
		var sec progress.Section
		if err := rows.Scan(&docID, &sec.Anchor, &sec.Heading, &sec.Depth, &sec.Rule); err != nil {
			return fmt.Errorf("scan progress section: %w", err)
		}
		if spec := specs[docID]; spec != nil {
			spec.Sections = append(spec.Sections, sec)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("progress sections of %s: %w", projectID, err)
	}
	return nil
}

// progressPlanningTasks attaches each spec's open planning task, one query
// for the project rather than OpenTaskForDoc per spec. Same rule as
// OpenTaskForDoc (kind design, about_doc the spec, not closed, oldest first),
// so the link the page draws names the task POST .../progress/plan would
// return (WL-REQ-1337).
func (s *Store) progressPlanningTasks(ctx context.Context, projectID string, specs map[int64]*progress.Spec) error {
	ids := slices.Collect(maps.Keys(specs))
	if len(ids) == 0 {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT t.about_doc, t.id
  FROM tasks t
  JOIN docs d ON d.id = t.about_doc
 WHERE d.project_id = $1 AND d.kind = 'spec' AND d.deleted_at IS NULL
   AND d.id = ANY($2)
   AND t.kind = 'design' AND t.deleted_at IS NULL AND NOT `+taskClosed("t")+`
 ORDER BY t.created_at, t.id`, projectID, ids)
	if err != nil {
		return fmt.Errorf("progress planning tasks of %s: %w", projectID, err)
	}
	defer rows.Close()

	for rows.Next() {
		var docID int64
		var taskID string
		if err := rows.Scan(&docID, &taskID); err != nil {
			return fmt.Errorf("scan progress planning task: %w", err)
		}
		if spec := specs[docID]; spec != nil && spec.PlanningTask == "" {
			spec.PlanningTask = taskID
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("progress planning tasks of %s: %w", projectID, err)
	}
	return nil
}

// progressEdges attaches each plan's covers and requires edges. A covers
// edge is read as the rules it reaches (covered_rules), once per section that
// arranges the rule, so an edge resolved to no rule is dropped; a requires edge
// renders as the target's ref, falling back to the raw external reference.
func (s *Store) progressEdges(ctx context.Context, projectID string, plans map[int64]*progress.Plan) error {
	planIDs := slices.Collect(maps.Keys(plans))
	if len(planIDs) == 0 {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `
WITH e AS (
  SELECT id, from_doc, type, to_doc, to_anchor, to_external, NULL::bigint AS rule_id
    FROM doc_edges WHERE type = 'requires'
  UNION ALL
  SELECT DISTINCT c.edge_id, c.plan_id, 'covers', en.doc_id, en.anchor, NULL, c.rule_id
    FROM covered_rules c LEFT JOIN doc_entries en ON en.rule_id = c.rule_id
)
SELECT e.from_doc, e.type, e.to_doc, coalesce(e.to_anchor, ''),
       coalesce(e.to_external, ''),
       coalesce(`+ruleRefSQL("rp", "r")+`, ''),
       coalesce(t.kind, ''), coalesce(t.number, 0), coalesce(tp.key, '')
  FROM e
  JOIN docs d ON d.id = e.from_doc
  LEFT JOIN docs t ON t.id = e.to_doc
  LEFT JOIN projects tp ON tp.id = t.project_id
  LEFT JOIN rules r ON r.id = e.rule_id
  LEFT JOIN projects rp ON rp.id = r.project_id
 WHERE d.project_id = $1 AND d.kind = 'plan' AND d.deleted_at IS NULL
   AND d.id = ANY($2)
 ORDER BY e.from_doc, e.id, r.number, e.to_doc, e.to_anchor`, projectID, planIDs)
	if err != nil {
		return fmt.Errorf("progress edges of %s: %w", projectID, err)
	}
	defer rows.Close()

	for rows.Next() {
		var fromDoc int64
		var edgeType, anchor, external, rule string
		var toDoc sql.NullInt64
		var target model.Doc
		if err := rows.Scan(&fromDoc, &edgeType, &toDoc, &anchor, &external, &rule,
			&target.Kind, &target.Number, &target.ProjectKey); err != nil {
			return fmt.Errorf("scan progress edge: %w", err)
		}
		plan := plans[fromDoc]
		if plan == nil {
			continue
		}
		if edgeType == "requires" {
			ref := external
			if toDoc.Valid {
				ref = target.FormatRef()
			}
			plan.Requires = append(plan.Requires, ref)
			continue
		}
		plan.Covers = append(plan.Covers, progress.Cover{
			Spec: toDoc.Int64, Anchor: anchor, Rule: rule,
		})
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("progress edges of %s: %w", projectID, err)
	}
	return nil
}

// progressPlanBlockers fills each plan's BlockedBy: the unfinished plans
// (planUnfinished, the predicate the ready set is gated on) it is blockedBy.
func (s *Store) progressPlanBlockers(ctx context.Context, plans map[int64]*progress.Plan) error {
	planIDs := slices.Collect(maps.Keys(plans))
	if len(planIDs) == 0 {
		return nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT DISTINCT de.from_doc, coalesce(`+docRefSQL("bp", "bd")+`, bd.slug)
  FROM doc_edges de
  JOIN docs bd ON bd.id = de.to_doc
  JOIN projects bp ON bp.id = bd.project_id
 WHERE de.type = 'blockedBy' AND de.from_doc = ANY($1)
   AND `+planUnfinished("bd")+`
 ORDER BY 1, 2`, planIDs)
	if err != nil {
		return fmt.Errorf("progress plan blockers: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var planID int64
		var ref string
		if err := rows.Scan(&planID, &ref); err != nil {
			return fmt.Errorf("scan progress plan blocker: %w", err)
		}
		plans[planID].BlockedBy = append(plans[planID].BlockedBy, ref)
	}
	return rows.Err()
}

// progressTask is one minted task, the plan that minted it, and the
// assignee Position needs but progress.Task does not carry. Positions are
// computed over these before anything is appended to a plan.
type progressTask struct {
	task     progress.Task
	plan     int64
	assignee string
}

// progressTasks reads every live task minted from one of plans, in mint
// order. Scoped to plans' own keys, so a caller that already narrowed
// progressDocs to one spec's covering plans reads only their tasks.
func (s *Store) progressTasks(ctx context.Context, projectID string, plans map[int64]*progress.Plan) ([]*progressTask, error) {
	planIDs := slices.Collect(maps.Keys(plans))
	if len(planIDs) == 0 {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT t.id, t.title, t.state, t.plan_doc, coalesce(t.assignee, '')
  FROM tasks t
  JOIN docs d ON d.id = t.plan_doc
 WHERE d.project_id = $1 AND d.kind = 'plan' AND d.deleted_at IS NULL
   AND d.id = ANY($2)
   AND t.deleted_at IS NULL
 ORDER BY t.created_at, t.id`, projectID, planIDs)
	if err != nil {
		return nil, fmt.Errorf("progress tasks of %s: %w", projectID, err)
	}
	defer rows.Close()

	var out []*progressTask
	for rows.Next() {
		var pt progressTask
		if err := rows.Scan(&pt.task.ID, &pt.task.Title, &pt.task.State, &pt.plan,
			&pt.assignee); err != nil {
			return nil, fmt.Errorf("scan progress task: %w", err)
		}
		out = append(out, &pt)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("progress tasks of %s: %w", projectID, err)
	}
	return out, nil
}

// progressDoneStates fills each task's DoneState in one query: the done_state
// of the repos its work landed in, the highest-ranked one when there are
// several. The repo set and the unmapped-repo default are taskClosed's, so
// the page and the blocking predicate agree on when a task has landed. A
// task with no landed commit keeps "", which TaskClass reads as merged.
func (s *Store) progressDoneStates(ctx context.Context, tasks []*progressTask) error {
	if len(tasks) == 0 {
		return nil
	}
	byID := make(map[string]*progressTask, len(tasks))
	for _, pt := range tasks {
		byID[pt.task.ID] = pt
	}
	doneState := `COALESCE(pr.done_state, '` + DefaultDoneState + `')`
	// MATERIALIZED reads project_repos once; a plain join probes its index
	// per landed task (TestProjectProgressQueryFootprint).
	rows, err := s.db.QueryContext(ctx, `
WITH pr AS MATERIALIZED (SELECT repo, done_state FROM project_repos)
SELECT DISTINCT ON (tc.task_id) tc.task_id, `+doneState+`
  FROM task_commits tc
  JOIN main_commits mc ON mc.repo = tc.repo AND mc.sha = tc.sha
  LEFT JOIN pr ON pr.repo = tc.repo
 WHERE tc.task_id = ANY($1)
 ORDER BY tc.task_id, `+deliveryRank(doneState)+` DESC`, slices.Collect(maps.Keys(byID)))
	if err != nil {
		return fmt.Errorf("progress done states: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, state string
		if err := rows.Scan(&id, &state); err != nil {
			return fmt.Errorf("scan progress done state: %w", err)
		}
		byID[id].task.DoneState = state
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("progress done states: %w", err)
	}
	return nil
}

// progressPositions fills every task's Position, and its Stall for subject
// (WL-REQ-1962). A landed task needs no facts — its delivery state outranks
// any PR or CI row, and it has no stall reason — so the open ones alone drive
// the bulk reads: their leases, their PRs, those PRs' repo branch rules, the
// CI runs on those PRs' head SHAs, the approvals and decisions awaiting
// someone, and their open blockers.
func (s *Store) progressPositions(ctx context.Context, projectID, subject string,
	tasks []*progressTask, plans map[int64]*progress.Plan) error {
	open := map[string]*progressTask{}
	for _, pt := range tasks {
		if progress.TaskClass(pt.task.State, pt.task.DoneState) != "landed" {
			open[pt.task.ID] = pt
		}
	}
	if len(open) == 0 {
		for _, pt := range tasks {
			pt.task.Position = progress.Position(progress.PositionFacts{
				State: pt.task.State, DoneState: pt.task.DoneState,
				Assignee: pt.assignee, Now: s.Now(),
			})
		}
		return nil
	}

	held, err := s.openLeasesForTasks(ctx, slices.Collect(maps.Keys(open)))
	if err != nil {
		return err
	}
	leases := map[string]*progress.LeaseFact{}
	for id, l := range held {
		leases[id] = &progress.LeaseFact{Actor: l.ActorID, Since: l.AcquiredAt}
	}

	openPRs, err := s.OpenPRsForProject(ctx, projectID)
	if err != nil {
		return err
	}
	prs := map[string]*progress.PRFact{}
	queued := map[string]bool{}
	shas := map[string]RepoSHA{}
	var keys []RepoSHA
	repoSet := map[string]bool{}
	// OpenPRsForProject is newest first, so the first PR seen for a task is
	// the one that wins.
	for _, pr := range openPRs {
		if pr.TaskID == nil || open[*pr.TaskID] == nil || prs[*pr.TaskID] != nil {
			continue
		}
		prs[*pr.TaskID] = &progress.PRFact{Repo: pr.Repo, Number: pr.Number, URL: pr.URL}
		queued[*pr.TaskID] = pr.QueuedAt != nil
		repoSet[pr.Repo] = true
		key := RepoSHA{Repo: pr.Repo, SHA: pr.HeadSHA}
		shas[*pr.TaskID] = key
		keys = append(keys, key)
	}

	var repos []string
	for repo := range repoSet {
		repos = append(repos, repo)
	}
	mergeQueues, err := s.BranchRulesForRepos(ctx, repos)
	if err != nil {
		return err
	}
	for taskID, pr := range prs {
		pr.MergeQueue = mergeQueues[shas[taskID].Repo]
	}

	runs, err := s.CIRunsForSHAs(ctx, keys)
	if err != nil {
		return err
	}
	openIDs := slices.Collect(maps.Keys(open))
	approvals, err := s.progressApprovalsFor(ctx, openIDs)
	if err != nil {
		return err
	}
	decisions, err := s.progressDecisionsFor(ctx, openIDs)
	if err != nil {
		return err
	}
	// A plan-level hold is PlanBlocked, read per plan; BlockedBy names only
	// the open task a dependency edge waits on.
	blockers := map[string]string{}
	err = s.eachOpenBlocker(ctx, "", openIDs, false, func(depID string, ref TaskRef) {
		if cur, ok := blockers[depID]; !ok || model.CompareTaskIDs(ref.ID, cur) < 0 {
			blockers[depID] = ref.ID
		}
	})
	if err != nil {
		return err
	}
	for _, pt := range tasks {
		f := progress.PositionFacts{
			State: pt.task.State, DoneState: pt.task.DoneState,
			Assignee: pt.assignee, Now: s.Now(),
		}
		if open[pt.task.ID] != nil {
			f.Lease, f.PR = leases[pt.task.ID], prs[pt.task.ID]
			f.Queued = queued[pt.task.ID]
			if latest := latestRun(runs[shas[pt.task.ID]]); latest != nil {
				f.CI = &progress.CIFact{Status: latest.Status}
				if latest.Conclusion != nil {
					f.CI.Conclusion = *latest.Conclusion
				}
			}
			pt.task.Merge = progress.MergeAct(f)
			f.ApprovalFor, f.DecisionFor = approvals[pt.task.ID], decisions[pt.task.ID]
			f.BlockedBy = blockers[pt.task.ID]
			if plan := plans[pt.plan]; plan != nil && len(plan.BlockedBy) > 0 {
				f.PlanBlocked = plan.BlockedBy[0]
			}
			pt.task.BlockedBy = f.BlockedBy
			pt.task.Stall = progress.StallReason(f, subject)
			if pt.task.Stall == "your_turn" {
				pt.task.Turn = progress.TurnKind(f, subject)
			}
			if f.Lease != nil {
				pt.task.LeaseHolder = f.Lease.Actor
			}
			if f.PR != nil {
				pt.task.PRURL = f.PR.URL
			}
		}
		pt.task.Position = progress.Position(f)
	}
	return nil
}

// progressApprovalsFor maps each task to the actors an awaiting approval on
// the task, or on its open PR, waits for: the required actor, and every actor
// whose stored groups hold the required role (the match ApprovalsAwaiting
// makes against a subject's groups).
func (s *Store) progressApprovalsFor(ctx context.Context, taskIDs []string) (map[string][]string, error) {
	return s.progressActorsFor(ctx, "approvals", `
WITH subj AS (
  SELECT id AS task_id, 'task' AS kind, id AS entity_id FROM unnest($1::text[]) id
  UNION ALL
  SELECT task_id, 'pr', repo || '#' || number
    FROM github_pull_requests WHERE task_id = ANY($1) AND state = 'open'
)
SELECT DISTINCT subj.task_id, act.id
  FROM subj
  JOIN approvals a ON a.entity_kind = subj.kind AND a.entity_id = subj.entity_id
                  AND a.state = 'awaiting'
  JOIN actors act ON act.id = a.required_actor OR act.groups ? a.required_role
 ORDER BY 1, 2`, taskIDs)
}

// progressDecisionsFor maps each task with an open decision to the actors who
// may answer it: its assignee, or, while it has none, its project's crew
// (RecordDecision's rule).
func (s *Store) progressDecisionsFor(ctx context.Context, taskIDs []string) (map[string][]string, error) {
	return s.progressActorsFor(ctx, "decisions", `
SELECT DISTINCT t.id, coalesce(nullif(t.assignee, ''), pp.actor_id)
  FROM tasks t
  LEFT JOIN project_participants pp ON nullif(t.assignee, '') IS NULL AND pp.project_id = t.project_id
 WHERE t.id = ANY($1)
   AND EXISTS (SELECT 1 FROM decisions d WHERE d.task_id = t.id AND d.answer IS NULL)
   AND coalesce(nullif(t.assignee, ''), pp.actor_id) IS NOT NULL
 ORDER BY 1, 2`, taskIDs)
}

// progressActorsFor runs a (task id, actor id) query over taskIDs and groups
// the actors by task.
func (s *Store) progressActorsFor(ctx context.Context, what, query string, taskIDs []string) (map[string][]string, error) {
	rows, err := s.db.QueryContext(ctx, query, taskIDs)
	if err != nil {
		return nil, fmt.Errorf("progress %s: %w", what, err)
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var taskID, actor string
		if err := rows.Scan(&taskID, &actor); err != nil {
			return nil, fmt.Errorf("scan progress %s: %w", what, err)
		}
		out[taskID] = append(out[taskID], actor)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("progress %s: %w", what, err)
	}
	return out, nil
}

// latestRun is the run reported most recently for a SHA — the one whose
// status describes the checks now, not an earlier workflow's verdict.
func latestRun(runs []CIRun) *CIRun {
	var out *CIRun
	for i := range runs {
		if out == nil || runs[i].UpdatedAt.After(out.UpdatedAt) {
			out = &runs[i]
		}
	}
	return out
}

// progressRally reads the project's active rally band, or nil when it has
// none.
func (s *Store) progressRally(ctx context.Context, projectID string) (*model.RallyBand, error) {
	rally, err := s.ActiveRally(ctx, projectID)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	members, err := s.RallyMemberCount(ctx, rally.ID)
	if err != nil {
		return nil, err
	}
	landed, err := s.rallyLandedCount(ctx, rally.ID)
	if err != nil {
		return nil, err
	}
	return &model.RallyBand{
		ID: rally.ID, Title: string(rally.Title), Members: members, Landed: landed,
	}, nil
}

// rallyLandedCount counts a rally's members whose state has landed —
// deliveredRankStates, the same ranks that decide "landed" everywhere else
// in this package. Shared by progressRally and ProgressPlacements so the two never
// disagree about what counts.
func (s *Store) rallyLandedCount(ctx context.Context, rallyID string) (int, error) {
	var landed int
	if err := s.db.QueryRowContext(ctx, `
SELECT count(DISTINCT e.to_task) FROM task_edges e
  JOIN tasks f ON f.id = e.to_task AND f.deleted_at IS NULL
 WHERE e.from_task = $1 AND e.type IN `+blockingTypes+`
   AND f.state IN (`+deliveredRankStates+`)`, rallyID).Scan(&landed); err != nil {
		return 0, fmt.Errorf("rally landed count for %s: %w", rallyID, err)
	}
	return landed, nil
}

// DraftRallyBand reads the project's draft rally as WL-REQ-1337's
// footer shows it — member count and the number of specs those members come
// from — or nil when the project has none. Landed is left at zero: a draft
// rally ranks nothing, so nothing in it has landed under it.
func (s *Store) DraftRallyBand(ctx context.Context, projectID string) (*model.RallyBand, error) {
	rally, err := s.DraftRally(ctx, projectID)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	members, err := s.RallyMemberCount(ctx, rally.ID)
	if err != nil {
		return nil, err
	}
	specs, err := s.rallySpecCount(ctx, rally.ID)
	if err != nil {
		return nil, err
	}
	return &model.RallyBand{
		ID: rally.ID, Title: string(rally.Title), Members: members, Specs: specs,
	}, nil
}

// rallySpecCount counts the distinct specs a rally's members work on: the
// specs covered by the plan each member was minted from or is about, plus the
// specs a member names directly (WL-REQ-1337's planning task does). A member that
// resolves to no spec — a task filed by hand into the rally — counts for
// none, which is honest: the footer says how many specs are represented, not
// how many members lack one.
func (s *Store) rallySpecCount(ctx context.Context, rallyID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `
WITH members AS (
  SELECT f.plan_doc, f.about_doc
    FROM task_edges e
    JOIN tasks f ON f.id = e.to_task AND f.deleted_at IS NULL
   WHERE e.from_task = $1 AND e.type IN `+blockingTypes+`
), plans AS (
  SELECT plan_doc AS doc FROM members WHERE plan_doc IS NOT NULL
  UNION
  SELECT m.about_doc FROM members m
    JOIN docs d ON d.id = m.about_doc AND d.kind = 'plan' AND d.deleted_at IS NULL
)
SELECT count(*) FROM (
  SELECT cs.doc_id AS spec FROM plans p
    JOIN covered_sections cs ON cs.plan_id = p.doc
  UNION
  SELECT m.about_doc FROM members m
    JOIN docs d ON d.id = m.about_doc AND d.kind = 'spec' AND d.deleted_at IS NULL
) s`, rallyID).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("rally spec count for %s: %w", rallyID, err)
	}
	return n, nil
}

// ProgressPlacement places one attributed task, document or rule on the
// Progress page (WL-REQ-1339): a task through its plan_doc or about_doc to the
// specs that plan covers, a plan through its covers edges, a spec to itself, a
// rule to the page's specs that arrange it, or to none. Which project the entity
// belongs to, and a task's state, are event attribution's answer (WL-REQ-1916),
// not this read's.
type ProgressPlacement struct {
	Task  string
	Rule  string // the ref the placement was asked for by
	Plan  int64
	Specs []int64
	Rally *model.RallyBand // set when Task is a rally or a rally member
}

// ProgressPlacements places tasks, docs and rules (by ref) under the specs that
// projectID's Progress page (WL-SPEC-85) groups them by, one query per id family — no
// per-id round trips. A task's plan_doc wins over its about_doc when both are
// set; either way the referenced doc is joined on kind only, so a plan stuck at
// the "no_record" progress state still resolves through plan_doc — that state is
// progress.Derive's judgment, not a fact this read filters on.
//
// A deleted task or document is placed like any other: an open page has to take
// its row away, and hears of the delete only through the frame this places. A
// rule of any project is placed: projectID's specs may arrange it.
func (s *Store) ProgressPlacements(ctx context.Context, projectID string, tasks []string, docs []int64, rules []string) ([]ProgressPlacement, error) {
	if len(tasks) == 0 && len(docs) == 0 && len(rules) == 0 {
		return nil, nil
	}

	taskRows, err := s.progressRefTasks(ctx, tasks)
	if err != nil {
		return nil, err
	}

	docIDs := append([]int64{}, docs...)
	for _, t := range taskRows {
		if t.resolveDoc != 0 {
			docIDs = append(docIDs, t.resolveDoc)
		}
	}
	docKind, err := s.progressRefDocs(ctx, docIDs)
	if err != nil {
		return nil, err
	}

	var planIDs []int64
	for id, kind := range docKind {
		if kind == "plan" {
			planIDs = append(planIDs, id)
		}
	}
	covers, err := s.progressRefCovers(ctx, planIDs)
	if err != nil {
		return nil, err
	}

	rallyOf, bands, err := s.progressRefRallies(ctx, tasks)
	if err != nil {
		return nil, err
	}

	var out []ProgressPlacement
	for _, id := range docs {
		kind, ok := docKind[id]
		if !ok {
			continue
		}
		var p ProgressPlacement
		if kind == "spec" {
			p.Specs = []int64{id}
		} else {
			p.Plan, p.Specs = id, covers[id]
		}
		out = append(out, p)
	}
	for _, t := range taskRows {
		p := ProgressPlacement{Task: t.id, Rally: bands[rallyOf[t.id]]}
		switch docKind[t.resolveDoc] {
		case "spec":
			p.Specs = []int64{t.resolveDoc}
		case "plan":
			p.Plan, p.Specs = t.resolveDoc, covers[t.resolveDoc]
		}
		out = append(out, p)
	}
	arrangedIn, err := s.progressRefRules(ctx, projectID, rules)
	if err != nil {
		return nil, err
	}
	for _, ref := range rules {
		if specs, ok := arrangedIn[ref]; ok {
			out = append(out, ProgressPlacement{Rule: ref, Specs: specs})
		}
	}
	return out, nil
}

// progressRefRules maps each rule ref to projectID's specs that arrange the
// rule. A rule of the project itself that none of them arranges maps to no spec:
// it may be a user story, or a requirement of one (WL-REQ-1844). Another
// project's rule is not on the Progress page then, and is left out.
func (s *Store) progressRefRules(ctx context.Context, projectID string, refs []string) (map[string][]int64, error) {
	out := map[string][]int64{}
	keys, numbers, asWritten := parseRuleRefs(refs)
	if len(keys) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT DISTINCT p.key, r.number, d.id
  FROM rules r
  JOIN projects p ON p.id = r.project_id
  LEFT JOIN (doc_rules dr JOIN docs d ON d.id = dr.doc_id AND d.kind = 'spec' AND d.project_id = $3)
         ON dr.rule_id = r.id
 WHERE (p.key, r.number) IN (SELECT * FROM unnest($1::text[], $2::bigint[]))
   AND (d.id IS NOT NULL OR r.project_id = $3)
 ORDER BY d.id`, keys, numbers, projectID)
	if err != nil {
		return nil, fmt.Errorf("progress ref rules: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var key designdoc.RuleRef
		var spec sql.NullInt64
		if err := rows.Scan(&key.Key, &key.Number, &spec); err != nil {
			return nil, fmt.Errorf("scan progress ref rule: %w", err)
		}
		for _, ref := range asWritten[key] {
			if spec.Valid {
				out[ref] = append(out[ref], spec.Int64)
			} else {
				out[ref] = nil
			}
		}
	}
	return out, rows.Err()
}

// progressRefTask is one task's id plus the single doc id its plan_doc or
// about_doc resolves to (plan_doc wins, 0 means neither is set).
type progressRefTask struct {
	id         string
	resolveDoc int64
}

func (s *Store) progressRefTasks(ctx context.Context, ids []string) ([]progressRefTask, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT id, coalesce(plan_doc, about_doc, 0)
  FROM tasks
 WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("progress ref tasks: %w", err)
	}
	defer rows.Close()

	var out []progressRefTask
	for rows.Next() {
		var t progressRefTask
		if err := rows.Scan(&t.id, &t.resolveDoc); err != nil {
			return nil, fmt.Errorf("scan progress ref task: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// progressRefDocs maps each doc to its kind: enough to tell a spec from a
// plan.
func (s *Store) progressRefDocs(ctx context.Context, ids []int64) (map[int64]string, error) {
	out := map[int64]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT id, kind
  FROM docs
 WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("progress ref docs: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var id int64
		var kind string
		if err := rows.Scan(&id, &kind); err != nil {
			return nil, fmt.Errorf("scan progress ref doc: %w", err)
		}
		out[id] = kind
	}
	return out, rows.Err()
}

// progressRefCovers maps each plan id to the specs it covers, DISTINCT
// because progressPlanBody-style plans name the same spec once per section.
func (s *Store) progressRefCovers(ctx context.Context, planIDs []int64) (map[int64][]int64, error) {
	out := map[int64][]int64{}
	if len(planIDs) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT DISTINCT plan_id, doc_id
  FROM covered_sections
 WHERE plan_id = ANY($1)`, planIDs)
	if err != nil {
		return nil, fmt.Errorf("progress ref covers: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var from, to int64
		if err := rows.Scan(&from, &to); err != nil {
			return nil, fmt.Errorf("scan progress ref cover: %w", err)
		}
		out[from] = append(out[from], to)
	}
	return out, rows.Err()
}

// progressRefRallyInfo is one rally's identity as read off the tasks row —
// title and state are what progressRefRallyBand needs to pick its branch.
type progressRefRallyInfo struct {
	id, title, state string
}

// progressRefRallies resolves, for each task, the rally it is either a
// member of or itself is: one query joining each task to a dependency edge
// that ends at it (its membership, if any) and then to whichever of the task
// itself or that edge's source is a live rally row — a task that is neither drops out of
// the join. The bands are then built per distinct rally found, a count
// bounded by how many rallies a project can have (one active, one draft),
// never by how many tasks were asked about.
func (s *Store) progressRefRallies(ctx context.Context, taskIDs []string) (map[string]string, map[string]*model.RallyBand, error) {
	byTask := map[string]string{}
	if len(taskIDs) == 0 {
		return byTask, nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT t.id, r.id, r.title, r.state
  FROM tasks t
  LEFT JOIN task_edges e ON e.to_task = t.id AND e.type IN `+blockingTypes+`
  JOIN tasks r ON r.id = CASE WHEN t.kind = 'rally' THEN t.id ELSE e.from_task END
              AND r.kind = 'rally' AND r.deleted_at IS NULL
 WHERE t.id = ANY($1)`, taskIDs)
	if err != nil {
		return nil, nil, fmt.Errorf("progress ref rallies: %w", err)
	}
	defer rows.Close()

	rallies := map[string]progressRefRallyInfo{}
	for rows.Next() {
		var memberID string
		var info progressRefRallyInfo
		if err := rows.Scan(&memberID, &info.id, &info.title, &info.state); err != nil {
			return nil, nil, fmt.Errorf("scan progress ref rally: %w", err)
		}
		byTask[memberID] = info.id
		rallies[info.id] = info
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("progress ref rallies: %w", err)
	}

	bands := map[string]*model.RallyBand{}
	for id, info := range rallies {
		band, err := s.progressRefRallyBand(ctx, info)
		if err != nil {
			return nil, nil, err
		}
		bands[id] = band
	}
	return byTask, bands, nil
}

// progressRefRallyBand builds one rally's band the way progressRally and
// DraftRallyBand do, branching on the rally's own state: draft counts specs
// (WL-REQ-1337's footer), anything else counts landed members (WL-REQ-1336's bar).
func (s *Store) progressRefRallyBand(ctx context.Context, info progressRefRallyInfo) (*model.RallyBand, error) {
	members, err := s.RallyMemberCount(ctx, info.id)
	if err != nil {
		return nil, err
	}
	band := &model.RallyBand{ID: info.id, Title: info.title, Members: members}
	if info.state == "draft" {
		band.Specs, err = s.rallySpecCount(ctx, info.id)
		return band, err
	}
	band.Landed, err = s.rallyLandedCount(ctx, info.id)
	return band, err
}

// ProjectHasSpecs reports whether the project has at least one live spec —
// the fact WL-REQ-1336 makes the Progress sidebar entry and the route
// itself conditional on (WL-REQ-341: a surface appears when the project has
// facts for it).
func (s *Store) ProjectHasSpecs(ctx context.Context, projectID string) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, `
SELECT EXISTS (
  SELECT 1 FROM docs
   WHERE project_id = $1 AND kind = 'spec' AND deleted_at IS NULL)`,
		projectID).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("project %s has specs: %w", projectID, err)
	}
	return exists, nil
}
