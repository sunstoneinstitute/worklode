package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/ns"
	"github.com/sunstoneinstitute/worklode/internal/refkind"
)

// ruleRow is one rule as a document's current arrangement holds it.
type ruleRow struct {
	id      int64
	version int
	heading string
	body    string
	anchor  string
	depth   int
	// copied: heading and body are the text a candidate revision copied
	// from the rule, which a later rule edit leaves behind (WL-REQ-1300).
	copied bool
}

// syncRules makes a document's rules agree with its parsed source.
// Every anchored section is a design rule or, when isSpecHeading holds and no
// prior rule matches it, a spec heading row (WL-REQ-1295); changed text rewrites the rule's draft version or, once
// that version is accepted, becomes its next version; anything else is a new
// rule numbered from the project's RULE counter. The arrangement
// (doc_rules) is rewritten in section order, each entry storing its depth
// and, when unnumbered, its slug (WL-REQ-165). Plans never reach here:
// rebuildSectionsFrom returns before calling it.
//
// matchRules says which rule each section is. After it, the second walk, in
// document order, bumps or keeps rules and writes doc_rules positions. minted
// reports whether a new rule was inserted.
func syncRules(tx *sql.Tx, docID int64, doc *designdoc.Document, priorTable string, eventID int64) (minted bool, derive func() error, err error) {
	var project string
	if err := tx.QueryRow(`SELECT project_id FROM docs WHERE id = $1`, docID).Scan(&project); err != nil {
		return false, nil, fmt.Errorf("project of doc %d: %w", docID, err)
	}
	prior, err := arrangedRules(tx, priorTable, docID)
	if err != nil {
		return false, nil, err
	}
	// An accept of a rule this starts to arrange waits for it, and then moves the
	// document too.
	named, err := namedRules(tx, doc)
	if err != nil {
		return false, nil, err
	}
	if err := lockRules(tx, docID, named...); err != nil {
		return false, nil, err
	}
	match, err := matchRules(tx, prior, doc)
	if err != nil {
		return false, nil, err
	}
	if err := refuseStaleCopies(tx, doc, match); err != nil {
		return false, nil, err
	}
	if _, err := tx.Exec(`DELETE FROM doc_rules WHERE doc_id = $1`, docID); err != nil {
		return false, nil, fmt.Errorf("clear arrangement of doc %d: %w", docID, err)
	}
	// changed collects the rules this write inserted or revised, so their
	// references can be derived once the whole arrangement and its section
	// anchors are written (derive, which the caller runs). Deriving inline in
	// this loop would miss a ref into the same document: the section it
	// names has no arrangement row yet (forward) or its own derivation
	// already ran (backward), so it would resolve through an empty or stale
	// arrangement and drop the edge every time (S26).
	type changedRule struct {
		id                    int64
		version               int
		prevHeading, prevBody string
		heading, body         string
	}
	var changed []changedRule
	position := 0
	for i, sec := range doc.Sections {
		if sec.Anchor == "" {
			continue
		}
		m := match[i]
		if m == nil && isSpecHeading(doc.Sections, i) {
			if _, err := tx.Exec(
				`INSERT INTO doc_rules (doc_id, position, heading, depth, slug) VALUES ($1, $2, $3, $4, $5)`,
				docID, position, sec.Title, sec.Level, entrySlug(sec)); err != nil {
				return false, nil, fmt.Errorf("arrange heading %s in doc %d: %w", sec.Anchor, docID, err)
			}
			position++
			continue
		}
		var id int64
		var version int
		switch {
		case m == nil:
			id, version, err = insertRule(tx, project, sec.Title, sec.Body, eventID)
			minted = true
		case m.heading != sec.Title || !sameRuleBody(m.body, sec.Body):
			id, version, err = reviseRule(tx, m.id, sec.Title, sec.Body, eventID)
		default:
			id, version = m.id, m.version
		}
		if err != nil {
			return false, nil, err
		}
		if m == nil || m.heading != sec.Title || !sameRuleBody(m.body, sec.Body) {
			c := changedRule{id: id, version: version, heading: sec.Title, body: sec.Body}
			if m != nil {
				c.prevHeading, c.prevBody = m.heading, m.body
			}
			changed = append(changed, c)
		}
		if _, err := tx.Exec(
			`INSERT INTO doc_rules (doc_id, position, rule_id, rule_version, depth, slug)
			 VALUES ($1, $2, $3, $4, $5, $6)`,
			docID, position, id, version, sec.Level, entrySlug(sec)); err != nil {
			return false, nil, fmt.Errorf("arrange rule %d in doc %d: %w", id, docID, err)
		}
		position++
	}
	// A rule this write left unchanged shows its newest accepted version,
	// which may have moved past the text the write was based on: a
	// candidate revision opened before `lode rule accept` holds the older
	// text (WL-REQ-1298).
	if _, err := tx.Exec(
		`UPDATE doc_rules dr SET rule_version = `+acceptedVersionSQL+`
		   FROM rules r
		  WHERE dr.doc_id = $1 AND r.id = dr.rule_id AND dr.rule_version < `+acceptedVersionSQL,
		docID); err != nil {
		return false, nil, fmt.Errorf("move doc %d to accepted rule versions: %w", docID, err)
	}
	return minted, func() error {
		for _, c := range changed {
			if err := deriveRuleText(tx, project, c.id, c.version, c.prevHeading, c.prevBody, c.heading, c.body, eventID); err != nil {
				return err
			}
			if err := checkTermSlug(tx, c.id); err != nil {
				return err
			}
		}
		return nil
	}, nil
}

