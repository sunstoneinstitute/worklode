// intake.go is the way from a shared idea to an approved one (WL-REQ-1609,
// WL-REQ-1610). A shared idea has an intake task. Somebody adopts it, takes it
// through Selection (Gate 1, pre-research, Gate 2), and an Editor and a
// Science Lead sign off the exact dossier they read. promotion.go turns the
// second sign-off into a project.
//
// Where an idea stands is never stored. It is read from the gate rows, the
// findings of the current round and the task itself, and exactly one gate row
// is unanswered while the idea is in Selection.
//
// The dossier's revision is ev<N>, the id of the newest fact recorded on the
// intake task (dossierFact). settleIntakeFact runs at the end of every
// recorded event and keeps that true: it refuses an act that does not belong
// on an idea, refuses a fact that another one overtook, and moves the open
// sign-offs along when a fact lands under them.
//
// Every writer here locks the task row before the idea's rows and the
// approvals, so a decision and a new fact cannot pass each other.
package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
	"github.com/sunstoneinstitute/worklode/internal/refkind"
)

const (
	intakeGate1 = "gate1"
	intakeGate2 = "gate2"

	// editorialLane prefixes the lanes that sign off an idea's dossier.
	editorialLane = "editorial/"
	// dossierTarget is what a flow calls the dossier those lanes govern.
	dossierTarget = "dossier"

	eventSelectionStarted = "intake.selection_started"
	eventGateAnswered     = "intake.gate_answered"
	eventProposalChanged  = "intake.proposal_changed"
	eventIntakeParked     = "intake.parked"
	eventIntakeClosed     = "intake.closed"
	eventIntakePromoted   = "intake.promoted"
)

// storyLabels are the labels a promoted project carries, and what picks its
// approval flow.
var storyLabels = map[string]string{"kind": "sunstone-story"}

