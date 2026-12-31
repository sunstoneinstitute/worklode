// promotion.go is what an editorial sign-off sets in motion (WL-REQ-1609,
// WL-REQ-1610). The last approval on the current dossier creates the project
// in the transaction that records the approval, so either both exist or
// neither does. A refusal ends the round and leaves the idea with the role that
// refused.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// IsEditorialSignOff reports whether an approval signs off an idea's dossier.
func IsEditorialSignOff(a *Approval) bool {
	return a.EntityKind == "task" && strings.HasPrefix(a.Lane, editorialLane)
}

// dossierRules are the rules on deciding a sign-off of one idea's dossier.
type dossierRules struct {
	*intakeState
	human bool // the decider is a person
}

// mayDecide refuses a decision on an idea's dossier by somebody who may not
// judge it, or at a moment when there is nothing to judge.
func (c *dossierRules) mayDecide(a *Approval, actorID string, _ []string, _ bool) error {
	if err := c.requireOpen(); err != nil {
		return err
	}
	switch {
	case c.Refusal != nil:
		return c.notYourMove(ErrProcess)
	case c.Phase != model.IntakeEditorial:
		return intakeRefusal(ErrProcess, "This idea is back in Selection. A new sign-off is asked for when it passes Gate 2 again.")
	case a.SubjectRevision != c.Revision:
		return ErrStaleRevision
	case a.State != "awaiting":
		return ErrApprovalResolved
	case !c.human:
		return intakeRefusal(ErrForbidden, "Only a person can sign off an idea.")
	}
	return partInDossier(&c.IntakeCandidate, a.Lane, actorID)
}

// partInDossier refuses the sign-off of one lane to somebody who had a part in
// the idea or gave its other sign-off, nil for anyone else.
func partInDossier(c *model.IntakeCandidate, lane, actor string) error {
	switch actor {
	case c.Idea.Author:
		return intakeRefusal(ErrForbidden, "This is your own idea, so somebody else has to sign it off.")
	case c.Task.Assignee:
		return intakeRefusal(ErrForbidden, "You took this idea through Selection, so somebody else has to sign it off.")
	}
	for _, g := range c.Gates {
		if g.DecidedBy == actor {
			return intakeRefusal(ErrForbidden, "You recorded a gate on this idea, so somebody else has to sign it off.")
		}
	}
	if slices.Contains(c.Adopters, actor) {
		return intakeRefusal(ErrForbidden, "You adopted this idea before, so somebody else has to sign it off.")
	}
	for _, other := range currentSignOffs(c) {
		if other.Lane != lane && other.State == "approved" && other.ResolvingActor != nil && *other.ResolvingActor == actor {
			return intakeRefusal(ErrForbidden, "You already gave the other sign-off on this idea. The two have to come from two people.")
		}
	}
	return nil
}

