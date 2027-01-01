// projectclose.go finds the project that what an act changes belongs to.

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// eventSubject is one thing an act changes. kind says what id is: a ref, or
// the id of a project, document or pull request.
type eventSubject struct{ kind, id string }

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
	"doc":     `SELECT project_id FROM docs WHERE id = $1::bigint`,
	"pr": `SELECT t.project_id FROM github_pull_requests JOIN tasks t ON t.id = task_id
	        WHERE ` + prEntityIDSQL + ` = $1`,
}

// subjectProject is the project a subject belongs to, "" when it names none.
func subjectProject(tx *sql.Tx, s eventSubject) (string, error) {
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

// isInvestigation reports whether a project follows the editorial path
// (HasStages); false for an id that names none.
func isInvestigation(tx *sql.Tx, projectID string) (bool, error) {
	f, err := lifecycleIdentity(context.Background(), tx, projectID)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return err == nil && f.HasStages(), err
}
