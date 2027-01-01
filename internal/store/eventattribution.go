// eventattribution.go is event attribution (WL-REQ-1916): the one resolver
// that says which entity, and which project, each event in the log is about.
// Stream filters and event visibility (WL-RULE-1918) read its result, so no
// event reader keeps a resolution of its own.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// eventKey is the one entity an event's payload names, before it is looked
// up: the kind, and the id in the form the payload wrote it.
type eventKey struct {
	kind   string
	ids    []string // task ids ("task" is one, "tasks" any number), rule refs, or the idea or project id
	many   bool     // the ids came from "tasks", or a "rules" beside "rule"
	docID  int64
	docIRI string
}

// readEventKey applies WL-REQ-1916's key order to one payload. A key counts
// as present only when it decodes to a non-empty value of its expected type,
// so a producer that uses one of these names for something else cannot hide
// a later key. A payload that is not a JSON object names nothing.
func readEventKey(payload []byte) eventKey {
	var f map[string]json.RawMessage
	if json.Unmarshal(payload, &f) != nil {
		return eventKey{}
	}
	str := func(k string) string {
		var s string
		_ = json.Unmarshal(f[k], &s)
		return s
	}
	if id := str("task"); id != "" {
		return eventKey{kind: model.EventEntityTask, ids: []string{id}}
	}
	var tasks []string
	if json.Unmarshal(f["tasks"], &tasks) == nil && len(tasks) > 0 {
		return eventKey{kind: model.EventEntityTask, ids: tasks, many: true}
	}
	// "doc" is a row id in a document mutation's payload and the document's
	// IRI in the events minted about one; the typed WL-RULE-179 events name
	// their document in "wl:subject" only.
	var docID int64
	if json.Unmarshal(f["doc"], &docID) == nil && docID != 0 {
		return eventKey{kind: model.EventEntityDoc, docID: docID}
	}
	if iri := str("doc"); iri != "" {
		return eventKey{kind: model.EventEntityDoc, docIRI: iri}
	}
	if iri := str("wl:subject"); iri != "" {
		return eventKey{kind: model.EventEntityDoc, docIRI: iri}
	}
	if id := str("rule"); id != "" {
		// An event about several rules is attributed to its "rule", and names
		// them all in "rules".
		var rules []string
		if json.Unmarshal(f["rules"], &rules) != nil || len(rules) == 0 {
			return eventKey{kind: model.EventEntityRule, ids: []string{id}}
		}
		ids := append([]string{id}, slices.DeleteFunc(rules, func(r string) bool { return r == id })...)
		return eventKey{kind: model.EventEntityRule, ids: ids, many: true}
	}
	for _, kind := range []string{model.EventEntityIdea, model.EventEntityProject} {
		if id := str(kind); id != "" {
			return eventKey{kind: kind, ids: []string{id}}
		}
	}
	return eventKey{}
}

// projectSubjects lists what the events of a project can name, each in the form
// the SQL function event_subjects gives it: one branch for each of readEventKey's
// kinds, matched the way the readers below do. project is an SQL
// expression.
func projectSubjects(project string) string {
	return `SELECT 'task:' || id FROM tasks WHERE project_id = ` + project + `
		UNION ALL SELECT 'doc:' || id FROM docs WHERE project_id = ` + project + `
		UNION ALL SELECT 'doc:' || ` + docIRIExpr + ` FROM docs WHERE project_id = ` + project + `
		UNION ALL SELECT 'rule:' || p.key || '-' || r.number FROM rules r JOIN projects p ON p.id = r.project_id WHERE p.id = ` + project + `
		UNION ALL SELECT 'idea:' || i.id FROM ideas i JOIN tasks t ON t.id = i.task WHERE t.project_id = ` + project + `
		UNION ALL SELECT 'project:' || ` + project + `::text`
}

// AttributeEventToApproval adds to the event of an act on an approval which
// project it is in, the task or document that is up for approval, and that
// thing as people call it. A pull request goes by its task. Like
// MergeEventPayload it is only for the apply callback of that event.
func AttributeEventToApproval(tx *sql.Tx, eventID, approvalID int64) error {
	var project, entityKind, reviewKind, entityID, title, task string
	var doc int64
	if err := tx.QueryRow(
		`SELECT coalesce(`+approvalProjectID+`, ''), a.entity_kind, a.review_kind, a.entity_id, coalesce(`+approvalEntityTitle+`, ''),
		        coalesce(t.id, tk.id, ''), coalesce(d.id, 0)
		   FROM approvals a `+approvalEntityJoins+` WHERE a.id = $1`,
		approvalID).Scan(&project, &entityKind, &reviewKind, &entityID, &title, &task, &doc); err != nil {
		return fmt.Errorf("what approval %d is about: %w", approvalID, err)
	}
	fields := map[string]any{
		"approval_id": approvalID,
		"project":     project, "entity_kind": entityKind, "entity_id": entityID, "review_kind": reviewKind, "title": title,
	}
	if task != "" {
		fields["task"] = task
	}
	if doc != 0 {
		fields["doc"] = doc
	}
	return MergeEventPayload(tx, eventID, fields)
}