// dossierFact selects, among the events e about one task, the facts its
// dossier is made of: what people did, except asking for, giving and
// withdrawing sign-offs, and except the promotion, which would otherwise
// outdate the very revision it promotes.
const dossierFact = `e.payload ? 'task' AND e.source IN ('cli', 'web')
	AND e.type NOT LIKE 'approval.%' AND e.type NOT LIKE 'agent\_session.%'
	AND e.type NOT LIKE 'lease.%' AND e.type <> 'intake.promoted'`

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
			EXISTS (SELECT 1 FROM idea_findings f WHERE f.idea = i.id AND f.round = i.round AND f.kind = 'pre_research'),
			COALESCE((SELECT g.from_id FROM entity_edges g
			           WHERE g.rel = 'seeded_by' AND g.from_kind = 'project' AND g.to_kind = 'task' AND g.to_id = i.task
			           ORDER BY g.created_at LIMIT 1), '')
		FROM ideas i
		WHERE i.task = ANY($1) AND i.deleted_at IS NULL`
	intakeTaskQuery  = `SELECT ` + taskColumns + ` FROM tasks WHERE id = ANY($1)`
	intakeGatesQuery = `SELECT ` + decisionColumns + ` FROM decisions
		WHERE task_id = ANY($1) AND "group" IN ('gate1', 'gate2') ORDER BY position, id`
	intakeApprovalsQuery = `SELECT ` + approvalColumns + ` FROM approvals
		WHERE entity_kind = 'task' AND entity_id = ANY($1) AND lane LIKE 'editorial/%' ORDER BY id DESC`
	intakeAdoptersQuery = `SELECT DISTINCT entity_id, change ->> 'new' FROM state_log
		WHERE entity_kind = 'task' AND entity_id = ANY($1) AND change ->> 'field' = 'assignee' AND change ->> 'new' <> ''`
	intakeFactsQuery = `SELECT e.payload ->> 'task', e.id, e.type, COALESCE(e.payload ->> 'actor', ''), e.received_at,
			CASE WHEN e.type IN ('intake.parked', 'intake.closed') THEN COALESCE(e.payload ->> 'reason', '') ELSE '' END
		FROM events e WHERE e.payload ->> 'task' = ANY($1) AND ` + dossierFact + ` ORDER BY e.id`
)

// loadIntake reads the candidates of the given intake tasks, each with its whole
// dossier; intakelist.go reads many. A candidate whose task was deleted on its
// own is included: callers decide what that means.
func loadIntake(ctx context.Context, q rowQueryer, taskIDs ...string) ([]*intakeState, error) {
	rows, err := q.QueryContext(ctx, intakeQuery, taskIDs)
	if err != nil {
		return nil, fmt.Errorf("list intake: %w", err)
	}
	out, err := collectRows(rows, "list intake", func(r rowScanner) (*intakeState, error) {
		var c intakeState
		i, err := scanIdeaAnd(r, &c.Round, &c.litmus, &c.preResearch, &c.PromotedTo)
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
	if rows, err = q.QueryContext(ctx, intakeApprovalsQuery, ids); err != nil {
		return nil, fmt.Errorf("read editorial sign-offs: %w", err)
	}
	approvals, err := groupRows(rows, "read editorial sign-offs", func(r rowScanner) (string, model.Approval, error) {
		a, err := byValue(scanApproval)(r)
		return a.EntityID, a, err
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
		err := r.Scan(&task, &id, &f.Type, &f.Actor, &f.At, &f.Reason)
		f.Revision, f.At = dossierRevision(id), f.At.UTC()
		return task, f, err
	})
	if err != nil {
		return nil, err
	}
	if rows, err = q.QueryContext(ctx, intakeAdoptersQuery, ids); err != nil {
		return nil, fmt.Errorf("read adopters: %w", err)
	}
	adopters, err := groupRows(rows, "read adopters", func(r rowScanner) (task, actor string, err error) {
		err = r.Scan(&task, &actor)
		return task, actor, err
	})
	if err != nil {
		return nil, err
	}
	for _, c := range out {
		id := c.Idea.Task
		c.Adopters = adopters[id]
		if t := tasks[id]; len(t) == 1 {
			c.Task = t[0]
		}
		c.Gates, c.Approvals, c.Facts = nonNil(gates[id]), nonNil(approvals[id]), nonNil(facts[id])
		c.derive()
	}
	return out, nil
}

// dossierRevision spells the revision one event creates.
func dossierRevision(eventID int64) string { return "ev" + strconv.FormatInt(eventID, 10) }

// dossierRevisionID is dossierRevision's inverse, 0 for anything else.
func dossierRevisionID(revision string) int64 {
	n, _ := strconv.ParseInt(strings.TrimPrefix(revision, "ev"), 10, 64)
	return n
}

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
	slices.SortStableFunc(c.Approvals, func(a, b model.Approval) int {
		return cmp.Or(
			cmp.Compare(dossierRevisionID(b.SubjectRevision), dossierRevisionID(a.SubjectRevision)),
			cmp.Compare(a.Lane, b.Lane))
	})
	c.Phase, c.Step = c.place()
	c.Refusal = c.refusal()
	c.Ended = c.ending()
}

// refusedSignOff is the sign-off that ended the round, nil for any other round.
// A round asks for the sign-offs again whenever the dossier changes, so one that
// nobody has to give any more, on an idea no gate is open on, was refused.
// intakeSentBackFrom says the same in SQL.
func (c *intakeState) refusedSignOff() *model.Approval {
	var refused *model.Approval
	for i := range c.Approvals {
		switch c.Approvals[i].State {
		case "awaiting":
			return nil
		case "rejected", "changes_requested":
			if refused == nil { // newest revision first
				refused = &c.Approvals[i]
			}
		}
	}
	return refused
}

// refusal is what an idea at step refused waits for, nil at any other step.
func (c *intakeState) refusal() *model.IntakeRefusal {
	if c.Step != model.StepRefused {
		return nil
	}
	a := c.refusedSignOff()
	r := &model.IntakeRefusal{Lane: a.Lane, Role: deref(a.RequiredRole), By: deref(a.ResolvingActor), Reason: deref(a.DecisionNote)}
	if a.ResolvedAt != nil {
		r.At = a.ResolvedAt.UTC()
	}
	r.Parked = c.parkedBefore(math.MaxInt64)
	return r
}

// parkedBefore is how the idea was last parked after it was sent back and
// before one event, nil when it was not.
func (c *intakeState) parkedBefore(eventID int64) *model.IntakeParked {
	refused := dossierRevisionID(c.refusedSignOff().SubjectRevision)
	for _, f := range slices.Backward(c.Facts) {
		if id := dossierRevisionID(f.Revision); f.Type == eventIntakeParked && id > refused && id < eventID {
			return &model.IntakeParked{By: f.Actor, At: f.At, Reason: f.Reason}
		}
	}
	return nil
}

// ending is who stopped or closed a killed idea and why, nil for any other.
func (c *intakeState) ending() *model.IntakeEnd {
	if c.Phase != model.IntakeKilled {
		return nil
	}
	if n := len(c.Facts); n > 0 && c.Facts[n-1].Type == eventIntakeClosed {
		f := c.Facts[n-1]
		return &model.IntakeEnd{By: f.Actor, At: f.At, Reason: f.Reason}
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
	case c.PromotedTo != "":
		return model.IntakePromoted, model.StepDone
	case deliveredStateSet[c.Task.State]:
		return model.IntakeKilled, model.StepDone
	case len(c.Gates) == 0 && c.Task.Assignee == "":
		return model.IntakeIdea, model.StepAdopt
	case len(c.Gates) == 0:
		return model.IntakeSelection, model.StepStartSelection
	case open == nil && c.refusedSignOff() != nil:
		return model.IntakeEditorial, model.StepRefused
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
	return c.Phase == model.IntakePromoted || c.Phase == model.IntakeKilled
}

// requireOpen refuses any further write once an idea has ended.
func (c *intakeState) requireOpen() error {
	switch {
	case c.Task.Tombstone != nil:
		return intakeRefusal(ErrProcess, "The intake task of this idea was deleted, so the idea can only be deleted too.")
	case c.Phase == model.IntakePromoted:
		return intakeRefusal(ErrProcess, "This idea became the project %s. Its dossier is kept as it was approved and cannot change any more.", c.PromotedTo)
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
	case c.Refusal != nil && c.Task.Tombstone == nil:
		_, somebody := editorialRole(c.Refusal.Lane, c.Refusal.Role)
		return intakeRefusal(ErrProcess, "Selection has started, so this idea is kept on record. %s can close it.", somebody)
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

// editorialRole names the role behind an editorial lane in a sentence: the one
// who acted, and whoever may act.
func editorialRole(lane, role string) (the, somebody string) {
	switch strings.TrimPrefix(lane, editorialLane) {
	case "editor":
		return "The Editor", "An Editor"
	case "science-lead":
		return "The Science Lead", "The Science Lead"
	}
	return "The role " + role, "Somebody with the role " + role
}

// notYourMove refuses an act on an idea that waits for the role that sent it
// back.
func (c *intakeState) notYourMove(kind error) error {
	the, somebody := editorialRole(c.Refusal.Lane, c.Refusal.Role)
	return intakeRefusal(kind, "%s sent this back. %s says what happens next: revise, park or close.", the, somebody)
}

// requireMover admits a person who holds the role that sent the idea back, now
// and not when it was sent back (WL-REQ-1609). It judges nothing, so it is open
// to the author and the adopter too. staleGroups says that caller's login
// groups are too old to go by (WL-REQ-1608).
func (c *intakeState) requireMover(tx *sql.Tx, caller string, staleGroups bool) error {
	var holds bool
	err := tx.QueryRow(`SELECT kind = 'human' AND COALESCE(groups @> to_jsonb($2::text), false) FROM actors WHERE id = $1`,
		caller, c.Refusal.Role).Scan(&holds)
	switch {
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("read the login groups of %s: %w", caller, err)
	case !holds:
		return c.notYourMove(ErrForbidden)
	case staleGroups:
		return intakeRefusal(ErrForbidden, "Your role was last read from your login more than 24 hours ago. Log in again (lode login, or reconnect the MCP connector), then take the next step.")
	}
	return nil
}

// currentSignOffs are the editorial rows on the dossier as it stands. None of
// them counts any more once one was refused.
func currentSignOffs(c *model.IntakeCandidate) []model.Approval {
	if c.Refusal != nil {
		return nil
	}
	var out []model.Approval
	for _, a := range c.Approvals {
		if a.SubjectRevision == c.Revision {
			out = append(out, a)
		}
	}
	return out
}

// --- reading ------------------------------------------------------------

// GetIntake returns one candidate by its intake task, ErrNotFound when the
// task is not an idea's. It reads from one snapshot, so the revision and the
// sign-offs on it always agree.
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

// refuseIntakeRename keeps an idea's intake task on the ref its dossier and
// sign-offs were recorded under.
func refuseIntakeRename(tx *sql.Tx, id string) error {
	if yes, err := isIntakeTask(tx, id); err != nil || !yes {
		return err
	}
	return intakeRefusal(ErrProcess, "%s is an idea in intake. Its sign-offs name it, so it keeps that number.", id)
}

func intakeOnly(taskID string) error {
	return intakeRefusal(ErrProcess, "%s is an idea in intake. Take its next step on its Intake page instead.", taskID)
}

// RefuseAdHocSignOff refuses a sign-off filed by hand on an idea in intake.
// Gate 2 opens the two that count.
func RefuseAdHocSignOff(tx *sql.Tx, entityKind, entityID string) error {
	if entityKind != "task" {
		return nil
	}
	if yes, err := isIntakeTask(tx, entityID); err != nil || !yes {
		return err
	}
	return intakeRefusal(ErrProcess, "%s is an idea in intake. Gate 2 asks the Editor and the Science Lead for their sign-off; nobody can add one by hand.", entityID)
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
// idea ended, and the newest fact has the highest id. While the sign-offs are
// open it then moves them to the new revision.
func settleIntakeFact(tx *sql.Tx, now time.Time, eventID int64, source, typ string) error {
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
	// Hiding it under the current revision would let an approver sign off
	// something they never saw.
	var before int64
	if err := tx.QueryRow(
		`SELECT COALESCE(max(e.id), 0) FROM events e
		  WHERE e.payload ->> 'task' = $1 AND e.txid <> pg_current_xact_id() AND `+dossierFact, task).Scan(&before); err != nil {
		return fmt.Errorf("read revision of %s: %w", task, err)
	}
	if eventID <= before {
		return intakeRefusal(ErrProcess, "Somebody else changed this idea at the same moment. Read it again, then try once more.")
	}
	if c.Step != model.StepSignOff {
		return nil
	}
	return moveSignOffs(tx, now, c, dossierRevision(before))
}

// moveSignOffs carries the sign-offs on revision from over to the dossier as
// it now stands. An open one moves; a given one stays with what its approver
// read, and its lane is asked again.
func moveSignOffs(tx *sql.Tx, now time.Time, c *intakeState, from string) error {
	if from == c.Revision {
		return nil
	}
	for _, a := range c.Approvals {
		if a.SubjectRevision != from {
			continue
		}
		switch a.State {
		case "awaiting":
			if _, err := tx.Exec(`UPDATE approvals SET subject_revision = $2 WHERE id = $1`, a.ID, c.Revision); err != nil {
				return fmt.Errorf("move sign-off %d to %s: %w", a.ID, c.Revision, err)
			}
		case "approved":
			if _, err := InsertAwaitingApproval(tx, now, "task", c.Task.ID, c.Revision, a.Lane,
				a.RequiredRole, a.RequiredActor, a.CreatedBy); err != nil {
				return err
			}
		}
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
			// Before the adopter's own rule, so that everybody reads whose turn it is.
			if typ == eventGateAnswered && c.Refusal != nil {
				return c.notYourMove(ErrForbidden)
			}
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

// StartSelection opens a round of Selection by posing Gate 1. The adopter starts
// the first. On a person's own pitch that nobody has adopted, whoever starts
// Selection adopts it by doing so; only an AI's pitch needs a named person first
// (WL-REQ-125). Every later round is a move of the role that sent the idea back
// (requireMover, which staleGroups is for).
func (s *Store) StartSelection(ctx context.Context, caller, taskID string, staleGroups bool) (*model.IntakeCandidate, error) {
	var adopts bool
	return s.intakeActAs(ctx, caller, taskID, eventSelectionStarted, nil,
		func(tx *sql.Tx, now time.Time) (err error) {
			if adopts, err = startAdopts(tx, taskID, caller); err != nil || !adopts {
				return err
			}
			return joinIntakeCrew(tx, now, taskID, caller, caller)
		},
		func(tx *sql.Tx, now time.Time, eventID int64, c *intakeState) error {
			started := intakeRefusal(ErrProcess, "Selection has already started on this idea.")
			switch {
			case c.Refusal != nil:
				return c.startNextRound(tx, caller, staleGroups, eventID)
			case c.Round > 1:
				return started
			}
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
				return started
			}
			return poseGate(tx, c, intakeGate1)
		})
}

// startNextRound has an idea that was sent back revised.
func (c *intakeState) startNextRound(tx *sql.Tx, caller string, staleGroups bool, eventID int64) error {
	if err := c.requireMover(tx, caller, staleGroups); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE ideas SET round = round + 1 WHERE task = $1`, c.Task.ID); err != nil {
		return fmt.Errorf("start the next round of %s: %w", c.Task.ID, err)
	}
	if err := MergeEventPayload(tx, eventID, map[string]any{"round": c.Round + 1}); err != nil {
		return err
	}
	return poseGate(tx, c, intakeGate1)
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
// and narrow store the proposed project and ask the Editor and the Science
// Lead for their sign-off. Park asks the question again. Stop ends the idea.
func (s *Store) RecordGate2(ctx context.Context, caller, taskID string, in model.Gate2Input, flows []model.ApprovalFlow) (*model.IntakeCandidate, error) {
	in.Picked, in.Notes = strings.TrimSpace(in.Picked), strings.TrimSpace(in.Notes)
	if !slices.Contains([]string{"accept", "narrow", "park", "stop"}, in.Picked) {
		return nil, &FieldError{Field: "picked", Msg: "Answer Gate 2 with accept, narrow, park or stop."}
	}
	passes := in.Picked == "accept" || in.Picked == "narrow"
	if in.Picked == "narrow" && in.Notes == "" {
		return nil, &FieldError{Field: "notes", Msg: "Write down the narrowed question."}
	}
	if passes && in.Proposal == nil {
		return nil, &FieldError{Field: "proposal", Msg: "Describe the project this idea would become: its key, name, lead and dates."}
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
			if err := checkProposal(tx, in.Proposal); err != nil {
				return err
			}
			if err := saveProposal(tx, c, in.Proposal); err != nil {
				return err
			}
			return openEditorialSignOffs(tx, now, c, flows, dossierRevision(eventID))
		})
}

