// jump.go answers the jump box's completions (WL-REQ-1246).

package store

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/refkind"
)

// The completion stages Jump reports, for the caller's metric.
const (
	JumpStageProject  = "project"
	JumpStageKind     = "kind"
	JumpStageNarrowed = "narrowed"
	JumpStageNone     = "none"
)

// JumpStages lists every stage.
var JumpStages = []string{JumpStageProject, JumpStageKind, JumpStageNarrowed, JumpStageNone}

// The dashed forms of an input. None admits `%` or `_`, so a matching input is
// safe as a LIKE prefix.
var (
	jumpKindInput  = regexp.MustCompile(`^(` + refkind.KeyPattern + `)-([A-Z]*)$`)
	jumpTaskInput  = regexp.MustCompile(`^(` + refkind.KeyPattern + `)-\d+$`)
	jumpInfixInput = regexp.MustCompile(`^(` + refkind.KeyPattern + `)-(` +
		refkind.Alternation(refkind.Rule) + `|` + refkind.SPEC + `|` + refkind.PLAN + `)-\d*$`)
)

// jumpInfixes are the infix entries, in the order they are listed.
var jumpInfixes = []struct{ infix, plural string }{
	{refkind.REQ, "Requirements"},
	{refkind.RULE, "Rules"},
	{refkind.US, "User stories"},
	{refkind.SPEC, "Specs"},
	{refkind.PLAN, "Plans"},
}

// Jump returns the completions for q as actorID sees them, and the stage q is
// in. actorID is empty for the open subject, which ranks nothing as its own.
func (s *Store) Jump(ctx context.Context, actorID, q string) (stage string, entries []model.JumpEntry, err error) {
	q = strings.ToUpper(strings.TrimSpace(q))
	actor := sql.NullString{String: actorID, Valid: actorID != ""}
	entries = []model.JumpEntry{}
	switch {
	case !strings.Contains(q, "-"):
		stage = JumpStageProject
		entries, err = s.jumpProjects(ctx, actor, q)
	case jumpKindInput.MatchString(q):
		stage = JumpStageKind
		m := jumpKindInput.FindStringSubmatch(q)
		entries, err = s.jumpKinds(ctx, m[1], m[2])
	case jumpTaskInput.MatchString(q):
		stage = JumpStageNarrowed
		entries, err = s.jumpTasks(ctx, jumpTaskInput.FindStringSubmatch(q)[1], actor, q)
	case jumpInfixInput.MatchString(q):
		stage = JumpStageNarrowed
		m := jumpInfixInput.FindStringSubmatch(q)
		if t, _ := refkind.Lookup(m[2]); t == refkind.Rule {
			entries, err = s.jumpRules(ctx, m[1], q)
		} else {
			entries, err = s.jumpDocs(ctx, m[1], actor, q)
		}
	default:
		stage = JumpStageNone
	}
	if err != nil {
		return stage, nil, fmt.Errorf("jump %s: %w", stage, err)
	}
	return stage, entries, nil
}