// matchRules is the rule each section of doc is: one of prior, or one its
// heading names. nil is a section that is no rule yet.
//
// Matching a section to a prior rule runs in three priority passes over
// the whole document, not per section in document order: anchors are
// positional (`--update-section-anchors` rewrites every `{#sec-N}` from tree
// position, and authors renumber drafts by hand), so resolving matches
// section-by-section can let a later section steal an earlier one's identity
// through the heading fallback once its own anchor match is already taken.
// Pass 1 claims by anchor and heading both matching; pass 2 claims the
// remainder by heading; pass 3 claims what's left by anchor alone. Each
// prior rule is claimed at most once. When two sections share a heading,
// candidates are claimed in document order, one per section: the first
// unclaimed rule with that heading wins. Only after every section has its
// match (or none) are rules written.
func matchRules(tx *sql.Tx, prior []ruleRow, doc *designdoc.Document) ([]*ruleRow, error) {
	byAnchor := map[string]*ruleRow{}
	byHeading := map[string][]*ruleRow{}
	for i := range prior {
		byAnchor[prior[i].anchor] = &prior[i]
		byHeading[prior[i].heading] = append(byHeading[prior[i].heading], &prior[i])
	}
	claimed := map[int64]bool{}
	match := make([]*ruleRow, len(doc.Sections))

	// Pass 0: a heading naming its rule (the editable form's rule=, or the
	// ref a rendered heading prints, WL-REQ-1299) arranges that rule, from
	// this spec or any other.
	for i, sec := range doc.Sections {
		ref := namedRef(sec)
		if sec.Anchor == "" || ref == "" {
			continue
		}
		c, err := namedRule(tx, prior, ref)
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(prior, func(r ruleRow) bool { return r.id == c.id }) || c.heading != sec.Title || !sameRuleBody(c.body, sec.Body) {
			if err := refuseWithdrawnRule(tx, c.id, ref); err != nil {
				return nil, err
			}
		}
		if claimed[c.id] {
			return nil, fmt.Errorf("%s names %s, which an earlier heading already arranges: %w", sec.Anchor, ref, ErrInvalidInput)
		}
		match[i], claimed[c.id] = c, true
	}
	// Pass 1: anchor and heading both match.
	for i, sec := range doc.Sections {
		if sec.Anchor == "" || match[i] != nil {
			continue
		}
		if c := byAnchor[sec.Anchor]; c != nil && !claimed[c.id] && c.heading == sec.Title {
			match[i], claimed[c.id] = c, true
		}
	}
	// Pass 2: heading matches a still-unclaimed prior rule.
	for i, sec := range doc.Sections {
		if sec.Anchor == "" || match[i] != nil {
			continue
		}
		for _, c := range byHeading[sec.Title] {
			if !claimed[c.id] {
				match[i], claimed[c.id] = c, true
				break
			}
		}
	}
	// Pass 3: anchor matches a still-unclaimed prior rule.
	for i, sec := range doc.Sections {
		if sec.Anchor == "" || match[i] != nil {
			continue
		}
		if c := byAnchor[sec.Anchor]; c != nil && !claimed[c.id] {
			match[i], claimed[c.id] = c, true
		}
	}
	return match, nil
}

// refuseStaleCopies refuses a candidate's text edit to a rule that changed
// since the candidate copied it: writing the edit would revert the rule's own
// (WL-REQ-1300). An unedited copy is never written back, so a stale one only
// shows the rule at its current text.
func refuseStaleCopies(tx *sql.Tx, doc *designdoc.Document, match []*ruleRow) error {
	var stale []string
	for i, m := range match {
		if m == nil || !m.copied {
			continue
		}
		sec := doc.Sections[i]
		if m.heading == sec.Title && sameRuleBody(m.body, sec.Body) {
			continue
		}
		var version int
		var heading, body string
		if err := tx.QueryRow(
			`SELECT r.version, v.heading, v.body FROM rules r
			   JOIN rule_versions v ON v.rule_id = r.id AND v.version = r.version
			  WHERE r.id = $1`, m.id).Scan(&version, &heading, &body); err != nil {
			return fmt.Errorf("read rule %d: %w", m.id, err)
		}
		// A section restored to the rule's current text is not an edit
		// (WL-1730). Rebase the match onto the current version so syncRules
		// neither revises the rule nor arranges the stale one.
		if heading == sec.Title && sameRuleBody(body, sec.Body) {
			cur := *m
			cur.version, cur.heading, cur.body = version, heading, body
			match[i] = &cur
			continue
		}
		if version != m.version || heading != m.heading || !sameRuleBody(body, m.body) {
			stale = append(stale, ruleRefOf(tx, m.id))
		}
	}
	if len(stale) > 0 {
		return fmt.Errorf("the candidate edits %s, changed since the candidate copied it; "+
			"edit the rule with lode rule edit, or restore its current text in the candidate: %w",
			strings.Join(stale, ", "), ErrInvalidInput)
	}
	return nil
}

// namedRef is the rule a heading names: its rule= attribute, else the ref
// a rendered heading prints.
func namedRef(sec *designdoc.Section) string {
	if sec.Rule != "" {
		return sec.Rule
	}
	return sec.Ref
}

// entrySlug is the slug an entry stores for sec: its anchor when that is
// not a section number, which makes the entry unnumbered (WL-REQ-165).
func entrySlug(sec *designdoc.Section) any {
	if designdoc.IsSlug(sec.Anchor) {
		return sec.Anchor
	}
	return nil
}

