// intakelist.go reads many ideas at once: those that wait for the role that
// sent them back (WL-REQ-1609).
package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// endedStates is deliveredStateSet as an SQL list.
var endedStates = ` ('` + strings.Join(slices.Sorted(maps.Keys(deliveredStateSet)), `', '`) + `')`

// IdeaSentBack is one idea that waits for the role that sent it back, as the
// inbox shows it.
type IdeaSentBack struct {
	Task string
	Idea string
	Role string // the login group that takes the next step
}

// intakeSentBackFrom selects the ideas at step refused (refusedSignOff) for
// ListIdeasSentBack and HasInboxItems, so the inbox and its indicator agree.
// r.required_role is the role each one waits for.
var intakeSentBackFrom = `
	FROM tasks t JOIN ideas i ON i.task = t.id
	JOIN LATERAL (SELECT a.required_role FROM approvals a
		WHERE a.entity_kind = 'task' AND a.entity_id = i.task AND a.lane LIKE 'editorial/%'
		  AND a.state IN ('rejected', 'changes_requested')
		ORDER BY a.resolved_at DESC, a.id DESC LIMIT 1) r ON true
	WHERE i.deleted_at IS NULL AND t.deleted_at IS NULL AND t.state NOT IN` + endedStates + `
	  AND NOT EXISTS (SELECT 1 FROM approvals a WHERE a.entity_kind = 'task' AND a.entity_id = i.task
		AND a.lane LIKE 'editorial/%' AND a.state = 'awaiting')
	  AND NOT EXISTS (SELECT 1 FROM decisions d WHERE d.task_id = i.task AND d."group" IN ('gate1', 'gate2') AND d.answer IS NULL)`

// ListIdeasSentBack returns the ideas that wait for the role that sent them
// back.
func (s *Store) ListIdeasSentBack(ctx context.Context) ([]IdeaSentBack, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT i.task, i.id, r.required_role`+intakeSentBackFrom+` ORDER BY i.task`)
	if err != nil {
		return nil, fmt.Errorf("list ideas sent back: %w", err)
	}
	return collectRows(rows, "list ideas sent back", func(r rowScanner) (IdeaSentBack, error) {
		var i IdeaSentBack
		err := r.Scan(&i.Task, &i.Idea, &i.Role)
		return i, err
	})
}
