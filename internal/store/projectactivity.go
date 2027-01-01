// projectactivity.go reads what the project Activity page needs beside the
// events themselves: the current names of the entities event attribution
// found, the people involved, and the task changes each event recorded.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/sunstoneinstitute/worklode/internal/designdoc"
	"github.com/sunstoneinstitute/worklode/internal/model"
)

// ActivityNames is what each entity named by a batch of attributed events is
// called today. Tasks and Ideas are keyed by id, Docs by row id in decimal,
// Rules by ref. An entity missing here is one attribution did not resolve.
type ActivityNames struct {
	Tasks map[string]model.Task // id, project, kind, title, created by and tombstone only
	Docs  map[string]model.Doc  // id, project, key, kind, number, title and tombstone only
	Rules map[string]string     // ref to heading
	Ideas map[string]string     // id to title
	Keys  map[string]string     // project id to key
}

// ActivityNames reads the names behind attrs, each entity kind at most once.
func (s *Store) ActivityNames(ctx context.Context, attrs []model.EventAttribution) (*ActivityNames, error) {
	var taskIDs, ideaIDs, ruleKeys []string
	var docIDs, ruleNumbers []int64
	for _, a := range attrs {
		switch a.Kind {
		case model.EventEntityTask:
			taskIDs = append(taskIDs, a.ID)
			for _, t := range a.Tasks {
				taskIDs = append(taskIDs, t.ID)
			}
		case model.EventEntityDoc:
			if id, err := strconv.ParseInt(a.ID, 10, 64); err == nil {
				docIDs = append(docIDs, id)
			}
		case model.EventEntityRule:
			if r, ok := designdoc.ParseRuleRef(a.ID); ok {
				ruleKeys, ruleNumbers = append(ruleKeys, r.Key), append(ruleNumbers, r.Number)
			}
		case model.EventEntityIdea:
			ideaIDs = append(ideaIDs, a.ID)
		}
	}
	out := &ActivityNames{
		Tasks: map[string]model.Task{}, Docs: map[string]model.Doc{},
		Rules: map[string]string{}, Ideas: map[string]string{}, Keys: map[string]string{},
	}
	each := func(what, query string, scan func(rowScanner) error, args ...any) error {
		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("activity names: %s: %w", what, err)
		}
		defer rows.Close()
		for rows.Next() {
			if err := scan(rows); err != nil {
				return fmt.Errorf("activity names: scan %s: %w", what, err)
			}
		}
		return rows.Err()
	}
	if len(taskIDs) > 0 {
		if err := each("tasks", `
SELECT t.id, t.project_id, p.key, t.kind, t.title, COALESCE(t.created_by, ''),
       t.deleted_at, t.deleted_by, t.delete_justification
  FROM tasks t JOIN projects p ON p.id = t.project_id WHERE t.id = ANY($1)`,
			func(r rowScanner) error {
				var t model.Task
				var key string
				var deletedAt sql.NullTime
				var deletedBy, justification sql.NullString
				err := r.Scan(&t.ID, &t.Project, &key, &t.Kind, &t.Title, &t.CreatedBy, &deletedAt, &deletedBy, &justification)
				t.Tombstone = tombstoneFrom(deletedAt, deletedBy, justification)
				out.Tasks[t.ID], out.Keys[t.Project] = t, key
				return err
			}, taskIDs); err != nil {
			return nil, err
		}
	}
	if len(docIDs) > 0 {
		if err := each("docs", `
SELECT d.id, d.project_id, p.key, d.kind, d.number, d.title,
       d.deleted_at, d.deleted_by, d.delete_justification
  FROM docs d JOIN projects p ON p.id = d.project_id WHERE d.id = ANY($1)`,
			func(r rowScanner) error {
				var d model.Doc
				var deletedAt sql.NullTime
				var deletedBy, justification sql.NullString
				err := r.Scan(&d.ID, &d.Project, &d.ProjectKey, &d.Kind, &d.Number, &d.Title, &deletedAt, &deletedBy, &justification)
				d.Tombstone = tombstoneFrom(deletedAt, deletedBy, justification)
				out.Docs[strconv.FormatInt(d.ID, 10)], out.Keys[d.Project] = d, d.ProjectKey
				return err
			}, docIDs); err != nil {
			return nil, err
		}
	}
	if len(ruleKeys) > 0 {
		if err := each("rules", `
SELECT `+ruleRefSQL("p", "r")+`, v.heading
  FROM rules r JOIN projects p ON p.id = r.project_id
  JOIN rule_versions v ON v.rule_id = r.id AND v.version = r.version
 WHERE (p.key, r.number) IN (SELECT * FROM unnest($1::text[], $2::bigint[]))`,
			func(r rowScanner) error {
				var ref, heading string
				err := r.Scan(&ref, &heading)
				out.Rules[ref] = heading
				return err
			}, ruleKeys, ruleNumbers); err != nil {
			return nil, err
		}
	}
	if len(ideaIDs) > 0 {
		if err := each("ideas", `SELECT id, title FROM ideas WHERE id = ANY($1)`,
			func(r rowScanner) error {
				var id, title string
				err := r.Scan(&id, &title)
				out.Ideas[id] = title
				return err
			}, ideaIDs); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ActorNamesByGitHubLogin maps each login, lower-cased, to the display name
// of the actor who carries it. A login nobody carries is absent.
func (s *Store) ActorNamesByGitHubLogin(ctx context.Context, logins []string) (map[string]string, error) {
	out := map[string]string{}
	if len(logins) == 0 {
		return out, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT lower(github_username), COALESCE(NULLIF(display_name, ''), id)
  FROM actors WHERE lower(github_username) IN (SELECT lower(l) FROM unnest($1::text[]) l)`, logins)
	if err != nil {
		return nil, fmt.Errorf("actor names by github login: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var login, name string
		if err := rows.Scan(&login, &name); err != nil {
			return nil, fmt.Errorf("actor names by github login: %w", err)
		}
		out[login] = name
	}
	return out, rows.Err()
}

// EventTaskChange is one task change an event recorded in the state log.
type EventTaskChange struct {
	EventID int64
	Task    string
	Change  json.RawMessage
}

// EventTaskChanges returns the task changes the given events recorded, in the
// order they were written.
func (s *Store) EventTaskChanges(ctx context.Context, eventIDs []int64) ([]EventTaskChange, error) {
	if len(eventIDs) == 0 {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT event_id, entity_id, change FROM state_log
 WHERE event_id = ANY($1) AND entity_kind = 'task' ORDER BY id`, eventIDs)
	if err != nil {
		return nil, fmt.Errorf("event task changes: %w", err)
	}
	return collectRows(rows, "event task changes", func(r rowScanner) (EventTaskChange, error) {
		var c EventTaskChange
		err := r.Scan(&c.EventID, &c.Task, &c.Change)
		return c, err
	})
}
