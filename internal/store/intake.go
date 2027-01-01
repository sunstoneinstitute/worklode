// intake.go is the way of a shared idea through Selection (WL-REQ-1609,
// WL-REQ-1610). A shared idea has an intake task. Somebody adopts it and takes
// it through Gate 1, pre-research and Gate 2.
//
// Where an idea stands is never stored. It is read from the gate rows, the
// findings of the current round and the task itself, and exactly one gate row
// is unanswered while the idea is in Selection.
//
// The dossier's revision is ev<N>, the id of the newest fact recorded on the
// intake task (dossierFact). settleIntakeFact runs at the end of every
// recorded event and keeps that true: it refuses an act that does not belong
// on an idea, and a fact that another one overtook.
//
// Every writer here locks the task row before the idea's rows, so two facts
// cannot pass each other.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

const (
	intakeGate1 = "gate1"
	intakeGate2 = "gate2"

	eventSelectionStarted = "intake.selection_started"
	eventGateAnswered     = "intake.gate_answered"
)

// dossierFact selects, among the events e about one task, the facts its
// dossier is made of: what people did, except asking for and giving
// approvals.
const dossierFact = `e.payload ? 'task' AND e.source IN ('cli', 'web')
	AND e.type NOT LIKE 'approval.%' AND e.type NOT LIKE 'agent\_session.%'
	AND e.type NOT LIKE 'lease.%'`

// intakeError is a refusal a person reads as it stands. It says what is
// missing and who can do it; kind is the sentinel a handler maps it by.
type intakeError struct {
	kind error
	msg  string
}

func (e *intakeError) Error() string { return e.msg }
func (e *intakeError) Unwrap() error { return e.kind }

func intakeRefusal(kind error, format string, args ...any) error {
	return &intakeError{kind: kind, msg: fmt.Sprintf(format, args...)}
}

// intakeState is one candidate with what its place is read from.
type intakeState struct {
	model.IntakeCandidate
	litmus, preResearch bool   // recorded in this round
	adopter             string // the adopter's name, for a refusal; "" without one
}

const (
	intakeQuery = `SELECT ` + ideaColumns + `, i.round,
			EXISTS (SELECT 1 FROM idea_findings f WHERE f.idea = i.id AND f.round = i.round AND f.kind = 'litmus'),
			EXISTS (SELECT 1 FROM idea_findings f WHERE f.idea = i.id AND f.round = i.round AND f.kind = 'pre_research')
		FROM ideas i
		WHERE i.task = ANY($1) AND i.deleted_at IS NULL`
	intakeTaskQuery  = `SELECT ` + taskColumns + ` FROM tasks WHERE id = ANY($1)`
	intakeGatesQuery = `SELECT ` + decisionColumns + ` FROM decisions
		WHERE task_id = ANY($1) AND "group" IN ('gate1', 'gate2') ORDER BY position, id`
	intakeFactsQuery = `SELECT e.payload ->> 'task', e.id, e.type, COALESCE(e.payload ->> 'actor', ''), e.received_at
		FROM events e WHERE e.payload ->> 'task' = ANY($1) AND ` + dossierFact + ` ORDER BY e.id`
)

