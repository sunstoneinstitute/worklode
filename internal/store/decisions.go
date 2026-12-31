package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// decisionKeyRe is the shape a Decision.Key must take: lowercase letters,
// digits and hyphens.
var decisionKeyRe = regexp.MustCompile(`^[a-z0-9-]+$`)

// decisionResponseTypes are the six response types WL-REQ-176 defines.
var decisionResponseTypes = []string{
	"single_select",
	"multi_select",
	"single_select_notes",
	"pick_or_freetext",
	"yes_no",
	"freetext",
}

// decisionTypesWithOptions are the response types that pose a set of
// options; yes_no and freetext answer without one.
var decisionTypesWithOptions = []string{
	"single_select",
	"multi_select",
	"single_select_notes",
	"pick_or_freetext",
}

// ValidateDecisionSpec checks the shape of a decision as it is posed (WL-REQ-1671):
// a routable key, a response_type the store recognizes with the
// options it needs and none it doesn't, and no answer yet. It does not
// check that the key is unique within the task — the database's UNIQUE
// constraint on (task, key) is the backstop for that.
func ValidateDecisionSpec(d model.Decision) error {
	if d.Key == "" {
		return fmt.Errorf("decision: key is required: %w", ErrInvalidInput)
	}
	if !decisionKeyRe.MatchString(d.Key) {
		return fmt.Errorf("decision %q: key must match [a-z0-9-]+: %w", d.Key, ErrInvalidInput)
	}
	if d.Question == "" {
		return fmt.Errorf("decision %q: question is required: %w", d.Key, ErrInvalidInput)
	}
	if !slices.Contains(decisionResponseTypes, d.ResponseType) {
		return fmt.Errorf("decision %q: response_type %q is not one of %v: %w",
			d.Key, d.ResponseType, decisionResponseTypes, ErrInvalidInput)
	}

	wantsOptions := slices.Contains(decisionTypesWithOptions, d.ResponseType)
	switch {
	case wantsOptions && len(d.Options) == 0:
		return fmt.Errorf("decision %q: options is required for %s: %w", d.Key, d.ResponseType, ErrInvalidInput)
	case !wantsOptions && len(d.Options) != 0:
		return fmt.Errorf("decision %q: options is not used by %s: %w", d.Key, d.ResponseType, ErrInvalidInput)
	}

	seenLabels := make(map[string]bool, len(d.Options))
	for _, opt := range d.Options {
		if opt.Label == "" {
			return fmt.Errorf("decision %q: an option has no label: %w", d.Key, ErrInvalidInput)
		}
		if seenLabels[opt.Label] {
			return fmt.Errorf("decision %q: option label %q is declared twice: %w", d.Key, opt.Label, ErrInvalidInput)
		}
		seenLabels[opt.Label] = true
	}

	if d.ResponseType != "multi_select" {
		if d.MinPicks != nil {
			return fmt.Errorf("decision %q: min_picks is only used by multi_select: %w", d.Key, ErrInvalidInput)
		}
		if d.MaxPicks != nil {
			return fmt.Errorf("decision %q: max_picks is only used by multi_select: %w", d.Key, ErrInvalidInput)
		}
	} else {
		if d.MinPicks != nil && *d.MinPicks < 1 {
			return fmt.Errorf("decision %q: min_picks must be at least 1: %w", d.Key, ErrInvalidInput)
		}
		if d.MaxPicks != nil {
			if *d.MaxPicks < 1 {
				return fmt.Errorf("decision %q: max_picks must be at least 1: %w", d.Key, ErrInvalidInput)
			}
			if *d.MaxPicks > len(d.Options) {
				return fmt.Errorf("decision %q: max_picks must be at most len(options): %w", d.Key, ErrInvalidInput)
			}
		}
		if d.MinPicks != nil && d.MaxPicks != nil && *d.MinPicks > *d.MaxPicks {
			return fmt.Errorf("decision %q: min_picks must be at most max_picks: %w", d.Key, ErrInvalidInput)
		}
	}

	if d.Answer != nil {
		return fmt.Errorf("decision %q: answer must be absent when posing: %w", d.Key, ErrInvalidInput)
	}
	if d.DecidedAt != nil {
		return fmt.Errorf("decision %q: decided_at must be absent when posing: %w", d.Key, ErrInvalidInput)
	}

	return nil
}

