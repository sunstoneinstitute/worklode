package store

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// versions.go is the one place a document or rule version moves (WL-REQ-1630).
// Each bump first copies the node's current row and its outgoing edges
// (and, for a document, its rule arrangement) into the snapshot tables at the
// current version, then increments the version. TestOnlyBumpFunctionsWriteVersions
// holds every other write path to that.

// bumpDocVersion snapshots document docID at its current version into
// doc_versions, doc_edge_versions and doc_rule_versions, then increments
// docs.version and returns the new version. Call it before any other write of
// the edit, so the snapshot holds the version being replaced.
//
// It also moves docs.updated_at, which is when the current version was made:
// the snapshot takes it as the replaced version's time, and ListDocVersions
// reads it for the new one. So a spec that gets a version from its rules alone
// counts as updated too. A caller with its own clock writes the time again.
//
// The snapshot holds the rendered text (WL-REQ-1299), so a version keeps
// what it showed even where a draft rule version it arranged is rewritten in
// place later.
//
// change, edit or normalize, is how the new version was made (WL-REQ-1855).
// The new version lives in docs until it is replaced, so the marker is stored
// on the snapshot row of the version it replaces; ListDocVersions reads it
// one version up.
//
// The snapshot also keeps whether the version was accepted. The new version of
// an accepted spec is accepted as it is written, and a normalize version is what
// the one it replaces was; any other starts unaccepted (WL-REQ-1909).
func bumpDocVersion(tx *sql.Tx, docID int64, change string) (int, error) {
	var body string
	if err := tx.QueryRow(`SELECT body FROM docs WHERE id = $1`, docID).Scan(&body); err != nil {
		return 0, fmt.Errorf("read doc %d before version bump: %w", docID, err)
	}
	texts, err := arrangedTexts(context.Background(), tx, "doc_rules", "x.doc_id = $1", docID)
	if err != nil {
		return 0, err
	}
	if _, err := tx.Exec(
		`INSERT INTO doc_versions (doc_id, version, body, title, issued, created_at, change, accepted)
		 SELECT id, version, $2, title, issued, updated_at, $3, version_accepted FROM docs WHERE id = $1`, docID, renderBody(body, texts[docID]), change,
	); err != nil {
		return 0, fmt.Errorf("snapshot doc %d before version bump: %w", docID, err)
	}
	if _, err := tx.Exec(
		`INSERT INTO doc_edge_versions
		   (doc_id, version, from_anchor, type, to_doc, to_anchor, to_external, to_rule, owner_doc, owner_external)
		 SELECT e.from_doc, d.version, e.from_anchor, e.type, e.to_doc, e.to_anchor, e.to_external,
		        e.to_rule, e.owner_doc, e.owner_external
		   FROM doc_edges e JOIN docs d ON d.id = e.from_doc
		  WHERE e.from_doc = $1`, docID,
	); err != nil {
		return 0, fmt.Errorf("snapshot edges of doc %d: %w", docID, err)
	}
	if _, err := tx.Exec(
		`INSERT INTO doc_rule_versions (doc_id, version, position, rule_id, rule_version, heading, depth, slug)
		 SELECT r.doc_id, d.version, r.position, r.rule_id, r.rule_version, r.heading, r.depth, r.slug
		   FROM doc_rules r JOIN docs d ON d.id = r.doc_id
		  WHERE r.doc_id = $1`, docID,
	); err != nil {
		return 0, fmt.Errorf("snapshot rules of doc %d: %w", docID, err)
	}
	var version int
	if err := tx.QueryRow(
		`UPDATE docs SET version = version + 1, updated_at = date_trunc('second', now()),
		        version_accepted = CASE WHEN $2 = 'normalize' THEN version_accepted
		                                ELSE kind <> 'plan' AND status = 'accepted' END
		  WHERE id = $1 RETURNING version`, docID, change,
	).Scan(&version); err != nil {
		return 0, fmt.Errorf("bump doc %d version: %w", docID, err)
	}
	return version, nil
}

