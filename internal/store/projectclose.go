// projectclose.go holds the end of an investigation: the act of closing it, and
// the check that keeps a closed one as it was. The check has three places, all
// of them shared: every event a person's act or a background rule records
// (refuseClosedProject), every new task (CreateTask), and the few writes on a
// project or a task that record no event (requireChangeable).

package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/kg/iri"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// CloseProject is the explicit act of ending an investigation, by its lead or
// their deputy (WL-REQ-1602, WL-REQ-1605): from External Distribution, with
// every deliverable live. It closes the Crew with it and keeps the roster, the
// credits and the whole trace. Every change to the project is refused
// afterwards, but for finishing or dropping a task that was still open; a
// question whether an approval still holds stays as open as it was. Callers
// reach it through RecordEvent with event type "project.closed".
//
// Errors: ErrNotFound for an unknown project; ErrProjectClosed when it is
// closed already; ErrProcess when it has no stages or cannot close from where
// it stands; ErrForbidden for anyone but the lead and the deputy;
// ErrInvalidInput when tasks or such questions are open and notes do not say
// what happens to them.
func CloseProject(tx *sql.Tx, now time.Time, projectID, notes, actor string, eventID int64) (*model.ProjectStage, error) {
	ctx := context.Background()
	if err := requireOpenProject(tx, projectID); err != nil {
		return nil, err
	}
	st, err := projectStage(ctx, tx, projectID)
	if err != nil {
		return nil, err
	}
	if !st.hasStages {
		return nil, plainly(ErrProcess, "%s", st.CloseBlocked)
	}
	if err := st.requireStageLead(actor, "close the project"); err != nil {
		return nil, err
	}
	if st.CloseBlocked != "" {
		return nil, plainly(ErrProcess, "%s", st.CloseBlocked)
	}
	notes = strings.TrimSpace(notes)
	if st.NeedsReason && notes == "" {
		return nil, plainly(ErrInvalidInput, "%s are still open, so say what happens to them. %s.", st.leftOpen, strings.Join(st.Unfinished, ". "))
	}

	// The Crew closes while the project is still open: its writers refuse a
	// closed one.
	if err := CloseCrew(tx, now, projectID, actor, eventID); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`UPDATE projects SET closed_at = $2, closed_by = $3 WHERE id = $1`,
		projectID, now.UTC(), actor); err != nil {
		return nil, fmt.Errorf("close project %s: %w", projectID, err)
	}
	if err := LogChange(tx, "project", projectID, eventID, map[string]any{
		"field": "closed", "old": false, "new": true, "reason": notes, "by": actor,
	}); err != nil {
		return nil, err
	}
	after, err := projectStage(ctx, tx, projectID)
	if err != nil {
		return nil, err
	}
	return &after.ProjectStage, nil
}

// closedSources are the event sources whose acts a closed project refuses:
// people, their tools and the rules that act for them. The signed reporters
// and the system's own upkeep state facts, and those are still recorded.
var closedSources = map[string]bool{"cli": true, "web": true, "watcher": true}

// closedAllows are the acts a closed project still takes on any of its tasks:
// letting go of a claim or keeping it until the task is finished, the record
// of an agent's session, and merging a pull request, which is how a task that
// has one is finished.
var closedAllows = map[string]bool{
	"lease.released":        true,
	"lease.renewed":         true,
	"lease.rebound":         true,
	"agent_session.started": true,
	"agent_session.ended":   true,
	"secrets_materialized":  true,
	"pr.merge_requested":    true,
	"pr.merge_result":       true,
}

// endsTask reports whether an act does nothing but finish or drop a task.
func endsTask(typ string, about map[string]any) bool {
	switch typ {
	case "task.completed", "task.done", "task.deployed_dev", "task.deployed_prod", "task.released", "task.abandoned":
		return true
	case "task.transition":
		return about["to"] == "abandoned"
	}
	return false
}

