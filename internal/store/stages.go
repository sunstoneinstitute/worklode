// stages.go derives where an investigation stands and records the one act that
// moves it: its lead entering a stage (WL-REQ-1602). A stage is never stored.
// Each entry is an answered decision row on a decision-kind task, and the
// project's own change log names that act; both have to be there for the entry
// to count, so nothing the generic task and decision routes write can move a
// project.

package store

import (
	"cmp"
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

// stageDecisionKey is the key and group of the row that holds a stage entry.
const stageDecisionKey = "stage"

// StageWork is what the derivation reads about the project's work.
type StageWork struct {
	OpenTasks            []OpenTask // id and created_at of every open task
	Deliverables         int
	TerminalDeliverables int
}

// OpenTask is an open task's id and creation time.
type OpenTask struct {
	ID        string
	CreatedAt time.Time
}

// DeriveStage derives a project's Sunstone stage (WL-REQ-119) from its
// decisions (oldest first) and open work. Carryover is open tasks created
// before the latest transition, ordered by numeric id. Nothing is stored.
func DeriveStage(horizon string, decisions []model.StageDecision, work StageWork) model.StageView {
	v := model.StageView{History: nonNil(decisions), Carryover: []string{}}
	if n := len(decisions); n > 0 {
		last := decisions[n-1]
		v.Stage = last.Stage
		for _, t := range work.OpenTasks {
			if t.CreatedAt.Before(last.DecidedAt) {
				v.Carryover = append(v.Carryover, t.ID)
			}
		}
		slices.SortFunc(v.Carryover, func(a, b string) int {
			return cmp.Or(cmp.Compare(numericTaskID(a), numericTaskID(b)), cmp.Compare(a, b))
		})
	}
	v.RecommendClosure = horizon == "bounded" && work.Deliverables > 0 &&
		work.TerminalDeliverables == work.Deliverables && len(work.OpenTasks) == 0
	return v
}

// LifecycleFacts is what the backbone holds about a project's life as an
// investigation (WL-REQ-1602).
type LifecycleFacts struct {
	// SeededBy is the intake task of the idea the project came from, "" when
	// it did not come from one.
	SeededBy string
	// FlowStages maps a deliverable's name, in lower case, to the stage its
	// review flow expects it in. Empty when the flow names no stages.
	FlowStages map[string]string
	Decisions  []model.StageDecision // stages entered, oldest first
	// ClosedAt is when the lead closed the project, zero while it is open.
	ClosedAt time.Time
	ClosedBy string
	// Work is read only for a project that has stages.
	Work StageWork

	horizon string
	gates   []model.PublishGate
	titles  map[string]string // the open tasks', by id
}

// HasStages reports whether the project follows the editorial path: it came
// from an idea, or its review flow names stages. Every other project keeps
// working without any of this.
func (f *LifecycleFacts) HasStages() bool { return f.SeededBy != "" || len(f.FlowStages) > 0 }

// View derives the stage from the facts, nil for a project without stages.
func (f *LifecycleFacts) View() *model.StageView {
	if !f.HasStages() {
		return nil
	}
	v := DeriveStage(f.horizon, f.Decisions, f.Work)
	// Like an open task, an open question is for the lead to look at first.
	v.RecommendClosure = v.RecommendClosure && v.Stage == "distribution" && f.ClosedAt.IsZero() &&
		!slices.ContainsFunc(f.gates, func(g model.PublishGate) bool { return len(g.Impact) > 0 })
	return &v
}

// ProjectLifecycleFacts loads the facts the cockpit's mode and stage derive
// from. ErrNotFound when there is no such project.
func (s *Store) ProjectLifecycleFacts(ctx context.Context, projectID string) (*LifecycleFacts, error) {
	return lifecycleFacts(ctx, s.db, projectID)
}

func lifecycleFacts(ctx context.Context, q queryer, projectID string) (*LifecycleFacts, error) {
	f, err := lifecycleIdentity(ctx, q, projectID)
	if err != nil || !f.HasStages() {
		return f, err
	}
	if f.Decisions, err = stageDecisions(ctx, q, projectID); err != nil {
		return nil, err
	}
	// tasks.created_at is cut to the second, too coarse to say which side of a
	// stage entry a task falls on. The event that created it knows.
	rows, err := q.QueryContext(ctx,
		`SELECT id, coalesce((
		          SELECT e.received_at FROM state_log l JOIN events e ON e.id = l.event_id
		           WHERE l.entity_kind = 'task' AND l.entity_id = tasks.id ORDER BY l.id LIMIT 1), created_at), title
		   FROM tasks
		  WHERE project_id = $1 AND deleted_at IS NULL AND NOT `+taskClosed("tasks"), projectID)
	if err != nil {
		return nil, fmt.Errorf("open tasks of project %s: %w", projectID, err)
	}
	f.titles = map[string]string{}
	f.Work.OpenTasks, err = collectRows(rows, "open tasks of project "+projectID, func(r rowScanner) (OpenTask, error) {
		var t OpenTask
		var title string
		err := r.Scan(&t.ID, &t.CreatedAt, &title)
		f.titles[t.ID] = title
		return t, err
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(f.Work.OpenTasks, func(a, b OpenTask) int {
		return cmp.Or(cmp.Compare(numericTaskID(a.ID), numericTaskID(b.ID)), cmp.Compare(a.ID, b.ID))
	})
	if f.gates, err = PublishGates(q, projectID); err != nil {
		return nil, err
	}
	f.Work.Deliverables = len(f.gates)
	for _, g := range f.gates {
		if g.Published {
			f.Work.TerminalDeliverables++
		}
	}
	return f, nil
}

// lifecycleIdentity reads what makes a project an investigation, and nothing
// about how far it got. The seed counts only when it is an idea's intake
// task: a hand-written reference to an ordinary task changes nothing.
func lifecycleIdentity(ctx context.Context, q queryer, projectID string) (*LifecycleFacts, error) {
	f := &LifecycleFacts{FlowStages: map[string]string{}}
	var raw []byte
	var closedAt sql.NullTime
	err := q.QueryRowContext(ctx,
		`SELECT p.horizon, p.approval_flow, p.closed_at, coalesce(p.closed_by, ''), coalesce((
		    SELECT e.to_id FROM entity_edges e JOIN ideas i ON i.task = e.to_id
		     WHERE e.from_kind = 'project' AND e.from_id = p.id AND e.to_kind = 'task' AND e.rel = 'seeded_by'
		     ORDER BY e.created_at, e.to_id LIMIT 1), '')
		   FROM projects p WHERE p.id = $1`, projectID).Scan(&f.horizon, &raw, &closedAt, &f.ClosedBy, &f.SeededBy)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("project %s: %w", projectID, ErrNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("lifecycle facts of project %s: %w", projectID, err)
	}
	if closedAt.Valid {
		f.ClosedAt = closedAt.Time.UTC()
	}
	if raw == nil {
		return f, nil
	}
	var snap model.ApprovalFlowSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		return nil, fmt.Errorf("approval flow of project %s: %w", projectID, err)
	}
	for _, m := range snap.Flow.Milestones {
		for _, d := range m.Deliverables {
			if d.Stage != "" {
				f.FlowStages[strings.ToLower(d.Name)] = d.Stage
			}
		}
	}
	return f, nil
}

// stageDecisions reads the stages a project entered, oldest first. An entry
// counts when the project's change log and an answered `stage` row on the
// task made by the same event both record it. A `stage` row written any other
// way has no such log row, and moving or deleting the task changes neither.
func stageDecisions(ctx context.Context, q queryer, projectID string) ([]model.StageDecision, error) {
	what := "stages of project " + projectID
	rows, err := q.QueryContext(ctx,
		`SELECT d.answer -> 'picked' ->> 0, coalesce(d.answer ->> 'notes', ''), d.decided_at
		   FROM state_log p
		   JOIN state_log t ON t.event_id = p.event_id AND t.entity_kind = 'task'
		                   AND t.change ->> 'field' = 'state' AND NOT t.change ? 'old'
		   JOIN decisions d ON d.task_id = t.entity_id AND d.key = 'stage' AND d.answer IS NOT NULL
		  WHERE p.entity_kind = 'project' AND p.entity_id = $1 AND p.change ->> 'field' = 'stage'
		  ORDER BY p.id`, projectID)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", what, err)
	}
	return collectRows(rows, what, func(r rowScanner) (model.StageDecision, error) {
		var d model.StageDecision
		err := r.Scan(&d.Stage, &d.Reason, &d.DecidedAt)
		d.DecidedAt = d.DecidedAt.UTC()
		return d, err
	})
}

// currentStage is the stage projectID is in, "" before Research. Call it with
// the project row locked: a stage act takes the same lock.
func currentStage(q queryer, projectID string) (string, error) {
	ds, err := stageDecisions(context.Background(), q, projectID)
	if err != nil || len(ds) == 0 {
		return "", err
	}
	return ds[len(ds)-1].Stage, nil
}

// StageName is a stage as people say it.
func StageName(stage string) string {
	switch stage {
	case "":
		return "Approved launch"
	case "distribution":
		return "External Distribution"
	}
	return strings.ToUpper(stage[:1]) + stage[1:]
}

// ProjectStage answers where an investigation stands and what its lead may do
// next. ErrNotFound when there is no such project.
func (s *Store) ProjectStage(ctx context.Context, projectID string) (*model.ProjectStage, error) {
	var out *model.ProjectStage
	err := s.Tx(ctx, func(tx *sql.Tx) error {
		p, err := projectStage(ctx, tx, projectID)
		if err == nil {
			out = &p.ProjectStage
		}
		return err
	})
	return out, err
}

// stageStanding is the stage answer with what the two acts also check.
type stageStanding struct {
	model.ProjectStage
	hasStages  bool
	leftOpen   string // the kinds of work the close would leave open, in words
	leadName   string
	deputyName string
}

func projectStage(ctx context.Context, q queryer, projectID string) (*stageStanding, error) {
	f, err := lifecycleFacts(ctx, q, projectID)
	if err != nil {
		return nil, err
	}
	st := &stageStanding{hasStages: f.HasStages()}
	st.Project, st.SeededBy, st.ClosedBy = projectID, f.SeededBy, f.ClosedBy
	if err := q.QueryRowContext(ctx,
		`SELECT coalesce(l.actor_id, ''), coalesce(nullif(la.display_name, ''), l.actor_id, ''),
		        coalesce(d.actor_id, ''), coalesce(nullif(da.display_name, ''), d.actor_id, '')
		   FROM projects p
		   LEFT JOIN project_participants l ON l.project_id = p.id AND l.is_lead
		   LEFT JOIN actors la ON la.id = l.actor_id
		   LEFT JOIN project_participants d ON d.project_id = p.id AND d.is_deputy
		   LEFT JOIN actors da ON da.id = d.actor_id
		  WHERE p.id = $1`, projectID).
		Scan(&st.Lead, &st.leadName, &st.Deputy, &st.deputyName); err != nil {
		return nil, fmt.Errorf("stage of project %s: %w", projectID, err)
	}
	st.StageView = model.StageView{History: []model.StageDecision{}, Carryover: []string{}}
	if err := explainGates(q, projectID, f.gates); err != nil {
		return nil, err
	}
	st.Deliverables, st.Unfinished = nonNil(f.gates), []string{}
	if !st.hasStages {
		const none = "This project did not come from an approved idea, so it has no stages."
		st.NextBlocked, st.CloseBlocked = none, none
		return st, nil
	}

	st.StageView = *f.View()
	var notLive []string
	for _, g := range f.gates {
		if !g.Published {
			notLive = append(notLive, g.Name)
		}
	}
	st.Published = len(f.gates) > 0 && len(notLive) == 0
	if !f.ClosedAt.IsZero() {
		st.ClosedAt = &f.ClosedAt
		st.CloseBlocked = "The project is already closed."
		return st, nil
	}

	everythingLive := "The project has no deliverables, so there is nothing to publish yet."
	if len(notLive) > 0 {
		everythingLive = "Everything has to be published first. Still missing: " + strings.Join(notLive, ", ") + "."
	}
	if i := slices.Index(model.Stages, st.Stage); i+1 < len(model.Stages) {
		st.Next = model.Stages[i+1]
	}
	for _, t := range f.Work.OpenTasks {
		st.Unfinished = append(st.Unfinished, fmt.Sprintf("Task %s is still open: %s", t.ID, f.titles[t.ID]))
	}
	// From here on everything has to be live, so what is live is finished but
	// for a question, and an open question is unfinished work of its own.
	lastStep := st.Next == "distribution" || st.Stage == "distribution"
	for _, g := range f.gates {
		at := f.FlowStages[strings.ToLower(g.Name)]
		if st.Stage == "" || at == "" || g.Allowed {
			continue
		}
		if at == st.Stage {
			if !(g.Published && lastStep) {
				st.Unfinished = append(st.Unfinished, g.Name+" is not finished")
			}
		} else if slices.Index(model.Stages, at) < slices.Index(model.Stages, st.Stage) {
			st.Carryover = append(st.Carryover, g.Deliverable)
		}
	}
	questions, err := openQuestions(ctx, q, f.gates)
	if err != nil {
		return nil, err
	}
	if lastStep {
		st.Unfinished = append(st.Unfinished, questions...)
	}
	var kinds []string
	if len(questions) > 0 {
		kinds = append(kinds, "questions about sign-offs")
	}
	if len(f.Work.OpenTasks) > 0 {
		kinds = append(kinds, "tasks")
	}
	st.leftOpen = strings.Join(kinds, " and ")
	if st.Next == "distribution" && !st.Published {
		st.NextBlocked = everythingLive
	}
	st.NeedsReason = len(st.Unfinished) > 0
	switch {
	case st.Stage != "distribution":
		st.CloseBlocked = "A project closes from External Distribution."
	case !st.Published:
		st.CloseBlocked = everythingLive
	}
	return st, nil
}

// requireStageLead refuses anyone but the project's lead and its deputy, who
// has full lead authority whenever the lead does not act (WL-REQ-1605). act
// completes "can ...". Either way the act is recorded as the actor's own.
func (st *stageStanding) requireStageLead(actor, act string) error {
	if actor != "" && (actor == st.Lead || actor == st.Deputy) {
		return nil
	}
	who := ""
	switch {
	case st.Lead == "" && st.Deputy == "":
		return plainly(ErrForbidden, "this project has no lead: add one on the Crew page first")
	case st.Lead == "":
		who = "this project has no lead, and its deputy is " + st.deputyName
	case st.Deputy == "":
		who = "the lead is " + st.leadName
	default:
		who = "the lead is " + st.leadName + " and the deputy is " + st.deputyName
	}
	return plainly(ErrForbidden, "only the project lead or their deputy can %s; %s", act, who)
}

// EnterStage moves a project to a stage, as its lead or their deputy: the next
// one, or back to an earlier one. The entry is a decision-kind task that poses
// "Enter <stage>?" and holds the actor's answer, made and closed in this
// transaction. Callers reach it through RecordEvent with event type
// "project.stage_entered".
//
// Errors: ErrNotFound for an unknown project; ErrProjectClosed; ErrProcess
// when the project has no stages, is already in the stage, or cannot reach it
// from here; ErrForbidden for anyone but the lead and the deputy;
// ErrInvalidInput for an unknown stage or a missing reason.
func EnterStage(tx *sql.Tx, now time.Time, projectID string, in model.EnterStageInput, actor string, eventID int64) (*model.ProjectStage, error) {
	ctx := context.Background()
	// The project row is the lock two stage acts, a handoff and a close all
	// take first, so the second one sees what the first did.
	if err := requireOpenProject(tx, projectID); err != nil {
		return nil, err
	}
	st, err := projectStage(ctx, tx, projectID)
	if err != nil {
		return nil, err
	}
	if !st.hasStages {
		return nil, plainly(ErrProcess, "%s", st.NextBlocked)
	}
	if err := st.requireStageLead(actor, "move the project to another stage"); err != nil {
		return nil, err
	}
	notes := strings.TrimSpace(in.Notes)
	from, to := slices.Index(model.Stages, st.Stage), slices.Index(model.Stages, in.Stage)
	switch {
	case to < 0:
		return nil, plainly(ErrInvalidInput, "there is no stage called %q: choose one of %s", in.Stage, strings.Join(model.Stages, ", "))
	case to == from:
		return nil, plainly(ErrProcess, "the project is already in %s", StageName(in.Stage))
	case to > from+1:
		return nil, plainly(ErrProcess, "stages follow one another: the next stage is %s", StageName(st.Next))
	case to < from && notes == "":
		return nil, plainly(ErrInvalidInput, "say why the project goes back to %s", StageName(in.Stage))
	case to > from && st.NextBlocked != "":
		return nil, plainly(ErrProcess, "%s", st.NextBlocked)
	case to > from && st.NeedsReason && notes == "":
		return nil, plainly(ErrInvalidInput, "work is unfinished, so say why the project moves on anyway. %s.", strings.Join(st.Unfinished, ". "))
	}

	taskID, err := recordStageDecision(tx, now, projectID, in.Stage, notes, actor, eventID)
	if err != nil {
		return nil, err
	}
	if err := LogChange(tx, "project", projectID, eventID, map[string]any{
		"field": "stage", "old": st.Stage, "new": in.Stage, "task": taskID, "reason": notes, "by": actor,
	}); err != nil {
		return nil, err
	}
	if err := MergeEventPayload(tx, eventID, map[string]any{"task": taskID, "from": st.Stage}); err != nil {
		return nil, err
	}
	after, err := projectStage(ctx, tx, projectID)
	if err != nil {
		return nil, err
	}
	if after.Stage != in.Stage {
		return nil, fmt.Errorf("project %s reads %q after entering %q", projectID, after.Stage, in.Stage)
	}
	return &after.ProjectStage, nil
}

// recordStageDecision writes the act down: one closed decision-kind task with
// the question and the actor's answer.
func recordStageDecision(tx *sql.Tx, now time.Time, projectID, stage, notes, actor string, eventID int64) (string, error) {
	t, err := CreateTask(tx, now, TaskInput{
		ProjectID: projectID, Title: "Enter " + StageName(stage) + "?",
		Kind: "decision", Priority: "medium", CreatedBy: actor,
	}, eventID)
	if err != nil {
		return "", err
	}
	if err := AssignTask(tx, now, t.ID, actor, eventID); err != nil {
		return "", err
	}
	options := make([]model.DecisionOption, len(model.Stages))
	for i, s := range model.Stages {
		options[i] = model.DecisionOption{Label: s, Description: StageName(s)}
	}
	if _, err := insertDecision(tx, t.ID, model.Decision{
		Key: stageDecisionKey, Group: stageDecisionKey, Question: model.Markdown("Which stage does the project enter?"),
		ResponseType: "single_select_notes", Options: options,
	}); err != nil {
		return "", err
	}
	answer, err := json.Marshal(model.DecisionAnswer{Picked: []string{stage}, Notes: notes})
	if err != nil {
		return "", fmt.Errorf("encode stage answer: %w", err)
	}
	if _, err := tx.Exec(
		`UPDATE decisions SET answer = $1, decided_by = $2, decided_at = $3 WHERE task_id = $4 AND key = $5`,
		answer, actor, now.UTC(), t.ID, stageDecisionKey); err != nil {
		return "", fmt.Errorf("record stage of project %s: %w", projectID, err)
	}
	return t.ID, Transition(tx, now, t.ID, "ready", "merged", eventID)
}

// refuseStageWrite keeps the generic decision routes away from a project's
// stages: they may not pose a stage question in a project that has stages, nor
// add to or change the task that records an entry. Any other project may name
// a question "stage" as it likes.
func refuseStageWrite(tx *sql.Tx, taskID, key string) error {
	if err := RefuseStageTask(tx, taskID); err != nil || key != stageDecisionKey {
		return err
	}
	var projectID string
	err := tx.QueryRow(`SELECT project_id FROM tasks WHERE id = $1`, taskID).Scan(&projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil // the caller's own checks say the task does not exist
	}
	if err != nil {
		return fmt.Errorf("project of task %s: %w", taskID, err)
	}
	f, err := lifecycleIdentity(context.Background(), tx, projectID)
	if err != nil {
		return err
	}
	if f.HasStages() {
		return plainly(ErrProcess, "only the project lead or their deputy moves the project to another stage, on the project's page: a question on a task cannot do it")
	}
	return nil
}

// RefuseStageTask refuses a change to the task that records a stage entry.
// Every route that edits, moves, deletes or reopens a task asks it first.
func RefuseStageTask(tx *sql.Tx, taskID string) error {
	var record bool
	if err := tx.QueryRow(
		`SELECT EXISTS (
		    SELECT 1 FROM tasks k
		      JOIN state_log t ON t.entity_kind = 'task' AND t.entity_id = k.id
		                      AND t.change ->> 'field' = 'state' AND NOT t.change ? 'old'
		      JOIN state_log p ON p.event_id = t.event_id AND p.entity_kind = 'project'
		                      AND p.change ->> 'field' = 'stage'
		     WHERE k.id = $1 AND k.kind = 'decision')`, taskID).Scan(&record); err != nil {
		return fmt.Errorf("check stage record %s: %w", taskID, err)
	}
	if record {
		return plainly(ErrProcess, "%s records a stage the project entered, so it stays as it was written", taskID)
	}
	return nil
}

// CheckFlowChange refuses to swap the review flow of a project that came from
// an idea for a different one: its sign-offs were fixed when the idea was
// approved (WL-REQ-1607). Stamping the same flow again stays possible.
func CheckFlowChange(tx *sql.Tx, projectID, flow string) error {
	if err := requireOpenProject(tx, projectID); err != nil {
		return err
	}
	f, err := lifecycleIdentity(context.Background(), tx, projectID)
	if err != nil || f.SeededBy == "" {
		return err
	}
	snap, err := ProjectApprovalFlow(tx, projectID)
	if err != nil {
		return err
	}
	if snap != nil && snap.Flow.Name != flow {
		return plainly(ErrProcess, "this project came from an approved idea and follows the %q sign-offs: they cannot be exchanged for %q", snap.Flow.Name, flow)
	}
	return nil
}

// CheckDeclaredSeed refuses a hand-written seeded_by reference that claims an
// idea: only the idea's approval makes a project of it (WL-REQ-1610). It also
// refuses a second origin for a project that came from an idea.
func CheckDeclaredSeed(tx *sql.Tx, in CreateEntityEdgeInput) error {
	if in.Rel != "seeded_by" {
		return nil
	}
	var idea bool
	if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM ideas WHERE task = $1)`, in.To).Scan(&idea); err != nil {
		return fmt.Errorf("check idea behind %s: %w", in.To, err)
	}
	if idea {
		return plainly(ErrProcess, "%s is an idea: it becomes a project when its two editorial sign-offs are given", in.To)
	}
	f, err := lifecycleIdentity(context.Background(), tx, in.From)
	if errors.Is(err, ErrNotFound) {
		return nil // CreateEntityEdge names the missing end
	}
	if err != nil {
		return err
	}
	if f.SeededBy != "" {
		return plainly(ErrProcess, "project %s already came from the idea %s", in.From, f.SeededBy)
	}
	return nil
}

// keepFlowPiece refuses to delete, rename or move a milestone or a deliverable
// that the project's review flow created: every sign-off hangs on them, so
// nobody may, an administrator included. table is "milestones" or
// "deliverables"; an id that names nothing is left to the caller.
func keepFlowPiece(tx *sql.Tx, table, id string) error {
	column := map[string]string{"milestones": "title", "deliverables": "name"}[table]
	var name string
	err := tx.QueryRow(`SELECT `+column+` FROM `+table+` WHERE id = $1 AND created_by = $2`, id, FlowActorID).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("look up %s in %s: %w", id, table, err)
	}
	return plainly(ErrProcess, "%s came with this project's sign-offs, which depend on it, so nobody can delete, rename or move it", name)
}

// keepFlowDeliverable refuses to take away a deliverable the project's review
// flow names: without it the project would count as published too early.
func keepFlowDeliverable(tx *sql.Tx, deliverableID string) error {
	var projectID, name string
	err := tx.QueryRow(`SELECT project_id, name FROM deliverables WHERE id = $1`, deliverableID).Scan(&projectID, &name)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("look up deliverable %s: %w", deliverableID, err)
	}
	f, err := lifecycleIdentity(context.Background(), tx, projectID)
	if err != nil {
		return err
	}
	if f.FlowStages[strings.ToLower(name)] != "" {
		return plainly(ErrProcess, "%s is one of the pieces this project has to deliver, so it cannot be removed", name)
	}
	return nil
}
