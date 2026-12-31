// intakelist.go reads the intake list (WL-REQ-342, WL-REQ-1609): many ideas,
// each with no more than its row shows. One query reads all of them, and only
// what the rules about a dossier need, so that a row says the same as the
// dossier it stands for.
package store

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// intakeListQuery selects the ideas that ended, or those that did not. An idea
// ends with its intake task, so the others are left out before anything else is
// read about them: tasks_open_idx holds the open tasks, and a state it does not
// know yet only makes it hold too many. Of the facts the query takes the newest,
// which is the dossier's revision, and those that parked an idea.
func intakeListQuery(ended bool) string {
	which := "NOT IN"
	if ended {
		which = "IN"
	}
	return intakeListSelect + ` AND t.state ` + which + endedStates + ` ORDER BY i.shared_at DESC, i.id`
}

// endedStates is deliveredStateSet as an SQL list. Written out and not passed,
// because the planner matches tasks_open_idx against it.
var endedStates = ` ('` + strings.Join(slices.Sorted(maps.Keys(deliveredStateSet)), `', '`) + `')`

const intakeListSelect = `SELECT i.id, i.title, i.author, to_char(i.shared_at AT TIME ZONE 'UTC', 'YYYY-MM-DD'), i.round,
		t.id, coalesce(t.assignee, ''), t.state,
		EXISTS (SELECT 1 FROM idea_findings f WHERE f.idea = i.id AND f.round = i.round AND f.kind = 'litmus'),
		EXISTS (SELECT 1 FROM idea_findings f WHERE f.idea = i.id AND f.round = i.round AND f.kind = 'pre_research'),
		coalesce((SELECT g.from_id FROM entity_edges g
			WHERE g.rel = 'seeded_by' AND g.from_kind = 'project' AND g.to_kind = 'task' AND g.to_id = i.task
			ORDER BY g.created_at LIMIT 1), ''),
		(SELECT jsonb_agg(jsonb_build_object('group', d."group", 'answer', d.answer, 'decided_by', d.decided_by, 'decided_at', d.decided_at)
		                  ORDER BY d.position, d.id)
		   FROM decisions d WHERE d.task_id = i.task AND d."group" IN ('gate1', 'gate2')),
		(SELECT jsonb_agg(jsonb_build_object('id', a.id, 'lane', a.lane, 'state', a.state, 'subject_revision', a.subject_revision,
		                  'required_role', a.required_role, 'resolving_actor', a.resolving_actor,
		                  'resolved_at', a.resolved_at, 'decision_note', a.decision_note))
		   FROM approvals a WHERE a.entity_kind = 'task' AND a.entity_id = i.task AND a.lane LIKE 'editorial/%'),
		(SELECT jsonb_agg(DISTINCT s.change ->> 'new') FROM state_log s
		  WHERE s.entity_kind = 'task' AND s.entity_id = i.task AND s.change ->> 'field' = 'assignee' AND s.change ->> 'new' <> ''),
		CASE WHEN EXISTS (SELECT 1 FROM approvals a WHERE a.entity_kind = 'task' AND a.entity_id = i.task
		                     AND a.lane LIKE 'editorial/%' AND a.state IN ('rejected', 'changes_requested'))
		     THEN (SELECT jsonb_agg(jsonb_build_object('revision', 'ev' || p.id, 'type', p.type, 'actor', p.payload ->> 'actor',
		                            'at', p.received_at, 'reason', p.payload ->> 'reason') ORDER BY p.id)
		             FROM events p WHERE p.payload ->> 'task' = i.task AND p.payload ? 'task' AND p.type = 'intake.parked') END,
		coalesce(e.id, 0), coalesce(e.type, ''), coalesce(e.actor, ''), coalesce(e.received_at, i.shared_at), coalesce(e.reason, '')
	FROM ideas i JOIN tasks t ON t.id = i.task
	LEFT JOIN LATERAL (
		SELECT e.id, e.type, e.payload ->> 'actor' AS actor, e.received_at, e.payload ->> 'reason' AS reason
		  FROM events e WHERE e.payload ->> 'task' = i.task AND ` + dossierFact + `
		 ORDER BY e.id DESC LIMIT 1) e ON true
	WHERE i.deleted_at IS NULL AND t.deleted_at IS NULL`

