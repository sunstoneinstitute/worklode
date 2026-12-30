package store

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// Brief is the bounded payload an agent needs to start work on a task: the
// task row, its conventional branch, what holds it (open blocker tasks and
// unfinished blocking plans), and the active lease (nil when the task is
// unleased). It is deliberately bounded — no unbounded lists — so a brief is
// one cheap, predictable read;
// pinned SKILL.md bodies are the one deliberate exception, budget-bounded by
// the pin list the task author wrote.
//
// Parent is exactly one hop up — an agent should know its task belongs to
// "Delivery lifecycle" without spelunking, while the full ancestry and the
// sibling list are both unbounded and stay out.
type Brief struct {
	Task         model.Task           // the task row
	Body         string               // task body (mirrors Task.Body for the wire contract)
	Branch       string               // <prefix><id>-<slug>
	OpenBlockers []model.BriefBlocker // the open tasks holding this one, one per edge
	// BlockingPlans are the plan documents ordered before this task's plan
	// (WL-REQ-172) whose work is unfinished. A blocking plan still draft has
	// minted no task, so it lands here with nothing in OpenBlockers.
	BlockingPlans []model.DocRef
	// MergeHeldBy are the tasks holding this one's merge, one per unsatisfied
	// deployDependsOn edge. They never block it (WL-REQ-1901).
	MergeHeldBy []model.BriefBlocker
	Parent      *model.Task // the task's parent, or nil; only ID/Title/State are populated
	Lease       *Lease      // active lease, or nil
	// PinnedSkills are the task's pinned skills, content included; deleted
	// pins still resolve (with a warning) so briefs never break.
	PinnedSkills []Skill
	// SkillWarnings surface unknown/deleted pins.
	SkillWarnings []string
	// Blobs are the task's images and attachments, so an agent never has to
	// parse markdown to find them. A vision-capable agent can read the
	// screenshot the reporter actually saw; any agent can pull the log.
	Blobs []model.TaskBlob
	// StalePlan is the ref of the task's plan document when that plan is
	// stale (WL-REQ-171), "" otherwise.
	StalePlan string
	// DefinitionOfDone and Deliverables are the task's resolved done
	// declaration (WL-REQ-134), in prose and in structured form; briefDone.
	DefinitionOfDone *string
	Deliverables     []model.BriefDeliverable
}

// BriefOptions selects the optional work a brief does.
type BriefOptions struct {
	// Skills resolves the task's pinned skills and inlines their bodies.
	// Callers that only need the task row or the lease turn it off: pinned
	// bodies dominate the payload (a dozen pins run to hundreds of KB) and
	// cost a query and, on the API side, an embedding round trip.
	Skills bool
}

// Brief assembles the brief for taskID: the task row, its branch, what holds
// it, its parent, any active lease, and — when opts.Skills is set — its
// pinned skills. Returns ErrNotFound if the task does not exist. It runs a
// bounded, fixed number of queries — one more only when pins are asked for and
// the task has some — and never returns unbounded lists.
//
// A tombstoned task still briefs — this is a fetch by id, WL-REQ-117 — and Claim
// still refuses it.
func (s *Store) Brief(ctx context.Context, taskID string, opts BriefOptions) (*Brief, error) {
	t, err := s.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}

	blockers, err := s.openBlockers(ctx, taskID)
	if err != nil {
		return nil, err
	}

	held, err := s.mergeHeldBy(ctx, taskID)
	if err != nil {
		return nil, err
	}

	plans, err := s.blockingPlans(ctx, taskID)
	if err != nil {
		return nil, err
	}

	lease, err := s.ActiveLease(ctx, taskID)
	if errors.Is(err, ErrNotFound) {
		lease = nil
	} else if err != nil {
		return nil, err
	}

	parent, err := s.ParentOf(ctx, taskID)
	if err != nil {
		return nil, err
	}

	blobs, err := s.ListTaskBlobs(ctx, taskID)
	if err != nil {
		return nil, err
	}

	stalePlan, err := s.StalePlanRef(ctx, t.PlanDoc)
	if err != nil {
		return nil, err
	}

	definitionOfDone, deliverables, err := s.briefDone(ctx, taskID)
	if err != nil {
		return nil, err
	}

	var pinned []Skill
	var warnings []string
	if opts.Skills && len(t.Skills) > 0 {
		pinned, warnings, err = s.ResolvePins(ctx, t.Skills)
		if err != nil {
			return nil, err
		}
	}

	return &Brief{
		Task:             *t,
		Body:             string(t.Body),
		Branch:           BranchFor(t),
		OpenBlockers:     blockers,
		BlockingPlans:    plans,
		MergeHeldBy:      held,
		Parent:           parent,
		Lease:            lease,
		PinnedSkills:     pinned,
		SkillWarnings:    warnings,
		Blobs:            blobs,
		StalePlan:        stalePlan,
		DefinitionOfDone: definitionOfDone,
		Deliverables:     deliverables,
	}, nil
}

