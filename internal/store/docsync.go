package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// docsync.go lists and moves the specs of a project that an older server left
// behind the newest accepted version of a rule (WL-REQ-1298). Accepting a rule
// moves every spec that arranges it, so nothing new falls behind.

// DocsBehind lists the specs of projectID that show a rule at an older version
// than its newest accepted one. ErrNotFound for an unknown project.
func (s *Store) DocsBehind(ctx context.Context, projectID string) (*model.DocSync, error) {
	var out *model.DocSync
	err := s.snapshot(ctx, func(tx *sql.Tx) (err error) {
		out, err = docsBehind(tx, projectID, nil)
		return err
	})
	return out, err
}

// SyncDocs moves the specs DocsBehind lists to those versions, all in one
// transaction, as the project's lead, its deputy or an administrator. An accepted
// spec gets a new version, as when the rule is accepted, and a draft does not. One
// doc.synced event names who did it and what moved. When nothing is behind there
// is no event. Nobody is asked to review: each text was accepted already.
//
// Errors: ErrNotFound for an unknown project, ErrProjectClosed, ErrForbidden.
func (s *Store) SyncDocs(ctx context.Context, projectID, actor string, admin bool) (out *model.DocSync, err error) {
	defer func() { s.metrics.docOp("sync", err) }()
	payload, err := EventPayload(map[string]any{"project": projectID, "actor": actor})
	if err != nil {
		return nil, err
	}
	extID, err := randomExternalID()
	if err != nil {
		return nil, err
	}
	_, _, err = s.RecordEvent(ctx, "cli", extID, "doc.synced", payload, func(tx *sql.Tx, eventID int64) (err error) {
		out, err = syncDocs(tx, projectID, actor, admin, eventID)
		return err
	})
	if err != nil && !errors.Is(err, ErrNoChange) {
		return nil, err
	}
	out.Applied = true
	return out, nil
}

// syncDocs is SyncDocs inside the event's transaction; ErrNoChange when nothing is
// behind.
func syncDocs(tx *sql.Tx, projectID, actor string, admin bool, eventID int64) (*model.DocSync, error) {
	out, err := docsBehind(tx, projectID, nil)
	if err != nil {
		return nil, err
	}
	if out.Closed {
		return nil, ErrProjectClosed
	}
	if err := requireLead(tx, projectID, actor, admin, "move its specs to the newest accepted rules"); err != nil {
		return nil, err
	}
	ids := make([]int64, len(out.Specs))
	for i, sp := range out.Specs {
		ids[i] = sp.Doc
	}
	// Documents, then rules, each in id order, as lockDocsThenRules.
	for _, lock := range []string{
		`SELECT id FROM docs WHERE id = ANY($1) ORDER BY id FOR UPDATE`,
		`SELECT id FROM rules WHERE id IN (SELECT rule_id FROM doc_rules WHERE doc_id = ANY($1)) ORDER BY id FOR NO KEY UPDATE`,
	} {
		if _, err := tx.Exec(lock, ids); err != nil {
			return nil, fmt.Errorf("lock specs %v of project %s: %w", ids, projectID, err)
		}
	}
	// Read again: a rule may have been accepted until the locks were held.
	if out, err = docsBehind(tx, projectID, ids); err != nil {
		return nil, err
	}
	if len(out.Specs) == 0 {
		return out, ErrNoChange
	}
	bumped, err := moveSpecs(tx, ids, []int64{}, 0, "edit")
	if err != nil {
		return nil, err
	}
	for i := range out.Specs {
		sp := &out.Specs[i]
		sp.NewVersion = sp.Version
		change := map[string]string{"field": "rule_versions", "new": "accepted"}
		if v, ok := bumped[sp.Doc]; ok {
			sp.NewVersion = v
			change = map[string]string{"field": "version", "old": strconv.Itoa(sp.Version), "new": strconv.Itoa(v)}
		}
		if err := logDocChange(tx, sp.Doc, eventID, change); err != nil {
			return nil, err
		}
	}
	return out, MergeEventPayload(tx, eventID, map[string]any{"specs": out.Specs})
}

// docsBehind reads the specs of projectID that are behind: all of them, or those
// among only when it is not nil.
func docsBehind(tx *sql.Tx, projectID string, only []int64) (*model.DocSync, error) {
	out := &model.DocSync{Project: projectID, Specs: []model.DocSyncSpec{}}
	err := tx.QueryRow(`SELECT closed_at IS NOT NULL FROM projects WHERE id = $1`, projectID).Scan(&out.Closed)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("project %s: %w", projectID, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("read project %s: %w", projectID, err)
	}
	rows, err := tx.Query(
		`SELECT d.id, coalesce(`+docRefSQL("p", "d")+`, d.slug), d.status, d.version,
		        coalesce((SELECT coalesce(nullif(s.number, ''), s.anchor) FROM doc_sections s WHERE s.doc_id = d.id AND s.position = dr.position), ''),
		        (SELECT `+ruleRefSQL("rp", "r")+` FROM projects rp WHERE rp.id = r.project_id), r.status,
		        dr.rule_version, `+acceptedVersionSQL+`
		   FROM `+behindSQL+` AND d.project_id = $1 AND ($2::bigint[] IS NULL OR d.id = ANY($2))
		  ORDER BY d.number, d.id, dr.position`, projectID, only)
	if err != nil {
		return nil, fmt.Errorf("specs behind in project %s: %w", projectID, err)
	}
	defer rows.Close()
	for rows.Next() {
		var sp model.DocSyncSpec
		var r model.DocSyncRule
		if err := rows.Scan(&sp.Doc, &sp.Ref, &sp.Status, &sp.Version, &r.Section, &r.Rule, &r.Status, &r.Shown, &r.Accepted); err != nil {
			return nil, fmt.Errorf("scan spec behind in project %s: %w", projectID, err)
		}
		if n := len(out.Specs); n == 0 || out.Specs[n-1].Doc != sp.Doc {
			out.Specs = append(out.Specs, sp)
		}
		last := &out.Specs[len(out.Specs)-1]
		last.Rules = append(last.Rules, r)
	}
	return out, rows.Err()
}