// validateAnswer checks a submitted answer against the decision's spec
// (WL-REQ-176): the fields its response_type uses hold values that satisfy
// its rule, and every field it doesn't use is empty. An answer that
// smuggles an unused field is refused, so what is stored is exactly what
// the type defines.
func validateAnswer(d model.Decision, a model.DecisionAnswer) error {
	switch d.ResponseType {
	case "single_select":
		if err := requireEmptyAnswerFields(d, a, "notes", "freetext", "value"); err != nil {
			return err
		}
		return requireSinglePick(d, a.Picked)

	case "multi_select":
		if err := requireEmptyAnswerFields(d, a, "notes", "freetext", "value"); err != nil {
			return err
		}
		return requireMultiPick(d, a.Picked)

	case "single_select_notes":
		if err := requireEmptyAnswerFields(d, a, "freetext", "value"); err != nil {
			return err
		}
		if a.Notes == "" {
			return fmt.Errorf("decision %q: notes is required for single_select_notes: %w", d.Key, ErrInvalidInput)
		}
		return requireSinglePick(d, a.Picked)

	case "pick_or_freetext":
		if err := requireEmptyAnswerFields(d, a, "notes", "value"); err != nil {
			return err
		}
		hasPick := len(a.Picked) > 0
		hasFreetext := a.Freetext != ""
		if hasPick == hasFreetext {
			return fmt.Errorf("decision %q: exactly one of picked or freetext is required for pick_or_freetext: %w",
				d.Key, ErrInvalidInput)
		}
		if hasPick {
			return requireSinglePick(d, a.Picked)
		}
		return nil

	case "yes_no":
		if err := requireEmptyAnswerFields(d, a, "picked", "notes", "freetext"); err != nil {
			return err
		}
		if a.Value != "yes" && a.Value != "no" && a.Value != "unsure" {
			return fmt.Errorf("decision %q: value must be yes, no or unsure: %w", d.Key, ErrInvalidInput)
		}
		return nil

	case "freetext":
		if err := requireEmptyAnswerFields(d, a, "picked", "notes", "value"); err != nil {
			return err
		}
		if a.Freetext == "" {
			return fmt.Errorf("decision %q: freetext is required for freetext: %w", d.Key, ErrInvalidInput)
		}
		return nil

	default:
		return fmt.Errorf("decision %q: response_type %q is not one of %v: %w",
			d.Key, d.ResponseType, decisionResponseTypes, ErrInvalidInput)
	}
}

// requireEmptyAnswerFields refuses an answer that sets any of the named
// DecisionAnswer fields ("picked", "notes", "freetext", "value") — fields
// the calling response_type does not define.
func requireEmptyAnswerFields(d model.Decision, a model.DecisionAnswer, fields ...string) error {
	for _, f := range fields {
		var set bool
		switch f {
		case "picked":
			set = len(a.Picked) != 0
		case "notes":
			set = a.Notes != ""
		case "freetext":
			set = a.Freetext != ""
		case "value":
			set = a.Value != ""
		}
		if set {
			return fmt.Errorf("decision %q: %s is not used by %s: %w", d.Key, f, d.ResponseType, ErrInvalidInput)
		}
	}
	return nil
}

// requireSinglePick refuses an answer whose picked does not name exactly
// one of d's offered option labels.
func requireSinglePick(d model.Decision, picked []string) error {
	if len(picked) != 1 {
		return fmt.Errorf("decision %q: picked must name exactly one option: %w", d.Key, ErrInvalidInput)
	}
	if !hasOptionLabel(d.Options, picked[0]) {
		return fmt.Errorf("decision %q: picked %q is not an offered option: %w", d.Key, picked[0], ErrInvalidInput)
	}
	return nil
}

// requireMultiPick refuses an answer whose picked repeats a label, names
// one that isn't offered, or falls outside [min_picks, max_picks] (default
// 1 and len(options)).
func requireMultiPick(d model.Decision, picked []string) error {
	min := 1
	if d.MinPicks != nil {
		min = *d.MinPicks
	}
	max := len(d.Options)
	if d.MaxPicks != nil {
		max = *d.MaxPicks
	}
	seen := make(map[string]bool, len(picked))
	for _, p := range picked {
		if !hasOptionLabel(d.Options, p) {
			return fmt.Errorf("decision %q: picked %q is not an offered option: %w", d.Key, p, ErrInvalidInput)
		}
		if seen[p] {
			return fmt.Errorf("decision %q: picked %q is repeated: %w", d.Key, p, ErrInvalidInput)
		}
		seen[p] = true
	}
	if len(picked) < min || len(picked) > max {
		return fmt.Errorf("decision %q: picked must name between %d and %d options: %w", d.Key, min, max, ErrInvalidInput)
	}
	return nil
}

func hasOptionLabel(opts []model.DecisionOption, label string) bool {
	for _, o := range opts {
		if o.Label == label {
			return true
		}
	}
	return false
}

// decisionColumns is the read list every decision scan uses, in the order
// scanDecision expects.
const decisionColumns = `id, task_id, key, position, "group", question, context,
	response_type, options, min_picks, max_picks, answer, COALESCE(decided_by, ''), decided_at`