// carryDocMarks brings what stands on document docID's own text to version,
// after a bump that leaves that text alone: its inline references (WL-REQ-1852)
// and its open range threads (WL-REQ-1317). A writer that changes the text
// derives and relocates them instead.
func carryDocMarks(tx *sql.Tx, docID int64, version int) error {
	if _, err := tx.Exec(
		`INSERT INTO inline_refs (from_kind, from_id, field, from_version, to_kind, to_id, via_doc, via_anchor, lines, source)
		 SELECT from_kind, from_id, field, $2::int, to_kind, to_id, via_doc, via_anchor, lines, source
		   FROM inline_refs
		  WHERE from_kind = 'doc' AND from_id = $1::bigint::text AND from_version = $2::int - 1`, docID, version,
	); err != nil {
		return fmt.Errorf("carry inline refs of doc %d: %w", docID, err)
	}
	if _, err := tx.Exec(
		`UPDATE review_threads SET version = $2::int
		  WHERE doc_id = $1 AND version = $2::int - 1 AND status = 'open' AND byte_start IS NOT NULL`, docID, version,
	); err != nil {
		return fmt.Errorf("carry open threads of doc %d: %w", docID, err)
	}
	return nil
}

// moveSpecsToAcceptedRules moves every live spec arranging one of ruleIDs
// at an older version than the rule's accepted one to that version
// (WL-REQ-1298). An accepted spec is bumped first, so its prior version
// keeps the rule versions it showed, and the sections whose rule moved are
// stamped revised in the new version; a draft spec follows without a bump. The
// specs of a closed project keep the text they had, as a withdrawn one does:
// nobody could approve another there. landing is the spec whose own accept
// lands the rules, 0 for none: it shows them in the version that lands, so it
// moves without a bump of its own. It returns the other accepted specs it
// bumped, with their new versions. change is bumpDocVersion's.
func moveSpecsToAcceptedRules(tx *sql.Tx, ruleIDs []int64, landing int64, change string) (map[int64]int, error) {
	return moveSpecs(tx, []int64{}, ruleIDs, landing, change)
}

// moveSpecToAcceptedRules is moveSpecsToAcceptedRules for all rules of the one
// spec docID.
func moveSpecToAcceptedRules(tx *sql.Tx, docID int64) error {
	_, err := moveSpecs(tx, []int64{docID}, []int64{}, 0, "edit")
	return err
}

// behindSQL is every place where a live spec d of an open project p shows a rule
// r, by its doc_rules row dr, at an older version than its newest accepted one.
// What moves a spec and what lists the specs to move (docsync.go) both read it.
const behindSQL = `doc_rules dr
	JOIN rules r ON r.id = dr.rule_id
	JOIN docs d ON d.id = dr.doc_id
	JOIN projects p ON p.id = d.project_id
	WHERE dr.rule_version < ` + acceptedVersionSQL + `
	  AND d.kind <> 'plan' AND d.deleted_at IS NULL AND d.status IN ('draft', 'accepted')
	  AND p.closed_at IS NULL`