// openEditorialSignOffs asks every editorial lane of the story flow for its sign-off
// on one revision.
func openEditorialSignOffs(tx *sql.Tx, now time.Time, c *intakeState, flows []model.ApprovalFlow, revision string) error {
	lanes := editorialLanes(flows)
	if len(lanes) == 0 {
		return intakeRefusal(ErrProcess, "This Worklode has no approval flow that names an Editor and a Science Lead for stories. An administrator has to add one first.")
	}
	by := FlowActorID
	for _, r := range lanes {
		if _, err := InsertAwaitingApproval(tx, now, "task", c.Task.ID, revision, r.Lane, &r.Role, nil, &by); err != nil {
			return err
		}
	}
	return nil
}

// endIntakeTask closes the intake task. It is the one way to close it:
// transitionKnown refuses every other caller.
func endIntakeTask(tx *sql.Tx, now time.Time, c *intakeState, to string, eventID int64) error {
	return applyTransition(tx, now, c.Task.ID, c.Task.State, c.Task.State, to, eventID)
}

// ParkIntake leaves an idea that was sent back where it is, with a reason. The
// role that sent it back can still have it revised or close it. Parking it
// again with the same reason changes nothing.
func (s *Store) ParkIntake(ctx context.Context, caller, taskID, reason string, staleGroups bool) (*model.IntakeCandidate, error) {
	if reason = strings.TrimSpace(reason); reason == "" {
		return nil, &FieldError{Field: "reason", Msg: "Say why you are parking this idea."}
	}
	return s.intakeActAs(ctx, caller, taskID, eventIntakeParked, map[string]any{"reason": reason}, nil,
		func(tx *sql.Tx, _ time.Time, eventID int64, c *intakeState) error {
			if err := c.requireRefused(tx, caller, staleGroups, "parked", "park"); err != nil {
				return err
			}
			// The act's own event is a fact of the dossier already.
			if p := c.parkedBefore(eventID); p != nil && p.Reason == reason {
				return ErrNoChange
			}
			return nil
		})
}

