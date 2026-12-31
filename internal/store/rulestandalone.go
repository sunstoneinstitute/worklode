package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// AddRule creates a rule arranged in no document, at draft version 1,
// owned by actor and numbered from the project's RULE counter (WL-REQ-1296).
// Its references edges are derived from its text as on any version
// write. One rule.added event records it.
func (s *Store) AddRule(ctx context.Context, in model.AddRuleInput, actor string) (r *model.Rule, err error) {
	defer func() { s.metrics.ruleOp("add", err) }()
	in.Heading = model.Markdown(strings.TrimSpace(string(in.Heading)))
	if in.Heading == "" {
		return nil, fmt.Errorf("rule heading is required: %w", ErrInvalidInput)
	}
	if in.Kind == "" {
		in.Kind = designdoc.RuleKindRequirement
	}
	if !slices.Contains(designdoc.RuleKinds, in.Kind) {
		return nil, fmt.Errorf("rule kind %q: must be one of %s: %w", in.Kind, strings.Join(designdoc.RuleKinds, ", "), ErrInvalidInput)
	}
	extID, err := randomExternalID()
	if err != nil {
		return nil, err
	}
	payload, err := EventPayload(map[string]any{"actor": actor, "project": in.Project, "heading": in.Heading, "kind": in.Kind, "tags": in.Tags})
	if err != nil {
		return nil, err
	}
	var key string
	var number int64
	_, _, err = s.RecordEvent(ctx, "cli", extID, "rule.added", payload, func(tx *sql.Tx, eventID int64) error {
		if err := tx.QueryRow(`SELECT key FROM projects WHERE id = $1`, in.Project).Scan(&key); errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("project %q: %w", in.Project, ErrNotFound)
		} else if err != nil {
			return fmt.Errorf("read project %q: %w", in.Project, err)
		}
		body := sectionBody(normalizeBody("rule", string(in.Body)), true)
		id, version, err := insertRule(tx, in.Project, string(in.Heading), body, eventID)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(
			`UPDATE rules SET owner = nullif($2, ''), tags = $3::text[], kind = $4 WHERE id = $1 RETURNING number`,
			id, actor, nonNil(in.Tags), in.Kind).Scan(&number); err != nil {
			return fmt.Errorf("set meta of rule %d: %w", id, err)
		}
		if err := deriveRuleText(tx, in.Project, id, version, "", "", string(in.Heading), body, eventID); err != nil {
			return err
		}
		return MergeEventPayload(tx, eventID, map[string]any{"rule": designdoc.FormatRuleRef(key, number, in.Kind)})
	})
	if err != nil {
		return nil, err
	}
	return s.GetRule(ctx, key, number)
}

// ruleOwnerSQL is the owner who accepts rule r. A rule with no owner of its
// own is owned by the owner of the lowest-id spec arranging it, resolved here
// and never stored. NULL when that has none either.
const ruleOwnerSQL = `coalesce(r.owner, (
	SELECT d.owner FROM doc_rules dr JOIN docs d ON d.id = dr.doc_id
	 WHERE dr.rule_id = r.id AND d.kind = 'spec' AND d.owner IS NOT NULL
	 ORDER BY d.id LIMIT 1))`

