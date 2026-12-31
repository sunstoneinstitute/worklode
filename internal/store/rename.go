package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/inlineref"
	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/refkind"
)

// A rename gives a node a new ref (WL-REQ-1945), keeps the old one reserved
// in ref_aliases so it resolves to the node and is never issued again
// (WL-RULE-1946), and rewrites every citation of it in the backbone's
// current text (WL-REQ-1947), all in the caller's transaction.

var (
	renameNodeRef = regexp.MustCompile(`^(` + refkind.KeyPattern + `)-(` + allRefInfixes() + `)-([0-9]+)$`)
	renameTaskRef = regexp.MustCompile(`^(` + refkind.KeyPattern + `)-([0-9]+)$`)
)

func allRefInfixes() string {
	var s []string
	for _, k := range refkind.All {
		s = append(s, k.Infix)
	}
	return strings.Join(s, "|")
}

// parsedRef is a ref split into its parts; Infix is "" for a task id.
type parsedRef struct {
	Key    string
	Infix  string
	Number int64
}

func parseRenameRef(ref string) (parsedRef, bool) {
	if m := renameNodeRef.FindStringSubmatch(ref); m != nil {
		n, err := strconv.ParseInt(m[3], 10, 64)
		return parsedRef{m[1], m[2], n}, err == nil
	}
	if m := renameTaskRef.FindStringSubmatch(ref); m != nil {
		n, err := strconv.ParseInt(m[2], 10, 64)
		return parsedRef{m[1], "", n}, err == nil
	}
	return parsedRef{}, false
}

// kind is the kind of node the ref names.
func (p parsedRef) kind() model.NodeKind {
	if p.Infix == "" {
		return "task"
	}
	switch t, _ := refkind.Lookup(p.Infix); t {
	case refkind.Rule:
		return "rule"
	case refkind.Milestone:
		return "milestone"
	case refkind.Deliverable:
		return "deliverable"
	}
	return "doc"
}

// aliasKey is the spelling ref_aliases stores a ref under: a rule's infix is
// folded to RULE, since both rule infixes name one rule (WL-REQ-1642).
func (p parsedRef) aliasKey() string {
	if p.kind() == "rule" {
		return p.Key + "-" + refkind.RULE + "-" + strconv.FormatInt(p.Number, 10)
	}
	return p.String()
}

func (p parsedRef) String() string {
	if p.Infix == "" {
		return p.Key + "-" + strconv.FormatInt(p.Number, 10)
	}
	return p.Key + "-" + p.Infix + "-" + strconv.FormatInt(p.Number, 10)
}

// AliasKey is the spelling a ref is stored under in ref_aliases, "" for a
// string that is not a ref.
func AliasKey(ref string) string {
	p, ok := parseRenameRef(ref)
	if !ok {
		return ""
	}
	return p.aliasKey()
}

// aliasTarget reads the node an old ref now names (WL-RULE-1946); ok is
// false when the ref was never renamed.
func aliasTarget(q rowQuerier, ref string) (kind model.NodeKind, id string, ok bool, err error) {
	key := AliasKey(ref)
	if key == "" {
		return "", "", false, nil
	}
	err = q.QueryRow(`SELECT to_kind, to_id FROM ref_aliases WHERE old_ref = $1`, key).Scan(&kind, &id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, fmt.Errorf("read alias of %s: %w", ref, err)
	}
	return kind, id, true, nil
}

// renameNode is the node a rename acts on.
type renameNode struct {
	kind    model.NodeKind
	id      string // row id: the ref for a task, milestone or deliverable
	project string
	ref     parsedRef
	docKind string // a doc's kind, "spec" or "plan"
	rule    string // a rule's kind, for its infix
}

// currentRef reads the ref a node is known by now.
func currentRef(tx *sql.Tx, kind model.NodeKind, id string) (string, error) {
	var ref sql.NullString
	var err error
	switch kind {
	case "rule":
		err = tx.QueryRow(`SELECT `+ruleRefSQL("p", "r")+` FROM rules r JOIN projects p ON p.id = r.project_id
		  WHERE r.id = $1::bigint`, id).Scan(&ref)
	case "doc":
		err = tx.QueryRow(`SELECT `+docRefSQL("p", "d")+` FROM docs d JOIN projects p ON p.id = d.project_id
		  WHERE d.id = $1::bigint`, id).Scan(&ref)
	default:
		return id, nil
	}
	if err != nil {
		return "", fmt.Errorf("read ref of %s %s: %w", kind, id, err)
	}
	return ref.String, nil
}