// CloseIntake ends an idea that was sent back, with a reason.
func (s *Store) CloseIntake(ctx context.Context, caller, taskID, reason string, staleGroups bool) (*model.IntakeCandidate, error) {
	if reason = strings.TrimSpace(reason); reason == "" {
		return nil, &FieldError{Field: "reason", Msg: "Say why you are closing this idea."}
	}
	return s.intakeActAs(ctx, caller, taskID, eventIntakeClosed, map[string]any{"reason": reason}, nil,
		func(tx *sql.Tx, now time.Time, eventID int64, c *intakeState) error {
			if err := c.requireRefused(tx, caller, staleGroups, "closed", "stop"); err != nil {
				return err
			}
			return endIntakeTask(tx, now, c, "abandoned", eventID)
		})
}

// requireRefused admits the role that sent the idea back, and nobody on an idea
// that was not. done is what the act would have done to it, and atGate2 the
// answer that does so in Selection.
func (c *intakeState) requireRefused(tx *sql.Tx, caller string, staleGroups bool, done, atGate2 string) error {
	switch {
	case c.Refusal != nil:
		return c.requireMover(tx, caller, staleGroups)
	case c.Step == model.StepSignOff:
		return intakeRefusal(ErrProcess, "The Editor and the Science Lead are deciding on this idea. It can be %s if one of them sends it back.", done)
	default:
		return intakeRefusal(ErrProcess, "Only an idea that the Editor or the Science Lead sent back can be %s here. Any other is %s at Gate 2, where the person who adopted it answers %s.", done, done, atGate2)
	}
}

