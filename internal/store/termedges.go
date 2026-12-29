package store

import (
	"database/sql"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/mdrender"
)

// Term edges (WL-REQ-1640): a derived specDependsOn edge from a rule to the
// definition of each term its current text marks.

// The recompute takes a transaction, not the Store, so WithMetrics and
// WithGlossaryProject set these once per process. A nil metrics pointer
// records nothing; a nil glossary means the instance has none.
var (
	termEdgeMetrics atomic.Pointer[storeMetrics]
	termGlossary    atomic.Pointer[string]
)

func termGlossaryProject() string {
	if p := termGlossary.Load(); p != nil {
		return *p
	}
	return ""
}

// termIndex finds live definitions by project and heading.
type termIndex map[[2]string]int64

func termKey(project, heading string) [2]string {
	return [2]string{project, strings.ToLower(strings.TrimSpace(heading))}
}

// resolve finds the definition term names in project: the project's own, else
// the glossary project's (WL-REQ-1368).
func (ix termIndex) resolve(project, glossary, term string) (int64, bool) {
	id, ok := ix[termKey(project, term)]
	if !ok && glossary != "" {
		id, ok = ix[termKey(glossary, term)]
	}
	return id, ok
}

// ruleEdge is a rule edge's two ends.
type ruleEdge struct{ from, to int64 }

func scanRuleEdge(r rowScanner) (ruleEdge, error) {
	var e ruleEdge
	return e, r.Scan(&e.from, &e.to)
}

// RecomputeTermEdges makes the term edges out of the given rules match the
// marks of their current text (WL-REQ-1640). A rule gets none to itself or to
// a rule it reaches over refines. A manual specDependsOn edge is never
// touched, and stands in for the derived one. Each edge written or removed is
// logged under eventID.
func RecomputeTermEdges(tx *sql.Tx, ruleIDs []int64, eventID int64) error {
	wanted, err := wantedTermEdges(tx, ruleIDs)
	if err != nil {
		return err
	}
	from, to := make([]int64, len(wanted)), make([]int64, len(wanted))
	for i, e := range wanted {
		from[i], to[i] = e.from, e.to
	}
	removed, err := writeTermEdges(tx, "remove", eventID,
		`DELETE FROM rule_edges e
		  WHERE e.from_rule = ANY($1) AND e.type = 'specDependsOn' AND e.source = 'derived'
		    AND NOT EXISTS (SELECT 1 FROM unnest($2::bigint[], $3::bigint[]) w(f, t) WHERE w.f = e.from_rule AND w.t = e.to_rule)
		 RETURNING e.from_rule, e.to_rule`, ruleIDs, from, to)
	if err != nil {
		return err
	}
	added, err := writeTermEdges(tx, "add", eventID,
		`INSERT INTO rule_edges (from_rule, to_rule, type, source)
		 SELECT f, t, 'specDependsOn', 'derived' FROM unnest($1::bigint[], $2::bigint[]) w(f, t) ORDER BY f, t
		 ON CONFLICT (from_rule, to_rule, type) DO NOTHING
		 RETURNING from_rule, to_rule`, from, to)
	if err != nil {
		return err
	}
	termEdgeMetrics.Load().termEdges(added, removed)
	return nil
}

// wantedTermEdges is the term edges the current text of the given rules calls
// for, each once.
func wantedTermEdges(tx *sql.Tx, ruleIDs []int64) ([]ruleEdge, error) {
	type marked struct {
		id      int64
		project string
		marks   []designdoc.TermMark
	}
	rows, err := tx.Query(
		`SELECT r.id, r.project_id, v.body FROM rules r
		   JOIN rule_versions v ON v.rule_id = r.id AND v.version = r.version
		  WHERE r.id = ANY($1)`, ruleIDs)
	if err != nil {
		return nil, fmt.Errorf("read rules for term edges: %w", err)
	}
	rules, err := collectRows(rows, "read rules for term edges", func(r rowScanner) (marked, error) {
		var m marked
		var body string
		err := r.Scan(&m.id, &m.project, &body)
		m.marks = mdrender.TermMarks(body)
		return m, err
	})
	if err != nil {
		return nil, err
	}
	rules = slices.DeleteFunc(rules, func(m marked) bool { return len(m.marks) == 0 })
	if len(rules) == 0 {
		return nil, nil
	}
	if err := lockTermEdges(tx); err != nil {
		return nil, err
	}
	glossary := termGlossaryProject()
	projects := []string{glossary}
	ids := make([]int64, len(rules))
	for i, m := range rules {
		projects, ids[i] = append(projects, m.project), m.id
	}
	rows, err = tx.Query(
		`SELECT r.id, r.project_id, v.heading FROM rules r
		   JOIN rule_versions v ON v.rule_id = r.id AND v.version = r.version
		  WHERE r.project_id = ANY($1) AND r.kind = $2 AND r.status IN ('draft', 'accepted')`,
		projects, designdoc.RuleKindDefinition)
	if err != nil {
		return nil, fmt.Errorf("read definitions for term edges: %w", err)
	}
	defer rows.Close()
	ix := termIndex{}
	for rows.Next() {
		var id int64
		var project, heading string
		if err := rows.Scan(&id, &project, &heading); err != nil {
			return nil, fmt.Errorf("scan definition: %w", err)
		}
		ix[termKey(project, heading)] = id
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read definitions for term edges: %w", err)
	}
	// skip holds every pair of a rule and one it reaches over refines, and
	// then each edge already in out. A rule reaches itself.
	rows, err = tx.Query(
		`WITH RECURSIVE reach(root, id) AS (
		     SELECT x, x FROM unnest($1::bigint[]) x
		      UNION
		     SELECT reach.root, e.to_rule FROM reach JOIN rule_edges e ON e.from_rule = reach.id AND e.type = 'refines'
		 ) SELECT root, id FROM reach`, ids)
	if err != nil {
		return nil, fmt.Errorf("walk refines for term edges: %w", err)
	}
	reached, err := collectRows(rows, "walk refines for term edges", scanRuleEdge)
	if err != nil {
		return nil, err
	}
	skip := make(map[ruleEdge]bool, len(reached))
	for _, e := range reached {
		skip[e] = true
	}
	var out []ruleEdge
	for _, m := range rules {
		for _, mark := range m.marks {
			def, ok := ix.resolve(m.project, glossary, mark.Term)
			if e := (ruleEdge{m.id, def}); ok && !skip[e] {
				skip[e] = true
				out = append(out, e)
			}
		}
	}
	return out, nil
}

