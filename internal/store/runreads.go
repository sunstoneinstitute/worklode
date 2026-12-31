package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// What an agent of an unattended run may read outside its own project
// (WL-SPEC-86). It is the context of its task, and no more:
//
//   - The documents the task names: in its text, as its plan, and as the
//     document it is about.
//   - The rules that govern the task, the rules its text names, and the rules
//     that its project's documents or the documents above arrange.
//   - What such a rule, or one of the project's own, cannot be applied
//     without: its context closure (WL-REQ-1367), and the rules that amend or
//     replace it, because they say what it means now.
//
// A person wrote or published all of these links. An agent of a run must not be
// able to add one, or it could widen what it may read. So a rule that governs
// the task only because a Spec: trailer on its branch names it (source 'gate')
// does not count: the agent writes those commits. RunNamesOutside keeps most of
// those links from being made at all.

// runDocCond is true when the document aliased d is open to the agent of a run
// on task $2 in project $1.
const runDocCond = `(d.project_id = $1
	OR EXISTS (SELECT 1 FROM tasks t WHERE t.id = $2 AND d.id IN (t.plan_doc, t.about_doc))
	OR EXISTS (SELECT 1 FROM inline_refs i WHERE i.from_kind = 'task' AND i.from_id = $2
	            AND i.to_kind = 'doc' AND i.to_id = d.id::text))`

// RunReadsDoc reports whether an agent of an unattended run that works on
// taskID in project may read the document. An unknown document is ErrNotFound.
func (s *Store) RunReadsDoc(ctx context.Context, project, taskID string, docID int64) (bool, error) {
	return s.runReads(ctx, "doc", docID, `SELECT `+runDocCond+` FROM docs d WHERE d.id = $3`, project, taskID, docID)
}

// RunReadsRule is RunReadsDoc for a rule. It walks from the rule to whatever
// leans on it, and looks for one that is open by itself.
func (s *Store) RunReadsRule(ctx context.Context, project, taskID string, ruleID int64) (bool, error) {
	return s.runReads(ctx, "rule", ruleID, `
		WITH RECURSIVE near (id) AS (
			SELECT id FROM rules WHERE id = $3
			UNION
			SELECT CASE WHEN e.to_rule = n.id THEN e.from_rule ELSE e.to_rule END
			  FROM near n JOIN rule_edges e
			    ON (e.to_rule = n.id AND e.type IN `+contextEdgeTypes+`)
			    OR (e.from_rule = n.id AND e.type IN ('amends', 'supersedes'))
		)
		SELECT bool_or(r.project_id = $1
			OR EXISTS (SELECT 1 FROM task_governed_by g WHERE g.task_id = $2 AND g.rule_id = r.id AND g.source <> 'gate')
			OR EXISTS (SELECT 1 FROM inline_refs i WHERE i.from_kind = 'task' AND i.from_id = $2
			            AND i.to_kind = 'rule' AND i.to_id = r.id::text)
			OR EXISTS (SELECT 1 FROM doc_rules dr JOIN docs d ON d.id = dr.doc_id WHERE dr.rule_id = r.id AND `+runDocCond+`))
		  FROM near n JOIN rules r ON r.id = n.id HAVING count(*) > 0`, project, taskID, ruleID)
}

// RunNamesOutside reports whether a Spec: trailer that names the rule is the
// work of an unattended run on the task, and the rule is another project's. Such
// a trailer makes no link: it would show the agent the rule's heading, and hold
// up that project's tasks. The work is a run's when it is on the run's branch or
// a copy of that, whose name contains the branch's, or when one of the commits
// is where a run left the task. That stays so after the run has ended.
func RunNamesOutside(tx *sql.Tx, taskID string, ruleID int64, branch string, commits []string) (outside bool, err error) {
	err = tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM run_attempts a JOIN tasks t ON t.id = a.task_id JOIN rules r ON r.id = $2
		WHERE a.task_id = $1 AND r.project_id <> t.project_id
		  AND (strpos($3, a.branch) > 0 OR ARRAY[a.head_sha, a.merge_sha] && $4::text[]))`,
		taskID, ruleID, branch, commits).Scan(&outside)
	if err != nil {
		return false, fmt.Errorf("whose work on task %s names rule %d: %w", taskID, ruleID, err)
	}
	return outside, nil
}

func (s *Store) runReads(ctx context.Context, what string, id int64, query string, args ...any) (ok bool, err error) {
	err = s.db.QueryRowContext(ctx, query, args...).Scan(&ok)
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("%s %d: %w", what, id, ErrNotFound)
	}
	if err != nil {
		return false, fmt.Errorf("read who may read %s %d: %w", what, id, err)
	}
	return ok, nil
}

// SkillsOutsideRun lists the skills an agent of an unattended run is not shown:
// those that come from another project's repository, unless the task pins them.
// A skill from a repository of no project belongs to the whole organization.
func (s *Store) SkillsOutsideRun(ctx context.Context, project, taskID string) ([]int64, error) {
	t, err := s.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	pinned := []int64{}
	if len(t.Skills) > 0 {
		pins, err := s.ResolveSkillRefs(ctx, t.Skills)
		if err != nil {
			return nil, fmt.Errorf("resolve pinned skills of %s: %w", taskID, err)
		}
		for _, p := range pins {
			if p.Skill != nil {
				pinned = append(pinned, p.Skill.ID)
			}
		}
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT sk.id FROM skills sk JOIN project_repos pr ON lower(pr.repo) = lower(sk.source_repo)
		  WHERE pr.project_id <> $1 AND sk.id <> ALL ($2) ORDER BY sk.id`, project, pinned)
	if err != nil {
		return nil, fmt.Errorf("list skills outside project %s: %w", project, err)
	}
	return collectRows(rows, "list skills outside project "+project, func(r rowScanner) (id int64, err error) {
		return id, r.Scan(&id)
	})
}