// ListIntake returns the shared ideas that still wait for something, or with
// ended those that became projects or were stopped, each with its place in the
// pipeline, the newest shared first. caller, who holds groups, is whose turn
// YourTurn is about.
func (s *Store) ListIntake(ctx context.Context, caller string, groups []string, ended bool) ([]model.IntakeRow, error) {
	rows, err := s.db.QueryContext(ctx, intakeListQuery(ended))
	if err != nil {
		return nil, fmt.Errorf("list intake: %w", err)
	}
	return collectRows(rows, "list intake", func(r rowScanner) (model.IntakeRow, error) {
		c, err := scanIntakeRow(r)
		if err != nil {
			return model.IntakeRow{}, err
		}
		return c.row(caller, groups), nil
	})
}

// scanIntakeRow reads one row of intakeListQuery into a candidate that holds
// what its place is read from, and nothing else.
func scanIntakeRow(r rowScanner) (*intakeState, error) {
	var c intakeState
	var gates, approvals, adopters, parked []byte
	var fact int64
	var f model.DossierFact
	if err := r.Scan(&c.Idea.ID, &c.Idea.Title, &c.Idea.Author, &c.Idea.Shared, &c.Round,
		&c.Task.ID, &c.Task.Assignee, &c.Task.State, &c.litmus, &c.preResearch, &c.PromotedTo,
		&gates, &approvals, &adopters, &parked, &fact, &f.Type, &f.Actor, &f.At, &f.Reason); err != nil {
		return nil, err
	}
	for _, part := range []struct {
		raw []byte
		to  any
	}{{gates, &c.Gates}, {approvals, &c.Approvals}, {adopters, &c.Adopters}, {parked, &c.Facts}} {
		if part.raw == nil {
			continue
		}
		if err := json.Unmarshal(part.raw, part.to); err != nil {
			return nil, fmt.Errorf("decode intake task %s: %w", c.Task.ID, err)
		}
	}
	f.Revision, f.At = dossierRevision(fact), f.At.UTC()
	if n := len(c.Facts); n == 0 || c.Facts[n-1].Revision != f.Revision {
		c.Facts = append(c.Facts, f)
	}
	c.derive()
	return &c, nil
}

// row is what the list says about a candidate to caller, who holds groups.
func (c *intakeState) row(caller string, groups []string) model.IntakeRow {
	row := model.IntakeRow{
		Task:  model.IntakeRowTask{ID: c.Task.ID, Assignee: c.Task.Assignee},
		Idea:  model.IntakeRowIdea{ID: c.Idea.ID, Title: c.Idea.Title, Author: c.Idea.Author, Shared: c.Idea.Shared},
		Phase: c.Phase, Step: c.Step, Round: c.Round, WaitsFor: []string{},
		ChangedAt: c.Facts[len(c.Facts)-1].At, PromotedTo: c.PromotedTo, Refusal: c.Refusal, Ended: c.Ended,
	}
	switch c.Step {
	case model.StepAdopt, model.StepDone:
	case model.StepSignOff:
		for _, a := range currentSignOffs(&c.IntakeCandidate) {
			if a.State != "awaiting" || a.RequiredRole == nil {
				continue
			}
			row.WaitsFor = append(row.WaitsFor, *a.RequiredRole)
			row.YourTurn = row.YourTurn || slices.Contains(groups, *a.RequiredRole) &&
				partInDossier(&c.IntakeCandidate, a.Lane, caller) == nil
		}
	case model.StepRefused:
		row.WaitsFor = append(row.WaitsFor, c.Refusal.Role)
		row.YourTurn = slices.Contains(groups, c.Refusal.Role)
	default:
		row.YourTurn = caller != "" && caller == c.Task.Assignee
	}
	return row
}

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
