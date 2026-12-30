package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// CloseProject is the explicit act of ending an investigation, by its lead or
// their deputy (WL-REQ-1602, WL-REQ-1605): from External Distribution, with
// every deliverable live. It closes the Crew with it and keeps the roster, the
// credits and the whole trace. Everything the editorial path writes is refused
// afterwards. Callers reach it through RecordEvent with event type
// "project.closed".
//
// Errors: ErrNotFound for an unknown project; ErrProjectClosed when it is
// closed already; ErrProcess when it has no stages or cannot close from where
// it stands; ErrForbidden for anyone but the lead and the deputy;
// ErrInvalidInput when tasks are open and notes do not say what happens to them.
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
	if len(st.openTasks) > 0 && notes == "" {
		return nil, plainly(ErrInvalidInput, "tasks are still open, so say what happens to them. %s.", strings.Join(st.openTasks, ". "))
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