// refuseClosedProject refuses an act on a closed project with
// ErrProjectClosed. Every recorded act passes here before it changes anything,
// so a new kind of act is refused unless closedAllows or endsTask lets it
// through. The project is the one the event's payload names its subject in. An
// investigation's row stays locked until the act commits, ahead of every other
// row it locks, so an act and the close cannot pass each other; every other
// project is neither locked nor held up.
func refuseClosedProject(tx *sql.Tx, source, typ string, payload []byte) error {
	if !closedSources[source] || closedAllows[typ] {
		return nil
	}
	var about map[string]any
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	if dec.Decode(&about) != nil {
		return nil // an event about nothing in particular
	}
	var projects []string
	for _, s := range eventSubjects(typ, about) {
		id, err := subjectProject(tx, s)
		if err != nil {
			return err
		}
		if id != "" && !slices.Contains(projects, id) {
			projects = append(projects, id)
		}
	}
	slices.Sort(projects)
	for _, id := range projects {
		err := requireChangeable(tx, id)
		if errors.Is(err, ErrProjectClosed) && endsTask(typ, about) {
			err = requireUnfinished(tx, fmt.Sprint(about["task"]))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// refuseClosedAct is refuseClosedProject for an event being recorded, counted.
func (s *Store) refuseClosedAct(tx *sql.Tx, source, typ string, payload []byte) error {
	err := refuseClosedProject(tx, source, typ, payload)
	if errors.Is(err, ErrProjectClosed) {
		s.metrics.closedRefusal(source)
	}
	return err
}

// changeOpen runs one write that records no event, refused with
// ErrProjectClosed when the project subject belongs to is closed.
func (s *Store) changeOpen(ctx context.Context, subject eventSubject, write func(tx *sql.Tx) error) error {
	err := s.Tx(ctx, func(tx *sql.Tx) error {
		id, err := subjectProject(tx, subject)
		if err != nil {
			return err
		}
		if err := requireChangeable(tx, id); err != nil {
			return err
		}
		return write(tx)
	})
	if errors.Is(err, ErrProjectClosed) {
		s.metrics.closedRefusal("cli")
	}
	return err
}

// changeOpenRow is changeOpen for one statement on one row.
func (s *Store) changeOpenRow(ctx context.Context, subject eventSubject, query string, args ...any) (res sql.Result, err error) {
	err = s.changeOpen(ctx, subject, func(tx *sql.Tx) error {
		res, err = tx.ExecContext(ctx, query, args...)
		return err
	})
	return res, err
}

// requireChangeable refuses a closed investigation with ErrProjectClosed and
// locks an open one. It passes over every other project, and over an id that
// names none: the writer says so in its own words.
func requireChangeable(tx *sql.Tx, projectID string) error {
	if yes, err := isInvestigation(tx, projectID); err != nil || !yes {
		return err
	}
	return requireOpenProject(tx, projectID)
}

// isInvestigation reports whether a project follows the editorial path
// (HasStages); false for an id that names none.
func isInvestigation(tx *sql.Tx, projectID string) (bool, error) {
	f, err := lifecycleIdentity(context.Background(), tx, projectID)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil && f.HasStages(), err
}

// requireUnfinished refuses, for a closed project, a task that has ended.
func requireUnfinished(tx *sql.Tx, id string) error {
	var open bool
	err := tx.QueryRow(`SELECT NOT `+taskClosed("t")+` FROM tasks t WHERE t.id = $1 AND t.deleted_at IS NULL`, id).Scan(&open)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("state of task %s: %w", id, err)
	}
	if !open {
		return ErrProjectClosed
	}
	return nil
}

// eventSubject is one thing an act changes. kind says what id is: a ref, a
// rule's ref, a repo's name, or the id of a project, document, review, thread,
// approval or pull request.
type eventSubject struct{ kind, id string }

// eventSubjects reads what an act changes off its event's payload. What the
// act only points at, such as the task a new task follows up on, is not among
// them.
func eventSubjects(typ string, about map[string]any) []eventSubject {
	var out []eventSubject
	add := func(kind string, id any) {
		switch id.(type) {
		case string, json.Number:
			if s := fmt.Sprint(id); s != "" && s != "0" {
				out = append(out, eventSubject{kind, s})
			}
		}
	}
	add("project", about["project"])
	for _, key := range []string{"task", "to_task", "deliverable"} {
		add("ref", about[key])
	}
	for _, key := range []string{"doc", "wl:subject"} {
		if subject, ok := about[key].(string); !ok {
			add("doc", about[key])
		} else if strings.HasPrefix(subject, iri.CURIE(iri.Doc(""))) {
			add("doc iri", subject)
		}
	}
	add("review", about["review"])
	add("thread", about["thread"])
	add("approval", about["approval_id"])
	if id, ok := about["entity_id"].(string); ok {
		out = append(out, approvalSubject(about["entity_kind"], id))
	}
	request, _ := about["request"].(map[string]any)
	add("project", request["project"])
	switch typ {
	case "review.opened":
		add("ref", request["task"])
	case "task.edge_added", "task.edge_removed":
		add("ref", about["from"])
	case "rule.linked", "rule.unlinked":
		add("rule", about["from"])
	case "rule.superseded":
		// Each side is a rule, or a section of a document that holds one.
		entries, _ := about["entries"].([]any)
		for _, entry := range entries {
			line, _ := entry.(map[string]any)
			successors, _ := line["new"].([]any)
			for _, ref := range append(successors, line["old"]) {
				add("rule", ref)
				add("ref", ref)
			}
		}
	case "reference.created":
		if about["from_kind"] == "project" {
			add("project", about["from"])
		} else {
			add("ref", about["from"])
		}
	case "ref.renamed":
		add("ref", about["from"])
		add("ref", about["to"])
	}
	if strings.HasPrefix(typ, "rule.") {
		add("rule", about["rule"])
		rules, _ := about["rules"].([]any)
		for _, ref := range rules {
			add("rule", ref)
		}
	}
	return out
}

// approvalSubject is what an approval is about, from its entity_kind and
// entity_id.
func approvalSubject(kind any, id string) eventSubject {
	switch kind {
	case "doc":
		return eventSubject{"doc", strings.TrimPrefix(id, "doc:")}
	case "pr":
		return eventSubject{"pr", id}
	}
	return eventSubject{"ref", id}
}

// subjectProjectSQL finds the project of an eventSubject, by kind. A ref opens
// with its project's key, which never changes.
var subjectProjectSQL = map[string]string{
	"project": `SELECT id FROM projects WHERE id = $1 OR key = $1 ORDER BY id = $1 DESC LIMIT 1`,
	"ref":     `SELECT id FROM projects WHERE key = upper(split_part($1, '-', 1))`,
	"rule":    `SELECT project_id FROM rules WHERE id = $1::bigint`,
	"doc":     `SELECT project_id FROM docs WHERE id = $1::bigint`,
	"doc iri": `SELECT project_id FROM docs WHERE ` + docIRIExpr + ` = $1`,
	"pr": `SELECT t.project_id FROM github_pull_requests JOIN tasks t ON t.id = task_id
	        WHERE ` + prEntityIDSQL + ` = $1`,
	"review": `SELECT coalesce(t.project_id, d.project_id, r.project_id)
	             FROM reviews v LEFT JOIN tasks t ON t.id = v.task_id
	             LEFT JOIN docs d ON d.id = v.doc_id LEFT JOIN rules r ON r.id = v.rule_id
	            WHERE v.id = $1::bigint`,
	"repo": `SELECT project_id FROM project_repos WHERE repo = $1`,
	"thread": `SELECT coalesce(t.project_id, d.project_id, r.project_id)
	             FROM review_threads h LEFT JOIN reviews v ON v.id = h.review_id
	             LEFT JOIN tasks t ON t.id = coalesce(h.task_id, v.task_id)
	             LEFT JOIN docs d ON d.id = coalesce(h.doc_id, v.doc_id)
	             LEFT JOIN rules r ON r.id = coalesce(h.rule_id, v.rule_id)
	            WHERE h.id = $1::bigint`,
}

// subjectProject is the project a subject belongs to, "" when it names none.
func subjectProject(tx *sql.Tx, s eventSubject) (string, error) {
	if s.kind == "approval" {
		var kind, id string
		err := tx.QueryRow(`SELECT entity_kind, entity_id FROM approvals WHERE id = $1::bigint`, s.id).Scan(&kind, &id)
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		if err != nil {
			return "", fmt.Errorf("subject of approval: %w", err)
		}
		s = approvalSubject(kind, id)
	}
	if s.kind == "rule" {
		// A rule can be changed by a ref it had in another project.
		ref, ok := designdoc.ParseRuleRef(s.id)
		if !ok {
			return "", nil
		}
		id, err := RuleIDByRef(tx, ref.Key, ref.Number)
		if errors.Is(err, ErrNotFound) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		s.id = strconv.FormatInt(id, 10)
	}
	query := subjectProjectSQL[s.kind]
	if strings.Contains(query, "$1::bigint") {
		if _, err := strconv.ParseInt(s.id, 10, 64); err != nil {
			return "", nil // no such row; the writer says so
		}
	}
	var id sql.NullString
	err := tx.QueryRow(query, s.id).Scan(&id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("project of %s %s: %w", s.kind, s.id, err)
	}
	return id.String, nil
}