func scanDecision(row rowScanner) (model.Decision, error) {
	var d model.Decision
	var options, answer []byte
	if err := row.Scan(&d.ID, &d.Task, &d.Key, &d.Position, &d.Group, &d.Question, &d.Context,
		&d.ResponseType, &options, &d.MinPicks, &d.MaxPicks, &answer, &d.DecidedBy, &d.DecidedAt); err != nil {
		return model.Decision{}, err
	}
	if len(options) > 0 {
		if err := json.Unmarshal(options, &d.Options); err != nil {
			return model.Decision{}, fmt.Errorf("decode options of %s/%s: %w", d.Task, d.Key, err)
		}
	}
	if len(answer) > 0 {
		d.Answer = &model.DecisionAnswer{}
		if err := json.Unmarshal(answer, d.Answer); err != nil {
			return model.Decision{}, fmt.Errorf("decode answer of %s/%s: %w", d.Task, d.Key, err)
		}
	}
	if d.DecidedAt != nil {
		utc := d.DecidedAt.UTC()
		d.DecidedAt = &utc
	}
	return d, nil
}

// ListDecisions returns the questions posed on a task, in authored order.
func (s *Store) ListDecisions(ctx context.Context, taskID string) ([]model.Decision, error) {
	var out []model.Decision
	err := s.Tx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = listDecisions(tx, taskID)
		return err
	})
	return out, err
}

func listDecisions(tx *sql.Tx, taskID string) ([]model.Decision, error) {
	rows, err := tx.Query(
		`SELECT `+decisionColumns+` FROM decisions WHERE task_id = $1 ORDER BY position, id`, taskID)
	if err != nil {
		return nil, fmt.Errorf("list decisions of %s: %w", taskID, err)
	}
	return collectRows(rows, "list decisions of "+taskID, scanDecision)
}

// ProjectDecisionRow is one question of ListProjectDecisions and what keeps
// the reader from answering it.
type ProjectDecisionRow struct {
	model.ProjectDecision
	Bar AnswerBar
	// Accepting is the draft document the question asks to accept, nil for every
	// question but MintAcceptDecision's
	Accepting *model.Doc
}