// loadIntake reads the candidates of the given intake tasks, each with its whole
// dossier. A candidate whose task was deleted on its
// own is included: callers decide what that means.
func loadIntake(ctx context.Context, q rowQueryer, taskIDs ...string) ([]*intakeState, error) {
	rows, err := q.QueryContext(ctx, intakeQuery, taskIDs)
	if err != nil {
		return nil, fmt.Errorf("list intake: %w", err)
	}
	out, err := collectRows(rows, "list intake", func(r rowScanner) (*intakeState, error) {
		var c intakeState
		i, err := scanIdeaAnd(r, &c.Round, &c.litmus, &c.preResearch)
		if err != nil {
			return nil, err
		}
		c.Idea = *i
		return &c, nil
	})
	if err != nil || len(out) == 0 {
		return nil, err
	}
	ids := make([]string, len(out))
	for i, c := range out {
		ids[i] = c.Idea.Task
	}

	if rows, err = q.QueryContext(ctx, intakeTaskQuery, ids); err != nil {
		return nil, fmt.Errorf("read intake tasks: %w", err)
	}
	tasks, err := groupRows(rows, "read intake tasks", func(r rowScanner) (string, model.Task, error) {
		t, err := byValue(scanTask)(r)
		return t.ID, t, err
	})
	if err != nil {
		return nil, err
	}
	if rows, err = q.QueryContext(ctx, intakeGatesQuery, ids); err != nil {
		return nil, fmt.Errorf("read gates: %w", err)
	}
	gates, err := groupRows(rows, "read gates", func(r rowScanner) (string, model.Decision, error) {
		d, err := scanDecision(r)
		return d.Task, d, err
	})
	if err != nil {
		return nil, err
	}
	if rows, err = q.QueryContext(ctx, intakeFactsQuery, ids); err != nil {
		return nil, fmt.Errorf("read dossier facts: %w", err)
	}
	facts, err := groupRows(rows, "read dossier facts", func(r rowScanner) (string, model.DossierFact, error) {
		var task string
		var id int64
		var f model.DossierFact
		err := r.Scan(&task, &id, &f.Type, &f.Actor, &f.At)
		f.Revision, f.At = dossierRevision(id), f.At.UTC()
		return task, f, err
	})
	if err != nil {
		return nil, err
	}
	for _, c := range out {
		id := c.Idea.Task
		if t := tasks[id]; len(t) == 1 {
			c.Task = t[0]
		}
		c.Gates, c.Facts = nonNil(gates[id]), nonNil(facts[id])
		c.derive()
	}
	return out, nil
}

// dossierRevision spells the revision one event creates.
func dossierRevision(eventID int64) string { return "ev" + strconv.FormatInt(eventID, 10) }

// derive fills in everything a candidate says about itself that no row says.
func (c *intakeState) derive() {
	for i := range c.Gates {
		switch c.Gates[i].Group {
		case intakeGate1:
			c.Gate1 = &c.Gates[i]
		case intakeGate2:
			c.Gate2 = &c.Gates[i]
		}
	}
	if n := len(c.Facts); n > 0 {
		c.Revision = c.Facts[n-1].Revision
	}
	c.Phase, c.Step = c.place()
	c.Ended = c.ending()
}

// ending is who stopped a killed idea and why, nil for any other.
func (c *intakeState) ending() *model.IntakeEnd {
	if c.Phase != model.IntakeKilled {
		return nil
	}
	if g := c.Gate2; g != nil && g.Answer != nil && g.DecidedAt != nil && slices.Contains(g.Answer.Picked, "stop") {
		return &model.IntakeEnd{By: g.DecidedBy, At: *g.DecidedAt, Reason: g.Answer.Notes}
	}
	return nil
}

// openGate is the one unanswered gate row, nil outside Selection.
func (c *intakeState) openGate() *model.Decision {
	for i := range c.Gates {
		if c.Gates[i].Answer == nil {
			return &c.Gates[i]
		}
	}
	return nil
}

// preResearchAuthorized reports whether a pre-research finding belongs here:
// between Gate 1 and Gate 2 of this round, or as a new fact for the people who
// are deciding.
func (c *intakeState) preResearchAuthorized() bool {
	open := c.openGate()
	return len(c.Gates) > 0 && (open == nil || open.Group == intakeGate2)
}

func (c *intakeState) place() (phase, step string) {
	open := c.openGate()
	switch {
	case deliveredStateSet[c.Task.State]:
		return model.IntakeKilled, model.StepDone
	case len(c.Gates) == 0 && c.Task.Assignee == "":
		return model.IntakeIdea, model.StepAdopt
	case len(c.Gates) == 0:
		return model.IntakeSelection, model.StepStartSelection
	case open == nil:
		return model.IntakeEditorial, model.StepSignOff
	case open.Group == intakeGate1 && !c.litmus:
		return model.IntakeSelection, model.StepLitmus
	case open.Group == intakeGate1:
		return model.IntakeSelection, model.StepGate1
	case !c.preResearch:
		return model.IntakeSelection, model.StepPreResearch
	default:
		return model.IntakeSelection, model.StepGate2
	}
}

func (c *intakeState) ended() bool {
	return c.Phase == model.IntakeKilled
}