// --- the proposed project -----------------------------------------------

// projectKeyRe mirrors the projects_key_format CHECK constraint.
var projectKeyRe = regexp.MustCompile(`^[A-Z][A-Z0-9]{1,9}$`)

// PutProposal changes the proposed project while the sign-offs are open. It
// is a new fact, so a sign-off already given is asked for again.
func (s *Store) PutProposal(ctx context.Context, caller, taskID string, p model.LaunchProposal) (*model.IntakeCandidate, error) {
	return s.intakeAct(ctx, caller, taskID, eventProposalChanged, nil,
		func(tx *sql.Tx, _ time.Time, _ int64, c *intakeState) error {
			if c.Phase != model.IntakeEditorial {
				return intakeRefusal(ErrProcess, "The proposed project is part of Gate 2. Record Gate 2 with it.")
			}
			if err := checkProposal(tx, &p); err != nil {
				return err
			}
			return saveProposal(tx, c, &p)
		})
}

// saveProposal stores a checked proposal, ErrNoChange when it is the one
// already stored and the sign-offs are open on it.
func saveProposal(tx *sql.Tx, c *intakeState, p *model.LaunchProposal) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("encode proposal of %s: %w", c.Task.ID, err)
	}
	if c.Phase == model.IntakeEditorial {
		old, err := json.Marshal(c.Idea.Proposal)
		if err != nil {
			return fmt.Errorf("encode proposal of %s: %w", c.Task.ID, err)
		}
		if string(old) == string(raw) {
			return ErrNoChange
		}
	}
	if _, err := tx.Exec(`UPDATE ideas SET proposal = $2 WHERE task = $1`, c.Task.ID, raw); err != nil {
		return fmt.Errorf("save proposal of %s: %w", c.Task.ID, err)
	}
	return nil
}