// moveSpecs moves the live specs arranging one of ruleIDs, and the specs docIDs
// for all their rules.
func moveSpecs(tx *sql.Tx, docIDs, ruleIDs []int64, landing int64, change string) (map[int64]int, error) {
	rows, err := tx.Query(
		`SELECT DISTINCT dr.doc_id, d.status, d.version FROM `+behindSQL+`
		    AND (dr.rule_id = ANY($1) OR dr.doc_id = ANY($2))
		  ORDER BY dr.doc_id`, ruleIDs, docIDs)
	if err != nil {
		return nil, fmt.Errorf("specs arranging rules %v: %w", ruleIDs, err)
	}
	type spec struct {
		id       int64
		accepted bool
		version  int
	}
	var specs []spec
	for rows.Next() {
		var sp spec
		var status string
		if err := rows.Scan(&sp.id, &status, &sp.version); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan spec arranging rules %v: %w", ruleIDs, err)
		}
		sp.accepted = status == "accepted"
		specs = append(specs, sp)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("specs arranging rules %v: %w", ruleIDs, err)
	}
	bumped := map[int64]int{}
	for _, sp := range specs {
		version := 0
		if sp.id == landing {
			version = sp.version
		} else if sp.accepted {
			if version, err = bumpDocVersion(tx, sp.id, change); err != nil {
				return nil, err
			}
			if err := carryDocMarks(tx, sp.id, version); err != nil {
				return nil, err
			}
			bumped[sp.id] = version
		}
		if _, err := tx.Exec(
			`WITH moved AS (
			     UPDATE doc_rules dr SET rule_version = `+acceptedVersionSQL+`
			       FROM rules r
			      WHERE dr.doc_id = $1 AND r.id = dr.rule_id AND (dr.rule_id = ANY($2) OR dr.doc_id = ANY($4))
			        AND dr.rule_version < `+acceptedVersionSQL+`
			  RETURNING dr.position)
			 UPDATE doc_sections SET last_revised_in = $3
			  WHERE $3 > 0 AND doc_id = $1 AND position IN (SELECT position FROM moved)`,
			sp.id, ruleIDs, version, docIDs); err != nil {
			return nil, fmt.Errorf("move doc %d to accepted rule versions: %w", sp.id, err)
		}
	}
	return bumped, nil
}

// acceptedVersionSQL is the newest accepted version of rule r, NULL for none
// (WL-REQ-1909).
const acceptedVersionSQL = `(SELECT max(v.version) FROM rule_versions v WHERE v.rule_id = r.id AND ` + versionAcceptedSQL + `)`

// versionAcceptedSQL is whether version v of rule r was accepted (WL-REQ-1909).
// A server from before the flag may have accepted it while this one took over,
// so an accepted rule's status counts too.
const versionAcceptedSQL = `(v.accepted OR (r.status = 'accepted' AND v.version = r.version))`

// bumpRuleVersion snapshots rule ruleID's outgoing edges at its current
// version into rule_edge_versions, carries its manual inline_refs rows to
// the next version (the caller re-derives the rest, WL-REQ-1852), moves the
// rule to the next version, and inserts that version's text marked with
// change. An edit makes the version an unaccepted draft; a normalization keeps
// the rule's status and the replaced version's accepted flag and authors
// (WL-REQ-1855, WL-REQ-1909, WL-REQ-1924). It returns the new version.
func bumpRuleVersion(tx *sql.Tx, ruleID int64, heading, body, change string, eventID int64) (int, error) {
	var old string
	if err := tx.QueryRow(
		`SELECT v.body FROM rule_versions v JOIN rules r ON r.id = v.rule_id AND r.version = v.version WHERE r.id = $1`,
		ruleID).Scan(&old); err != nil {
		return 0, fmt.Errorf("read rule %d text: %w", ruleID, err)
	}
	if err := markRulesAccepted(tx, []int64{ruleID}); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(
		`INSERT INTO inline_refs (from_kind, from_id, field, from_version, to_kind, to_id, lines, source)
		 SELECT i.from_kind, i.from_id, i.field, r.version + 1, i.to_kind, i.to_id, '{}', 'manual'
		   FROM inline_refs i JOIN rules r ON r.id::text = i.from_id AND r.version = i.from_version
		  WHERE i.from_kind = 'rule' AND i.from_id = $1::bigint::text AND i.source = 'manual'`, ruleID,
	); err != nil {
		return 0, fmt.Errorf("carry manual refs of rule %d: %w", ruleID, err)
	}
	if _, err := tx.Exec(
		`INSERT INTO rule_edge_versions (rule_id, version, to_rule, type, source)
		 SELECT e.from_rule, r.version, e.to_rule, e.type, e.source
		   FROM rule_edges e JOIN rules r ON r.id = e.from_rule
		  WHERE e.from_rule = $1`, ruleID,
	); err != nil {
		return 0, fmt.Errorf("snapshot edges of rule %d: %w", ruleID, err)
	}
	var version int
	if err := tx.QueryRow(
		`UPDATE rules SET version = version + 1, updated_at = now(),
		        status = CASE WHEN $2 = 'normalize' THEN status ELSE 'draft' END
		  WHERE id = $1 RETURNING version`,
		ruleID, change).Scan(&version); err != nil {
		return 0, fmt.Errorf("bump rule %d: %w", ruleID, err)
	}
	if _, err := tx.Exec(
		`INSERT INTO rule_versions (rule_id, version, heading, body, change, accepted, authors)
		 SELECT $1, $2, $3, $4, $5, $5 = 'normalize' AND v.accepted, CASE WHEN $5 = 'normalize' THEN v.authors ELSE '{}' END
		   FROM rule_versions v WHERE v.rule_id = $1 AND v.version = $2 - 1`,
		ruleID, version, heading, body, change); err != nil {
		return 0, fmt.Errorf("insert rule %d v%d: %w", ruleID, version, err)
	}
	if err := logRuleChange(tx, ruleID, eventID, map[string]string{
		"field": "rule_version", "rule": ruleRefOf(tx, ruleID), "old": strconv.Itoa(version - 1), "new": strconv.Itoa(version)}); err != nil {
		return 0, err
	}
	return version, relocateRuleThreads(tx, ruleID, version-1, version, old, body, eventID)
}

