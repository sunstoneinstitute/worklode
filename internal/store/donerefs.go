// donerefs.go holds the done declaration: what closes a task (WL-RULE-130). It
// is an ordered list of deliverable ids and the reserved words merge and
// manual, set per project as a default and per task as an override.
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

// The sentences a reserved reference renders as in definition_of_done
// (WL-REQ-134). Research projects read them too, so they explain the check
// without assuming the reader works with git.
const (
	doneMergeText  = "The task's changes are merged: its branch has landed on the project's default branch (usually main)."
	doneManualText = "Someone closes the task by hand once the result is right. Nothing is checked automatically."
)

func reservedDoneRef(ref string) bool {
	return ref == model.DoneMerge || ref == model.DoneManual
}

// scanDoneRefs decodes a done declaration column. NULL, which inherits, is nil;
// an empty list, which declares nothing, is empty and not nil.
func scanDoneRefs(raw sql.NullString) ([]string, error) {
	if !raw.Valid {
		return nil, nil
	}
	refs, err := scanTextArray(raw.String)
	return nonNil(refs), err
}

// ValidDoneRefs checks a done declaration against projectID (WL-REQ-133): each
// entry is merge, manual, or the id of a deliverable in that project, and none
// repeats. Anything else is ErrInvalidInput naming the entry. The deliverables
// it accepts stay locked until tx ends, so a concurrent rename cannot leave the
// caller storing an id that has just changed.
func ValidDoneRefs(tx *sql.Tx, projectID string, refs []string) error {
	projectOf := map[string]string{}
	rows, err := tx.Query(
		`SELECT id, project_id FROM deliverables WHERE id = ANY($1) ORDER BY id FOR KEY SHARE`, nonNil(refs))
	if err != nil {
		return fmt.Errorf("look up done references: %w", err)
	}
	found, err := collectRows(rows, "look up done references", func(r rowScanner) ([2]string, error) {
		var d [2]string
		return d, r.Scan(&d[0], &d[1])
	})
	if err != nil {
		return err
	}
	for _, d := range found {
		projectOf[d[0]] = d[1]
	}
	for i, ref := range refs {
		if slices.Contains(refs[:i], ref) {
			return fmt.Errorf("done reference %q is listed twice: %w", ref, ErrInvalidInput)
		}
		if reservedDoneRef(ref) {
			continue
		}
		owner, ok := projectOf[ref]
		if !ok {
			return fmt.Errorf("unknown done reference %q, want merge, manual, or the id of a deliverable in project %s: %w",
				ref, projectID, ErrInvalidInput)
		}
		if owner != projectID {
			return fmt.Errorf("done reference %s is a deliverable of project %s, not %s: %w",
				ref, owner, projectID, ErrInvalidInput)
		}
	}
	return nil
}

// defaultToMerge gives projectID the default of a project with a repo when it
// has just mapped its first one (WL-REQ-132). Only the default a project is
// created with changes: one that names anything else, or that
// SetProjectDefaultDeliverables wrote, was chosen.
func defaultToMerge(tx *sql.Tx, projectID string) error {
	if _, err := tx.Exec(
		`UPDATE projects SET default_deliverables = $2
		  WHERE id = $1 AND default_deliverables = $3
		    AND (SELECT count(*) FROM project_repos WHERE project_id = $1) = 1
		    AND NOT EXISTS (SELECT 1 FROM events
		                     WHERE type = 'project.default_deliverables_set' AND payload->>'project' = $1)`,
		projectID, []string{model.DoneMerge}, []string{model.DoneManual}); err != nil {
		return fmt.Errorf("default project %s to merge: %w", projectID, err)
	}
	return nil
}