// ListProjectDecisions returns every question posed on a project's live
// tasks: the open ones first, those of the oldest task leading and each task's
// in authored order, then the answered and lapsed ones, the latest leading.
// actorID is the reader, empty when nobody is signed in; Decide is set on the
// open rows, without its Reason, which is the caller's to word from Bar.
//
// Errors: ErrNotFound for an unknown project.
func (s *Store) ListProjectDecisions(ctx context.Context, projectID, actorID string) ([]ProjectDecisionRow, error) {
	if _, err := s.GetProject(ctx, projectID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx,
		`WITH posed AS (
		   SELECT d.*, t.title, t.state, t.kind, t.created_at AS task_created, t.updated_at AS task_updated,
		          COALESCE(t.assignee, '') AS assignee, COALESCE(asg.display_name, '') AS assignee_name,
		          COALESCE(decider.display_name, '') AS decider_name,
		          EXISTS (SELECT 1 FROM task_edges e WHERE e.from_task = t.id AND `+blockedCondition+`)
		              OR (`+planBlockedCondition+`) AS blocked,
		          EXISTS (SELECT 1 FROM project_participants pp
		                   WHERE pp.project_id = t.project_id AND pp.actor_id = $2) AS crew,
		          CASE WHEN ad.id IS NOT NULL THEN jsonb_build_object('id', ad.id, 'project', ad.project_id,
		               'project_key', adp.key, 'kind', ad.kind, 'number', ad.number) END AS accepting,
		          (SELECT count(*) FROM decisions o WHERE o.task_id = t.id AND o.answer IS NULL) AS unanswered,
		          COALESCE((SELECT jsonb_agg(w.id ORDER BY w.created_at, w.id)
		                      FROM task_edges e
		                      JOIN tasks w ON w.id = e.from_task AND w.deleted_at IS NULL
		                      JOIN tasks b ON b.id = e.to_task
		                     WHERE e.to_task = t.id AND `+edgeBlocks+` AND NOT `+taskClosed("w")+`), '[]') AS holds_up,
		          CASE WHEN d.answer IS NOT NULL THEN 'answered'
		               WHEN t.state IN ('draft', 'ready', 'in_progress', 'in_review') THEN 'open'
		               ELSE 'lapsed' END AS status
		     FROM decisions d
		     JOIN tasks t ON t.id = d.task_id AND t.deleted_at IS NULL
		     LEFT JOIN actors asg ON asg.id = t.assignee
		     LEFT JOIN actors decider ON decider.id = d.decided_by
		     LEFT JOIN docs ad ON ad.id = t.about_doc AND ad.status = 'draft' AND ad.deleted_at IS NULL
		                      AND t.kind = 'decision' AND d.key = $3 AND d.response_type = 'yes_no'
		     LEFT JOIN projects adp ON adp.id = ad.project_id
		    WHERE t.project_id = $1)
		 SELECT `+decisionColumns+`, title, state, kind, assignee, assignee_name, decider_name,
		        blocked, crew, unanswered, holds_up, status, accepting
		   FROM posed
		  ORDER BY status <> 'open',
		           CASE WHEN status = 'open' THEN task_created END,
		           CASE WHEN status <> 'open' THEN COALESCE(decided_at, task_updated) END DESC,
		           task_id, position, id`,
		projectID, actorID, acceptDecisionKey)
	if err != nil {
		return nil, fmt.Errorf("list decisions of project %s: %w", projectID, err)
	}
	return collectRows(rows, "list decisions of project "+projectID, func(row rowScanner) (ProjectDecisionRow, error) {
		var r ProjectDecisionRow
		var kind string
		var blocked, crew bool
		var unanswered int
		var holdsUp, accepting []byte
		d, err := scanDecision(extraColumns{row, []any{&r.TaskTitle, &r.TaskState, &kind, &r.Decider, &r.DeciderName,
			&r.DecidedByName, &blocked, &crew, &unanswered, &holdsUp, &r.Status, &accepting}})
		if err != nil {
			return r, err
		}
		r.Decision = d
		if accepting != nil {
			if err := json.Unmarshal(accepting, &r.Accepting); err != nil {
				return r, fmt.Errorf("decode what %s asks to accept: %w", d.Task, err)
			}
		}
		if r.Status != "open" {
			return r, nil
		}
		if err := json.Unmarshal(holdsUp, &r.HoldsUp); err != nil {
			return r, fmt.Errorf("decode what %s holds up: %w", d.Task, err)
		}
		policy, err := taskKindPolicy(kind)
		if err != nil {
			return r, err
		}
		r.Bar = answerBar(r.TaskState, blocked, r.Decider, actorID, crew)
		r.Decide = &model.DecisionAct{Allowed: r.Bar == AnswerOpen}
		if r.Decide.Allowed {
			r.Decide.Assigns = r.Decider == ""
			r.Decide.Closes = policy.ClosesOnAnswers && unanswered == 1
		}
		return r, nil
	})
}

// GetDecision returns one posed question by its <task>/<key> address.
//
// Errors: ErrNotFound if the task poses no question under that key.
func (s *Store) GetDecision(ctx context.Context, taskID, key string) (*model.Decision, error) {
	var out model.Decision
	err := s.Tx(ctx, func(tx *sql.Tx) error {
		row := tx.QueryRow(
			`SELECT `+decisionColumns+` FROM decisions WHERE task_id = $1 AND key = $2`, taskID, key)
		d, err := scanDecision(row)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("decision %s/%s: %w", taskID, key, ErrNotFound)
		}
		if err != nil {
			return fmt.Errorf("read decision %s/%s: %w", taskID, key, err)
		}
		out = d
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// InsertDecision writes one posed question against taskID, at the end of
// that task's order. The spec is validated first, so an invalid row never
// reaches the database, and a key already used on the task comes back as
// ErrDecisionExists rather than a raw constraint error.
//
// Exported because the create path (POST /api/v1/tasks with a decisions
// list) runs it inside the transaction that inserts the task, so a task and
// the questions posed on it commit together.
func InsertDecision(tx *sql.Tx, taskID string, d model.Decision) (*model.Decision, error) {
	if err := refuseStageWrite(tx, taskID, d.Key); err != nil {
		return nil, err
	}
	return insertDecision(tx, taskID, d)
}

// insertDecision is InsertDecision for the stage act, which alone may write a
// project's stage (WL-REQ-1602).
func insertDecision(tx *sql.Tx, taskID string, d model.Decision) (*model.Decision, error) {
	d.Task = taskID
	if err := ValidateDecisionSpec(d); err != nil {
		return nil, err
	}
	var options any
	if len(d.Options) > 0 {
		b, err := json.Marshal(d.Options)
		if err != nil {
			return nil, fmt.Errorf("encode options of %s/%s: %w", taskID, d.Key, err)
		}
		options = b
	}
	row := tx.QueryRow(
		`INSERT INTO decisions (task_id, key, position, "group", question, context,
		                        response_type, options, min_picks, max_picks)
		 VALUES ($1, $2,
		         COALESCE((SELECT max(position) FROM decisions WHERE task_id = $1), 0) + 1,
		         $3, $4, $5, $6, $7, $8, $9)
		 RETURNING `+decisionColumns,
		taskID, d.Key, d.Group, d.Question, d.Context, d.ResponseType, options, d.MinPicks, d.MaxPicks)
	out, err := scanDecision(row)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, fmt.Errorf("task %s already poses %q: %w", taskID, d.Key, ErrDecisionExists)
		}
		return nil, fmt.Errorf("pose decision %s/%s: %w", taskID, d.Key, err)
	}
	return &out, deriveNodeRefs(tx, model.NodeKindDecision, strconv.FormatInt(out.ID, 10), nil)
}