// docEdgeSnapshot reads document id's outgoing edges as snapshotted at
// version.
func (s *Store) docEdgeSnapshot(ctx context.Context, id int64, version int) ([]model.DocEdge, error) {
	return s.storedEdgeSet(ctx, "doc_edge_versions", "e.doc_id = $1 AND e.version = $2", id, version)
}

// revisionEdges reads the edge set of document id's open candidate revision.
func (s *Store) revisionEdges(ctx context.Context, id int64) ([]model.DocEdge, error) {
	return s.storedEdgeSet(ctx, "doc_revision_edges", "e.doc_id = $1", id)
}

// storedEdgeSet reads an edge set kept outside doc_edges, with the far end
// and a defers owner named the way ListDocEdges names them.
func (s *Store) storedEdgeSet(ctx context.Context, table, where string, args ...any) ([]model.DocEdge, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT e.type, coalesce(e.from_anchor,''), coalesce(e.to_doc, ra.doc_id, 0),
		        coalesce(e.to_anchor, ra.anchor, ''), coalesce(e.to_external,''),
		        coalesce(d.project_id,''), coalesce(d.slug,''), coalesce(d.kind,''),
		        coalesce(d.number,0), coalesce(d.status,''), coalesce(`+docRefSQL("op", "od")+`, od.slug, e.owner_external, ''),
		        coalesce(`+ruleRefSQL("rp", "r")+`, ''), coalesce(d.title,''), coalesce(dp.key,''),
		        d.deleted_at IS NOT NULL
		   FROM `+table+` e
		   LEFT JOIN rules r ON r.id = e.to_rule
		   LEFT JOIN projects rp ON rp.id = r.project_id
		   LEFT JOIN LATERAL (
		            SELECT dr.doc_id, dr.anchor FROM doc_entries dr
		             WHERE dr.rule_id = e.to_rule
		             ORDER BY dr.doc_id, dr.position LIMIT 1
		        ) ra ON true
		   LEFT JOIN docs d ON d.id = coalesce(e.to_doc, ra.doc_id)
		   LEFT JOIN projects dp ON dp.id = d.project_id
		   LEFT JOIN docs od ON od.id = e.owner_doc
		   LEFT JOIN projects op ON op.id = od.project_id
		  WHERE `+where+`
		  ORDER BY e.type, coalesce(e.from_anchor,''), coalesce(e.to_doc, ra.doc_id, 0),
		           coalesce(e.to_anchor, ra.anchor, ''), coalesce(e.to_external,''), r.number`, args...)
	if err != nil {
		return nil, fmt.Errorf("read edges from %s: %w", table, err)
	}
	out, err := scanDocEdges(rows)
	if err != nil {
		return nil, fmt.Errorf("read edges from %s: %w", table, err)
	}
	return out, nil
}

// docVersionRules reads the entries document id arranged at version, rules
// and spec headings: from doc_rule_versions when snapshot is set, else from
// the live doc_rules.
func (s *Store) docVersionRules(ctx context.Context, id int64, version int, snapshot bool) ([]model.DocVersionRule, error) {
	table, where, args := "doc_rules", "x.doc_id = $1", []any{id}
	if snapshot {
		table, where, args = "doc_rule_versions", "x.doc_id = $1 AND x.version = $2", []any{id, version}
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT x.position, coalesce(`+ruleRefSQL("p", "r")+`, ''), coalesce(x.rule_version, 0),
		        coalesce(x.heading, ''), x.depth, coalesce(x.slug, '')
		   FROM `+table+` x
		   LEFT JOIN rules r ON r.id = x.rule_id
		   LEFT JOIN projects p ON p.id = r.project_id
		  WHERE `+where+`
		  ORDER BY x.position`, args...)
	if err != nil {
		return nil, fmt.Errorf("read rules of doc %d v%d: %w", id, version, err)
	}
	var entries []designdoc.Entry
	out, err := collectRows(rows, fmt.Sprintf("read rules of doc %d v%d", id, version), func(r rowScanner) (model.DocVersionRule, error) {
		var v model.DocVersionRule
		var e designdoc.Entry
		err := r.Scan(&v.Position, &v.Rule, &v.RuleVersion, &v.Heading, &v.Depth, &e.Slug)
		e.Depth = v.Depth
		entries = append(entries, e)
		return v, err
	})
	if err != nil {
		return nil, err
	}
	// The anchor is derived from the version's own arrangement (WL-REQ-165).
	for i, d := range designdoc.DeriveNumbers(entries) {
		out[i].Anchor = d.Anchor
	}
	return out, nil
}

