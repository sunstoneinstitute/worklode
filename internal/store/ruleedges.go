package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// ruleEdgeTypes are the wl: properties a rule edge may carry (S12, S26,
// S22, WL-REQ-165, WL-REQ-1901). supersedes and wasDerivedFrom reuse dct:replaces and
// prov:wasDerivedFrom (ns/ontology.ttl's reuse list). supersedes runs new ->
// old and amends runs amending -> amended; their inverses (supersededBy,
// amendedBy) are read from the far end and never stored.
var ruleEdgeTypes = map[string]bool{
	"refines": true, "needs": true, "constrains": true, "conflictsWith": true, "references": true,
	"amends": true, "supersedes": true, "wasDerivedFrom": true,
	"buildDependsOn": true, "deployDependsOn": true, "specDependsOn": true,
}

// ruleEdgeTypesList names the recognized types, for error messages. needs is
// left out: only a removal still takes it (WL-REQ-1901).
const ruleEdgeTypesList = "refines, specDependsOn, constrains, conflictsWith, references, amends, supersedes, wasDerivedFrom, buildDependsOn, deployDependsOn"

// ruleEdgeInverses maps each inferred inverse to its declared term. A write
// naming an inverse is refused, naming the declared term (WL-REQ-1288).
var ruleEdgeInverses = map[string]string{
	"refinedBy": "refines", "referencedBy": "references",
	"specDependencyOf": "specDependsOn", "neededBy": "specDependsOn",
	"supersededBy": "supersedes", "amendedBy": "amends", "buildDependedOnBy": "buildDependsOn",
	"deployDependencyOf": "deployDependsOn",
}

// checkRuleEdgeType refuses a type that is not a stored rule edge type.
func checkRuleEdgeType(typ string) error {
	if declared, ok := ruleEdgeInverses[typ]; ok {
		return fmt.Errorf("%s is inferred and never stored; write %s from the other rule: %w", typ, declared, ErrInvalidInput)
	}
	if !ruleEdgeTypes[typ] {
		return fmt.Errorf("edge type %q is not one of %s: %w", typ, ruleEdgeTypesList, ErrInvalidInput)
	}
	return nil
}

// LinkRules writes a manual edge.
// A second identical edge is ErrEdgeExists, and so is a conflictsWith edge
// whose reverse exists: the relation is symmetric and stored once per pair
// (rule_edges_symmetric_once). A self edge or an unknown type is
// ErrInvalidInput; an unknown rule id is ErrNotFound. A buildDependsOn or
// deployDependsOn edge that closes a cycle of the two is ErrCycle. needs is ErrInvalidInput: specDependsOn
// replaces it (WL-REQ-1901). supersedes has one
// writer, lode rule supersede (S22, R4): LinkRules refuses it. The from
// rule's arranging documents are logged under eventID (WL-REQ-1710).
func LinkRules(tx *sql.Tx, fromID, toID int64, typ string, eventID int64) error {
	if err := checkRuleEdgeType(typ); err != nil {
		return err
	}
	if typ == "needs" {
		return fmt.Errorf("needs is no longer written, use specDependsOn (WL-REQ-1901): %w", ErrInvalidInput)
	}
	if typ == "supersedes" {
		return fmt.Errorf("supersedes edges are written by lode rule supersede, not rule link: %w", ErrInvalidInput)
	}
	if fromID == toID {
		return fmt.Errorf("a rule cannot relate to itself: %w", ErrInvalidInput)
	}
	if typ == "references" {
		if err := linkReference(tx, fromID, toID); err != nil {
			return err
		}
		return logRuleEdge(tx, fromID, toID, typ, "add", eventID)
	}
	if typ == "buildDependsOn" || typ == "deployDependsOn" {
		// Task edges of the same kinds derive from these (WL-REQ-1901), so a
		// loop here would deadlock the tasks.
		cycle, err := closesOrderCycle(tx, fromID, toID)
		if err != nil {
			return err
		}
		if cycle {
			return fmt.Errorf("edge rule %s %s %s: %w", ruleRefOf(tx, fromID), typ, ruleRefOf(tx, toID), ErrCycle)
		}
	}
	// An edge derived from the rule's text becomes manual (WL-REQ-1640).
	res, err := tx.Exec(
		`INSERT INTO rule_edges (from_rule, to_rule, type, source) VALUES ($1, $2, $3, 'manual')
		 ON CONFLICT (from_rule, to_rule, type) DO UPDATE SET source = 'manual' WHERE rule_edges.source = 'derived'`,
		fromID, toID, typ)
	written := int64(1)
	if err == nil {
		written, err = res.RowsAffected()
	}
	switch {
	case err == nil && written == 0:
		return fmt.Errorf("rule %d already %s rule %d: %w", fromID, typ, toID, ErrEdgeExists)
	case isUniqueViolationOn(err, "rule_edges_symmetric_once"):
		return fmt.Errorf("rule %d already %s rule %d: %w", fromID, typ, toID, ErrEdgeExists)
	case pgViolation(err, "23503", "rule_edges_from_rule_fkey"), pgViolation(err, "23503", "rule_edges_to_rule_fkey"):
		return fmt.Errorf("rule: %w", ErrNotFound)
	case err != nil:
		return fmt.Errorf("link rule %d %s %d: %w", fromID, typ, toID, err)
	}
	if err := logRuleEdge(tx, fromID, toID, typ, "add", eventID); err != nil {
		return err
	}
	return recomputeForRuleEdge(tx, typ, eventID)
}