// AddEditorialSigners fills in who can still sign the candidate off, so the
// adopter learns that nobody can while the idea is in Selection and not after
// it. The rules are mayDecide's; a decision checks them again.
func (s *Store) AddEditorialSigners(ctx context.Context, flows []model.ApprovalFlow, c *model.IntakeCandidate) error {
	lanes := editorialLanes(flows)
	c.Signers = []model.EditorialSigners{}
	if len(lanes) == 0 || c.Step == model.StepDone {
		return nil
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, coalesce(nullif(display_name, ''), id), groups FROM actors
		  WHERE kind = 'human' AND groups IS NOT NULL ORDER BY 2, 1`)
	if err != nil {
		return fmt.Errorf("list who signs ideas off: %w", err)
	}
	holding := map[string][]model.Person{} // by role
	if _, err := collectRows(rows, "list who signs ideas off", func(r rowScanner) (model.Person, error) {
		var p model.Person
		var raw []byte
		if err := r.Scan(&p.Actor, &p.DisplayName, &raw); err != nil {
			return p, err
		}
		var groups []string
		if err := json.Unmarshal(raw, &groups); err != nil {
			return p, err
		}
		for _, g := range groups {
			holding[g] = append(holding[g], p)
		}
		return p, nil
	}); err != nil {
		return err
	}
	current := currentSignOffs(c)
	for _, l := range lanes {
		if slices.ContainsFunc(current, func(a model.Approval) bool { return a.Lane == l.Lane && a.State == "approved" }) {
			continue
		}
		who := model.EditorialSigners{Lane: l.Lane, Role: l.Role, People: []model.Person{}}
		for _, p := range holding[l.Role] {
			if partInDossier(c, l.Lane, p.Actor) == nil {
				who.People = append(who.People, p)
			}
		}
		c.Signers = append(c.Signers, who)
	}
	return nil
}

// editorialLanes are the sign-offs the story flow asks for on a dossier.
func editorialLanes(flows []model.ApprovalFlow) []model.ApprovalRequirement {
	flow := MatchFlow(flows, storyLabels)
	if flow == nil {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(RequirementsForEntity(*flow, "task", dossierTarget)),
		func(r model.ApprovalRequirement) bool { return !strings.HasPrefix(r.Lane, editorialLane) })
}

// afterDossierDecision promotes the idea when every sign-off stands on the
// current dossier, and ends the round when one refuses. It returns the id of the
// project it created, "" for none.
func afterDossierDecision(tx *sql.Tx, a *Approval, in DecideInput) (string, error) {
	c, err := lockIntake(tx, a.EntityID)
	if errors.Is(err, ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	fields := map[string]any{"task": c.Task.ID, "lane": a.Lane, "revision": a.SubjectRevision, "round": c.Round}
	if in.EventID != 0 {
		if err := MergeEventPayload(tx, in.EventID, fields); err != nil {
			return "", err
		}
	}
	if a.State != "approved" {
		return "", withdrawSignOffs(tx, c, a, in)
	}
	for _, other := range currentSignOffs(&c.IntakeCandidate) {
		if other.State != "approved" {
			return "", nil
		}
	}
	return promoteIdea(tx, c, in)
}

// withdrawSignOffs takes back the sign-offs nobody gave yet when a refuses the
// dossier. So the first refusal decides which role owns the next move.
func withdrawSignOffs(tx *sql.Tx, c *intakeState, a *Approval, in DecideInput) error {
	for _, other := range currentSignOffs(&c.IntakeCandidate) {
		if other.ID == a.ID || other.State != "awaiting" {
			continue
		}
		if _, err := tx.Exec(`DELETE FROM approvals WHERE id = $1`, other.ID); err != nil {
			return fmt.Errorf("withdraw sign-off %d: %w", other.ID, err)
		}
		if _, err := InsertEventTx(tx, in.Now, "cli", "approval.withdrawn", map[string]any{
			"task": c.Task.ID, "approval_id": other.ID, "lane": other.Lane,
			"revision": other.SubjectRevision, "actor": in.ActorID, "because_of": a.ID,
		}); err != nil {
			return err
		}
	}
	return nil
}

// promotedProjectID is the id of the project a proposal becomes.
func promotedProjectID(p *model.LaunchProposal) string { return strings.ToLower(p.Key) }

// promoteIdea creates the project the dossier proposes, with everything the
// story flow asks of it, and closes the intake task. Any error rolls back the
// approval that brought it here too.
func promoteIdea(tx *sql.Tx, c *intakeState, in DecideInput) (string, error) {
	p := c.Idea.Proposal
	if p == nil {
		return "", intakeRefusal(ErrProcess, "This idea proposes no project yet, so there is nothing to create. The adopter has to add it to the dossier.")
	}
	if err := checkProposal(tx, p); err != nil {
		var fe *FieldError
		if errors.As(err, &fe) {
			return "", intakeRefusal(ErrProcess, "The proposed project cannot be created. %s The adopter has to correct the proposal.", fe.Msg)
		}
		return "", err
	}
	flow := MatchFlow(in.Flows, storyLabels)
	if flow == nil {
		return "", intakeRefusal(ErrProcess, "This Worklode has no approval flow for stories, so the project cannot be created. An administrator has to add one first.")
	}

	id := promotedProjectID(p)
	// checkProposal looked, but only the insert decides between two
	// promotions that want one key.
	if err := CreateProjectTx(tx, id, p.Name, p.Key); errors.Is(err, ErrKeyTaken) || errors.Is(err, ErrProjectExists) {
		return "", keyTaken(p.Key)
	} else if err != nil {
		return "", err
	}
	eventID, err := InsertEventTx(tx, in.Now, "cli", eventIntakePromoted, map[string]any{
		"task": c.Task.ID, "idea": c.Idea.ID, "project": id, "revision": c.Revision, "actor": in.ActorID,
	})
	if err != nil {
		return "", err
	}
	if err := SetProjectMetadata(tx, id, storyLabels, "bounded"); err != nil {
		return "", err
	}
	if _, err := insertEntityEdge(tx, in.Now, CreateEntityEdgeInput{
		FromKind: "project", From: id, ToKind: "task", To: c.Task.ID, Rel: "seeded_by", CreatedBy: in.ActorID,
	}); err != nil {
		return "", err
	}
	snap := model.ApprovalFlowSnapshot{Flow: *flow}
	if err := SetProjectApprovalFlow(tx, id, snap); err != nil {
		return "", err
	}
	if err := createFlowMilestones(tx, in.Now, id, *flow, p); err != nil {
		return "", err
	}
	if _, err := MaterializeForProject(tx, in.Now, id, snap); err != nil {
		return "", err
	}
	if err := createCrew(tx, in.Now, id, p, in.ActorID); err != nil {
		return "", err
	}
	return id, endIntakeTask(tx, in.Now, c, "merged", eventID)
}

// promotedBy is the id of the project that actor's sign-off made of the idea of
// an intake task, "" when it made none.
func promotedBy(q queryer, task, actor string) (string, error) {
	var id string
	err := q.QueryRowContext(context.Background(),
		`SELECT from_id FROM entity_edges
		  WHERE rel = 'seeded_by' AND from_kind = 'project' AND to_kind = 'task' AND to_id = $1 AND created_by = $2
		  ORDER BY created_at LIMIT 1`, task, actor).Scan(&id)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("project made of %s: %w", task, err)
	}
	return id, nil
}

// createFlowMilestones creates the milestones the flow lists and their
// deliverables, owned by the flow rather than by whoever approved last. The
// first milestone is due at the internal review and the last at publication.
// Each deliverable declares a label, so CI and the CMS can report on it by name.
func createFlowMilestones(tx *sql.Tx, now time.Time, projectID string, flow model.ApprovalFlow, p *model.LaunchProposal) error {
	for i, fm := range flow.Milestones {
		m, err := CreateMilestone(tx, now, projectID, fm.Title, i+1, FlowActorID)
		if err != nil {
			return err
		}
		due := ""
		switch i {
		case len(flow.Milestones) - 1:
			due = p.PublicationDue
		case 0:
			due = p.ReviewDue
		}
		if due != "" {
			if _, err := tx.Exec(`UPDATE milestones SET due_on = $2::date WHERE id = $1`, m.ID, due); err != nil {
				return fmt.Errorf("set the date of milestone %s: %w", m.ID, err)
			}
		}
		for _, d := range fm.Deliverables {
			if _, err := CreateDeliverable(tx, now, DeliverableInput{
				ProjectID: projectID, Name: d.Name, MilestoneID: m.ID, CreatedBy: FlowActorID, Label: true,
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

// createCrew adds the proposed Crew. The lead holds the lead flag on their
// first role, "member" when the proposal gives them none.
func createCrew(tx *sql.Tx, now time.Time, projectID string, p *model.LaunchProposal, by string) error {
	leads := []model.ProposedMember{}
	others := []model.ProposedMember{}
	for _, m := range p.Crew {
		if m.Actor == p.Lead {
			leads = append(leads, m)
		} else {
			others = append(others, m)
		}
	}
	if len(leads) == 0 {
		leads = append(leads, model.ProposedMember{Actor: p.Lead, Role: ParticipantRoles()[0]})
	}
	for i, m := range append(leads, others...) {
		lead := i == 0
		eventID, err := InsertEventTx(tx, now, "cli", "crew.member_added", map[string]any{
			"project": projectID, "actor": m.Actor, "roles": []string{m.Role},
			"lead": lead, "deputy": false, "by": by,
		})
		if err != nil {
			return err
		}
		if err := AddParticipant(tx, now, projectID, m.Actor, m.Role, lead, false, by, eventID); err != nil {
			return err
		}
	}
	return nil
}