// SetProjectDefaultDeliverables replaces the done declaration a project's tasks
// inherit (WL-REQ-132), as a "cli" event of type
// project.default_deliverables_set. Nil or empty declares nothing. Returns
// ErrInvalidInput for a reference ValidDoneRefs refuses and ErrNotFound for an
// unknown project.
func (s *Store) SetProjectDefaultDeliverables(ctx context.Context, projectID string, refs []string) error {
	refs = nonNil(refs)
	extID, err := randomExternalID()
	if err != nil {
		return err
	}
	payload, err := json.Marshal(map[string]any{"project": projectID, "default_deliverables": refs})
	if err != nil {
		return fmt.Errorf("marshal default deliverables event payload: %w", err)
	}
	_, _, err = s.RecordEvent(ctx, "cli", extID, "project.default_deliverables_set", payload,
		func(tx *sql.Tx, eventID int64) error {
			var exists bool
			if err := tx.QueryRow(`SELECT EXISTS (SELECT 1 FROM projects WHERE id = $1)`, projectID).
				Scan(&exists); err != nil {
				return fmt.Errorf("look up project %s: %w", projectID, err)
			}
			if !exists {
				return fmt.Errorf("project %s: %w", projectID, ErrNotFound)
			}
			if err := ValidDoneRefs(tx, projectID, refs); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE projects SET default_deliverables = $1 WHERE id = $2`, refs, projectID); err != nil {
				return fmt.Errorf("set default deliverables for project %s: %w", projectID, err)
			}
			return nil
		})
	return err
}

// SetTaskDeliverables replaces a task's own done declaration (WL-REQ-131): nil
// inherits the project's default and an empty list declares nothing. The refs
// are checked against the task's project in the same transaction. Returns
// ErrNotFound for an unknown task.
func SetTaskDeliverables(tx *sql.Tx, now time.Time, taskID string, refs []string, eventID int64) error {
	var project string
	err := tx.QueryRow(`SELECT project_id FROM tasks WHERE id = $1`, taskID).Scan(&project)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("task %s: %w", taskID, ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("look up project of task %s: %w", taskID, err)
	}
	if err := ValidDoneRefs(tx, project, refs); err != nil {
		return err
	}
	// A task moved to another project meanwhile has a new id, so this misses it.
	res, err := tx.Exec(`UPDATE tasks SET deliverables = $2, updated_at = $3 WHERE id = $1`, taskID, refs, now.UTC())
	if err != nil {
		return fmt.Errorf("set deliverables for task %s: %w", taskID, err)
	}
	if err := requireOneAffected(res, "set deliverables for task "+taskID,
		fmt.Errorf("task %s: %w", taskID, ErrNotFound)); err != nil {
		return err
	}
	// Prose, since the task timeline shows a state_log value as it is; the
	// event's payload carries the list.
	said := strings.Join(refs, ", ")
	switch {
	case refs == nil:
		said = "the project default"
	case len(refs) == 0:
		said = "none"
	}
	return LogChange(tx, "task", taskID, eventID, map[string]string{"field": "deliverables", "new": said})
}

// EffectiveDeclaration resolves a task's done declaration (WL-REQ-131): the
// task's own list when it has one, an empty list included, else its project's
// default. The two are never merged. Returns ErrNotFound for an unknown task.
func (s *Store) EffectiveDeclaration(ctx context.Context, taskID string) ([]string, error) {
	var raw sql.NullString
	err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(t.deliverables, p.default_deliverables)
		   FROM tasks t JOIN projects p ON p.id = t.project_id
		  WHERE t.id = $1`, taskID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("resolve done declaration of %s: %w", taskID, err)
	}
	return scanDoneRefs(raw)
}

// briefDone resolves a task's done declaration into the two halves its brief
// carries (WL-REQ-134). The prose is nil when the task declares nothing. A
// deliverable deleted since it was declared keeps its line, so the brief says
// the reference is broken instead of failing or dropping it.
func (s *Store) briefDone(ctx context.Context, taskID string) (*string, []model.BriefDeliverable, error) {
	refs, err := s.EffectiveDeclaration(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	out := make([]model.BriefDeliverable, 0, len(refs))
	if len(refs) == 0 {
		return nil, out, nil
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+deliverableSelect+` `+deliverableFrom+` WHERE id = ANY($1)`, refs)
	if err != nil {
		return nil, nil, fmt.Errorf("deliverables of %s: %w", taskID, err)
	}
	found, err := collectRows(rows, fmt.Sprintf("deliverables of %s", taskID), byValue(scanDeliverable))
	if err != nil {
		return nil, nil, err
	}
	byID := make(map[string]model.Deliverable, len(found))
	for _, d := range found {
		byID[d.ID] = d
	}
	lines := make([]string, 0, len(refs))
	for _, ref := range refs {
		bd := model.BriefDeliverable{Ref: ref, Kind: "deliverable"}
		if reservedDoneRef(ref) {
			bd.Kind = ref
		} else if d, ok := byID[ref]; ok {
			bd.Name, bd.Description, bd.URL = d.Name, d.Description, d.URL
			bd.ReportedState, bd.ReportedProvenance = d.ReportedState, d.ReportedProvenance
		}
		out = append(out, bd)
		lines = append(lines, doneLine(bd))
	}
	prose := strings.Join(lines, "\n")
	return &prose, out, nil
}

// doneLine renders one done reference as one line of definition_of_done.
func doneLine(d model.BriefDeliverable) string {
	switch {
	case d.Kind == model.DoneMerge:
		return doneMergeText
	case d.Kind == model.DoneManual:
		return doneManualText
	case d.Name == "":
		return fmt.Sprintf("The deliverable %s was deleted, so nothing says what this part of the task should produce.", d.Ref)
	}
	line := fmt.Sprintf("%s (deliverable %s) is delivered", oneLine(d.Name), d.Ref)
	if desc := oneLine(string(d.Description)); desc != "" {
		line += ": " + desc
	} else {
		line += "."
	}
	if d.URL != "" {
		line += " (" + d.URL + ")"
	}
	return line
}

// checkDoneRefsMove refuses to move a deliverable away from a declaration that
// names it, or a task away from a deliverable it names: a done reference is
// valid only inside its own project (WL-REQ-133), and dropping it would change
// what closes the task without anyone saying so.
func checkDoneRefsMove(tx *sql.Tx, n renameNode) error {
	switch n.kind {
	case "deliverable":
		var tasks int
		var isDefault bool
		if err := tx.QueryRow(
			`SELECT (SELECT count(*) FROM tasks WHERE $1 = ANY(deliverables)),
			        EXISTS (SELECT 1 FROM projects WHERE $1 = ANY(default_deliverables))`, n.id).
			Scan(&tasks, &isDefault); err != nil {
			return fmt.Errorf("find done declarations naming %s: %w", n.ref, err)
		}
		if isDefault {
			return fmt.Errorf("%s is in its project's default deliverables; change them before moving it: %w", n.ref, ErrInvalidInput)
		}
		if tasks > 0 {
			return fmt.Errorf("%s is what closes %d task(s); change their deliverables before moving it: %w", n.ref, tasks, ErrInvalidInput)
		}
	case "task":
		var own sql.NullString
		if err := tx.QueryRow(`SELECT deliverables FROM tasks WHERE id = $1`, n.id).Scan(&own); err != nil {
			return fmt.Errorf("read deliverables of %s: %w", n.ref, err)
		}
		refs, err := scanDoneRefs(own)
		if err != nil {
			return err
		}
		for _, ref := range refs {
			if !reservedDoneRef(ref) {
				return fmt.Errorf("%s is closed by %s, a deliverable of its project; change its deliverables before moving it: %w", n.ref, ref, ErrInvalidInput)
			}
		}
	}
	return nil
}

// renameDoneRef rewrites a renamed deliverable's id in every done declaration.
func renameDoneRef(tx *sql.Tx, from, to string) error {
	for _, c := range []struct{ table, column string }{
		{"tasks", "deliverables"},
		{"projects", "default_deliverables"},
	} {
		if _, err := tx.Exec(`UPDATE `+c.table+` SET `+c.column+` = array_replace(`+c.column+`, $1, $2)
		  WHERE $1 = ANY(`+c.column+`)`, from, to); err != nil {
			return fmt.Errorf("move %s.%s from %s to %s: %w", c.table, c.column, from, to, err)
		}
	}
	return nil
}

// oneLine collapses every run of whitespace, so a multi-line description still
// takes one line.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