// recomputeForRuleEdge recomputes the derived task dependencies after an edge
// write of a type they derive from (WL-REQ-1901).
func recomputeForRuleEdge(tx *sql.Tx, typ string, eventID int64) error {
	if typ != "buildDependsOn" && typ != "deployDependsOn" {
		return nil
	}
	_, _, err := RecomputeDerivedDependencies(tx, time.Now(), eventID)
	return err
}

// closesOrderCycle reports whether fromID is reachable from toID over
// buildDependsOn and deployDependsOn edges. UNION keeps the walk finite on a stored cycle.
func closesOrderCycle(tx *sql.Tx, fromID, toID int64) (bool, error) {
	var found bool
	err := tx.QueryRow(`
		WITH RECURSIVE reach(id) AS (
		    SELECT $1::bigint
		     UNION
		    SELECT e.to_rule FROM rule_edges e JOIN reach r ON e.from_rule = r.id
		     WHERE e.type IN ('buildDependsOn', 'deployDependsOn')
		)
		SELECT EXISTS (SELECT 1 FROM reach WHERE id = $2)`, toID, fromID).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("walk build and deploy edges out of rule %d: %w", toID, err)
	}
	return found, nil
}

// logRuleEdge logs an edge write on the from rule's arranging documents, and
// for supersedes on the to rule's too: the old rule's graph carries its
// successor's dct:replaces.
func logRuleEdge(tx *sql.Tx, fromID, toID int64, typ, op string, eventID int64) error {
	change := map[string]string{"field": "edge", "op": op, "type": typ,
		"from": ruleRefOf(tx, fromID), "to": ruleRefOf(tx, toID)}
	if err := logRuleChange(tx, fromID, eventID, change); err != nil {
		return err
	}
	if typ != "supersedes" {
		return nil
	}
	return logRuleChange(tx, toID, eventID, change)
}

// UnlinkRules removes a manual edge, or reports ErrNotFound. A derived
// edge cannot be removed by hand: it comes back on the next version anyway.
// A refactor edge cannot be removed by hand either (S22, R4): it is undone
// only by a later refactor. A conflictsWith edge is removed whichever
// direction it was stored in. The from rule's arranging documents are logged
// under eventID.
func UnlinkRules(tx *sql.Tx, fromID, toID int64, typ string, eventID int64) error {
	if err := checkRuleEdgeType(typ); err != nil {
		return err
	}
	if typ == "references" {
		if err := unlinkReference(tx, fromID, toID); err != nil {
			return err
		}
		return logRuleEdge(tx, fromID, toID, typ, "remove", eventID)
	}
	var source string
	err := tx.QueryRow(`SELECT from_rule, to_rule, source FROM rule_edges
		 WHERE type = $3 AND ((from_rule = $1 AND to_rule = $2)
		    OR (type = 'conflictsWith' AND from_rule = $2 AND to_rule = $1))`,
		fromID, toID, typ).Scan(&fromID, &toID, &source)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("rule %d does not %s rule %d: %w", fromID, typ, toID, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("read edge %d %s %d: %w", fromID, typ, toID, err)
	}
	if source == "derived" {
		return fmt.Errorf("the %s edge from rule %d to %d is derived from its text; edit the rule instead: %w", typ, fromID, toID, ErrInvalidInput)
	}
	if source == "refactor" {
		return fmt.Errorf("the %s edge from rule %d to %d was written by a refactor; only a later refactor can undo it: %w", typ, fromID, toID, ErrInvalidInput)
	}
	if _, err := tx.Exec(`DELETE FROM rule_edges WHERE from_rule = $1 AND to_rule = $2 AND type = $3`,
		fromID, toID, typ); err != nil {
		return fmt.Errorf("unlink rule %d %s %d: %w", fromID, typ, toID, err)
	}
	if err := logRuleEdge(tx, fromID, toID, typ, "remove", eventID); err != nil {
		return err
	}
	return recomputeForRuleEdge(tx, typ, eventID)
}