// requireOpen refuses any further write once an idea has ended.
func (c *intakeState) requireOpen() error {
	switch {
	case c.Task.Tombstone != nil:
		return intakeRefusal(ErrProcess, "The intake task of this idea was deleted, so the idea can only be deleted too.")
	case c.Phase == model.IntakeKilled:
		return intakeRefusal(ErrProcess, "This idea was stopped. Its dossier is kept as a record and cannot change any more.")
	}
	return nil
}

// requireDeletable admits the author and the adopter, until Selection starts.
func (c *intakeState) requireDeletable(caller string) error {
	switch {
	case c.ended() && c.Task.Tombstone == nil:
		return c.requireOpen()
	case caller != c.Idea.Author && (caller == "" || caller != c.Task.Assignee):
		return intakeRefusal(ErrForbidden, "Only the author of this idea or the person who adopted it can delete it.")
	case len(c.Gates) > 0 && c.Task.Tombstone == nil:
		return intakeRefusal(ErrProcess, "Selection has started, so this idea is kept on record. The person who adopted it can stop it at Gate 2.")
	}
	return nil
}

// requireAdopter admits only the person who adopted the idea.
func (c *intakeState) requireAdopter(caller string) error {
	switch c.Task.Assignee {
	case "":
		return intakeRefusal(ErrProcess, "Nobody has adopted this idea yet. Assign it to the person who takes it through Selection.")
	case caller:
		return nil
	default:
		return intakeRefusal(ErrForbidden, "%s adopted this idea, so only %s can do this.", c.adopter, c.adopter)
	}
}

// requireGate returns the open gate row when it is of the group asked for,
// and otherwise says what comes first.
func (c *intakeState) requireGate(group string) (*model.Decision, error) {
	open := c.openGate()
	switch {
	case len(c.Gates) == 0:
		return nil, intakeRefusal(ErrProcess, "Selection has not started yet. Start it before you record a gate.")
	case open == nil:
		return nil, intakeRefusal(ErrProcess, "Both gates are recorded. The idea now waits for the Editor and the Science Lead.")
	case open.Group == group:
		return open, nil
	case group == intakeGate1:
		return nil, intakeRefusal(ErrProcess, "Gate 1 is already recorded for this round. Gate 2 comes next.")
	default:
		return nil, intakeRefusal(ErrProcess, "Gate 1 comes first. Record a yes there before Gate 2.")
	}
}

// --- reading ------------------------------------------------------------

// GetIntake returns one candidate by its intake task, ErrNotFound when the
// task is not an idea's. It reads from one snapshot, so the revision and
// the facts always agree.
func (s *Store) GetIntake(ctx context.Context, taskID string) (*model.IntakeCandidate, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	states, err := loadIntake(ctx, tx, taskID)
	if err != nil {
		return nil, err
	}
	if len(states) == 0 || states[0].Task.Tombstone != nil {
		return nil, fmt.Errorf("intake task %s: %w", taskID, ErrNotFound)
	}
	c := states[0]
	c.Task.Closed = c.ended()
	return &c.IntakeCandidate, nil
}

// lockIntake locks one intake task and reads the candidate as it stands under
// that lock. A task that is no idea's is ErrNotFound.
func lockIntake(tx *sql.Tx, taskID string) (*intakeState, error) {
	if err := lockRow(tx, "tasks", taskID); err != nil {
		return nil, err
	}
	out, err := loadIntake(context.Background(), tx, taskID)
	if err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("intake task %s: %w", taskID, ErrNotFound)
	}
	c := out[0]
	if c.Task.Assignee != "" {
		c.adopter = actorName(tx, c.Task.Assignee)
	}
	return c, nil
}

// lockIntakeOf is lockIntake by idea, nil for an idea its author has not
// shared. Every write on an idea calls it before it touches the idea's rows.
func lockIntakeOf(ctx context.Context, tx *sql.Tx, caller, ideaID string) (*intakeState, error) {
	i, err := getIdea(ctx, tx, caller, ideaID)
	if err != nil {
		return nil, err
	}
	if i.Task == "" {
		return nil, nil
	}
	return lockIntake(tx, i.Task)
}

// --- facts --------------------------------------------------------------