// ruleEdgeSnapshotSQL reads a rule's outgoing edges as they stood at a
// version, in ruleEdgesSQL's column order: rule_edge_versions' snapshot plus
// that version's rule-to-rule inline_refs rows. A snapshot has no creation
// time.
const ruleEdgeSnapshotSQL = `
WITH e AS (
    SELECT rule_id, version, to_rule, type, source FROM rule_edge_versions
     WHERE rule_id = $1 AND version = $2
    UNION ALL
    SELECT $1, $2, i.to_id::bigint, 'references', max(i.source)
      FROM inline_refs i
     WHERE i.from_kind = 'rule' AND i.from_id = $1::bigint::text AND i.from_version = $2 AND i.to_kind = 'rule'
     GROUP BY i.to_id
)
SELECT e.type, e.source, '0001-01-01T00:00:00Z'::timestamptz,
       pf.key, cf.number, cf.kind, vf.heading,
       pt.key, ct.number, ct.kind, vt.heading
  FROM e
  JOIN rules cf ON cf.id = e.rule_id
  JOIN projects pf ON pf.id = cf.project_id
  JOIN rule_versions vf ON vf.rule_id = cf.id AND vf.version = e.version
  JOIN rules ct ON ct.id = e.to_rule
  JOIN projects pt ON pt.id = ct.project_id
  JOIN rule_versions vt ON vt.rule_id = ct.id AND vt.version = ct.version
 ORDER BY e.type, ct.number`