// ResolvePins resolves pinned skill names into skills with content, in pin
// order, deduped. Pins resolve through ResolveSkillRefs, so a pin written in
// "plugin:skill" form hits the qualified registry name exactly, a bare pin
// hits while it names one skill, and a qualified pin naming a plugin the org
// never synced still falls back to the segment after its first colon — the
// skill-identifier rule of WL-REQ-172.
//
// Every way a pin can fail to name one skill is a warning, never an error: a
// brief must not break because a skill was withdrawn, misspelled upstream, or
// shipped by two plugins at once. An unknown pin warns "not found"; a pin that
// names several qualified skills warns "ambiguous" and lists them, since
// picking one would silently give the task a skill nobody chose; a pin that
// resolves to a soft-deleted skill still comes back with its content, plus a
// "removed from its source repo" warning.
//
// Dedupe is on the resolved skill, not the pin: the fallback lets two pins
// ("tdd" and "superpowers:tdd") name one registry row, and inlining that
// skill's content twice would just inflate the brief. Warnings stay per pin —
// each names the spelling the task author wrote, and a pin resolving to a
// skill another pin already brought in is not an error to report.
//
// The brief and POST /api/v1/skills/recommend both go through here, so the
// two agree on the warning text without hand-copying it.
func (s *Store) ResolvePins(ctx context.Context, pins []string) ([]Skill, []string, error) {
	res, err := s.ResolveSkillRefs(ctx, pins)
	if err != nil {
		return nil, nil, fmt.Errorf("resolve pinned skills: %w", err)
	}

	var pinned []Skill
	var warnings []string
	seen := make(map[int64]bool, len(res))
	for _, r := range res {
		switch {
		case r.Skill == nil && len(r.Candidates) > 0:
			warnings = append(warnings, "pinned skill is ambiguous: "+r.Ref+
				" matches "+strings.Join(r.Candidates, ", "))
			continue
		case r.Skill == nil:
			warnings = append(warnings, "pinned skill not found: "+r.Ref)
			continue
		}
		if r.Skill.Deleted {
			warnings = append(warnings, "pinned skill removed from its source repo: "+r.Ref)
		}
		if seen[r.Skill.ID] {
			continue
		}
		seen[r.Skill.ID] = true
		pinned = append(pinned, *r.Skill)
	}
	return pinned, warnings, nil
}

