// stages.go says which projects are investigations and what is fixed about one
// from its approval on: the idea it came from, the review flow it follows and
// the pieces it has to deliver (WL-REQ-1602, WL-REQ-1607). It also derives a
// project's stage (WL-REQ-119).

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
	v := model.StageView{History: decisions, Carryover: []string{}}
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
	// ClosedAt is when the lead closed the project, zero while it is open.
	ClosedAt time.Time
}

// HasStages reports whether the project follows the editorial path: it came
// from an idea, or its review flow names stages. Every other project keeps
// working without any of this.
func (f *LifecycleFacts) HasStages() bool { return f.SeededBy != "" || len(f.FlowStages) > 0 }

// ProjectLifecycleFacts loads the facts. ErrNotFound when there is no such
// project.
func (s *Store) ProjectLifecycleFacts(ctx context.Context, projectID string) (*LifecycleFacts, error) {
	return lifecycleIdentity(ctx, s.db, projectID)
}

// lifecycleIdentity reads what makes a project an investigation, and nothing
// about how far it got. The seed counts only when it is an idea's intake
// task: a hand-written reference to an ordinary task changes nothing.
func lifecycleIdentity(ctx context.Context, q queryer, projectID string) (*LifecycleFacts, error) {
	f := &LifecycleFacts{FlowStages: map[string]string{}}
	var raw []byte
	var closedAt sql.NullTime
	err := q.QueryRowContext(ctx,
		`SELECT p.approval_flow, p.closed_at, coalesce((
		    SELECT e.to_id FROM entity_edges e JOIN ideas i ON i.task = e.to_id
		     WHERE e.from_kind = 'project' AND e.from_id = p.id AND e.to_kind = 'task' AND e.rel = 'seeded_by'
		     ORDER BY e.created_at, e.to_id LIMIT 1), '')
		   FROM projects p WHERE p.id = $1`, projectID).Scan(&raw, &closedAt, &f.SeededBy)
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
		return plainly(ErrProcess, "this project already came from the idea %s", f.SeededBy)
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
