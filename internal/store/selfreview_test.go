package store

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// stampFlow puts a flow snapshot on the fixture project.
func stampFlow(t *testing.T, tx *sql.Tx, selfReview ...string) {
	t.Helper()
	if err := SetProjectApprovalFlow(tx, "horndb", model.ApprovalFlowSnapshot{
		Flow: model.ApprovalFlow{Name: "sunstone-story", Rev: "3", SelfReview: selfReview},
	}); err != nil {
		t.Fatalf("stamp flow: %v", err)
	}
}

// TestDecideSelfReview (WL-REQ-124): an author's own decision is refused
// unless the project's flow names the entity kind under self_review. An
// allowed self-decision stamps the author as exception_authorized_by.
func TestDecideSelfReview(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		selfReview []string
		want       error
	}{
		{"flow allows nothing", nil, ErrSelfApproval},
		{"flow allows another kind", []string{"task"}, ErrSelfApproval},
		{"flow allows docs", []string{"doc"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := openTaskStore(t)                           // project "horndb", actor "stig"
			doc := docForApproval(t, s, "self-review", 295) // created_by "stig"
			tx := mustBegin(t, s)
			stampFlow(t, tx, tc.selfReview...)
			id := openApprovalID(t, tx, "doc", DocEntityID(doc.ID), "rev1", "review")

			got, err := DecideApproval(tx, DecideInput{
				ApprovalID: id, Decision: "approve", ActorID: "stig", Now: taskTestNow,
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			var by *string
			if err := tx.QueryRow(
				`SELECT exception_authorized_by FROM approvals WHERE id = $1`, id).Scan(&by); err != nil {
				t.Fatal(err)
			}
			if tc.want != nil {
				if by != nil {
					t.Errorf("exception_authorized_by = %q after a refusal, want NULL", *by)
				}
				return
			}
			if got.State != "approved" {
				t.Errorf("state = %q, want approved", got.State)
			}
			if by == nil || *by != "stig" {
				t.Errorf("exception_authorized_by = %v, want stig", by)
			}
		})
	}
}

// TestDecideByAnotherActorRecordsNoSelfReview: a flow that allows self-review
// changes nothing for a reviewer who is not the author.
func TestDecideByAnotherActorRecordsNoSelfReview(t *testing.T) {
	t.Parallel()
	s := openTaskStore(t)
	if err := s.CreateActor(t.Context(), "ada", "human", "Ada", false); err != nil {
		t.Fatal(err)
	}
	doc := docForApproval(t, s, "self-review-other", 298)
	tx := mustBegin(t, s)
	stampFlow(t, tx, "doc")
	id := openApprovalID(t, tx, "doc", DocEntityID(doc.ID), "rev1", "review")

	got, err := DecideApproval(tx, DecideInput{
		ApprovalID: id, Decision: "approve", ActorID: "ada", Now: taskTestNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.ExceptionAuthorizedBy != nil {
		t.Errorf("exception_authorized_by = %q, want NULL", *got.ExceptionAuthorizedBy)
	}
}

// TestDecideOwnAgentsPR (WL-RULE-1321, WL-1711): an agent loop pushes its PR
// under the person's GitHub account, so the PR's author and its human
// reviewer are the same actor. The person may decide it from a human session
// while they hold no live lease on the PR's task; the row records it as a
// self-review. A decision from an agent session, or while the lease is held,
// stays refused.
func TestDecideOwnAgentsPR(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		humanSession bool
		leaseHeld    bool
		want         error
	}{
		{"human session, no lease", true, false, nil},
		{"agent session", false, false, ErrSelfApproval},
		{"human session holding the lease", true, true, ErrSelfApproval},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := openTaskStore(t) // project "horndb", actor "stig"
			task := createTask(t, s, taskTestNow, TaskInput{
				ProjectID: "horndb", Title: "agent work", Body: "b", Priority: "medium",
				Kind: "feature", CreatedBy: "stig",
			})
			tx := mustBegin(t, s)
			if _, err := tx.Exec(`UPDATE actors SET github_username = 'stigsb' WHERE id = 'stig'`); err != nil {
				t.Fatal(err)
			}
			if _, _, err := UpsertPR(tx, PullRequest{
				Repo: "acme/site", Number: 7, Title: "t", State: "open",
				HeadRef: task.ID + "-fix", HeadSHA: "sha1", OpenedAt: taskTestNow,
				Author: "stigsb",
			}, ""); err != nil {
				t.Fatal(err)
			}
			if tc.leaseHeld {
				if _, err := tx.Exec(
					`INSERT INTO leases (task_id, actor_id, worktree, acquired_at, expires_at)
					 VALUES ($1, 'stig', '/wt', $2, $3)`,
					task.ID, taskTestNow, taskTestNow.Add(time.Hour)); err != nil {
					t.Fatal(err)
				}
			}
			id := openApprovalID(t, tx, "pr", PREntityID("acme/site", 7), "sha1", "")

			got, err := DecideApproval(tx, DecideInput{
				ApprovalID: id, Decision: "approve", ActorID: "stig",
				HumanSession: tc.humanSession, Now: taskTestNow,
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if tc.want != nil {
				return
			}
			if got.State != "approved" {
				t.Errorf("state = %q, want approved", got.State)
			}
			if by := got.ExceptionAuthorizedBy; by == nil || *by != "stig" {
				t.Errorf("exception_authorized_by = %v, want stig", by)
			}
		})
	}
}
