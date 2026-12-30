package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// Stand-ins for signoffs.go until wip/signoffs lands.

func requireOpenProject(tx *sql.Tx, projectID string) error {
	var closed sql.NullTime
	err := tx.QueryRow(`SELECT closed_at FROM projects WHERE id = $1 FOR UPDATE`, projectID).Scan(&closed)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("project %s: %w", projectID, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("lock project %s: %w", projectID, err)
	}
	if closed.Valid {
		return ErrProjectClosed
	}
	return nil
}

// PublishGates counts a version as signed off and reads "live" from evidence.
func PublishGates(q queryer, projectID string) ([]model.PublishGate, error) {
	rows, err := q.(rowQueryer).QueryContext(context.Background(), `
		SELECT d.id, d.name, coalesce(v.n, 0), EXISTS (
		    SELECT 1 FROM artifact_evidence e WHERE e.entity_kind = 'deliverable' AND e.entity_id = d.id
		       AND e.state IN ('published', 'updated') AND e.version = 'v' || v.n)
		  FROM deliverables d
		  LEFT JOIN (SELECT deliverable_id, max(n) AS n FROM deliverable_versions GROUP BY 1) v ON v.deliverable_id = d.id
		 WHERE d.project_id = $1 ORDER BY d.created_at, d.id`, projectID)
	if err != nil {
		return nil, err
	}
	return collectRows(rows, "publish gates", func(r rowScanner) (model.PublishGate, error) {
		g := model.PublishGate{Reasons: []string{}, SignOffs: []model.Approval{}, Impact: []model.Approval{}}
		var n int
		err := r.Scan(&g.Deliverable, &g.Name, &n, &g.Published)
		if n > 0 {
			g.Version, g.Allowed = fmt.Sprintf("v%d", n), true
		}
		return g, err
	})
}
