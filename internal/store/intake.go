// intake.go is the way of a shared idea into Selection (WL-REQ-1609). A shared
// idea has an intake task, and somebody adopts it.
//
// Where an idea stands is never stored. It is read from the task itself.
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
	"strconv"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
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
	adopter string // the adopter's name, for a refusal; "" without one
}

const (
	intakeQuery = `SELECT ` + ideaColumns + `, i.round
		FROM ideas i
		WHERE i.task = ANY($1) AND i.deleted_at IS NULL`
	intakeTaskQuery  = `SELECT ` + taskColumns + ` FROM tasks WHERE id = ANY($1)`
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
		i, err := scanIdeaAnd(r, &c.Round)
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
		c.Facts = nonNil(facts[id])
		c.derive()
	}
	return out, nil
}

// dossierRevision spells the revision one event creates.
func dossierRevision(eventID int64) string { return "ev" + strconv.FormatInt(eventID, 10) }

// derive fills in everything a candidate says about itself that no row says.
func (c *intakeState) derive() {
	if n := len(c.Facts); n > 0 {
		c.Revision = c.Facts[n-1].Revision
	}
	c.Phase, c.Step = c.place()
}

func (c *intakeState) place() (phase, step string) {
	switch {
	case deliveredStateSet[c.Task.State]:
		return model.IntakeKilled, model.StepDone
	case c.Task.Assignee == "":
		return model.IntakeIdea, model.StepAdopt
	default:
		return model.IntakeSelection, model.StepStartSelection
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

// requireDeletable admits the author and the adopter.
func (c *intakeState) requireDeletable(caller string) error {
	switch {
	case c.ended() && c.Task.Tombstone == nil:
		return c.requireOpen()
	case caller != c.Idea.Author && (caller == "" || caller != c.Task.Assignee):
		return intakeRefusal(ErrForbidden, "Only the author of this idea or the person who adopted it can delete it.")
	}
	return nil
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
		return c.requireOpen()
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

// UnassignTaskAs is UnassignTask on behalf of by.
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