// AddDecision poses one question on an existing task (WL-REQ-176), recorded
// as a "decision.posed" cli event. Any kind of task but a rally may carry
// rows.
//
// Errors: ErrNotFound if the task does not exist or is soft-deleted, or if
// actorID does not name an actor; ErrInvalidInput for a spec violation;
// ErrDecisionExists if the key is already used on the task.
func (s *Store) AddDecision(ctx context.Context, taskID, actorID string, in model.DecisionInput) (*model.Decision, error) {
	extID, err := randomExternalID()
	if err != nil {
		return nil, err
	}
	payload, err := EventPayload(map[string]any{"task": taskID, "actor": actorID, "key": in.Key})
	if err != nil {
		return nil, err
	}

	var posed *model.Decision
	_, _, err = s.RecordEvent(ctx, "cli", extID, "decision.posed", payload,
		func(tx *sql.Tx, eventID int64) error {
			if err := requireLiveTask(tx, taskID); err != nil {
				return err
			}
			if err := refuseIntakeTask(tx, taskID); err != nil {
				return err
			}
			if err := requireActor(tx, actorID); err != nil {
				return err
			}
			posed, err = InsertDecision(tx, taskID, applyDecisionInput(model.Decision{}, in, true))
			return err
		})
	s.metrics.decision("pose", decisionOutcome(err))
	if err != nil {
		return nil, err
	}
	return posed, nil
}

// EditDecision rewords, regroups or re-parents one unanswered question,
// recorded as a "decision.edited" cli event. An answered row is immutable
// (WL-REQ-176) and comes back as ErrBadTransition. A re-parent (in.Task set)
// moves the row to the end of the target task's order.
//
// Errors: ErrNotFound for an unknown task, row or actor; ErrInvalidInput if
// the merged row would violate the spec, or if the re-parent target is
// closed; ErrBadTransition if the row is answered; ErrDecisionExists if the
// key is already used on the target task.
func (s *Store) EditDecision(ctx context.Context, taskID, key, actorID string, in model.DecisionInput) (*model.Decision, error) {
	extID, err := randomExternalID()
	if err != nil {
		return nil, err
	}
	members := map[string]any{"task": taskID, "actor": actorID, "key": key}
	if in.Task != "" && in.Task != taskID {
		members["to_task"] = in.Task
	}
	payload, err := EventPayload(members)
	if err != nil {
		return nil, err
	}

	var edited *model.Decision
	_, _, err = s.RecordEvent(ctx, "cli", extID, "decision.edited", payload,
		func(tx *sql.Tx, eventID int64) error {
			if err := requireActor(tx, actorID); err != nil {
				return err
			}
			cur, err := lockDecision(tx, taskID, key)
			if err != nil {
				return err
			}
			if cur.Answer != nil || cur.DecidedAt != nil {
				return fmt.Errorf("decision %s/%s: an answered row is immutable; pose a new one: %w",
					taskID, key, ErrBadTransition)
			}
			// Neither a gate reworded nor a question moved onto an idea.
			if err := refuseIntakeTask(tx, taskID, in.Task); err != nil {
				return err
			}
			target := taskID
			if in.Task != "" && in.Task != taskID {
				if err := requireOpenTask(tx, in.Task); err != nil {
					return err
				}
				target = in.Task
			}
			next := applyDecisionInput(cur, in, false)
			if err := ValidateDecisionSpec(specOnly(next)); err != nil {
				return err
			}
			edited, err = updateDecision(tx, cur.ID, target, next, target != taskID)
			return err
		})
	s.metrics.decision("edit", decisionOutcome(err))
	if err != nil {
		return nil, err
	}
	return edited, nil
}

// answerableStates are the task states a decision may still be recorded
// from. Each has a legal edge to merged, which is what lets the last answer
// close the task in the same transaction; a delivered or abandoned task has
// nothing left to decide.
var answerableStates = map[string]bool{"ready": true, "in_progress": true, "in_review": true}

// AnswerBar is what keeps an actor from answering the questions a task poses.
type AnswerBar string