// lookupRenameNode resolves ref to a live node, following an alias.
func lookupRenameNode(tx *sql.Tx, ref string) (renameNode, error) {
	p, ok := parseRenameRef(ref)
	if !ok {
		return renameNode{}, fmt.Errorf("%q is not a ref like WL-7 or WL-REQ-12: %w", ref, ErrInvalidInput)
	}
	n := renameNode{kind: p.kind(), ref: p}
	var err error
	switch n.kind {
	case "task":
		err = tx.QueryRow(`SELECT id, project_id FROM tasks WHERE id = $1 FOR UPDATE`, p.String()).Scan(&n.id, &n.project)
	case "milestone":
		err = tx.QueryRow(`SELECT id, project_id FROM milestones WHERE id = $1 FOR UPDATE`, p.String()).Scan(&n.id, &n.project)
	case "deliverable":
		err = tx.QueryRow(`SELECT id, project_id FROM deliverables WHERE id = $1 FOR UPDATE`, p.String()).Scan(&n.id, &n.project)
	case "rule":
		err = tx.QueryRow(`SELECT r.id::text, r.project_id, r.kind FROM rules r JOIN projects p ON p.id = r.project_id
		  WHERE p.key = $1 AND r.number = $2 FOR UPDATE OF r`, p.Key, p.Number).Scan(&n.id, &n.project, &n.rule)
	case "doc":
		if p.Infix == refkind.ADR {
			return renameNode{}, fmt.Errorf("%s is a retired ADR; rename the spec that took its place: %w", ref, ErrInvalidInput)
		}
		err = tx.QueryRow(`SELECT d.id::text, d.project_id, d.kind FROM docs d JOIN projects p ON p.id = d.project_id
		  WHERE p.key = $1 AND d.kind = $2 AND d.number = $3 AND d.deleted_at IS NULL FOR UPDATE OF d`,
			p.Key, strings.ToLower(p.Infix), p.Number).Scan(&n.id, &n.project, &n.docKind)
	}
	if errors.Is(err, sql.ErrNoRows) {
		kind, id, ok, aerr := aliasTarget(tx, ref)
		if aerr != nil {
			return renameNode{}, aerr
		}
		if !ok {
			return renameNode{}, fmt.Errorf("no %s %s: %w", n.kind, ref, ErrNotFound)
		}
		cur, cerr := currentRef(tx, kind, id)
		if cerr != nil {
			return renameNode{}, cerr
		}
		return lookupRenameNode(tx, cur)
	}
	if err != nil {
		return renameNode{}, fmt.Errorf("read %s: %w", ref, err)
	}
	if n.kind == "rule" {
		n.ref.Infix = refkind.RULE
		if designdoc.RuleKindCovered(n.rule) {
			n.ref.Infix = refkind.REQ
		}
	}
	return n, nil
}

// seqKind is the project_entity_seq row a node's number is drawn from; ""
// for a task, whose counter is projects.next_task_num.
func (n renameNode) seqKind() string {
	switch n.kind {
	case "rule":
		return ruleSeqKind
	case "milestone":
		return milestoneSeqKind
	case "deliverable":
		return deliverableSeqKind
	case "doc":
		return strings.ToUpper(n.docKind)
	}
	return ""
}

// targetRef is the ref n moves to in project key: an explicit number or
// the next one the project's counter issues.
func targetRef(n renameNode, key string, number int64) parsedRef {
	return parsedRef{Key: key, Infix: n.ref.Infix, Number: number}
}

// projectByKeyTx reads a project id by key.
func projectByKeyTx(tx *sql.Tx, key string) (string, error) {
	var id string
	err := tx.QueryRow(`SELECT id FROM projects WHERE key = $1`, key).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("no project with key %s: %w", key, ErrNotFound)
	}
	if err != nil {
		return "", fmt.Errorf("read project %s: %w", key, err)
	}
	return id, nil
}

