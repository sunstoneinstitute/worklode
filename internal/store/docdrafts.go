package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// docdrafts.go reads a spec with the drafts of its rules in place, and accepts
// those drafts in one act (WL-REQ-1924, WL-REQ-1925). A draft counts here when
// the spec arranges an older version of the rule: a draft the spec shows
// already is part of the spec's own text and accepted with it.

// hasNewerDraftSQL holds for an arrangement row x whose rule r has a draft the
// document does not show.
const hasNewerDraftSQL = `r.status = 'draft' AND r.version > x.rule_version`

// textsWithDrafts is spec id's stored body and what each of its entries shows
// with the newest draft of every rule in place: the text an accept of the spec
// puts into force (WL-REQ-1296).
func textsWithDrafts(ctx context.Context, tx *sql.Tx, id int64) (string, []arrangedText, error) {
	var body string
	if err := tx.QueryRowContext(ctx, `SELECT body FROM docs WHERE id = $1`, id).Scan(&body); errors.Is(err, sql.ErrNoRows) {
		return "", nil, fmt.Errorf("doc %d: %w", id, ErrNotFound)
	} else if err != nil {
		return "", nil, fmt.Errorf("read doc %d body: %w", id, err)
	}
	texts, err := arrangedTexts(ctx, tx, newestTextsSQL, "x.doc_id = $1", id)
	return body, texts[id], err
}

// newestTextsSQL is doc_rules with each rule at its newest draft.
const newestTextsSQL = `(SELECT x.doc_id, x.position, x.heading, x.rule_id, x.depth, x.slug,
	         CASE WHEN ` + hasNewerDraftSQL + ` THEN r.version ELSE x.rule_version END AS rule_version
	    FROM doc_rules x LEFT JOIN rules r ON r.id = x.rule_id)`

