package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// The path itself is tested through the API, in internal/api/intake_test.go
// and promotion_test.go. These cover what no request reaches on its own.

// adoptedIdea is a shared idea of a's that b adopted and took to Gate 1.
func adoptedIdea(t *testing.T) (*Store, *model.Idea) {
	t.Helper()
	s, ctx := openIdeaStore(t)
	i, err := s.CreateIdea(ctx, "a", model.CreateIdeaInput{Title: "Rivers", Type: "general"})
	if err != nil {
		t.Fatal(err)
	}
	if i, err = s.ShareIdea(ctx, "a", i.ID, "intake"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddLitmusTest(ctx, "b", i.ID, model.CreateLitmusTestInput{Date: "2026-10-01"}); err != nil {
		t.Fatal(err)
	}
	passGate1(t, s, i.Task, "b")
	return s, i
}

// TestOvertakenFactIsRefused holds one fact between its event and the task's
// lock while a second one lands. The first then carries the lower id, so it
// would hide under a revision somebody may already have read.
func TestOvertakenFactIsRefused(t *testing.T) {
	t.Parallel()
	s, i := adoptedIdea(t)
	ctx := t.Context()
	before, err := s.GetIntake(ctx, i.Task)
	if err != nil {
		t.Fatal(err)
	}

	recorded, landed, slow := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		_, _, err := s.RecordEvent(ctx, "cli", "slow", "idea.updated", []byte(`{"actor":"a"}`), func(tx *sql.Tx, eventID int64) error {
			close(recorded)
			<-landed
			if _, err := tx.Exec(`UPDATE ideas SET title = 'Hidden' WHERE id = $1`, i.ID); err != nil {
				return err
			}
			return AttributeEventToTask(tx, eventID, i.Task)
		})
		slow <- err
	}()
	<-recorded
	_, fastErr := s.AddLitmusTest(ctx, "b", i.ID, model.CreateLitmusTestInput{Date: "2026-10-02"})
	close(landed)
	if err := <-slow; !errors.Is(err, ErrProcess) || !strings.Contains(err.Error(), "at the same moment") {
		t.Errorf("overtaken fact = %v, want it refused", err)
	}
	if fastErr != nil {
		t.Fatalf("the fact that landed: %v", fastErr)
	}
	after, err := s.GetIntake(ctx, i.Task)
	if err != nil || len(after.Facts) != len(before.Facts)+1 || after.Idea.Title != "Rivers" {
		t.Fatalf("after = %+v, %v; want one more fact and the old title", after, err)
	}
}

// TestDossierFactsOutliveRetention: a swept fact would move the revision back
// under its sign-offs.
func TestDossierFactsOutliveRetention(t *testing.T) {
	t.Parallel()
	s, i := adoptedIdea(t)
	ctx := t.Context()
	before, err := s.GetIntake(ctx, i.Task)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO event_subscribers (name, last_read_offset, last_acked_offset, updated_at)
		SELECT 'done', max(id), max(id), now() FROM events`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SweepEvents(ctx, []RetentionRule{{"cli:*", time.Hour}}, time.Now().Add(1000*time.Hour)); err != nil {
		t.Fatal(err)
	}
	after, err := s.GetIntake(ctx, i.Task)
	if err != nil || after.Revision != before.Revision || len(after.Facts) != len(before.Facts) {
		t.Fatalf("after a sweep: %+v, %v; want revision %s with %d facts", after, err, before.Revision, len(before.Facts))
	}
}

// TestDeliveryLeavesIntakeAlone: a landed commit that names an idea, or the
// children an old intake task has, move ordinary tasks but not this one, and
// do not fail the delivery either.
func TestDeliveryLeavesIntakeAlone(t *testing.T) {
	t.Parallel()
	s, i := adoptedIdea(t)
	if err := s.Tx(t.Context(), func(tx *sql.Tx) error {
		ev := txEventID(t, tx)
		if _, err := tx.Exec(`INSERT INTO project_repos (project_id, repo) VALUES ('intake', 'acme/app')`); err != nil {
			return err
		}
		if _, err := AppendMainCommit(tx, "acme/app", "abc", time.Now()); err != nil {
			return err
		}
		if err := InsertTaskCommit(tx, TaskCommit{TaskID: i.Task, Repo: "acme/app", SHA: "abc", Source: "pr", SeenAt: time.Now()}); err != nil {
			return err
		}
		if moved, err := ResolveDelivery(tx, time.Now(), i.Task, "acme/app", ev); err != nil || moved {
			t.Errorf("resolve delivery = %v, %v; want nothing moved", moved, err)
		}
		child, err := CreateTask(tx, time.Now(), TaskInput{ProjectID: "intake", Title: "old part", Kind: "chore", Priority: "low"}, ev)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO task_edges (from_task, to_task, type, created_at) VALUES ($1, $2, 'childOf', now())`, child.ID, i.Task); err != nil {
			return err
		}
		if err := Transition(tx, time.Now(), child.ID, "ready", "merged", ev); err != nil {
			return err
		}
		if err := ResolveHierarchy(tx, time.Now(), i.Task, ev); err != nil {
			return err
		}
		if st := taskStateForTest(t, tx, i.Task); st != "ready" {
			t.Errorf("intake task = %s, want ready", st)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestGate2NeedsAStoryFlow: without a flow that names the two approvers, Gate
// 2 would leave an idea nobody is asked about.
func TestGate2NeedsAStoryFlow(t *testing.T) {
	t.Parallel()
	s, i := adoptedIdea(t)
	ctx := context.Background()
	if _, err := s.PutPreResearch(ctx, "b", i.ID, model.PutPreResearchInput{Date: "2026-10-02"}); err != nil {
		t.Fatal(err)
	}
	accept := model.Gate2Input{Picked: "accept", Proposal: &model.LaunchProposal{
		Key: "RIVERS", Name: "Rivers", Lead: "b", ReviewDue: "2027-02-01", PublicationDue: "2027-03-01"}}
	noLanes := []model.ApprovalFlow{{Name: "story", Rev: "1", Match: map[string]string{"kind": "sunstone-story"}}}
	for _, flows := range [][]model.ApprovalFlow{nil, noLanes} {
		if _, err := s.RecordGate2(ctx, "b", i.Task, accept, flows); !errors.Is(err, ErrProcess) || !strings.Contains(err.Error(), "administrator") {
			t.Errorf("Gate 2 with flows %v = %v, want ErrProcess", flows, err)
		}
	}
	if c, err := s.GetIntake(ctx, i.Task); err != nil || c.Step != model.StepGate2 || c.Idea.Proposal != nil {
		t.Fatalf("after = %+v, %v; want it still at Gate 2", c, err)
	}
}