// jumpRows runs a query selecting (ref, state, title).
func (s *Store) jumpRows(ctx context.Context, query string, args ...any) ([]model.JumpEntry, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []model.JumpEntry{}
	for rows.Next() {
		var e model.JumpEntry
		if err := rows.Scan(&e.Ref, &e.State, &e.Title); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) jumpProjects(ctx context.Context, actor sql.NullString, prefix string) ([]model.JumpEntry, error) {
	// starts_with, not LIKE: this input is unrestricted.
	out, err := s.jumpRows(ctx,
		`SELECT p.key, '', p.name
		   FROM projects p
		   LEFT JOIN project_participants pp ON pp.project_id = p.id AND pp.actor_id = $2
		  WHERE starts_with(p.key, $1)
		  GROUP BY p.id
		  ORDER BY CASE WHEN bool_or(pp.is_lead OR pp.is_deputy) THEN 1
		                WHEN count(pp.actor_id) > 0 THEN 2 ELSE 3 END, p.key
		  LIMIT 20`, prefix, actor)
	for i := range out {
		out[i].Fill = out[i].Ref + "-"
	}
	return out, err
}

// jumpKinds lists the infixes key prints that start with letters, and under
// the bare dash up to five tasks, the newest of each task kind first.
func (s *Store) jumpKinds(ctx context.Context, key, letters string) ([]model.JumpEntry, error) {
	used, err := s.jumpRows(ctx,
		`SELECT upper(d.kind), '', ''
		   FROM docs d JOIN projects p ON p.id = d.project_id
		  WHERE p.key = $1 AND d.deleted_at IS NULL AND d.status <> 'withdrawn'
		 UNION
		 SELECT split_part(`+ruleRefSQL("p", "r")+`, '-', 2), '', ''
		   FROM rules r JOIN projects p ON p.id = r.project_id
		  WHERE p.key = $1 AND r.status <> 'withdrawn'`, key)
	if err != nil {
		return nil, err
	}
	inUse := map[string]bool{}
	for _, e := range used {
		inUse[e.Ref] = true
	}
	out := []model.JumpEntry{}
	for _, i := range jumpInfixes {
		if inUse[i.infix] && strings.HasPrefix(i.infix, letters) {
			out = append(out, model.JumpEntry{Ref: i.infix, Title: i.plural, Fill: key + "-" + i.infix + "-"})
		}
	}
	if letters != "" {
		return out, nil
	}
	tasks, err := s.jumpRows(ctx,
		`SELECT id, state, title FROM (
		   SELECT t.id, t.state, t.title, t.created_at,
		          substring(t.id from '[0-9]+$')::bigint AS num,
		          row_number() OVER (PARTITION BY t.kind
		              ORDER BY t.created_at DESC, substring(t.id from '[0-9]+$')::bigint DESC) AS rn
		     FROM tasks t JOIN projects p ON p.id = t.project_id
		    WHERE p.key = $1 AND t.deleted_at IS NULL AND t.state <> 'abandoned') k
		  ORDER BY rn, created_at DESC, num DESC
		  LIMIT 5`, key)
	return append(out, tasks...), err
}

// jumpTasks ranks by WL-REQ-1246's tiers. Tiers 5 to 7 are a property of the
// project, so within one key they never reorder.
func (s *Store) jumpTasks(ctx context.Context, key string, actor sql.NullString, prefix string) ([]model.JumpEntry, error) {
	return s.jumpRows(ctx,
		`WITH m AS (
		   SELECT p.id, coalesce(bool_or(pp.is_lead OR pp.is_deputy), false) AS lead,
		          count(pp.actor_id) > 0 AS crew
		     FROM projects p
		     LEFT JOIN project_participants pp ON pp.project_id = p.id AND pp.actor_id = $2
		    WHERE p.key = $1 GROUP BY p.id)
		 SELECT t.id, t.state, t.title
		   FROM tasks t JOIN m ON m.id = t.project_id
		  WHERE t.deleted_at IS NULL AND t.state <> 'abandoned' AND t.id LIKE $3 || '%'
		  ORDER BY CASE
		      WHEN t.kind = 'review' AND t.assignee = $2 THEN 1
		      WHEN t.assignee = $2 THEN 2
		      WHEN t.state = 'in_progress' AND EXISTS (SELECT 1 FROM leases l
		           WHERE l.task_id = t.id AND l.actor_id = $2 AND l.released_at IS NULL) THEN 3
		      WHEN t.created_by = $2 AND (
		           EXISTS (SELECT 1 FROM task_edges e WHERE e.from_task = t.id AND `+blockedCondition+`)
		           OR (`+planBlockedCondition+`)) THEN 4
		      WHEN m.lead THEN 5 WHEN m.crew THEN 6 ELSE 7 END,
		    t.created_at DESC, substring(t.id from '[0-9]+$')::bigint DESC
		  LIMIT 20`, key, actor, prefix)
}

// jumpDocs ranks a requested reviewer's documents first, then the owner's.
// The project tiers are one rank within one key, as for jumpTasks.
func (s *Store) jumpDocs(ctx context.Context, key string, actor sql.NullString, prefix string) ([]model.JumpEntry, error) {
	const ref = `p.key || '-' || upper(d.kind) || '-' || d.number`
	return s.jumpRows(ctx,
		`SELECT `+ref+`, d.status, d.title
		   FROM docs d JOIN projects p ON p.id = d.project_id
		  WHERE p.key = $1 AND d.deleted_at IS NULL AND d.status <> 'withdrawn'
		    AND `+ref+` LIKE $3 || '%'
		  ORDER BY CASE
		      WHEN EXISTS (SELECT 1 FROM doc_reviewers v WHERE v.doc_id = d.id AND v.actor_id = $2) THEN 1
		      WHEN d.owner = $2 THEN 2
		      ELSE 5 END,
		    d.created_at DESC, d.number DESC
		  LIMIT 20`, key, actor, prefix)
}

// jumpRules lists newest first: rules have only the project tiers.
func (s *Store) jumpRules(ctx context.Context, key, prefix string) ([]model.JumpEntry, error) {
	ref := ruleRefSQL("p", "r")
	return s.jumpRows(ctx,
		`SELECT `+ref+`, r.status, v.heading
		   FROM rules r JOIN projects p ON p.id = r.project_id
		   JOIN rule_versions v ON v.rule_id = r.id AND v.version = r.version
		  WHERE p.key = $1 AND r.status <> 'withdrawn' AND `+ref+` LIKE $2 || '%'
		  ORDER BY r.created_at DESC, r.number DESC
		  LIMIT 20`, key, prefix)
}