// RuleAcceptOwner is the actor AcceptRule accepts rule id from, "" when no
// one owns it.
func (s *Store) RuleAcceptOwner(ctx context.Context, id int64) (string, error) {
	var owner sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT `+ruleOwnerSQL+` FROM rules r WHERE r.id = $1`, id).Scan(&owner)
	if err != nil {
		return "", fmt.Errorf("read owner of rule %d: %w", id, err)
	}
	return owner.String, nil
}

// AcceptRule accepts a rule's newest draft version (WL-REQ-1296).
// Acceptance is the owner's act. A rule with no owner of its own is owned by
// the owner of the lowest-id spec arranging it. No owner at all, or another
// owner, is ErrForbidden. A rule whose newest version is not a draft is
// ErrBadTransition.
//
// Every spec arranging the rule moves to the accepted version, an accepted
// one through a version bump (WL-REQ-1679). WL-REQ-171's gates then apply to the
// version: when it trips a mechanical check (a wl: term, code surface or
// acceptance criteria changed, or the rule has a referrer), or substantive
// says its author judged it so, every accepted plan covering the rule is
// marked stale. When more than one accepted spec arranges the rule, the
// reviewers of every bumped spec also owe an approval of the spec's new
// version and a review task is minted for them and the rule owner. A first
// version amends nothing and passes no gate.
func (s *Store) AcceptRule(ctx context.Context, projectKey string, number int64, in model.AcceptRuleInput, actor string) (r *model.Rule, err error) {
	defer func() { s.metrics.ruleOp("accept", err) }()
	ref := designdoc.FormatRuleRef(projectKey, number, "")
	extID, err := randomExternalID()
	if err != nil {
		return nil, err
	}
	payload, err := EventPayload(map[string]any{"actor": actor, "rule": ref, "substantive": in.Substantive})
	if err != nil {
		return nil, err
	}
	now := s.Now()
	_, _, err = s.RecordEvent(ctx, "cli", extID, "rule.accepted", payload, func(tx *sql.Tx, eventID int64) error {
		id, err := RuleIDByRef(tx, projectKey, number)
		if err != nil {
			return err
		}
		if err := lockDocsThenRules(tx, 0, id); err != nil {
			return err
		}
		rd, err := readRuleDraft(tx, id)
		if err != nil {
			return err
		}
		if err := rd.checkSeen(in); err != nil {
			return err
		}
		if err := rd.acceptableBy(actor); err != nil {
			return err
		}
		if err := acceptRuleDraft(tx, rd, eventID); err != nil {
			return err
		}
		bumped, err := moveSpecsToAcceptedRules(tx, []int64{id}, 0, "edit")
		if err != nil {
			return err
		}
		return gateRuleVersion(tx, now, rd.review(actor, bumped), in.Substantive, eventID)
	})
	if err != nil {
		return nil, err
	}
	return s.GetRule(ctx, projectKey, number)
}

// ruleDraft is a rule locked for its accept, at its newest version. owner is ""
// when no one owns it.
type ruleDraft struct {
	id                          int64
	ref, project, status, owner string
	version                     int
	heading, body               string
}

// readRuleDraft reads the newest version of rule id, which the caller has locked.
func readRuleDraft(tx *sql.Tx, id int64) (ruleDraft, error) {
	rd := ruleDraft{id: id, ref: ruleRefOf(tx, id)}
	if err := tx.QueryRow(`
		SELECT r.status, coalesce(`+ruleOwnerSQL+`, ''), r.version, r.project_id, v.heading, v.body
		  FROM rules r JOIN rule_versions v ON v.rule_id = r.id AND v.version = r.version
		 WHERE r.id = $1`, id).
		Scan(&rd.status, &rd.owner, &rd.version, &rd.project, &rd.heading, &rd.body); err != nil {
		return rd, fmt.Errorf("read rule %s: %w", rd.ref, err)
	}
	return rd, nil
}

// acceptableBy refuses an accept by anyone but the rule's owner, and of a
// version that is no draft (WL-REQ-1679).
func (rd ruleDraft) acceptableBy(actor string) error {
	switch {
	case rd.owner == "":
		return fmt.Errorf("rule %s has no owner and no arranging spec with one; set one with lode rule set owner %s <actor>: %w", rd.ref, rd.ref, ErrForbidden)
	case rd.owner != actor:
		return fmt.Errorf("rule %s is owned by %s, not %s: %w", rd.ref, rd.owner, actor, ErrForbidden)
	case rd.status != "draft":
		return fmt.Errorf("rule %s is %s; only a draft version is accepted: %w", rd.ref, rd.status, ErrBadTransition)
	}
	return nil
}

func (rd ruleDraft) review(actor string, bumped map[int64]int) ruleVersionReview {
	return ruleVersionReview{
		id: rd.id, project: rd.project, ref: rd.ref, version: rd.version, owner: rd.owner,
		actor: actor, bumped: bumped,
	}
}

// acceptRuleDraft turns a draft accepted. The caller moves the specs arranging
// it and applies the gates.
func acceptRuleDraft(tx *sql.Tx, rd ruleDraft, eventID int64) error {
	if _, err := tx.Exec(`UPDATE rules SET status = 'accepted', updated_at = now() WHERE id = $1`, rd.id); err != nil {
		return fmt.Errorf("accept rule %s: %w", rd.ref, err)
	}
	if err := markRulesAccepted(tx, []int64{rd.id}); err != nil {
		return err
	}
	return logRuleChange(tx, rd.id, eventID, map[string]string{"field": "rule_status", "rule": rd.ref, "old": "draft", "new": "accepted"})
}

// gateRuleVersion applies WL-REQ-171's gates to an accepted rule version
// (WL-REQ-1298), whether it landed through AcceptRule or through the accept of a
// spec arranging it: a substantive version gets reviewRuleVersion. A first
// version amends nothing and passes no gate.
func gateRuleVersion(tx *sql.Tx, now time.Time, in ruleVersionReview, judged bool, eventID int64) error {
	if in.version == 1 {
		return nil
	}
	gate, err := ruleGate(tx, in.id, in.version, judged)
	if err != nil || gate == "" {
		return err
	}
	in.gate = gate
	return reviewRuleVersion(tx, now, in, eventID)
}

// gateDocRuleVersions runs gateRuleVersion over the rule versions accepting
// spec docID landed (acceptDocRules' ids and bumped). A rule with no owner
// is reviewed by owner, the accepting spec's.
func gateDocRuleVersions(tx *sql.Tx, now time.Time, docID int64, ids []int64, bumped map[int64]int, owner, actor string, eventID int64) error {
	for _, id := range ids {
		in := ruleVersionReview{id: id, ref: ruleRefOf(tx, id), actor: actor, spec: docID}
		if err := tx.QueryRow(`SELECT project_id, version, coalesce(owner, $2) FROM rules WHERE id = $1`, id, owner).
			Scan(&in.project, &in.version, &in.owner); err != nil {
			return fmt.Errorf("read rule %s: %w", in.ref, err)
		}
		var err error
		if in.bumped, err = specsArranging(tx, id, in.ref, bumped); err != nil {
			return err
		}
		if err := gateRuleVersion(tx, now, in, false, eventID); err != nil {
			return err
		}
	}
	return nil
}

// specsArranging is the entries of bumped, the specs one act moved to their next
// version, that arrange rule id.
func specsArranging(tx *sql.Tx, id int64, ref string, bumped map[int64]int) (map[int64]int, error) {
	rows, err := tx.Query(`SELECT DISTINCT doc_id FROM doc_rules WHERE rule_id = $1 AND doc_id = ANY($2)`,
		id, slices.Collect(maps.Keys(bumped)))
	if err != nil {
		return nil, fmt.Errorf("specs arranging rule %s: %w", ref, err)
	}
	specs, err := scanColumn[int64](rows, "specs arranging rule "+ref)
	if err != nil {
		return nil, err
	}
	out := map[int64]int{}
	for _, sp := range specs {
		out[sp] = bumped[sp]
	}
	return out, nil
}

// ruleGate is WL-REQ-171's substantive test applied to version of rule
// id against the version before it (WL-REQ-1298): the first mechanical check it
// trips, "referrer" when a referrer of substantiveReferrersSQL points at the
// rule, "judged" when only the caller's judgment holds, "" for a
// non-substantive version.
func ruleGate(tx *sql.Tx, id int64, version int, judged bool) (string, error) {
	rows, err := tx.Query(
		`SELECT version, heading, body FROM rule_versions WHERE rule_id = $1 AND version IN ($2, $2 - 1) ORDER BY version`,
		id, version)
	if err != nil {
		return "", fmt.Errorf("read rule %d versions: %w", id, err)
	}
	docs := map[int]*designdoc.Document{}
	for rows.Next() {
		var v int
		var heading, body string
		if err := rows.Scan(&v, &heading, &body); err != nil {
			rows.Close()
			return "", fmt.Errorf("scan rule %d version: %w", id, err)
		}
		doc, err := designdoc.Parse([]byte("## " + heading + " {#rule}\n" + body))
		if err != nil {
			rows.Close()
			return "", fmt.Errorf("parse rule %d v%d: %w", id, v, err)
		}
		docs[v] = doc
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", fmt.Errorf("read rule %d versions: %w", id, err)
	}
	if docs[version-1] != nil && docs[version] != nil {
		if f := designdoc.MechanicalFindings(docs[version-1], docs[version]); len(f) > 0 {
			return f[0].Rule, nil
		}
	}
	var referred bool
	if err := tx.QueryRow(`SELECT EXISTS (`+substantiveReferrersSQL+`)`, id).Scan(&referred); err != nil {
		return "", fmt.Errorf("referrers of rule %d: %w", id, err)
	}
	switch {
	case referred:
		return "referrer", nil
	case judged:
		return "judged", nil
	}
	return "", nil
}

// ruleVersionReview is what reviewRuleVersion needs about the accepted
// version: bumped maps each accepted spec moved to it to its new version,
// spec is the spec whose own accept landed it (0 for AcceptRule).
type ruleVersionReview struct {
	spec    int64
	id      int64
	project string
	ref     string
	version int
	owner   string
	gate    string
	actor   string
	bumped  map[int64]int
}

// reviewRuleVersion performs WL-REQ-1679's consequences of a substantive
// rule version (WL-REQ-1298): every accepted plan covering the rule marked
// stale and, when more than one accepted spec arranges the rule, an awaiting
// approval for each reviewer on a bumped spec's new version and one review
// task for the rule owner and the reviewers of the accepting and bumped specs.
func reviewRuleVersion(tx *sql.Tx, now time.Time, in ruleVersionReview, eventID int64) error {
	specs := slices.Sorted(maps.Keys(in.bumped))
	if in.spec != 0 {
		specs = append([]int64{in.spec}, specs...)
	}
	reviewers := []string{in.owner}
	requested := false
	for _, spec := range specs {
		rs, err := docReviewers(tx, spec)
		if err != nil {
			return err
		}
		if len(rs) == 0 {
			continue
		}
		// A rule arranged in one accepted spec needs no approval beyond its
		// own accept. The accepting spec's reviewers gate that accept; only a
		// bumped spec owes a new approval, and only from someone other than the
		// actor who just accepted the version (WL-REQ-1929).
		if len(specs) > 1 && spec != in.spec && slices.ContainsFunc(rs, func(r string) bool { return r != in.actor }) {
			requested = true
			if err := RequestDocApproval(tx, now, spec, in.bumped[spec]); err != nil {
				return err
			}
		}
		for _, r := range rs {
			if !slices.Contains(reviewers, r) {
				reviewers = append(reviewers, r)
			}
		}
	}
	fields := map[string]any{"gate": in.gate}
	// No approval requested means nothing is left to decide, so the review
	// would be settled before anyone saw it (WL-REQ-1929).
	if requested {
		task, err := CreateTask(tx, now, TaskInput{
			ProjectID: in.project,
			Kind:      "review",
			Priority:  "medium",
			Title:     fmt.Sprintf("Review %s v%d", in.ref, in.version),
			Body: fmt.Sprintf("Version %d of %s was accepted and is substantive (%s, WL-REQ-1679).\n\nReviewers: %s.\n",
				in.version, in.ref, in.gate, strings.Join(reviewers, ", ")),
			AboutRule:        in.id,
			AboutRuleVersion: in.version,
			CreatedBy:        in.actor,
		}, eventID)
		if err != nil {
			return err
		}
		fields["review_task"] = task.ID
	}
	plans, err := acceptedPlansCovering(tx, []int64{in.id})
	if err != nil {
		return err
	}
	stale, err := MarkPlansStale(tx, now, plans, "amended", in.ref, nil, eventID)
	if err != nil {
		return err
	}
	fields["stale_plans"] = stale
	if in.spec != 0 {
		// A spec accept can land several rule versions under one event.
		fields = map[string]any{in.ref: fields}
	}
	return MergeEventPayload(tx, eventID, fields)
}
