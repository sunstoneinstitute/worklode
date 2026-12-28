package store

import (
	"context"
	"fmt"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// substantiveReferrersSQL lists, as (kind, id, edge), the referrers that make
// a new version of rule $1 substantive (WL-REQ-1665): rules that amend or
// supersede it, claimed and unfinished tasks of an accepted plan covering it,
// and accepted specs with an edge to a section arranging it. ruleGate asks
// whether it has a row and RuleReferrers marks its rows, so the two agree.
var substantiveReferrersSQL = `
SELECT 'rule' AS kind, e.from_rule::text AS id, e.type AS edge
  FROM rule_edges e WHERE e.to_rule = $1 AND e.type IN ('amends', 'supersedes')
UNION ALL
SELECT 'task', t.id, 'covers'
  FROM tasks t
  JOIN docs p ON p.id = t.plan_doc AND p.status = 'accepted' AND p.deleted_at IS NULL
  JOIN covered_rules c ON c.plan_id = p.id AND c.rule_id = $1
 WHERE t.deleted_at IS NULL AND t.state IN (` + claimedOpenStates + `)
UNION ALL
SELECT 'doc', d.id::text, e.type
  FROM doc_entries dr
  JOIN doc_edges e ON e.to_doc = dr.doc_id AND e.to_anchor = dr.anchor AND e.type IN ('requires', 'covers')
  JOIN docs d ON d.id = e.from_doc AND d.kind <> 'plan' AND d.status = 'accepted' AND d.deleted_at IS NULL
 WHERE dr.rule_id = $1`

// ruleReferrersSQL lists every referrer of rule $1, one row per edge
// (WL-REQ-1974). A conflictsWith edge is stored once per pair, so it is read
// from both ends. An inline reference counts at its source's current version.
var ruleReferrersSQL = `
WITH substantive AS (` + substantiveReferrersSQL + `),
refs AS (
    SELECT kind, id, edge FROM substantive
    UNION
    SELECT 'rule', from_rule::text, type FROM rule_edges WHERE to_rule = $1
    UNION
    SELECT 'rule', to_rule::text, type FROM rule_edges WHERE from_rule = $1 AND type = 'conflictsWith'
    UNION
    SELECT 'doc', doc_id::text, 'arranges' FROM doc_rules WHERE rule_id = $1
    UNION
    SELECT 'doc', plan_id::text, 'covers' FROM covered_rules WHERE rule_id = $1
    UNION
    SELECT 'doc', e.from_doc::text, e.type
      FROM doc_entries dr
      JOIN doc_edges e ON e.to_doc = dr.doc_id AND e.to_anchor = dr.anchor AND e.type IN ('defers', 'requires')
     WHERE dr.rule_id = $1
    UNION
    SELECT 'task', task_id, 'governedBy' FROM task_governed_by WHERE rule_id = $1
    UNION
    SELECT 'task', t.id, 'about' FROM tasks t
     WHERE t.about_rule = $1
        OR EXISTS (SELECT 1 FROM doc_entries dr
                    WHERE dr.rule_id = $1 AND dr.doc_id = t.about_doc AND dr.anchor = t.about_anchor)
    UNION
    SELECT i.from_kind, i.from_id, 'references' FROM inline_refs i
     WHERE i.to_kind = 'rule' AND i.to_id = $1::bigint::text AND i.from_kind IN ('doc', 'rule', 'task')
       AND (i.from_version IS NULL
            OR i.from_kind = 'doc' AND EXISTS (SELECT 1 FROM docs d WHERE d.id::text = i.from_id AND d.version = i.from_version)
            OR i.from_kind = 'rule' AND EXISTS (SELECT 1 FROM rules r WHERE r.id::text = i.from_id AND r.version = i.from_version))
)
SELECT x.kind, l.ref, x.edge, l.title, l.status,
       (x.kind, x.id, x.edge) IN (SELECT kind, id, edge FROM substantive)
  FROM refs x
  JOIN LATERAL (
    SELECT coalesce(` + docRefSQL("p", "d") + `, d.slug) AS ref, d.title, d.status
      FROM docs d JOIN projects p ON p.id = d.project_id
     WHERE d.id = CASE WHEN x.kind = 'doc' THEN x.id::bigint END AND d.deleted_at IS NULL
    UNION ALL
    SELECT ` + ruleRefSQL("p", "r") + `, v.heading, r.status
      FROM rules r JOIN projects p ON p.id = r.project_id
      JOIN rule_versions v ON v.rule_id = r.id AND v.version = r.version
     WHERE r.id = CASE WHEN x.kind = 'rule' THEN x.id::bigint END
    UNION ALL
    SELECT t.id, t.title, t.state FROM tasks t WHERE x.kind = 'task' AND t.id = x.id AND t.deleted_at IS NULL
  ) l ON true
 ORDER BY x.kind, length(l.ref), l.ref, x.edge`

// RuleReferrers lists what points at a rule, documents then rules then tasks,
// and marks what makes a new version of it substantive (WL-REQ-1974).
//
// gapIn links are absent: the store has no row linking a task to the rule it
// found lacking until task_targets exists (WL-REQ-1897).
func (s *Store) RuleReferrers(ctx context.Context, projectKey string, number int64) ([]model.RuleReferrer, error) {
	c, err := s.GetRule(ctx, projectKey, number)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, ruleReferrersSQL, c.ID)
	if err != nil {
		return nil, fmt.Errorf("referrers of rule %s: %w", c.Ref, err)
	}
	out, err := collectRows(rows, "referrers of rule "+c.Ref, func(r rowScanner) (model.RuleReferrer, error) {
		var x model.RuleReferrer
		err := r.Scan(&x.Kind, &x.Ref, &x.Edge, &x.Title, &x.Status, &x.Substantive)
		return x, err
	})
	return nonNil(out), err
}
