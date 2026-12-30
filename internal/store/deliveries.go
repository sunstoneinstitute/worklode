// deliveries.go reads every project's deliverables at once, for the Deliveries
// page: the reported state deliverables.go projects, where the newest report
// says the output is, and the review state WL-REQ-1913 derives.
package store

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// deliveryFrom adds a deliverable's project, milestone and newest-revision
// approvals to deliverableFrom. Each is a LATERAL that renames its columns,
// since deliverableColumns are unqualified. Approvals of an older revision
// than the newest row's are history and do not count (WL-REQ-1913).
//
// A deliverable with submitted versions is read at the current one. An open
// question about an upstream change counts with the version it asks about; an
// answered one does not, because a "no" opens the sign-offs again.
var deliveryFrom = deliverableFrom + `
	JOIN LATERAL (
	    SELECT p.name AS project_name FROM projects p WHERE p.id = deliverables.project_id
	) p ON true
	LEFT JOIN LATERAL (
	    SELECT m.title AS milestone_title FROM milestones m WHERE m.id = deliverables.milestone_id
	) m ON true
	JOIN LATERAL (
	    SELECT count(*) AS total,
	           count(*) FILTER (WHERE a.state = 'approved') AS approved,
	           count(*) FILTER (WHERE a.state = 'rejected') AS rejected,
	           count(*) FILTER (WHERE a.state = 'changes_requested') AS changes,
	           count(*) FILTER (WHERE a.state = 'awaiting') AS awaiting,
	           COALESCE(jsonb_agg(DISTINCT COALESCE(NULLIF(act.display_name, ''), a.required_actor, a.required_role) COLLATE "C")
	                    FILTER (WHERE a.state = 'awaiting'
	                              AND COALESCE(a.required_actor, a.required_role) IS NOT NULL), '[]') AS waiting_for
	      FROM approvals a
	      LEFT JOIN actors act ON act.id = a.required_actor
	     WHERE a.entity_kind = 'deliverable' AND a.entity_id = deliverables.id
	       AND CASE WHEN ver.newest IS NULL THEN a.subject_revision = (
	               SELECT n.subject_revision FROM approvals n
	                WHERE n.entity_kind = 'deliverable' AND n.entity_id = deliverables.id
	                ORDER BY n.id DESC LIMIT 1)
	           WHEN a.review_kind = 'impact' THEN a.state = 'awaiting'
	               AND starts_with(a.subject_revision, ver.newest || '+')
	           ELSE a.subject_revision = ver.newest END
	) review ON true`

// ListDeliveries returns every project's deliverables, or those that match p,
// ordered by project name and then by declaration. An unknown project yields
// an empty list. p.State must be empty, model.DeliveryDeclared or one of
// model.ArtifactStates; the caller checks it.
func (s *Store) ListDeliveries(ctx context.Context, p model.DeliveryListParams) ([]model.Delivery, error) {
	where := "true"
	var args sqlArgs
	if p.Project != "" {
		where += " AND project_id = " + args.next(p.Project)
	}
	if p.State != "" {
		where += " AND COALESCE(ev.state, '" + model.DeliveryDeclared + "') = " + args.next(p.State)
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+deliverableSelect+`,
		        p.project_name, COALESCE(m.milestone_title, ''),
		        COALESCE(ev.reported_url, ''),
		        review.total, review.approved, review.rejected, review.changes, review.awaiting, review.waiting_for
		   `+deliveryFrom+`
		  WHERE `+where+`
		  ORDER BY p.project_name, project_id, created_at, id`, args.vals...)
	if err != nil {
		return nil, fmt.Errorf("list deliveries: %w", err)
	}
	out, err := collectRows(rows, "list deliveries", scanDelivery)
	if err != nil {
		return nil, err
	}
	return nonNil(out), nil
}

func scanDelivery(row rowScanner) (model.Delivery, error) {
	var out model.Delivery
	var rejected, changes, awaiting int
	var waitingFor []byte
	d, err := scanDeliverable(extraColumns{row, []any{
		&out.ProjectName, &out.MilestoneTitle, &out.ReportedURL,
		&out.Review.Total, &out.Review.Approved, &rejected, &changes, &awaiting, &waitingFor,
	}})
	if err != nil {
		return out, err
	}
	out.Deliverable = *d
	if err := json.Unmarshal(waitingFor, &out.Review.WaitingFor); err != nil {
		return out, fmt.Errorf("decode the awaited reviewers of %s: %w", d.ID, err)
	}
	out.Review.State, out.Review.Label = deliverableReviewState(out.Review.Total, rejected, changes, awaiting)
	return out, nil
}

// extraColumns scans a row whose select list goes on past the columns an
// entity's own scanner reads.
type extraColumns struct {
	row   rowScanner
	extra []any
}

func (e extraColumns) Scan(dest ...any) error { return e.row.Scan(append(dest, e.extra...)...) }

// deliverableReviewState is WL-REQ-1913's table: the first condition that
// holds names the state. The counts are over the newest revision's rows.
func deliverableReviewState(total, rejected, changes, awaiting int) (state, label string) {
	switch {
	case rejected > 0:
		return "rejected", "Rejected"
	case changes > 0:
		return "changes_requested", "Changes requested"
	case awaiting > 0:
		return "awaiting", "Awaiting review"
	case total > 0:
		return "approved", "Approved"
	default:
		return "none", "No review required"
	}
}