// AcceptTexts is what CheckDocSeen compares an accept of each of docs with, by
// document id: its version and the hash of the text the accept puts into force.
func (s *Store) AcceptTexts(ctx context.Context, docs []int64) (map[int64]model.AcceptDocInput, error) {
	out := make(map[int64]model.AcceptDocInput, len(docs))
	if len(docs) == 0 {
		return out, nil
	}
	err := s.snapshot(ctx, func(tx *sql.Tx) error {
		texts, err := arrangedTexts(ctx, tx, newestTextsSQL, "x.doc_id = ANY($1)", docs)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT id, version, body FROM docs WHERE id = ANY($1)`, docs)
		if err != nil {
			return fmt.Errorf("texts of docs %v: %w", docs, err)
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			var version int
			var body string
			if err := rows.Scan(&id, &version, &body); err != nil {
				return fmt.Errorf("scan text of a doc: %w", err)
			}
			if arranged, ok := texts[id]; ok { // a plan arranges nothing
				body = renderBody(body, arranged)
			}
			out[id] = model.AcceptDocInput{Version: version, SHA256: TextSHA256(body)}
		}
		return rows.Err()
	})
	return out, err
}

// DocDrafts is the rule drafts spec id arranges but does not show, in document
// order without Path and Mine, and the spec's text with them in place.
func (s *Store) DocDrafts(ctx context.Context, id int64) (drafts []model.DocDraft, text string, err error) {
	// One snapshot, so the drafts listed are the ones in the text.
	err = s.snapshot(ctx, func(tx *sql.Tx) error {
		drafts, text, err = readDocDrafts(ctx, tx, id)
		return err
	})
	return drafts, text, err
}

func readDocDrafts(ctx context.Context, tx *sql.Tx, id int64) ([]model.DocDraft, string, error) {
	body, texts, err := textsWithDrafts(ctx, tx, id)
	if err != nil {
		return nil, "", err
	}
	rows, err := tx.QueryContext(ctx,
		`SELECT r.id, v.authors, coalesce(`+ruleOwnerSQL+`, '')
		   FROM doc_rules x
		   JOIN rules r ON r.id = x.rule_id
		   JOIN rule_versions v ON v.rule_id = r.id AND v.version = r.version
		  WHERE x.doc_id = $1 AND `+hasNewerDraftSQL, id)
	if err != nil {
		return nil, "", fmt.Errorf("drafts of doc %d: %w", id, err)
	}
	type people struct {
		rule           int64
		authors, owner string
	}
	found, err := collectRows(rows, fmt.Sprintf("drafts of doc %d", id), func(r rowScanner) (people, error) {
		var p people
		return p, r.Scan(&p.rule, &p.authors, &p.owner)
	})
	if err != nil {
		return nil, "", err
	}
	byRule := map[int64]people{}
	for _, p := range found {
		byRule[p.rule] = p
	}
	var drafts []model.DocDraft
	derived := deriveTexts(texts)
	for i, t := range texts {
		p, ok := byRule[t.ruleID]
		if !ok {
			continue
		}
		d := model.DocDraft{
			Rule: t.ref, Anchor: derived[i].Anchor, Number: derived[i].Number,
			Heading: t.heading, Version: t.ruleVersion, SHA256: RuleTextSHA256(t.heading, t.body), Owner: p.owner,
		}
		if d.Authors, err = scanTextArray(p.authors); err != nil {
			return nil, "", err
		}
		drafts = append(drafts, d)
	}
	return drafts, renderBody(body, texts), nil
}

// DraftsChangedError refuses an AcceptDocRules because the newest text of Rules
// is not the draft the caller read.
type DraftsChangedError struct{ Rules []string }

func (e *DraftsChangedError) Error() string {
	return "nothing was accepted: " + strings.Join(e.Rules, ", ") + " changed since you read the draft"
}

// AcceptDocRules accepts rule drafts that spec id arranges, as one act of actor:
// all of them or none (WL-REQ-1925). Each passes the checks and gates of
// AcceptRule and records its own rule.accepted event, and every accepted spec
// that arranges one of the rules moves on by one version, however many of them
// it arranges. A draft that is no longer the one the caller names is a
// DraftsChangedError.
func (s *Store) AcceptDocRules(ctx context.Context, id int64, in []model.AcceptDocRule, actor string) (out *model.AcceptedDocRules, err error) {
	defer func() { s.metrics.ruleOp("accept_drafts", err) }()
	if len(in) == 0 {
		return nil, fmt.Errorf("name at least one rule to accept: %w", ErrInvalidInput)
	}
	now := s.Now()
	err = s.Tx(ctx, func(tx *sql.Tx) error {
		// Every project the events below are about, in one order and ahead of
		// the documents and rules, as every recorded act locks (projectclose.go).
		rules := make([]string, len(in))
		for i, a := range in {
			rules[i] = a.Rule
		}
		about, err := EventPayload(map[string]any{"doc": id, "rules": rules})
		if err != nil {
			return err
		}
		if err := s.refuseClosedAct(tx, "cli", "rule.accepted", about); err != nil {
			return err
		}
		drafts, err := lockDocDrafts(tx, id, in)
		if err != nil {
			return err
		}
		for _, rd := range drafts {
			if err := rd.acceptableBy(actor); err != nil {
				return err
			}
		}
		out = &model.AcceptedDocRules{}
		ids := make([]int64, len(drafts))
		events := make([]int64, len(drafts))
		for i, rd := range drafts {
			ids[i] = rd.id
			out.Rules = append(out.Rules, rd.ref)
			payload, err := EventPayload(map[string]any{"actor": actor, "rule": rd.ref, "substantive": in[i].Substantive})
			if err != nil {
				return err
			}
			extID, err := randomExternalID()
			if err != nil {
				return err
			}
			if err := tx.QueryRow(
				`INSERT INTO events (source, external_id, type, payload, received_at)
				 VALUES ('cli', $1, 'rule.accepted', $2, $3) RETURNING id`, extID, payload, now.UTC()).Scan(&events[i]); err != nil {
				return fmt.Errorf("record accept of rule %s: %w", rd.ref, err)
			}
			if err := acceptRuleDraft(tx, rd, events[i]); err != nil {
				return err
			}
		}
		// Once for all of them: a spec arranging several moves on by one version.
		bumped, err := moveSpecsToAcceptedRules(tx, ids, 0, "edit")
		if err != nil {
			return err
		}
		for i, rd := range drafts {
			specs, err := specsArranging(tx, rd.id, rd.ref, bumped)
			if err != nil {
				return err
			}
			if err := gateRuleVersion(tx, now, rd.review(actor, specs), in[i].Substantive, events[i]); err != nil {
				return err
			}
		}
		out.Specs, err = docVersionRefs(tx, bumped)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// lockDocDrafts locks the rules in names, which spec id must arrange, and
// returns each at its newest version in the order of in.
func lockDocDrafts(tx *sql.Tx, id int64, in []model.AcceptDocRule) ([]ruleDraft, error) {
	var ref, kind, status string
	err := tx.QueryRow(`SELECT coalesce(`+docRefSQL("p", "d")+`, d.slug), d.kind, d.status FROM docs d JOIN projects p ON p.id = d.project_id
	                     WHERE d.id = $1 AND d.deleted_at IS NULL`, id).Scan(&ref, &kind, &status)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil, fmt.Errorf("doc %d: %w", id, ErrNotFound)
	case err != nil:
		return nil, fmt.Errorf("read doc %d: %w", id, err)
	case kind != "spec":
		return nil, fmt.Errorf("%s is a %s and arranges no rules: %w", ref, kind, ErrInvalidInput)
	case status != "draft" && status != "accepted":
		// Nothing would move it to the accepted text (moveSpecsToAcceptedRules)
		return nil, fmt.Errorf("%s is %s; accept its rules' drafts on their own pages: %w", ref, status, ErrBadTransition)
	}
	ids := make([]int64, len(in))
	for i, a := range in {
		rr, ok := designdoc.ParseRuleRef(a.Rule)
		if !ok {
			return nil, fmt.Errorf("%q must look like WL-REQ-12: %w", a.Rule, ErrInvalidInput)
		}
		if ids[i], err = RuleIDByRef(tx, rr.Key, rr.Number); err != nil {
			return nil, err
		}
		if slices.Contains(ids[:i], ids[i]) {
			return nil, fmt.Errorf("%s is named twice: %w", a.Rule, ErrInvalidInput)
		}
	}
	rows, err := tx.Query(`SELECT DISTINCT rule_id FROM doc_rules WHERE doc_id = $1 AND rule_id IS NOT NULL`, id)
	if err != nil {
		return nil, fmt.Errorf("rules of %s: %w", ref, err)
	}
	arranged, err := scanColumn[int64](rows, "rules of "+ref)
	if err != nil {
		return nil, err
	}
	if err := lockDocsThenRules(tx, 0, ids...); err != nil {
		return nil, err
	}
	out := make([]ruleDraft, len(in))
	var changed []string
	for i, a := range in {
		rd, err := readRuleDraft(tx, ids[i])
		if err != nil {
			return nil, err
		}
		if !slices.Contains(arranged, rd.id) {
			return nil, fmt.Errorf("%s does not arrange %s: %w", ref, rd.ref, ErrInvalidInput)
		}
		if rd.status != "draft" || rd.version != a.Version || !sameSHA(a.SHA256, rd.text()) {
			changed = append(changed, rd.ref)
		}
		out[i] = rd
	}
	if len(changed) > 0 {
		return nil, &DraftsChangedError{Rules: changed}
	}
	return out, nil
}

// docVersionRefs names the documents of versions, a version by document id.
func docVersionRefs(tx *sql.Tx, versions map[int64]int) ([]model.DocVersionRef, error) {
	ids := make([]int64, 0, len(versions))
	for id := range versions {
		ids = append(ids, id)
	}
	rows, err := tx.Query(`SELECT coalesce(`+docRefSQL("p", "d")+`, d.slug), d.version FROM docs d JOIN projects p ON p.id = d.project_id
	                        WHERE d.id = ANY($1) ORDER BY d.id`, ids)
	if err != nil {
		return nil, fmt.Errorf("name the specs %v: %w", ids, err)
	}
	return collectRows(rows, "name the bumped specs", func(r rowScanner) (model.DocVersionRef, error) {
		var v model.DocVersionRef
		return v, r.Scan(&v.Ref, &v.Version)
	})
}