// namedRules is the ids of the rules doc's headings name.
func namedRules(tx *sql.Tx, doc *designdoc.Document) ([]int64, error) {
	ids := []int64{}
	for _, sec := range doc.Sections {
		ref := namedRef(sec)
		if sec.Anchor == "" || ref == "" {
			continue
		}
		id, err := ruleByRefString(tx, ref)
		if err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// namedRulesIn is namedRules for text not checked yet, so that its rules can be
// locked first. It names none where the write itself refuses the text.
func namedRulesIn(tx *sql.Tx, body string) ([]int64, error) {
	doc, err := designdoc.Parse([]byte(body))
	if err != nil {
		return nil, nil
	}
	ids, err := namedRules(tx, doc)
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrInvalidInput) {
		return nil, nil
	}
	return ids, err
}

// namedRule is the rule a rule= heading names: the prior arrangement's row
// when the spec already arranges it, else the rule at the version a newly
// arranged rule shows (ArrangeRule).
func namedRule(tx *sql.Tx, prior []ruleRow, ref string) (*ruleRow, error) {
	id, err := ruleByRefString(tx, ref)
	if err != nil {
		return nil, err
	}
	for i := range prior {
		if prior[i].id == id {
			return &prior[i], nil
		}
	}
	c := &ruleRow{id: id}
	if err := tx.QueryRow(
		`SELECT v.version, v.heading, v.body FROM rules r
		   JOIN rule_versions v ON v.rule_id = r.id
		    AND v.version = CASE WHEN r.status = 'draft' AND r.version > 1 THEN r.version - 1 ELSE r.version END
		  WHERE r.id = $1`, id).Scan(&c.version, &c.heading, &c.body); err != nil {
		return nil, fmt.Errorf("read rule %s: %w", ref, err)
	}
	return c, nil
}

// refuseWithdrawnRule refuses a rule= heading that would arrange or edit a
// withdrawn rule, which would undo its supersession. The error names the
// rule's successors so the author can point at one instead. A spec that
// already arranges it may keep it there unchanged.
func refuseWithdrawnRule(tx *sql.Tx, id int64, ref string) error {
	var status string
	if err := tx.QueryRow(`SELECT status FROM rules WHERE id = $1`, id).Scan(&status); err != nil {
		return fmt.Errorf("read rule %s: %w", ref, err)
	}
	if status != "withdrawn" && status != "superseded" {
		return nil
	}
	var succ string
	if err := tx.QueryRow(
		`SELECT coalesce(string_agg(`+ruleRefSQL("p", "r")+`, ', ' ORDER BY r.id), '')
		   FROM rule_edges e JOIN rules r ON r.id = e.from_rule JOIN projects p ON p.id = r.project_id
		  WHERE e.to_rule = $1 AND e.type = 'supersedes'`, id).Scan(&succ); err != nil {
		return fmt.Errorf("successors of rule %s: %w", ref, err)
	}
	if succ == "" {
		return fmt.Errorf("%s is %s and has no successor: %w", ref, status, ErrInvalidInput)
	}
	return fmt.Errorf("%s is %s; name a successor instead: %s: %w", ref, status, succ, ErrInvalidInput)
}

// isSpecHeading reports whether section i is a spec heading (WL-REQ-1295):
// anchored, no text of its own, and followed directly by a deeper
// anchored heading. syncRules writes one as a heading row only when no prior
// rule matched it, so a heading-only rule written before spec headings
// existed stays arranged until the WL-REQ-1301 migration converts it.
func isSpecHeading(secs []*designdoc.Section, i int) bool {
	return i+1 < len(secs) && strings.TrimSpace(secs[i].Body) == "" &&
		secs[i+1].Anchor != "" && secs[i+1].Level > secs[i].Level
}

// arrangedRules reads a document's arrangement from table (doc_entries, the
// current one, or doc_revision_rules, its candidate's) with each rule's
// arranged version text and anchor, in position order. Spec headings carry
// no rule and are left out.
func arrangedRules(tx *sql.Tx, table string, docID int64) ([]ruleRow, error) {
	text := `cv.heading, cv.body, false`
	if table == "doc_revision_rules" {
		text = `coalesce(dc.copied_heading, cv.heading), coalesce(dc.copied_body, cv.body), dc.copied_body IS NOT NULL`
	}
	rows, err := tx.Query(
		`SELECT dc.rule_id, dc.rule_version, `+text+`, coalesce(dc.anchor, ''), dc.depth
		   FROM `+table+` dc
		   JOIN rule_versions cv ON cv.rule_id = dc.rule_id AND cv.version = dc.rule_version
		  WHERE dc.doc_id = $1
		  ORDER BY dc.position`, docID)
	if err != nil {
		return nil, fmt.Errorf("read arrangement of doc %d: %w", docID, err)
	}
	defer rows.Close()
	var out []ruleRow
	for rows.Next() {
		var c ruleRow
		if err := rows.Scan(&c.id, &c.version, &c.heading, &c.body, &c.copied, &c.anchor, &c.depth); err != nil {
			return nil, fmt.Errorf("scan arrangement of doc %d: %w", docID, err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ruleSeqKind is the rule's row key in project_entity_seq — the counter
// behind its number, shared by every kind (WL-REQ-165).
const ruleSeqKind = refkind.RULE

// insertRule mints a rule at version 1 with the project's next RULE number.
// The upsert is the same counter CreateDoc uses for document numbers, held
// under the row lock for the rest of the transaction.
func insertRule(tx *sql.Tx, project, heading, body string, eventID int64) (int64, int, error) {
	var number int64
	if err := tx.QueryRow(
		`INSERT INTO project_entity_seq (project_id, kind, next) VALUES ($1, $2, 2)
		 ON CONFLICT (project_id, kind) DO UPDATE SET next = project_entity_seq.next + 1
		 RETURNING next - 1`, project, ruleSeqKind).Scan(&number); err != nil {
		return 0, 0, fmt.Errorf("allocate rule number in %s: %w", project, err)
	}
	var id int64
	if err := tx.QueryRow(
		`INSERT INTO rules (project_id, number) VALUES ($1, $2) RETURNING id`,
		project, number).Scan(&id); err != nil {
		return 0, 0, fmt.Errorf("insert rule %s RULE %d: %w", project, number, err)
	}
	if _, err := tx.Exec(
		`INSERT INTO rule_versions (rule_id, version, heading, body) VALUES ($1, 1, $2, $3)`,
		id, heading, body); err != nil {
		return 0, 0, fmt.Errorf("insert rule %d v1: %w", id, err)
	}
	return id, 1, addRuleAuthor(tx, id, 1, eventID)
}

// addRuleAuthor adds the actor of event eventID to the authors of a rule's
// draft version (WL-REQ-1924). It runs with every write to a draft's text. An
// event that names no actor adds nobody.
func addRuleAuthor(tx *sql.Tx, id int64, version int, eventID int64) error {
	if _, err := tx.Exec(
		`UPDATE rule_versions v SET authors = v.authors || (e.payload->>'actor')
		   FROM events e
		  WHERE v.rule_id = $1 AND v.version = $2 AND e.id = $3
		    AND e.payload->>'actor' <> '' AND e.payload->>'actor' <> ALL (v.authors)`,
		id, version, eventID); err != nil {
		return fmt.Errorf("add author of rule %d v%d: %w", id, version, err)
	}
	return nil
}

// reviseRule records changed text on a rule (S10, S35). While the
// rule's newest version is a draft, the text is rewritten in place: an
// autosaving editor may write hundreds of times before anything is accepted,
// and those intermediate states have no reader. Once the newest version is
// accepted it is locked, and the change becomes the next version, itself a
// draft until the arranging document is accepted.
func reviseRule(tx *sql.Tx, id int64, heading, body string, eventID int64) (int64, int, error) {
	var status, old string
	var version int
	if err := tx.QueryRow(
		`SELECT r.status, r.version, v.body FROM rules r JOIN rule_versions v ON v.rule_id = r.id AND v.version = r.version
		  WHERE r.id = $1`, id).Scan(&status, &version, &old); err != nil {
		return 0, 0, fmt.Errorf("read rule %d: %w", id, err)
	}
	if status == "draft" {
		if _, err := tx.Exec(
			`UPDATE rule_versions SET heading = $3, body = $4 WHERE rule_id = $1 AND version = $2`,
			id, version, heading, body); err != nil {
			return 0, 0, fmt.Errorf("rewrite rule %d v%d: %w", id, version, err)
		}
		if err := addRuleAuthor(tx, id, version, eventID); err != nil {
			return 0, 0, err
		}
		if err := relocateRuleThreads(tx, id, version, version, old, body, eventID); err != nil {
			return 0, 0, err
		}
		if _, err := tx.Exec(`UPDATE rules SET updated_at = now() WHERE id = $1`, id); err != nil {
			return 0, 0, fmt.Errorf("touch rule %d: %w", id, err)
		}
		return id, version, logRuleChange(tx, id, eventID,
			map[string]string{"field": "rule_text", "rule": ruleRefOf(tx, id), "new": strconv.Itoa(version)})
	}
	version, err := bumpRuleVersion(tx, id, heading, body, "edit", eventID)
	if err != nil {
		return 0, 0, err
	}
	return id, version, addRuleAuthor(tx, id, version, eventID)
}

// publishDocSections marks a document's sections published and its arranged
// rules accepted. Accepting a document accepts every draft rule it
// arranges and writes nothing else (S11). Each accepted rule is logged under
// eventID on its arranging documents. It returns acceptDocRules' result.
func publishDocSections(tx *sql.Tx, docID, eventID int64) ([]int64, map[int64]int, error) {
	if _, err := tx.Exec(`UPDATE doc_sections SET published = true WHERE doc_id = $1`, docID); err != nil {
		return nil, nil, fmt.Errorf("publish sections of doc %d: %w", docID, err)
	}
	ids, bumped, err := acceptDocRules(tx, docID)
	if err != nil {
		return nil, nil, err
	}
	for _, id := range ids {
		if err := logRuleChange(tx, id, eventID, map[string]string{"field": "rule_status", "rule": ruleRefOf(tx, id), "old": "draft", "new": "accepted"}); err != nil {
			return nil, nil, err
		}
	}
	return ids, bumped, nil
}

// lockDocsThenRules locks what a write of rules ruleIDs, or of document docID (0
// for none) and its rules, goes on to write: the documents in id order, then the
// rules in id order. The documents are docID, the specs that arrange one of the
// rules, which move when it is accepted (WL-REQ-1298), and the accepted plans
// that cover one, which become stale (WL-REQ-170).
//
// A transaction that writes rules and documents calls it before it locks either,
// so that two of them wait for each other in one order and do not deadlock. Only
// a spec that starts to arrange one of the rules after this read is locked late.
func lockDocsThenRules(tx *sql.Tx, docID int64, ruleIDs ...int64) error {
	if _, err := tx.Exec(
		`WITH held(id) AS (`+docAndNamedRulesSQL+`)
		 SELECT d.id FROM docs d
		  WHERE d.id = $1
		     OR (d.deleted_at IS NULL AND d.kind <> 'plan'
		         AND d.id IN (SELECT dr.doc_id FROM doc_rules dr JOIN held ON held.id = dr.rule_id))
		     OR (d.deleted_at IS NULL AND d.status = 'accepted'
		         AND d.id IN (SELECT c.plan_id FROM covered_rules c JOIN held ON held.id = c.rule_id))
		  ORDER BY d.id FOR UPDATE OF d`, docID, ruleIDs); err != nil {
		return fmt.Errorf("lock the documents of rules %v and doc %d: %w", ruleIDs, docID, err)
	}
	return lockRules(tx, docID, ruleIDs...)
}

// lockRules locks rules ruleIDs and those of document docID in id order. A write
// that holds docID and touches no other document needs only this. The lock is NO
// KEY UPDATE for the reason resolveSupersede gives.
func lockRules(tx *sql.Tx, docID int64, ruleIDs ...int64) error {
	if _, err := tx.Exec(
		`SELECT id FROM rules WHERE id IN (`+docAndNamedRulesSQL+`) ORDER BY id FOR NO KEY UPDATE`,
		docID, ruleIDs); err != nil {
		return fmt.Errorf("lock rules %v and those of doc %d: %w", ruleIDs, docID, err)
	}
	return nil
}

// docAndNamedRulesSQL is the ids of rules $2 and of those document $1 arranges,
// in its text or in its open revision.
const docAndNamedRulesSQL = `SELECT unnest($2::bigint[])
	UNION SELECT rule_id FROM doc_rules WHERE doc_id = $1 AND rule_id IS NOT NULL
	UNION SELECT rule_id FROM doc_revision_rules WHERE doc_id = $1 AND rule_id IS NOT NULL`

// acceptDocRules accepts every draft rule a document's current
// arrangement holds (S11). Called both when a document is accepted and when
// ensureRules backfills the arrangement of a document that was already
// accepted before the rule tables existed. A plan contains no rules
// (WL-REQ-165); the d.kind <> 'plan' guard keeps accepting a plan from
// ever flipping a rule.
//
// The document, and every other spec arranging a rule this accepts, moves to
// the accepted version, another accepted one through a version bump
// (WL-REQ-1298). It returns the rules it accepted and the specs it bumped, with
// their new versions.
func acceptDocRules(tx *sql.Tx, docID int64) ([]int64, map[int64]int, error) {
	rows, err := tx.Query(
		`UPDATE rules SET status = 'accepted', updated_at = now()
		  WHERE status = 'draft'
		    AND id IN (
		      SELECT dc.rule_id FROM doc_rules dc JOIN docs d ON d.id = dc.doc_id
		       WHERE dc.doc_id = $1 AND d.kind <> 'plan')
		 RETURNING id`, docID)
	if err != nil {
		return nil, nil, fmt.Errorf("accept rules of doc %d: %w", docID, err)
	}
	ids, err := scanColumn[int64](rows, fmt.Sprintf("accept rules of doc %d", docID))
	if err != nil || len(ids) == 0 {
		return nil, nil, err
	}
	if err := markRulesAccepted(tx, ids); err != nil {
		return nil, nil, err
	}
	bumped, err := moveSpecsToAcceptedRules(tx, ids, docID, "edit")
	return ids, bumped, err
}

// markRulesAccepted records that the newest version of each accepted rule was
// accepted (WL-REQ-1909). It runs with every write that turns a rule's status
// accepted, and before one that ends it (versionAcceptedSQL says why).
func markRulesAccepted(tx *sql.Tx, ids []int64) error {
	if _, err := tx.Exec(
		`UPDATE rule_versions v SET accepted = true FROM rules r
		  WHERE r.id = ANY($1) AND r.status = 'accepted' AND v.rule_id = r.id AND v.version = r.version`, ids); err != nil {
		return fmt.Errorf("mark versions of rules %v accepted: %w", ids, err)
	}
	return nil
}

// LastAcceptedRuleVersion is the number of rule id's newest accepted version,
// 0 when none was (WL-REQ-1909).
func (s *Store) LastAcceptedRuleVersion(ctx context.Context, id int64) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT coalesce(max(`+acceptedVersionSQL+`), 0) FROM rules r WHERE r.id = $1`, id).Scan(&n); err != nil {
		return 0, fmt.Errorf("last accepted version of rule %d: %w", id, err)
	}
	return n, nil
}

// GetRule reads one rule by its project key and number, with the current
// version's text and every document whose arrangement holds it.
func (s *Store) GetRule(ctx context.Context, projectKey string, number int64) (*model.Rule, error) {
	c := &model.Rule{}
	var owner sql.NullString
	var tagsRaw string
	err := s.db.QueryRowContext(ctx,
		`SELECT c.id, c.project_id, p.key, c.number, c.kind, c.status, c.version, cv.change,
		        cv.heading, cv.body, coalesce(c.concept_iri, ''), c.owner, c.tags, c.created_at, c.updated_at
		   FROM rules c
		   JOIN projects p ON p.id = c.project_id
		   JOIN rule_versions cv ON cv.rule_id = c.id AND cv.version = c.version
		  WHERE p.key = $1 AND c.number = $2`, projectKey, number,
	).Scan(&c.ID, &c.Project, &c.ProjectKey, &c.Number, &c.Kind, &c.Status, &c.Version, &c.Change,
		&c.Heading, &c.Body, &c.ConceptIRI, &owner, &tagsRaw, &c.CreatedAt, &c.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		if to, ok := s.renamedTo(ctx, "rule", designdoc.FormatRuleRef(projectKey, number, "")); ok {
			if rr, ok := designdoc.ParseRuleRef(to); ok {
				return s.GetRule(ctx, rr.Key, rr.Number)
			}
		}
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read rule %s: %w", designdoc.FormatRuleRef(projectKey, number, ""), err)
	}
	c.Owner = owner.String
	tags, err := scanTextArray(tagsRaw)
	if err != nil {
		return nil, fmt.Errorf("scan tags of rule %d: %w", c.ID, err)
	}
	c.Tags = nonNil(tags)
	c.Ref = designdoc.FormatRuleRef(c.ProjectKey, c.Number, c.Kind)

	arr, err := s.ruleArrangements(ctx, []int64{c.ID})
	if err != nil {
		return nil, err
	}
	c.ArrangedIn = nonNil(arr[c.ID])

	prows, err := s.db.QueryContext(ctx,
		`SELECT DISTINCT d.id, coalesce(`+docRefSQL("p", "d")+`, d.slug), d.status
		   FROM covered_rules c
		   JOIN docs d ON d.id = c.plan_id AND d.deleted_at IS NULL
		   JOIN projects p ON p.id = d.project_id
		  WHERE c.rule_id = $1
		  ORDER BY d.id`, c.ID)
	if err != nil {
		return nil, fmt.Errorf("read plans covering rule %d: %w", c.ID, err)
	}
	cov, err := collectRows(prows, "plans covering rule", func(r rowScanner) (model.RulePlan, error) {
		var rp model.RulePlan
		err := r.Scan(&rp.Doc, &rp.DocRef, &rp.Status)
		return rp, err
	})
	if err != nil {
		return nil, err
	}
	c.CoveredBy = nonNil(cov)

	c.GovernedTasks = []model.RuleTask{}
	trows, err := s.db.QueryContext(ctx,
		`SELECT t.id, t.title, t.state, g.source, g.rule_version
		   FROM task_governed_by g JOIN tasks t ON t.id = g.task_id
		  WHERE g.rule_id = $1
		  ORDER BY g.created_at DESC, t.id`, c.ID)
	if err != nil {
		return nil, fmt.Errorf("read governed tasks of rule %d: %w", c.ID, err)
	}
	defer trows.Close()
	for trows.Next() {
		var gt model.RuleTask
		if err := trows.Scan(&gt.ID, &gt.Title, &gt.State, &gt.Source, &gt.RuleVersion); err != nil {
			return nil, fmt.Errorf("scan governed task of rule %d: %w", c.ID, err)
		}
		c.GovernedTasks = append(c.GovernedTasks, gt)
	}
	if err := trows.Err(); err != nil {
		return nil, err
	}
	erows, err := s.db.QueryContext(ctx, ruleEdgesSQL, c.ID)
	if err != nil {
		return nil, fmt.Errorf("read edges of rule %d: %w", c.ID, err)
	}
	defer erows.Close()
	if c.Edges, err = scanRuleEdges(erows); err != nil {
		return nil, err
	}
	return c, nil
}

// RuleFilter narrows ListRules. Zero-valued fields do not filter.
type RuleFilter struct {
	Project string
	// Doc narrows to the rules in this document's current arrangement,
	// returned in arrangement order.
	Doc    int64
	Status string
	// HideTerminal hides withdrawn and superseded rules (WL-REQ-1639). It is
	// ignored when Status names one.
	HideTerminal bool
}

// ListRules reads rules with their current heading, owner, tags and every
// arrangement holding them. Body, governed tasks and edges are left empty, as
// a document list leaves its bodies: GetRule reads those. Without a Doc
// filter the order is by project key and number.
func (s *Store) ListRules(ctx context.Context, f RuleFilter) ([]model.Rule, error) {
	if f.Status != "" && !ruleStatuses[f.Status] {
		return nil, fmt.Errorf("rule status %q: must be draft, accepted, superseded or withdrawn: %w", f.Status, ErrInvalidInput)
	}
	q := `SELECT c.id, c.project_id, p.key, c.number, c.kind, c.status, c.version,
	             cv.heading, coalesce(c.concept_iri, ''), c.owner, c.tags, c.created_at, c.updated_at
	        FROM rules c
	        JOIN projects p ON p.id = c.project_id
	        JOIN rule_versions cv ON cv.rule_id = c.id AND cv.version = c.version`
	args := []any{f.Project, f.Status}
	order := ` ORDER BY p.key, c.number`
	if f.Doc != 0 {
		q += ` JOIN doc_rules dc ON dc.rule_id = c.id AND dc.doc_id = $3`
		args = append(args, f.Doc)
		order = ` ORDER BY dc.position`
	}
	q += ` WHERE ($1 = '' OR c.project_id = $1) AND ($2 = '' OR c.status = $2)`
	if f.HideTerminal && f.Status == "" {
		q += ` AND c.status NOT IN ('withdrawn', 'superseded')`
	}
	q += order
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("list rules: %w", err)
	}
	defer rows.Close()
	out := []model.Rule{}
	var ids []int64
	for rows.Next() {
		var c model.Rule
		var owner sql.NullString
		var tagsRaw string
		if err := rows.Scan(&c.ID, &c.Project, &c.ProjectKey, &c.Number, &c.Kind, &c.Status, &c.Version,
			&c.Heading, &c.ConceptIRI, &owner, &tagsRaw, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan rule: %w", err)
		}
		tags, err := scanTextArray(tagsRaw)
		if err != nil {
			return nil, fmt.Errorf("scan tags of rule %d: %w", c.ID, err)
		}
		c.Owner, c.Tags = owner.String, nonNil(tags)
		c.Ref = designdoc.FormatRuleRef(c.ProjectKey, c.Number, c.Kind)
		c.GovernedTasks, c.Edges, c.CoveredBy = []model.RuleTask{}, []model.RuleEdge{}, []model.RulePlan{}
		out = append(out, c)
		ids = append(ids, c.ID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list rules: %w", err)
	}
	arr, err := s.ruleArrangements(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].ArrangedIn = nonNil(arr[out[i].ID])
	}
	return out, nil
}

// ruleArrangements reads every current arrangement of the given rules,
// keyed by rule id, each rule's placements ordered by document and position.
func (s *Store) ruleArrangements(ctx context.Context, ids []int64) (map[int64][]model.RuleArrangement, error) {
	out := map[int64][]model.RuleArrangement{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT dc.rule_id, dc.doc_id, p.key, d.kind, d.number, coalesce(dc.anchor, ''), dc.position, dc.depth, dc.rule_version
		   FROM doc_entries dc
		   JOIN docs d ON d.id = dc.doc_id
		   JOIN projects p ON p.id = d.project_id
		  WHERE dc.rule_id = ANY($1)
		  ORDER BY dc.rule_id, dc.doc_id, dc.position`, ids)
	if err != nil {
		return nil, fmt.Errorf("read rule arrangements: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var a model.RuleArrangement
		var ruleID int64
		var key, kind string
		var docNumber sql.NullInt64
		if err := rows.Scan(&ruleID, &a.Doc, &key, &kind, &docNumber, &a.Anchor, &a.Position, &a.Depth, &a.RuleVersion); err != nil {
			return nil, fmt.Errorf("scan rule arrangement: %w", err)
		}
		a.DocRef = fmt.Sprintf("%s-%s-%d", key, strings.ToUpper(kind), docNumber.Int64)
		out[ruleID] = append(out[ruleID], a)
	}
	return out, rows.Err()
}

// ListRuleVersions is a rule's version history, newest first.
func (s *Store) ListRuleVersions(ctx context.Context, projectKey string, number int64) ([]model.RuleVersion, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT v.version, v.heading, v.created_at, `+versionAcceptedSQL+`, v.accepted_unrecorded, v.authors
		   FROM rule_versions v
		   JOIN rules r ON r.id = v.rule_id
		   JOIN projects p ON p.id = r.project_id
		  WHERE p.key = $1 AND r.number = $2
		  ORDER BY v.version DESC`, projectKey, number)
	if err != nil {
		return nil, fmt.Errorf("list versions of rule %s: %w", designdoc.FormatRuleRef(projectKey, number, ""), err)
	}
	defer rows.Close()
	out := []model.RuleVersion{}
	for rows.Next() {
		var v model.RuleVersion
		var authors string
		if err := rows.Scan(&v.Version, &v.Heading, &v.CreatedAt, &v.Accepted, &v.AcceptedUnrecorded, &authors); err != nil {
			return nil, fmt.Errorf("scan version of rule %s: %w", designdoc.FormatRuleRef(projectKey, number, ""), err)
		}
		if v.Authors, err = scanTextArray(authors); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("rule %s: %w", designdoc.FormatRuleRef(projectKey, number, ""), ErrNotFound)
	}
	return out, nil
}

// GetRuleVersion reads a rule as it stood at one version: the detail
// with Version, Heading and Body taken from that version's row. ArrangedIn
// and GovernedTasks are the current ones. For a superseded version the
// outgoing edges are the ones snapshotted at that version
// (rule_edge_versions); inbound edges are the current ones, since they are
// owned by the other rule.
func (s *Store) GetRuleVersion(ctx context.Context, projectKey string, number int64, version int) (*model.RuleVersionDetail, error) {
	rule, err := s.GetRule(ctx, projectKey, number)
	if err != nil {
		return nil, err
	}
	c := &model.RuleVersionDetail{Rule: *rule}
	err = s.db.QueryRowContext(ctx,
		`SELECT v.heading, v.body, v.change, `+versionAcceptedSQL+`, v.accepted_unrecorded
		   FROM rule_versions v JOIN rules r ON r.id = v.rule_id WHERE r.id = $1 AND v.version = $2`,
		c.ID, version).Scan(&c.Heading, &c.Body, &c.Change, &c.Accepted, &c.AcceptedUnrecorded)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("rule %s v%d: %w", c.Ref, version, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("read rule %s v%d: %w", c.Ref, version, err)
	}
	if version != c.Version {
		inbound := slices.DeleteFunc(c.Edges, func(e model.RuleEdge) bool { return e.From == c.Ref })
		rows, err := s.db.QueryContext(ctx, ruleEdgeSnapshotSQL, c.ID, version)
		if err != nil {
			return nil, fmt.Errorf("read edges of rule %s v%d: %w", c.Ref, version, err)
		}
		defer rows.Close()
		out, err := scanRuleEdges(rows)
		if err != nil {
			return nil, err
		}
		c.Edges = append(out, inbound...)
	}
	c.Version = version
	return c, nil
}

// EditRule writes a rule's heading and body as its next draft version
// (WL-REQ-1298): it rewrites the newest version in place while that is a
// draft, else adds the next version as a draft. It writes only rule_versions,
// whichever specs arrange the rule, none or several; each spec keeps showing
// the version its arrangement holds until the draft is accepted. A withdrawn
// or superseded rule is ErrBadTransition. One rule.edited event records it.
func (s *Store) EditRule(ctx context.Context, projectKey string, number int64, in model.EditRuleInput, actor string) (r *model.Rule, err error) {
	defer func() { s.metrics.ruleOp("edit", err) }()
	in.Heading = model.Markdown(strings.TrimSpace(string(in.Heading)))
	if in.Heading == "" {
		return nil, fmt.Errorf("rule heading is required: %w", ErrInvalidInput)
	}
	ref := designdoc.FormatRuleRef(projectKey, number, "")
	extID, err := randomExternalID()
	if err != nil {
		return nil, err
	}
	payload, err := EventPayload(map[string]any{"actor": actor, "rule": ref, "heading": in.Heading})
	if err != nil {
		return nil, err
	}
	_, _, err = s.RecordEvent(ctx, "cli", extID, "rule.edited", payload, func(tx *sql.Tx, eventID int64) error {
		id, err := RuleIDByRef(tx, projectKey, number)
		if err != nil {
			return err
		}
		var status, project string
		if err := tx.QueryRow(`SELECT status, project_id FROM rules WHERE id = $1 FOR NO KEY UPDATE`, id).Scan(&status, &project); err != nil {
			return fmt.Errorf("read rule %s: %w", ref, err)
		}
		if status != "draft" && status != "accepted" {
			return fmt.Errorf("rule %s is %s; only a live rule is edited: %w", ref, status, ErrBadTransition)
		}
		if err := CheckBodySave(tx, "rule", fmt.Sprint(id), in.LockSession, in.IfBodySHA256); err != nil {
			return err
		}
		body := sectionBody(normalizeBody("rule", string(in.Body)), true)
		var heading, current string
		if err := tx.QueryRow(
			`SELECT v.heading, v.body FROM rule_versions v JOIN rules r ON r.id = v.rule_id AND r.version = v.version
			  WHERE r.id = $1`, id).Scan(&heading, &current); err != nil {
			return fmt.Errorf("read rule %s text: %w", ref, err)
		}
		if heading == string(in.Heading) && sameRuleBody(current, body) {
			return nil
		}
		_, version, err := reviseRule(tx, id, string(in.Heading), body, eventID)
		if err != nil {
			return err
		}
		return deriveRuleText(tx, project, id, version, heading, current, string(in.Heading), body, eventID)
	})
	if err != nil {
		return nil, err
	}
	return s.GetRule(ctx, projectKey, number)
}

// sectionBody normalises a submitted rule body to the shape designdoc.Parse
// would have produced for it, so re-parsing the regenerated document yields
// the sections and anchors it had before. Document.Bytes writes the heading
// line and the body with nothing between them, so a body that does not start
// on a fresh line after the heading, or does not end in one, swallows the
// next heading and orphans that rule. A parsed body carries a blank line
// before the next heading; the last section's runs to EOF and ends in a
// single newline, so a trailing blank line is added only when a heading
// follows.
func sectionBody(body string, last bool) string {
	body = "\n" + strings.Trim(body, "\r\n") + "\n"
	if !last {
		body += "\n"
	}
	return body
}

// textArrayMap decodes a text[] column's raw Postgres array literal (e.g.
// "{storage,search}") into a []string. pgx's stdlib database/sql driver
// hands back that literal as a plain string rather than converting it, so
// reading a native array column needs this one explicit decode step; no
// existing helper in the package does it, because every other []string
// column here (project focus, actor groups) is stored as jsonb instead.
var textArrayMap = pgtype.NewMap()

// scanTextArray decodes raw as read from a text[] column. An empty literal
// yields nil; rules.tags is NOT NULL so "" cannot occur.
func scanTextArray(raw string) ([]string, error) {
	if raw == "" {
		return nil, nil
	}
	var out []string
	if err := textArrayMap.Scan(pgtype.TextArrayOID, pgtype.TextFormatCode, []byte(raw), &out); err != nil {
		return nil, fmt.Errorf("decode text[] literal %q: %w", raw, err)
	}
	return out, nil
}

// deref returns the pointer's value, or T's zero value for nil. SetRuleMeta
// pairs it with a boolean flag per field, so the zero value it returns for a
// nil field is never actually written: nullif on the empty string, or a
// false CASE branch, discards it.
func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

// SetRuleMeta sets a rule's owner, tags, kind and concept IRI (S15,
// WL-REQ-165, WL-REQ-1368). A nil field is left alone. Only a definition carries
// a concept IRI: a rule that stops being one loses it, and naming one on
// any other kind is refused. Dates never live on a rule; they reach it
// through its tasks. The change is logged under eventID on the rule's
// arranging documents.
func SetRuleMeta(tx *sql.Tx, ruleID int64, in model.RuleMetaInput, eventID int64) error {
	if in.Owner == nil && in.Tags == nil && in.Kind == nil && in.Concept == nil {
		return fmt.Errorf("nothing to set: %w", ErrInvalidInput)
	}
	if c := deref(in.Concept); c != "" && !ns.IsConceptIRI(c) {
		return fmt.Errorf("concept %q is not a scheme or concept of ns/concept.ttl (%s<name>): %w", c, ns.ConceptNS, ErrInvalidInput)
	}
	if in.Kind != nil && !slices.Contains(ns.Schemes["RuleKind"], *in.Kind) {
		return fmt.Errorf("rule kind %q: must be one of %s: %w",
			*in.Kind, strings.Join(ns.Schemes["RuleKind"], ", "), ErrInvalidInput)
	}
	if in.Kind != nil && !designdoc.RuleKindCovered(*in.Kind) {
		plans, err := acceptedPlansCovering(tx, []int64{ruleID})
		if err != nil {
			return err
		}
		if len(plans) > 0 {
			return fmt.Errorf("%s is covered by an accepted plan and stays a requirement or catalogue (WL-REQ-1642): %w",
				ruleRefOf(tx, ruleID), ErrRuleCovered)
		}
	}
	var kind, project string
	err := tx.QueryRow(
		`UPDATE rules
		    SET owner = CASE WHEN $2::boolean THEN nullif($3, '') ELSE owner END,
		        tags  = CASE WHEN $4::boolean THEN $5::text[] ELSE tags END,
		        kind  = CASE WHEN $6::boolean THEN $7 ELSE kind END,
		        concept_iri = CASE WHEN (CASE WHEN $6::boolean THEN $7 ELSE kind END) <> 'definition' THEN NULL
		                           WHEN $8::boolean THEN nullif($9, '') ELSE concept_iri END,
		        updated_at = now()
		  WHERE id = $1
		  RETURNING kind, project_id`,
		ruleID, in.Owner != nil, deref(in.Owner), in.Tags != nil, deref(in.Tags), in.Kind != nil, deref(in.Kind),
		in.Concept != nil, deref(in.Concept)).Scan(&kind, &project)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("rule %d: %w", ruleID, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("set meta of rule %d: %w", ruleID, err)
	}
	if deref(in.Concept) != "" && kind != designdoc.RuleKindDefinition {
		return fmt.Errorf("%s is a %s; only a definition carries a concept IRI: %w", ruleRefOf(tx, ruleID), designdoc.RuleKindName(kind), ErrInvalidInput)
	}
	if in.Kind != nil {
		if err := checkTermSlug(tx, ruleID); err != nil {
			return err
		}
	}
	// The rule may have become a definition or stopped being one.
	if in.Kind != nil {
		if err := recomputeTermScope(tx, project, eventID); err != nil {
			return err
		}
	}
	return logRuleChange(tx, ruleID, eventID, map[string]string{"field": "rule_meta", "rule": ruleRefOf(tx, ruleID)})
}

// ruleRefSQL is designdoc.FormatRuleRef as a SQL expression over a projects
// alias p and a rules alias r, for queries that build the ref in the row.
func ruleRefSQL(p, r string) string {
	return p + `.key || CASE WHEN ` + r + `.kind IN ('` + designdoc.RuleKindRequirement + `', '` +
		designdoc.RuleKindCatalogue + `') THEN '-REQ-' WHEN ` + r + `.kind = '` + designdoc.RuleKindUserStory +
		`' THEN '-US-' ELSE '-RULE-' END || ` + r + `.number`
}

// ruleRefOf is a rule's printed ref by row id, for an error message; the
// bare id when the read fails.
func ruleRefOf(tx *sql.Tx, ruleID int64) string {
	var ref string
	if err := tx.QueryRow(`SELECT `+ruleRefSQL("p", "r")+`
		   FROM rules r JOIN projects p ON p.id = r.project_id WHERE r.id = $1`, ruleID).Scan(&ref); err != nil {
		return fmt.Sprintf("%d", ruleID)
	}
	return ref
}

// RuleIDByRef resolves a rule's project key and number to its row id
// inside a transaction, or ErrNotFound.
func RuleIDByRef(tx *sql.Tx, projectKey string, number int64) (int64, error) {
	var id int64
	err := tx.QueryRow(
		`SELECT c.id FROM rules c JOIN projects p ON p.id = c.project_id
		  WHERE p.key = $1 AND c.number = $2`, projectKey, number).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		if kind, to, ok, aerr := aliasTarget(tx, designdoc.FormatRuleRef(projectKey, number, "")); aerr != nil {
			return 0, aerr
		} else if ok && kind == "rule" {
			return strconv.ParseInt(to, 10, 64)
		}
		return 0, fmt.Errorf("rule %s: %w", designdoc.FormatRuleRef(projectKey, number, ""), ErrNotFound)
	}
	if err != nil {
		return 0, fmt.Errorf("resolve rule %s: %w", designdoc.FormatRuleRef(projectKey, number, ""), err)
	}
	return id, nil
}

// ruleStatuses mirrors the rules.status CHECK in migration 0082.
var ruleStatuses = map[string]bool{"draft": true, "accepted": true, "superseded": true, "withdrawn": true}

// SetRuleStatus is the one writer of a rule's status outside document
// acceptance (increment 3 R7). Withdrawing a rule marks every accepted plan
// covering it stale (S23, WL-REQ-170): the plan undertook text that no
// longer holds. Increment 4's split and merge lineage is the caller that
// withdraws. The rule row lock is NO KEY UPDATE so it does not wait on a
// concurrent Govern's FK KEY SHARE (see resolveSupersede).
func SetRuleStatus(tx *sql.Tx, now time.Time, ruleID int64, status string, eventID int64) error {
	if !ruleStatuses[status] {
		return fmt.Errorf("rule status %q: %w", status, ErrInvalidInput)
	}
	var old, key, kind, project string
	var number int64
	err := tx.QueryRow(
		`SELECT c.status, p.key, c.number, c.kind, c.project_id FROM rules c JOIN projects p ON p.id = c.project_id
		  WHERE c.id = $1 FOR NO KEY UPDATE OF c`, ruleID).Scan(&old, &key, &number, &kind, &project)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("rule %d: %w", ruleID, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("read rule %d: %w", ruleID, err)
	}
	if old == status {
		return nil
	}
	if err := markRulesAccepted(tx, []int64{ruleID}); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE rules SET status = $2, updated_at = $3 WHERE id = $1`, ruleID, status, now.UTC()); err != nil {
		return fmt.Errorf("set rule %d status: %w", ruleID, err)
	}
	if err := logRuleChange(tx, ruleID, eventID, map[string]string{"field": "rule_status", "rule": designdoc.FormatRuleRef(key, number, kind), "old": old, "new": status}); err != nil {
		return err
	}
	if kind == designdoc.RuleKindDefinition {
		if err := recomputeTermScope(tx, project, eventID); err != nil {
			return err
		}
	}
	if status != "withdrawn" {
		return nil
	}
	plans, err := acceptedPlansCovering(tx, []int64{ruleID})
	if err != nil {
		return err
	}
	ref := designdoc.FormatRuleRef(key, number, kind)
	_, err = MarkPlansStale(tx, now, plans, "rule_withdrawn", ref, nil, eventID)
	return err
}