// AttributeEventToDeliverable is AttributeEventToApproval for the event of an
// act on a deliverable.
func AttributeEventToDeliverable(tx *sql.Tx, eventID int64, id string) error {
	var project, name string
	if err := tx.QueryRow(`SELECT project_id, name FROM deliverables WHERE id = $1`, id).Scan(&project, &name); err != nil {
		return fmt.Errorf("project of deliverable %s: %w", id, err)
	}
	return MergeEventPayload(tx, eventID, map[string]any{"project": project, "name": name})
}

// AttributeEvents returns one attribution per event, in the order given
// (WL-REQ-1916). It reads each entity kind at most once for the whole batch.
// An event whose payload names none of the keys, or names an entity that no
// longer exists, gets the zero attribution: unattributed. A deleted task or
// document still exists: its row is only hidden from lists, and its events stay
// (WL-REQ-1601).
func (s *Store) AttributeEvents(ctx context.Context, events []Event) ([]model.EventAttribution, error) {
	keys := make([]eventKey, len(events))
	var taskIDs, docIRIs, ruleRefs, ideaIDs, projectIDs []string
	var docIDs []int64
	for i, e := range events {
		k := readEventKey(e.Payload)
		keys[i] = k
		switch k.kind {
		case model.EventEntityTask:
			taskIDs = append(taskIDs, k.ids...)
		case model.EventEntityDoc:
			if k.docIRI != "" {
				docIRIs = append(docIRIs, k.docIRI)
			} else {
				docIDs = append(docIDs, k.docID)
			}
		case model.EventEntityRule:
			ruleRefs = append(ruleRefs, k.ids...)
		case model.EventEntityIdea:
			ideaIDs = append(ideaIDs, k.ids...)
		case model.EventEntityProject:
			projectIDs = append(projectIDs, k.ids...)
		}
	}

	tasks, err := s.attributionTasks(ctx, taskIDs)
	if err != nil {
		return nil, err
	}
	docsByID, docsByIRI, err := s.attributionDocs(ctx, docIDs, docIRIs)
	if err != nil {
		return nil, err
	}
	rules, err := s.attributionRules(ctx, ruleRefs)
	if err != nil {
		return nil, err
	}
	ideas, err := s.attributionIdeas(ctx, ideaIDs)
	if err != nil {
		return nil, err
	}
	projects, err := s.attributionProjects(ctx, projectIDs)
	if err != nil {
		return nil, err
	}

	out := make([]model.EventAttribution, len(events))
	for i, k := range keys {
		var a model.EventAttribution
		switch k.kind {
		case model.EventEntityTask:
			for _, id := range k.ids {
				if t, ok := tasks[id]; ok {
					a.Tasks = append(a.Tasks, t)
				}
			}
			if len(a.Tasks) > 0 {
				first := a.Tasks[0]
				a.Kind, a.ID, a.Project, a.State = k.kind, first.ID, first.Project, first.State
			}
			if !k.many {
				a.Tasks = nil
			}
		case model.EventEntityDoc:
			d, ok := docsByID[k.docID]
			if k.docIRI != "" {
				d, ok = docsByIRI[k.docIRI]
			}
			if ok {
				a = model.EventAttribution{Kind: k.kind, ID: strconv.FormatInt(d.id, 10), Project: d.project}
			}
		case model.EventEntityRule:
			for _, id := range k.ids {
				if r, ok := rules[id]; ok {
					a.Rules = append(a.Rules, model.EventRule{ID: r.ref, Project: r.project})
				}
			}
			if len(a.Rules) > 0 {
				a.Kind, a.ID, a.Project = k.kind, a.Rules[0].ID, a.Rules[0].Project
			}
			if !k.many {
				a.Rules = nil
			}
		case model.EventEntityIdea:
			if project, ok := ideas[k.ids[0]]; ok {
				a = model.EventAttribution{Kind: k.kind, ID: k.ids[0], Project: project}
			}
		case model.EventEntityProject:
			if projects[k.ids[0]] {
				a = model.EventAttribution{Kind: k.kind, ID: k.ids[0], Project: k.ids[0]}
			}
		}
		out[i] = a
	}
	return out, nil
}

