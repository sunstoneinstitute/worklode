package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// settledReview is the condition on tasks alias t that holds when t is an open
// review task and everything it reviews is settled (WL-REQ-1929). A task that
// names no subject never matches, and neither does one Transition would refuse
// to complete: a failing action would block the subscriber's stream.
//
//   - A document, accepted or approved: no review approval on its current
//     version is short of 'approved', and it was approved or accepted after the
//     task was minted. Both halves matter for a re-review, whose document is
//     already accepted.
//   - A document, rejected: an approval on its current version was rejected
//     after the task was minted, whatever the other lanes still owe.
//   - A rule version: every approval requested with the task, matched on the
//     second both rows were minted in, was approved or rejected then or later
//     in the same lane. The accepting actor's own lane does not count. The version itself
//     needs no check: the task is only minted by accepting it.
//   - A change: the review opened with the task is closed.
var settledReview = `t.kind = 'review' AND t.deleted_at IS NULL
	AND t.state IN ('ready', 'in_progress', 'in_review')
	AND NOT EXISTS (SELECT 1 FROM github_pull_requests pr WHERE pr.task_id = t.id)
	AND NOT EXISTS (SELECT 1 FROM task_edges ce JOIN tasks c ON c.id = ce.from_task
	                 WHERE ce.to_task = t.id AND ce.type = 'childOf' AND c.deleted_at IS NULL)
	AND (t.about_doc IS NOT NULL OR t.about_rule IS NOT NULL OR EXISTS (
	       SELECT 1 FROM task_edges e JOIN reviews rv ON rv.task_id = e.from_task
	        WHERE e.to_task = t.id AND e.type IN ` + dependencyTypes + ` AND rv.opened_at = t.created_at))
	AND (t.about_doc IS NULL OR EXISTS (
	       SELECT 1 FROM approvals a JOIN docs d ON a.entity_id = 'doc:' || d.id
	        WHERE d.id = t.about_doc AND a.entity_kind = 'doc' AND a.review_kind = 'review'
	          AND a.subject_revision = d.version::text AND a.state = 'rejected'
	          AND a.resolved_at >= t.created_at) OR (
	       NOT EXISTS (SELECT 1 FROM approvals a JOIN docs d ON a.entity_id = 'doc:' || d.id
	                    WHERE d.id = t.about_doc AND a.entity_kind = 'doc' AND a.review_kind = 'review'
	                      AND a.subject_revision = d.version::text AND a.state <> 'approved')
	       AND (EXISTS (SELECT 1 FROM approvals a
	                     WHERE a.entity_kind = 'doc' AND a.entity_id = 'doc:' || t.about_doc
	                       AND a.review_kind = 'review' AND a.state = 'approved'
	                       AND a.resolved_at >= t.created_at)
	            OR EXISTS (SELECT 1 FROM state_log l
	                        WHERE l.entity_kind = 'doc' AND l.entity_id = t.about_doc::text
	                          AND l.change->>'field' = 'status' AND l.change->>'new' = 'accepted'
	                          AND l.at >= t.created_at))))
	AND (t.about_rule IS NULL OR NOT EXISTS (
	       SELECT 1 FROM approvals a
	         JOIN doc_rules dr ON a.entity_id = 'doc:' || dr.doc_id AND dr.rule_id = t.about_rule
	        WHERE a.entity_kind = 'doc' AND a.review_kind = 'review'
	          AND date_trunc('second', a.created_at) = t.created_at
	          AND a.lane IS DISTINCT FROM t.created_by
	          AND NOT EXISTS (SELECT 1 FROM approvals b
	                           WHERE b.entity_kind = a.entity_kind AND b.entity_id = a.entity_id
	                             AND b.lane = a.lane AND b.review_kind = 'review'
	                             AND b.id >= a.id AND b.state IN ('approved', 'rejected'))))
	AND NOT EXISTS (SELECT 1 FROM task_edges e JOIN reviews rv ON rv.task_id = e.from_task
	                 WHERE e.to_task = t.id AND e.type IN ` + dependencyTypes + `
	                   AND rv.opened_at = t.created_at AND rv.closed_at IS NULL)`

// SettledReviewTasks returns every open review task whose subjects are all
// settled, oldest first. It reads the whole open set rather than one event's
// subject, so a review settled before the subscriber looked, or by a change no
// event names, is found by the next check.
func (s *Store) SettledReviewTasks(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT t.id FROM tasks t WHERE `+settledReview+` ORDER BY t.created_at, t.id`)
	if err != nil {
		return nil, fmt.Errorf("settled review tasks: %w", err)
	}
	return collectRows(rows, "settled review tasks", scanString)
}

// CompleteSettledReview moves one settled review task to completed, closes its
// lease, and logs a message naming cause, the event that prompted the check.
// The condition is re-read under the row lock: a task reopened or claimed for
// new work since SettledReviewTasks is ErrBadTransition.
func CompleteSettledReview(tx *sql.Tx, now time.Time, taskID string, cause, eventID int64) error {
	var state string
	err := tx.QueryRow(`SELECT t.state FROM tasks t WHERE t.id = $1 AND `+settledReview+` FOR UPDATE OF t`,
		taskID).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("review task %s is no longer open and settled: %w", taskID, ErrBadTransition)
	}
	if err != nil {
		return fmt.Errorf("read review task %s: %w", taskID, err)
	}
	if err := Transition(tx, now, taskID, state, "completed", eventID); err != nil {
		return err
	}
	if err := CloseActiveLease(tx, now, taskID); err != nil {
		return err
	}
	return LogChange(tx, "task", taskID, eventID, map[string]string{
		"field": "message",
		"new":   "Everything this task reviews is settled; found on event " + strconv.FormatInt(cause, 10) + ".",
	})
}
