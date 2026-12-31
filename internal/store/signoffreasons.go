// signoffreasons.go adds to a publish gate what a person needs beside its
// yes or no (WL-REQ-1608): the stage in which the deliverable takes versions,
// whether a version is a commit, what still has to come before one, and what
// put approvals of it in question.

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// explainGates fills in Stage, NeedsCommit, SubmitBlocked and Changes of
// publish gates that belong to one project.
func explainGates(q queryer, projectID string, gates []model.PublishGate) error {
	// The roles the flow names and the sign-offs somebody withdrew are for
	// people who add one by hand.
	withdrawn, err := withdrawnSignOffs(q, projectID)
	if err != nil {
		return err
	}
	for i := range gates {
		g := &gates[i]
		g.Changes, g.FlowRoles = []model.UpstreamChange{}, []string{}
		g.Withdrawn = nonNil(withdrawn[g.Deliverable])
	}
	snap, err := ProjectApprovalFlow(q, projectID)
	if err != nil || snap == nil {
		return err
	}
	roles := []string{}
	for _, l := range snap.Flow.Requirements {
		if l.Role != "" && !slices.Contains(roles, l.Role) {
			roles = append(roles, l.Role)
		}
	}
	changes, err := upstreamChanges(q, projectID)
	if err != nil {
		return err
	}
	submitted, err := submittedDeliverables(q, projectID)
	if err != nil {
		return err
	}
	for i := range gates {
		g := &gates[i]
		g.FlowRoles = roles
		if fd, _ := flowDeliverable(snap.Flow, g.Name); fd != nil {
			g.Stage = fd.Stage
			g.SubmitBlocked = nothingToBuildOn(g.Name, slices.DeleteFunc(slices.Clone(fd.BuiltOn),
				func(name string) bool { return submitted[strings.ToLower(name)] }))
		}
		g.NeedsCommit = slices.ContainsFunc(RequirementsForEntity(snap.Flow, "deliverable", g.Name),
			func(l model.ApprovalRequirement) bool { return l.Revision == revisionIsCommit })
		g.Changes = append(g.Changes, changes[g.Deliverable+"@"+g.Version]...)
	}
	return nil
}

// submittedDeliverables is the names in lower case of a project's
// deliverables that have a version. A name two deliverables share counts once
// both have one, as in builtOnVersions.
func submittedDeliverables(q queryer, projectID string) (map[string]bool, error) {
	what := "submitted deliverables of project " + projectID
	rows, err := q.QueryContext(context.Background(),
		`SELECT lower(d.name) FROM deliverables d WHERE d.project_id = $1
		  GROUP BY 1 HAVING bool_and(EXISTS (SELECT 1 FROM deliverable_versions v WHERE v.deliverable_id = d.id))`, projectID)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	names, err := collectRows(rows, what, func(r rowScanner) (name string, err error) { return name, r.Scan(&name) })
	set := make(map[string]bool, len(names))
	for _, name := range names {
		set[name] = true
	}
	return set, err
}

// nothingToBuildOn says why no version of a deliverable can be submitted while
// what it is built on is missing, "" when nothing is.
func nothingToBuildOn(name string, missing []string) string {
	if len(missing) == 0 {
		return ""
	}
	if len(missing) > 1 {
		return fmt.Sprintf("%s is built on %s, which have no version yet; submit those first", name, strings.Join(missing, " and "))
	}
	return fmt.Sprintf("%s is built on %s, which has no version yet; submit that first", name, missing[0])
}

// explainGate is explainGates for one deliverable's gate.
func explainGate(q queryer, g *model.PublishGate) error {
	var projectID string
	if err := q.QueryRowContext(context.Background(), `SELECT project_id FROM deliverables WHERE id = $1`,
		g.Deliverable).Scan(&projectID); err != nil {
		return fmt.Errorf("look up deliverable %s: %w", g.Deliverable, err)
	}
	gates := []model.PublishGate{*g}
	if err := explainGates(q, projectID, gates); err != nil {
		return err
	}
	*g = gates[0]
	return nil
}