// ListDocAmendments lists the amends edges onto the rules a document
// arranges, in section order then by amending rule (WL-REQ-165). A
// plan contains no rules, so a plan has none.
func (s *Store) ListDocAmendments(ctx context.Context, docID int64) ([]model.DocAmendment, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT dr.anchor, `+ruleRefSQL("p", "r")+`, `+ruleRefSQL("ap", "ar")+`
		   FROM doc_entries dr
		   JOIN docs d ON d.id = dr.doc_id
		   JOIN rules r ON r.id = dr.rule_id
		   JOIN projects p ON p.id = r.project_id
		   JOIN rule_edges e ON e.to_rule = r.id AND e.type = 'amends'
		   JOIN rules ar ON ar.id = e.from_rule
		   JOIN projects ap ON ap.id = ar.project_id
		  WHERE dr.doc_id = $1 AND d.kind <> 'plan'
		  ORDER BY dr.position, ap.key, ar.number`, docID)
	if err != nil {
		return nil, fmt.Errorf("list amendments of doc %d: %w", docID, err)
	}
	return collectRows(rows, fmt.Sprintf("list amendments of doc %d", docID), func(r rowScanner) (model.DocAmendment, error) {
		var a model.DocAmendment
		err := r.Scan(&a.Anchor, &a.Rule, &a.By)
		return a, err
	})
}

// ruleEdgesSQL lists every edge in or out of one rule with both refs and
// headings, outgoing first, then by type and the other rule's number. A
// references edge is a rule-to-rule inline_refs row at the referring rule's
// current version (WL-REQ-1852), one per pair whichever fields name it.
const ruleEdgesSQL = `WITH ids(a) AS (SELECT ARRAY[$1::bigint]),` + ruleEdgesOfIDs

// docRuleEdgesSQL is ruleEdgesSQL over every rule a document arranges: an
// edge between two of its rules is one row.
const docRuleEdgesSQL = `WITH ids(a) AS (SELECT array_agg(rule_id) FROM doc_rules WHERE doc_id = $1 AND rule_id IS NOT NULL),` + ruleEdgesOfIDs

// ruleEdgesOfIDs is the body of ruleEdgesSQL over the rule id array in
// ids(a). The predicates stay scalar-array (= ANY), which the planner can
// answer from the from/to indexes; an OR of IN-sublinks it cannot.
const ruleEdgesOfIDs = `
e AS (
    SELECT from_rule, to_rule, type, source, created_at FROM rule_edges
     WHERE from_rule = ANY((SELECT a FROM ids)::bigint[]) OR to_rule = ANY((SELECT a FROM ids)::bigint[])
    UNION ALL
    SELECT r.id, i.to_id::bigint, 'references', max(i.source), min(i.created_at)
      FROM inline_refs i JOIN rules r ON r.id::text = i.from_id AND r.version = i.from_version
     WHERE i.from_kind = 'rule' AND i.to_kind = 'rule'
       AND (i.from_id = ANY((SELECT a FROM ids)::text[]) OR i.to_id = ANY((SELECT a FROM ids)::text[]))
     GROUP BY r.id, i.to_id
)
SELECT e.type, e.source, e.created_at,
       pf.key, cf.number, cf.kind, vf.heading,
       pt.key, ct.number, ct.kind, vt.heading
  FROM e
  JOIN rules cf ON cf.id = e.from_rule
  JOIN projects pf ON pf.id = cf.project_id
  JOIN rule_versions vf ON vf.rule_id = cf.id AND vf.version = cf.version
  JOIN rules ct ON ct.id = e.to_rule
  JOIN projects pt ON pt.id = ct.project_id
  JOIN rule_versions vt ON vt.rule_id = ct.id AND vt.version = ct.version
 ORDER BY (e.from_rule = ANY((SELECT a FROM ids)::bigint[])) DESC, e.type, ct.number, cf.number`

// DocRuleEdges reads the edges in and out of every rule docID arranges, in
// one query, keyed by rule ref: an edge is listed under each of its ends.
// Each rule's list holds the rows GetRule's Edges would.
func (s *Store) DocRuleEdges(ctx context.Context, docID int64) (map[string][]model.RuleEdge, error) {
	rows, err := s.db.QueryContext(ctx, docRuleEdgesSQL, docID)
	if err != nil {
		return nil, fmt.Errorf("read rule edges of doc %d: %w", docID, err)
	}
	defer rows.Close()
	edges, err := scanRuleEdges(rows)
	if err != nil {
		return nil, err
	}
	out := map[string][]model.RuleEdge{}
	for _, e := range edges {
		out[e.From] = append(out[e.From], e)
		if e.To != e.From {
			out[e.To] = append(out[e.To], e)
		}
	}
	return out, nil
}

// scanRuleEdges turns the rows of ruleEdgesSQL into model edges.
func scanRuleEdges(rows *sql.Rows) ([]model.RuleEdge, error) {
	out := []model.RuleEdge{}
	for rows.Next() {
		var e model.RuleEdge
		var fk, tk, fkind, tkind string
		var fn, tn int64
		if err := rows.Scan(&e.Type, &e.Source, &e.CreatedAt, &fk, &fn, &fkind, &e.FromHeading, &tk, &tn, &tkind, &e.ToHeading); err != nil {
			return nil, fmt.Errorf("scan rule edge: %w", err)
		}
		e.From = designdoc.FormatRuleRef(fk, fn, fkind)
		e.To = designdoc.FormatRuleRef(tk, tn, tkind)
		out = append(out, e)
	}
	return out, rows.Err()
}

// linkReference writes a manual references row in inline_refs on the rule's
// body at its current version (WL-REQ-1640). A derived row for the same
// target becomes manual; a manual one is ErrEdgeExists.
func linkReference(tx *sql.Tx, fromID, toID int64) error {
	var version int
	err := tx.QueryRow(`SELECT version FROM rules WHERE id = $1`, fromID).Scan(&version)
	if err == nil {
		err = tx.QueryRow(`SELECT 1 FROM rules WHERE id = $1`, toID).Scan(new(int))
	}
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("rule: %w", ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("read rules %d, %d: %w", fromID, toID, err)
	}
	res, err := tx.Exec(
		`INSERT INTO inline_refs (from_kind, from_id, field, from_version, to_kind, to_id, lines, source)
		 VALUES ('rule', $1, 'body', $2, 'rule', $3, '{}', 'manual')
		 ON CONFLICT (from_kind, from_id, field, COALESCE(from_version, -1), to_kind, to_id,
		              COALESCE(via_doc, ''), COALESCE(via_anchor, ''))
		 DO UPDATE SET source = 'manual' WHERE inline_refs.source = 'derived'`,
		strconv.FormatInt(fromID, 10), version, strconv.FormatInt(toID, 10))
	if err != nil {
		return fmt.Errorf("link rule %d references %d: %w", fromID, toID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("rule %d already references rule %d: %w", fromID, toID, ErrEdgeExists)
	}
	return nil
}

// unlinkReference removes a manual references row at the rule's current
// version. A row the text still names stays, as derived. A derived-only
// reference is ErrInvalidInput: it comes from the text.
func unlinkReference(tx *sql.Tx, fromID, toID int64) error {
	var source string
	var named bool
	err := tx.QueryRow(
		`SELECT max(i.source), coalesce(bool_or(cardinality(i.lines) > 0) FILTER (WHERE i.source = 'manual'), false) FROM inline_refs i JOIN rules r ON r.id::text = i.from_id AND r.version = i.from_version
		  WHERE i.from_kind = 'rule' AND i.from_id = $1 AND i.to_kind = 'rule' AND i.to_id = $2
		 HAVING count(*) > 0`,
		strconv.FormatInt(fromID, 10), strconv.FormatInt(toID, 10)).Scan(&source, &named)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("rule %d does not reference rule %d: %w", fromID, toID, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("read reference %d -> %d: %w", fromID, toID, err)
	}
	if source == "derived" {
		return fmt.Errorf("the references edge from rule %d to %d is derived from its text; edit the rule instead: %w", fromID, toID, ErrInvalidInput)
	}
	q := `DELETE FROM inline_refs`
	if named {
		q = `UPDATE inline_refs SET source = 'derived'`
	}
	if _, err := tx.Exec(q+` WHERE from_kind = 'rule' AND from_id = $1::bigint::text AND to_kind = 'rule' AND to_id = $2::bigint::text
		   AND source = 'manual' AND from_version = (SELECT version FROM rules WHERE id = $1)`,
		fromID, toID); err != nil {
		return fmt.Errorf("unlink rule %d references %d: %w", fromID, toID, err)
	}
	return nil
}
