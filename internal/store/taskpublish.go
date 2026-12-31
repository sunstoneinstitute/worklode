package store

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// PublishTasks moves the draft task in names, or every draft task of the plan
// it names, to ready: all of them or none. It returns their ids. in.SHA256 is
// the hash of what the caller was shown (model.TaskPublishInput), compared with
// the tasks under their row locks, so no edit falls between the comparison and
// the publish. A task that someone changed, published or deleted since is a
// ChangedError, and a closed project refuses with ErrProjectClosed. Each task
// records its own task.transition event.
func (s *Store) PublishTasks(ctx context.Context, project string, in model.TaskPublishInput) ([]string, error) {
	var published []string
	err := s.Tx(ctx, func(tx *sql.Tx) error {
		// The project ahead of its tasks, as every recorded act locks (projectclose.go).
		about, err := EventPayload(map[string]string{"project": project})
		if err != nil {
			return err
		}
		if err := s.refuseClosedAct(tx, "web", "task.transition", about); err != nil {
			return err
		}
		drafts, err := lockSeenDrafts(tx, project, in)
		if err != nil {
			return err
		}
		now := s.Now()
		for _, t := range drafts {
			payload, err := EventPayload(map[string]string{"task": t.ID, "from": "draft", "to": "ready", "route": "tasks/publish"})
			if err != nil {
				return err
			}
			extID, err := randomExternalID()
			if err != nil {
				return err
			}
			var eventID int64
			if err := tx.QueryRow(
				`INSERT INTO events (source, external_id, type, payload, received_at)
				 VALUES ('web', $1, 'task.transition', $2, $3) RETURNING id`, extID, payload, now.UTC()).Scan(&eventID); err != nil {
				return fmt.Errorf("record publish of task %s: %w", t.ID, err)
			}
			if err := transitionKnown(tx, now, t.ID, t.State, "draft", "ready", eventID); err != nil {
				return err
			}
			published = append(published, t.ID)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return published, nil
}

// lockSeenDrafts locks the tasks of project that in names and returns them,
// each a draft that is as its caller was shown it.
func lockSeenDrafts(tx *sql.Tx, project string, in model.TaskPublishInput) ([]model.Task, error) {
	which, arg := `id = $2`, any(in.Task)
	if in.Plan != 0 {
		which, arg = `plan_doc = $2 AND state = 'draft' AND deleted_at IS NULL`, in.Plan
	}
	rows, err := tx.Query(`SELECT `+taskColumns+` FROM tasks WHERE project_id = $1 AND `+which+` ORDER BY id FOR UPDATE`, project, arg)
	if err != nil {
		return nil, fmt.Errorf("lock tasks to publish: %w", err)
	}
	tasks, err := collectRows(rows, "lock tasks to publish", func(r rowScanner) (model.Task, error) {
		t, err := scanTask(r)
		if err != nil {
			return model.Task{}, err
		}
		return *t, nil
	})
	if err != nil {
		return nil, err
	}
	if in.Plan != 0 {
		return tasks, checkPlanDraftsSeen(tx, in, tasks)
	}
	if len(tasks) == 0 {
		return nil, fmt.Errorf("task %s: %w", in.Task, ErrNotFound)
	}
	return tasks, checkDraftSeen(in, tasks[0])
}

func checkDraftSeen(in model.TaskPublishInput, t model.Task) error {
	e := changed("published", t.ID)
	switch {
	case t.Tombstone != nil:
		e.Why = t.ID + " is deleted"
	case t.State != "draft":
		e.Why = t.ID + " is " + strings.ReplaceAll(t.State, "_", " ") + ", not draft"
	case in.SHA256 == "" || strings.EqualFold(in.SHA256, TaskTextSHA256(t)):
		return nil
	}
	return e
}

func checkPlanDraftsSeen(tx *sql.Tx, in model.TaskPublishInput, drafts []model.Task) error {
	seen := in.SHA256 == "" || strings.EqualFold(in.SHA256, DraftTasksSHA256(drafts))
	if seen && len(drafts) > 0 {
		return nil
	}
	ref, err := docRefByID(tx, in.Plan)
	if err != nil {
		return err
	}
	e := changed("published", ref)
	if e.Why = "the draft tasks of " + ref + " changed after you read them"; seen {
		e.Why = ref + " has no draft tasks"
	}
	return e
}

// TaskTextSHA256 is the hash of a task as its own page shows it, its title and
// its body, which the page sends back to publish the task.
func TaskTextSHA256(t model.Task) string {
	return TextSHA256(string(t.Title) + "\n" + string(t.Body))
}

// DraftTasksSHA256 is the hash of a plan's draft tasks as the plan's page lists
// them, in any order: which tasks they are, and their titles. It leaves their
// bodies out, because that page does not show them.
func DraftTasksSHA256(drafts []model.Task) string {
	lines := make([]string, len(drafts))
	for i, t := range drafts {
		lines[i] = t.ID + " " + string(t.Title)
	}
	slices.Sort(lines)
	return TextSHA256(strings.Join(lines, "\n"))
}