// allocate draws the next number of n's counter in project.
func allocate(tx *sql.Tx, n renameNode, project string) (int64, error) {
	var number int64
	var err error
	if n.kind == "task" {
		err = tx.QueryRow(`UPDATE projects SET next_task_num = next_task_num + 1
		  WHERE id = $1 RETURNING next_task_num - 1`, project).Scan(&number)
	} else {
		err = tx.QueryRow(`INSERT INTO project_entity_seq (project_id, kind, next) VALUES ($1, $2, 2)
		  ON CONFLICT (project_id, kind) DO UPDATE SET next = project_entity_seq.next + 1
		  RETURNING next - 1`, project, n.seqKind()).Scan(&number)
	}
	if err != nil {
		return 0, fmt.Errorf("allocate %s number in %s: %w", n.kind, project, err)
	}
	return number, nil
}

// reserve checks that number is free for n in project and moves the
// counter past it (WL-REQ-1945). A number an earlier rename of this same node
// gave up is free again for it: renaming back releases that alias.
func reserve(tx *sql.Tx, n renameNode, project string, to parsedRef) error {
	if to.Number <= 0 {
		return fmt.Errorf("%s: number 0 is reserved: %w", to, ErrInvalidInput)
	}
	var held bool
	var err error
	switch n.kind {
	case "task":
		err = tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM tasks WHERE id = $1)`, to.String()).Scan(&held)
	case "milestone":
		err = tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM milestones WHERE id = $1)`, to.String()).Scan(&held)
	case "deliverable":
		err = tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM deliverables WHERE id = $1)`, to.String()).Scan(&held)
	case "rule":
		err = tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM rules WHERE project_id = $1 AND number = $2)`, project, to.Number).Scan(&held)
	case "doc":
		err = tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM docs WHERE project_id = $1 AND kind = $2 AND number = $3)
		  OR ($2 = 'spec' AND EXISTS (SELECT 1 FROM docs WHERE project_id = $1 AND former_adr = $3))`,
			project, n.docKind, to.Number).Scan(&held)
	}
	if err != nil {
		return fmt.Errorf("check %s: %w", to, err)
	}
	if held {
		return fmt.Errorf("%s is taken: %w", to, ErrRefTaken)
	}
	kind, id, aliased, err := aliasTarget(tx, to.String())
	if err != nil {
		return err
	}
	if aliased {
		if kind != n.kind || id != n.id {
			return fmt.Errorf("%s was renamed away and stays reserved (WL-RULE-1946): %w", to, ErrRefTaken)
		}
		if _, err := tx.Exec(`DELETE FROM ref_aliases WHERE old_ref = $1`, to.aliasKey()); err != nil {
			return fmt.Errorf("release alias %s: %w", to, err)
		}
	}
	if n.kind == "task" {
		_, err = tx.Exec(`UPDATE projects SET next_task_num = GREATEST(next_task_num, $2 + 1) WHERE id = $1`, project, to.Number)
	} else {
		_, err = tx.Exec(`INSERT INTO project_entity_seq (project_id, kind, next) VALUES ($1, $2, $3 + 1)
		  ON CONFLICT (project_id, kind) DO UPDATE SET next = GREATEST(project_entity_seq.next, $3 + 1)`,
			project, n.seqKind(), to.Number)
	}
	if err != nil {
		return fmt.Errorf("reserve %s: %w", to, err)
	}
	return nil
}

// RenameRef renames one node (WL-REQ-1945): it moves the node to its new
// ref, reserves the old ref as an alias (WL-RULE-1946) and rewrites every
// citation in the backbone (WL-REQ-1947). The caller owns the transaction,
// which is how a dry run reports and writes nothing.
func RenameRef(tx *sql.Tx, now time.Time, in model.RefRenameInput, eventID int64) (model.RefRenameResult, error) {
	res := model.RefRenameResult{Renames: []model.RefRename{}, Rewrites: []model.RefRewrite{}, DryRun: in.DryRun}
	if in.To == "" && in.Project == "" {
		return res, fmt.Errorf("give the new ref or the project to move to: %w", ErrInvalidInput)
	}
	n, err := lookupRenameNode(tx, in.From)
	if err != nil {
		return res, err
	}
	switch n.kind {
	case "task":
		// A dossier's revision and sign-offs name the task by its ref.
		err = refuseIntakeRename(tx, n.id)
	case "milestone":
		err = keepFlowPiece(tx, "milestones", n.id)
	case "deliverable":
		err = keepFlowPiece(tx, "deliverables", n.id)
	}
	if err != nil {
		return res, err
	}
	if in.Kind != "" && in.Kind != n.kind {
		return res, fmt.Errorf("%s is a %s, not a %s: %w", in.From, n.kind, in.Kind, ErrInvalidInput)
	}
	key := n.ref.Key
	var to parsedRef
	if in.To != "" {
		p, ok := parseRenameRef(in.To)
		if !ok {
			return res, fmt.Errorf("%q is not a ref like WL-7 or WL-REQ-12: %w", in.To, ErrInvalidInput)
		}
		if p.kind() != n.kind || (n.kind == "doc" && !strings.EqualFold(p.Infix, n.docKind)) {
			return res, fmt.Errorf("%s names a different kind of node than %s; a rename keeps the kind: %w", in.To, in.From, ErrInvalidInput)
		}
		if in.Project != "" && in.Project != p.Key {
			return res, fmt.Errorf("--project %s disagrees with %s: %w", in.Project, in.To, ErrInvalidInput)
		}
		key = p.Key
		to = targetRef(n, key, p.Number)
	} else {
		key = in.Project
	}
	project, err := projectByKeyTx(tx, key)
	if err != nil {
		return res, err
	}
	// The event names the refs as they were typed. An old ref of a node that
	// has since moved names the project it left.
	for _, id := range []string{n.project, project} {
		if err := requireChangeable(tx, id); err != nil {
			return res, err
		}
	}
	moving := project != n.project
	if err := checkMove(tx, n, moving, project, key); err != nil {
		return res, err
	}
	if in.To != "" {
		if to.String() == n.ref.String() {
			return res, fmt.Errorf("%s already has that ref: %w", in.From, ErrInvalidInput)
		}
		if err := reserve(tx, n, project, to); err != nil {
			return res, err
		}
	} else {
		if !moving {
			return res, fmt.Errorf("%s is already in project %s: %w", in.From, key, ErrInvalidInput)
		}
		num, err := allocate(tx, n, project)
		if err != nil {
			return res, err
		}
		to = targetRef(n, key, num)
	}
	renames := inlineref.Renames{}
	if err := moveNode(tx, now, n, project, to, eventID); err != nil {
		return res, err
	}
	res.Renames = append(res.Renames, model.RefRename{Kind: n.kind, From: n.ref.String(), To: to.String()})
	renames[n.ref.String()] = to.String()
	if n.kind == "doc" && moving {
		moved, err := moveArrangedRules(tx, now, n, project, key, eventID)
		if err != nil {
			return res, err
		}
		for _, m := range moved {
			res.Renames = append(res.Renames, m)
			renames[m.From] = m.To
		}
	}
	rw, err := rewriteCitations(tx, now, renames, eventID)
	if err != nil {
		return res, err
	}
	res.Rewrites = rw
	return res, nil
}

// checkMove refuses a move to project, whose key is key, that the backbone
// cannot hold (WL-REQ-1945).
func checkMove(tx *sql.Tx, n renameNode, moving bool, project, key string) error {
	if !moving {
		return nil
	}
	var n1 int
	var err error
	switch n.kind {
	case "task":
		return RefuseStageTask(tx, n.id)
	case "rule":
		err = tx.QueryRow(`SELECT count(*) FROM doc_rules WHERE rule_id = $1::bigint`, n.id).Scan(&n1)
		if err == nil && n1 > 0 {
			return fmt.Errorf("%s is arranged in a spec; move the spec, which takes its rules along: %w", n.ref, ErrInvalidInput)
		}
	case "doc":
		var other string
		err = tx.QueryRow(`SELECT coalesce(min(`+ruleRefSQL("p", "r")+`), '') FROM doc_rules a
		  JOIN rules r ON r.id = a.rule_id JOIN projects p ON p.id = r.project_id
		 WHERE a.doc_id = $1::bigint
		   AND EXISTS (SELECT 1 FROM doc_rules b WHERE b.rule_id = a.rule_id AND b.doc_id <> a.doc_id)`, n.id).Scan(&other)
		if err == nil && other != "" {
			return fmt.Errorf("%s is also arranged in another spec, so %s cannot take it along: %w", other, n.ref, ErrInvalidInput)
		}
	case "milestone":
		err = tx.QueryRow(`SELECT (SELECT count(*) FROM tasks WHERE milestone_id = $1)
		  + (SELECT count(*) FROM deliverables WHERE milestone_id = $1)`, n.id).Scan(&n1)
		if err == nil && n1 > 0 {
			return fmt.Errorf("%s still holds %d tasks or deliverables; detach them before moving it: %w", n.ref, n1, ErrInvalidInput)
		}
	case "deliverable":
		if err := keepFlowDeliverable(tx, n.id); err != nil {
			return err
		}
		err = tx.QueryRow(`SELECT count(*) FROM deliverables WHERE id = $1 AND milestone_id IS NOT NULL`, n.id).Scan(&n1)
		if err == nil && n1 > 0 {
			return fmt.Errorf("%s is in a milestone; detach it before moving it: %w", n.ref, ErrInvalidInput)
		}
		if err != nil {
			break
		}
		var name string
		if err = tx.QueryRow(`SELECT name FROM deliverables WHERE id = $1`, n.id).Scan(&name); err != nil {
			break
		}
		piece, other, err := flowPieceNamed(tx, project, name)
		if err != nil {
			return err
		}
		if other != "" {
			return plainly(ErrProcess, "project %s already has its %s, %s, and cannot take in a second one", key, piece, other)
		}
	}
	if err != nil {
		return fmt.Errorf("check move of %s: %w", n.ref, err)
	}
	return nil
}

// idColumns are the columns that name a task, milestone or deliverable by
// id without a foreign key: a rename moves them by hand, as ON UPDATE
// CASCADE moves the rest.
var idColumns = []struct{ table, kind, id string }{
	{"inline_refs", "from_kind", "from_id"},
	{"inline_refs", "to_kind", "to_id"},
	{"ref_classifications", "from_kind", "from_id"},
	{"ref_classifications", "to_kind", "to_id"},
	{"entity_edges", "from_kind", "from_id"},
	{"entity_edges", "to_kind", "to_id"},
	{"approvals", "entity_kind", "entity_id"},
	{"artifact_declarations", "entity_kind", "entity_id"},
	{"artifact_evidence", "entity_kind", "entity_id"},
	{"body_locks", "kind", "subject_id"},
	{"body_lock_sessions", "kind", "subject_id"},
	{"state_log", "entity_kind", "entity_id"},
	{"ref_aliases", "to_kind", "to_id"},
}

// moveNode writes the node's new ref and records the old one as an alias.
func moveNode(tx *sql.Tx, now time.Time, n renameNode, project string, to parsedRef, eventID int64) error {
	ts := now.UTC().Truncate(time.Second)
	var err error
	switch n.kind {
	case "task":
		_, err = tx.Exec(`UPDATE tasks SET id = $2, project_id = $3, updated_at = $4,
		  milestone_id = CASE WHEN project_id = $3 THEN milestone_id END WHERE id = $1`, n.id, to.String(), project, ts)
	case "milestone":
		_, err = tx.Exec(`UPDATE milestones SET id = $2, project_id = $3, updated_at = $4 WHERE id = $1`, n.id, to.String(), project, ts)
	case "deliverable":
		_, err = tx.Exec(`UPDATE deliverables SET id = $2, project_id = $3, updated_at = $4 WHERE id = $1`, n.id, to.String(), project, ts)
	case "rule":
		_, err = tx.Exec(`UPDATE rules SET number = $2, project_id = $3, updated_at = $4 WHERE id = $1::bigint`, n.id, to.Number, project, ts)
	case "doc":
		_, err = tx.Exec(`UPDATE docs SET number = $2, project_id = $3, updated_at = $4 WHERE id = $1::bigint`, n.id, to.Number, project, ts)
	}
	if isUniqueViolation(err) {
		return fmt.Errorf("%s is taken: %w", to, ErrRefTaken)
	}
	if err != nil {
		return fmt.Errorf("rename %s to %s: %w", n.ref, to, err)
	}
	if n.kind == "rule" && n.project != project {
		if err := moveRuleTerms(tx, n, eventID); err != nil {
			return err
		}
	}
	id := n.id
	if n.kind == "task" || n.kind == "milestone" || n.kind == "deliverable" {
		id = to.String()
		for _, c := range idColumns {
			if _, err := tx.Exec(`UPDATE `+c.table+` SET `+c.id+` = $3 WHERE `+c.kind+` = $1 AND `+c.id+` = $2`,
				string(n.kind), n.id, id); err != nil {
				return fmt.Errorf("move %s.%s from %s to %s: %w", c.table, c.id, n.id, id, err)
			}
		}
		if n.kind == "deliverable" {
			if err := moveVersionRefs(tx, n.id, id); err != nil {
				return err
			}
		}
		if n.kind == "milestone" {
			if _, err := tx.Exec(`UPDATE project_documents SET milestone = $2 WHERE milestone = $1`, n.id, id); err != nil {
				return fmt.Errorf("move project documents of %s: %w", n.id, err)
			}
		}
	}
	var ev sql.NullInt64
	if eventID > 0 {
		ev = sql.NullInt64{Int64: eventID, Valid: true}
	}
	if _, err := tx.Exec(`INSERT INTO ref_aliases (old_ref, to_kind, to_id, event_id, created_at) VALUES ($1, $2, $3, $4, $5)`,
		n.ref.aliasKey(), string(n.kind), id, ev, ts); isUniqueViolationOn(err, "ref_aliases_pkey") {
		return fmt.Errorf("%s is already reserved: %w", n.ref, ErrRefTaken)
	} else if err != nil {
		return fmt.Errorf("reserve %s: %w", n.ref, err)
	}
	return nil
}

// moveVersionRefs moves the references that name one version of a deliverable
// (RevisionRef), which idColumns' exact match does not reach: the edges
// between versions, and the impact questions other deliverables hold about it.
func moveVersionRefs(tx *sql.Tx, from, to string) error {
	for _, q := range []string{
		`UPDATE entity_edges SET from_id = $2 || substr(from_id, length($1) + 1)
		  WHERE from_kind = 'deliverable' AND starts_with(from_id, $1 || '@')`,
		`UPDATE entity_edges SET to_id = $2 || substr(to_id, length($1) + 1)
		  WHERE to_kind = 'deliverable' AND starts_with(to_id, $1 || '@')`,
		`UPDATE approvals SET subject_revision = replace(subject_revision, '+' || $1 || '@', '+' || $2 || '@')
		  WHERE review_kind = 'impact' AND entity_kind = 'deliverable' AND strpos(subject_revision, '+' || $1 || '@') > 0`,
	} {
		if _, err := tx.Exec(q, from, to); err != nil {
			return fmt.Errorf("move version references of %s to %s: %w", from, to, err)
		}
	}
	return nil
}

// moveArrangedRules moves every rule a spec arranges into the spec's new
// project, each with the next rule number there (WL-REQ-1945).
func moveArrangedRules(tx *sql.Tx, now time.Time, doc renameNode, project, key string, eventID int64) ([]model.RefRename, error) {
	rows, err := tx.Query(`SELECT DISTINCT `+ruleRefSQL("p", "r")+`, r.id FROM doc_rules a
	  JOIN rules r ON r.id = a.rule_id JOIN projects p ON p.id = r.project_id
	 WHERE a.doc_id = $1::bigint AND r.project_id <> $2 ORDER BY r.id`, doc.id, project)
	if err != nil {
		return nil, fmt.Errorf("read rules of %s: %w", doc.ref, err)
	}
	refs, err := collectRows(rows, "read rules of doc", func(r rowScanner) (string, error) {
		var ref string
		var id int64
		return ref, r.Scan(&ref, &id)
	})
	if err != nil {
		return nil, err
	}
	var out []model.RefRename
	for _, ref := range refs {
		n, err := lookupRenameNode(tx, ref)
		if err != nil {
			return nil, err
		}
		num, err := allocate(tx, n, project)
		if err != nil {
			return nil, err
		}
		to := targetRef(n, key, num)
		if err := moveNode(tx, now, n, project, to, eventID); err != nil {
			return nil, err
		}
		out = append(out, model.RefRename{Kind: "rule", From: n.ref.String(), To: to.String()})
	}
	return out, nil
}

// citationPattern is a POSIX regexp matching any text that may cite one of
// renames: a superset, since inlineref.Rename decides. It covers the ref, a
// URL path spelling it (/projects/WL/rule/15) and a #rule-<n> fragment.
func citationPattern(renames inlineref.Renames) string {
	var alts []string
	for from := range renames {
		p, ok := parseRenameRef(from)
		if !ok {
			continue
		}
		num := strconv.FormatInt(p.Number, 10)
		alts = append(alts, `\m`+p.Key+`[-/]([A-Za-z]+[-/])?`+num+`\M`)
		if p.kind() == "rule" {
			alts = append(alts, `#rule-`+num+`\M`)
		}
	}
	slices.Sort(alts)
	return strings.Join(alts, "|")
}