const (
	AnswerOpen     AnswerBar = ""         // nothing does
	AnswerDraft    AnswerBar = "draft"    // the task is not open for work yet
	AnswerClosed   AnswerBar = "closed"   // the task is past deciding
	AnswerBlocked  AnswerBar = "blocked"  // the task waits for other work
	AnswerAssigned AnswerBar = "assigned" // someone else is the task's assignee
	AnswerNotCrew  AnswerBar = "not_crew" // the task is unassigned and the actor may not hold it
)

// answerBar is the one place that says who may answer, for RecordDecision and
// for the project's decision list, so a page never offers an answer the write
// refuses. crew says whether the actor is on the project's crew.
func answerBar(state string, blocked bool, assignee, actorID string, crew bool) AnswerBar {
	switch {
	case state == "draft":
		return AnswerDraft
	case !answerableStates[state]:
		return AnswerClosed
	case blocked:
		return AnswerBlocked
	case assignee != "" && assignee != actorID:
		return AnswerAssigned
	case assignee == "" && !crew:
		return AnswerNotCrew
	}
	return AnswerOpen
}

// RecordDecision records actorID's answer to the question taskID poses under
// key, as a "task.decided" cli event (WL-REQ-176). Recording is terminal: an
// already-answered row is never written over — deciding again is another row.
// The same answer from the same person is taken as sent again after its reply
// got lost: it returns the recorded row and records nothing.
// When the task's kind is "decision" and this was its last unanswered row,
// the same transaction moves the task to merged. The last answer and the
// closure are one act, so they share one event id.
//
// Ownership mirrors StartTask: an unassigned task is assigned to actorID
// (recorded via LogChange), and a task assigned to someone else is refused —
// the assignee is the accountable decider (WL-REQ-123).
//
// Errors: ErrNotFound for an unknown task, actor or key; ErrBadTransition if
// the task is past deciding or the row is already answered; ErrInvalidInput
// if the task is blocked, assigned to someone else, or the answer does not
// satisfy the row's response_type; ChangedError if in names another question
// than the one posed now.
func (s *Store) RecordDecision(ctx context.Context, taskID, key, actorID string, in model.AnswerDecisionInput) (*model.Decision, error) {
	extID, err := randomExternalID()
	if err != nil {
		return nil, err
	}
	payload, err := EventPayload(map[string]any{"task": taskID, "actor": actorID, "key": key})
	if err != nil {
		return nil, err
	}

	var recorded *model.Decision
	_, _, err = s.RecordEvent(ctx, "cli", extID, "task.decided", payload,
		func(tx *sql.Tx, eventID int64) error {
			if err := refuseIntakeTask(tx, taskID); err != nil {
				return err
			}
			if err := requireActor(tx, actorID); err != nil {
				return err
			}
			project, state, assignee, err := lockTaskOwnership(tx, taskID)
			if err != nil {
				return err
			}
			// The kind decides whether the last answer closes the task. It is
			// read under the lock lockTaskOwnership just took.
			var kind string
			if err := tx.QueryRow(`SELECT kind FROM tasks WHERE id = $1`, taskID).Scan(&kind); err != nil {
				return fmt.Errorf("read kind of task %s: %w", taskID, err)
			}
			blocked, err := IsBlocked(tx, taskID)
			if err != nil {
				return err
			}
			// First, because the first answer may also have assigned the task
			// or closed it, and that is not what a second person has to know.
			posed, err := lockDecision(tx, taskID, key)
			if err != nil {
				return err
			}
			if posed.Answer != nil {
				recorded = &posed
				return alreadyAnswered(tx, posed, actorID, in.DecisionAnswer)
			}
			// Crew membership is checked below, under the lock that keeps it
			// true until the task is assigned.
			switch answerBar(state, blocked, assignee, actorID, true) {
			case AnswerDraft:
				return fmt.Errorf("task %s is a draft: ready it before deciding: %w", taskID, ErrBadTransition)
			case AnswerClosed:
				return fmt.Errorf("task %s is %s: nothing left to decide: %w", taskID, state, ErrBadTransition)
			case AnswerBlocked:
				return fmt.Errorf("task %s is blocked: %w", taskID, ErrInvalidInput)
			case AnswerAssigned:
				return plainly(ErrInvalidInput, "%s is assigned to %s, who decides it; unassign it first",
					taskID, actorName(tx, assignee))
			}
			if in.SHA256 != "" && in.SHA256 != DecisionSHA256(posed) {
				return changed("recorded", "the question")
			}
			if err := validateAnswer(posed, in.DecisionAnswer); err != nil {
				return err
			}

			now := s.nowFn().UTC().Truncate(time.Second)
			if assignee == "" {
				if err := requireCrewMember(tx, project, actorID); err != nil {
					return err
				}
				if _, err := tx.Exec(
					`UPDATE tasks SET assignee = $1, updated_at = $2 WHERE id = $3`,
					actorID, now, taskID,
				); err != nil {
					return fmt.Errorf("assign task %s: %w", taskID, err)
				}
				// old is always "" here: this branch only runs when the task
				// was unassigned.
				if err := LogChange(tx, "task", taskID, eventID,
					map[string]string{"field": "assignee", "old": "", "new": actorID}); err != nil {
					return err
				}
			}

			recorded, err = answerDecision(tx, now, taskID, key, actorID, in.DecisionAnswer)
			if err != nil {
				return err
			}
			policy, err := taskKindPolicy(kind)
			if err != nil {
				return err
			}
			if !policy.ClosesOnAnswers {
				return nil
			}
			var open int
			if err := tx.QueryRow(
				`SELECT count(*) FROM decisions WHERE task_id = $1 AND answer IS NULL`, taskID,
			).Scan(&open); err != nil {
				return fmt.Errorf("count unanswered decisions of %s: %w", taskID, err)
			}
			if open > 0 {
				return nil
			}
			// state came from lockTaskOwnership's FOR UPDATE read, so the
			// transition needs no re-read.
			return transitionKnown(tx, now, taskID, state, state, "merged", eventID)
		})
	if errors.Is(err, errSameAnswer) {
		err = nil
	}
	s.metrics.decision("answer", decisionOutcome(err))
	if err != nil {
		return nil, err
	}
	return recorded, nil
}