// isIntakeTask reports whether a task is an idea's intake task, at any stage.
func isIntakeTask(tx *sql.Tx, id string) (bool, error) {
	var yes bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM ideas WHERE task = $1)`, id).Scan(&yes); err != nil {
		return false, fmt.Errorf("look up the idea of task %s: %w", id, err)
	}
	return yes, nil
}

// refuseIntakeTask keeps the ordinary task and decision routes off an idea in
// intake, for good: a gate is recorded on the Intake page or not at all.
func refuseIntakeTask(tx *sql.Tx, ids ...string) error {
	for _, id := range ids {
		if yes, err := isIntakeTask(tx, id); err != nil {
			return err
		} else if yes {
			return intakeOnly(id)
		}
	}
	return nil
}

// refuseIntakeRename keeps an idea's intake task on the ref its dossier was
// recorded under.
func refuseIntakeRename(tx *sql.Tx, id string) error {
	if yes, err := isIntakeTask(tx, id); err != nil || !yes {
		return err
	}
	return intakeRefusal(ErrProcess, "%s is an idea in intake. Its dossier names it, so it keeps that number.", id)
}

func intakeOnly(taskID string) error {
	return intakeRefusal(ErrProcess, "%s is an idea in intake. Take its next step on its Intake page instead.", taskID)
}

// intakeEvent reports whether an event type may be recorded on an intake
// task. Everything else a person can do to a task is refused there.
func intakeEvent(typ string) bool {
	switch typ {
	case "task.assigned", "task.unassigned":
		return true
	}
	return strings.HasPrefix(typ, "idea.") || strings.HasPrefix(typ, "document.") || strings.HasPrefix(typ, "intake.")
}

// settleIntakeFact runs last in every recorded event. For an event about an
// idea in intake it holds the three promises the dossier's revision rests on:
// only intake's own acts are recorded there, nothing is recorded after the
// idea ended, and the newest fact has the highest id.
func settleIntakeFact(tx *sql.Tx, eventID int64, source, typ string) error {
	if source != "cli" && source != "web" {
		return nil
	}
	for _, p := range []string{"approval.", "agent_session.", "lease."} {
		if strings.HasPrefix(typ, p) {
			return nil
		}
	}
	var task string
	err := tx.QueryRow(
		`SELECT i.task FROM events e JOIN ideas i ON i.task = e.payload ->> 'task'
		  WHERE e.id = $1 AND i.deleted_at IS NULL`, eventID).Scan(&task)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("look up intake task of event %d: %w", eventID, err)
	}
	if !intakeEvent(typ) {
		return intakeOnly(task)
	}

	c, err := lockIntake(tx, task)
	if err != nil {
		return err
	}
	if c.ended() {
		// The act that ends an idea is its last fact.
		var ending bool
		if err := tx.QueryRow(
			`SELECT EXISTS (SELECT 1 FROM state_log WHERE entity_kind = 'task' AND entity_id = $1
			    AND event_id = $2 AND change ->> 'field' = 'state')`, task, eventID).Scan(&ending); err != nil {
			return fmt.Errorf("look up the end of %s: %w", task, err)
		}
		if !ending {
			return c.requireOpen()
		}
	}
	// An event takes its id before it takes the task's lock, so a fact that
	// waited can carry a lower id than one that is already in the dossier.
	// Hiding it under the current revision would leave that revision with two
	// meanings.
	var before int64
	if err := tx.QueryRow(
		`SELECT COALESCE(max(e.id), 0) FROM events e
		  WHERE e.payload ->> 'task' = $1 AND e.txid <> pg_current_xact_id() AND `+dossierFact, task).Scan(&before); err != nil {
		return fmt.Errorf("read revision of %s: %w", task, err)
	}
	if eventID <= before {
		return intakeRefusal(ErrProcess, "Somebody else changed this idea at the same moment. Read it again, then try once more.")
	}
	return nil
}

// --- adopting -----------------------------------------------------------

// AssignTaskAs is AssignTask on behalf of by. On an idea in intake assigning
// is adopting: it takes a person, anyone may name the first one, and after
// that only the adopter or an administrator hands the idea on. Whoever takes an
// idea on joins the Crew of the intake project with it, on record: a named
// person is all the Sunstone Way asks for. It reports whether the task was an
// idea's; naming the person who already has it is ErrNoChange.
func AssignTaskAs(tx *sql.Tx, now time.Time, id, assignee, by string, admin bool, eventID int64) (adopted bool, err error) {
	if yes, err := isIntakeTask(tx, id); err != nil {
		return false, err
	} else if !yes {
		return false, AssignTask(tx, now, id, assignee, eventID)
	}
	human, err := isHuman(tx, assignee)
	if err != nil {
		return true, err
	}
	if !human {
		return true, intakeRefusal(ErrInvalidInput, "%q is not a person in Worklode. A named person adopts an idea and takes it through Selection.", actorName(tx, assignee))
	}
	// The project before the task, in the one lock order. A refusal below takes
	// the new Crew row back with it.
	if err := joinIntakeCrew(tx, now, id, assignee, by); err != nil {
		return true, err
	}
	c, err := lockIntake(tx, id)
	if err != nil {
		return true, err
	}
	if err := c.requireOpen(); err != nil {
		return true, err
	}
	if err := c.requireHandover(by, admin); err != nil {
		return true, err
	}
	if c.Task.Assignee == assignee {
		return true, ErrNoChange
	}
	return true, setAssignee(tx, now, c, assignee, eventID)
}

// joinIntakeCrew puts a person on the Crew of the project an idea's task is in,
// unless they are on it.
func joinIntakeCrew(tx *sql.Tx, now time.Time, taskID, actor, by string) error {
	var project string
	if err := tx.QueryRow(`SELECT project_id FROM tasks WHERE id = $1`, taskID).Scan(&project); err != nil {
		return fmt.Errorf("find the project of task %s: %w", taskID, err)
	}
	// The project row first: two ideas adopted by one person at one moment
	// would both find them missing from the Crew.
	if err := requireOpenProject(tx, project); err != nil {
		return err
	}
	if on, err := isCrewMember(tx, project, actor); err != nil || on {
		return err
	}
	role := ParticipantRoles()[0]
	eventID, err := InsertEventTx(tx, now, "cli", "crew.member_added", map[string]any{
		"project": project, "actor": actor, "roles": []string{role},
		"lead": false, "deputy": false, "by": by,
	})
	if err != nil {
		return err
	}
	return AddParticipant(tx, now, project, actor, role, false, false, by, eventID)
}

// UnassignTaskAs is UnassignTask on behalf of by. An idea can be given back
// until Selection starts; after that it is handed on.
func UnassignTaskAs(tx *sql.Tx, now time.Time, id, by string, admin bool, eventID int64) error {
	c, err := lockIntake(tx, id)
	if errors.Is(err, ErrNotFound) {
		return UnassignTask(tx, now, id, eventID)
	}
	if err != nil {
		return err
	}
	if err := c.requireOpen(); err != nil {
		return err
	}
	if c.Task.Assignee == "" {
		return ErrNoChange
	}
	if err := c.requireHandover(by, admin); err != nil {
		return err
	}
	if len(c.Gates) > 0 {
		return intakeRefusal(ErrProcess, "Selection has started, so this idea needs somebody who takes it on. Assign it to another person instead.")
	}
	return setAssignee(tx, now, c, "", eventID)
}

// requireHandover admits the current adopter and administrators. Nobody is
// asked before an idea is adopted for the first time.
func (c *intakeState) requireHandover(by string, admin bool) error {
	if a := c.Task.Assignee; a != "" && a != by && !admin {
		return intakeRefusal(ErrForbidden, "%s adopted this idea. Only %s or an administrator can hand it to somebody else.", c.adopter, c.adopter)
	}
	return nil
}

func setAssignee(tx *sql.Tx, now time.Time, c *intakeState, assignee string, eventID int64) error {
	if _, err := tx.Exec(`UPDATE tasks SET assignee = $1, updated_at = $2 WHERE id = $3`,
		nullIfEmpty(assignee), now.UTC(), c.Task.ID); err != nil {
		return fmt.Errorf("assign task %s: %w", c.Task.ID, err)
	}
	return LogChange(tx, "task", c.Task.ID, eventID,
		map[string]string{"field": "assignee", "old": c.Task.Assignee, "new": assignee})
}

// isHuman reports whether an existing actor is a person.
func isHuman(tx *sql.Tx, actorID string) (bool, error) {
	var kind string
	err := tx.QueryRow(`SELECT kind FROM actors WHERE id = $1`, actorID).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read kind of actor %s: %w", actorID, err)
	}
	return kind == "human", nil
}

// --- Selection ----------------------------------------------------------

// intakeAct records one act of the adopter on one candidate and returns the
// candidate as it then stands. act runs under the task's lock.
func (s *Store) intakeAct(ctx context.Context, caller, taskID, typ string, fields map[string]any,
	act func(tx *sql.Tx, now time.Time, eventID int64, c *intakeState) error) (*model.IntakeCandidate, error) {
	return s.intakeActAs(ctx, caller, taskID, typ, fields, nil,
		func(tx *sql.Tx, now time.Time, eventID int64, c *intakeState) error {
			if err := c.requireAdopter(caller); err != nil {
				return err
			}
			return act(tx, now, eventID, c)
		})
}

// intakeActAs is intakeAct for the acts that are not the adopter's alone: act
// decides who may. before, when set, runs ahead of the task's lock, for what
// has to lock the project first.
func (s *Store) intakeActAs(ctx context.Context, caller, taskID, typ string, fields map[string]any,
	before func(tx *sql.Tx, now time.Time) error,
	act func(tx *sql.Tx, now time.Time, eventID int64, c *intakeState) error) (*model.IntakeCandidate, error) {
	ext, err := randomExternalID()
	if err != nil {
		return nil, err
	}
	members := map[string]any{"task": taskID, "actor": caller}
	for k, v := range fields {
		members[k] = v
	}
	payload, err := EventPayload(members)
	if err != nil {
		return nil, err
	}
	now := s.Now().UTC().Truncate(time.Second)
	_, _, err = s.RecordEvent(ctx, "cli", ext, typ, payload, func(tx *sql.Tx, eventID int64) error {
		if before != nil {
			if err := before(tx, now); err != nil {
				return err
			}
		}
		c, err := lockIntake(tx, taskID)
		if err != nil {
			return err
		}
		if err := c.requireOpen(); err != nil {
			return err
		}
		return act(tx, now, eventID, c)
	})
	if err != nil && !errors.Is(err, ErrNoChange) {
		return nil, err
	}
	return s.GetIntake(ctx, taskID)
}

// StartSelection opens Selection by posing Gate 1. The adopter starts it. On a
// person's own pitch that nobody has adopted, whoever starts Selection adopts it
// by doing so; only an AI's pitch needs a named person first (WL-REQ-125).
func (s *Store) StartSelection(ctx context.Context, caller, taskID string) (*model.IntakeCandidate, error) {
	var adopts bool
	return s.intakeActAs(ctx, caller, taskID, eventSelectionStarted, nil,
		func(tx *sql.Tx, now time.Time) (err error) {
			if adopts, err = startAdopts(tx, taskID, caller); err != nil || !adopts {
				return err
			}
			return joinIntakeCrew(tx, now, taskID, caller, caller)
		},
		func(tx *sql.Tx, now time.Time, eventID int64, c *intakeState) error {
			if c.Task.Assignee == "" && adopts {
				if err := setAssignee(tx, now, c, caller, eventID); err != nil {
					return err
				}
				c.Task.Assignee = caller
			}
			if err := c.requireAdopter(caller); err != nil {
				return err
			}
			if len(c.Gates) > 0 {
				return intakeRefusal(ErrProcess, "Selection has already started on this idea.")
			}
			return poseGate(tx, c, intakeGate1)
		})
}

// startAdopts reports whether starting Selection makes caller the adopter: a
// person starts it, on a pitch a person wrote and nobody has adopted.
func startAdopts(tx *sql.Tx, taskID, caller string) (bool, error) {
	var yes bool
	err := tx.QueryRow(`SELECT EXISTS (
			SELECT 1 FROM ideas i JOIN tasks t ON t.id = i.task JOIN actors w ON w.id = i.author JOIN actors c ON c.id = $2
			 WHERE i.task = $1 AND COALESCE(t.assignee, '') = '' AND w.kind = 'human' AND c.kind = 'human')`,
		taskID, caller).Scan(&yes)
	if err != nil {
		return false, fmt.Errorf("read who adopted %s: %w", taskID, err)
	}
	return yes, nil
}

// poseGate asks the next question of a group. The first row is keyed by the
// group, later ones gate1-2, gate1-3 and so on.
func poseGate(tx *sql.Tx, c *intakeState, group string) error {
	n := 1
	for _, g := range c.Gates {
		if g.Group == group {
			n++
		}
	}
	d := model.Decision{Key: group, Group: group,
		Question: "Authorize bounded pre-research?", ResponseType: "yes_no"}
	if group == intakeGate2 {
		d.Question, d.ResponseType = "Accept, narrow, park, or stop?", "single_select_notes"
		d.Options = []model.DecisionOption{{Label: "accept"}, {Label: "narrow"}, {Label: "park"}, {Label: "stop"}}
	}
	if n > 1 {
		d.Key = fmt.Sprintf("%s-%d", group, n)
	}
	_, err := InsertDecision(tx, c.Task.ID, d)
	return err
}

// RecordGate1 answers Gate 1. A yes accepts the idea and authorizes
// pre-research, and needs this round's litmus test. A no or an unsure is kept
// and the question is asked again.
func (s *Store) RecordGate1(ctx context.Context, caller, taskID string, in model.Gate1Input) (*model.IntakeCandidate, error) {
	in.Value = strings.TrimSpace(in.Value)
	if !slices.Contains([]string{"yes", "no", "unsure"}, in.Value) {
		return nil, &FieldError{Field: "value", Msg: "Answer Gate 1 with yes, no or unsure."}
	}
	return s.intakeAct(ctx, caller, taskID, eventGateAnswered, map[string]any{"gate": intakeGate1, "answer": in.Value},
		func(tx *sql.Tx, now time.Time, _ int64, c *intakeState) error {
			open, err := c.requireGate(intakeGate1)
			if err != nil {
				return err
			}
			if in.Value == "yes" && !c.litmus {
				return intakeRefusal(ErrProcess, "Record a litmus test for this round before you answer yes at Gate 1.")
			}
			if _, err := answerDecision(tx, now, taskID, open.Key, caller,
				model.DecisionAnswer{Value: in.Value, Notes: strings.TrimSpace(in.Notes)}); err != nil {
				return err
			}
			if in.Value == "yes" {
				return poseGate(tx, c, intakeGate2)
			}
			return poseGate(tx, c, intakeGate1)
		})
}

// RecordGate2 answers Gate 2, which needs this round's pre-research. Accept
// and narrow pass the idea on to Editorial Evaluation. Park asks the question
// again. Stop ends the idea.
func (s *Store) RecordGate2(ctx context.Context, caller, taskID string, in model.Gate2Input) (*model.IntakeCandidate, error) {
	in.Picked, in.Notes = strings.TrimSpace(in.Picked), strings.TrimSpace(in.Notes)
	if !slices.Contains([]string{"accept", "narrow", "park", "stop"}, in.Picked) {
		return nil, &FieldError{Field: "picked", Msg: "Answer Gate 2 with accept, narrow, park or stop."}
	}
	if in.Picked == "narrow" && in.Notes == "" {
		return nil, &FieldError{Field: "notes", Msg: "Write down the narrowed question."}
	}
	return s.intakeAct(ctx, caller, taskID, eventGateAnswered, map[string]any{"gate": intakeGate2, "answer": in.Picked},
		func(tx *sql.Tx, now time.Time, eventID int64, c *intakeState) error {
			open, err := c.requireGate(intakeGate2)
			if err != nil {
				return err
			}
			if !c.preResearch {
				return intakeRefusal(ErrProcess, "Record the pre-research findings of this round before Gate 2.")
			}
			if _, err := answerDecision(tx, now, taskID, open.Key, caller,
				model.DecisionAnswer{Picked: []string{in.Picked}, Notes: in.Notes}); err != nil {
				return err
			}
			switch in.Picked {
			case "park":
				return poseGate(tx, c, intakeGate2)
			case "stop":
				return endIntakeTask(tx, now, c, "abandoned", eventID)
			}
			return nil
		})
}

// endIntakeTask closes the intake task. It is the one way to close it:
// transitionKnown refuses every other caller.
func endIntakeTask(tx *sql.Tx, now time.Time, c *intakeState, to string, eventID int64) error {
	return applyTransition(tx, now, c.Task.ID, c.Task.State, c.Task.State, to, eventID)
}
