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
	"strconv"
	"strings"
	"time"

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
	ready, err := loadBuiltOn(q, projectID)
	if err != nil {
		return err
	}
	for i := range gates {
		g := &gates[i]
		g.FlowRoles = roles
		if fd, _ := flowDeliverable(snap.Flow, g.Name); fd != nil {
			g.Stage = fd.Stage
			if len(ready.submitted[g.Deliverable]) == 0 {
				g.SubmitBlocked = ready.firstVersionWaits(fd)
			}
		}
		g.NeedsCommit = slices.ContainsFunc(RequirementsForEntity(snap.Flow, "deliverable", g.Name),
			func(l model.ApprovalRequirement) bool { return l.Revision == revisionIsCommit })
		g.Changes = append(g.Changes, changes[g.Deliverable+"@"+g.Version]...)
	}
	return nil
}

// builtOn is what decides whether a deliverable can take its first version:
// the project's sign-offs, and when each version was submitted, oldest first,
// by deliverable.
type builtOn struct {
	*signOffs
	submitted map[string][]time.Time
}

func loadBuiltOn(q queryer, projectID string) (*builtOn, error) {
	p, err := loadSignOffs(q, projectID)
	if err != nil {
		return nil, err
	}
	what := "versions of project " + projectID
	rows, err := q.QueryContext(context.Background(),
		`SELECT v.deliverable_id, v.created_at FROM deliverable_versions v JOIN deliverables d ON d.id = v.deliverable_id
		  WHERE d.project_id = $1 ORDER BY v.deliverable_id, v.n`, projectID)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	submitted, err := groupRows(rows, what, func(r rowScanner) (id string, at time.Time, err error) {
		err = r.Scan(&id, &at)
		return id, at, err
	})
	return &builtOn{p, submitted}, err
}

// firstVersionWaits says why a deliverable of the flow cannot take its first
// version yet, "" when it can. Everything it is built on needs a version whose
// sign-offs are complete, not necessarily the newest one (WL-REQ-1994). A name
// that two deliverables share is ready once both are.
func (b *builtOn) firstVersionWaits(fd *model.FlowDeliverable) string {
	var missing, unsigned []string
	for _, name := range fd.BuiltOn {
		found, submitted, signed := false, true, true
		for _, d := range b.deliverables {
			if strings.EqualFold(d.Name, name) {
				found, submitted, signed = true, submitted && len(b.submitted[d.ID]) > 0, signed && b.onceSignedOff(d)
			}
		}
		switch {
		case !found || !submitted:
			missing = append(missing, name)
		case !signed:
			unsigned = append(unsigned, name)
		}
	}
	if len(missing)+len(unsigned) == 0 {
		return ""
	}
	var parts []string
	what := func(names []string, one, many string) {
		switch len(names) {
		case 0:
		case 1:
			parts = append(parts, names[0]+", which "+one)
		default:
			parts = append(parts, strings.Join(names, " and ")+", which "+many)
		}
	}
	what(missing, "has no version yet", "have no version yet")
	what(unsigned, "is not signed off yet", "are not signed off yet")
	act, which := "submit", "that"
	if len(unsigned) > 0 {
		act = "finish"
	}
	if len(missing)+len(unsigned) > 1 {
		which = "those"
	}
	return fmt.Sprintf("%s is built on %s; %s %s first", fd.Name, strings.Join(parts, ", and "), act, which)
}

// onceSignedOff reports whether some version of d has every sign-off it needs.
// One that somebody added by hand and nobody gave goes along to the next
// version, so an earlier version still lacks it.
func (b *builtOn) onceSignedOff(d model.Deliverable) bool {
	lanes := RequirementsForEntity(b.snap.Flow, "deliverable", d.Name)
	versions := b.submitted[d.ID]
	for i := range versions {
		if _, waiting := b.lanesAt(d, lanes, revisionName(i+1)); len(waiting) > 0 {
			continue
		}
		if i+1 == len(versions) || !slices.ContainsFunc(b.approvals[d.ID], func(a Approval) bool {
			at, err := strconv.Atoi(strings.TrimPrefix(a.SubjectRevision, "v"))
			return err == nil && at > i+1 && addedByHand(a) && a.CreatedAt.Before(versions[i+1])
		}) {
			return true
		}
	}
	return false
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