// AddSignOffActs fills in, on publish gates that belong to one project,
// whether actorID may ask for one more sign-off by hand, by the rules
// RequirePlanAuthority applies. Nothing waits for one where no flow governs the
// deliverable, so nothing is offered there.
func (s *Store) AddSignOffActs(ctx context.Context, actorID string, admin bool, gates ...*model.PublishGate) error {
	if len(gates) == 0 {
		return nil
	}
	var projectID string
	if err := s.db.QueryRowContext(ctx, `SELECT project_id FROM deliverables WHERE id = $1`,
		gates[0].Deliverable).Scan(&projectID); err != nil {
		return fmt.Errorf("look up deliverable %s: %w", gates[0].Deliverable, err)
	}
	snap, err := ProjectApprovalFlow(s.db, projectID)
	if err != nil || snap == nil {
		return err
	}
	f, err := lifecycleIdentity(ctx, s.db, projectID)
	if err != nil {
		return err
	}
	member, err := inCrew(s.db, projectID, actorID)
	if err != nil {
		return err
	}
	act := model.ApprovalAct{Allowed: true}
	if !f.ClosedAt.IsZero() {
		act = model.ApprovalAct{Reason: ErrProjectClosed.Error()}
	} else if err := checkPlanAuthority(f, member, actorID, admin); err != nil {
		act = model.ApprovalAct{Reason: err.Error()}
	}
	for _, g := range gates {
		if flowGoverns(snap, g.Name) {
			own := act
			g.AddSignOff = &own
		}
	}
	return nil
}

// upstreamChanges reads every change that put approvals of a project's
// deliverables in question and was not waved through, by "<deliverable>@v<n>",
// oldest first: the version of the thing they are built on, and, where a prior
// approver said that the approvals no longer hold, who said so, why, and which
// sign-offs that opened again.
func upstreamChanges(q queryer, projectID string) (map[string][]model.UpstreamChange, error) {
	what := "upstream changes of project " + projectID
	rows, err := q.QueryContext(context.Background(),
		`SELECT a.entity_id || '@' || split_part(a.subject_revision, '+', 1), a.id,
		        u.id, u.name, 'v' || v.n, v.note, coalesce(v.created_by, ''), v.created_at,
		        coalesce(a.resolving_actor, ''), a.resolved_at, coalesce(a.decision_note, ''),
		        coalesce((SELECT jsonb_agg(jsonb_build_object('approval', l.change -> 'approval',
		                                                     'approved_by', coalesce(l.change ->> 'was_decided_by', '')) ORDER BY l.id)
		           FROM events e JOIN state_log l ON l.event_id = e.id
		          WHERE e.type = 'approval.decided' AND e.payload ->> 'approval_id' = a.id::text
		            AND l.entity_kind = a.entity_kind AND l.entity_id = a.entity_id
		            AND l.change ->> 'field' = 'approval' AND l.change ->> 'old' = 'approved'
		            AND l.change ->> 'new' = 'awaiting'), '[]')
		   FROM approvals a
		   JOIN deliverables d ON d.id = a.entity_id
		   JOIN deliverables u ON u.id = split_part(split_part(a.subject_revision, '+', 2), '@', 1)
		   JOIN deliverable_versions v ON v.deliverable_id = u.id AND 'v' || v.n = split_part(a.subject_revision, '@', 2)
		  WHERE a.entity_kind = 'deliverable' AND a.review_kind = 'impact' AND a.state <> 'approved'
		    AND d.project_id = $1
		  ORDER BY a.resolved_at NULLS LAST, a.id`, projectID)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return groupRows(rows, what, func(r rowScanner) (string, model.UpstreamChange, error) {
		var c model.UpstreamChange
		var version string
		var answered sql.NullTime
		var reopened []byte
		if err := r.Scan(&version, &c.Approval, &c.Deliverable, &c.Name, &c.Revision, &c.Note, &c.SubmittedBy, &c.SubmittedAt,
			&c.AnsweredBy, &answered, &c.Answer, &reopened); err != nil {
			return "", c, err
		}
		c.SubmittedAt = c.SubmittedAt.UTC()
		if answered.Valid {
			at := answered.Time.UTC()
			c.AnsweredAt = &at
		}
		return version, c, json.Unmarshal(reopened, &c.Reopened)
	})
}