// checkProposal trims a proposal and refuses one that could not become a
// project today. The key is checked again when the project is created.
func checkProposal(tx *sql.Tx, p *model.LaunchProposal) error {
	p.Key = strings.ToUpper(strings.TrimSpace(p.Key))
	p.Name, p.Lead = strings.TrimSpace(p.Name), strings.TrimSpace(p.Lead)
	p.ReviewDue, p.PublicationDue = strings.TrimSpace(p.ReviewDue), strings.TrimSpace(p.PublicationDue)
	switch {
	case !projectKeyRe.MatchString(p.Key):
		return &FieldError{Field: "key", Msg: "Give the project a key of 2 to 10 capital letters and digits that starts with a letter, for example RIVERS."}
	case slices.Contains(refkind.ReservedKeys(), p.Key):
		return &FieldError{Field: "key", Msg: p.Key + " is reserved. Choose another key."}
	case p.Name == "":
		return &FieldError{Field: "name", Msg: "Give the project a name."}
	case p.Lead == "":
		return &FieldError{Field: "lead", Msg: "Name the person who leads the project."}
	}
	for _, d := range []struct{ field, value, what string }{
		{"review_due", p.ReviewDue, "internal review"}, {"publication_due", p.PublicationDue, "publication"},
	} {
		if d.value == "" || ValidDue(d.value) != nil {
			return &FieldError{Field: d.field, Msg: "Give the date of the " + d.what + " as YYYY-MM-DD."}
		}
	}
	if p.PublicationDue < p.ReviewDue {
		return &FieldError{Field: "publication_due", Msg: "Publication cannot come before the internal review."}
	}
	if err := requirePerson(tx, "lead", p.Lead); err != nil {
		return err
	}
	seen := map[model.ProposedMember]bool{}
	for i := range p.Crew {
		m := &p.Crew[i]
		m.Actor, m.Role = strings.TrimSpace(m.Actor), strings.TrimSpace(m.Role)
		if m.Role == "" {
			m.Role = ParticipantRoles()[0]
		}
		if !validParticipantRoles[m.Role] {
			return &FieldError{Field: "crew", Msg: fmt.Sprintf("%q is not a Crew role. Choose one of %s.", m.Role, strings.Join(ParticipantRoles(), ", "))}
		}
		if err := requirePerson(tx, "crew", m.Actor); err != nil {
			return err
		}
		if seen[*m] {
			return &FieldError{Field: "crew", Msg: fmt.Sprintf("%s is named twice as %s.", actorName(tx, m.Actor), m.Role)}
		}
		seen[*m] = true
	}
	var taken bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM projects WHERE key = $1 OR id = $2)`,
		p.Key, promotedProjectID(p)).Scan(&taken); err != nil {
		return fmt.Errorf("look up project key %s: %w", p.Key, err)
	}
	if taken {
		return keyTaken(p.Key)
	}
	return nil
}

func keyTaken(key string) error {
	return intakeRefusal(ErrKeyTaken, "Another project already uses the key %s. The adopter has to choose another key in the proposal.", key)
}

// requirePerson is a FieldError unless id names a person.
func requirePerson(tx *sql.Tx, field, id string) error {
	human, err := isHuman(tx, id)
	if err != nil {
		return err
	}
	if !human {
		return &FieldError{Field: field, Msg: fmt.Sprintf("%q is not a person in Worklode. Name somebody who has logged in.", actorName(tx, id))}
	}
	return nil
}
