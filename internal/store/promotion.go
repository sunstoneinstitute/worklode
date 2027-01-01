// promotion.go is who may sign an idea's dossier off, and what their decision
// does to the idea (WL-REQ-1609, WL-REQ-1610). A refusal ends the round and
// leaves the idea with the role that refused.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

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

// afterDossierDecision writes a decision into the idea's record, and ends the
// round when it is a refusal.
func afterDossierDecision(tx *sql.Tx, a *Approval, in DecideInput) error {
	c, err := lockIntake(tx, a.EntityID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	fields := map[string]any{"task": c.Task.ID, "lane": a.Lane, "revision": a.SubjectRevision, "round": c.Round}
	if in.EventID != 0 {
		if err := MergeEventPayload(tx, in.EventID, fields); err != nil {
			return err
		}
	}
	if a.State == "approved" {
		return nil
	}
	return withdrawSignOffs(tx, c, a, in)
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