// openBlockers returns the tasks holding taskID: the to_task of each of its
// unsatisfied dependency edges (edgeBlocks, the claim gate's predicate), and
// the open tasks of any plan ordered before its plan (WL-REQ-172). Each edge is
// a row with its kind and source, so a blocker joined by both kinds is listed
// twice (WL-REQ-1901); a plan's task has neither. Ordered by numeric id, then
// kind, for a stable payload.
//
// A blocking plan still draft has minted no task and so names none here; the
// brief reports it through blockingPlans instead.
func (s *Store) openBlockers(ctx context.Context, taskID string) ([]model.BriefBlocker, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, title, state, kind, source FROM (
		   SELECT b.id, b.title, b.state, `+dependencyKind+` AS kind, e.source
		     FROM task_edges e
		     JOIN tasks b ON b.id = e.to_task
		    WHERE e.from_task = $1
		      AND `+edgeBlocks+`
		   UNION
		   SELECT b.id, b.title, b.state, '', ''
		     FROM tasks dep
		     JOIN doc_edges de ON de.type = 'blockedBy' AND de.from_doc = dep.plan_doc
		     JOIN tasks b ON b.plan_doc = de.to_doc
		    WHERE dep.id = $1
		      AND b.deleted_at IS NULL
		      AND NOT `+taskClosed("b")+`
		      AND `+planOnlyBlocks+`
		 ) t
		  ORDER BY CAST(split_part(id, '-', 2) AS INTEGER), id, kind, source`, taskID)
	if err != nil {
		return nil, fmt.Errorf("open blockers of %s: %w", taskID, err)
	}
	return collectRows(rows, fmt.Sprintf("open blockers of %s", taskID), scanBriefBlocker)
}

// mergeHeldBy returns the tasks holding the merge of taskID's work: the to_task
// of each unsatisfied deployDependsOn edge (deployHolds), by numeric id. None of
// them blocks the claim, so openBlockers leaves them out (WL-REQ-1901).
func (s *Store) mergeHeldBy(ctx context.Context, taskID string) ([]model.BriefBlocker, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT b.id, b.title, b.state, e.type, e.source
		   FROM task_edges e
		   JOIN tasks b ON b.id = e.to_task
		  WHERE e.from_task = $1
		    AND `+deployHolds+`
		  ORDER BY CAST(split_part(b.id, '-', 2) AS INTEGER), b.id`, taskID)
	if err != nil {
		return nil, fmt.Errorf("tasks holding the merge of %s: %w", taskID, err)
	}
	return collectRows(rows, fmt.Sprintf("tasks holding the merge of %s", taskID), scanBriefBlocker)
}

func scanBriefBlocker(r rowScanner) (model.BriefBlocker, error) {
	var b model.BriefBlocker
	err := r.Scan(&b.ID, &b.Title, &b.State, &b.Kind, &b.Source)
	return b, err
}

// blockingPlans returns the unfinished plans ordered before taskID's own plan
// (planUnfinished, the predicate planBlockedCondition gates the ready set on),
// oldest document first. It is what tells an agent *which* plan is holding a
// task the claim path refuses — including a blocking plan still draft, whose
// unminted set leaves openBlockers nothing to name.
func (s *Store) blockingPlans(ctx context.Context, taskID string) ([]model.DocRef, error) {
	byTask, err := s.blockingPlansFor(ctx, []string{taskID})
	if err != nil {
		return nil, err
	}
	return byTask[taskID], nil
}

// blockingPlansFor is the bulk form of blockingPlans, keyed by task id: a
// surface reporting the plans holding many tasks would otherwise issue one
// query per task. Tasks no plan holds are absent from the map; ids is
// empty-safe. Ordering within each slice matches blockingPlans.
func (s *Store) blockingPlansFor(ctx context.Context, ids []string) (map[string][]model.DocRef, error) {
	out := map[string][]model.DocRef{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT dep.id, bd.id, bd.slug, coalesce(`+docRefSQL("bp", "bd")+`, bd.slug), bd.title, bd.status
		   FROM tasks dep
		   JOIN doc_edges de ON de.type = 'blockedBy' AND de.from_doc = dep.plan_doc
		   JOIN docs bd ON bd.id = de.to_doc
		   JOIN projects bp ON bp.id = bd.project_id
		  WHERE dep.id = ANY($1)
		    AND `+planUnfinished("bd")+`
		  ORDER BY dep.id, bd.id`, ids)
	if err != nil {
		return nil, fmt.Errorf("blocking plans of %v: %w", ids, err)
	}
	defer rows.Close()
	for rows.Next() {
		var task string
		var ref model.DocRef
		if err := rows.Scan(&task, &ref.ID, &ref.Slug, &ref.Ref, &ref.Title, &ref.Status); err != nil {
			return nil, fmt.Errorf("scan blocking plan: %w", err)
		}
		out[task] = append(out[task], ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("blocking plans of %v: %w", ids, err)
	}
	return out, nil
}
