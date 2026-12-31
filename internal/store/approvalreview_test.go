package store

import (
	"database/sql"
	"slices"
	"testing"
	"time"

	"github.com/sunstoneinstitute/worklode/internal/model"
)

// What a review on GitHub decides is tested in internal/hooks. These cover
// where a pull request's sign-offs stand when it arrives.

func pushHead(t *testing.T, tx *sql.Tx, sha string) {
	t.Helper()
	at := time.Now().UTC()
	if _, _, err := UpsertPR(tx, PullRequest{Repo: "acme/site", Number: 7, Title: "Ship it", State: "open", HeadRef: "x",
		HeadSHA: sha, OpenedAt: at, UpdatedAt: at}, ""); err != nil {
		t.Fatal(err)
	}
}

// TestSignOffAskedForDuringAPush: a sign-off asked for on a pull request while
// a push is being recorded is about the new head, not the one it replaces.
func TestSignOffAskedForDuringAPush(t *testing.T) {
	t.Parallel()
	s := OpenTestStore(t)
	if err := s.Tx(t.Context(), func(tx *sql.Tx) error { pushHead(t, tx, "aaa111"); return nil }); err != nil {
		t.Fatal(err)
	}
	push := mustBegin(t, s)
	pushHead(t, push, "bbb222")
	asked := make(chan string, 1)
	go func() {
		var revision string
		if err := s.Tx(t.Context(), func(tx *sql.Tx) error {
			a, _, err := RequireByHand(tx, time.Now(), model.RequireApprovalInput{EntityKind: "pr", EntityID: "acme/site#7"}, "")
			if err == nil {
				revision = a.SubjectRevision
			}
			return err
		}); err != nil {
			t.Error(err)
		}
		asked <- revision
	}()
	waitForLock(t, s)
	if err := push.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := <-asked; got != "bbb222" {
		t.Errorf("asked about %q, want the new head", got)
	}
}

// TestSignOffsOnPullRequestsMigration: an open sign-off of a pull request that
// was stored without a commit is about its head afterwards, beside the pull
// request's own review. One that already has a counterpart there, a given one
// and a pull request nobody knows the head of stay as they were.
func TestSignOffsOnPullRequestsMigration(t *testing.T) {
	t.Parallel()
	s := OpenUnmigratedTestStore(t)
	version := migrationVersion(t, "_editorial-path.up.sql")
	if err := s.Migrate(migrationsThrough(t, version-1)); err != nil {
		t.Fatalf("migrate through %d: %v", version-1, err)
	}
	for _, q := range []string{
		`INSERT INTO actors (id, kind, display_name) VALUES ('ada', 'human', 'Ada')`,
		`INSERT INTO github_pull_requests (repo, number, title, state, head_ref, head_sha, url, opened_at)
		 SELECT 'a/b', n, 'PR', 'open', 'x', CASE WHEN n <> 4 THEN 'head' END, '', now() FROM generate_series(1, 4) n`,
		`INSERT INTO approvals (entity_kind, entity_id, subject_revision, lane, state, created_by, created_at) VALUES
			('pr', 'a/b#1', 'head', '',        'approved', NULL,  now()),
			('pr', 'a/b#1', '',     '',        'awaiting', 'ada', now()),
			('pr', 'a/b#1', '',     'prod',    'changes_requested', 'ada', now()),
			('pr', 'a/b#2', '',     '',        'awaiting', 'ada', now()),
			('pr', 'a/b#2', '',     'by-hand', 'awaiting', 'ada', now()),
			('pr', 'a/b#3', '',     'prod',    'awaiting', 'ada', now()),
			('pr', 'a/b#3', 'head', 'prod',    'awaiting', 'ada', now()),
			('pr', 'a/b#3', '',     '',        'rejected', 'ada', now()),
			('pr', 'a/b#4', '',     '',        'awaiting', 'ada', now())`,
	} {
		if _, err := s.DBForTests().Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := s.Migrate(MigrationsDirForTests()); err != nil {
		t.Fatal(err)
	}
	rows, err := s.DBForTests().Query(`SELECT right(entity_id, 1) || ' ' || lane || '@' || subject_revision FROM approvals ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := scanColumn[string](rows, "approvals")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"1 @head", "1 by-hand@head", "1 prod@head", "2 @", "2 by-hand@head", "3 prod@", "3 prod@head", "3 @", "4 @"}
	if !slices.Equal(got, want) {
		t.Errorf("approvals = %q, want %q", got, want)
	}
}