// answerDecision writes an answer its caller has checked onto one row. An
// answered row is never written over: that is ErrBadTransition.
func answerDecision(tx *sql.Tx, now time.Time, taskID, key, actorID string, a model.DecisionAnswer) (*model.Decision, error) {
	answer, err := json.Marshal(a)
	if err != nil {
		return nil, fmt.Errorf("encode answer of %s/%s: %w", taskID, key, err)
	}
	d, err := scanDecision(tx.QueryRow(
		`UPDATE decisions SET answer = $1, decided_by = $2, decided_at = $3
		  WHERE task_id = $4 AND key = $5 AND answer IS NULL
		 RETURNING `+decisionColumns,
		answer, actorID, now, taskID, key))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("decision %s/%s is already answered, and an answer is final. To ask again, add a new question: %w",
			taskID, key, ErrBadTransition)
	}
	if err != nil {
		return nil, fmt.Errorf("record decision %s/%s: %w", taskID, key, err)
	}
	return &d, nil
}

// errSameAnswer stops an answer that its writer recorded already, as when the
// answer to it got lost and they sent it again. It takes the second event with
// it, and the caller gets the recorded row.
var errSameAnswer = errors.New("this answer is recorded already")

// alreadyAnswered refuses actorID's answer to d with who gave the first one, and
// what it was, or with errSameAnswer when that is the same one from the same
// person.
func alreadyAnswered(tx *sql.Tx, d model.Decision, actorID string, answer model.DecisionAnswer) error {
	who := "Somebody"
	switch d.DecidedBy {
	case "":
	case actorID:
		// As stored, where an empty list is left out
		first, _ := json.Marshal(*d.Answer)
		if again, err := json.Marshal(answer); err == nil && bytes.Equal(first, again) {
			return errSameAnswer
		}
		who = "you"
	default:
		who = actorName(tx, d.DecidedBy)
	}
	return plainly(ErrBadTransition, "%s already answered this question, and an answer is final: %s. To ask again, add a new question",
		who, quoted(answerWords(*d.Answer)))
}

// answerWords is an answer as people say it, without its notes.
func answerWords(a model.DecisionAnswer) string {
	switch {
	case a.Freetext != "":
		return a.Freetext
	case len(a.Picked) > 0:
		return strings.Join(a.Picked, ", ")
	}
	return map[string]string{"yes": "Yes", "no": "No", "unsure": "Not sure"}[a.Value]
}

// quotedRunes is how much of what somebody wrote a refusal repeats.
const quotedRunes = 200

// quoted is what somebody wrote, as a sentence repeats it: in quotes, on one
// line, and cut when it is long.
func quoted(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if r := []rune(text); len(r) > quotedRunes {
		text = strings.TrimSpace(string(r[:quotedRunes])) + "…"
	}
	return "“" + text + "”"
}