// lockTermEdges makes a write of marked text and a write of a definition take
// turns until commit, so the later one reads what the earlier one committed.
func lockTermEdges(tx *sql.Tx) error {
	if _, err := tx.Exec(`SELECT pg_advisory_xact_lock(hashtext('worklode-term-edges'))`); err != nil {
		return fmt.Errorf("lock term edges: %w", err)
	}
	return nil
}

// writeTermEdges runs one term edge write, logs every row it returns and
// counts them.
func writeTermEdges(tx *sql.Tx, op string, eventID int64, query string, args ...any) (int, error) {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return 0, fmt.Errorf("%s term edges: %w", op, err)
	}
	edges, err := collectRows(rows, op+" term edges", scanRuleEdge)
	if err != nil {
		return 0, err
	}
	for _, e := range edges {
		if err := logRuleEdge(tx, e.from, e.to, "specDependsOn", op, eventID); err != nil {
			return 0, err
		}
	}
	return len(edges), nil
}

// recomputeRuleTerms recomputes the term edges a write of rule ruleID can
// change: its own, and when it is a live definition those of every rule in
// its project's scope.
func recomputeRuleTerms(tx *sql.Tx, ruleID, eventID int64) error {
	var project string
	var definition bool
	if err := tx.QueryRow(`SELECT project_id, kind = $2 AND status IN ('draft', 'accepted') FROM rules WHERE id = $1`,
		ruleID, designdoc.RuleKindDefinition).Scan(&project, &definition); err != nil {
		return fmt.Errorf("read rule %d for term edges: %w", ruleID, err)
	}
	if definition {
		if err := recomputeTermScope(tx, project, eventID); err != nil {
			return err
		}
	}
	return RecomputeTermEdges(tx, []int64{ruleID}, eventID)
}

// recomputeTermScope recomputes the term edges of every live marked rule a
// definition of project is in scope for: that project's, or every project's
// when project holds the instance glossary (WL-REQ-1640).
//
// ponytail: recomputes every marked rule in scope, whichever term it marks;
// filter on the old and new heading if definition writes get slow.
func recomputeTermScope(tx *sql.Tx, project string, eventID int64) error {
	if err := lockTermEdges(tx); err != nil {
		return err
	}
	rows, err := tx.Query(
		`SELECT r.id FROM rules r
		   JOIN rule_versions v ON v.rule_id = r.id AND v.version = r.version
		  WHERE r.status IN ('draft', 'accepted') AND position('[[' in v.body) > 0
		    AND ($2 OR r.project_id = $1)
		  ORDER BY r.id`, project, project == termGlossaryProject())
	if err != nil {
		return fmt.Errorf("find rules marking terms: %w", err)
	}
	ids, err := scanColumn[int64](rows, "find rules marking terms")
	if err != nil {
		return err
	}
	return RecomputeTermEdges(tx, ids, eventID)
}

// moveRuleTerms recomputes the term edges a rule's move from n.project to
// another project changes: terms resolve in the rule's own project, and a
// definition leaves the old one.
func moveRuleTerms(tx *sql.Tx, n renameNode, eventID int64) error {
	id, err := strconv.ParseInt(n.id, 10, 64)
	if err != nil {
		return fmt.Errorf("rule id %q: %w", n.id, err)
	}
	if n.rule == designdoc.RuleKindDefinition {
		if err := recomputeTermScope(tx, n.project, eventID); err != nil {
			return err
		}
	}
	return recomputeRuleTerms(tx, id, eventID)
}