// plainColumns are the Markdown and prose columns rewritten in place
// (WL-REQ-1947). Task, doc and rule text go through their own writers.
var plainColumns = []struct{ table, label, column string }{
	{"tasks", "id", "delete_justification"},
	{"task_instructions", "task_id", "body"},
	{"doc_sections", "anchor", "heading"},
	{"doc_rules", "slug", "heading"},
	{"milestones", "id", "title"},
	{"deliverables", "id", "description"},
	{"decisions", "id::text", "question"},
	{"decisions", "id::text", "context"},
	{"review_messages", "id::text", "body"},
	{"review_rounds", "review_id::text || '/' || round", "overall_note"},
	{"review_threads", "id::text", "anchor_text"},
	{"review_threads", "id::text", "quote"},
	{"approvals", "id::text", "note"},
	{"ideas", "id::text", "title"},
	{"ideas", "id::text", "body"},
	{"idea_findings", "id::text", "summary"},
	{"projects", "key", "decision_title"},
	{"projects", "key", "focus_note"},
}

// rewriteCitations rewrites every citation of renames in the backbone's
// current text (WL-REQ-1947) and reports each field it changed. A
// superseded or withdrawn doc or rule is history, like an earlier version,
// and keeps the old ref, which its alias resolves. Docs go
// before rules, so a draft spec is re-rendered over its rules' old text and
// the rules then take their own new versions.
func rewriteCitations(tx *sql.Tx, now time.Time, renames inlineref.Renames, eventID int64) ([]model.RefRewrite, error) {
	pat := citationPattern(renames)
	out := []model.RefRewrite{}
	note := func(where, field string, n int) {
		if n > 0 {
			out = append(out, model.RefRewrite{Where: where, Field: field, Citations: n})
		}
	}

	// Docs: title and stored body.
	type docRow struct {
		id                             int64
		kind, status, ref, title, body string
	}
	rows, err := tx.Query(`SELECT d.id, d.kind, d.status, coalesce(`+docRefSQL("p", "d")+`, d.slug), d.title, d.body
	  FROM docs d JOIN projects p ON p.id = d.project_id
	 WHERE d.deleted_at IS NULL AND (d.kind = 'plan' OR d.status IN ('draft', 'accepted'))
	   AND (d.title ~ $1 OR d.body ~ $1) ORDER BY d.id`, pat)
	if err != nil {
		return nil, fmt.Errorf("find docs citing a renamed ref: %w", err)
	}
	docs, err := collectRows(rows, "find docs", func(r rowScanner) (docRow, error) {
		var d docRow
		return d, r.Scan(&d.id, &d.kind, &d.status, &d.ref, &d.title, &d.body)
	})
	if err != nil {
		return nil, err
	}
	for _, d := range docs {
		title, nt := inlineref.Rename(d.title, renames, nil)
		body, nb := inlineref.Rename(d.body, renames, nil)
		if nt+nb == 0 {
			continue
		}
		note(d.ref, "title", nt)
		note(d.ref, "body", nb)
		if err := writeDocText(tx, now, nil, d.id, d.kind, d.status, d.ref, d.title, d.body, title, body, eventID, false); err != nil {
			return nil, err
		}
	}

	// Rules: the current version's heading and body.
	type ruleRow struct {
		id                   int64
		project, status, ref string
		heading, body        string
		version              int
	}
	rows, err = tx.Query(`SELECT r.id, r.project_id, r.status, `+ruleRefSQL("p", "r")+`, v.heading, v.body, r.version
	  FROM rules r JOIN projects p ON p.id = r.project_id
	  JOIN rule_versions v ON v.rule_id = r.id AND v.version = r.version
	 WHERE r.status IN ('draft', 'accepted') AND (v.heading ~ $1 OR v.body ~ $1) ORDER BY r.id`, pat)
	if err != nil {
		return nil, fmt.Errorf("find rules citing a renamed ref: %w", err)
	}
	rules, err := collectRows(rows, "find rules", func(r rowScanner) (ruleRow, error) {
		var c ruleRow
		return c, r.Scan(&c.id, &c.project, &c.status, &c.ref, &c.heading, &c.body, &c.version)
	})
	if err != nil {
		return nil, err
	}
	for _, c := range rules {
		heading, nh := inlineref.Rename(c.heading, renames, nil)
		body, nb := inlineref.Rename(c.body, renames, nil)
		if nh+nb == 0 {
			continue
		}
		note(c.ref, "heading", nh)
		note(c.ref, "body", nb)
		if err := writeRuleText(tx, c.project, c.id, heading, body, eventID, false); err != nil {
			return nil, err
		}
	}

	// Tasks: title and body.
	type taskRow struct{ id, title, body string }
	rows, err = tx.Query(`SELECT id, title, coalesce(body, '') FROM tasks WHERE title ~ $1 OR body ~ $1 ORDER BY id`, pat)
	if err != nil {
		return nil, fmt.Errorf("find tasks citing a renamed ref: %w", err)
	}
	tasks, err := collectRows(rows, "find tasks", func(r rowScanner) (taskRow, error) {
		var t taskRow
		return t, r.Scan(&t.id, &t.title, &t.body)
	})
	if err != nil {
		return nil, err
	}
	for _, t := range tasks {
		title, nt := inlineref.Rename(t.title, renames, nil)
		body, nb := inlineref.Rename(t.body, renames, nil)
		if nt+nb == 0 {
			continue
		}
		note(t.id, "title", nt)
		note(t.id, "body", nb)
		mt, mb := model.Markdown(title), model.Markdown(body)
		if err := writeTaskFields(tx, now, t.id, &mt, &mb, nil, nil, nil, nil, nil, nil, nil, nil); err != nil {
			return nil, fmt.Errorf("rewrite %s: %w", t.id, err)
		}
	}

	// Everything else is rewritten where it stands.
	for _, c := range plainColumns {
		rows, err := tx.Query(`SELECT ctid::text, `+c.label+`, `+c.column+` FROM `+c.table+` WHERE `+c.column+` ~ $1`, pat)
		if err != nil {
			return nil, fmt.Errorf("find %s.%s citing a renamed ref: %w", c.table, c.column, err)
		}
		type cell struct{ ctid, label, text string }
		cells, err := collectRows(rows, "find "+c.table, func(r rowScanner) (cell, error) {
			var x cell
			return x, r.Scan(&x.ctid, &x.label, &x.text)
		})
		if err != nil {
			return nil, err
		}
		for _, x := range cells {
			text, k := inlineref.Rename(x.text, renames, nil)
			if k == 0 {
				continue
			}
			note(c.table+" "+x.label, c.column, k)
			if _, err := tx.Exec(`UPDATE `+c.table+` SET `+c.column+` = $2 WHERE ctid = $1::tid`, x.ctid, text); err != nil {
				return nil, fmt.Errorf("rewrite %s.%s: %w", c.table, c.column, err)
			}
		}
	}
	return out, nil
}

// renamedTo is the current ref of the node an old ref of kind was renamed
// away from (WL-RULE-1946); ok is false when it never was.
func (s *Store) renamedTo(ctx context.Context, kind model.NodeKind, ref string) (string, bool) {
	var to string
	err := s.Tx(ctx, func(tx *sql.Tx) error {
		k, id, ok, err := aliasTarget(tx, ref)
		if err != nil || !ok || k != kind {
			return sql.ErrNoRows
		}
		to, err = currentRef(tx, k, id)
		return err
	})
	return to, err == nil && to != ""
}

// foundOrAlias is found, falling back to the node a renamed ref now names.
func foundOrAlias(tx *sql.Tx, kind model.NodeKind, ref, id string, err error) (resolved, bool, error) {
	if errors.Is(err, sql.ErrNoRows) {
		k, to, ok, aerr := aliasTarget(tx, ref)
		if aerr != nil {
			return resolved{}, false, aerr
		}
		if ok && k == kind {
			return resolved{kind: kind, id: to}, true, nil
		}
	}
	return found(kind, id, err)
}