// applyDecisionInput folds in over base. pose=true builds a fresh row from
// the input alone; pose=false is the edit merge described on
// model.DecisionInput: response_type, options and the two pick bounds move
// as one group, replaced only when the input names a response_type.
func applyDecisionInput(base model.Decision, in model.DecisionInput, pose bool) model.Decision {
	out := base
	if in.Key != "" {
		out.Key = in.Key
	}
	if in.Question != "" {
		out.Question = in.Question
	}
	if in.Group != nil {
		out.Group = *in.Group
	}
	if in.Context != nil {
		out.Context = *in.Context
	}
	if pose || in.ResponseType != "" {
		out.ResponseType = in.ResponseType
		out.Options = in.Options
		out.MinPicks = in.MinPicks
		out.MaxPicks = in.MaxPicks
	}
	return out
}

// specOnly strips the fields ValidateDecisionSpec requires to be absent at
// pose time, so an edit is checked against the same rules without its own
// stored id and position tripping them.
func specOnly(d model.Decision) model.Decision {
	d.Answer = nil
	d.DecidedAt = nil
	return d
}

// lockDecision reads one row FOR UPDATE, so the answered check and the
// update that follows it cannot straddle a concurrent answer.
func lockDecision(tx *sql.Tx, taskID, key string) (model.Decision, error) {
	row := tx.QueryRow(
		`SELECT `+decisionColumns+` FROM decisions WHERE task_id = $1 AND key = $2 FOR UPDATE`,
		taskID, key)
	d, err := scanDecision(row)
	if errors.Is(err, sql.ErrNoRows) {
		return d, fmt.Errorf("decision %s/%s: %w", taskID, key, ErrNotFound)
	}
	if err != nil {
		return d, fmt.Errorf("read decision %s/%s: %w", taskID, key, err)
	}
	return d, nil
}

// updateDecision writes the merged row back. reposition is set when the row
// moved to another task, where its old position means nothing.
func updateDecision(tx *sql.Tx, id int64, taskID string, d model.Decision, reposition bool) (*model.Decision, error) {
	if err := refuseStageWrite(tx, taskID, d.Key); err != nil {
		return nil, err
	}
	var options any
	if len(d.Options) > 0 {
		b, err := json.Marshal(d.Options)
		if err != nil {
			return nil, fmt.Errorf("encode options of %s/%s: %w", taskID, d.Key, err)
		}
		options = b
	}
	derive, err := refsBefore(tx, model.NodeKindDecision, strconv.FormatInt(id, 10))
	if err != nil {
		return nil, err
	}
	position := "position"
	if reposition {
		position = `COALESCE((SELECT max(position) FROM decisions WHERE task_id = $1), 0) + 1`
	}
	row := tx.QueryRow(
		`UPDATE decisions SET task_id = $1, key = $2, "group" = $3, question = $4, context = $5,
		        response_type = $6, options = $7, min_picks = $8, max_picks = $9,
		        position = `+position+`
		  WHERE id = $10
		 RETURNING `+decisionColumns,
		taskID, d.Key, d.Group, d.Question, d.Context, d.ResponseType, options, d.MinPicks, d.MaxPicks, id)
	out, err := scanDecision(row)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, fmt.Errorf("task %s already poses %q: %w", taskID, d.Key, ErrDecisionExists)
		}
		return nil, fmt.Errorf("edit decision %s/%s: %w", taskID, d.Key, err)
	}
	return &out, derive()
}

// requireLiveTask refuses an unknown or soft-deleted task, the same
// tombstone rule Claim uses (WL-REQ-117), and a rally (requireDecisionKind).
func requireLiveTask(tx *sql.Tx, taskID string) error {
	var kind string
	err := tx.QueryRow(`SELECT kind FROM tasks WHERE id = $1 AND deleted_at IS NULL`, taskID).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("task %s: %w", taskID, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("check task %s: %w", taskID, err)
	}
	return requireDecisionKind(taskID, kind)
}

// requireDecisionKind checks whether this kind may carry decision rows.
func requireDecisionKind(taskID, kind string) error {
	policy, err := taskKindPolicy(kind)
	if err != nil {
		return err
	}
	if !policy.AllowsDecisions {
		return fmt.Errorf("task %s is a %s and cannot carry decisions: %w", taskID, kind, ErrInvalidInput)
	}
	return nil
}

// requireOpenTask additionally refuses a task in a terminal state: a
// question moved onto a closed task would never be answered. The rally rule
// applies to a re-parent the same way it does to a pose.
func requireOpenTask(tx *sql.Tx, taskID string) error {
	var state, kind string
	err := tx.QueryRow(
		`SELECT state, kind FROM tasks WHERE id = $1 AND deleted_at IS NULL`, taskID).Scan(&state, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("task %s: %w", taskID, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("check task %s: %w", taskID, err)
	}
	if deliveredStateSet[state] {
		return fmt.Errorf("task %s is %s: cannot pose a decision on it: %w", taskID, state, ErrInvalidInput)
	}
	return requireDecisionKind(taskID, kind)
}