func (s *Store) attributionTasks(ctx context.Context, ids []string) (map[string]model.EventTask, error) {
	out := map[string]model.EventTask{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT id, project_id, state FROM tasks WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("attribute event tasks: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var t model.EventTask
		if err := rows.Scan(&t.ID, &t.Project, &t.State); err != nil {
			return nil, fmt.Errorf("scan event task: %w", err)
		}
		out[t.ID] = t
	}
	return out, rows.Err()
}

type attributedDoc struct {
	id      int64
	project string
}

// attributionDocs reads every document the batch names, by row id or by
// subject IRI, in one query. A live document can carry the number, so the IRI,
// of a deleted one: the live one comes last and has it.
func (s *Store) attributionDocs(ctx context.Context, ids []int64, iris []string) (map[int64]attributedDoc, map[string]attributedDoc, error) {
	byID, byIRI := map[int64]attributedDoc{}, map[string]attributedDoc{}
	if len(ids) == 0 && len(iris) == 0 {
		return byID, byIRI, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT id, project_id, `+docIRIExpr+` FROM docs
 WHERE id = ANY($1) OR `+docIRIExpr+` = ANY($2)
 ORDER BY deleted_at NULLS LAST`, ids, iris)
	if err != nil {
		return nil, nil, fmt.Errorf("attribute event docs: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var d attributedDoc
		var iri string
		if err := rows.Scan(&d.id, &d.project, &iri); err != nil {
			return nil, nil, fmt.Errorf("scan event doc: %w", err)
		}
		byID[d.id], byIRI[iri] = d, d
	}
	return byID, byIRI, rows.Err()
}

type attributedRule struct {
	ref, project string
}

// attributionRules resolves rule refs such as WL-REQ-12 to their canonical ref and
// project, keyed by the ref as the payload wrote it. A ref that does not
// parse names no rule.
func (s *Store) attributionRules(ctx context.Context, refs []string) (map[string]attributedRule, error) {
	out := map[string]attributedRule{}
	keys, numbers, asWritten := parseRuleRefs(refs)
	if len(keys) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT p.key, r.number, `+ruleRefSQL("p", "r")+`, r.project_id
  FROM rules r JOIN projects p ON p.id = r.project_id
 WHERE (p.key, r.number) IN (SELECT * FROM unnest($1::text[], $2::bigint[]))`, keys, numbers)
	if err != nil {
		return nil, fmt.Errorf("attribute event rules: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key designdoc.RuleRef
		var r attributedRule
		if err := rows.Scan(&key.Key, &key.Number, &r.ref, &r.project); err != nil {
			return nil, fmt.Errorf("scan event rule: %w", err)
		}
		for _, ref := range asWritten[key] {
			out[ref] = r
		}
	}
	return out, rows.Err()
}

// parseRuleRefs splits rule refs into the project keys and numbers a query
// unnests, and says which refs named each rule. A ref that does not parse is
// left out.
func parseRuleRefs(refs []string) (keys []string, numbers []int64, asWritten map[designdoc.RuleRef][]string) {
	asWritten = map[designdoc.RuleRef][]string{}
	for _, ref := range refs {
		r, ok := designdoc.ParseRuleRef(ref)
		if !ok {
			continue
		}
		keys, numbers = append(keys, r.Key), append(numbers, r.Number)
		asWritten[r] = append(asWritten[r], ref)
	}
	return keys, numbers, asWritten
}

// attributionIdeas maps each live idea to its project: its intake task's
// project once shared, "" while private.
func (s *Store) attributionIdeas(ctx context.Context, ids []string) (map[string]string, error) {
	out := map[string]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT i.id, COALESCE(t.project_id, '')
  FROM ideas i LEFT JOIN tasks t ON t.id = i.task
 WHERE i.id = ANY($1) AND i.deleted_at IS NULL`, ids)
	if err != nil {
		return nil, fmt.Errorf("attribute event ideas: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, project string
		if err := rows.Scan(&id, &project); err != nil {
			return nil, fmt.Errorf("scan event idea: %w", err)
		}
		out[id] = project
	}
	return out, rows.Err()
}

func (s *Store) attributionProjects(ctx context.Context, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM projects WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("attribute event projects: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan event project: %w", err)
		}
		out[id] = true
	}
	return out, rows.Err()
}
